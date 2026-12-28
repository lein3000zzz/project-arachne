package answer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"web-crawler/internal/facts"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
)

// scriptedChat returns predetermined responses in order and checks that calls
// execute sequentially (never overlapping).
type scriptedChat struct {
	model     string
	responses []llm.Response
	errs      []error
	requests  []llm.Request
	scopes    []string
	active    atomic.Int32
	maxActive atomic.Int32
}

func (c *scriptedChat) Model() string {
	if c.model != "" {
		return c.model
	}

	return "scripted-chat"
}

func (c *scriptedChat) Stream(ctx context.Context, req llm.Request, onDelta func(string) error) (llm.Response, error) {
	cur := c.active.Add(1)
	defer c.active.Add(-1)

	for {
		prev := c.maxActive.Load()
		if cur <= prev || c.maxActive.CompareAndSwap(prev, cur) {
			break
		}
	}

	idx := len(c.requests)
	c.requests = append(c.requests, req)

	scope, _ := llm.UsageScopeFrom(ctx)
	c.scopes = append(c.scopes, scope)

	if idx < len(c.errs) && c.errs[idx] != nil {
		return llm.Response{}, c.errs[idx]
	}

	if idx >= len(c.responses) {
		return llm.Response{}, errors.New("unexpected extra LLM call")
	}

	resp := c.responses[idx]
	if onDelta != nil && resp.Text != "" {
		if err := onDelta(resp.Text); err != nil {
			return llm.Response{}, err
		}
	}

	return resp, nil
}

func TestCompareBaselineDisablesLedgerAndHarnessRunsFullVerification(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{
		{URL: "https://a.dev/", Title: "Source A", Snippet: "Chiefs compete with the state. Filler weather sentence. Henn measures capacity by distance."},
		{URL: "https://b.dev/", Title: "Source B", Snippet: "Henn measures capacity by roads. Extra commentary here."},
	}}

	ledger := &fakeLedger{facts: []facts.LabFact{
		{ID: "a1", URL: "https://a.dev/", Quote: "Chiefs compete with the state.", Agree: 3},
		{ID: "a2", URL: "https://a.dev/", Quote: "Henn measures capacity by distance.", About: "capacity metric", Agree: 1, Contested: []string{"b1"}},
		{ID: "b1", URL: "https://b.dev/", Quote: "Henn measures capacity by roads.", About: "capacity metric", Agree: 1, Contested: []string{"a2"}},
	}}
	ledger.digest(search.results[0])
	ledger.digest(search.results[1])

	chat := &scriptedChat{
		model: "qwen3:4b",
		responses: []llm.Response{
			{
				Text:  "Chiefs compete with the state [1]. Henn measures capacity by distance [1].",
				Usage: llm.Usage{InputTokens: 140, OutputTokens: 20},
			},
			{
				Text:  "Chiefs compete with the state [1]. Sources disagree on how Henn measures capacity [1][2].",
				Usage: llm.Usage{InputTokens: 190, OutputTokens: 25},
			},
		},
	}

	ver := &checker{replies: map[string]string{
		"Chiefs compete with the state.":                         `{"verdict": "supported", "quote": "Chiefs compete with the state."}`,
		"Sources disagree on how Henn measures capacity [1][2].": `{"verdict": "partly", "quote": "Henn measures capacity by distance."}`,
		"Sources disagree on how Henn measures capacity.":        `{"verdict": "partly", "quote": "Henn measures capacity by distance."}`,
	}}

	s, err := New(search, chat, Config{Sources: 3, MaxTokens: 256})
	if err != nil {
		t.Fatal(err)
	}

	s.ReadsFacts(ledger)
	s.Verifies(ver, VerifyConfig{MaxClaims: 5, MaxTokens: 120, Timeout: time.Minute})

	res, err := s.Compare(context.Background(), Request{
		Query:   "How do chiefs relate to the state and how does Henn measure capacity?",
		OwnerID: "lein",
		LabURLs: []string{"https://a.dev/", "https://b.dev/"},
		LabOnly: true,
		Note:    `The labs hold little on "Capacity".`,
	})
	if err != nil {
		t.Fatalf("Compare returned error: %v", err)
	}

	if chat.maxActive.Load() != 1 {
		t.Errorf("max concurrent LLM calls = %d, want 1 (sequential)", chat.maxActive.Load())
	}

	if !slices.Equal(ledger.owners, []string{"lein"}) {
		t.Errorf("the ledger was read as %q, want who asked, by the harness alone", ledger.owners)
	}

	if len(chat.requests) != 2 {
		t.Fatalf("expected 2 chat calls (baseline + harness), got %d", len(chat.requests))
	}

	// Baseline prompt must read plain passages with filler, no Fact Ledger annotations, no disagreement block, and no coverage note.
	basePrompt := chat.requests[0].Messages[0].Content
	if !strings.Contains(basePrompt, "Filler weather sentence.") {
		t.Errorf("baseline prompt should contain raw passage filler:\n%s", basePrompt)
	}

	for _, forbidden := range []string{"stated by 3 independent texts", "Sources the ledger found contradicting each other", "Note: The labs hold little"} {
		if strings.Contains(basePrompt, forbidden) {
			t.Errorf("baseline prompt must not include %q:\n%s", forbidden, basePrompt)
		}
	}

	// Harness prompt must include Fact Ledger annotations, disagreement block, and coverage note.
	harnessPrompt := chat.requests[1].Messages[0].Content
	for _, want := range []string{
		"stated by 3 independent texts",
		"Sources the ledger found contradicting each other:",
		`Note: The labs hold little on "Capacity".`,
	} {
		if !strings.Contains(harnessPrompt, want) {
			t.Errorf("harness prompt missing %q:\n%s", want, harnessPrompt)
		}
	}

	// Baseline arm assertions.
	if res.Baseline.Mode != CompareModeBaseline || res.Baseline.Abstention != nil || res.Baseline.VerifiedClaims != 0 || res.Baseline.Read != nil {
		t.Errorf("baseline arm = %+v", res.Baseline)
	}

	if res.Baseline.InputTokens != 140 || res.Baseline.OutputTokens != 20 || len(res.Baseline.Sources) != 2 {
		t.Errorf("baseline tokens/sources = %+v", res.Baseline)
	}

	// Harness arm assertions.
	if res.Harness.Mode != CompareModeHarness || res.Harness.Read == nil || res.Harness.Read.Facts != 3 {
		t.Errorf("harness arm read/mode = %+v", res.Harness)
	}

	if res.Harness.VerifiedClaims != 2 || res.Harness.SupportedClaims != 1 || res.Harness.PartlyClaims != 1 || res.Harness.UnsupportedClaims != 0 {
		t.Errorf("harness claim counts = verified:%d supported:%d partly:%d unsupported:%d",
			res.Harness.VerifiedClaims, res.Harness.SupportedClaims, res.Harness.PartlyClaims, res.Harness.UnsupportedClaims)
	}

	if len(res.Harness.Conflicts) != 1 {
		t.Errorf("harness conflicts = %+v, want 1 known ledger conflict", res.Harness.Conflicts)
	}

	if res.Harness.Abstention == nil || !res.Harness.Abstention.Recommend || !res.Harness.Abstention.UnresolvedConflict {
		t.Errorf("harness abstention = %+v, want recommend=true with unresolved_conflict", res.Harness.Abstention)
	}

	// Diff assertions.
	if !res.Diff.HarnessAbstained || res.Diff.ConflictCount != 1 || res.Diff.VerifiedSupportRate != 0.5 {
		t.Errorf("diff = %+v", res.Diff)
	}

	if res.Diff.BaselineSourceCount != 2 || res.Diff.HarnessSourceCount != 2 {
		t.Errorf("diff source counts = %+v", res.Diff)
	}

	wantTokenDelta := (190 + 25) - (140 + 20)
	if res.Diff.TokenDelta != wantTokenDelta {
		t.Errorf("token delta = %d, want %d", res.Diff.TokenDelta, wantTokenDelta)
	}

	if res.Diff.Summary == "" || strings.Contains(res.Diff.Summary, "\n") {
		t.Errorf("summary must be concise 1-line text, got %q", res.Diff.Summary)
	}
}

func TestCompareCleanSupportedHarnessWithoutAbstention(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{
		{URL: "https://go.dev/doc", Title: "Go Doc", Snippet: "Goroutines communicate over typed channels cleanly."},
	}}
	chat := &scriptedChat{
		responses: []llm.Response{
			{Text: "Goroutines communicate over typed channels [1].", Usage: llm.Usage{InputTokens: 50, OutputTokens: 10}},
			{Text: "Goroutines communicate over typed channels [1].", Usage: llm.Usage{InputTokens: 60, OutputTokens: 12}},
		},
	}
	ver := &checker{replies: map[string]string{
		"Goroutines communicate over typed channels.": `{"verdict": "supported", "quote": "Goroutines communicate over typed channels"}`,
	}}

	s, _ := New(search, chat, Config{Sources: 2, MaxTokens: 128})
	s.Verifies(ver, VerifyConfig{MaxClaims: 4, MaxTokens: 100, Timeout: time.Minute})

	res, err := s.Compare(context.Background(), Request{Query: "How do goroutines communicate?"})
	if err != nil {
		t.Fatal(err)
	}

	if res.Diff.HarnessAbstained {
		t.Errorf("expected no abstention, got %+v", res.Harness.Abstention)
	}

	if res.Diff.VerifiedSupportRate != 1.0 || res.Harness.SupportedClaims != 1 || res.Harness.VerifiedClaims != 1 {
		t.Errorf("unexpected support rate/counts: diff=%+v harness=%+v", res.Diff, res.Harness)
	}

	if !strings.Contains(res.Diff.Summary, "1/1 claims supported") {
		t.Errorf("unexpected summary: %q", res.Diff.Summary)
	}
}

func TestCompareWithoutVerifierStillAssessesAbstention(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{
		{URL: "https://a.dev/", Title: "A", Snippet: "Goroutines communicate over channels."},
	}}
	chat := &scriptedChat{
		responses: []llm.Response{
			{Text: "No citation answer.", Usage: llm.Usage{InputTokens: 30, OutputTokens: 5}},
			{Text: "No citation answer.", Usage: llm.Usage{InputTokens: 30, OutputTokens: 5}},
		},
	}

	s, _ := New(search, chat, Config{Sources: 2, MaxTokens: 128})

	res, err := s.Compare(context.Background(), Request{Query: "goroutines channels"})
	if err != nil {
		t.Fatal(err)
	}

	if res.Harness.Abstention == nil || !res.Harness.Abstention.Recommend {
		t.Errorf("expected abstention assessment even without verifier, got %+v", res.Harness.Abstention)
	}

	if !res.Diff.HarnessAbstained {
		t.Errorf("diff should reflect abstention: %+v", res.Diff)
	}
}

func TestCompareErrors(t *testing.T) {
	s, _ := New(&fakeSearch{}, &scriptedChat{}, Config{Sources: 2, MaxTokens: 128})

	if _, err := s.Compare(context.Background(), Request{Query: "   "}); !errors.Is(err, retrieval.ErrEmptyQuery) {
		t.Errorf("empty query err = %v, want ErrEmptyQuery", err)
	}

	if _, err := s.Compare(context.Background(), Request{Query: "missing sources"}); !errors.Is(err, ErrNoSources) {
		t.Errorf("no sources err = %v, want ErrNoSources", err)
	}
}
