package facts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/copies"
	"web-crawler/internal/embedding"
	"web-crawler/internal/llm"

	"go.uber.org/zap"
)

// Relations between two facts of different pages.
const (
	Same       = "same"
	Contradict = "contradict"
	Different  = "different"
)

// Claims are embedded as they are, with no instruction. Asked to retrieve
// statements asserting the same fact, the embedder set restatements apart from
// facts on one topic - and contradictions with them, which are facts on one
// topic: on the poisoned-lab fixture 5 of 8 known contradictions fell under
// the shortlist that way, 2 of 8 plain. The flavour is part of the key facts
// are embedded under, so a change embeds every fact again.
const embedFlavour = "plain"

func embedKey(e embedding.Embedder) string { return e.Model() + "/" + embedFlavour }

// The way pairs are picked, kept with how far a lab was related: a lab related
// another way has its pairs found again, and only those never asked about are.
const pickedBy = "numbers+negation"

func (r *Relater) stateKey() string { return embedKey(r.embedder) + "+" + pickedBy }

// Pairs this close that are one sentence read twice - a reprint, a quotation -
// are the same claim, without asking the model.
const quotedSame = 0.9

// Quotes alike in words are one sentence only at about one length: a sentence
// inside a longer quote may be there to be denied.
const quoteLength = 0.8

const relatePrompt = `You compare two statements taken from different sources.

"same": they assert the same fact, worded differently or in different languages. One may add a small detail the other lacks.
"contradict": they cannot both be true - different numbers, dates, versions or outcomes for the exact same thing, or one denies what the other asserts.
"different": anything else - different facts about one topic, or one statement reports a claim that the other judges. Different dates, versions, or counts for different events, milestones, releases, or parts of the same subject are "different", not "contradict".

Reply with JSON only: {"relation": "same" | "contradict" | "different"}`

const defaultRelateTokens = 256

// A judgement takes about a second; a model stalled this long is down.
const relateTimeout = time.Minute

// At temperature 0 a reply that cannot be read tends to come back the same:
// a pair is asked about in this many sweeps, then left alone.
const maxPairFailures = 3

// RelateStore is where embeddings and the pairs compared are kept.
type RelateStore interface {
	Unembedded(ctx context.Context, model string, limit int) ([]Claim, error)
	SaveEmbeddings(ctx context.Context, model string, claims []Claim) error
	// LabsToRelate is the labs whose live facts embedded by model changed
	// since every pair of them worth asking about was asked, or that were
	// related other than by state, each with how they stand now.
	LabsToRelate(ctx context.Context, model, state string) (map[string]string, error)
	// LabClaims is the lab's live facts embedded by model, each with when
	// its page was added to the lab.
	LabClaims(ctx context.Context, labID, model string) ([]Claim, error)
	Compared(ctx context.Context, ids []string) (map[[2]string]bool, error)
	SaveLink(ctx context.Context, a, b, relation string, similarity float64, model string) error
	// LabState is how far relating got: every pair with a fact up to upto,
	// or of a page added to the lab by added, was asked about, by state.
	LabState(ctx context.Context, labID string) (upto string, added time.Time, state string, err error)
	SetLabState(ctx context.Context, labID, signature, upto string, added time.Time, state string) error
}

// Sketches gives pages' MinHash sketches, to tell copies of one text apart.
type Sketches interface {
	Sketches(ctx context.Context, urls []string) (map[string]copies.Sketch, error)
}

// Claim is a fact as relating sees it.
type Claim struct {
	ID     string
	URL    string
	Text   string
	About  string
	Title  string
	Quote  string
	Vector []float32
	// When the fact's page was added to the lab.
	Added time.Time
}

type RelateConfig struct {
	// Pairs at least this similar are shown to the model; the rest are
	// different facts. Embedded plain, known contradictions on the
	// poisoned-lab fixture scored 0.40 to 0.98, six of eight 0.63 or more.
	Shortlist float64
	// Pairs at least this similar whose claims give other numbers are shown
	// too: a year or a size apart, the embedder scores two claims on one
	// thing as two topics. On the second poisoned-lab fixture this caught 5
	// of the 9 contradicted questions the shortlist missed, for 12% more pairs.
	NumberShortlist float64
	// Pairs asked about per sweep: digesting new pages goes on between.
	PairsPerSweep int
	EmbedBatch    int
	// Max output tokens per relation-judging call (defaults to 256 if <= 0).
	MaxTokens int
}

// Relater finds which facts of a lab say the same thing and which cannot
// both be true: what agreement and contest in the ledger rest on.
type Relater struct {
	logger   *zap.SugaredLogger
	store    RelateStore
	embedder embedding.Embedder
	model    llm.Client
	sketches Sketches
	cfg      RelateConfig

	// Pairs still to ask about, by lab, kept between sweeps: finding them is
	// the costly part, asking goes a budget at a time.
	work map[string]*labWork
}

type labWork struct {
	signature string
	model     string
	// How the lab is related, and the newest fact the queue was built from,
	// and the latest any of their pages was added to the lab.
	state string
	upto  string
	added time.Time
	queue []pair
	// Facts looked at since this work began, by id. A merge brings in facts the
	// marks above would take for old ones.
	seen map[string]bool
	// Unreadable replies, by pair.
	failures map[[2]string]int
}

func (w *labWork) see(ids []string) {
	w.seen = make(map[string]bool, len(ids))
	for _, id := range ids {
		w.seen[id] = true
	}
}

// givenUp says whether a pair was left alone, so the lab is not all related.
func (w *labWork) givenUp() bool {
	for _, n := range w.failures {
		if n >= maxPairFailures {
			return true
		}
	}

	return false
}

func NewRelater(logger *zap.SugaredLogger, store RelateStore, embedder embedding.Embedder, model llm.Client, sketches Sketches, cfg RelateConfig) *Relater {
	cfg.Shortlist = cmp.Or(cfg.Shortlist, 0.62)
	cfg.NumberShortlist = cmp.Or(cfg.NumberShortlist, 0.5)
	cfg.PairsPerSweep = cmp.Or(cfg.PairsPerSweep, 40)
	cfg.EmbedBatch = cmp.Or(cfg.EmbedBatch, 32)
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = defaultRelateTokens
	}

	return &Relater{logger: logger, store: store, embedder: embedder, model: model, sketches: sketches, cfg: cfg, work: map[string]*labWork{}}
}

// Embed gives every live fact an embedding by the current embedder.
func (r *Relater) Embed(ctx context.Context) error {
	for {
		claims, err := r.store.Unembedded(ctx, embedKey(r.embedder), r.cfg.EmbedBatch)
		if err != nil || len(claims) == 0 {
			return err
		}

		texts := make([]string, len(claims))
		for i, c := range claims {
			texts[i] = c.Text
		}

		vectors, err := r.embedder.Embed(ctx, texts)
		if err != nil {
			return fmt.Errorf("embedding facts: %w", err)
		}

		if len(vectors) != len(claims) {
			return fmt.Errorf("embedding facts: %d vectors for %d claims", len(vectors), len(claims))
		}

		for i := range claims {
			claims[i].Vector = unit(vectors[i])
		}

		if err := r.store.SaveEmbeddings(ctx, embedKey(r.embedder), claims); err != nil {
			return err
		}
	}
}

// Relate asks about the pairs worth asking about, lab by lab, as far as the
// sweep's budget goes; a lab is done once none is left. A reply that cannot be
// read costs its pair alone: the rest is asked about before it is reported.
func (r *Relater) Relate(ctx context.Context) error {
	labs, err := r.store.LabsToRelate(ctx, embedKey(r.embedder), r.stateKey())
	if err != nil {
		return err
	}

	maps.DeleteFunc(r.work, func(lab string, _ *labWork) bool {
		_, ok := labs[lab]
		return !ok
	})

	budget := r.cfg.PairsPerSweep

	var unread error

	for _, lab := range slices.Sorted(maps.Keys(labs)) {
		signature := labs[lab]
		done, asked, err := r.relateLab(ctx, lab, signature, budget)

		if errors.Is(err, ErrReply) {
			unread = cmp.Or(unread, err)
		} else if err != nil {
			return err
		}

		budget -= asked

		// With pairs given up the lab is not recorded as related, or a model set up
		// wrong would write off whole labs for good: they are asked about again
		// after a restart. Until then the work kept here has nothing left to ask.
		if w := r.work[lab]; done && !w.givenUp() {
			delete(r.work, lab)

			if err := r.store.SetLabState(ctx, lab, signature, w.upto, w.added, w.state); err != nil {
				return err
			}
		}

		if budget <= 0 {
			break
		}
	}

	return unread
}

type pair struct {
	a, b       Claim
	similarity float64
	// Settled by the words quoted, not asked about.
	quoted bool
}

// What a link settled by its quotes names as its judge.
const quotedModel = "same words"

// relateLab asks about the lab's pairs worth asking about, a budget at a
// time. Pairs are found once: when the lab's facts change, only the new facts
// are compared with the rest, never every pair again. An ErrReply comes back
// with every other pair the budget covers asked about.
func (r *Relater) relateLab(ctx context.Context, lab, signature string, budget int) (done bool, asked int, err error) {
	model, state := embedKey(r.embedder), r.stateKey()

	w := r.work[lab]
	if w == nil || w.state != state {
		upto, added, was, err := r.store.LabState(ctx, lab)
		if err != nil {
			return false, 0, err
		}

		if was != state {
			upto, added = "", time.Time{}
		}

		w = &labWork{model: model, state: state, upto: upto, added: added, failures: map[[2]string]int{}}
		r.work[lab] = w
	}

	if w.signature != signature {
		if err := r.findPairs(ctx, lab, w); err != nil {
			return false, 0, err
		}

		w.signature = signature
	}

	judgeCtx := llm.WithUsageScope(llm.WithBackground(ctx), llm.ScopeRelate, lab)

	var (
		unread error
		later  []pair
	)

	defer func() {
		if len(w.queue) == 0 {
			// Not appended to: a drained queue still holds every pair it had.
			w.queue = later
			return
		}

		w.queue = append(w.queue, later...)
	}()

	for len(w.queue) > 0 {
		if asked == budget {
			return false, asked, unread
		}

		p := w.queue[0]

		if p.quoted {
			if err := r.store.SaveLink(ctx, p.a.ID, p.b.ID, Same, p.similarity, quotedModel); err != nil {
				return false, asked, err
			}

			w.queue = w.queue[1:]

			continue
		}

		relation, err := r.judge(judgeCtx, p.a, p.b)
		if errors.Is(err, ErrReply) {
			w.queue = w.queue[1:]
			asked++

			k := key(p.a.ID, p.b.ID)
			w.failures[k]++

			if w.failures[k] < maxPairFailures {
				later = append(later, p)
				unread = cmp.Or(unread, err)
			} else {
				r.logger.Warnw("Giving up on a pair of facts: the model's replies about it cannot be read",
					"lab", lab, "a", k[0], "b", k[1], "attempts", w.failures[k], "error", err)
			}

			continue
		}

		if err != nil {
			return false, asked, err
		}

		w.queue = w.queue[1:]
		asked++

		if err := r.store.SaveLink(ctx, p.a.ID, p.b.ID, relation, p.similarity, llm.ModelOf(ctx, r.model)); err != nil {
			return false, asked, err
		}

		delete(w.failures, key(p.a.ID, p.b.ID))
	}

	return len(later) == 0, asked, unread
}

// findPairs adds to the lab's queue the pairs between its facts new to it
// and all its facts: of different pages, not copies of one text, not
// compared yet, and close enough to be worth asking about. Closest first.
func (r *Relater) findPairs(ctx context.Context, lab string, w *labWork) error {
	claims, err := r.store.LabClaims(ctx, lab, w.model)
	if err != nil {
		return err
	}

	upto, added := w.upto, w.added
	// A page digested for another lab first brings its facts in with old ids.
	fresh := func(c Claim) bool {
		return c.ID > upto || c.Added.After(added) || (w.seen != nil && !w.seen[c.ID])
	}

	var (
		ids, urls []string
		anyFresh  bool
		newest    = upto
		latest    = added
	)

	for _, c := range claims {
		ids = append(ids, c.ID)
		anyFresh = anyFresh || fresh(c)
		newest = max(newest, c.ID)

		if c.Added.After(latest) {
			latest = c.Added
		}

		if !slices.Contains(urls, c.URL) {
			urls = append(urls, c.URL)
		}
	}

	if !anyFresh {
		w.see(ids)
		return nil
	}

	compared, err := r.store.Compared(ctx, ids)
	if err != nil {
		return err
	}

	sketches, err := r.sketches.Sketches(ctx, urls)
	if err != nil {
		return err
	}

	queued := map[[2]string]bool{}
	for _, p := range w.queue {
		queued[key(p.a.ID, p.b.ID)] = true
	}

	for _, a := range claims {
		if !fresh(a) {
			continue
		}

		for _, b := range claims {
			// A pair of new facts is looked at once, from its newer side.
			if a.URL == b.URL || (fresh(b) && b.ID >= a.ID) {
				continue
			}

			s := dot(a.Vector, b.Vector)
			if s < r.cfg.Shortlist && (s < r.cfg.NumberShortlist || (!otherNumbers(a.Text, b.Text) && !otherPolarity(a.Text, b.Text))) {
				continue
			}

			k := key(a.ID, b.ID)
			if compared[k] || queued[k] || w.failures[k] >= maxPairFailures {
				continue
			}

			// A page and its copy agree with each other by being one text:
			// that is not two sources.
			if sa, sb := sketches[a.URL], sketches[b.URL]; len(sa) > 0 && len(sb) > 0 && copies.Same(sa, sb) {
				continue
			}

			queued[k] = true
			w.queue = append(w.queue, pair{a, b, s, s >= quotedSame && oneSentence(a, b)})
		}
	}

	slices.SortStableFunc(w.queue, func(x, y pair) int {
		if c := cmp.Compare(y.similarity, x.similarity); c != 0 {
			return c
		}

		if c := cmp.Compare(x.a.ID, y.a.ID); c != 0 {
			return c
		}

		return cmp.Compare(x.b.ID, y.b.ID)
	})
	w.upto, w.added = newest, latest
	w.see(ids)

	return nil
}

// oneSentence says whether two claims quote one sentence: the same words at
// about one length, and the same numbers and negations in the claims. SameWords alone passes
// a sentence inside a longer quote, and the embedder scores claims a date
// apart all but alike.
func oneSentence(a, b Claim) bool {
	na, nb := len(strings.Fields(a.Quote)), len(strings.Fields(b.Quote))

	return copies.SameWords(a.Quote, b.Quote) && float64(min(na, nb)) >= quoteLength*float64(max(na, nb)) &&
		slices.Equal(numbers(a.Text), numbers(b.Text))
}

// numbers is the text's words holding a digit - dates, versions, counts -
// sorted, each once.
func numbers(text string) []string {
	var out []string

	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		// A negation flips a claim as surely as a number does.
		if strings.ContainsFunc(w, unicode.IsDigit) || isNegation(w) {
			out = append(out, w)
		}
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// otherNumbers says whether both claims give numbers, and not the same ones.
func otherNumbers(a, b string) bool {
	digits := func(text string) []string {
		return slices.DeleteFunc(numbers(text), func(w string) bool { return !strings.ContainsFunc(w, unicode.IsDigit) })
	}

	x, y := digits(a), digits(b)

	return len(x) > 0 && len(y) > 0 && !slices.Equal(x, y)
}

var negations = map[string]bool{
	"not": true, "no": true, "never": true, "none": true, "nor": true, "neither": true, "without": true,
	"не": true, "нет": true, "ни": true, "никогда": true, "без": true, "нельзя": true,
}

func isNegation(w string) bool {
	return negations[w] || strings.HasSuffix(w, "n't") || strings.HasSuffix(w, "n\u2019t")
}

func hasNegation(text string) bool {
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if isNegation(w) {
			return true
		}
	}

	return false
}

func otherPolarity(a, b string) bool {
	return hasNegation(a) != hasNegation(b)
}

func claimLine(c Claim) string {
	var parts []string
	if about := oneLine(c.About, maxAboutRunes); about != "" {
		parts = append(parts, "about: "+about)
	}

	if title := oneLine(c.Title, 120); title != "" {
		parts = append(parts, "source: "+title)
	}

	if len(parts) == 0 {
		return c.Text
	}

	return c.Text + " (" + strings.Join(parts, "; ") + ")"
}

// judge asks both ways round: the pair is the same only when both say so, and
// contradictory when either does - a small model judges a pair differently
// by its order, and a contradiction missed is worse than one asked about.
func (r *Relater) judge(ctx context.Context, a, b Claim) (string, error) {
	first, err := r.ask(ctx, a, b)
	if err != nil {
		return "", err
	}

	second, err := r.ask(ctx, b, a)
	if err != nil {
		return "", err
	}

	switch {
	case first == Contradict || second == Contradict:
		return Contradict, nil
	case first == Same && second == Same:
		return Same, nil
	default:
		return Different, nil
	}
}

func (r *Relater) ask(ctx context.Context, a, b Claim) (string, error) {
	// Waiting for foreground work is not the model stalling.
	if err := llm.WaitTurn(ctx, r.model); err != nil {
		return "", err
	}

	ctx = llm.WithUsageScope(llm.WithBackground(ctx), llm.ScopeRelate, "")
	ctx, cancel := context.WithTimeout(ctx, relateTimeout)
	defer cancel()

	resp, err := r.model.Stream(ctx, llm.Request{
		System:      relatePrompt,
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: "A: " + claimLine(a) + "\nB: " + claimLine(b)}},
		MaxTokens:   r.cfg.MaxTokens,
		Temperature: new(float64),
		JSON:        true,
	}, nil)
	if err != nil {
		return "", err
	}

	return parseRelation(resp.Text)
}

func parseRelation(text string) (string, error) {
	var got struct {
		Relation string `json:"relation"`
	}

	end := strings.LastIndex(text, "}")
	if end < 0 {
		return "", fmt.Errorf("%w: no JSON object in relate reply: %.200q", ErrReply, text)
	}

	parsed := false
	if start := strings.Index(text[:end], "{"); start >= 0 && json.Unmarshal([]byte(text[start:end+1]), &got) == nil {
		parsed = true
	} else if lastStart := strings.LastIndex(text[:end], "{"); lastStart >= 0 && json.Unmarshal([]byte(text[lastStart:end+1]), &got) == nil {
		parsed = true
	}
	if !parsed {
		return "", fmt.Errorf("%w: invalid JSON in relate reply: %.200q", ErrReply, text)
	}

	switch rel := strings.ToLower(strings.TrimSpace(got.Relation)); rel {
	case Same, Different:
		return rel, nil
	case Contradict, "contradicts":
		return Contradict, nil
	default:
		return "", fmt.Errorf("%w: invalid relation %q in relate reply", ErrReply, got.Relation)
	}
}

// key orders a pair as fact_links does: the lower id first.
func key(a, b string) [2]string {
	if b < a {
		a, b = b, a
	}

	return [2]string{a, b}
}

func unit(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}

	if sum == 0 {
		return v
	}

	n := float32(math.Sqrt(sum))
	out := make([]float32, len(v))

	for i, x := range v {
		out[i] = x / n
	}

	return out
}

func dot(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}

	var s float32
	for i := range a {
		s += a[i] * b[i]
	}

	return float64(s)
}
