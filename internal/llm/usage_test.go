package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubClient struct {
	model string
	fn    func(ctx context.Context, req Request, onDelta func(string) error) (Response, error)
}

func (s *stubClient) Model() string { return s.model }

func (s *stubClient) Stream(ctx context.Context, req Request, onDelta func(string) error) (Response, error) {
	return s.fn(ctx, req, onDelta)
}

func TestUsageTrackerTokenCaptureAndScopes(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	inner := &stubClient{
		model: "qwen3:4b",
		fn: func(_ context.Context, req Request, onDelta func(string) error) (Response, error) {
			now = now.Add(25 * time.Millisecond)
			if onDelta != nil {
				_ = onDelta("hello")
			}

			return Response{
				Text:  "hello",
				Usage: Usage{InputTokens: 100, OutputTokens: 20, CachedTokens: 60},
			}, nil
		},
	}

	tracker := NewUsageTracker(inner, UsageConfig{})
	tracker.state.now = func() time.Time { return now }

	ctx1 := WithUsageScope(context.Background(), ScopeAnswer, "lab-1")
	if _, err := tracker.Stream(ctx1, Request{System: "sys", Messages: []Message{{Role: RoleUser, Content: "q"}}}, nil); err != nil {
		t.Fatal(err)
	}

	// Inner scope refinement preserves enclosing lab ID.
	ctx2 := WithUsageScope(ctx1, ScopeVerify, "")
	if _, err := tracker.Stream(ctx2, Request{System: "verify"}, nil); err != nil {
		t.Fatal(err)
	}

	// Unknown scope normalizes to "other".
	ctx3 := WithUsageScope(context.Background(), "custom-unknown", "lab-2")
	if _, err := tracker.Stream(ctx3, Request{System: "misc"}, nil); err != nil {
		t.Fatal(err)
	}

	snap := tracker.Snapshot()
	if snap.Totals.Calls != 3 || snap.Totals.Errors != 0 ||
		snap.Totals.PromptTokens != 300 || snap.Totals.CompletionTokens != 60 ||
		snap.Totals.CachedTokens != 180 || snap.Totals.EstimatedTokens != 0 ||
		snap.Totals.TotalDurationMs != 75 || snap.Totals.LastCallAt == nil {
		t.Fatalf("unexpected totals: %+v", snap.Totals)
	}

	if snap.ByScope[ScopeAnswer].Calls != 1 || snap.ByScope[ScopeVerify].Calls != 1 || snap.ByScope[ScopeOther].Calls != 1 {
		t.Errorf("by_scope = %+v", snap.ByScope)
	}

	if len(snap.Recent) != 3 || snap.Recent[0].Scope != ScopeOther || snap.Recent[2].Scope != ScopeAnswer {
		t.Errorf("recent should be newest-first: %+v", snap.Recent)
	}

	lab1 := tracker.LabSnapshot("lab-1")
	if lab1.Totals.Calls != 2 || lab1.Totals.PromptTokens != 200 || lab1.ByScope[ScopeAnswer].Calls != 1 || lab1.ByScope[ScopeVerify].Calls != 1 || len(lab1.Recent) != 2 {
		t.Errorf("lab-1 snapshot = %+v", lab1)
	}

	lab2 := tracker.LabSnapshot("lab-2")
	if lab2.Totals.Calls != 1 || lab2.Totals.PromptTokens != 100 || len(lab2.Recent) != 1 {
		t.Errorf("lab-2 snapshot = %+v", lab2)
	}

	empty := tracker.LabSnapshot("lab-none")
	if empty.Totals.Calls != 0 || empty.Recent == nil || len(empty.Recent) != 0 {
		t.Errorf("empty lab snapshot = %+v", empty)
	}
}

func TestUsageTrackerFallbackEstimationWhenProviderOmitsUsage(t *testing.T) {
	inner := &stubClient{
		model: "local",
		fn: func(_ context.Context, _ Request, _ func(string) error) (Response, error) {
			// 8 runes response, no usage reported.
			return Response{Text: "Привет!!"}, nil
		},
	}

	tracker := NewUsageTracker(inner, UsageConfig{})

	// 12 runes system + 8 runes user = 5 tokens prompt; 8 runes response = 2 tokens completion.
	_, err := tracker.Stream(WithUsageScope(context.Background(), ScopeDigest, "lab-1"), Request{
		System:   "123456789012",
		Messages: []Message{{Role: RoleUser, Content: "abcdefgh"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	snap := tracker.Snapshot()
	if snap.Totals.PromptTokens != 0 || snap.Totals.CompletionTokens != 0 {
		t.Errorf("reported tokens should remain 0 when provider omits usage: %+v", snap.Totals)
	}

	// (12+3)/4 + (8+3)/4 + (8+3)/4 = 3 + 2 + 2 = 7
	if snap.Totals.EstimatedTokens != 7 {
		t.Errorf("estimated_tokens = %d, want 7", snap.Totals.EstimatedTokens)
	}

	if snap.Limits.TokensLastDay != 7 {
		t.Errorf("tokens_last_day = %d, want 7", snap.Limits.TokensLastDay)
	}
}

func TestUsageTrackerBackgroundPauseAndResume(t *testing.T) {
	var hits atomic.Int32

	inner := &stubClient{
		model: "m",
		fn: func(_ context.Context, _ Request, _ func(string) error) (Response, error) {
			hits.Add(1)
			return Response{Text: "ok", Usage: Usage{InputTokens: 10, OutputTokens: 2}}, nil
		},
	}

	tracker := NewUsageTracker(inner, UsageConfig{PauseBackground: true})
	if !tracker.BackgroundPaused() {
		t.Fatal("expected initial pause_background=true")
	}

	bgCtx := WithUsageScope(WithBackground(context.Background()), ScopeDigest, "")
	if _, err := tracker.Stream(bgCtx, Request{}, nil); !errors.Is(err, ErrBackgroundPaused) {
		t.Fatalf("paused background call: err = %v, want ErrBackgroundPaused", err)
	}

	if hits.Load() != 0 {
		t.Fatalf("paused background call must not hit inner client, got %d hits", hits.Load())
	}

	// Interactive calls still proceed while background is paused.
	fgCtx := WithUsageScope(context.Background(), ScopeAnswer, "lab-1")
	if _, err := tracker.Stream(fgCtx, Request{}, nil); err != nil {
		t.Fatalf("interactive call while background paused: %v", err)
	}

	if hits.Load() != 1 {
		t.Fatalf("expected 1 hit from interactive call, got %d", hits.Load())
	}

	// Resuming allows background calls again.
	tracker.SetBackgroundPaused(false)
	if tracker.BackgroundPaused() {
		t.Fatal("expected BackgroundPaused() == false after resume")
	}

	if _, err := tracker.Stream(bgCtx, Request{}, nil); err != nil {
		t.Fatalf("resumed background call: %v", err)
	}

	if hits.Load() != 2 {
		t.Fatalf("expected 2 hits after resume, got %d", hits.Load())
	}
}

func TestUsageTrackerRollingCallAndTokenBudgets(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	inner := &stubClient{
		model: "m",
		fn: func(_ context.Context, _ Request, _ func(string) error) (Response, error) {
			return Response{Text: "ok", Usage: Usage{InputTokens: 40, OutputTokens: 10}}, nil
		},
	}

	// Hourly call limit test.
	callTracker := NewUsageTracker(inner, UsageConfig{MaxCallsPerHour: 2})
	callTracker.state.now = func() time.Time { return now }

	for i := range 2 {
		if _, err := callTracker.Stream(context.Background(), Request{}, nil); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}

	if _, err := callTracker.Stream(context.Background(), Request{}, nil); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("3rd call within hour: err = %v, want ErrBudgetExceeded", err)
	}

	// Advance past the 1-hour rolling window: quota opens up again.
	now = now.Add(time.Hour + time.Second)
	if _, err := callTracker.Stream(context.Background(), Request{}, nil); err != nil {
		t.Fatalf("call after hour window expired: %v", err)
	}

	// Daily token limit test.
	tokTracker := NewUsageTracker(inner, UsageConfig{MaxTokensPerDay: 100})
	tokTracker.state.now = func() time.Time { return now }

	// Two calls consume 50 tokens each = 100 tokens.
	for i := range 2 {
		if _, err := tokTracker.Stream(context.Background(), Request{}, nil); err != nil {
			t.Fatalf("token call %d: %v", i, err)
		}
	}

	if _, err := tokTracker.Stream(context.Background(), Request{}, nil); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("call past daily token budget: err = %v, want ErrBudgetExceeded", err)
	}

	// Advance past 24-hour window: token budget resets.
	now = now.Add(24*time.Hour + time.Second)
	if _, err := tokTracker.Stream(context.Background(), Request{}, nil); err != nil {
		t.Fatalf("call after day window expired: %v", err)
	}
}

func TestUsageTrackerRecentRingBufferBoundedTo50(t *testing.T) {
	inner := &stubClient{
		model: "m",
		fn: func(_ context.Context, _ Request, _ func(string) error) (Response, error) {
			return Response{Text: "ok", Usage: Usage{InputTokens: 1, OutputTokens: 1}}, nil
		},
	}

	tracker := NewUsageTracker(inner, UsageConfig{})

	for i := range 75 {
		ctx := WithUsageScope(context.Background(), ScopeAnswer, fmt.Sprintf("lab-%d", i))
		if _, err := tracker.Stream(ctx, Request{}, nil); err != nil {
			t.Fatal(err)
		}
	}

	snap := tracker.Snapshot()
	if snap.Totals.Calls != 75 {
		t.Fatalf("totals.calls = %d, want 75", snap.Totals.Calls)
	}

	if len(snap.Recent) != recentCallLimit {
		t.Fatalf("len(recent) = %d, want %d", len(snap.Recent), recentCallLimit)
	}

	if snap.Recent[0].LabID != "lab-74" || snap.Recent[recentCallLimit-1].LabID != "lab-25" {
		t.Errorf("ring buffer bounds: newest=%q oldest=%q", snap.Recent[0].LabID, snap.Recent[recentCallLimit-1].LabID)
	}
}

func TestUsageTrackerPreservesToolsAndErrorsAndWrap(t *testing.T) {
	var step int
	inner := &stubClient{
		model: "main-model",
		fn: func(_ context.Context, req Request, _ func(string) error) (Response, error) {
			step++
			if step == 1 {
				if len(req.Tools) != 1 || req.Tools[0].Name != "lookup" {
					t.Errorf("tools not forwarded: %+v", req.Tools)
				}

				return Response{
					ToolCalls: []ToolCall{{ID: "c1", Name: "lookup", Arguments: json.RawMessage(`{"q":"go"}`)}},
					Usage:     Usage{InputTokens: 20, OutputTokens: 5},
				}, nil
			}

			return Response{Text: "done", Usage: Usage{InputTokens: 30, OutputTokens: 4}}, nil
		},
	}

	tracker := NewUsageTracker(inner, UsageConfig{})
	run, err := RunTools(WithUsageScope(context.Background(), ScopeResearch, "lab-r"), tracker, Request{
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
		Tools:    []Tool{{Name: "lookup", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}, 2, func(_ context.Context, _ ToolCall) (string, bool) {
		return "found", false
	})
	if err != nil {
		t.Fatal(err)
	}

	if run.Calls != 1 || run.Last.Text != "done" {
		t.Fatalf("unexpected tool run: %+v", run)
	}

	// Second wrapped client shares state and records errors.
	errClient := tracker.Wrap(&stubClient{
		model: "verify-model",
		fn: func(_ context.Context, _ Request, _ func(string) error) (Response, error) {
			return Response{}, errors.New("boom")
		},
	})
	if _, err := errClient.Stream(WithUsageScope(context.Background(), ScopeVerify, "lab-r"), Request{}, nil); err == nil {
		t.Fatal("expected error from wrapped client")
	}

	snap := tracker.Snapshot()
	if snap.Totals.Calls != 3 || snap.Totals.Errors != 1 || snap.Totals.PromptTokens != 50 || snap.Totals.CompletionTokens != 9 {
		t.Errorf("totals = %+v", snap.Totals)
	}

	if snap.ByScope[ScopeResearch].Calls != 2 || snap.ByScope[ScopeVerify].Errors != 1 {
		t.Errorf("by_scope = %+v", snap.ByScope)
	}
}

func TestUsageTrackerConcurrentSafety(t *testing.T) {
	inner := &stubClient{
		model: "m",
		fn: func(_ context.Context, _ Request, _ func(string) error) (Response, error) {
			return Response{Text: "ok", Usage: Usage{InputTokens: 10, OutputTokens: 5, CachedTokens: 4}}, nil
		},
	}

	tracker := NewUsageTracker(inner, UsageConfig{MaxCallsPerHour: 1000})

	var wg sync.WaitGroup
	scopes := []string{ScopeAnswer, ScopeVerify, ScopeDigest, ScopeRelate, ScopeResearch, ScopeArtifact, ScopeHypothesis, ScopeMatrix}

	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			for i := range 25 {
				ctx := WithUsageScope(context.Background(), scopes[(id+i)%len(scopes)], fmt.Sprintf("lab-%d", id%4))
				if i%5 == 0 {
					ctx = WithBackground(ctx)
				}

				_, _ = tracker.Stream(ctx, Request{System: "sys"}, nil)

				if i%7 == 0 {
					tracker.SetBackgroundPaused(i%2 == 0)
					_ = tracker.Snapshot()
					_ = tracker.LabSnapshot(fmt.Sprintf("lab-%d", id%4))
				}
			}
		}(g)
	}

	wg.Wait()
	tracker.SetBackgroundPaused(false)

	snap := tracker.Snapshot()
	if snap.Totals.Calls == 0 {
		t.Fatal("expected recorded calls under concurrency")
	}

	if len(snap.Recent) > recentCallLimit {
		t.Fatalf("recent exceeded bound: %d", len(snap.Recent))
	}
}
