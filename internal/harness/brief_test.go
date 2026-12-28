package harness

import (
	"context"
	"errors"
	"testing"
	"time"
	"web-crawler/internal/brain"
	"web-crawler/internal/facts"
	"web-crawler/internal/retrieval"

	"github.com/google/uuid"
)

type fakeBrainResolver struct {
	res      brain.ScopeResolution
	err      error
	gotOwner string
	gotScope brain.ScopeFilter
	calls    int
}

func (f *fakeBrainResolver) Resolve(_ context.Context, ownerID string, filter brain.ScopeFilter) (brain.ScopeResolution, error) {
	f.calls++
	f.gotOwner = ownerID
	f.gotScope = filter
	return f.res, f.err
}

type fakeSearcher struct {
	results []retrieval.Result
	err     error
	gotReq  retrieval.Request
	calls   int
}

func (f *fakeSearcher) Search(_ context.Context, req retrieval.Request) ([]retrieval.Result, error) {
	f.calls++
	f.gotReq = req
	return f.results, f.err
}

type fakeFactReader struct {
	list     []facts.LabFact
	byURL    map[string][]facts.LabFact
	err      error
	gotOwner string
	gotURLs  []string
	gotAmong []string
	calls    int
}

func (f *fakeFactReader) PageFacts(_ context.Context, ownerID string, urls, among []string) ([]facts.LabFact, error) {
	f.calls++
	f.gotOwner = ownerID
	f.gotURLs = urls
	f.gotAmong = among
	if f.err != nil {
		return nil, f.err
	}
	if len(f.byURL) > 0 {
		var out []facts.LabFact
		for _, u := range urls {
			out = append(out, f.byURL[u]...)
		}
		return out, nil
	}
	return f.list, nil
}

type fakeConflictLookup struct {
	pairs        []FactContradiction
	err          error
	gotUserID    string
	gotFactIDs   []string
	gotScopeURLs []string
}

func (f *fakeConflictLookup) ContradictionsForFacts(_ context.Context, userID string, factIDs, scopeURLs []string) ([]FactContradiction, error) {
	f.gotUserID = userID
	f.gotFactIDs = factIDs
	f.gotScopeURLs = scopeURLs
	return f.pairs, f.err
}

type fakeDateReader struct {
	dates map[string]time.Time
}

func (f *fakeDateReader) Published(_ context.Context, _ []string) (map[string]time.Time, error) {
	return f.dates, nil
}

func TestBuildBriefComposesScopeSearchFactsAndConflicts(t *testing.T) {
	labID := uuid.New()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	pubA := time.Date(2025, 3, 15, 0, 0, 0, 0, time.UTC)

	br := &fakeBrainResolver{
		res: brain.ScopeResolution{
			PageURLs:      []string{"https://a.example/paper", "https://b.example/review", "https://c.example/notes"},
			Scoped:        true,
			MatchingPages: 3,
			Summary:       "1 topic, #ml · 3 sources, 4 claims",
		},
	}
	sr := &fakeSearcher{
		results: []retrieval.Result{
			{
				URL:     "https://a.example/paper",
				Host:    "a.example",
				Title:   "Paper A",
				Snippet: "Method X improved throughput by 40 percent.",
				Score:   0.032,
			},
			{
				URL:     "https://b.example/review",
				Title:   "Review B",
				Snippet: "Method X degraded throughput on large graphs.",
				Score:   0.025,
			},
		},
	}
	fr := &fakeFactReader{
		list: []facts.LabFact{
			{
				ID:        "f1",
				URL:       "https://a.example/paper",
				Claim:     "Method X improves throughput by 40%",
				About:     "method x",
				Quote:     "Method X improved throughput by 40 percent.",
				Agree:     2,
				Contested: []string{"f2"},
			},
			{
				ID:        "f2",
				URL:       "https://b.example/review",
				Claim:     "Method X reduces throughput on large graphs",
				About:     "method x",
				Quote:     "Method X degraded throughput on large graphs.",
				Agree:     1,
				Contested: []string{"f1"},
			},
			{
				ID:    "f3-stale",
				URL:   "https://a.example/paper",
				Claim: "Old stale claim",
				Quote: "Old text",
				Stale: true,
			},
		},
	}
	dr := &fakeDateReader{dates: map[string]time.Time{"https://a.example/paper": pubA}}

	svc := NewBriefService(sr, WithBrain(br), WithFacts(fr), WithDates(dr), WithBriefClock(func() time.Time { return now }))

	brief, err := svc.BuildBrief(context.Background(), "user-1", BriefRequest{
		Query:       "method x throughput",
		IncludeTags: []string{"ml"},
		ExcludeTags: []string{"draft"},
		MatchMode:   "all",
		LabID:       labID.String(),
		Limit:       5,
	})
	if err != nil {
		t.Fatalf("BuildBrief failed: %v", err)
	}

	if br.gotOwner != "user-1" || fr.gotOwner != "user-1" {
		t.Fatalf("expected owner user-1, got %q for the scope, %q for the facts", br.gotOwner, fr.gotOwner)
	}
	if len(br.gotScope.Include) != 1 || br.gotScope.Include[0] != labID {
		t.Fatalf("expected lab include %s, got %v", labID, br.gotScope.Include)
	}
	if sr.gotReq.Limit != 5 || sr.gotReq.Mode != retrieval.ModeHybrid || len(sr.gotReq.URLs) != 3 {
		t.Fatalf("unexpected search request: %+v", sr.gotReq)
	}
	if brief.ScopeSummary != br.res.Summary || brief.ResolvedSources != 3 {
		t.Fatalf("unexpected scope metadata: %+v", brief)
	}
	if len(brief.Snippets) != 2 {
		t.Fatalf("expected 2 snippets, got %d", len(brief.Snippets))
	}
	if brief.Snippets[0].PublishedAt == nil || !brief.Snippets[0].PublishedAt.Equal(pubA) {
		t.Fatalf("expected PublishedAt %v, got %v", pubA, brief.Snippets[0].PublishedAt)
	}
	if brief.Snippets[1].Domain != "b.example" {
		t.Fatalf("expected fallback domain b.example, got %q", brief.Snippets[1].Domain)
	}
	if len(brief.Facts) != 2 {
		t.Fatalf("expected 2 live facts (excluding stale), got %d", len(brief.Facts))
	}
	if !brief.Facts[0].Contradicted || brief.Facts[0].IndependentCount != 2 {
		t.Fatalf("unexpected fact[0]: %+v", brief.Facts[0])
	}
	if len(brief.Conflicts) != 1 {
		t.Fatalf("expected 1 deduplicated conflict, got %d: %+v", len(brief.Conflicts), brief.Conflicts)
	}
	if brief.WeakMatch || brief.NeedsWebLookup {
		t.Fatalf("expected strong match, got weak=%v needs_web=%v", brief.WeakMatch, brief.NeedsWebLookup)
	}
	if !brief.GeneratedAt.Equal(now) {
		t.Fatalf("expected GeneratedAt %v, got %v", now, brief.GeneratedAt)
	}
}

func TestBuildBriefGapDetectionAndNeverAutoFetches(t *testing.T) {
	t.Run("empty resolved scope short-circuits without searching", func(t *testing.T) {
		br := &fakeBrainResolver{
			res: brain.ScopeResolution{
				PageURLs:      nil,
				Scoped:        true,
				MatchingPages: 0,
				Summary:       "#quantum · 0 sources",
			},
		}
		sr := &fakeSearcher{}
		svc := NewBriefService(sr, WithBrain(br))

		brief, err := svc.BuildBrief(context.Background(), "user-1", BriefRequest{
			Query:       "topological qubit error correction",
			IncludeTags: []string{"quantum"},
		})
		if err != nil {
			t.Fatalf("BuildBrief failed: %v", err)
		}
		if sr.calls != 0 {
			t.Fatalf("expected searcher not to be called for empty scope, got %d calls", sr.calls)
		}
		if !brief.WeakMatch || !brief.NeedsWebLookup {
			t.Fatalf("expected weak match and needs_web_lookup, got %+v", brief)
		}
		if len(brief.Snippets) != 0 || len(brief.Facts) != 0 || len(brief.Conflicts) != 0 {
			t.Fatalf("expected empty slices, got %+v", brief)
		}
	})

	t.Run("low top score flags weak match and needs_web_lookup", func(t *testing.T) {
		sr := &fakeSearcher{
			results: []retrieval.Result{
				{URL: "https://low.example/doc", Title: "Weak", Snippet: "Barely related", Score: 0.005},
			},
		}
		svc := NewBriefService(sr, WithWeakScoreFloor(0.02))

		brief, err := svc.BuildBrief(context.Background(), "user-1", BriefRequest{Query: "sparse mixture routing"})
		if err != nil {
			t.Fatalf("BuildBrief failed: %v", err)
		}
		if !brief.WeakMatch || !brief.NeedsWebLookup {
			t.Fatalf("expected weak_match and needs_web_lookup when top score < floor")
		}
		if len(brief.SuggestedTags) == 0 {
			t.Fatalf("expected deterministic suggested tags on weak match")
		}
	})

	t.Run("empty search results flags weak match", func(t *testing.T) {
		sr := &fakeSearcher{results: nil}
		svc := NewBriefService(sr)

		brief, err := svc.BuildBrief(context.Background(), "user-1", BriefRequest{Query: "unknown topic"})
		if err != nil {
			t.Fatalf("BuildBrief failed: %v", err)
		}
		if !brief.WeakMatch || !brief.NeedsWebLookup {
			t.Fatalf("expected weak match on empty results")
		}
	})
}

func TestBuildBriefValidationAndErrors(t *testing.T) {
	sr := &fakeSearcher{}
	br := &fakeBrainResolver{err: brain.ErrNotFound}
	svc := NewBriefService(sr, WithBrain(br))

	if _, err := svc.BuildBrief(context.Background(), "", BriefRequest{Query: "test"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty userID, got %v", err)
	}
	if _, err := svc.BuildBrief(context.Background(), "u1", BriefRequest{Query: "   "}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty query, got %v", err)
	}
	if _, err := svc.BuildBrief(context.Background(), "u1", BriefRequest{Query: "ok", Limit: 999}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for excessive limit, got %v", err)
	}
	if _, err := svc.BuildBrief(context.Background(), "u1", BriefRequest{Query: "ok", MatchMode: "xor"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for invalid match_mode, got %v", err)
	}
	if _, err := svc.BuildBrief(context.Background(), "u1", BriefRequest{Query: "ok", LabID: "not-a-uuid"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for invalid lab_id, got %v", err)
	}
	if _, err := svc.BuildBrief(context.Background(), "u1", BriefRequest{Query: "ok", LabID: uuid.NewString()}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound from brain resolver, got %v", err)
	}
}

func TestBuildBriefIncludesOffSnippetContradictions(t *testing.T) {
	t.Run("resolves off-snippet scoped contradiction via FactReader fallback", func(t *testing.T) {
		br := &fakeBrainResolver{
			res: brain.ScopeResolution{
				PageURLs:      []string{"https://a.example/paper", "https://c.example/critique"},
				Scoped:        true,
				MatchingPages: 2,
				Summary:       "#ml · 2 sources",
			},
		}
		sr := &fakeSearcher{
			results: []retrieval.Result{
				{
					URL:     "https://a.example/paper",
					Title:   "Paper A",
					Snippet: "Method X improves throughput by 40 percent.",
					Score:   0.04,
				},
			},
		}
		fr := &fakeFactReader{
			byURL: map[string][]facts.LabFact{
				"https://a.example/paper": {{
					ID:        "f1",
					URL:       "https://a.example/paper",
					Claim:     "Method X improves throughput by 40%",
					Quote:     "Method X improves throughput by 40 percent.",
					Agree:     1,
					Contested: []string{"f-off"},
				}},
				"https://c.example/critique": {{
					ID:        "f-off",
					URL:       "https://c.example/critique",
					Claim:     "Method X degrades throughput on realistic workloads",
					Quote:     "Method X degraded throughput on realistic workloads.",
					Agree:     1,
					Contested: []string{"f1"},
				}},
			},
		}

		svc := NewBriefService(sr, WithBrain(br), WithFacts(fr))
		brief, err := svc.BuildBrief(context.Background(), "user-1", BriefRequest{
			Query:       "method x throughput",
			IncludeTags: []string{"ml"},
			Limit:       1,
		})
		if err != nil {
			t.Fatalf("BuildBrief failed: %v", err)
		}
		if fr.calls != 2 || fr.gotOwner != "user-1" {
			t.Fatalf("expected the off-snippet facts read for user-1, got %d reads, the last for %q", fr.calls, fr.gotOwner)
		}
		if len(brief.Conflicts) != 1 {
			t.Fatalf("expected 1 off-snippet conflict, got %+v", brief.Conflicts)
		}
		c := brief.Conflicts[0]
		if c.URLA != "https://a.example/paper" || c.URLB != "https://c.example/critique" || c.ClaimB != "Method X degrades throughput on realistic workloads" {
			t.Fatalf("unexpected off-snippet conflict: %+v", c)
		}
	})

	t.Run("resolves off-snippet contradiction via ConflictLookup in unscoped brief", func(t *testing.T) {
		sr := &fakeSearcher{
			results: []retrieval.Result{
				{
					URL:     "https://a.example/paper",
					Title:   "Paper A",
					Snippet: "FP8 quantization preserves accuracy.",
					Score:   0.05,
				},
			},
		}
		fr := &fakeFactReader{
			list: []facts.LabFact{{
				ID:    "f1",
				URL:   "https://a.example/paper",
				Claim: "FP8 quantization preserves accuracy",
				Quote: "FP8 quantization preserves accuracy.",
				Agree: 1,
			}},
		}
		cl := &fakeConflictLookup{
			pairs: []FactContradiction{{
				FactID: "f1",
				Opposing: facts.LabFact{
					ID:    "f-remote",
					URL:   "https://d.example/audit",
					Claim: "FP8 quantization degrades perplexity above 64k tokens",
					Quote: "FP8 degrades perplexity above 64k tokens.",
				},
			}},
		}

		svc := NewBriefService(sr, WithFacts(fr), WithConflictLookup(cl))
		brief, err := svc.BuildBrief(context.Background(), "user-1", BriefRequest{Query: "FP8 accuracy"})
		if err != nil {
			t.Fatalf("BuildBrief failed: %v", err)
		}
		if len(brief.Facts) != 1 || !brief.Facts[0].Contradicted {
			t.Fatalf("expected fact marked contradicted, got %+v", brief.Facts)
		}
		if len(brief.Conflicts) != 1 || brief.Conflicts[0].URLB != "https://d.example/audit" {
			t.Fatalf("expected conflict from ConflictLookup, got %+v", brief.Conflicts)
		}
	})
}
