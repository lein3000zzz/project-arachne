package facts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// nearLabs is labs whose pairs are given, nearest first, as the store gives them.
type nearLabs struct {
	*labsRelate
	near map[[2]string]int
}

func (n *nearLabs) TopicPairs(context.Context, string) ([]TopicPair, error) {
	var out []TopicPair
	for distance := range 3 {
		for k, d := range n.near {
			if d == distance {
				out = append(out, TopicPair{A: k[0], B: k[1], Signature: n.signature(k[0]) + "|" + n.signature(k[1]), Distance: d})
			}
		}
	}

	return out, nil
}

func claimsOf(lab string, ids ...string) []Claim {
	out := make([]Claim, len(ids))
	for i, id := range ids {
		out[i] = Claim{ID: id, URL: "https://" + lab + ".dev/" + id, Text: "plain " + lab + " " + id}
	}

	return out
}

func across(store *nearLabs, model *mumblingJudge, cfg RelateConfig) *Relater {
	return NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, cfg).AcrossTopics(store)
}

func TestFactsAreComparedAcrossTopicsNearestFirstUnderTheirOwnBudget(t *testing.T) {
	store := &nearLabs{newLabsRelate(map[string][]Claim{
		"child":  claimsOf("child", "1", "2"),
		"far":    claimsOf("far", "3", "4"),
		"parent": claimsOf("parent", "5", "6"),
	}), map[[2]string]int{{"child", "parent"}: 0, {"far", "parent"}: 1, {"child", "far"}: 2}}
	model := &mumblingJudge{}
	r := across(store, model, RelateConfig{PairsPerSweep: 3, CrossPairsPerSweep: 4})
	ctx := context.Background()

	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	// Two calls a pair: one pair in each lab, then the four between the nearest.
	if len(model.asked) != 2*(3+4) {
		t.Fatalf("%d calls in the first sweep, want %d", len(model.asked), 2*(3+4))
	}
	for _, p := range [][2]string{{"1", "5"}, {"1", "6"}, {"2", "5"}, {"2", "6"}} {
		if store.links[p] != Same {
			t.Errorf("%v was not compared first: %v", p, store.links)
		}
	}

	for sweep := 2; sweep <= 3; sweep++ {
		model.asked = nil
		if err := r.Relate(ctx); err != nil || len(model.asked) != 2*4 {
			t.Fatalf("sweep %d: %d calls, %v", sweep, len(model.asked), err)
		}
	}

	model.asked = nil
	if err := r.Relate(ctx); err != nil || len(model.asked) != 0 || len(store.links) != 3+12 {
		t.Errorf("%d links, %d calls more, %v: every pair is asked about once", len(store.links), len(model.asked), err)
	}

	// After a restart they are looked through again, and nothing is asked.
	if err := across(store, model, RelateConfig{}).Relate(ctx); err != nil || len(model.asked) != 0 {
		t.Errorf("asked again after a restart: %q, %v", model.asked, err)
	}
}

func TestAPageInBothTopicsIsComparedWithinThem(t *testing.T) {
	shared := claimsOf("shared", "1")
	store := &nearLabs{newLabsRelate(map[string][]Claim{
		"a": append(shared, claimsOf("a", "2")...),
		"b": append(claimsOf("shared", "1"), claimsOf("b", "3")...),
	}), map[[2]string]int{{"a", "b"}: 0}}
	model := &mumblingJudge{}
	r := across(store, model, RelateConfig{PairsPerSweep: 1, CrossPairsPerSweep: 9})

	if err := r.Relate(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Lab b waits for its turn; what is across is the one pair neither has.
	if len(model.asked) != 2*2 || store.links[key("2", "3")] != Same || store.links[key("1", "3")] != "" {
		t.Errorf("links %v after %d calls", store.links, len(model.asked))
	}
}

func TestOnlyFactsNewToTwoTopicsAreCompared(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := &nearLabs{newLabsRelate(map[string][]Claim{"a": claimsOf("a", "5"), "b": claimsOf("b", "6")}), map[[2]string]int{{"a", "b"}: 2}}
	for _, lab := range []string{"a", "b"} {
		store.labs[lab][0].Added = day
	}
	model := &mumblingJudge{}
	r := across(store, model, RelateConfig{})
	ctx := context.Background()

	add := func(lab string, c Claim) {
		c.Vector = []float32{1, 0, 0}
		store.labs[lab] = append(store.labs[lab], c)
	}

	for i, step := range []struct {
		what string
		do   func()
		want string
	}{
		{"at first", func() {}, "5-6"},
		{"a new fact", func() { add("b", Claim{ID: "7", URL: "https://b.dev/7", Text: "plain b 7", Added: day}) }, "5-7"},
		// Older than what was looked at, from a page added before it.
		{"a merged fact", func() {
			add("a", Claim{ID: "2", URL: "https://a.dev/2", Text: "plain a 2", Added: day.Add(-time.Hour)})
		}, "2-6 2-7"},
		{"nothing new", func() {}, ""},
	} {
		step.do()
		before := len(store.links)
		if err := r.Relate(ctx); err != nil {
			t.Fatal(err)
		}

		var got []string
		for _, pair := range strings.Fields(step.want) {
			a, b, _ := strings.Cut(pair, "-")
			if store.links[key(a, b)] != Same {
				t.Errorf("%d, %s: %s was not compared: %v", i, step.what, pair, store.links)
			}
			got = append(got, pair)
		}

		// What is new within a lab is related there.
		if added := len(store.links) - before; added < len(got) || step.want == "" && added != 0 {
			t.Errorf("%d, %s: %d links more", i, step.what, added)
		}
	}
}

func TestATopicChangingEverySweepDoesNotKeepOthersWaiting(t *testing.T) {
	labs := map[string][]Claim{"busy": claimsOf("busy", "00")}
	near := map[[2]string]int{}
	quiet := 3 * topicPairsPerSweep
	for i := range quiet {
		lab := fmt.Sprintf("quiet-%02d", i)
		labs[lab] = claimsOf(lab, fmt.Sprintf("1%02d", i))
		near[[2]string{"busy", lab}] = 2
	}
	store := &nearLabs{newLabsRelate(labs), near}
	r := across(store, &mumblingJudge{}, RelateConfig{CrossPairsPerSweep: 1000})

	for sweep := range quiet / topicPairsPerSweep {
		if err := r.Relate(context.Background()); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("2%02d", sweep)
		store.labs["busy"] = append(store.labs["busy"], Claim{ID: id, URL: "https://busy.dev/" + id, Text: "plain busy " + id, Vector: []float32{1, 0, 0}})
	}

	for i := range quiet {
		if store.links[key("00", fmt.Sprintf("1%02d", i))] != Same {
			t.Errorf("quiet-%02d was never looked at", i)
		}
	}
}

func TestAPairAcrossTopicsThatCannotBeReadIsGivenUp(t *testing.T) {
	store := &nearLabs{newLabsRelate(map[string][]Claim{"a": {{ID: "1", URL: "a", Text: "riddle"}}, "b": claimsOf("b", "2")}), map[[2]string]int{{"a", "b"}: 0}}
	model := &mumblingJudge{about: "riddle"}
	r := across(store, model, RelateConfig{})

	var err error
	for range maxPairFailures + 3 {
		err = r.Relate(context.Background())
	}

	if model.mumbled() != maxPairFailures || err != nil || len(store.links) != 0 {
		t.Errorf("asked %d times, %v, links %v", model.mumbled(), err, store.links)
	}
}

// A page held by several topics has the same pairs of facts lie between several
// of them.
func TestAPairLyingBetweenSeveralTopicsIsAskedAboutOnce(t *testing.T) {
	labs := map[string][]Claim{"a": claimsOf("a", "01", "02", "03", "04", "05")}
	near := map[[2]string]int{}
	for i := range 6 {
		lab := fmt.Sprintf("b%d", i)
		labs[lab] = claimsOf("shared", "11", "12", "13", "14", "15")
		near[[2]string{"a", lab}] = 1
	}
	// One lab holds them all as well.
	labs["all"] = append(claimsOf("a", "01", "02"), claimsOf("shared", "11", "12")...)

	store, model := &nearLabs{newLabsRelate(labs), near}, &mumblingJudge{}
	r := across(store, model, RelateConfig{PairsPerSweep: 3, CrossPairsPerSweep: 4})
	for range 40 {
		if err := r.Relate(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	if len(store.links) != 10+10+25 || len(model.asked) != 2*len(store.links) {
		t.Errorf("%d calls for %d pairs, want two a pair", len(model.asked), len(store.links))
	}
}

func TestFewQueuesWaitAtOnceAndTheyKeepNoVectors(t *testing.T) {
	const topics = 12
	labs, near := map[string][]Claim{}, map[[2]string]int{}
	for i := range topics {
		labs[fmt.Sprintf("l%02d", i)] = claimsOf(fmt.Sprintf("l%02d", i), fmt.Sprintf("%02d1", i), fmt.Sprintf("%02d2", i), fmt.Sprintf("%02d3", i))
		for j := range i {
			near[[2]string{fmt.Sprintf("l%02d", j), fmt.Sprintf("l%02d", i)}] = 2
		}
	}

	r := across(&nearLabs{newLabsRelate(labs), near}, &mumblingJudge{}, RelateConfig{CrossPairsPerSweep: 5})
	for sweep := range 60 {
		if err := r.Relate(context.Background()); err != nil {
			t.Fatal(err)
		}

		waiting := 0
		for _, w := range r.across {
			if len(w.queue) > 0 {
				waiting++
			}
			for _, p := range w.queue {
				if p.a.Vector != nil || p.b.Vector != nil {
					t.Fatal("a queued pair keeps its vectors")
				}
			}
		}
		if waiting > 1 {
			t.Fatalf("%d queues wait after sweep %d", waiting, sweep+1)
		}
	}
}

func TestAFactLeavingATopicHasNothingComparedAgain(t *testing.T) {
	store := &nearLabs{newLabsRelate(map[string][]Claim{"a": claimsOf("a", "1", "2", "3"), "b": claimsOf("b", "4", "5")}), map[[2]string]int{{"a", "b"}: 0}}
	r := across(store, &mumblingJudge{}, RelateConfig{})
	pairs, _ := store.TopicPairs(context.Background(), "")
	w := &labWork{failures: map[[2]string]int{}}

	look := func() int {
		t.Helper()
		n, err := r.findAcross(context.Background(), pairs[0], w)
		if err != nil {
			t.Fatal(err)
		}

		return n
	}

	if n := look(); n == 0 || len(w.queue) != 6 {
		t.Fatalf("at first compared %d, queued %d", n, len(w.queue))
	}

	store.labs["a"] = store.labs["a"][1:]
	if n := look(); n != 0 || len(w.queue) != 6 {
		t.Errorf("a fact left: compared %d, queued %d", n, len(w.queue))
	}
}

func TestAFactThatLeftAndCameBackMeetsWhatCameInBetween(t *testing.T) {
	store := &nearLabs{newLabsRelate(map[string][]Claim{"a": claimsOf("a", "1", "2"), "b": claimsOf("b", "5")}), map[[2]string]int{{"a", "b"}: 0}}
	r := across(store, &mumblingJudge{}, RelateConfig{})
	sweep := func() {
		t.Helper()
		if err := r.Relate(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	sweep()
	gone := store.labs["a"][0]
	store.labs["a"] = store.labs["a"][1:]
	sweep()
	came := Claim{ID: "6", URL: "https://b.dev/6", Text: "plain b 6", Vector: []float32{1, 0, 0}}
	store.labs["b"] = append(store.labs["b"], came)
	sweep()
	store.labs["a"] = append(store.labs["a"], gone)
	sweep()

	if store.links[key("1", "6")] != Same {
		t.Errorf("links %v: 1 was away when 6 came", store.links)
	}
}

func TestNearTopicsBeingDigestedLeaveALookForFarOnes(t *testing.T) {
	labs, near := map[string][]Claim{"root": claimsOf("root", "000")}, map[[2]string]int{{"x", "y"}: 2}
	for i := range 2 * topicPairsPerSweep {
		sub := fmt.Sprintf("sub%d", i)
		labs[sub] = claimsOf(sub, fmt.Sprintf("1%02d", i))
		near[[2]string{"root", sub}] = 0
	}
	labs["x"], labs["y"] = claimsOf("x", "201"), claimsOf("y", "202")

	store := &nearLabs{newLabsRelate(labs), near}
	for sub := range labs {
		if strings.HasPrefix(sub, "sub") {
			// Nothing here is close to the root's: the budget is left over.
			store.labs[sub][0].Vector = []float32{0, 1, 0}
		}
	}
	r := across(store, &mumblingJudge{}, RelateConfig{})

	for sweep := range 4 * topicPairsPerSweep {
		if err := r.Relate(context.Background()); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("3%02d", sweep)
		store.labs["root"] = append(store.labs["root"], Claim{ID: id, URL: "https://root.dev/0", Text: "plain root " + id, Vector: []float32{1, 0, 0}})
	}

	if store.links[key("201", "202")] != Same {
		t.Error("two far topics were never looked through")
	}
}

type flakyLinks struct {
	*nearLabs
	fails int
}

func (f *flakyLinks) SaveLink(ctx context.Context, a, b, relation string, similarity float64, model string) error {
	if f.fails > 0 {
		f.fails--
		return errors.New("connection reset")
	}

	return f.nearLabs.SaveLink(ctx, a, b, relation, similarity, model)
}

func TestAPairThatCouldNotBeSavedIsAskedAboutAgain(t *testing.T) {
	store := &flakyLinks{&nearLabs{newLabsRelate(map[string][]Claim{"a": claimsOf("a", "1", "2"), "b": claimsOf("b", "3")}), map[[2]string]int{{"a", "b"}: 0}}, 1}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, &mumblingJudge{}, noSketches{}, RelateConfig{}).AcrossTopics(store)

	if err := r.Relate(context.Background()); err == nil || store.states["a"] != "" {
		t.Fatalf("within a lab: %v, state %q", err, store.states["a"])
	}
	store.fails = 0
	if err := r.relateLabs(context.Background()); err != nil {
		t.Fatal(err)
	}
	store.fails = 1
	if err := r.Relate(context.Background()); err == nil {
		t.Fatal("across topics the failure is not reported")
	}
	if err := r.Relate(context.Background()); err != nil || len(store.links) != 3 {
		t.Errorf("%v, links %v: a pair is lost", err, store.links)
	}
}
