package answer

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"testing"
	"time"
	"web-crawler/internal/facts"
)

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestAssessStrongSupportedAnswerDoesNotAbstain(t *testing.T) {
	res := Result{
		Answer:   "Goroutines communicate over channels [1].",
		Sources:  []Source{{N: 1}, {N: 2}},
		Cited:    []int{1},
		question: "How do goroutines communicate?",
		shown:    []string{"Goroutines communicate over channels.", "Channels synchronize access."},
	}
	v := Verification{
		Claims: []Claim{
			{Text: "Goroutines communicate over channels.", Cites: []int{1}, Verdict: Supported, Agree: 2},
		},
	}

	got := Assess(res, v)
	if got.Recommend || len(got.Reasons) != 0 || got.Weak || got.UnresolvedConflict ||
		!almostEqual(got.VerifiedShare, 1) || !almostEqual(got.TermCoverage, 1) || got.MaxAgree != 2 {
		t.Fatalf("got %+v; want non-abstaining strong assessment", got)
	}

	res.Weak = true
	got = Assess(res, v)
	if !got.Weak || got.Recommend {
		t.Errorf("weak with full term coverage should not abstain: %+v", got)
	}
}

func TestAssessTermCoverageEnglishAndRussian(t *testing.T) {
	en := Assess(Result{
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		question: "How do enemies affect battles?",
		shown:    []string{"Know your enemy to win every battle."},
	}, Verification{Claims: []Claim{{Verdict: Supported}}})
	if !almostEqual(en.TermCoverage, 2.0/3.0) || en.Recommend {
		t.Errorf("english coverage = %+v; want 2/3, no abstain", en)
	}

	ru := Assess(Result{
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		question: "Когда открыли новый мост через реку?",
		shown:    []string{"Новый мост над рекой был открыт в 2016 году."},
	}, Verification{Claims: []Claim{{Verdict: Supported}}})
	if !almostEqual(ru.TermCoverage, 1) || ru.Recommend {
		t.Errorf("russian coverage = %+v; want 1.0, no abstain", ru)
	}

	ruPartial := Assess(Result{
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		question: "Сколько стоит билет на поезд до Казани?",
		shown:    []string{"Поезд прибывает в Казань утром."},
	}, Verification{Claims: []Claim{{Verdict: Supported}}})
	if !almostEqual(ruPartial.TermCoverage, 0.4) || ruPartial.Recommend {
		t.Errorf("russian partial coverage = %+v; want 0.4, no abstain", ruPartial)
	}

	lowNoAgree := Assess(Result{
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		question: "quantum error correction thresholds",
		shown:    []string{"The weather in Paris is sunny in June."},
	}, Verification{Claims: []Claim{{Verdict: Supported}}})
	if !lowNoAgree.Recommend || !almostEqual(lowNoAgree.TermCoverage, 0) || !slices.Equal(lowNoAgree.Reasons, []string{"low_term_coverage"}) {
		t.Errorf("low coverage without multi-source agreement: %+v", lowNoAgree)
	}

	lowWithAgree := Assess(Result{
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		question: "quantum error correction thresholds",
		shown:    []string{"Пороги квантовой коррекции ошибок снижены."},
		facts:    []readFact{{n: 1, LabFact: facts.LabFact{Agree: 3}}},
	}, Verification{Claims: []Claim{{Verdict: Supported}}})
	if lowWithAgree.Recommend || lowWithAgree.MaxAgree != 3 {
		t.Errorf("low lexical coverage backed by multi-source agreement should not abstain: %+v", lowWithAgree)
	}

	stopOnly := Assess(Result{
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		Weak:     true,
		question: "что это?",
		shown:    []string{"Некоторый текст."},
	}, Verification{})
	if stopOnly.Recommend || stopOnly.TermCoverage != 0 {
		t.Errorf("stopword-only question should not trigger coverage abstention: %+v", stopOnly)
	}
}

func TestAssessAcrossScripts(t *testing.T) {
	const (
		ru = "Как лидер упорядочивает записи журнала?"
		en = "The leader orders all log entries before replicating them."
	)
	supported, unsupported := []Claim{{Verdict: Supported}}, []Claim{{Verdict: Unsupported}, {Verdict: Unsupported}}
	const code = "Настройка репликации требует двух команд. CREATE PUBLICATION orders_pub FOR TABLE orders, customers; " +
		"CREATE SUBSCRIPTION orders_sub CONNECTION 'host=primary dbname=shop' PUBLICATION orders_pub;"

	for _, tc := range []struct {
		name     string
		question string
		shown    []string
		cited    []int
		weak     bool
		claims   []Claim
		cross    bool
		reasons  []string
	}{
		{"russian over english", ru, []string{en}, []int{1}, false, supported, true, nil},
		{"english over russian", "How does the leader order entries?", []string{"Лидер упорядочивает все записи журнала."}, []int{1}, false, supported, true, nil},
		{"weak, but borne out", ru, []string{en}, []int{1}, true, supported, true, nil},
		{"weak, nothing borne out", ru, []string{en}, []int{1}, true, nil, true, []string{"weak_retrieval"}},
		{"unsupported claims still count", ru, []string{en}, []int{1}, false, unsupported, true, []string{"low_verification"}},
		{"the one claim unsupported", ru, []string{en}, []int{1}, false, unsupported[:1], true, []string{"low_verification"}},
		{"the one claim partly supported", ru, []string{en}, []int{1}, false, []Claim{{Verdict: Partly}}, true, nil},
		{"weak, its claim unsupported", ru, []string{en}, []int{1}, true, unsupported[:1], true, []string{"weak_retrieval", "low_verification"}},
		{"mostly code around russian", "Какая столица Австралии?", []string{code}, []int{1}, false, supported, false, []string{"low_term_coverage"}},
		{"weak, covered by the readable one", "Как Raft выбирает лидера голосованием?", []string{"Raft выбирает лидера голосованием узлов.", en}, []int{1, 2}, true, []Claim{{Verdict: Partly}}, true, nil},
		{"another alphabet", "كيف ينظم القائد السجلات؟", []string{en}, []int{1}, false, supported, true, nil},
		{"a very short question", "ДНК?", []string{en}, []int{1}, false, supported, true, nil},
		{"latin names in the question", "Что такое Raft consensus?", []string{en}, []int{1}, false, supported, true, nil},
		{"cites the foreign one of two", ru, []string{"Погода в Париже солнечная.", en}, []int{2}, false, supported, true, nil},
		{"cites the one it can read", ru, []string{"Погода в Париже солнечная.", en}, []int{1}, false, supported, false, []string{"low_term_coverage"}},
	} {
		sources := make([]Source, len(tc.shown))
		for i := range sources {
			sources[i].N = i + 1
		}
		got := Assess(Result{question: tc.question, shown: tc.shown, Sources: sources, Cited: tc.cited, Weak: tc.weak}, Verification{Claims: tc.claims})
		if got.CrossScript != tc.cross || !slices.Equal(got.Reasons, tc.reasons) || got.Recommend != (len(tc.reasons) > 0) {
			t.Errorf("%s: %+v, want reasons %v", tc.name, got, tc.reasons)
		}
	}
}

func TestAssessWeakRetrievalAndLowCoverage(t *testing.T) {
	mid := Assess(Result{
		Weak:     true,
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		question: "brackwater retry backoff",
		shown:    []string{"Brackwater uses a queue."},
	}, Verification{Claims: []Claim{{Verdict: Supported}}})
	if !mid.Recommend || !mid.Weak || !almostEqual(mid.TermCoverage, 1.0/3.0) || !slices.Equal(mid.Reasons, []string{"weak_retrieval"}) {
		t.Errorf("weak with 1/3 coverage: %+v", mid)
	}

	zero := Assess(Result{
		Weak:     true,
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		question: "brackwater retry backoff",
		shown:    []string{"Unrelated weather report."},
	}, Verification{Claims: []Claim{{Verdict: Supported}}})
	if !zero.Recommend || !slices.Equal(zero.Reasons, []string{"weak_retrieval", "low_term_coverage"}) {
		t.Errorf("weak with 0 coverage: %+v", zero)
	}
}

func TestAssessVerificationShare(t *testing.T) {
	base := Result{
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		question: "brackwater retries",
		shown:    []string{"Brackwater retries failed jobs."},
	}

	low := Assess(base, Verification{Claims: []Claim{
		{Verdict: Supported},
		{Verdict: Unsupported},
		{Verdict: Unsupported},
	}})
	if !low.Recommend || !almostEqual(low.VerifiedShare, 1.0/3.0) || !slices.Equal(low.Reasons, []string{"low_verification"}) {
		t.Errorf("1/3 supported: %+v", low)
	}

	half := Assess(base, Verification{Claims: []Claim{
		{Verdict: Supported},
		{Verdict: Partly},
	}})
	if half.Recommend || !almostEqual(half.VerifiedShare, 0.5) {
		t.Errorf("1/2 supported should not abstain: %+v", half)
	}

	partlyAndUnsupported := Assess(base, Verification{Claims: []Claim{
		{Verdict: Partly},
		{Verdict: Unsupported},
	}})
	if !partlyAndUnsupported.Recommend || !almostEqual(partlyAndUnsupported.VerifiedShare, 0) || !slices.Equal(partlyAndUnsupported.Reasons, []string{"low_verification"}) {
		t.Errorf("0/2 supported: %+v", partlyAndUnsupported)
	}

	singleWithUnchecked := Assess(base, Verification{Claims: []Claim{
		{Verdict: Unsupported},
		{Verdict: Unchecked},
		{Verdict: Unchecked},
	}})
	if singleWithUnchecked.Recommend || !almostEqual(singleWithUnchecked.VerifiedShare, 0) {
		t.Errorf("fewer than 2 checked claims should not abstain: %+v", singleWithUnchecked)
	}

	noneChecked := Assess(base, Verification{Claims: []Claim{{Verdict: Unchecked}}})
	if noneChecked.Recommend || !almostEqual(noneChecked.VerifiedShare, 0) {
		t.Errorf("0 checked claims: %+v", noneChecked)
	}
}

func TestAssessNoCitations(t *testing.T) {
	got := Assess(Result{
		Sources:  []Source{{N: 1}},
		Cited:    []int{},
		question: "brackwater retries",
		shown:    []string{"Brackwater retries failed jobs."},
	}, Verification{})
	if !got.Recommend || !slices.Equal(got.Reasons, []string{"no_citations"}) {
		t.Errorf("sources without citations: %+v", got)
	}

	noSources := Assess(Result{question: "brackwater", shown: []string{"Brackwater."}}, Verification{})
	if noSources.Recommend {
		t.Errorf("no sources should not trigger no_citations: %+v", noSources)
	}
}

func TestAssessConflictsUnresolvedVsMajorityResolved(t *testing.T) {
	makeCase := func(agreeA, agreeB int, contested bool) *Abstain {
		var cA, cB []string
		if contested {
			cA, cB = []string{"b1"}, []string{"a1"}
		}

		res := Result{
			Sources:  []Source{{N: 1}, {N: 2}},
			Cited:    []int{1, 2},
			question: "when did the bridge open",
			shown:    []string{"The bridge opened in 2016.", "The bridge opened in 2019."},
			facts: []readFact{
				{n: 1, LabFact: facts.LabFact{ID: "a1", Quote: "The bridge opened in 2016.", Agree: agreeA, Contested: cA}},
				{n: 2, LabFact: facts.LabFact{ID: "b1", Quote: "The bridge opened in 2019.", Agree: agreeB, Contested: cB}},
			},
		}
		v := Verification{
			Claims: []Claim{{Verdict: Supported, Cites: []int{1}, Agree: agreeA}},
			Conflicts: []Conflict{
				{A: 1, B: 2, About: "opening year", QuoteA: "The bridge opened in 2016.", QuoteB: "The bridge opened in 2019."},
			},
		}

		return Assess(res, v)
	}

	if got := makeCase(1, 1, true); !got.UnresolvedConflict || !got.Recommend || !slices.Equal(got.Reasons, []string{"unresolved_conflict"}) {
		t.Errorf("1 vs 1 conflict: %+v", got)
	}

	if got := makeCase(3, 2, true); !got.UnresolvedConflict || !got.Recommend {
		t.Errorf("3 vs 2 conflict has no clear majority: %+v", got)
	}

	if got := makeCase(3, 1, true); got.UnresolvedConflict || got.Recommend || got.MaxAgree != 3 {
		t.Errorf("3 vs 1 conflict should be resolved by majority: %+v", got)
	}

	if got := makeCase(2, 1, true); got.UnresolvedConflict || got.Recommend || got.MaxAgree != 2 {
		t.Errorf("2 vs 1 conflict should be resolved by majority: %+v", got)
	}

	if got := makeCase(3, 1, false); got.UnresolvedConflict || got.Recommend {
		t.Errorf("LLM conflict matched to 3 vs 1 facts by quote should be resolved: %+v", got)
	}

	llmOnly := Assess(Result{
		Sources:  []Source{{N: 1}, {N: 2}},
		Cited:    []int{1},
		question: "zig vs rust",
		shown:    []string{"Zig is faster than Rust.", "Rust is faster than Zig."},
	}, Verification{
		Claims:    []Claim{{Verdict: Supported, Cites: []int{1}}},
		Conflicts: []Conflict{{A: 1, B: 2, About: "speed", QuoteA: "Zig is faster than Rust.", QuoteB: "Rust is faster than Zig."}},
	})
	if !llmOnly.UnresolvedConflict || !llmOnly.Recommend || !slices.Equal(llmOnly.Reasons, []string{"unresolved_conflict"}) {
		t.Errorf("LLM conflict without facts defaults to 1 vs 1 unresolved: %+v", llmOnly)
	}
}

func TestVerifyAttachesAbstainWithoutDroppingAnswer(t *testing.T) {
	shown := []string{"The weather in Paris is sunny in June."}
	c := &checker{replies: map[string]string{
		"Quantum computers need cryogenic cooling.":    `{"verdict": "unsupported", "quote": ""}`,
		"Error correction requires surface codes too.": `{"verdict": "unsupported", "quote": ""}`,
	}}

	s := (&Service{}).Verifies(c, VerifyConfig{MaxClaims: 5, MaxTokens: 100, Timeout: time.Minute})
	res := Result{
		Answer:   "Quantum computers need cryogenic cooling [1]. Error correction requires surface codes too [1].",
		Weak:     true,
		Sources:  []Source{{N: 1}},
		Cited:    []int{1},
		shown:    shown,
		question: "quantum error correction thresholds",
	}

	v, err := s.Verify(context.Background(), res, VerifyEvents{})
	if err != nil {
		t.Fatal(err)
	}

	if v.Abstain == nil || !v.Abstain.Recommend || !v.Abstain.Weak {
		t.Fatalf("v.Abstain = %+v; want non-nil recommending abstain", v.Abstain)
	}

	wantReasons := []string{"weak_retrieval", "low_term_coverage", "low_verification"}
	if !slices.Equal(v.Abstain.Reasons, wantReasons) {
		t.Errorf("reasons = %v, want %v", v.Abstain.Reasons, wantReasons)
	}

	if res.Answer == "" || len(v.Parts) == 0 {
		t.Error("answer text must never be dropped")
	}

	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	var decoded Verification
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.Abstain == nil || !decoded.Abstain.Recommend {
		t.Errorf("json round-trip: %s, %v", raw, err)
	}
}
