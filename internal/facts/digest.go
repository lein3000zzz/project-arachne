package facts

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"web-crawler/internal/events"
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

// LabStore says which labs a digested page is evidence for.
type LabStore interface {
	LabsDigesting(ctx context.Context, urls, labIDs []string) ([]LabDigest, error)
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

	events events.Publisher
	labs   LabStore
	// Pages digested since labs were last looked up, and labs not all digested
	// then.
	digested, digesting []string

	mu      sync.Mutex
	retries map[string]pageRetry
	now     func() time.Time
}

type pageRetry struct {
	reviewHash string
	failures   int
	retryAt    time.Time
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

const (
	pageBackoffBase       = time.Minute
	pageBackoffMax        = skipHold
	pageSkipAfterFailures = 3
)

func NewDigester(logger *zap.SugaredLogger, store Store, chunks Chunks, extract *Extractor, cfg DigestConfig) *Digester {
	cfg.MaxChunks = max(cfg.MaxChunks, 1)
	cfg.Every = cmp.Or(cfg.Every, 30*time.Second)

	return &Digester{
		logger:  logger,
		store:   store,
		chunks:  chunks,
		extract: extract,
		cfg:     cfg,
		wanted:  make(chan want, 64),
		retries: map[string]pageRetry{},
		now:     time.Now,
	}
}

func (d *Digester) nowTime() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *Digester) inBackoff(page Due) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	st, ok := d.retries[page.URL]
	if !ok {
		return false
	}
	if st.reviewHash != page.ReviewHash {
		delete(d.retries, page.URL)
		return false
	}
	return d.nowTime().Before(st.retryAt)
}

func (d *Digester) recordFailure(page Due) (int, time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()

	st := d.retries[page.URL]
	if st.reviewHash != page.ReviewHash {
		st = pageRetry{reviewHash: page.ReviewHash}
	}
	st.failures++

	shift := min(st.failures-1, 6)
	wait := min(pageBackoffBase<<shift, pageBackoffMax)
	st.retryAt = d.nowTime().Add(wait)
	d.retries[page.URL] = st

	return st.failures, wait
}

func (d *Digester) failedBefore(url string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, ok := d.retries[url]

	return ok
}

func (d *Digester) clearFailure(url string) {
	d.mu.Lock()
	delete(d.retries, url)
	d.mu.Unlock()
}

// WithRelater has the digester also relate the facts it digested, after
// each sweep: which say the same thing, which cannot both be true.
func (d *Digester) WithRelater(r *Relater) *Digester {
	d.relater = r
	return d
}

// WithEvents has the digester tell when a lab's pages are digested and their
// facts related.
func (d *Digester) WithEvents(pub events.Publisher, labs LabStore) *Digester {
	d.events, d.labs = pub, labs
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

// round digests what is due and relates what that gave, then tells which labs
// are done.
func (d *Digester) round(ctx context.Context) error {
	related, err := d.digestAndRelate(ctx)
	if d.events != nil && !errors.Is(err, llm.ErrYielded) && ctx.Err() == nil {
		d.announce(ctx, related)
	}

	return err
}

// announce publishes the labs with nothing left to digest or relate, and keeps
// the rest for a later round. When relating failed, there is no telling when it
// will go on: the facts are there, and are not kept waiting for it.
func (d *Digester) announce(ctx context.Context, related bool) {
	if d.relater != nil {
		for _, lab := range d.relater.takeNews() {
			if !slices.Contains(d.digesting, lab) {
				d.digesting = append(d.digesting, lab)
			}
		}
	}

	if len(d.digested) == 0 && len(d.digesting) == 0 {
		return
	}

	labs, err := d.labs.LabsDigesting(ctx, d.digested, d.digesting)
	if err != nil {
		d.logger.Warnw("Failed to look up the labs of digested pages; trying again next round", "error", err)
		return
	}

	d.digested, d.digesting = nil, nil

	for _, lab := range labs {
		// A page put off after a failure is not waited for.
		waiting := slices.ContainsFunc(lab.Due, func(page Due) bool { return !d.inBackoff(page) })

		if waiting || (related && d.relater.busy(lab.LabID)) {
			d.digesting = append(d.digesting, lab.LabID)
			continue
		}

		d.events.Publish(events.Event{Kind: events.FactsDigested, OwnerID: lab.OwnerID, LabID: lab.LabID})
	}
}

func (d *Digester) noteDigested(url string) {
	if d.events != nil && !slices.Contains(d.digested, url) {
		d.digested = append(d.digested, url)
	}
}

func (d *Digester) digestAndRelate(ctx context.Context) (related bool, err error) {
	sweepErr := d.Sweep(ctx)
	if errors.Is(sweepErr, llm.ErrYielded) || errors.Is(sweepErr, llm.ErrBackgroundPaused) || ctx.Err() != nil {
		return false, sweepErr
	}
	if d.relater == nil {
		return false, sweepErr
	}

	if err := d.relater.Embed(ctx); err != nil {
		return false, err
	}

	if err := d.relater.Relate(ctx); err != nil {
		return errors.Is(err, ErrReply), err
	}

	return true, sweepErr
}

// Sweep digests the due pages it finds, as far as their planned chunks.
func (d *Digester) Sweep(ctx context.Context) error {
	due, err := d.store.Due(ctx, sweepBatch)
	if err != nil {
		return err
	}

	type failedPage struct {
		page     Due
		err      error
		failures int
	}

	var (
		skipped   int
		succeeded int
		firstErr  error
		failed    []failedPage
	)

	for _, page := range due {
		// What an answer wants goes first: the sweep resumes where it left.
		if len(d.wanted) > 0 {
			return nil
		}

		if d.inBackoff(page) {
			continue
		}

		reason, err := d.chunksOf(ctx, page, nil, nil)
		if err != nil {
			if errors.Is(err, llm.ErrYielded) || errors.Is(err, llm.ErrBackgroundPaused) || ctx.Err() != nil {
				return err
			}

			failures, wait := d.recordFailure(page)
			d.logger.Warnw("Digesting page failed; backing off and continuing sweep",
				"url", page.URL, "failures", failures, "backoff", wait, "error", err)
			if firstErr == nil {
				firstErr = err
			}
			failed = append(failed, failedPage{page: page, err: err, failures: failures})
			continue
		}

		d.clearFailure(page.URL)

		if reason != "" {
			if err := d.store.Skip(ctx, page.URL, page.ReviewHash, reason); err != nil {
				return err
			}

			skipped++
			continue
		}

		succeeded++
	}

	// Only persist repeated per-page failures into fact_skips when at least one
	// other page succeeded, so a transient model outage never sidelines healthy pages.
	if succeeded > 0 {
		for _, fp := range failed {
			if fp.failures >= pageSkipAfterFailures {
				if err := d.store.Skip(ctx, fp.page.URL, fp.page.ReviewHash, "digest failed: "+fp.err.Error()); err != nil {
					return err
				}
				skipped++
			}
		}
	}

	if skipped > 0 {
		d.logger.Infow("Lab pages held back from digesting", "pages", skipped, "for", skipHold)
	}

	if succeeded == 0 && firstErr != nil {
		return firstErr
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

	planned := planRows(rows, d.cfg.MaxChunks)

	if page.ReviewHash != "" {
		if time.UnixMilli(indexedAt).Before(page.ReviewedAt) {
			return "the index holds an older version", nil
		}

		texts := make([]ChunkText, len(rows))
		for i, r := range rows {
			texts[i] = ChunkText{Ordinal: int(r.Ordinal), Text: r.Text}
		}

		if err := d.store.Version(ctx, page.URL, page.ReviewHash, indexHash, planned, texts); err != nil {
			return "", err
		}

		// Its old facts may have gone stale, whatever the new version gives. Told
		// once: a page tried again after a failure was told of then.
		if !d.failedBefore(page.URL) {
			d.noteDigested(page.URL)
		}
	}

	for _, p := range passages {
		if n := holding(rows, p); n >= 0 && !slices.Contains(ordinals, n) {
			ordinals = append(ordinals, n)
		}
	}

	if ordinals == nil && passages == nil {
		ordinals = planned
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

	if err := d.store.SaveChunk(ctx, url, indexHash, dg); err != nil {
		return err
	}

	d.noteDigested(url)

	return nil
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

// planRows selects ordinals to digest for a page, trimming trailing
// bibliography/back-matter chunks on long documents so the final forced slot
// lands on substantive body text instead of reference lists.
func planRows(rows []vectorstore.Row, most int) []int {
	if len(rows) == 0 {
		return nil
	}

	if len(rows) <= most {
		out := make([]int, len(rows))
		for i, r := range rows {
			out[i] = int(r.Ordinal)
		}
		return out
	}

	end := len(rows)
	for end > 0 && looksLikeBackMatter(rows[end-1].Text) {
		end--
	}
	if end == 0 {
		end = len(rows)
	}

	picked := Plan(end, most)
	out := make([]int, len(picked))
	for i, idx := range picked {
		out[i] = int(rows[idx].Ordinal)
	}

	return out
}

var (
	reBracketRef   = regexp.MustCompile(`(?m)(?:^|\s)\[\d{1,3}\]\s`)
	reCitationYear = regexp.MustCompile(`(?:\((?:19|20)\d{2}[a-z]?\)|,\s*(?:19|20)\d{2}[.;])`)
)

var backMatterHeadings = map[string]bool{
	"references":                 true,
	"bibliography":               true,
	"works cited":                true,
	"cited works":                true,
	"reference list":             true,
	"further reading":            true,
	"selected bibliography":      true,
	"literature cited":           true,
	"acknowledgments":            true,
	"acknowledgements":           true,
	"declaration of originality": true,
	"ethics declaration":         true,
	"declaration of authorship":  true,
	"statement of originality":   true,
	"statutory declaration":      true,
	"plagiarism declaration":     true,
	"author declarations":        true,
	"conflict of interest":       true,
	"conflicts of interest":      true,
	"competing interests":        true,
	"список литературы":          true,
	"список использованной литературы": true,
	"библиография":                     true,
	"библиографический список":         true,
	"использованная литература":        true,
	"благодарности":                    true,
}

var bibMarkerTokens = []string{
	"et al.",
	"doi:",
	"doi.org/",
	"isbn",
	"issn",
	"arxiv:",
	" pp.",
	" vol.",
	"university press",
	"journal of ",
	"proceedings of ",
	"http://",
	"https://",
	"изд-во",
}

func looksLikeBackMatter(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}

	// Check for an explicit back-matter section heading near the start of the chunk.
	headLimit := max(len(trimmed)/4, 120)
	offset := 0
	for line := range strings.SplitSeq(trimmed, "\n") {
		if offset > headLimit {
			break
		}
		norm := normalizeHeading(line)
		if norm != "" && len(norm) <= 60 && backMatterHeadings[norm] {
			return true
		}
		offset += len(line) + 1
	}

	// Catch continuation chunks inside multi-chunk reference lists without a heading.
	bracketRefs := len(reBracketRef.FindAllStringIndex(trimmed, -1))
	years := len(reCitationYear.FindAllStringIndex(trimmed, -1))

	lower := strings.ToLower(trimmed)
	bibTokens := 0
	for _, tok := range bibMarkerTokens {
		bibTokens += strings.Count(lower, tok)
	}

	return (bracketRefs >= 4 && (years >= 3 || bibTokens >= 2)) ||
		(bibTokens >= 4 && years >= 4) ||
		(years >= 6 && bibTokens >= 2)
}

func normalizeHeading(line string) string {
	s := strings.ToLower(strings.TrimSpace(line))
	s = strings.TrimLeft(s, "#*-—–• \t")
	// Strip leading numeric section prefix like "7." or "7.2 "
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.' || s[i] == ')') {
		i++
	}
	if i > 0 && i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		s = strings.TrimSpace(s[i:])
	}
	s = strings.TrimRight(s, ":.#* \t")
	return strings.Join(strings.Fields(s), " ")
}
