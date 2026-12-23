package facts

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/copies"
	"web-crawler/internal/llm"

	"go.uber.org/zap"
)

type memRelate struct {
	claims []Claim
	links  map[[2]string]string
	states map[string]string
	uptos  map[string]string
	added  map[string]time.Time
	// How each lab was related.
	how   map[string]string
	loads int
}

func (m *memRelate) LabState(_ context.Context, lab string) (string, time.Time, string, error) {
	return m.uptos[lab], m.added[lab], m.how[lab], nil
}

func (m *memRelate) Unembedded(_ context.Context, _ string, limit int) ([]Claim, error) {
	var out []Claim
	for _, c := range m.claims {
		if c.Vector == nil && len(out) < limit {
			out = append(out, Claim{ID: c.ID, URL: c.URL, Text: c.Text})
		}
	}

	return out, nil
}

func (m *memRelate) SaveEmbeddings(_ context.Context, _ string, claims []Claim) error {
	for _, c := range claims {
		for i := range m.claims {
			if m.claims[i].ID == c.ID {
				m.claims[i].Vector = c.Vector
			}
		}
	}

	return nil
}

func (m *memRelate) signature() string {
	newest := ""
	for _, c := range m.claims {
		newest = max(newest, c.ID)
	}

	return fmt.Sprint(len(m.claims), ":", newest)
}

func (m *memRelate) LabsToRelate(_ context.Context, _, state string) (map[string]string, error) {
	if m.states["lab"] == m.signature() && m.how["lab"] == state {
		return map[string]string{}, nil
	}

	return map[string]string{"lab": m.signature()}, nil
}

func (m *memRelate) LabClaims(context.Context, string, string) ([]Claim, error) {
	m.loads++
	return m.claims, nil
}

func (m *memRelate) Compared(context.Context, []string) (map[[2]string]bool, error) {
	out := map[[2]string]bool{}
	for k := range m.links {
		out[k] = true
	}

	return out, nil
}

func (m *memRelate) SaveLink(_ context.Context, a, b, relation string, _ float64, _ string) error {
	m.links[key(a, b)] = relation
	return nil
}

func (m *memRelate) SetLabState(_ context.Context, lab, signature, upto string, added time.Time, state string) error {
	m.states[lab] = signature

	if m.uptos == nil {
		m.uptos, m.added, m.how = map[string]string{}, map[string]time.Time{}, map[string]string{}
	}

	m.uptos[lab], m.added[lab], m.how[lab] = upto, added, state

	return nil
}

// Each claim's vector is set by the first word of its text, so the test says
// which claims are close: "chiefs …" and "chiefs …" are, "banana …" is not.
type wordEmbedder struct{ calls int }

func (e *wordEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	e.calls++
	out := make([][]float32, len(texts))

	for i, t := range texts {
		t = strings.TrimPrefix(t, findInstruction)
		v := []float32{0, 0, 0}
		switch strings.Fields(t)[0] {
		case "chiefs":
			v = []float32{1, 0.1, 0}
		case "banana":
			v = []float32{0, 1, 0}
		// 0.55 alike: one topic, worded apart.
		case "lake":
			v = []float32{1, 0, 0}
		case "loch":
			v = []float32{0.55, 0.835, 0}
		default:
			v = []float32{0, 0, 1}
		}

		out[i] = v
	}

	return out, nil
}

func (*wordEmbedder) Model() string { return "words" }

type judge struct {
	asked     []string
	system    string
	maxTokens int
	reply     string
	err       error
}

func (j *judge) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	if j.err != nil {
		return llm.Response{}, j.err
	}

	j.system = req.System
	j.maxTokens = req.MaxTokens
	q := req.Messages[0].Content
	j.asked = append(j.asked, q)

	if j.reply != "" {
		return llm.Response{Text: j.reply}, nil
	}

	switch {
	case strings.Contains(q, "A: chiefs compete") && strings.Contains(q, "B: chiefs rival"):
		return llm.Response{Text: `{"relation":"same"}`}, nil
	case strings.Contains(q, "B: chiefs compete") && strings.Contains(q, "A: chiefs rival"):
		return llm.Response{Text: `sure: {"relation": "Same"}`}, nil
	case strings.Contains(q, "chiefs never"):
		// One way round only: a contradiction seen once is a contradiction.
		if strings.HasPrefix(q, "A: chiefs never") {
			return llm.Response{Text: `{"relation":"contradict"}`}, nil
		}

		return llm.Response{Text: `{"relation":"different"}`}, nil
	}

	return llm.Response{Text: `{"relation":"different"}`}, nil
}

func (*judge) Model() string { return "small" }

type noSketches map[string]copies.Sketch

func (s noSketches) Sketches(context.Context, []string) (map[string]copies.Sketch, error) {
	return s, nil
}

func TestFactsOfDifferentPagesAreComparedOnceAndBothWays(t *testing.T) {
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs compete with the state"},
		{ID: "2", URL: "b", Text: "chiefs rival the state"},
		{ID: "3", URL: "c", Text: "chiefs never compete with the state"},
		{ID: "4", URL: "a", Text: "chiefs again on page a"},
		{ID: "5", URL: "d", Text: "banana prices rose"},
	}}
	model := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{Shortlist: 0.7, EmbedBatch: 2})
	ctx := context.Background()

	if err := r.Embed(ctx); err != nil {
		t.Fatal(err)
	}

	for _, c := range store.claims {
		if len(c.Vector) != 3 {
			t.Fatalf("not embedded: %+v", c)
		}
	}

	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	want := map[[2]string]string{{"1", "2"}: Same, {"1", "3"}: Contradict, {"2", "3"}: Contradict, {"2", "4"}: Different, {"3", "4"}: Contradict}
	if len(store.links) != len(want) {
		t.Errorf("links %v, want %v: facts of one page are never compared, nor ones far apart", store.links, want)
	}

	for k, v := range want {
		if store.links[k] != v {
			t.Errorf("%v: %q, want %q", k, store.links[k], v)
		}
	}

	if store.states["lab"] != store.signature() || store.uptos["lab"] != "5" || len(model.asked) != 2*len(want) {
		t.Errorf("state %v, %d asked", store.states, len(model.asked))
	}

	// Done: nothing is asked again.
	model.asked = nil
	if err := r.Relate(ctx); err != nil || len(model.asked) != 0 {
		t.Errorf("asked again: %v %v", model.asked, err)
	}

	// A new fact is compared with the others alone, never the old pairs again.
	store.claims = append(store.claims, Claim{ID: "6", URL: "e", Text: "chiefs rival the state again"})
	_ = r.Embed(ctx)
	model.asked = nil

	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	for _, q := range model.asked {
		if !strings.Contains(q, "again") {
			t.Errorf("an old pair asked about again: %q", q)
		}
	}

	if len(model.asked) != 2*4 || store.uptos["lab"] != "6" {
		t.Errorf("asked %d, upto %q: the new fact against the four close facts of other pages", len(model.asked), store.uptos["lab"])
	}
}

func TestPairsAreFoundOnceAndAskedABudgetAtATime(t *testing.T) {
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs compete"}, {ID: "2", URL: "b", Text: "chiefs rival"}, {ID: "3", URL: "c", Text: "chiefs never"},
		{ID: "4", URL: "d", Text: "chiefs again"}}}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{Shortlist: 0.7, PairsPerSweep: 2})
	ctx := context.Background()

	_ = r.Embed(ctx)
	for range 3 {
		if err := r.Relate(ctx); err != nil {
			t.Fatal(err)
		}
	}

	if len(store.links) != 6 || store.loads != 1 || store.states["lab"] == "" {
		t.Errorf("links %d, claims loaded %d times, state %q: six pairs, found once, asked two a sweep", len(store.links), store.loads, store.states["lab"])
	}
}

func TestComparingStopsAtTheBudgetAndWhenTheModelIsDown(t *testing.T) {
	claims := []Claim{{ID: "1", URL: "a", Text: "chiefs compete"}, {ID: "2", URL: "b", Text: "chiefs rival"}, {ID: "3", URL: "c", Text: "chiefs never"}}
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: slices.Clone(claims)}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{Shortlist: 0.7, PairsPerSweep: 2})
	ctx := context.Background()

	_ = r.Embed(ctx)
	if err := r.Relate(ctx); err != nil || len(store.links) != 2 || store.states["lab"] != "" {
		t.Errorf("first sweep: %v, %v, %v", err, store.links, store.states)
	}

	if err := r.Relate(ctx); err != nil || len(store.links) != 3 || store.states["lab"] != store.signature() {
		t.Errorf("second sweep: %v, %v, %v", err, store.links, store.states)
	}

	down := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: slices.Clone(claims)}
	r = NewRelater(zap.NewNop().Sugar(), down, &wordEmbedder{}, &judge{err: errors.New("connection refused")}, noSketches{}, RelateConfig{Shortlist: 0.7})
	_ = r.Embed(ctx)

	if err := r.Relate(ctx); err == nil || len(down.links) != 0 || down.states["lab"] != "" {
		t.Errorf("model down: %v, %v, %v", err, down.links, down.states)
	}
}

func TestACopyOfAPageDoesNotAgreeWithIt(t *testing.T) {
	sketch := make(copies.Sketch, 64)
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs compete with the state"},
		{ID: "2", URL: "mirror", Text: "chiefs rival the state"},
	}}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &judge{}, noSketches{"a": sketch, "mirror": sketch}, RelateConfig{Shortlist: 0.7})

	_ = r.Embed(context.Background())
	if err := r.Relate(context.Background()); err != nil || len(store.links) != 0 {
		t.Errorf("a page and its copy compared: %v %v", store.links, err)
	}
}

func TestAJudgmentThatGaveWayIsNotRecordedAndIsAskedAgain(t *testing.T) {
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs compete with the state"}, {ID: "2", URL: "b", Text: "chiefs rival the state"}}}
	model := &judge{err: llm.ErrYielded}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{Shortlist: 0.7})
	ctx := context.Background()

	_ = r.Embed(ctx)
	if err := r.Relate(ctx); !errors.Is(err, llm.ErrYielded) || len(store.links) != 0 || store.states["lab"] != "" {
		t.Errorf("%v, links %v, state %v: a judgment that gave way is recorded", err, store.links, store.states)
	}

	model.err = nil
	if err := r.Relate(ctx); err != nil || store.links[key("1", "2")] != Same || store.states["lab"] != store.signature() {
		t.Errorf("%v, links %v, state %v: the pair was not asked again", err, store.links, store.states)
	}
}

func TestOneSentenceOnTwoPagesIsTheSameClaimWithoutAskingTheModel(t *testing.T) {
	quote := "Chiefs compete with the state for the loyalty of villages far from the capital."
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs compete with the state", Quote: quote},
		{ID: "2", URL: "reprint", Text: "chiefs compete with the state for villages", Quote: "  " + quote},
		{ID: "3", URL: "b", Text: "chiefs rival the state", Quote: "Chiefs rival the state everywhere they can, it is said."},
	}}
	j := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, j, noSketches{}, RelateConfig{Shortlist: 0.7})

	_ = r.Embed(context.Background())
	if err := r.Relate(context.Background()); err != nil {
		t.Fatal(err)
	}

	if store.links[key("1", "2")] != Same || store.links[key("1", "3")] != Same || store.links[key("2", "3")] != Same {
		t.Errorf("links %v", store.links)
	}

	for _, q := range j.asked {
		if strings.Contains(q, "for villages") && strings.Contains(q, "A: chiefs compete with the state\n") {
			t.Errorf("a pair quoting one sentence was asked about:\n%s", q)
		}
	}

	if len(j.asked) != 4 {
		t.Errorf("%d questions, want 4: two pairs asked both ways, the quoted one not at all", len(j.asked))
	}
}

func TestAContradictionQuotingTheOthersSentenceInsideItsOwnIsAskedAbout(t *testing.T) {
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs met the governor in 1911", Quote: "Chiefs met the governor in 1911 at the old fort by the river."},
		{ID: "2", URL: "b", Text: "chiefs never met the governor in 1911",
			Quote: "Several write-ups say chiefs met the governor in 1911 at the old fort by the river. The archive shows they never did."},
	}}
	j := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, j, noSketches{}, RelateConfig{Shortlist: 0.7})

	_ = r.Embed(context.Background())
	if err := r.Relate(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(j.asked) != 2 || store.links[key("1", "2")] != Contradict {
		t.Errorf("asked %d, link %q: a quote held inside a longer one was taken for the same sentence", len(j.asked), store.links[key("1", "2")])
	}
}

func TestClaimsQuotingOneSentenceWithOtherNumbersAreAskedAbout(t *testing.T) {
	quote := "Chiefs met the governor in 1911, and again in 1927 at the old fort."
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs first met the governor in 1911", Quote: quote},
		{ID: "2", URL: "b", Text: "chiefs first met the governor in 1927", Quote: quote},
	}}
	j := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, j, noSketches{}, RelateConfig{Shortlist: 0.7})

	_ = r.Embed(context.Background())
	if err := r.Relate(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(j.asked) != 2 || store.links[key("1", "2")] == Same {
		t.Errorf("asked %d, link %q: claims a date apart were taken for one", len(j.asked), store.links[key("1", "2")])
	}
}

func TestClaimsQuotingOneSentenceOneDenyingItAreAskedAbout(t *testing.T) {
	quote := "Chiefs met the governor at the old fort on the river every spring."
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs met the governor at the fort", Quote: quote},
		{ID: "2", URL: "b", Text: "chiefs never met the governor at the fort", Quote: quote},
	}}
	j := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, j, noSketches{}, RelateConfig{Shortlist: 0.7})

	_ = r.Embed(context.Background())
	if err := r.Relate(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(j.asked) != 2 {
		t.Errorf("asked %d: a claim and its denial were taken for one", len(j.asked))
	}
}

func TestAFactWhosePageJoinedTheLabSinceItWasRelatedIsComparedThoughItsIDIsOld(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "2", URL: "b", Text: "chiefs compete with the state", Added: day},
	}}
	j := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, j, noSketches{}, RelateConfig{Shortlist: 0.7})
	ctx := context.Background()

	_ = r.Embed(ctx)
	if err := r.Relate(ctx); err != nil || store.uptos["lab"] != "2" || !store.added["lab"].Equal(day) {
		t.Fatalf("%v, state %v %v", err, store.uptos, store.added)
	}

	store.claims = append(store.claims, Claim{ID: "1", URL: "a", Text: "chiefs never compete with the state", Added: day.Add(time.Hour)})
	_ = r.Embed(ctx)

	if err := r.Relate(ctx); err != nil || store.links[key("1", "2")] != Contradict || !store.added["lab"].Equal(day.Add(time.Hour)) {
		t.Errorf("%v, links %v, added %v: a page that joined late was not compared", err, store.links, store.added["lab"])
	}
}

func TestClaimsOnOneThingGivingOtherNumbersAreAskedAboutThoughLessAlike(t *testing.T) {
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "lake is 46 m deep"},
		{ID: "2", URL: "b", Text: "loch deepest point 71 m"},
		{ID: "3", URL: "c", Text: "loch deepest point 46 m"},
		{ID: "4", URL: "d", Text: "lake is deep"},
	}}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{})
	ctx := context.Background()

	_ = r.Embed(ctx)
	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	// 1-3 give one number, 3-4 and 2-4 not both a number: the embedder is right
	// to call them apart. 2-3 and 1-4 are alike outright.
	want := [][2]string{{"1", "2"}, {"2", "3"}, {"1", "4"}}
	if len(store.links) != len(want) {
		t.Errorf("asked about %v, want %v", store.links, want)
	}

	for _, k := range want {
		if _, ok := store.links[key(k[0], k[1])]; !ok {
			t.Errorf("%v not asked about", k)
		}
	}
}

func TestALabRelatedAnotherWayHasOnlyItsNewPairsAskedAbout(t *testing.T) {
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "lake is 46 m deep"},
		{ID: "2", URL: "b", Text: "loch deepest point 71 m"},
		{ID: "3", URL: "c", Text: "lake has 46 m depth"},
	}}
	ctx := context.Background()
	old := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{NumberShortlist: 0.99})

	_ = old.Embed(ctx)
	if err := old.Relate(ctx); err != nil || len(store.links) != 1 {
		t.Fatalf("%v, links %v", err, store.links)
	}

	store.how["lab"] = "words/plain"
	model := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{})

	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	if len(model.asked) != 2*2 || len(store.links) != 3 || store.how["lab"] != r.stateKey() {
		t.Errorf("asked %q, links %v, state %q: the two pairs a number apart, and not 1-3 again", model.asked, store.links, store.how["lab"])
	}
}

func TestClaimsDifferingInNegationPolarityAreAskedAboutThoughLessAlike(t *testing.T) {
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "lake freezes in winter"},
		{ID: "2", URL: "b", Text: "loch never freezes in winter"},
		{ID: "3", URL: "c", Text: "loch doesn't freeze in winter"},
		{ID: "4", URL: "d", Text: "loch freezes in winter"},
		{ID: "5", URL: "e", Text: "lake doesn't freeze in winter"},
		{ID: "6", URL: "f", Text: "river never freezes in winter"},
	}}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{})
	ctx := context.Background()

	_ = r.Embed(ctx)
	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	if !strings.HasSuffix(r.stateKey(), "+numbers+negation") {
		t.Errorf("stateKey = %q, want +numbers+negation suffix", r.stateKey())
	}

	// Between NumberShortlist (0.50) and Shortlist (0.62), lake-loch (0.55) pairs
	// are shortlisted only when negation polarity differs: 1-2, 1-3, 4-5.
	// Same-vector pairs (1-5, 2-3, 2-4, 3-4) are above Shortlist.
	// Both-positive (1-4), both-negated (2-5, 3-5), and far-apart river pairs are skipped.
	want := [][2]string{
		{"1", "2"}, {"1", "3"}, {"4", "5"},
		{"1", "5"}, {"2", "3"}, {"2", "4"}, {"3", "4"},
	}
	if len(store.links) != len(want) {
		t.Errorf("asked about %v, want %v", store.links, want)
	}

	for _, k := range want {
		if _, ok := store.links[key(k[0], k[1])]; !ok {
			t.Errorf("%v not asked about", k)
		}
	}

	for _, skip := range [][2]string{{"1", "4"}, {"2", "5"}, {"3", "5"}, {"1", "6"}} {
		if _, ok := store.links[key(skip[0], skip[1])]; ok {
			t.Errorf("%v should not have been asked about", skip)
		}
	}
}

func TestRelateJudgeReceivesAboutAndTitleContextWhenPresent(t *testing.T) {
	store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs signed the charter in 1911", About: "first charter", Title: "Charter History 1911"},
		{ID: "2", URL: "b", Text: "chiefs signed the amendment in 1924", About: "later amendment"},
		{ID: "3", URL: "c", Text: "chiefs signed the treaty in 1930"},
	}}
	model := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{Shortlist: 0.7})
	ctx := context.Background()

	_ = r.Embed(ctx)
	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(model.system, `not "contradict"`) {
		t.Errorf("relatePrompt should clarify different milestones/releases are not contradict: %q", model.system)
	}

	var sawBothContext, sawOnlyAbout, sawNoContext bool
	for _, q := range model.asked {
		if q == "A: chiefs signed the charter in 1911 (about: first charter; source: Charter History 1911)\nB: chiefs signed the amendment in 1924 (about: later amendment)" {
			sawBothContext = true
		}

		if q == "A: chiefs signed the amendment in 1924 (about: later amendment)\nB: chiefs signed the treaty in 1930" {
			sawOnlyAbout = true
		}
	}

	if !sawBothContext || !sawOnlyAbout {
		t.Errorf("expected context in prompts, got:\n%s", strings.Join(model.asked, "\n---\n"))
	}

	// Empty About and Title preserve the exact plain "A: ...\nB: ..." format.
	plain := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
		{ID: "1", URL: "a", Text: "chiefs compete"},
		{ID: "2", URL: "b", Text: "chiefs rival"},
	}}
	plainJudge := &judge{}
	pr := NewRelater(zap.NewNop().Sugar(), plain, &wordEmbedder{}, plainJudge, noSketches{}, RelateConfig{Shortlist: 0.7})
	_ = pr.Embed(ctx)
	if err := pr.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	for _, q := range plainJudge.asked {
		if q == "A: chiefs compete\nB: chiefs rival" {
			sawNoContext = true
		}
	}

	if !sawNoContext {
		t.Errorf("plain prompt format changed: %q", plainJudge.asked)
	}
}

func TestContradictionsPropagateAcrossSameGroups(t *testing.T) {
	l := Ledger{
		Facts: []LabFact{
			// Group A (a1, a2) vs Group B (b1, b2) via one direct contradiction + duplicate edge.
			{ID: "a1", URL: "https://u1.dev/", Quote: "quote a1 unique words here"},
			{ID: "a2", URL: "https://u2.dev/", Quote: "quote a2 different phrasing"},
			{ID: "b1", URL: "https://u3.dev/", Quote: "quote b1 opposing claim"},
			{ID: "b2", URL: "https://u4.dev/", Quote: "quote b2 second opposing claim"},
			// Group C (c1, c2, c3) with an internal contradiction that must not self-contest.
			{ID: "c1", URL: "https://u5.dev/", Quote: "quote c1"},
			{ID: "c2", URL: "https://u6.dev/", Quote: "quote c2"},
			{ID: "c3", URL: "https://u7.dev/", Quote: "quote c3"},
			// Group D (d1@u8, d2@u9) vs Group E (e1@u8, e2@u10): same-URL pair d1/e1 must not contest each other.
			{ID: "d1", URL: "https://u8.dev/", Quote: "quote d1"},
			{ID: "d2", URL: "https://u9.dev/", Quote: "quote d2"},
			{ID: "e1", URL: "https://u8.dev/", Quote: "quote e1"},
			{ID: "e2", URL: "https://u10.dev/", Quote: "quote e2"},
			// Group F (f1@u11, f2@u12) vs singleton G (g1@u11): f1 shares URL with g1, so f1 stays uncontested.
			{ID: "f1", URL: "https://u11.dev/", Quote: "quote f1"},
			{ID: "f2", URL: "https://u12.dev/", Quote: "quote f2"},
			{ID: "g1", URL: "https://u11.dev/", Quote: "quote g1"},
			// Stale fact must be ignored even if referenced in links.
			{ID: "stale1", URL: "https://u13.dev/", Quote: "quote stale", Stale: true},
		},
	}

	links := []factLink{
		// Contradict before Same to ensure propagation is order-independent.
		{a: "a1", b: "b1", relation: Contradict},
		{a: "a2", b: "b1", relation: Contradict},
		{a: "a1", b: "a2", relation: Same},
		{a: "b1", b: "b2", relation: Same},

		{a: "c1", b: "c2", relation: Same},
		{a: "c2", b: "c3", relation: Same},
		{a: "c1", b: "c3", relation: Contradict},

		{a: "d1", b: "d2", relation: Same},
		{a: "e1", b: "e2", relation: Same},
		{a: "d2", b: "e2", relation: Contradict},

		{a: "f1", b: "f2", relation: Same},
		{a: "f2", b: "g1", relation: Contradict},

		{a: "a1", b: "stale1", relation: Same},
		{a: "b1", b: "stale1", relation: Contradict},
	}

	applyLedgerLinks(&l, links, texts{})

	byID := map[string]LabFact{}
	for _, f := range l.Facts {
		byID[f.ID] = f
	}

	wantContested := map[string][]string{
		"a1":     {"b1", "b2"},
		"a2":     {"b1", "b2"},
		"b1":     {"a1", "a2"},
		"b2":     {"a1", "a2"},
		"c1":     nil,
		"c2":     nil,
		"c3":     nil,
		"d1":     {"e2"},
		"d2":     {"e1", "e2"},
		"e1":     {"d2"},
		"e2":     {"d1", "d2"},
		"f1":     nil,
		"f2":     {"g1"},
		"g1":     {"f2"},
		"stale1": nil,
	}

	for id, want := range wantContested {
		got := byID[id].Contested
		if !slices.Equal(got, want) {
			t.Errorf("%s.Contested = %v, want %v", id, got, want)
		}
	}

	// Contested facts: a1, a2, b1, b2, d1, d2, e1, e2, f2, g1 = 10.
	if l.Contested != 10 {
		t.Errorf("l.Contested = %d, want 10", l.Contested)
	}

	// Agreed groups (Agree > 1): A, B, C, D, E, F = 6.
	if l.Agreed != 6 {
		t.Errorf("l.Agreed = %d, want 6", l.Agreed)
	}
}

type rawReplyJudge struct {
	reply     string
	maxTokens int
}

func (j *rawReplyJudge) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	j.maxTokens = req.MaxTokens
	return llm.Response{Text: j.reply}, nil
}

func (*rawReplyJudge) Model() string { return "reasoning-small" }

func TestUnparseableOrTruncatedJudgeReplyFailsClosedWithoutWritingDifferent(t *testing.T) {
	cases := []struct {
		name  string
		reply string
	}{
		{"empty reply", ""},
		{"truncated mid-reasoning", "<think>Let me compare statement A and statement B carefully. Statement A says"},
		{"truncated JSON", `{"relation": "contra`},
		{"plain prose without JSON", "I cannot tell whether these agree."},
		{"unknown relation value", `{"relation": "unrelated"}`},
		{"missing relation field", `{}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
				{ID: "1", URL: "a", Text: "chiefs compete with the state"},
				{ID: "2", URL: "b", Text: "chiefs rival the state"},
			}}
			model := &rawReplyJudge{reply: tc.reply}
			r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{Shortlist: 0.7})
			ctx := context.Background()

			if err := r.Embed(ctx); err != nil {
				t.Fatal(err)
			}

			err := r.Relate(ctx)
			if err == nil {
				t.Fatalf("expected error for reply %q, got nil (links=%v)", tc.reply, store.links)
			}
			if !errors.Is(err, ErrReply) {
				t.Errorf("expected ErrReply, got %v", err)
			}
			if len(store.links) != 0 {
				t.Errorf("must NOT persist any link (especially different) on unparseable reply, got %v", store.links)
			}
			if store.states["lab"] != "" {
				t.Errorf("must NOT advance lab state on failed relation judgement, got %q", store.states["lab"])
			}
		})
	}
}

func TestRelateMaxTokensDefaultsAndOverrides(t *testing.T) {
	ctx := context.Background()

	t.Run("defaults to 256 when unset or non-positive", func(t *testing.T) {
		for _, configured := range []int{0, -10} {
			store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
				{ID: "1", URL: "a", Text: "chiefs compete with the state"},
				{ID: "2", URL: "b", Text: "chiefs rival the state"},
			}}
			model := &rawReplyJudge{reply: `{"relation":"contradicts"}`}
			r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{
				Shortlist: 0.7,
				MaxTokens: configured,
			})
			_ = r.Embed(ctx)
			if err := r.Relate(ctx); err != nil {
				t.Fatalf("configured=%d: %v", configured, err)
			}
			if model.maxTokens != 256 {
				t.Errorf("configured=%d: MaxTokens sent = %d, want 256", configured, model.maxTokens)
			}
			if store.links[key("1", "2")] != Contradict {
				t.Errorf("configured=%d: relation = %q, want %q", configured, store.links[key("1", "2")], Contradict)
			}
		}
	})

	t.Run("honors configured MaxTokens", func(t *testing.T) {
		store := &memRelate{links: map[[2]string]string{}, states: map[string]string{}, claims: []Claim{
			{ID: "1", URL: "a", Text: "chiefs compete with the state"},
			{ID: "2", URL: "b", Text: "chiefs rival the state"},
		}}
		model := &rawReplyJudge{reply: `thinking... {"relation":"same"}`}
		r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{
			Shortlist: 0.7,
			MaxTokens: 320,
		})
		_ = r.Embed(ctx)
		if err := r.Relate(ctx); err != nil {
			t.Fatal(err)
		}
		if model.maxTokens != 320 {
			t.Errorf("MaxTokens sent = %d, want 320", model.maxTokens)
		}
		if store.links[key("1", "2")] != Same {
			t.Errorf("relation = %q, want %q", store.links[key("1", "2")], Same)
		}
	})
}

// labsRelate keeps several labs over one set of links.
type labsRelate struct {
	*memRelate
	labs map[string][]Claim
}

func (m *labsRelate) signature(lab string) string {
	return (&memRelate{claims: m.labs[lab]}).signature()
}

func (m *labsRelate) LabsToRelate(_ context.Context, _, state string) (map[string]string, error) {
	out := map[string]string{}
	for lab := range m.labs {
		if sig := m.signature(lab); m.states[lab] != sig || m.how[lab] != state {
			out[lab] = sig
		}
	}

	return out, nil
}

func (m *labsRelate) LabClaims(_ context.Context, lab, _ string) ([]Claim, error) {
	return m.labs[lab], nil
}

func newLabsRelate(labs map[string][]Claim) *labsRelate {
	for _, claims := range labs {
		for i := range claims {
			claims[i].Vector = []float32{1, 0, 0}
		}
	}

	return &labsRelate{memRelate: &memRelate{links: map[[2]string]string{}, states: map[string]string{}}, labs: labs}
}

// mumblingJudge cannot answer about one claim, as a model at temperature 0
// does: the same way every time.
type mumblingJudge struct {
	about string
	asked []string
}

func (j *mumblingJudge) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	q := req.Messages[0].Content
	j.asked = append(j.asked, q)

	if j.about != "" && strings.Contains(q, j.about) {
		return llm.Response{Text: "I would rather not say."}, nil
	}

	return llm.Response{Text: `{"relation":"same"}`}, nil
}

func (*mumblingJudge) Model() string { return "mumbler" }

func (j *mumblingJudge) mumbled() int {
	n := 0
	for _, q := range j.asked {
		if strings.Contains(q, j.about) {
			n++
		}
	}

	return n
}

func TestAnUnreadableReplyCostsItsPairAlone(t *testing.T) {
	store := newLabsRelate(map[string][]Claim{
		"lab-a": {{ID: "1", URL: "a", Text: "riddle"}, {ID: "2", URL: "b", Text: "plain b"}, {ID: "3", URL: "c", Text: "plain c"}},
		"lab-b": {{ID: "4", URL: "d", Text: "plain d"}, {ID: "5", URL: "e", Text: "plain e"}},
	})
	model := &mumblingJudge{about: "riddle"}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{})
	ctx := context.Background()

	if err := r.Relate(ctx); !errors.Is(err, ErrReply) {
		t.Errorf("err = %v: an unreadable reply is still reported", err)
	}

	want := map[[2]string]string{{"2", "3"}: Same, {"4", "5"}: Same}
	if !maps.Equal(store.links, want) {
		t.Fatalf("links = %v, want %v: the pairs and labs behind the bad one", store.links, want)
	}
	if store.states["lab-b"] == "" || store.states["lab-a"] != "" {
		t.Errorf("states = %v: only the lab with nothing left to ask is done", store.states)
	}
	if model.mumbled() != 2 {
		t.Errorf("asked %d times about the bad pairs in one sweep, want once each", model.mumbled())
	}
}

func TestAPairIsGivenUpAfterAFewSweepsAndAskedAgainAfterARestart(t *testing.T) {
	store := newLabsRelate(map[string][]Claim{"lab": {{ID: "1", URL: "a", Text: "riddle"}, {ID: "2", URL: "b", Text: "plain b"}}})
	model := &mumblingJudge{about: "riddle"}
	ctx := context.Background()

	sweep := func(r *Relater, n int) (err error) {
		for range n {
			err = r.Relate(ctx)
		}

		return err
	}

	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{})

	if err := sweep(r, maxPairFailures+4); err != nil {
		t.Errorf("err = %v: a pair given up is not reported for ever", err)
	}
	if model.mumbled() != maxPairFailures {
		t.Errorf("asked %d times, want %d", model.mumbled(), maxPairFailures)
	}
	if w := r.work["lab"]; w == nil || cap(w.queue) != 0 {
		t.Errorf("work %+v: a lab waiting for nothing keeps no pairs in memory", w)
	}
	if len(store.links) != 0 || store.states["lab"] != "" {
		t.Errorf("links %v, states %v: nothing is known about the pair, and the lab is not all related", store.links, store.states)
	}

	// The pair stays out when its lab grows, or its page joins the lab again.
	store.labs["lab"][0].Added = time.Now()
	store.labs["lab"] = append(store.labs["lab"], Claim{ID: "3", URL: "c", Text: "plain c", Vector: []float32{1, 0, 0}})
	model.asked = nil

	_ = sweep(r, maxPairFailures+4)

	if store.links[key("2", "3")] != Same || slices.ContainsFunc(model.asked, func(q string) bool {
		return strings.Contains(q, "riddle") && strings.Contains(q, "plain b")
	}) {
		t.Errorf("links %v, asked %q: the new fact is compared, the pair given up is not", store.links, model.asked)
	}

	model.about = ""
	if err := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{}).Relate(ctx); err != nil {
		t.Fatal(err)
	}
	if len(store.links) != 3 || store.states["lab"] != store.signature("lab") {
		t.Errorf("links %v, states %v: a restart with a model that answers finishes the lab", store.links, store.states)
	}
}

func TestUnreadableRepliesSpendTheBudget(t *testing.T) {
	store := newLabsRelate(map[string][]Claim{"lab": {
		{ID: "1", URL: "a", Text: "riddle"}, {ID: "2", URL: "b", Text: "plain b"}, {ID: "3", URL: "c", Text: "plain c"}, {ID: "4", URL: "d", Text: "plain d"},
	}})
	model := &mumblingJudge{about: "riddle"}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{PairsPerSweep: 2})

	for range 12 {
		model.asked = nil
		_ = r.Relate(context.Background())

		if len(model.asked) > 2*2 {
			t.Fatalf("%d calls in a sweep of 2 pairs", len(model.asked))
		}
	}

	if len(store.links) != 3 {
		t.Errorf("links %v: every readable pair is asked about in the end", store.links)
	}
}

// A merge brings in facts older than those already looked at, from pages added
// to their lab before.
func TestFactsMergedIntoALabBeingRelatedAreCompared(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	for name, about := range map[string]string{"pairs still to ask about": "", "a pair given up": "riddle"} {
		t.Run(name, func(t *testing.T) {
			store := newLabsRelate(map[string][]Claim{"lab": {
				{ID: "7", URL: "a", Text: "riddle", Added: day}, {ID: "8", URL: "b", Text: "plain b", Added: day}, {ID: "9", URL: "c", Text: "plain c", Added: day},
			}})
			r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &mumblingJudge{about: about}, noSketches{}, RelateConfig{PairsPerSweep: 1})
			ctx := context.Background()

			sweeps := 1
			if about != "" {
				sweeps = 3 * maxPairFailures
			}
			for range sweeps {
				_ = r.Relate(ctx)
			}

			store.labs["lab"] = append(store.labs["lab"], Claim{ID: "2", URL: "merged", Text: "plain merged", Added: day.Add(-time.Hour), Vector: []float32{1, 0, 0}})
			for range 20 {
				_ = r.Relate(ctx)
			}

			for _, old := range []string{"8", "9"} {
				if store.links[key("2", old)] != Same {
					t.Errorf("links %v: the merged fact was not compared with %s", store.links, old)
				}
			}
		})
	}
}
