package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/artifacts"
	"web-crawler/internal/auth"
	"web-crawler/internal/history"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/weblookup"
)

func TestMCPFindCounterEvidence(t *testing.T) {
	turns := &fakeTurns{}
	fc := &fakeCounter{
		res: weblookup.CounterResult{
			Claim:   "Coffee dehydrates you",
			Queries: []string{"coffee dehydration debunked", "caffeine hydration study"},
			Findings: []weblookup.CounterFinding{
				{
					URL:     "https://example.com/supports",
					Title:   "Mild diuretic effect",
					Snippet: "High caffeine doses increase urine output.",
					Stance:  weblookup.StanceSupports,
					Reason:  "Notes diuretic effect at high doses.",
				},
				{
					URL:     "https://example.com/c1",
					Title:   "No net fluid loss from coffee",
					Snippet: "Controlled trial found equal hydration.",
					Stance:  weblookup.StanceChallenges,
					Reason:  "Directly refutes dehydration in moderate drinkers.",
				},
				{
					URL:     "https://example.com/n1",
					Title:   "Caffeine tolerance matters",
					Snippet: "Habitual drinkers adapt within days.",
					Stance:  weblookup.StanceNuances,
					Reason:  "Effect depends on habitual intake.",
				},
				{
					URL:     "https://example.com/u1",
					Title:   "Coffee blog post",
					Snippet: "Mentions morning routines and water intake.",
					Stance:  weblookup.StanceUnclear,
				},
			},
			Failed: map[string]string{"duckduckgo": "CAPTCHA"},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{CounterEvidence: fc, Turns: turns}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	res, text := call(t, session, "find_counter_evidence", map[string]any{
		"claim":       "  Coffee dehydrates you  ",
		"context":     "  Hydration guide ",
		"exclude_url": " https://example.com/orig ",
	}, false)
	if res.IsError {
		t.Fatalf("unexpected error: %s", text)
	}

	if fc.user != testUser.ID || fc.got.Claim != "Coffee dehydrates you" ||
		fc.got.Context != "Hydration guide" || fc.got.ExcludeURL != "https://example.com/orig" {
		t.Errorf("service got user=%q req=%+v", fc.user, fc.got)
	}

	if held, released := turns.counts(); held != 1 || released != 1 {
		t.Errorf("turns held=%d released=%d, want 1/1", held, released)
	}

	for _, want := range []string{
		"Claim: Coffee dehydrates you",
		"- coffee dehydration debunked",
		"- caffeine hydration study",
		"## Challenges (1)",
		"[No net fluid loss from coffee](<https://example.com/c1>) — Directly refutes dehydration in moderate drinkers.",
		"## Nuances (1)",
		"[Caffeine tolerance matters](<https://example.com/n1>) — Effect depends on habitual intake.",
		"## Unclear (1)",
		"[Coffee blog post](<https://example.com/u1>) — Mentions morning routines and water intake.",
		"## Supports (1)",
		"[Mild diuretic effect](<https://example.com/supports>) — Notes diuretic effect at high doses.",
		"Search engine issues: duckduckgo (CAPTCHA).",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}

	// Stance sections must appear in challenges -> nuances -> unclear -> supports order.
	iChal := strings.Index(text, "## Challenges")
	iNuan := strings.Index(text, "## Nuances")
	iUncl := strings.Index(text, "## Unclear")
	iSupp := strings.Index(text, "## Supports")
	if !(iChal < iNuan && iNuan < iUncl && iUncl < iSupp) {
		t.Errorf("stance order wrong: challenges=%d nuances=%d unclear=%d supports=%d", iChal, iNuan, iUncl, iSupp)
	}
}

func TestMCPFindCounterEvidenceIngestAndErrors(t *testing.T) {
	findings := []weblookup.CounterFinding{
		{URL: "https://example.com/c1", Title: "C1", Stance: weblookup.StanceChallenges, Reason: "r1"},
		{URL: "https://example.com/c2", Title: "C2", Stance: weblookup.StanceChallenges, Reason: "r2"},
		{URL: "https://example.com/c3", Title: "C3", Stance: weblookup.StanceChallenges, Reason: "r3"},
		{URL: "https://example.com/c4", Title: "C4", Stance: weblookup.StanceChallenges, Reason: "r4"},
		{URL: "https://example.com/n1", Title: "N1", Stance: weblookup.StanceNuances, Reason: "n1"},
	}

	t.Run("ingests up to 3 challenging URLs as page sources", func(t *testing.T) {
		fc := &fakeCounter{res: weblookup.CounterResult{Claim: "x", Queries: []string{"q"}, Findings: findings}}
		fl := &counterLabs{}

		session, _, err := connect(t, mcpServer(t, Services{CounterEvidence: fc, Labs: fl}), testToken)
		if err != nil {
			t.Fatal(err)
		}

		res, text := call(t, session, "find_counter_evidence", map[string]any{
			"claim":             "x",
			"lab":               tid(5),
			"ingest_challenges": true,
		}, false)
		if res.IsError {
			t.Fatalf("unexpected error: %s", text)
		}

		if fl.calls != 1 || fl.owner != testUser.ID || fl.labID != tid(5) || len(fl.sources) != 3 {
			t.Fatalf("AddSources calls=%d owner=%q lab=%q sources=%+v", fl.calls, fl.owner, fl.labID, fl.sources)
		}

		for i, wantURL := range []string{"https://example.com/c1", "https://example.com/c2", "https://example.com/c3"} {
			if fl.sources[i].URL != wantURL || fl.sources[i].Scope != labs.ScopePage {
				t.Errorf("source[%d] = %+v, want url=%s scope=%s", i, fl.sources[i], wantURL, labs.ScopePage)
			}

			if !strings.Contains(text, "- <"+wantURL+">") {
				t.Errorf("missing added URL %s in:\n%s", wantURL, text)
			}
		}

		if strings.Contains(text, "- <https://example.com/c4>") {
			t.Errorf("4th challenging URL should not be ingested:\n%s", text)
		}
	})

	t.Run("ingest failure keeps findings and sanitizes internal error", func(t *testing.T) {
		fc := &fakeCounter{res: weblookup.CounterResult{Claim: "x", Queries: []string{"q"}, Findings: findings[:1]}}
		fl := &counterLabs{err: errors.New("pq: connection refused")}

		session, _, err := connect(t, mcpServer(t, Services{CounterEvidence: fc, Labs: fl}), testToken)
		if err != nil {
			t.Fatal(err)
		}

		res, text := call(t, session, "find_counter_evidence", map[string]any{
			"claim":             "x",
			"lab":               tid(5),
			"ingest_challenges": true,
		}, false)
		if res.IsError || !strings.Contains(text, "https://example.com/c1") ||
			!strings.Contains(text, "failed to add sources to lab") || strings.Contains(text, "pq:") {
			t.Errorf("ingest failure: isErr=%v text=\n%s", res.IsError, text)
		}
	})

	t.Run("validation, unavailable, and service errors", func(t *testing.T) {
		fc := &fakeCounter{res: weblookup.CounterResult{Claim: "ok"}}
		session, _, err := connect(t, mcpServer(t, Services{CounterEvidence: fc}), testToken)
		if err != nil {
			t.Fatal(err)
		}

		for _, args := range []map[string]any{
			{"claim": "   "},
			{"claim": strings.Repeat("а", maxCounterClaimRunes+1)},
			{"claim": "ok", "context": strings.Repeat("b", maxCounterContextRunes+1)},
			{"claim": "ok", "lab": "not-a-uuid"},
		} {
			if res, text := call(t, session, "find_counter_evidence", args, false); !res.IsError {
				t.Errorf("args %v: expected error, got %s", args, text)
			}
		}

		if fc.calls != 0 {
			t.Errorf("invalid inputs called service %d times", fc.calls)
		}

		// Exact 600-rune claim with empty findings succeeds cleanly.
		res, text := call(t, session, "find_counter_evidence", map[string]any{"claim": strings.Repeat("а", maxCounterClaimRunes)}, false)
		if res.IsError || !strings.Contains(text, "No counter-evidence findings were returned.") {
			t.Errorf("exact 600-rune claim: isErr=%v text=%s", res.IsError, text)
		}

		// Unavailable service.
		noSvc, _, err := connect(t, mcpServer(t, Services{}), testToken)
		if err != nil {
			t.Fatal(err)
		}
		if res, text := call(t, noSvc, "find_counter_evidence", map[string]any{"claim": "x"}, false); !res.IsError ||
			!strings.Contains(text, weblookup.ErrUnavailable.Error()) {
			t.Errorf("nil service: isErr=%v text=%s", res.IsError, text)
		}

		// Internal error sanitized.
		failSvc, _, err := connect(t, mcpServer(t, Services{CounterEvidence: &fakeCounter{err: errors.New("secret upstream 502")}}), testToken)
		if err != nil {
			t.Fatal(err)
		}
		if res, text := call(t, failSvc, "find_counter_evidence", map[string]any{"claim": "x"}, false); !res.IsError ||
			strings.Contains(text, "secret upstream") || !strings.Contains(text, "counter-evidence search failed") {
			t.Errorf("internal error: isErr=%v text=%s", res.IsError, text)
		}
	})
}

func TestMCPHistoryTools(t *testing.T) {
	store := newMemHistoryStore()
	svc := history.NewService(store)

	labID := tid(10)
	otherUser := auth.User{ID: tid(2), Username: "bob"}

	ansSnap, err := json.Marshal(verifiedAnswer{
		Result: answer.Result{
			Answer: "Use channels to synchronize goroutines [1].",
			Scope:  answer.ScopeLabs,
			Weak:   true,
			Sources: []answer.Source{
				{N: 1, InLab: true, Result: retrieval.Result{URL: "https://go.dev/doc/", Title: "Go Docs"}},
				{N: 2, Result: retrieval.Result{URL: "https://example.com/fresh", Title: "Fresh Web"}},
			},
			Cited: []int{1},
		},
		Web:      true,
		WebPages: []string{"https://example.com/fresh"},
		Verification: &answer.Verification{
			Claims: []answer.Claim{
				{Text: "Use channels to synchronize goroutines.", Cites: []int{1}, Verdict: answer.Supported},
				{Text: "Channels never block.", Cites: []int{2}, Verdict: answer.Unsupported, Note: "source says unbuffered channels block"},
			},
			Conflicts: []answer.Conflict{
				{A: 1, B: 2, About: "buffering", QuoteA: "prefer unbuffered", QuoteB: "prefer buffered"},
			},
			Abstain: &answer.Abstain{Recommend: true, Reasons: []string{"weak_retrieval", "low_verification"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	eWeb, err := svc.Add(context.Background(), history.Detail{
		Entry: history.Entry{
			OwnerID:       testUser.ID,
			Kind:          history.KindWeb,
			Query:         "how do goroutines sync?",
			LabIDs:        []string{labID},
			AnswerPreview: "Use channels to synchronize goroutines.",
			SourcesCount:  2,
			CitedCount:    1,
			Weak:          true,
			Abstain:       true,
		},
		Result: ansSnap,
	})
	if err != nil {
		t.Fatal(err)
	}

	searchSnap, err := json.Marshal(Response{
		Query: "postgres vacuum",
		Mode:  retrieval.ModeHybrid,
		Host:  "postgresql.org",
		Results: []retrieval.Result{
			{URL: "https://www.postgresql.org/docs/vacuum", Title: "VACUUM", Host: "postgresql.org", Snippet: "Reclaims storage occupied by dead tuples."},
			{URL: "https://www.postgresql.org/docs/autovacuum", Title: "", Host: "postgresql.org"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	eSearch, err := svc.Add(context.Background(), history.Detail{
		Entry: history.Entry{
			OwnerID:       testUser.ID,
			Kind:          history.KindSearch,
			Query:         "postgres vacuum",
			Mode:          "hybrid",
			Host:          "postgresql.org",
			AnswerPreview: "VACUUM — Reclaims storage occupied by dead tuples.",
			SourcesCount:  2,
		},
		Result: searchSnap,
	})
	if err != nil {
		t.Fatal(err)
	}

	eOther, err := svc.Add(context.Background(), history.Detail{
		Entry: history.Entry{
			OwnerID: otherUser.ID,
			Kind:    history.KindAnswer,
			Query:   "someone else's question",
		},
		Result: json.RawMessage(`{"answer":"private"}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	session, _, err := connect(t, mcpServer(t, Services{History: svc}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// list_history returns only testUser's entries with expected fields.
	res, text := call(t, session, "list_history", map[string]any{}, false)
	if res.IsError {
		t.Fatalf("list_history error: %s", text)
	}

	var listOut listHistoryOutput
	if err := json.Unmarshal([]byte(text), &listOut); err != nil {
		t.Fatalf("decode list_history: %v (%s)", err, text)
	}

	if len(listOut.Entries) != 2 || listOut.Entries[0].ID != eSearch.ID || listOut.Entries[1].ID != eWeb.ID {
		t.Fatalf("entries = %+v", listOut.Entries)
	}

	if !listOut.Entries[1].Weak || !listOut.Entries[1].Abstain || listOut.Entries[1].SourcesCount != 2 ||
		listOut.Entries[1].CitedCount != 1 || len(listOut.Entries[1].LabIDs) != 1 || listOut.Entries[1].LabIDs[0] != labID {
		t.Errorf("web entry fields = %+v", listOut.Entries[1])
	}

	// Filtered list_history.
	res, text = call(t, session, "list_history", map[string]any{"query": "channels", "lab": labID, "kind": "web", "limit": 5}, false)
	if res.IsError {
		t.Fatalf("filtered list_history error: %s", text)
	}

	if err := json.Unmarshal([]byte(text), &listOut); err != nil || len(listOut.Entries) != 1 || listOut.Entries[0].ID != eWeb.ID {
		t.Fatalf("filtered entries = %+v, err=%v", listOut.Entries, err)
	}

	// read_history on verified web answer.
	res, text = call(t, session, "read_history", map[string]any{"id": eWeb.ID}, false)
	if res.IsError {
		t.Fatalf("read_history web error: %s", text)
	}

	for _, want := range []string{
		"# how do goroutines sync?",
		"Kind: web",
		"Saved: 2026-12-19T12:00:01Z",
		"Use channels to synchronize goroutines [1].",
		"abstain recommended: weak_retrieval, low_verification",
		"[1] Go Docs <https://go.dev/doc/> (lab)",
		"[2] Fresh Web <https://example.com/fresh> (web, read just now)",
		"Checked 2 claims against what they cite: 1 supported, 1 not supported.",
		`Not supported: "Channels never block." [2] (source says unbuffered channels block)`,
		`on buffering: [1] "prefer unbuffered", but [2] "prefer buffered"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("read_history web missing %q:\n%s", want, text)
		}
	}

	// read_history on raw search.
	res, text = call(t, session, "read_history", map[string]any{"id": eSearch.ID}, false)
	if res.IsError {
		t.Fatalf("read_history search error: %s", text)
	}

	for _, want := range []string{
		"# postgres vacuum",
		"Kind: search",
		"Site: postgresql.org",
		"1. [VACUUM](<https://www.postgresql.org/docs/vacuum>)",
		"Reclaims storage occupied by dead tuples.",
		"2. [https://www.postgresql.org/docs/autovacuum](<https://www.postgresql.org/docs/autovacuum>)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("read_history search missing %q:\n%s", want, text)
		}
	}

	// Other user's entry and invalid UUID -> not found.
	for _, badID := range []string{eOther.ID, "not-a-uuid"} {
		if res, text := call(t, session, "read_history", map[string]any{"id": badID}, false); !res.IsError ||
			!strings.Contains(text, history.ErrNotFound.Error()) {
			t.Errorf("read_history %q: isErr=%v text=%s", badID, res.IsError, text)
		}
	}

	// Validation errors on list_history.
	for _, args := range []map[string]any{
		{"kind": "invalid"},
		{"limit": -1},
		{"limit": 101},
		{"lab": "not-a-uuid"},
	} {
		if res, text := call(t, session, "list_history", args, false); !res.IsError {
			t.Errorf("list_history %v: expected error, got %s", args, text)
		}
	}

	// Unavailable history service.
	noSvc, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	if res, text := call(t, noSvc, "list_history", map[string]any{}, false); !res.IsError || !strings.Contains(text, "not available") {
		t.Errorf("nil history list: isErr=%v text=%s", res.IsError, text)
	}
	if res, text := call(t, noSvc, "read_history", map[string]any{"id": eWeb.ID}, false); !res.IsError || !strings.Contains(text, "not available") {
		t.Errorf("nil history read: isErr=%v text=%s", res.IsError, text)
	}
}

func TestMCPReportProposals(t *testing.T) {
	changedAt := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	service := &fakeArtifacts{
		proposals: artifacts.ProposalReport{
			Version: 3,
			Model:   "qwen3:4b-instruct",
			Proposals: []artifacts.Proposal{
				{
					Section:        1,
					SectionHeading: "Accuracy",
					Claim:          0,
					OldClaim:       "ResNet-152 reached 3.57% error.",
					URL:            "https://arxiv.org/abs/1512.03385",
					SourceTitle:    "Deep Residual Learning",
					ChangedAt:      &changedAt,
					CurrentExcerpt: "ResNet-152 now achieves 3.21% error.",
					Status:         artifacts.ProposalUpdated,
					Suggestion:     "Update the error rate from 3.57% to 3.21%.",
				},
				{
					Section:        2,
					SectionHeading: "Limitations",
					Claim:          1,
					OldClaim:       "Training required 8 GPUs.",
					URL:            "https://example.com/gone",
					Gone:           true,
					Status:         artifacts.ProposalRemoved,
					Suggestion:     "The cited source is no longer in the index; remove this claim or find another source.",
				},
			},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{Artifacts: service}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	res, text := call(t, session, "report_proposals", map[string]any{"artifact": tid(7)}, false)
	if res.IsError || service.owner != testUser.ID {
		t.Fatalf("report_proposals: isErr=%v owner=%q text=%s", res.IsError, service.owner, text)
	}

	for _, want := range []string{
		"# Update proposals for report " + tid(7) + " (v3)",
		"Found 2 drifted claims (reviewed with qwen3:4b-instruct).",
		"## 1. Section 1: Accuracy [updated]",
		`Old claim: "ResNet-152 reached 3.57% error."`,
		"[Deep Residual Learning](<https://arxiv.org/abs/1512.03385>) (changed 2026-12-18)",
		`Current excerpt: "ResNet-152 now achieves 3.21% error."`,
		"Suggested change: Update the error rate from 3.57% to 3.21%.",
		"## 2. Section 2: Limitations [removed]",
		"[https://example.com/gone](<https://example.com/gone>) (removed from index)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}

	// Empty proposals renders clean no-drift message.
	service.proposals = artifacts.ProposalReport{Version: 3}
	res, text = call(t, session, "report_proposals", map[string]any{"artifact": tid(7)}, false)
	if res.IsError || !strings.Contains(text, "No claims have drifted") {
		t.Errorf("no drift: isErr=%v text=%s", res.IsError, text)
	}

	// Invalid artifact UUID and not-found/internal errors.
	if res, text := call(t, session, "report_proposals", map[string]any{"artifact": "not-a-uuid"}, false); !res.IsError ||
		!strings.Contains(text, artifacts.ErrNotFound.Error()) {
		t.Errorf("bad id: isErr=%v text=%s", res.IsError, text)
	}

	service.err = artifacts.ErrNotFound
	if res, text := call(t, session, "report_proposals", map[string]any{"artifact": tid(8)}, false); !res.IsError ||
		!strings.Contains(text, artifacts.ErrNotFound.Error()) {
		t.Errorf("other user's artifact: isErr=%v text=%s", res.IsError, text)
	}

	service.err = errors.New("pq: timeout")
	if res, text := call(t, session, "report_proposals", map[string]any{"artifact": tid(8)}, false); !res.IsError ||
		strings.Contains(text, "pq:") {
		t.Errorf("internal error leaked: %s", text)
	}

	// Unavailable artifacts service.
	noSvc, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	if res, text := call(t, noSvc, "report_proposals", map[string]any{"artifact": tid(7)}, false); !res.IsError ||
		!strings.Contains(text, artifacts.ErrUnavailable.Error()) {
		t.Errorf("nil artifacts: isErr=%v text=%s", res.IsError, text)
	}
}

func TestMCPSetLabWatch(t *testing.T) {
	fl := &fakeLabs{}
	session, _, err := connect(t, mcpServer(t, Services{Labs: fl}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	for _, hours := range []int{0, 24, 168, 720} {
		res, text := call(t, session, "set_lab_watch", map[string]any{"lab": tid(4), "every_hours": hours}, false)
		if res.IsError {
			t.Fatalf("every_hours=%d error: %s", hours, text)
		}

		var out setLabWatchOutput
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("decode: %v (%s)", err, text)
		}

		if out.Lab != tid(4) || out.WatchEveryHours != hours || fl.owner != testUser.ID || fl.watchHours != hours {
			t.Errorf("hours=%d: out=%+v owner=%q gotHours=%d", hours, out, fl.owner, fl.watchHours)
		}
	}

	// Validation: invalid interval does not reach service.
	callsBefore := fl.watchCalls
	for _, bad := range []int{-1, 12, 48} {
		if res, text := call(t, session, "set_lab_watch", map[string]any{"lab": tid(4), "every_hours": bad}, false); !res.IsError ||
			!strings.Contains(text, labs.ErrInvalidWatch.Error()) {
			t.Errorf("bad interval %d: isErr=%v text=%s", bad, res.IsError, text)
		}
	}
	if fl.watchCalls != callsBefore {
		t.Errorf("invalid intervals called SetWatch %d extra times", fl.watchCalls-callsBefore)
	}

	// Malformed lab UUID and owner/not-found errors.
	if res, text := call(t, session, "set_lab_watch", map[string]any{"lab": "4", "every_hours": 24}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("bad lab id: isErr=%v text=%s", res.IsError, text)
	}

	fl.err = labs.ErrNotFound
	if res, text := call(t, session, "set_lab_watch", map[string]any{"lab": tid(5), "every_hours": 24}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("missing lab: isErr=%v text=%s", res.IsError, text)
	}

	fl.err = errors.New("pq: down")
	if res, text := call(t, session, "set_lab_watch", map[string]any{"lab": tid(5), "every_hours": 24}, false); !res.IsError ||
		strings.Contains(text, "pq:") {
		t.Errorf("internal error leaked: %s", text)
	}

	// Unavailable labs service.
	noSvc, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	if res, text := call(t, noSvc, "set_lab_watch", map[string]any{"lab": tid(4), "every_hours": 24}, false); !res.IsError ||
		!strings.Contains(text, "labs are not available") {
		t.Errorf("nil labs: isErr=%v text=%s", res.IsError, text)
	}
}

func TestMCPUsageStats(t *testing.T) {
	tracker := llm.NewUsageTracker(&stubLLM{
		model: "qwen3:4b",
		usage: llm.Usage{InputTokens: 80, OutputTokens: 15, CachedTokens: 40},
	}, llm.UsageConfig{MaxCallsPerHour: 100, MaxTokensPerDay: 50000})

	labA, labB := tid(11), tid(12)
	if _, err := tracker.Stream(llm.WithUsageScope(context.Background(), llm.ScopeAnswer, labA), llm.Request{System: "sys"}, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := tracker.Stream(llm.WithUsageScope(llm.WithBackground(context.Background()), llm.ScopeRelate, labB), llm.Request{System: "rel"}, nil); err != nil {
		t.Fatal(err)
	}

	fl := &fakeLabs{}
	session, _, err := connect(t, mcpServer(t, Services{Usage: tracker, Labs: fl}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// Global usage snapshot.
	res, text := call(t, session, "usage_stats", map[string]any{}, false)
	if res.IsError {
		t.Fatalf("global usage_stats error: %s", text)
	}

	for _, want := range []string{
		"# LLM Usage",
		"Background LLM loops: active",
		"- Hourly calls: 2 / 100",
		"- Daily tokens: 190 / 50000",
		"## Totals",
		"- Calls: 2",
		"- Tokens: 160 prompt, 30 completion, 80 cached",
		"## By scope",
		"- answer: 1 call | 80 prompt, 15 completion, 40 cached",
		"- relate: 1 call | 80 prompt, 15 completion, 40 cached",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("global usage missing %q in:\n%s", want, text)
		}
	}

	// Lab-scoped usage verifies ownership and filters to that lab only.
	res, text = call(t, session, "usage_stats", map[string]any{"lab": labA}, false)
	if res.IsError {
		t.Fatalf("lab usage_stats error: %s", text)
	}

	if fl.owner != testUser.ID || len(fl.labIDs) != 1 || fl.labIDs[0] != labA {
		t.Errorf("ownership check: owner=%q labIDs=%v", fl.owner, fl.labIDs)
	}

	for _, want := range []string{
		"# LLM Usage: " + labA,
		"## Lab totals",
		"- Calls: 1",
		"- Tokens: 80 prompt, 15 completion, 40 cached",
		"- answer: 1 call | 80 prompt, 15 completion, 40 cached",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("lab usage missing %q in:\n%s", want, text)
		}
	}

	if strings.Contains(text, "- relate:") {
		t.Errorf("labA usage leaked labB scope:\n%s", text)
	}

	// Toggle pause_background true -> pauses live and rejects background calls.
	res, text = call(t, session, "usage_stats", map[string]any{"pause_background": true}, false)
	if res.IsError {
		t.Fatalf("pause_background=true error: %s", text)
	}

	if !tracker.BackgroundPaused() || !strings.Contains(text, "Background LLM loops: paused") {
		t.Errorf("expected paused state, paused=%v text=\n%s", tracker.BackgroundPaused(), text)
	}

	if _, err := tracker.Stream(llm.WithBackground(context.Background()), llm.Request{}, nil); !errors.Is(err, llm.ErrBackgroundPaused) {
		t.Errorf("background call while paused: err=%v, want ErrBackgroundPaused", err)
	}

	// Omitting pause_background preserves paused state.
	res, text = call(t, session, "usage_stats", map[string]any{}, false)
	if res.IsError || !tracker.BackgroundPaused() || !strings.Contains(text, "Background LLM loops: paused") {
		t.Errorf("omitted pause_background changed state: isErr=%v paused=%v text=\n%s", res.IsError, tracker.BackgroundPaused(), text)
	}

	// Toggle pause_background false -> resumes live.
	res, text = call(t, session, "usage_stats", map[string]any{"pause_background": false}, false)
	if res.IsError || tracker.BackgroundPaused() || !strings.Contains(text, "Background LLM loops: active") {
		t.Errorf("pause_background=false: isErr=%v paused=%v text=\n%s", res.IsError, tracker.BackgroundPaused(), text)
	}

	// Malformed lab ID rejected without mutating pause state.
	if res, text := call(t, session, "usage_stats", map[string]any{"lab": "not-a-uuid", "pause_background": true}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("bad lab id: isErr=%v text=%s", res.IsError, text)
	}

	if tracker.BackgroundPaused() {
		t.Error("bad lab id mutated background pause state")
	}

	// Unowned / missing lab rejected without mutating pause state.
	fl.err = labs.ErrNotFound
	if res, text := call(t, session, "usage_stats", map[string]any{"lab": labB, "pause_background": true}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("unowned lab: isErr=%v text=%s", res.IsError, text)
	}

	if tracker.BackgroundPaused() {
		t.Error("unowned lab mutated background pause state")
	}

	// Internal lab error sanitized.
	fl.err = errors.New("pq: down")
	if res, text := call(t, session, "usage_stats", map[string]any{"lab": labB}, false); !res.IsError ||
		strings.Contains(text, "pq:") {
		t.Errorf("internal error leaked: isErr=%v text=%s", res.IsError, text)
	}

	// Unlimited budget formatting and nil labs service check.
	unlimited := llm.NewUsageTracker(&stubLLM{model: "qwen3:4b"}, llm.UsageConfig{})
	noLabs, _, err := connect(t, mcpServer(t, Services{Usage: unlimited}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	res, text = call(t, noLabs, "usage_stats", map[string]any{}, false)
	if res.IsError || !strings.Contains(text, "- Hourly calls: 0 (unlimited)") || !strings.Contains(text, "- Daily tokens: 0 (unlimited)") {
		t.Errorf("unlimited usage: isErr=%v text=\n%s", res.IsError, text)
	}

	if res, text := call(t, noLabs, "usage_stats", map[string]any{"lab": labA}, false); !res.IsError ||
		!strings.Contains(text, "labs are not available") {
		t.Errorf("nil labs for lab usage: isErr=%v text=%s", res.IsError, text)
	}

	// Unavailable usage service.
	noSvc, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	if res, text := call(t, noSvc, "usage_stats", map[string]any{}, false); !res.IsError ||
		!strings.Contains(text, "usage tracking is not available") {
		t.Errorf("nil usage service: isErr=%v text=%s", res.IsError, text)
	}
}
