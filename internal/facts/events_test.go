package facts

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
	"web-crawler/internal/events"
	"web-crawler/internal/llm"

	"go.uber.org/zap"
)

type published []string

func (p *published) Publish(e events.Event) { *p = append(*p, e.Kind+" "+e.OwnerID+" "+e.LabID) }

func (p *published) take() []string {
	out := slices.Clone(*p)
	*p = nil

	return out
}

// evidence says which lab holds each page, and what is still due there.
type evidence struct {
	labOf map[string]string
	due   map[string][]Due
	err   error
}

func (e *evidence) LabsDigesting(_ context.Context, urls, labs []string) ([]LabDigest, error) {
	if e.err != nil {
		return nil, e.err
	}

	labs = slices.Clone(labs)
	for _, u := range urls {
		if lab := e.labOf[u]; lab != "" && !slices.Contains(labs, lab) {
			labs = append(labs, lab)
		}
	}

	slices.Sort(labs)

	var out []LabDigest
	for _, lab := range labs {
		out = append(out, LabDigest{OwnerID: "o", LabID: lab, Due: e.due[lab]})
	}

	return out, nil
}

func digestingOne(t *testing.T, model llm.Client) (*Digester, *memStore, *evidence, *published) {
	t.Helper()

	now := time.Now()
	chunks := pages{"u": {{URL: "u", Text: "Henn measures state capacity by distance to the capital.", ContentHash: "i1", IndexedAt: now.UnixMilli()}}}
	store := &memStore{due: []Due{{URL: "u", ReviewHash: "r1", ReviewedAt: now.Add(-time.Minute)}}, saved: map[int]Digested{}}
	labs := &evidence{labOf: map[string]string{"u": "lab"}, due: map[string][]Due{}}
	out := &published{}

	return NewDigester(zap.NewNop().Sugar(), store, chunks, NewExtractor(model), DigestConfig{}).WithEvents(out, labs), store, labs, out
}

const digestedLab = events.FactsDigested + " o lab"

func TestALabIsAnnouncedOnceItsPagesAreDigested(t *testing.T) {
	d, store, labs, out := digestingOne(t, replies{byText: map[string]string{"Henn": `{"facts":[]}`}})
	ctx := context.Background()

	labs.due["lab"] = []Due{{URL: "later", ReviewHash: "r"}}
	if err := d.round(ctx); err != nil || len(out.take()) != 0 {
		t.Fatalf("announced with a page still due, %v", err)
	}

	store.due, labs.due, labs.err = nil, nil, errors.New("connection reset")
	if err := d.round(ctx); err != nil || len(out.take()) != 0 {
		t.Fatalf("announced without knowing, %v", err)
	}

	labs.err = nil
	if err := d.round(ctx); err != nil || !slices.Equal(out.take(), []string{digestedLab}) {
		t.Errorf("not announced once the rest was done, %v", err)
	}
	if err := d.round(ctx); err != nil || len(out.take()) != 0 {
		t.Errorf("announced again with nothing new, %v", err)
	}
}

func TestAPagePutOffDoesNotHoldItsLab(t *testing.T) {
	d, store, labs, out := digestingOne(t, replies{byText: map[string]string{"Henn": `{"facts":[]}`}})
	bad := Due{URL: "bad", ReviewHash: "r"}
	d.recordFailure(bad)
	labs.due["lab"] = []Due{bad}

	if err := d.round(context.Background()); err != nil || !slices.Equal(out.take(), []string{digestedLab}) {
		t.Errorf("held back by a page put off, %v", err)
	}

	// Digested in the end, it is news again.
	store.due = nil
	d.chunks = pages{"bad": {{URL: "bad", Text: "Henn again.", ContentHash: "i", IndexedAt: time.Now().UnixMilli()}}}
	labs.labOf["bad"], labs.due = "lab", nil
	store.saved = map[int]Digested{}

	if _, err := d.chunksOf(context.Background(), Due{URL: "bad"}, []int{0}, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.round(context.Background()); err != nil || !slices.Equal(out.take(), []string{digestedLab}) {
		t.Errorf("a chunk an answer wanted was not announced, %v", err)
	}
}

func TestNothingIsAnnouncedWhileTheModelIsNeededElsewhere(t *testing.T) {
	d, _, _, out := digestingOne(t, replies{byText: map[string]string{}, err: llm.ErrYielded})
	if err := d.round(context.Background()); !errors.Is(err, llm.ErrYielded) || len(out.take()) != 0 {
		t.Errorf("announced though it gave way, %v", err)
	}
}

func TestALabIsAnnouncedAfterItsFactsAreRelated(t *testing.T) {
	d, pages, _, out := digestingOne(t, replies{byText: map[string]string{"Henn": `{"facts":[]}`}})
	store := newLabsRelate(map[string][]Claim{"lab": claimsOf("lab", "1", "2", "3")})
	d.WithRelater(NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &mumblingJudge{}, noSketches{}, RelateConfig{PairsPerSweep: 2}))
	ctx := context.Background()

	if err := d.round(ctx); err != nil || len(out.take()) != 0 {
		t.Fatalf("announced with pairs still to ask about, %v", err)
	}

	pages.due = nil
	if err := d.round(ctx); err != nil || !slices.Equal(out.take(), []string{digestedLab}) {
		t.Errorf("not announced once related, %v", err)
	}
	if err := d.round(ctx); err != nil || len(out.take()) != 0 {
		t.Errorf("announced again, %v", err)
	}
}

func TestANewLabIsAnnouncedWhileABusyOneIsBeingRelated(t *testing.T) {
	d, pages, _, out := digestingOne(t, replies{byText: map[string]string{"Henn": `{"facts":[]}`}})
	pages.due = nil
	store := busyLabs(map[string]int{"a-busy": 12, "lab": 2})
	d.WithRelater(NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &mumblingJudge{}, noSketches{}, RelateConfig{PairsPerSweep: 4}))

	if err := d.round(context.Background()); err != nil || !slices.Equal(out.take(), []string{digestedLab}) {
		t.Errorf("held back by the lab before it, %v", err)
	}
}

// What was digested before a restart is known by nothing but its lab being
// related at last; so is a page digested for another lab.
func TestALabRelatedAfterARestartIsAnnounced(t *testing.T) {
	store := newLabsRelate(map[string][]Claim{"lab": claimsOf("lab", "1", "2", "3")})
	model := &judge{reply: `{"relation":"different"}`}
	ctx := context.Background()

	start := func(due []Due) (*Digester, *published) {
		d, pages, _, out := digestingOne(t, replies{byText: map[string]string{"Henn": `{"facts":[]}`}})
		pages.due = due

		return d.WithRelater(NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{PairsPerSweep: 2})), out
	}

	d, out := start([]Due{{URL: "u", ReviewHash: "r1"}})
	if err := d.round(ctx); err != nil || len(out.take()) != 0 {
		t.Fatalf("announced with pairs still to ask about, %v", err)
	}

	d, out = start(nil)
	var got []string
	for range 4 {
		if err := d.round(ctx); err != nil {
			t.Fatal(err)
		}
		got = append(got, out.take()...)
	}
	if !slices.Equal(got, []string{digestedLab}) {
		t.Errorf("after the restart announced %q, want the lab once", got)
	}
}

func TestALabWithAPairGivenUpIsAnnouncedOnce(t *testing.T) {
	d, pages, _, out := digestingOne(t, replies{})
	pages.due = nil
	store := newLabsRelate(map[string][]Claim{"lab": {{ID: "1", URL: "a", Text: "riddle"}, {ID: "2", URL: "b", Text: "plain b"}}})
	d.WithRelater(NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &mumblingJudge{about: "riddle"}, noSketches{}, RelateConfig{}))

	var got []string
	for range maxPairFailures + 5 {
		_ = d.round(context.Background())
		got = append(got, out.take()...)
	}
	if !slices.Equal(got, []string{digestedLab}) {
		t.Errorf("announced %q, want the lab once", got)
	}
}

func TestTopicsAreAnnouncedOnceAllBetweenThemIsAskedAbout(t *testing.T) {
	d, store, labs, out := digestingOne(t, replies{})
	store.due, labs.labOf = nil, nil
	topics := &nearLabs{newLabsRelate(map[string][]Claim{"a": claimsOf("a", "1", "2", "4"), "b": claimsOf("b", "3")}), map[[2]string]int{{"a", "b"}: 0}}
	d.WithRelater(across(topics, &mumblingJudge{}, RelateConfig{CrossPairsPerSweep: 1}))

	both := []string{events.FactsDigested + " o a", events.FactsDigested + " o b"}
	for i, want := range [][]string{
		both, // Each related within itself, the first of three pairs across asked about.
		nil,
		both, // All between them asked about.
		nil,
	} {
		if err := d.round(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := out.take(); !slices.Equal(got, want) {
			t.Errorf("round %d announced %q, want %q", i+1, got, want)
		}
	}
}

func TestAPageThatKeepsFailingIsAnnouncedOnce(t *testing.T) {
	d, _, _, out := digestingOne(t, replies{err: errors.New("connection refused")})
	now := time.Now()
	d.now = func() time.Time { return now }

	n := 0
	for range 10 {
		_ = d.round(context.Background())
		n += len(out.take())
		now = now.Add(2 * pageBackoffMax)
	}
	if n != 1 {
		t.Errorf("announced %d times with nothing digested", n)
	}
}
