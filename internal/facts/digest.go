package facts

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/llm"
	"web-crawler/internal/vectorstore"

	"go.uber.org/zap"
)

// Store is where the ledger keeps what it digested.
type Store interface {
	Due(ctx context.Context, limit int) ([]Due, error)
	Version(ctx context.Context, url, reviewHash, indexHash string, planned []int, chunks []ChunkText) error
	Undigested(ctx context.Context, url, indexHash string, ordinals []int) ([]int, error)
	SaveChunk(ctx context.Context, url, indexHash string, d Digested) error
	Skip(ctx context.Context, url, reviewHash, reason string) error
	Lead(ctx context.Context) (release func(), ok bool, err error)
}

// Chunks reads a page's indexed chunks back.
type Chunks interface {
	Chunks(ctx context.Context, url string) ([]vectorstore.Row, error)
}

type DigestConfig struct {
	// Chunks of a page digested as soon as it is indexed, spread over it;
	// the rest when an answer reads them.
	MaxChunks int
	// How often due pages are looked for.
	Every time.Duration
}

// Digester turns the pages of labs into facts, a chunk at a time, in the
// background: the model's time is spent once, when a page is indexed, not
// every time a question is asked.
type Digester struct {
	logger  *zap.SugaredLogger
	store   Store
	chunks  Chunks
	extract *Extractor
	cfg     DigestConfig
	wanted  chan want
	relater *Relater
}

type want struct {
	url      string
	ordinals []int
	// Passages an answer read, when it knows their text and not their numbers.
	texts []string
}

// Pages looked at per sweep; due pages beyond wait for the next.
const sweepBatch = 20

// After the model failed, how long before it is asked again.
const modelBackoff = time.Minute

// After giving the model up to foreground work. The next call waits its
// turn, so this only keeps the loop from going round at once.
const yieldWait = time.Second

func NewDigester(logger *zap.SugaredLogger, store Store, chunks Chunks, extract *Extractor, cfg DigestConfig) *Digester {
	cfg.MaxChunks = max(cfg.MaxChunks, 1)
	cfg.Every = cmp.Or(cfg.Every, 30*time.Second)

	return &Digester{logger: logger, store: store, chunks: chunks, extract: extract, cfg: cfg, wanted: make(chan want, 64)}
}

// WithRelater has the digester also relate the facts it digested, after
// each sweep: which say the same thing, which cannot both be true.
func (d *Digester) WithRelater(r *Relater) *Digester {
	d.relater = r
	return d
}

// Want asks for chunks of a page an answer is reading, ahead of the sweep.
// It never blocks: when too much is wanted already, the sweep gets to it.
func (d *Digester) Want(url string, ordinals []int) {
	select {
	case d.wanted <- want{url: url, ordinals: ordinals}:
	default:
	}
}

// WantPassages asks for the chunks holding the passages an answer read and
// found no facts in; they are digested before anything else.
func (d *Digester) WantPassages(url string, passages []string) {
	select {
	case d.wanted <- want{url: url, texts: passages}:
	default:
	}
}

// Run digests until ctx ends, in the one process holding the lock.
func (d *Digester) Run(ctx context.Context) {
	for {
		release, ok, err := d.store.Lead(ctx)
		if err != nil && ctx.Err() == nil {
			d.logger.Warnw("Failed to take the digesting lock", "error", err)
		}

		if ok {
			d.lead(ctx)
			release()
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(d.cfg.Every):
		}
	}
}

func (d *Digester) lead(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()

	for {
		var err error

		select {
		case <-ctx.Done():
			return
		case w := <-d.wanted:
			_, err = d.chunksOf(ctx, Due{URL: w.url}, w.ordinals, w.texts)

			// Still wanted: it only gave way.
			if errors.Is(err, llm.ErrYielded) {
				select {
				case d.wanted <- w:
				default:
				}
			}
		case <-timer.C:
			err = d.round(ctx)
		}

		wait := d.cfg.Every

		switch {
		case errors.Is(err, llm.ErrYielded):
			// Foreground work took the model: nothing failed, and what was
			// due still is.
			wait = min(wait, yieldWait)
		case errors.Is(err, llm.ErrBackgroundPaused):
			// Paused by operator: retry quietly on the normal cadence.
		case err != nil && ctx.Err() == nil:
			d.logger.Warnw("Digesting pages into facts failed; trying again later", "error", err)
			wait = max(wait, modelBackoff)
		}

		timer.Reset(wait)
	}
}

// round digests what is due, then embeds and relates what that gave.
func (d *Digester) round(ctx context.Context) error {
	if err := d.Sweep(ctx); err != nil || d.relater == nil {
		return err
	}

	if err := d.relater.Embed(ctx); err != nil {
		return err
	}

	return d.relater.Relate(ctx)
}

// Sweep digests the due pages it finds, as far as their planned chunks.
func (d *Digester) Sweep(ctx context.Context) error {
	due, err := d.store.Due(ctx, sweepBatch)
	if err != nil {
		return err
	}

	skipped := 0

	for _, page := range due {
		// What an answer wants goes first: the sweep resumes where it left.
		if len(d.wanted) > 0 {
			return nil
		}

		reason, err := d.chunksOf(ctx, page, nil, nil)
		if err != nil {
			return err
		}

		if reason != "" {
			if err := d.store.Skip(ctx, page.URL, page.ReviewHash, reason); err != nil {
				return err
			}

			skipped++
		}
	}

	if skipped > 0 {
		d.logger.Infow("Lab pages held back from digesting", "pages", skipped, "for", skipHold)
	}

	return nil
}

// chunksOf records the page's indexed version and digests the chunks given,
// or its planned ones when none are. A reviewed version that cannot be
// digested yet - nothing in the index, or only an older version there - is
// returned with why, for the sweep to hold back.
func (d *Digester) chunksOf(ctx context.Context, page Due, ordinals []int, passages []string) (skip string, err error) {
	rows, err := d.chunks.Chunks(ctx, page.URL)
	if err != nil {
		return "", err
	}

	if len(rows) == 0 {
		return "no chunks in the index", nil
	}

	slices.SortFunc(rows, func(a, b vectorstore.Row) int { return cmp.Compare(a.Ordinal, b.Ordinal) })

	indexHash := rows[0].ContentHash
	indexedAt := slices.MaxFunc(rows, func(a, b vectorstore.Row) int { return cmp.Compare(a.IndexedAt, b.IndexedAt) }).IndexedAt

	if page.ReviewHash != "" {
		if time.UnixMilli(indexedAt).Before(page.ReviewedAt) {
			return "the index holds an older version", nil
		}

		texts := make([]ChunkText, len(rows))
		for i, r := range rows {
			texts[i] = ChunkText{Ordinal: int(r.Ordinal), Text: r.Text}
		}

		if err := d.store.Version(ctx, page.URL, page.ReviewHash, indexHash, Plan(len(rows), d.cfg.MaxChunks), texts); err != nil {
			return "", err
		}
	}

	for _, p := range passages {
		if n := holding(rows, p); n >= 0 && !slices.Contains(ordinals, n) {
			ordinals = append(ordinals, n)
		}
	}

	if ordinals == nil && passages == nil {
		ordinals = Plan(len(rows), d.cfg.MaxChunks)
	}

	todo, err := d.store.Undigested(ctx, page.URL, indexHash, ordinals)
	if err != nil {
		return "", err
	}

	// Digest chunks of the same page consecutively in ascending order so the
	// static system prompt and page-title prefix stay hot in the prompt cache.
	ordered := slices.Clone(todo)
	slices.Sort(ordered)

	for _, n := range ordered {
		if page.ReviewHash != "" && len(d.wanted) > 0 {
			return "", nil
		}

		i := slices.IndexFunc(rows, func(r vectorstore.Row) bool { return int(r.Ordinal) == n })
		if i < 0 {
			continue
		}

		if err := d.digest(ctx, page.URL, indexHash, rows[i]); err != nil {
			return "", err
		}
	}

	return "", nil
}

func (d *Digester) digest(ctx context.Context, url, indexHash string, row vectorstore.Row) error {
	// Time spent waiting for foreground work is neither the model's nor
	// part of the extraction's timeout.
	if err := llm.WaitTurn(ctx, d.extract.model); err != nil {
		return err
	}

	started := time.Now()
	extractCtx := llm.WithUsageScope(llm.WithBackground(ctx), llm.ScopeDigest, "")
	res, err := d.extract.Extract(extractCtx, row.Title, row.Text)

	dg := Digested{Ordinal: int(row.Ordinal), TextHash: TextHash(row.Text), Facts: res.Facts, Rejected: len(res.Rejected),
		Seconds: time.Since(started).Seconds(), Model: res.Model}

	switch {
	case errors.Is(err, ErrReply):
		// Asked again, the model would say the same: recorded, not retried.
		dg.Error = err.Error()
	case err != nil:
		return err
	}

	return d.store.SaveChunk(ctx, url, indexHash, dg)
}

// holding is the chunk whose text holds the passage, or -1. A passage search
// found is a chunk's text, maybe without the title the index put before it.
func holding(rows []vectorstore.Row, passage string) int {
	p := Normalize(passage)
	if r := []rune(p); len(r) > 200 {
		p = string(r[:200])
	}

	if p == "" {
		return -1
	}

	for _, r := range rows {
		if strings.Contains(Normalize(r.Text), p) {
			return int(r.Ordinal)
		}
	}

	return -1
}

// Plan picks which of a page's chunks are digested at once: all of a short
// page; of a long one its first two, its last, and the rest spread between,
// as a document says what it is about near its start and its end.
func Plan(chunks, most int) []int {
	if chunks <= most {
		out := make([]int, chunks)
		for i := range out {
			out[i] = i
		}

		return out
	}

	picked := map[int]bool{0: true, chunks - 1: true}
	if most > 2 {
		picked[1] = true
	}

	for k := 1; k < most-1 && len(picked) < most; k++ {
		picked[k*(chunks-1)/(most-1)] = true
	}

	// Spread picks that fell on one another leave room: the first chunks
	// not picked fill it.
	for n := 2; len(picked) < most && n < chunks; n++ {
		picked[n] = true
	}

	out := make([]int, 0, len(picked))
	for n := range picked {
		out = append(out, n)
	}

	slices.Sort(out)

	return out
}
