package facts

import (
	"context"
	"errors"
	"fmt"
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
	asked []string
	err   error
}

func (j *judge) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	if j.err != nil {
		return llm.Response{}, j.err
	}

	q := req.Messages[0].Content
	j.asked = append(j.asked, q)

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

	return llm.Response{Text: `I cannot tell.`}, nil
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
