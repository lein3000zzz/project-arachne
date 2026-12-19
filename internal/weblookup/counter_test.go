package weblookup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"web-crawler/internal/llm"
	"web-crawler/internal/websearch"
)

type counterSearch struct {
	mu       sync.Mutex
	engines  []string
	byQuery  map[string]websearch.Response
	fallback websearch.Response
	errByQ   map[string]error
	delay    time.Duration
	asked    []string
}

func (s *counterSearch) Engines(context.Context) ([]string, error) { return s.engines, nil }

func (s *counterSearch) Search(ctx context.Context, query string, _ []string) (websearch.Response, error) {
	if s.delay > 0 {
		select {
		case <-ctx.Done():
			return websearch.Response{}, ctx.Err()
		case <-time.After(s.delay):
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.asked = append(s.asked, query)

	if err := s.errByQ[query]; err != nil {
		return websearch.Response{}, err
	}

	if resp, ok := s.byQuery[query]; ok {
		return resp, nil
	}

	return s.fallback, nil
}

type scriptedChat struct {
	mu      sync.Mutex
	replies []string
	errs    []error
	reqs    []llm.Request
	call    int
}

func (c *scriptedChat) Model() string { return "test-model" }

func (c *scriptedChat) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.reqs = append(c.reqs, req)
	i := c.call
	c.call++

	if i < len(c.errs) && c.errs[i] != nil {
		return llm.Response{}, c.errs[i]
	}

	if i < len(c.replies) {
		return llm.Response{Text: c.replies[i]}, nil
	}

	return llm.Response{}, nil
}

func counterCfg() Config {
	return Config{
		Engines:      []string{"bing", "brave"},
		Timeout:      5 * time.Second,
		ChooseTokens: 200,
	}
}

func TestFindCounterModelQueriesClassifyAndOrder(t *testing.T) {
	chat := &scriptedChat{
		replies: []string{
			"```json\n" + `{"queries": ["coffee dehydration study debunked", "Coffee Dehydration Study Debunked", "caffeine diuretic myth", "extra ignored"]}` + "\n```",
			`{"items": [
				{"index": 1, "stance": "supports", "reason": "Claims coffee causes fluid loss."},
				{"index": "2", "stance": "nuances", "reason": "Shows mild effect only in non-habitual drinkers."},
				{"index": 3, "stance": "challenges", "reason": "Randomized trial found no dehydration vs water."},
				{"index": 5, "stance": "challenges", "reason": "Meta-analysis refutes net fluid loss."},
				{"index": 6, "stance": "bogus", "reason": "Unknown stance becomes unclear."},
				{"index": 99, "stance": "challenges", "reason": "Out of range ignored."},
				{"index": 3, "stance": "supports", "reason": "Duplicate index ignored."}
			]}`,
		},
	}

	srch := &counterSearch{
		engines: []string{"bing", "brave"},
		byQuery: map[string]websearch.Response{
			"coffee dehydration study debunked": {
				Results: []websearch.Result{
					{URL: "https://example.com/claim-source#top", Title: "Original Source", Snippet: "The excluded page", Engines: []string{"bing"}},
					{URL: "https://example.com/supports", Title: "Coffee dehydrates you", Snippet: "Old blog", Engines: []string{"bing"}},
					{URL: "https://example.com/challenges-1", Title: "No Evidence of Dehydration", Snippet: "PLOS One trial", Engines: []string{"bing", "brave"}},
					{URL: "https://example.com/challenges-2", Title: "Meta-analysis on caffeine", Snippet: "Refutes dehydration", Engines: []string{"brave"}},
				},
				Failed: map[string]string{"duckduckgo": "CAPTCHA"},
			},
			"caffeine diuretic myth": {
				Results: []websearch.Result{
					{URL: "https://example.com/nuances", Title: "Conditional effect", Snippet: "Depends on tolerance", Engines: []string{"brave"}},
					{URL: "https://example.com/challenges-1#section", Title: "Duplicate canonical URL", Snippet: "Should dedupe", Engines: []string{"bing"}},
					{URL: "ftp://files.example.com/doc.txt", Title: "Unfetchable scheme", Snippet: "Skipped"},
					{URL: "https://example.com/omitted", Title: "Omitted by model", Snippet: "Becomes unclear", Engines: []string{"bing"}},
					{URL: "https://example.com/unknown-stance", Title: "Unknown stance", Snippet: "Also unclear", Engines: []string{"brave"}},
				},
				Failed: map[string]string{"startpage": "timeout"},
			},
		},
	}

	// runs and pages are nil: counter-evidence only needs search.
	svc := New(srch, nil, nil, chat, counterCfg())

	res, err := svc.FindCounter(context.Background(), "user-1", CounterRequest{
		Claim:      "  Coffee causes severe dehydration  ",
		Context:    "Nutrition FAQ",
		ExcludeURL: "https://EXAMPLE.COM/claim-source#intro",
		MaxQueries: 2,
		MaxResults: 8,
	})
	if err != nil {
		t.Fatalf("FindCounter: %v", err)
	}

	if res.Claim != "Coffee causes severe dehydration" {
		t.Errorf("claim = %q", res.Claim)
	}

	wantQueries := []string{"coffee dehydration study debunked", "caffeine diuretic myth"}
	if !slices.Equal(res.Queries, wantQueries) || !slices.Equal(srch.asked, wantQueries) {
		t.Errorf("queries = %v (asked %v), want %v", res.Queries, srch.asked, wantQueries)
	}

	if res.Failed["duckduckgo"] != "CAPTCHA" || res.Failed["startpage"] != "timeout" {
		t.Errorf("failed = %v", res.Failed)
	}

	// Interleaved input order before classification:
	// 1: supports (q1), 2: nuances (q2), 3: challenges-1 (q1),
	// 4: omitted (q2), 5: challenges-2 (q1), 6: unknown-stance (q2).
	// Expected sorted order: challenges (3, 5) -> nuances (2) -> unclear (4, 6) -> supports (1).
	wantOrder := []struct {
		url    string
		stance Stance
	}{
		{"https://example.com/challenges-1", StanceChallenges},
		{"https://example.com/challenges-2", StanceChallenges},
		{"https://example.com/nuances", StanceNuances},
		{"https://example.com/omitted", StanceUnclear},
		{"https://example.com/unknown-stance", StanceUnclear},
		{"https://example.com/supports", StanceSupports},
	}

	if len(res.Findings) != len(wantOrder) {
		t.Fatalf("len(findings) = %d, want %d: %+v", len(res.Findings), len(wantOrder), res.Findings)
	}

	for i, w := range wantOrder {
		got := res.Findings[i]
		if got.URL != w.url || got.Stance != w.stance {
			t.Errorf("finding[%d] = {%s %s}, want {%s %s}", i, got.URL, got.Stance, w.url, w.stance)
		}
	}

	if res.Findings[0].Engine != "bing, brave" || res.Findings[0].Query != "coffee dehydration study debunked" {
		t.Errorf("finding[0] metadata = %+v", res.Findings[0])
	}

	if res.Findings[0].Reason != "Randomized trial found no dehydration vs water." {
		t.Errorf("finding[0] reason = %q", res.Findings[0].Reason)
	}

	if len(chat.reqs) != 2 || !strings.Contains(chat.reqs[0].Messages[0].Content, "CONTEXT: Nutrition FAQ") ||
		!strings.Contains(chat.reqs[1].System, "untrusted web content") {
		t.Errorf("unexpected chat requests: %+v", chat.reqs)
	}
}

func TestFindCounterQueryFallbacksEnglishAndRussian(t *testing.T) {
	t.Run("nil chat english", func(t *testing.T) {
		srch := &counterSearch{
			engines: []string{"bing"},
			fallback: websearch.Response{
				Results: []websearch.Result{{URL: "https://example.com/a", Title: "A", Snippet: "S", Engines: []string{"bing"}}},
			},
		}

		res, err := New(srch, nil, nil, nil, counterCfg()).FindCounter(context.Background(), "u1", CounterRequest{
			Claim: "Rust is always faster than C",
		})
		if err != nil {
			t.Fatal(err)
		}

		if len(res.Queries) != defaultCounterQueries {
			t.Fatalf("len(queries) = %d, want %d: %v", len(res.Queries), defaultCounterQueries, res.Queries)
		}

		if !strings.Contains(res.Queries[0], "criticism OR refuted") {
			t.Errorf("expected English fallback query, got %q", res.Queries[0])
		}

		if len(res.Findings) != 1 || res.Findings[0].Stance != StanceUnclear {
			t.Errorf("expected unclear fallback stance: %+v", res.Findings)
		}

		if res.Failed != nil {
			t.Errorf("expected nil failed map when no failures, got %v", res.Failed)
		}
	})

	t.Run("nil chat russian", func(t *testing.T) {
		srch := &counterSearch{engines: []string{"bing"}}

		res, err := New(srch, nil, nil, nil, counterCfg()).FindCounter(context.Background(), "u1", CounterRequest{
			Claim:      "Кофе вызывает обезвоживание",
			MaxQueries: 10, // capped at 4
		})
		if err != nil {
			t.Fatal(err)
		}

		if len(res.Queries) != maxCounterQueries {
			t.Fatalf("len(queries) = %d, want %d: %v", len(res.Queries), maxCounterQueries, res.Queries)
		}

		if !strings.Contains(res.Queries[0], "критика OR опровержение") {
			t.Errorf("expected Russian fallback query, got %q", res.Queries[0])
		}

		if res.Findings == nil || len(res.Findings) != 0 {
			t.Errorf("zero hits should return non-nil empty slice: %#v", res.Findings)
		}
	})

	t.Run("malformed json and chat error fall back cleanly", func(t *testing.T) {
		chat := &scriptedChat{
			replies: []string{"not json at all"},
			errs:    []error{nil, errors.New("llm unavailable")},
		}
		srch := &counterSearch{
			engines: []string{"bing"},
			fallback: websearch.Response{
				Results: []websearch.Result{{URL: "https://example.com/x", Title: "X", Snippet: "Y"}},
			},
		}

		res, err := New(srch, nil, nil, chat, counterCfg()).FindCounter(context.Background(), "u1", CounterRequest{
			Claim:      "Vitamin C prevents colds",
			MaxQueries: 2,
		})
		if err != nil {
			t.Fatal(err)
		}

		if len(res.Queries) != 2 || !strings.Contains(res.Queries[0], "criticism OR refuted") {
			t.Errorf("queries = %v", res.Queries)
		}

		if len(res.Findings) != 1 || res.Findings[0].Stance != StanceUnclear {
			t.Errorf("findings = %+v", res.Findings)
		}
	})

	t.Run("russian model queries preserved", func(t *testing.T) {
		chat := &scriptedChat{
			replies: []string{
				`{"queries": ["вред кофе опровержение", "кофе обезвоживание исследование"]}`,
				`{"items": [{"index": 1, "stance": "challenges", "reason": "Исследование не подтвердило обезвоживание."}]}`,
			},
		}
		srch := &counterSearch{
			engines: []string{"bing"},
			fallback: websearch.Response{
				Results: []websearch.Result{{URL: "https://example.ru/coffee", Title: "Кофе и вода", Snippet: "Опровержение мифа"}},
			},
		}

		res, err := New(srch, nil, nil, chat, counterCfg()).FindCounter(context.Background(), "u1", CounterRequest{
			Claim:      "Кофе вызывает обезвоживание",
			MaxQueries: 2,
		})
		if err != nil {
			t.Fatal(err)
		}

		if !slices.Equal(res.Queries, []string{"вред кофе опровержение", "кофе обезвоживание исследование"}) {
			t.Errorf("queries = %v", res.Queries)
		}

		if len(res.Findings) != 1 || res.Findings[0].Stance != StanceChallenges {
			t.Errorf("findings = %+v", res.Findings)
		}
	})
}

func TestFindCounterMaxResultsCapAndPartialSearchFailure(t *testing.T) {
	many := make([]websearch.Result, 20)
	for i := range many {
		many[i] = websearch.Result{URL: fmt.Sprintf("https://example.com/%d", i), Title: fmt.Sprintf("T%d", i)}
	}

	chat := &scriptedChat{
		replies: []string{`{"queries": ["q1", "q2"]}`, `{"items": []}`},
	}
	srch := &counterSearch{
		engines: []string{"bing"},
		byQuery: map[string]websearch.Response{
			"q2": {Results: many},
		},
		errByQ: map[string]error{
			"q1": errors.New("temporary search error"),
		},
	}

	res, err := New(srch, nil, nil, chat, counterCfg()).FindCounter(context.Background(), "u1", CounterRequest{
		Claim:      "Some claim",
		MaxQueries: 2,
		MaxResults: 50, // capped at 12
	})
	if err != nil {
		t.Fatalf("partial failure should succeed: %v", err)
	}

	if len(res.Findings) != maxCounterResults {
		t.Errorf("len(findings) = %d, want cap %d", len(res.Findings), maxCounterResults)
	}
}

func TestFindCounterErrors(t *testing.T) {
	if _, err := New(nil, nil, nil, nil, counterCfg()).FindCounter(context.Background(), "u1", CounterRequest{Claim: "x"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("nil search: %v, want ErrUnavailable", err)
	}

	if _, err := New(&counterSearch{engines: []string{"bing"}}, nil, nil, nil, counterCfg()).FindCounter(context.Background(), "u1", CounterRequest{Claim: "   "}); !errors.Is(err, ErrEmptyClaim) {
		t.Errorf("empty claim: %v, want ErrEmptyClaim", err)
	}

	if _, err := New(&counterSearch{engines: []string{"yandex"}}, nil, nil, nil, counterCfg()).FindCounter(context.Background(), "u1", CounterRequest{Claim: "x"}); !errors.Is(err, ErrNoEngines) {
		t.Errorf("no matching engines: %v, want ErrNoEngines", err)
	}

	allFail := &counterSearch{
		engines: []string{"bing"},
		errByQ:  map[string]error{"q1": errors.New("searxng down")},
	}
	chat := &scriptedChat{replies: []string{`{"queries": ["q1"]}`}}
	if _, err := New(allFail, nil, nil, chat, counterCfg()).FindCounter(context.Background(), "u1", CounterRequest{Claim: "x", MaxQueries: 1}); err == nil {
		t.Errorf("all searches failing should return error")
	}

	slow := &counterSearch{engines: []string{"bing"}, delay: 150 * time.Millisecond}
	cfg := counterCfg()
	cfg.Timeout = 40 * time.Millisecond
	if _, err := New(slow, nil, nil, nil, cfg).FindCounter(context.Background(), "u1", CounterRequest{Claim: "x", MaxQueries: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout: %v, want context.DeadlineExceeded", err)
	}

	busySvc := New(&counterSearch{engines: []string{"bing"}, delay: 120 * time.Millisecond}, nil, nil, nil, counterCfg())
	done := make(chan error, 1)
	go func() {
		_, err := busySvc.FindCounter(context.Background(), "user-7", CounterRequest{Claim: "claim", MaxQueries: 1})
		done <- err
	}()

	time.Sleep(25 * time.Millisecond)

	if _, err := busySvc.FindCounter(context.Background(), "user-7", CounterRequest{Claim: "claim", MaxQueries: 1}); !errors.Is(err, ErrBusy) {
		t.Errorf("same user concurrent call: %v, want ErrBusy", err)
	}

	if _, err := busySvc.FindCounter(context.Background(), "user-8", CounterRequest{Claim: "claim", MaxQueries: 1}); err != nil {
		t.Errorf("different user concurrent call: %v", err)
	}

	if err := <-done; err != nil {
		t.Errorf("first user call: %v", err)
	}
}
