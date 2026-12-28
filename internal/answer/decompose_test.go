package answer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/facts"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
)

// querySearch returns results keyed by query substring so multi-hop tests can
// return distinct sources (or none) for each sub-question.
type querySearch struct {
	bySubstr map[string][]retrieval.Result
	queries  []string
}

func (q *querySearch) Search(_ context.Context, req retrieval.Request) ([]retrieval.Result, error) {
	q.queries = append(q.queries, req.Query)

	for substr, results := range q.bySubstr {
		if strings.Contains(strings.ToLower(req.Query), strings.ToLower(substr)) {
			return results, nil
		}
	}

	return nil, nil
}

func TestDecomposeAtomicFallbackRunsSingleHopWithoutSynthesis(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{
		{URL: "https://go.dev/spec", Title: "Go Spec", Snippet: "Channels are typed conduits for goroutine communication."},
	}}
	chat := &scriptedChat{
		responses: []llm.Response{
			{Text: `{"atomic": true, "subquestions": []}`, Usage: llm.Usage{InputTokens: 40, OutputTokens: 10}},
			{Text: "Channels are typed conduits for goroutine communication [1].", Usage: llm.Usage{InputTokens: 90, OutputTokens: 15}},
		},
	}
	ver := &checker{replies: map[string]string{
		"Channels are typed conduits for goroutine communication.": `{"verdict": "supported", "quote": "Channels are typed conduits for goroutine communication"}`,
	}}

	s, _ := New(search, chat, Config{Sources: 3, MaxTokens: 256})
	s.Verifies(ver, VerifyConfig{MaxClaims: 5, MaxTokens: 100, Timeout: time.Minute})

	res, err := s.Decompose(context.Background(), Request{Query: "What are Go channels?"})
	if err != nil {
		t.Fatalf("Decompose error: %v", err)
	}

	if res.Decomposed {
		t.Error("expected Decomposed=false for atomic question")
	}

	if len(res.Hops) != 1 || res.Hops[0].Status != HopSupported || res.Hops[0].Index != 1 {
		t.Fatalf("hops = %+v", res.Hops)
	}

	if len(chat.requests) != 2 {
		t.Errorf("expected exactly 2 chat calls (plan + single hop, no synthesis), got %d", len(chat.requests))
	}

	if !chat.requests[0].JSON || chat.requests[0].MaxTokens != decomposeMaxToks {
		t.Errorf("plan call must use JSON mode with max_tokens=%d, got %+v", decomposeMaxToks, chat.requests[0])
	}

	if res.PartialAbstention || res.AllInsufficient {
		t.Errorf("unexpected abstention flags: partial=%v all=%v", res.PartialAbstention, res.AllInsufficient)
	}

	if res.Answer != "Channels are typed conduits for goroutine communication [1]." {
		t.Errorf("answer = %q", res.Answer)
	}

	if res.Usage.InputTokens != 130 || res.Usage.OutputTokens != 25 {
		t.Errorf("usage = %+v, want 130 in / 25 out", res.Usage)
	}
}

func TestDecomposeInvalidJSONAndTooFewSubquestionsFallback(t *testing.T) {
	cases := []struct {
		name      string
		planReply string
	}{
		{"invalid JSON", "I cannot format JSON right now."},
		{"single unique subquestion after dedupe", `{"atomic": false, "subquestions": ["What are Go channels?", "  what are go channels? ", "   "]}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			search := &fakeSearch{results: []retrieval.Result{
				{URL: "https://go.dev/spec", Title: "Go Spec", Snippet: "Channels are typed conduits for goroutine communication."},
			}}
			chat := &scriptedChat{
				responses: []llm.Response{
					{Text: tc.planReply, Usage: llm.Usage{InputTokens: 30, OutputTokens: 8}},
					{Text: "Channels are typed conduits for goroutine communication [1].", Usage: llm.Usage{InputTokens: 80, OutputTokens: 12}},
				},
			}
			ver := &checker{replies: map[string]string{
				"Channels are typed conduits for goroutine communication.": `{"verdict": "supported", "quote": "Channels are typed conduits for goroutine communication"}`,
			}}

			s, _ := New(search, chat, Config{Sources: 3, MaxTokens: 256})
			s.Verifies(ver, VerifyConfig{MaxClaims: 5, MaxTokens: 100, Timeout: time.Minute})

			res, err := s.Decompose(context.Background(), Request{Query: "What are Go channels?"})
			if err != nil {
				t.Fatal(err)
			}

			if res.Decomposed || len(res.Hops) != 1 || res.Hops[0].Status != HopSupported {
				t.Errorf("expected single-hop fallback, got decomposed=%v hops=%+v", res.Decomposed, res.Hops)
			}
		})
	}
}

func TestDecomposeThreeHopAllSupportedMergesSourcesAndRemapsCitations(t *testing.T) {
	search := &querySearch{bySubstr: map[string][]retrieval.Result{
		"memory": {
			{URL: "https://a.dev/rust", Title: "Rust Book", Snippet: "Rust enforces memory safety at compile time using ownership."},
			{URL: "https://shared.dev/bench", Title: "Bench", Snippet: "Both Rust and Go compile to native machine code."},
		},
		"garbage": {
			{URL: "https://shared.dev/bench", Title: "Bench", Snippet: "Both Rust and Go compile to native machine code."},
			{URL: "https://b.dev/go", Title: "Go Runtime", Snippet: "Go uses a concurrent tri-color garbage collector."},
		},
		"compile": {
			{URL: "https://c.dev/build", Title: "Build Times", Snippet: "Go prioritizes fast incremental compilation speeds."},
		},
	}}

	chat := &scriptedChat{
		responses: []llm.Response{
			{
				Text:  "```json\n{\"atomic\": false, \"subquestions\": [\"How does Rust handle memory safety?\", \"How does Go handle garbage collection?\", \"How fast does Go compile?\"]}\n```",
				Usage: llm.Usage{InputTokens: 50, OutputTokens: 35},
			},
			{
				Text:  "Rust enforces memory safety at compile time using ownership [1]. It compiles to native machine code [2].",
				Usage: llm.Usage{InputTokens: 100, OutputTokens: 20},
			},
			{
				Text:  "Go compiles to native code [1] and uses a concurrent tri-color garbage collector [2].",
				Usage: llm.Usage{InputTokens: 100, OutputTokens: 20},
			},
			{
				Text:  "Go prioritizes fast incremental compilation speeds [1].",
				Usage: llm.Usage{InputTokens: 90, OutputTokens: 12},
			},
			{
				Text:  "Rust ensures memory safety via compile-time ownership [1], whereas Go relies on a concurrent garbage collector [3] and prioritizes fast incremental compilation [4]. Both compile to native code [2].",
				Usage: llm.Usage{InputTokens: 180, OutputTokens: 40},
			},
		},
	}

	ver := &checker{replies: map[string]string{
		"Rust enforces memory safety at compile time using ownership.":                  `{"verdict": "supported", "quote": "Rust enforces memory safety at compile time using ownership"}`,
		"It compiles to native machine code.":                                           `{"verdict": "supported", "quote": "compile to native machine code"}`,
		"Go compiles to native code and uses a concurrent tri-color garbage collector.": `{"verdict": "supported", "quote": "uses a concurrent tri-color garbage collector"}`,
		"Go prioritizes fast incremental compilation speeds.":                           `{"verdict": "supported", "quote": "Go prioritizes fast incremental compilation speeds"}`,
	}}

	s, _ := New(search, chat, Config{Sources: 3, MaxTokens: 256})
	s.Verifies(ver, VerifyConfig{MaxClaims: 5, MaxTokens: 100, Timeout: time.Minute})

	res, err := s.Decompose(context.Background(), Request{Query: "Compare Rust and Go on memory management, GC, and compile speed"})
	if err != nil {
		t.Fatalf("Decompose error: %v", err)
	}

	if !res.Decomposed || len(res.Hops) != 3 {
		t.Fatalf("expected 3 decomposed hops, got decomposed=%v len=%d", res.Decomposed, len(res.Hops))
	}

	if chat.maxActive.Load() != 1 {
		t.Errorf("expected sequential calls, maxActive=%d", chat.maxActive.Load())
	}

	for i, h := range res.Hops {
		if h.Index != i+1 || h.Status != HopSupported || h.SupportedCount == 0 {
			t.Errorf("hop %d = %+v, want supported", i, h)
		}
	}

	if res.PartialAbstention || res.AllInsufficient {
		t.Errorf("unexpected abstention flags: partial=%v all=%v", res.PartialAbstention, res.AllInsufficient)
	}

	// 4 unique URLs across the 3 hops (shared.dev/bench deduplicated).
	if len(res.Sources) != 4 {
		t.Fatalf("merged sources = %d, want 4 deduplicated sources: %+v", len(res.Sources), res.Sources)
	}

	if res.Sources[0].URL != "https://a.dev/rust" || res.Sources[1].URL != "https://shared.dev/bench" ||
		res.Sources[2].URL != "https://b.dev/go" || res.Sources[3].URL != "https://c.dev/build" {
		t.Errorf("unexpected merged source order: %+v", res.Sources)
	}

	// Synthesis prompt must remap Hop 2's [1],[2] -> [2],[3] and Hop 3's [1] -> [4].
	synthPrompt := chat.requests[4].Messages[0].Content
	for _, want := range []string{
		"Hop 1 [status: supported]",
		"Hop 2 [status: supported]",
		"Hop 3 [status: supported]",
		"native code [2] and uses a concurrent tri-color garbage collector [3]",
		"fast incremental compilation speeds [4]",
	} {
		if !strings.Contains(synthPrompt, want) {
			t.Errorf("synthesis prompt missing %q:\n%s", want, synthPrompt)
		}
	}

	if len(res.Cited) != 4 {
		t.Errorf("cited = %v, want [1 3 4 2]", res.Cited)
	}

	if res.Usage.InputTokens != 520 || res.Usage.OutputTokens != 127 {
		t.Errorf("usage = %+v, want 520 in / 127 out", res.Usage)
	}
}

func TestDecomposePartialAbstentionOmitsInsufficientHopAnswerFromSynthesis(t *testing.T) {
	search := &querySearch{bySubstr: map[string][]retrieval.Result{
		"goroutine": {
			{URL: "https://go.dev/doc", Title: "Go Doc", Snippet: "Goroutines are lightweight threads managed by the Go runtime."},
		},
		"mars": {
			{URL: "https://go.dev/misc", Title: "Misc", Snippet: "Go 1.24 improved SwissTable map performance."},
		},
	}}

	chat := &scriptedChat{
		responses: []llm.Response{
			{
				Text:  `{"atomic": false, "subquestions": ["What are goroutines in Go?", "What is the Mars latency of Go RPC?"]}`,
				Usage: llm.Usage{InputTokens: 40, OutputTokens: 20},
			},
			{
				Text:  "Goroutines are lightweight threads managed by the Go runtime [1].",
				Usage: llm.Usage{InputTokens: 80, OutputTokens: 15},
			},
			{
				Text:  "SECRET_UNVERIFIED_HALLUCINATION about Mars latency is 42ms [1].",
				Usage: llm.Usage{InputTokens: 80, OutputTokens: 15},
			},
			{
				Text:  "Goroutines are lightweight threads managed by the Go runtime [1]. However, there was insufficient evidence to answer the Mars latency question.",
				Usage: llm.Usage{InputTokens: 120, OutputTokens: 25},
			},
		},
	}

	ver := &checker{replies: map[string]string{
		"Goroutines are lightweight threads managed by the Go runtime.": `{"verdict": "supported", "quote": "Goroutines are lightweight threads managed by the Go runtime"}`,
		"SECRET_UNVERIFIED_HALLUCINATION about Mars latency is 42ms.":   `{"verdict": "unsupported", "quote": ""}`,
	}}

	s, _ := New(search, chat, Config{Sources: 3, MaxTokens: 256})
	s.Verifies(ver, VerifyConfig{MaxClaims: 5, MaxTokens: 100, Timeout: time.Minute})

	res, err := s.Decompose(context.Background(), Request{Query: "What are goroutines and what is Go RPC latency on Mars?"})
	if err != nil {
		t.Fatalf("Decompose error: %v", err)
	}

	if !res.Decomposed || !res.PartialAbstention || res.AllInsufficient {
		t.Fatalf("flags: decomposed=%v partial=%v all=%v", res.Decomposed, res.PartialAbstention, res.AllInsufficient)
	}

	if res.Hops[0].Status != HopSupported || res.Hops[1].Status != HopInsufficient {
		t.Fatalf("hop statuses = %s, %s; want supported, insufficient", res.Hops[0].Status, res.Hops[1].Status)
	}

	// Ensure synthesis prompt explicitly marks hop 2 insufficient and does NOT leak unverified answer text.
	synthPrompt := chat.requests[3].Messages[0].Content
	if !strings.Contains(synthPrompt, "Hop 2 [status: insufficient]") {
		t.Errorf("synthesis prompt missing insufficient status:\n%s", synthPrompt)
	}

	if strings.Contains(synthPrompt, "SECRET_UNVERIFIED_HALLUCINATION") {
		t.Errorf("synthesis prompt leaked unverified insufficient hop text:\n%s", synthPrompt)
	}
}

func TestDecomposeAllInsufficientReturnsDeterministicRefusalWithoutSynthesis(t *testing.T) {
	// Neither sub-question returns any sources.
	search := &querySearch{bySubstr: map[string][]retrieval.Result{}}

	chat := &scriptedChat{
		responses: []llm.Response{
			{
				Text:  `{"atomic": false, "subquestions": ["What is the revenue of Acme Corp in 2030?", "Who is Acme Corp's CEO in 2030?"]}`,
				Usage: llm.Usage{InputTokens: 40, OutputTokens: 20},
			},
			// No further responses configured: if synthesis were called, scriptedChat would error!
		},
	}

	s, _ := New(search, chat, Config{Sources: 3, MaxTokens: 256})

	res, err := s.Decompose(context.Background(), Request{Query: "What is Acme Corp's 2030 revenue and CEO?"})
	if err != nil {
		t.Fatalf("Decompose error: %v", err)
	}

	if !res.Decomposed || !res.PartialAbstention || !res.AllInsufficient {
		t.Fatalf("flags: decomposed=%v partial=%v all=%v", res.Decomposed, res.PartialAbstention, res.AllInsufficient)
	}

	if len(chat.requests) != 1 {
		t.Errorf("expected only 1 LLM call (plan), got %d (synthesis must not run when all hops are insufficient)", len(chat.requests))
	}

	for _, want := range []string{
		"Insufficient verified evidence",
		"What is the revenue of Acme Corp in 2030?",
		"Who is Acme Corp's CEO in 2030?",
	} {
		if !strings.Contains(res.Answer, want) {
			t.Errorf("refusal answer missing %q:\n%s", want, res.Answer)
		}
	}
}

func TestDecomposeCapsAtFourSubquestionsAndDetectsContestedHop(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{
		{URL: "https://a.dev/", Title: "A", Snippet: "Henn measures capacity by distance."},
		{URL: "https://b.dev/", Title: "B", Snippet: "Henn measures capacity by roads."},
	}}
	ledger := &fakeLedger{facts: []facts.LabFact{
		{ID: "a1", URL: "https://a.dev/", Quote: "Henn measures capacity by distance.", About: "capacity", Agree: 1, Contested: []string{"b1"}},
		{ID: "b1", URL: "https://b.dev/", Quote: "Henn measures capacity by roads.", About: "capacity", Agree: 1, Contested: []string{"a1"}},
	}}
	ledger.digest(search.results[0])
	ledger.digest(search.results[1])

	chat := &scriptedChat{
		responses: []llm.Response{
			{Text: `{"atomic": false, "subquestions": ["Henn capacity metric 1?", "Henn capacity metric 2?", "Henn capacity metric 3?", "Henn capacity metric 4?", "Henn capacity metric 5?"]}`},
			{Text: "Henn measures capacity by distance [1]."},
			{Text: "Henn measures capacity by distance [1]."},
			{Text: "Henn measures capacity by distance [1]."},
			{Text: "Henn measures capacity by distance [1]."},
			{Text: "Sources disagree on how Henn measures capacity [1][2]."},
		},
	}
	ver := &checker{replies: map[string]string{
		"Henn measures capacity by distance.": `{"verdict": "supported", "quote": "Henn measures capacity by distance."}`,
	}}

	s, _ := New(search, chat, Config{Sources: 3, MaxTokens: 256})
	s.ReadsFacts(ledger)
	s.Verifies(ver, VerifyConfig{MaxClaims: 5, MaxTokens: 100, Timeout: time.Minute})

	res, err := s.Decompose(context.Background(), Request{
		Query:   "How does Henn measure capacity across metrics?",
		OwnerID: "lein",
		LabURLs: []string{"https://a.dev/", "https://b.dev/"},
		LabOnly: true,
	})
	if err != nil {
		t.Fatalf("Decompose error: %v", err)
	}

	if len(res.Hops) != maxSubQuestions {
		t.Fatalf("expected subquestions capped at %d, got %d", maxSubQuestions, len(res.Hops))
	}

	if !slices.Equal(slices.Compact(ledger.owners), []string{"lein"}) {
		t.Errorf("the hops read the ledger as %q, want who asked", ledger.owners)
	}

	if res.Hops[0].Status != HopContested || res.Hops[0].ConflictCount != 1 {
		t.Errorf("expected contested hop with 1 conflict, got %+v", res.Hops[0])
	}

	if res.PartialAbstention || res.AllInsufficient {
		t.Errorf("contested hop should not trigger insufficiency abstention: partial=%v all=%v", res.PartialAbstention, res.AllInsufficient)
	}
}

func TestDecomposeErrors(t *testing.T) {
	s, _ := New(&fakeSearch{}, &scriptedChat{errs: []error{llm.ErrNoModel}}, Config{Sources: 2, MaxTokens: 128})

	if _, err := s.Decompose(context.Background(), Request{Query: ""}); !errors.Is(err, retrieval.ErrEmptyQuery) {
		t.Errorf("empty query err = %v, want ErrEmptyQuery", err)
	}

	if _, err := s.Decompose(context.Background(), Request{Query: "Compare X and Y"}); !errors.Is(err, llm.ErrNoModel) {
		t.Errorf("provider error = %v, want ErrNoModel", err)
	}
}
