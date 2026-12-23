package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/auth"
	"web-crawler/internal/brain"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/threads"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

func TestNewHandlerWiresAllThreadsRoutes(t *testing.T) {
	threadID := uuid.MustParse(tid(81))
	turnID := uuid.MustParse(tid(82))
	topicID := uuid.MustParse(tid(83))
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	svc := &fakeThreadsService{
		listOut: []threads.Thread{
			{
				ID:          threadID,
				OwnerID:     testUser.ID,
				Title:       "Consensus Study",
				IncludeTags: []string{"distributed"},
				ExcludeTags: []string{"draft"},
				MatchMode:   brain.MatchAny,
				TopicID:     &topicID,
				TurnCount:   2,
				SourceCount: 3,
				UpdatedAt:   now,
			},
		},
		threadOut: threads.Thread{
			ID:          threadID,
			OwnerID:     testUser.ID,
			Title:       "Consensus Study",
			IncludeTags: []string{"distributed"},
			ExcludeTags: []string{"draft"},
			MatchMode:   brain.MatchAll,
			UpdatedAt:   now,
		},
		turnOut: threads.Turn{
			ID:             turnID,
			ThreadID:       threadID,
			Seq:            1,
			Kind:           threads.KindAnswer,
			Question:       "How does Raft elect leaders?",
			ResolvedQuery:  "How does Raft elect leaders?",
			RoutedMode:     threads.ModeAnswer,
			AnswerText:     "Raft uses randomized election timeouts [1].",
			NeedsWebLookup: false,
		},
		fetchOut: threads.FetchResult{
			Turn:        threads.Turn{ID: turnID, ThreadID: threadID, Seq: 2, Kind: threads.KindWebFetch},
			FetchedURLs: []string{"https://raft.github.io"},
			Tags:        []string{"raft"},
		},
		compareOut: answer.CompareResult{
			Question: "How does Raft elect leaders?",
			Diff:     answer.CompareDiff{Summary: "Harness verified 1/1 claims"},
		},
		promoteOut: threads.PromoteResult{
			TopicID:       topicID,
			Name:          "Consensus Topic",
			Tags:          []string{"distributed"},
			SourcesLinked: 3,
		},
	}
	turns := &fakeThreadTurns{}
	h := newTestHandler(Services{Threads: svc, Turns: turns}, testConfig())

	cases := []struct {
		method     string
		path       string
		body       string
		wantStatus int
		wantIn     string
	}{
		{http.MethodGet, "/api/threads", "", http.StatusOK, `"Consensus Study"`},
		{http.MethodPost, "/api/threads", `{"title":"Consensus Study","include_tags":["distributed"]}`, http.StatusCreated, `"Consensus Study"`},
		{http.MethodGet, "/api/threads/" + threadID.String(), "", http.StatusOK, `"Consensus Study"`},
		{http.MethodPut, "/api/threads/" + threadID.String() + "/scope", `{"include_tags":["distributed"],"exclude_tags":["draft"],"match_mode":"all"}`, http.StatusOK, `"match_mode":"all"`},
		{http.MethodPost, "/api/threads/" + threadID.String() + "/turns", `{"question":"How does Raft elect leaders?"}`, http.StatusCreated, `"Raft uses randomized election timeouts [1]."`},
		{http.MethodPost, "/api/threads/" + threadID.String() + "/fetch", `{"tags":["raft"]}`, http.StatusOK, `"https://raft.github.io"`},
		{http.MethodPost, "/api/threads/" + threadID.String() + "/challenge", `{"claim":"Raft avoids split votes"}`, http.StatusOK, `"How does Raft elect leaders?"`},
		{http.MethodPost, "/api/threads/" + threadID.String() + "/promote", `{"name":"Consensus Topic"}`, http.StatusCreated, `"sources_linked":3`},
		{http.MethodPost, "/api/threads/" + threadID.String() + "/turns/" + turnID.String() + "/compare", "", http.StatusOK, `"Harness verified 1/1 claims"`},
		{http.MethodDelete, "/api/threads/" + threadID.String(), "", http.StatusNoContent, ""},
	}

	for _, tc := range cases {
		unauth := do(h, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if unauth.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s %s: status %d, want 401", tc.method, tc.path, unauth.Code)
		}

		req := signedIn(httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := do(h, req)
		if rec.Code != tc.wantStatus {
			t.Fatalf("%s %s: status %d, want %d: %s", tc.method, tc.path, rec.Code, tc.wantStatus, rec.Body)
		}
		if tc.wantIn != "" && !strings.Contains(rec.Body.String(), tc.wantIn) {
			t.Errorf("%s %s: body missing %q:\n%s", tc.method, tc.path, tc.wantIn, rec.Body)
		}
		if svc.lastOwner != testUser.ID {
			t.Errorf("%s %s: owner=%q, want %q", tc.method, tc.path, svc.lastOwner, testUser.ID)
		}
	}

	if turns.holds != 4 || turns.releases != 4 {
		t.Errorf("expected 4 turn holds/releases (ask, fetch, challenge, compare), got %+v", turns)
	}
}

func TestMCPListAndReadThreads(t *testing.T) {
	threadID := uuid.MustParse(tid(84))
	turn1ID := uuid.MustParse(tid(85))
	turn2ID := uuid.MustParse(tid(86))
	topicID := uuid.MustParse(tid(87))
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	pub := time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)

	svc := &fakeThreadsService{
		listOut: []threads.Thread{
			{
				ID:          threadID,
				OwnerID:     testUser.ID,
				Title:       "Consensus & Replication",
				IncludeTags: []string{"distributed", "raft"},
				ExcludeTags: []string{"draft"},
				MatchMode:   brain.MatchAll,
				TopicID:     &topicID,
				TurnCount:   2,
				SourceCount: 2,
				UpdatedAt:   now,
			},
		},
		threadOut: threads.Thread{
			ID:          threadID,
			OwnerID:     testUser.ID,
			Title:       "Consensus & Replication",
			IncludeTags: []string{"distributed", "raft"},
			ExcludeTags: []string{"draft"},
			MatchMode:   brain.MatchAll,
			TopicID:     &topicID,
			TurnCount:   2,
			SourceCount: 2,
			UpdatedAt:   now,
			Turns: []threads.Turn{
				{
					ID:            turn1ID,
					ThreadID:      threadID,
					Seq:           1,
					Kind:          threads.KindAnswer,
					Question:      "How does Raft elect leaders?",
					ResolvedQuery: "How does Raft elect leaders?",
					RoutedMode:    threads.ModeAnswer,
					AnswerText:    "Raft uses randomized election timeouts [1].",
					Sources: []answer.Source{
						{N: 1, Result: retrieval.Result{URL: "https://raft.github.io/raft.pdf", Title: "In Search of an Understandable Consensus Algorithm", Host: "raft.github.io"}},
					},
					Verification: &answer.Verification{
						Claims: []answer.Claim{
							{Text: "Raft uses randomized election timeouts.", Cites: []int{1}, Verdict: answer.Supported},
						},
					},
					ScopeSummary: "#distributed #raft -#draft (all) · 2 sources",
					Model:        "qwen3:4b-instruct",
					DurationMs:   420,
				},
				{
					ID:             turn2ID,
					ThreadID:       threadID,
					Seq:            2,
					Kind:           threads.KindAnswer,
					Question:       "What about its latency on WAN?",
					ResolvedQuery:  "What is Raft leader election latency on WAN?",
					RoutedMode:     threads.ModeAnswer,
					Weak:           true,
					Abstained:      true,
					NeedsWebLookup: true,
					SuggestedTags:  []string{"wan-consensus", "raft"},
				},
			},
			Evidence: threads.EvidenceRail{
				Sources: []threads.RailSource{
					{
						URL:           "https://raft.github.io/raft.pdf",
						Title:         "In Search of an Understandable Consensus Algorithm",
						Domain:        "raft.github.io",
						PublishedAt:   &pub,
						CitedInTurns:  []int{1},
						VerifiedCount: 1,
					},
				},
				Conflicts: []threads.RailConflict{
					{
						TurnSeq: 1,
						A:       1,
						B:       2,
						About:   "throughput",
						QuoteA:  "Raft matches Multi-Paxos",
						QuoteB:  "Leaderless protocols beat Raft on geo-distributed workloads",
					},
				},
				Counters: []threads.RailCounter{
					{
						TurnSeq: 2,
						URL:     "https://example.org/critique",
						Title:   "WAN Limits of Raft",
						Stance:  weblookup.StanceChallenges,
						Reason:  "Leader bottleneck adds cross-region RTTs",
					},
				},
				TotalVerified:    1,
				TotalSupported:   1,
				TotalUnsupported: 0,
			},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{Threads: svc}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// 1. list_threads returns JSON metadata including #tags and promoted topic_id.
	res, text := call(t, session, "list_threads", map[string]any{"limit": 10}, false)
	if res.IsError {
		t.Fatalf("list_threads error: %s", text)
	}
	var out listThreadsOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("unmarshal list_threads: %v (%s)", err, text)
	}
	if len(out.Threads) != 1 {
		t.Fatalf("expected 1 thread, got %d", len(out.Threads))
	}
	got := out.Threads[0]
	if got.ID != threadID.String() || got.Title != "Consensus & Replication" || got.TopicID != topicID.String() ||
		got.TurnCount != 2 || got.SourceCount != 2 || got.MatchMode != brain.MatchAll ||
		!slices.Equal(got.Tags, []string{"#distributed", "#raft", "-#draft"}) ||
		!got.UpdatedAt.Equal(now) {
		t.Errorf("unexpected thread summary: %+v", got)
	}
	if svc.lastOwner != testUser.ID || svc.lastLimit != 10 {
		t.Errorf("list args mismatch: owner=%q limit=%d", svc.lastOwner, svc.lastLimit)
	}

	// Invalid limit rejected before calling service.
	res, text = call(t, session, "list_threads", map[string]any{"limit": 999}, false)
	if !res.IsError || !strings.Contains(text, "limit must be an integer") {
		t.Errorf("bad limit: isError=%v text=%s", res.IsError, text)
	}

	// 2. read_thread renders all turns, resolved follow-up query, gap notice, and Live Evidence Rail.
	res, text = call(t, session, "read_thread", map[string]any{"thread": threadID.String()}, false)
	if res.IsError {
		t.Fatalf("read_thread error: %s", text)
	}
	for _, want := range []string{
		"# Research Thread: Consensus & Replication",
		"promoted_topic=" + topicID.String(),
		"#distributed #raft -#draft (match=all)",
		"### Turn 1 [answer / answer]",
		"Raft uses randomized election timeouts [1].",
		"### Turn 2 [answer / answer]",
		"**Resolved query:** What is Raft leader election latency on WAN?",
		"needs_web_lookup=true",
		"#wan-consensus, #raft",
		"## Live Evidence Rail",
		"Verified claims: 1 (1 supported, 0 unsupported)",
		"### Sources (1)",
		"[In Search of an Understandable Consensus Algorithm](<https://raft.github.io/raft.pdf>)",
		"### Conflicts (1)",
		"Raft matches Multi-Paxos",
		"### Counter-Evidence (1)",
		"[challenges] [WAN Limits of Raft](<https://example.org/critique>)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("read_thread missing %q:\n%s", want, text)
		}
	}

	// 3. Malformed UUID, ownership denial, and internal DB error redaction.
	res, text = call(t, session, "read_thread", map[string]any{"thread": "not-a-uuid"}, false)
	if !res.IsError || text != threads.ErrNotFound.Error() {
		t.Errorf("malformed thread id: isError=%v text=%q", res.IsError, text)
	}

	svc.err = threads.ErrNotFound
	res, text = call(t, session, "read_thread", map[string]any{"thread": threadID.String()}, false)
	if !res.IsError || text != threads.ErrNotFound.Error() {
		t.Errorf("unowned thread: isError=%v text=%q", res.IsError, text)
	}

	svc.err = errors.New("pq: connection refused")
	res, text = call(t, session, "list_threads", nil, false)
	if !res.IsError || strings.Contains(text, "pq") {
		t.Errorf("internal error leaked: isError=%v text=%q", res.IsError, text)
	}
}

func TestMCPThreadAskCreateFollowUpScopeAndGap(t *testing.T) {
	createdID := uuid.MustParse(tid(88))
	existingID := uuid.MustParse(tid(89))

	svc := &fakeThreadsService{
		threadOut: threads.Thread{
			ID:          createdID,
			OwnerID:     testUser.ID,
			IncludeTags: []string{"distributed"},
			ExcludeTags: []string{"legacy"},
			MatchMode:   brain.MatchAny,
		},
		turnOut: threads.Turn{
			ID:            uuid.MustParse(tid(90)),
			ThreadID:      createdID,
			Seq:           1,
			Kind:          threads.KindAnswer,
			Question:      "How does Raft work?",
			ResolvedQuery: "How does Raft work?",
			RoutedMode:    threads.ModeAnswer,
			AnswerText:    "Raft separates leader election and log replication [1].",
			ScopeSummary:  "#distributed -#legacy (all) · 1 source",
			Sources: []answer.Source{
				{N: 1, Result: retrieval.Result{URL: "https://raft.github.io", Title: "Raft Paper"}},
			},
		},
	}
	turns := &fakeThreadTurns{}

	session, _, err := connect(t, mcpServer(t, Services{Threads: svc, Turns: turns}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Omitting thread creates a new thread with tags/match and asks inside it.
	res, text := call(t, session, "thread_ask", map[string]any{
		"question":     "How does Raft work?",
		"title":        "Raft Notes",
		"include_tags": []string{"distributed"},
		"exclude_tags": []string{"legacy"},
		"match":        "all",
	}, false)
	if res.IsError {
		t.Fatalf("thread_ask new thread error: %s", text)
	}
	for _, want := range []string{
		"(new thread)",
		createdID.String(),
		"Raft separates leader election and log replication [1].",
		"[1] Raft Paper <https://raft.github.io>",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("thread_ask missing %q:\n%s", want, text)
		}
	}
	if svc.lastCreate.Title != "Raft Notes" || !slices.Equal(svc.lastCreate.IncludeTags, []string{"distributed"}) ||
		!slices.Equal(svc.lastCreate.ExcludeTags, []string{"legacy"}) || svc.lastCreate.MatchMode != "all" {
		t.Errorf("unexpected create request: %+v", svc.lastCreate)
	}
	if svc.lastThreadID != createdID || svc.lastAsk.Question != "How does Raft work?" || svc.lastAsk.SearchOnly {
		t.Errorf("unexpected ask call: thread=%s ask=%+v", svc.lastThreadID, svc.lastAsk)
	}
	if turns.holds != 1 || turns.releases != 1 || turns.lastOwner != testUser.ID {
		t.Errorf("turn hold mismatch: %+v", turns)
	}

	// 2. Follow-up on existing thread with scope update + search_only + gap reporting.
	svc.threadOut = threads.Thread{
		ID:          existingID,
		OwnerID:     testUser.ID,
		IncludeTags: []string{"distributed"},
		ExcludeTags: []string{"legacy"},
		MatchMode:   brain.MatchAny,
	}
	svc.turnOut = threads.Turn{
		ID:             uuid.MustParse(tid(91)),
		ThreadID:       existingID,
		Seq:            2,
		Kind:           threads.KindSearch,
		Question:       "What about its WAN latency?",
		ResolvedQuery:  "What is Raft WAN latency?",
		RoutedMode:     threads.ModeSearch,
		Weak:           true,
		NeedsWebLookup: true,
		SuggestedTags:  []string{"raft-wan", "latency"},
		Sources:        []answer.Source{},
	}

	res, text = call(t, session, "thread_ask", map[string]any{
		"thread":       existingID.String(),
		"question":     "What about its WAN latency?",
		"include_tags": []string{"distributed", "wan"},
		"search_only":  true,
	}, false)
	if res.IsError {
		t.Fatalf("thread_ask follow-up error: %s", text)
	}
	for _, want := range []string{
		existingID.String(),
		"_Resolved query: What is Raft WAN latency?_",
		"needs_web_lookup=true",
		"did not automatically fetch from the web",
		"#raft-wan, #latency",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("thread_ask follow-up missing %q:\n%s", want, text)
		}
	}
	// Existing exclude_tags and match_mode preserved while include_tags updated.
	if !slices.Equal(svc.lastIncTags, []string{"distributed", "wan"}) ||
		!slices.Equal(svc.lastExcTags, []string{"legacy"}) ||
		svc.lastMatch != brain.MatchAny || !svc.lastAsk.SearchOnly {
		t.Errorf("scope update mismatch: inc=%v exc=%v match=%q searchOnly=%v", svc.lastIncTags, svc.lastExcTags, svc.lastMatch, svc.lastAsk.SearchOnly)
	}

	// 3. Validation errors and unavailable service.
	res, text = call(t, session, "thread_ask", map[string]any{"question": "   "}, false)
	if !res.IsError || !strings.Contains(text, "question is required") {
		t.Errorf("empty question: isError=%v text=%s", res.IsError, text)
	}
	res, text = call(t, session, "thread_ask", map[string]any{"question": "x", "match": "xor"}, false)
	if !res.IsError {
		t.Errorf("invalid match mode should fail: %s", text)
	}

	unavailSession, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []struct {
		name string
		args map[string]any
	}{
		{"list_threads", nil},
		{"read_thread", map[string]any{"thread": existingID.String()}},
		{"thread_ask", map[string]any{"question": "hello"}},
	} {
		res, text = call(t, unavailSession, tool.name, tool.args, false)
		if !res.IsError || !strings.Contains(text, "not available") {
			t.Errorf("%s without service: isError=%v text=%s", tool.name, res.IsError, text)
		}
	}
}

// End-to-end check with real threads.Service: verifies user ownership isolation
// across two tokens and proves thread_ask never auto-triggers webLookup.Look.
func TestMCPThreadsOwnershipAndNoAutoWebFetch(t *testing.T) {
	store := newMemThreadsStore()
	webSpy := &spyThreadWebLookup{}
	ansStub := &stubThreadAnswerer{err: answer.ErrNoSources}

	threadSvc := threads.NewService(threads.Deps{
		Store:     store,
		Answer:    ansStub,
		WebLookup: webSpy,
	})

	otherUser := auth.User{ID: "00000000-0000-0000-0000-000000000099", Username: "bob"}
	const otherToken = "arachne_bob_token"
	multiAuth := &multiTokenAuth{
		tokens: map[string]auth.User{
			testToken:  testUser,
			otherToken: otherUser,
		},
	}

	cfg := testConfig()
	cfg.MCP = true
	srv := httptest.NewServer(NewHandler(zap.NewNop().Sugar(), Services{Auth: multiAuth, Threads: threadSvc}, cfg))
	t.Cleanup(srv.Close)

	aliceSession, _, err := connect(t, srv, testToken)
	if err != nil {
		t.Fatal(err)
	}
	bobSession, _, err := connect(t, srv, otherToken)
	if err != nil {
		t.Fatal(err)
	}

	// Alice asks a question that has no indexed sources.
	res, text := call(t, aliceSession, "thread_ask", map[string]any{
		"question": "What are the latest Raft pre-vote benchmarks?",
	}, false)
	if res.IsError {
		t.Fatalf("alice thread_ask failed: %s", text)
	}
	if webSpy.calls != 0 {
		t.Fatalf("thread_ask auto-triggered web lookup %d times; expected 0", webSpy.calls)
	}
	if !strings.Contains(text, "needs_web_lookup=true") || !strings.Contains(text, "Suggested tags:") {
		t.Errorf("expected gap notice and suggested tags:\n%s", text)
	}

	// Alice sees her thread in list_threads; Bob sees zero threads.
	res, aliceListText := call(t, aliceSession, "list_threads", nil, false)
	if res.IsError {
		t.Fatalf("alice list_threads: %s", aliceListText)
	}
	var aliceList listThreadsOutput
	if err := json.Unmarshal([]byte(aliceListText), &aliceList); err != nil || len(aliceList.Threads) != 1 {
		t.Fatalf("alice list = %s err=%v", aliceListText, err)
	}
	aliceThreadID := aliceList.Threads[0].ID

	res, bobListText := call(t, bobSession, "list_threads", nil, false)
	if res.IsError {
		t.Fatalf("bob list_threads: %s", bobListText)
	}
	var bobList listThreadsOutput
	if err := json.Unmarshal([]byte(bobListText), &bobList); err != nil || len(bobList.Threads) != 0 {
		t.Fatalf("bob should see 0 threads, got %s err=%v", bobListText, err)
	}

	// Bob cannot read or ask inside Alice's thread.
	res, text = call(t, bobSession, "read_thread", map[string]any{"thread": aliceThreadID}, false)
	if !res.IsError || text != threads.ErrNotFound.Error() {
		t.Errorf("bob read_thread on alice's thread: isError=%v text=%q", res.IsError, text)
	}
	res, text = call(t, bobSession, "thread_ask", map[string]any{"thread": aliceThreadID, "question": "hijack"}, false)
	if !res.IsError || text != threads.ErrNotFound.Error() {
		t.Errorf("bob thread_ask on alice's thread: isError=%v text=%q", res.IsError, text)
	}
}

type multiTokenAuth struct {
	tokens map[string]auth.User
}

func (a *multiTokenAuth) Login(context.Context, string, string, string, string) (auth.Session, error) {
	return auth.Session{}, auth.ErrUnauthenticated
}
func (a *multiTokenAuth) Logout(context.Context, string) error { return nil }
func (a *multiTokenAuth) Authenticate(context.Context, string) (auth.User, time.Time, error) {
	return auth.User{}, time.Time{}, auth.ErrUnauthenticated
}
func (a *multiTokenAuth) AuthenticateToken(_ context.Context, raw string) (auth.User, error) {
	if u, ok := a.tokens[raw]; ok {
		return u, nil
	}
	return auth.User{}, auth.ErrUnauthenticated
}
func (a *multiTokenAuth) ChangePassword(context.Context, auth.User, string, string, string, string) (auth.Session, error) {
	return auth.Session{}, auth.ErrUnauthenticated
}

type spyThreadWebLookup struct {
	calls int
}

func (s *spyThreadWebLookup) Look(context.Context, string, string, weblookup.Events) ([]string, error) {
	s.calls++
	return []string{"https://example.org/should-not-happen"}, nil
}

type stubThreadAnswerer struct {
	err error
}

func (s *stubThreadAnswerer) Answer(context.Context, answer.Request, answer.Events) (answer.Result, error) {
	return answer.Result{}, s.err
}
func (s *stubThreadAnswerer) Verify(context.Context, answer.Result, answer.VerifyEvents) (answer.Verification, error) {
	return answer.Verification{}, nil
}
func (s *stubThreadAnswerer) Verifying() bool { return false }
func (s *stubThreadAnswerer) Decompose(context.Context, answer.Request) (answer.DecomposeResult, error) {
	return answer.DecomposeResult{}, s.err
}
func (s *stubThreadAnswerer) Compare(context.Context, answer.Request) (answer.CompareResult, error) {
	return answer.CompareResult{}, s.err
}

type memThreadsStore struct {
	mu      sync.Mutex
	threads map[uuid.UUID]threads.Thread
	turns   map[uuid.UUID][]threads.Turn
}

func newMemThreadsStore() *memThreadsStore {
	return &memThreadsStore{
		threads: make(map[uuid.UUID]threads.Thread),
		turns:   make(map[uuid.UUID][]threads.Turn),
	}
}

func (m *memThreadsStore) ListThreads(_ context.Context, ownerID string, limit int) ([]threads.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []threads.Thread{}
	for _, th := range m.threads {
		if th.OwnerID != ownerID {
			continue
		}
		th.TurnCount = len(m.turns[th.ID])
		out = append(out, th)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *memThreadsStore) CreateThread(_ context.Context, t threads.Thread) (threads.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.threads[t.ID] = t
	return t, nil
}

func (m *memThreadsStore) GetThread(_ context.Context, ownerID string, threadID uuid.UUID) (threads.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	th, ok := m.threads[threadID]
	if !ok || th.OwnerID != ownerID {
		return threads.Thread{}, threads.ErrNotFound
	}
	return th, nil
}

func (m *memThreadsStore) DeleteThread(_ context.Context, ownerID string, threadID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	th, ok := m.threads[threadID]
	if !ok || th.OwnerID != ownerID {
		return threads.ErrNotFound
	}
	delete(m.threads, threadID)
	delete(m.turns, threadID)
	return nil
}

func (m *memThreadsStore) UpdateThreadScope(_ context.Context, ownerID string, threadID uuid.UUID, scope threads.ScopeUpdate) (threads.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	th, ok := m.threads[threadID]
	if !ok || th.OwnerID != ownerID {
		return threads.Thread{}, threads.ErrNotFound
	}
	th.IncludeTags = slices.Clone(scope.IncludeTags)
	th.ExcludeTags = slices.Clone(scope.ExcludeTags)
	th.MatchMode = scope.MatchMode
	m.threads[threadID] = th
	return th, nil
}

func (m *memThreadsStore) UpdateThreadTitle(_ context.Context, ownerID string, threadID uuid.UUID, title string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	th, ok := m.threads[threadID]
	if !ok || th.OwnerID != ownerID {
		return threads.ErrNotFound
	}
	th.Title = title
	m.threads[threadID] = th
	return nil
}

func (m *memThreadsStore) SetThreadTopic(_ context.Context, ownerID string, threadID, topicID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	th, ok := m.threads[threadID]
	if !ok || th.OwnerID != ownerID {
		return threads.ErrNotFound
	}
	id := topicID
	th.TopicID = &id
	m.threads[threadID] = th
	return nil
}

func (m *memThreadsStore) ListTurns(_ context.Context, threadID uuid.UUID) ([]threads.Turn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.turns[threadID]), nil
}

func (m *memThreadsStore) GetTurn(_ context.Context, threadID, turnID uuid.UUID) (threads.Turn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, tr := range m.turns[threadID] {
		if tr.ID == turnID {
			return tr, nil
		}
	}
	return threads.Turn{}, threads.ErrTurnNotFound
}

func (m *memThreadsStore) AppendTurn(_ context.Context, turn threads.Turn) (threads.Turn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.threads[turn.ThreadID]; !ok {
		return threads.Turn{}, threads.ErrNotFound
	}
	turn.Seq = len(m.turns[turn.ThreadID]) + 1
	m.turns[turn.ThreadID] = append(m.turns[turn.ThreadID], turn)
	return turn, nil
}

func (m *memThreadsStore) UpdateTurnCompare(_ context.Context, threadID, turnID uuid.UUID, cmp answer.CompareResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, tr := range m.turns[threadID] {
		if tr.ID == turnID {
			c := cmp
			m.turns[threadID][i].Compare = &c
			return nil
		}
	}
	return threads.ErrTurnNotFound
}

func (m *memThreadsStore) UpdateTurnEpistemicStamp(_ context.Context, turnID uuid.UUID, stamp threads.TurnEpistemicStamp) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for tid, list := range m.turns {
		for i, tr := range list {
			if tr.ID == turnID {
				s := stamp
				m.turns[tid][i].EpistemicStamp = &s
				return nil
			}
		}
	}
	return threads.ErrTurnNotFound
}
