package searchapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/atlas"
	"web-crawler/internal/brain"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/topicagent"

	"github.com/google/uuid"
)

func TestNewHandlerWiresAllV2Routes(t *testing.T) {
	topicA := uuid.MustParse(tid(61))
	topicB := uuid.MustParse(tid(62))
	briefingID := tid(63)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	brainSvc := &fakeBrainService{
		topics: []brain.TopicSummary{
			{ID: topicA, Name: "AI Systems", Slug: "ai-systems", PageCount: 3, ClaimCount: 12, UpdatedAt: now},
		},
		resolution: brain.ScopeResolution{
			PageURLs:             []string{"https://arxiv.org/abs/2501.00001"},
			Scoped:               true,
			IncludeCount:         1,
			ExcludeCount:         1,
			Match:                brain.MatchAny,
			MatchingPages:        1,
			ExcludedOverlapPages: 1,
			MatchingClaims:       4,
			Summary:              "1 topic, excluding 1 (1 overlapping removed) · 1 source, 4 claims",
		},
	}
	answerSvc := &fakeBrainAnswerer{
		res: answer.Result{
			Answer: "Transformers scale smoothly [1].",
			Sources: []answer.Source{
				{N: 1, InLab: true, Result: retrieval.Result{URL: "https://arxiv.org/abs/2501.00001", Title: "Scaling Paper"}},
			},
		},
	}
	searchSvc := &fakeBrainSearcher{
		results: []retrieval.Result{{URL: "https://arxiv.org/abs/2501.00001", Title: "Scaling Paper", Host: "arxiv.org"}},
	}
	topicAgentSvc := &fakeTopicAgent{
		entry: topicagent.TopicEntry{
			LabID:        topicA.String(),
			Title:        "AI Systems",
			Summary:      "Concise overview.",
			BodyMarkdown: "# AI Systems\n",
			Frontier:     []topicagent.FrontierItem{},
			Conflicts:    []topicagent.ConflictItem{},
			Wikilinks:    []string{"Biology"},
			Version:      1,
			UpdatedAt:    now,
			UpdatedBy:    "deterministic",
		},
		intent:      topicagent.Intent{Preset: topicagent.IntentFrontier},
		suggestions: []topicagent.PromptSuggestion{{ID: "s1", Label: "Frontier", Prompt: "Check new papers", Kind: topicagent.ActionResearch}},
		mission:     topicagent.Mission{ID: tid(64), OwnerID: testUser.ID, LabID: topicA.String(), Status: topicagent.MissionRunning, Steps: []topicagent.MissionStep{}, StartedAt: now},
		missions:    []topicagent.Mission{{ID: tid(64), OwnerID: testUser.ID, LabID: topicA.String(), Status: topicagent.MissionDone, Steps: []topicagent.MissionStep{}, StartedAt: now}},
		briefings:   []topicagent.Briefing{{ID: briefingID, OwnerID: testUser.ID, LabID: topicA.String(), Kind: topicagent.BriefingFrontierUpdate, Severity: topicagent.SeverityInfo, Title: "New frontier paper", Status: topicagent.BriefingUnread, CreatedAt: now}},
		briefing:    topicagent.Briefing{ID: briefingID, OwnerID: testUser.ID, LabID: topicA.String(), Status: topicagent.BriefingRead, CreatedAt: now},
	}
	atlasSvc := &fakeAtlasService{
		owner: testUser.ID,
		snap: atlas.AtlasSnapshot{
			Topics: []atlas.TopicRecord{
				{ID: topicA.String(), Name: "AI Systems", Intent: "Scaling", UpdatedAt: now},
				{ID: topicB.String(), Name: "Biology", Intent: "Proteins", UpdatedAt: now},
			},
			Sources: []atlas.SourceRecord{
				{URL: "https://arxiv.org/abs/2501.00001", Title: "Scaling Paper", Year: 2025, TopicIDs: []string{topicA.String(), topicB.String()}},
			},
		},
	}

	h := newTestHandler(Services{
		Searcher:   searchSvc,
		Answerer:   answerSvc,
		Labs:       &fakeLabs{},
		Brain:      brainSvc,
		TopicAgent: topicAgentSvc,
		Atlas:      atlasSvc,
	}, testConfig())

	// Page alias: GET /topics/{id} redirects unauthenticated browsers and serves HTML when signed in.
	unauthPage := do(h, httptest.NewRequest(http.MethodGet, "/topics/"+topicA.String(), nil))
	if unauthPage.Code != http.StatusSeeOther {
		t.Errorf("unauthenticated GET /topics/{id}: status %d, want 303", unauthPage.Code)
	}
	authPage := do(h, withSession(httptest.NewRequest(http.MethodGet, "/topics/"+topicA.String(), nil)))
	if authPage.Code != http.StatusOK || !strings.Contains(authPage.Header().Get("Content-Type"), "text/html") {
		t.Errorf("authenticated GET /topics/{id}: status %d ct=%q", authPage.Code, authPage.Header().Get("Content-Type"))
	}

	cases := []struct {
		method     string
		path       string
		body       string
		wantStatus int
		wantCT     string
		wantIn     string
	}{
		// Brain routes
		{http.MethodGet, "/api/brain/topics", "", http.StatusOK, "application/json", `"AI Systems"`},
		{http.MethodPost, "/api/brain/scope/preview", `{"include":["` + topicA.String() + `"],"exclude":["` + topicB.String() + `"]}`, http.StatusOK, "application/json", `"excluded_overlap_pages":1`},
		{http.MethodPost, "/api/brain/ask", `{"question":"How do transformers scale?","include":["` + topicA.String() + `"]}`, http.StatusOK, "application/json", `"Transformers scale smoothly [1]."`},
		{http.MethodPost, "/api/brain/search", `{"q":"scaling","include":["` + topicA.String() + `"]}`, http.StatusOK, "application/json", `"Scaling Paper"`},
		{http.MethodPost, "/api/brain/topics/" + topicA.String() + "/pages", `{"page_url":"https://example.org/p1"}`, http.StatusOK, "application/json", `"https://example.org/p1"`},
		{http.MethodDelete, "/api/brain/topics/" + topicA.String() + "/pages?page_url=https://example.org/p1", "", http.StatusNoContent, "", ""},

		// Topic Agents, Living Encyclopedia & Briefings routes
		{http.MethodGet, "/api/intents", "", http.StatusOK, "application/json", `"frontier"`},
		{http.MethodGet, "/api/topics/" + topicA.String() + "/entry", "", http.StatusOK, "application/json", `"Concise overview."`},
		{http.MethodPost, "/api/topics/" + topicA.String() + "/entry/refresh", `{"use_llm":false}`, http.StatusOK, "application/json", `"updated_by":"deterministic"`},
		{http.MethodPut, "/api/topics/" + topicA.String() + "/intent", `{"preset":"frontier"}`, http.StatusOK, "application/json", `"preset":"frontier"`},
		{http.MethodGet, "/api/topics/" + topicA.String() + "/suggestions", "", http.StatusOK, "application/json", `"Check new papers"`},
		{http.MethodPost, "/api/topics/" + topicA.String() + "/agent", `{"instruction":"curate entry"}`, http.StatusAccepted, "application/json", `"status":"running"`},
		{http.MethodGet, "/api/topics/" + topicA.String() + "/agent/missions", "", http.StatusOK, "application/json", `"missions"`},
		{http.MethodGet, "/api/briefings", "", http.StatusOK, "application/json", `"New frontier paper"`},
		{http.MethodPost, "/api/briefings/" + briefingID + "/status", `{"status":"read"}`, http.StatusOK, "application/json", `"status":"read"`},
		{http.MethodPost, "/api/briefings/scan", "", http.StatusOK, "application/json", `"briefings"`},

		// Atlas & Interop routes
		{http.MethodGet, "/api/atlas/graph", "", http.StatusOK, "application/json", `"bridge_sources":1`},
		{http.MethodGet, "/api/export/obsidian", "", http.StatusOK, "application/zip", ""},
		{http.MethodGet, "/api/export/zotero?format=csljson", "", http.StatusOK, "application/vnd.citationstyles.csl+json", `"Scaling Paper"`},
		{http.MethodGet, "/api/export/zotero?format=bib", "", http.StatusOK, "text/x-bibtex", `Scaling Paper`},
		{http.MethodPost, "/api/topics/" + topicA.String() + "/import/zotero", `[{"title":"Imported Paper","URL":"https://example.org/imported"}]`, http.StatusOK, "application/json", `"imported":1`},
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
		if tc.wantCT != "" && !strings.Contains(rec.Header().Get("Content-Type"), tc.wantCT) {
			t.Errorf("%s %s: content-type %q, want %q", tc.method, tc.path, rec.Header().Get("Content-Type"), tc.wantCT)
		}
		if tc.wantIn != "" && !strings.Contains(rec.Body.String(), tc.wantIn) {
			t.Errorf("%s %s: body missing %q:\n%s", tc.method, tc.path, tc.wantIn, rec.Body)
		}
		if tc.wantCT == "application/zip" {
			zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
			if err != nil || len(zr.File) == 0 {
				t.Errorf("obsidian export returned invalid zip: err=%v files=%d", err, len(zr.File))
			}
		}
	}
}

func TestMCPBrainAskAndScopePreview(t *testing.T) {
	topicA := uuid.MustParse(tid(71))
	topicB := uuid.MustParse(tid(72))

	brainSvc := &fakeBrainService{
		resolution: brain.ScopeResolution{
			PageURLs:             []string{"https://go.dev/doc/effective_go"},
			Scoped:               true,
			IncludeCount:         1,
			ExcludeCount:         1,
			Match:                brain.MatchAll,
			MatchingPages:        1,
			ExcludedOverlapPages: 2,
			MatchingClaims:       9,
			Summary:              "1 topic, excluding 1 (2 overlapping removed) · 1 source, 9 claims",
		},
	}
	ansSvc := &fakeBrainAnswerer{
		res: answer.Result{
			Answer: "Channels coordinate goroutines [1].",
			Sources: []answer.Source{
				{N: 1, InLab: true, Result: retrieval.Result{URL: "https://go.dev/doc/effective_go", Title: "Effective Go"}},
			},
		},
	}
	harnessSvc := &fakeHarnessAnswerer{
		compareRes: answer.CompareResult{
			Question: "Compare channels",
			Baseline: answer.CompareArm{Mode: answer.CompareModeBaseline, Answer: "Baseline [1]."},
			Harness:  answer.CompareArm{Mode: answer.CompareModeHarness, Answer: "Harness [1]."},
			Diff:     answer.CompareDiff{Summary: "Harness verified 1/1 claims"},
		},
		decomposeRes: answer.DecomposeResult{
			Question:   "Decompose A and B",
			Decomposed: true,
			Answer:     "Synthesized [1].",
			Usage:      llm.Usage{InputTokens: 100, OutputTokens: 40},
			Hops:       []answer.SubHop{{Index: 1, Question: "What is A?", Status: answer.HopSupported, Answer: "A [1]."}},
		},
	}
	turns := &fakeHarnessTurns{}

	session, _, err := connect(t, mcpServer(t, Services{
		Brain:         brainSvc,
		Answerer:      ansSvc,
		HarnessAnswer: harnessSvc,
		Turns:         turns,
	}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// 1. brain_scope_preview returns JSON with excluded_overlap_pages and enforces owner ID.
	res, text := call(t, session, "brain_scope_preview", map[string]any{
		"include": []string{topicA.String()},
		"exclude": []string{topicB.String()},
		"match":   "all",
	}, false)
	if res.IsError {
		t.Fatalf("brain_scope_preview error: %s", text)
	}
	var gotScope brain.ScopeResolution
	if err := json.Unmarshal([]byte(text), &gotScope); err != nil {
		t.Fatalf("unmarshal brain_scope_preview: %v (%s)", err, text)
	}
	if gotScope.MatchingPages != 1 || gotScope.MatchingClaims != 9 || gotScope.ExcludedOverlapPages != 2 || gotScope.Match != brain.MatchAll {
		t.Errorf("unexpected scope resolution: %+v", gotScope)
	}
	if brainSvc.lastOwner != testUser.ID || !slices.Equal(brainSvc.lastFilter.Include, []uuid.UUID{topicA}) || !slices.Equal(brainSvc.lastFilter.Exclude, []uuid.UUID{topicB}) {
		t.Errorf("brain filter mismatch: owner=%q filter=%+v", brainSvc.lastOwner, brainSvc.lastFilter)
	}

	// 2. brain_ask in answer mode.
	res, text = call(t, session, "brain_ask", map[string]any{
		"question": "How do goroutines coordinate?",
		"include":  []string{topicA.String()},
		"exclude":  []string{topicB.String()},
	}, false)
	if res.IsError {
		t.Fatalf("brain_ask answer error: %s", text)
	}
	for _, want := range []string{"_Scope:", "Channels coordinate goroutines [1].", "[1] Effective Go <https://go.dev/doc/effective_go> (lab)"} {
		if !strings.Contains(text, want) {
			t.Errorf("brain_ask missing %q:\n%s", want, text)
		}
	}
	if ansSvc.calls != 1 || !ansSvc.gotReq.LabOnly || ansSvc.gotReq.OwnerID != testUser.ID || turns.held != 1 || turns.released != 1 {
		t.Errorf("brain_ask state mismatch: calls=%d labOnly=%v owner=%q held=%d released=%d", ansSvc.calls, ansSvc.gotReq.LabOnly, ansSvc.gotReq.OwnerID, turns.held, turns.released)
	}

	// 3. brain_ask in compare mode.
	res, text = call(t, session, "brain_ask", map[string]any{
		"question": "Compare channels",
		"include":  []string{topicA.String()},
		"mode":     "compare",
	}, false)
	if res.IsError || !strings.Contains(text, "# Raw RAG vs Arachne Harness") || !strings.Contains(text, "Harness [1].") {
		t.Errorf("brain_ask compare failed: isError=%v text=%s", res.IsError, text)
	}

	// 4. brain_ask in decompose mode.
	res, text = call(t, session, "brain_ask", map[string]any{
		"question": "Decompose A and B",
		"include":  []string{topicA.String()},
		"mode":     "decompose",
	}, false)
	if res.IsError || !strings.Contains(text, "# Multi-Hop Decomposition") || !strings.Contains(text, "Hop 1 [supported]") {
		t.Errorf("brain_ask decompose failed: isError=%v text=%s", res.IsError, text)
	}

	// 5. Empty resolved scope short-circuits without calling the answerer or holding turns.
	prevCalls, prevHeld := ansSvc.calls, turns.held
	brainSvc.resolution = brain.ScopeResolution{Scoped: true, PageURLs: []string{}, ExcludedOverlapPages: 3, Summary: "1 topic, excluding 1 (3 overlapping removed) · 0 sources"}
	res, text = call(t, session, "brain_ask", map[string]any{
		"question": "Anything left?",
		"include":  []string{topicA.String()},
		"exclude":  []string{topicA.String()},
	}, false)
	if res.IsError || !strings.Contains(text, "No matching sources in the selected scope.") || ansSvc.calls != prevCalls || turns.held != prevHeld {
		t.Errorf("empty scope short-circuit failed: isError=%v calls=%d/%d held=%d/%d text=%s", res.IsError, ansSvc.calls, prevCalls, turns.held, prevHeld, text)
	}

	// 6. Ownership rejection: unowned topic returns brain.ErrNotFound.
	brainSvc.err = brain.ErrNotFound
	res, text = call(t, session, "brain_scope_preview", map[string]any{"include": []string{topicA.String()}}, false)
	if !res.IsError || text != brain.ErrNotFound.Error() {
		t.Errorf("unowned brain_scope_preview: isError=%v text=%q", res.IsError, text)
	}
	res, text = call(t, session, "brain_ask", map[string]any{"question": "Q", "include": []string{topicA.String()}}, false)
	if !res.IsError || text != brain.ErrNotFound.Error() {
		t.Errorf("unowned brain_ask: isError=%v text=%q", res.IsError, text)
	}

	// 7. Internal error sanitized.
	brainSvc.err = errors.New("pq: relation missing")
	res, text = call(t, session, "brain_scope_preview", map[string]any{}, false)
	if !res.IsError || strings.Contains(text, "pq:") {
		t.Errorf("internal brain error leaked: isError=%v text=%q", res.IsError, text)
	}
	brainSvc.err = nil

	// 8. Validation errors.
	res, text = call(t, session, "brain_ask", map[string]any{"question": "   "}, false)
	if !res.IsError || !strings.Contains(text, "question is required") {
		t.Errorf("empty question: isError=%v text=%q", res.IsError, text)
	}
	res, text = call(t, session, "brain_ask", map[string]any{"question": "Q", "mode": "bogus"}, false)
	if !res.IsError || !strings.Contains(text, "mode must be") {
		t.Errorf("invalid mode: isError=%v text=%q", res.IsError, text)
	}
	res, text = call(t, session, "brain_scope_preview", map[string]any{"include": []string{"not-a-uuid"}}, false)
	if !res.IsError || !strings.Contains(text, "invalid topic id") {
		t.Errorf("invalid uuid: isError=%v text=%q", res.IsError, text)
	}

	// 9. Nil brain service.
	sessionNil, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text = call(t, sessionNil, "brain_ask", map[string]any{"question": "Q"}, false)
	if !res.IsError || !strings.Contains(text, "brain is not available") {
		t.Errorf("nil brain_ask: isError=%v text=%q", res.IsError, text)
	}
	res, text = call(t, sessionNil, "brain_scope_preview", map[string]any{}, false)
	if !res.IsError || !strings.Contains(text, "brain is not available") {
		t.Errorf("nil brain_scope_preview: isError=%v text=%q", res.IsError, text)
	}
}

func TestMCPTopicEntryAndAgentDispatch(t *testing.T) {
	topicID := tid(81)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	labSvc := &fakeLabs{}
	taSvc := &fakeTopicAgent{
		entry: topicagent.TopicEntry{
			LabID:        topicID,
			Title:        "Distributed Consensus",
			Summary:      "Deterministic synthesis of consensus protocols.",
			BodyMarkdown: "## Core Claims\n- Raft elects a single leader per term.",
			Frontier: []topicagent.FrontierItem{
				{Title: "Byzantine HotStuff-2", URL: "https://eprint.iacr.org/2023/397", Year: 2025, CitedBy: 42, Subtopic: "BFT", Read: false},
			},
			Conflicts: []topicagent.ConflictItem{
				{
					FactID:       tid(82),
					About:        "tail latency",
					Claim:        "Raft commits in 1 RTT",
					URL:          "https://raft.github.io/raft.pdf",
					Title:        "Raft Paper",
					Counter:      "Wide-area Raft requires 2 RTTs with leader lease",
					CounterURL:   "https://example.org/wan-raft",
					CounterTitle: "WAN Raft Study",
				},
			},
			Wikilinks: []string{"Replication", "[[Fault Tolerance]]"},
			Version:   3,
			UpdatedAt: now,
			UpdatedBy: "deterministic",
		},
		mission: topicagent.Mission{
			ID:           tid(83),
			OwnerID:      testUser.ID,
			LabID:        topicID,
			IntentPreset: topicagent.IntentContrarian,
			CustomIntent: "Focus on split-brain failure modes",
			Instruction:  "Stress-test tail latency claims",
			Status:       topicagent.MissionRunning,
			Steps:        []topicagent.MissionStep{{Name: "plan", Status: topicagent.StepDone, Detail: "Selected counter_evidence", At: now}},
			StartedAt:    now,
		},
		missions: []topicagent.Mission{
			{ID: tid(83), OwnerID: testUser.ID, LabID: topicID, Status: topicagent.MissionDone, Summary: "Living Encyclopedia v3 updated", Steps: []topicagent.MissionStep{}, StartedAt: now},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{Labs: labSvc, TopicAgent: taSvc}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// 1. topic_entry read returns frontier shelf, active conflicts, and [[wikilinks]].
	res, text := call(t, session, "topic_entry", map[string]any{"topic": topicID}, false)
	if res.IsError {
		t.Fatalf("topic_entry read error: %s", text)
	}
	for _, want := range []string{
		"# Living Encyclopedia: Distributed Consensus",
		"version v3",
		"Deterministic synthesis of consensus protocols.",
		"## Frontier Shelf",
		"[Byzantine HotStuff-2](<https://eprint.iacr.org/2023/397>) (2025, 42 citations, BFT, unread)",
		"## Active Conflicts",
		"[tail latency] Raft commits in 1 RTT **vs** Wide-area Raft requires 2 RTTs with leader lease",
		"## Related Topics",
		"[[Replication]], [[Fault Tolerance]]",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("topic_entry missing %q:\n%s", want, text)
		}
	}
	if labSvc.owner != testUser.ID || taSvc.owner != testUser.ID || taSvc.lab != topicID {
		t.Errorf("ownership mismatch: labOwner=%q taOwner=%q taLab=%q", labSvc.owner, taSvc.owner, taSvc.lab)
	}

	// 2. topic_entry refresh with use_llm=true.
	res, text = call(t, session, "topic_entry", map[string]any{"topic": topicID, "refresh": true, "use_llm": true}, false)
	if res.IsError || !taSvc.useLLM {
		t.Errorf("topic_entry refresh failed: isError=%v useLLM=%v text=%s", res.IsError, taSvc.useLLM, text)
	}

	// 3. topic_agent_dispatch launches mission with instruction, action, and intent overrides.
	res, text = call(t, session, "topic_agent_dispatch", map[string]any{
		"topic":         topicID,
		"instruction":   "Stress-test tail latency claims",
		"action":        "counter_evidence",
		"intent_preset": "contrarian",
		"custom_intent": "Focus on split-brain failure modes",
	}, false)
	if res.IsError {
		t.Fatalf("topic_agent_dispatch error: %s", text)
	}
	var dispatchOut topicAgentDispatchOutput
	if err := json.Unmarshal([]byte(text), &dispatchOut); err != nil {
		t.Fatalf("unmarshal dispatch output: %v (%s)", err, text)
	}
	if dispatchOut.Mission == nil || dispatchOut.Mission.ID != tid(83) || taSvc.dispatchReq.Action != "counter_evidence" || taSvc.dispatchReq.IntentPreset != "contrarian" {
		t.Errorf("unexpected dispatch result: out=%+v req=%+v", dispatchOut, taSvc.dispatchReq)
	}

	// 4. topic_agent_dispatch with list_missions=true lists recent missions.
	res, text = call(t, session, "topic_agent_dispatch", map[string]any{
		"topic":         topicID,
		"list_missions": true,
		"limit":         5,
	}, false)
	if res.IsError {
		t.Fatalf("topic_agent_dispatch list_missions error: %s", text)
	}
	var listOut topicAgentDispatchOutput
	if err := json.Unmarshal([]byte(text), &listOut); err != nil {
		t.Fatalf("unmarshal list_missions output: %v (%s)", err, text)
	}
	if len(listOut.Missions) != 1 || taSvc.limit != 5 {
		t.Errorf("unexpected missions list: len=%d limit=%d", len(listOut.Missions), taSvc.limit)
	}

	// 5. Concurrent mission conflict error surfaces cleanly.
	taSvc.err = topicagent.ErrMissionRunning
	res, text = call(t, session, "topic_agent_dispatch", map[string]any{"topic": topicID, "instruction": "curate"}, false)
	if !res.IsError || text != topicagent.ErrMissionRunning.Error() {
		t.Errorf("mission running error: isError=%v text=%q", res.IsError, text)
	}
	taSvc.err = nil

	// 6. Ownership check blocks access to another user's topic.
	labSvc.err = labs.ErrNotFound
	res, text = call(t, session, "topic_entry", map[string]any{"topic": topicID}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("unowned topic_entry: isError=%v text=%q", res.IsError, text)
	}
	res, text = call(t, session, "topic_agent_dispatch", map[string]any{"topic": topicID, "instruction": "curate"}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("unowned topic_agent_dispatch: isError=%v text=%q", res.IsError, text)
	}
	labSvc.err = nil

	// 7. Malformed topic ID rejected.
	res, text = call(t, session, "topic_entry", map[string]any{"topic": "bad-uuid"}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("malformed topic_entry: isError=%v text=%q", res.IsError, text)
	}

	// 8. Nil topic agent service.
	sessionNil, _, err := connect(t, mcpServer(t, Services{Labs: labSvc}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text = call(t, sessionNil, "topic_entry", map[string]any{"topic": topicID}, false)
	if !res.IsError || !strings.Contains(text, "topic agents are not available") {
		t.Errorf("nil topic_entry: isError=%v text=%q", res.IsError, text)
	}
}

func TestMCPListBriefings(t *testing.T) {
	topicID := tid(85)
	now := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)

	labSvc := &fakeLabs{}
	taSvc := &fakeTopicAgent{
		briefings: []topicagent.Briefing{
			{
				ID:        tid(86),
				OwnerID:   testUser.ID,
				LabID:     topicID,
				Kind:      topicagent.BriefingConflictFound,
				Severity:  topicagent.SeverityHigh,
				Title:     "Contested claims in Consensus (2)",
				Body:      "Two conflicting pairs detected.",
				Status:    topicagent.BriefingUnread,
				CreatedAt: now,
			},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{Labs: labSvc, TopicAgent: taSvc}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Scan + filter by status and topic.
	res, text := call(t, session, "list_briefings", map[string]any{
		"scan":   true,
		"status": "unread",
		"topic":  topicID,
		"limit":  10,
	}, false)
	if res.IsError {
		t.Fatalf("list_briefings error: %s", text)
	}
	var out listBriefingsOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("unmarshal list_briefings: %v (%s)", err, text)
	}
	if out.Scanned != 1 || len(out.Briefings) != 1 || taSvc.owner != testUser.ID || taSvc.filter.Status != "unread" || taSvc.filter.LabID != topicID || taSvc.filter.Limit != 10 {
		t.Errorf("unexpected briefings output: out=%+v filter=%+v owner=%q", out, taSvc.filter, taSvc.owner)
	}

	// 2. Ownership check on topic filter.
	labSvc.err = labs.ErrNotFound
	res, text = call(t, session, "list_briefings", map[string]any{"topic": topicID}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("unowned topic filter: isError=%v text=%q", res.IsError, text)
	}
	labSvc.err = nil

	// 3. Invalid status rejected.
	res, text = call(t, session, "list_briefings", map[string]any{"status": "archived"}, false)
	if !res.IsError || !strings.Contains(text, "unread, read, or dismissed") {
		t.Errorf("invalid status: isError=%v text=%q", res.IsError, text)
	}

	// 4. Nil topic agent service.
	sessionNil, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text = call(t, sessionNil, "list_briefings", map[string]any{}, false)
	if !res.IsError || !strings.Contains(text, "topic agents are not available") {
		t.Errorf("nil list_briefings: isError=%v text=%q", res.IsError, text)
	}
}

func TestMCPAtlasGraphAndOwnership(t *testing.T) {
	topicA := tid(91)
	topicB := tid(92)
	unownedTopic := tid(99)
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)

	atlasSvc := &fakeAtlasService{
		owner: testUser.ID,
		snap: atlas.AtlasSnapshot{
			Topics: []atlas.TopicRecord{
				{ID: topicA, Name: "AI Systems", Intent: "Scaling models", UpdatedAt: now},
				{ID: topicB, Name: "Biology", Intent: "Protein design", UpdatedAt: now},
			},
			Sources: []atlas.SourceRecord{
				{URL: "https://arxiv.org/abs/2501.00001", Title: "Scaling Transformers", Year: 2025, TopicIDs: []string{topicA}},
				{URL: "https://nature.com/articles/bridge-2026", Title: "Foundation Models in Biology", Year: 2026, CitationCount: 18, TopicIDs: []string{topicA, topicB}},
				{URL: "https://cell.com/protein-2025", Title: "Protein Folding Limits", Year: 2025, TopicIDs: []string{topicB}},
			},
			Facts: []atlas.FactRecord{
				{ID: tid(93), URL: "https://arxiv.org/abs/2501.00001", Claim: "Larger models always improve protein design", About: "scaling"},
				{ID: tid(94), URL: "https://cell.com/protein-2025", Claim: "Domain priors outperform raw scale on sparse protein assays", About: "scaling"},
			},
			FactLinks: []atlas.FactLinkRecord{
				{A: tid(93), B: tid(94), Relation: atlas.RelationContradict},
			},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{Atlas: atlasSvc}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Whole-brain atlas summary renders topic hubs, bridges, bridge sources, cross-topic contradictions, and timeline frontier.
	res, text := call(t, session, "atlas_graph", map[string]any{}, false)
	if res.IsError {
		t.Fatalf("atlas_graph error: %s", text)
	}
	for _, want := range []string{
		"# Global Knowledge Atlas",
		"Topics: 2 | Sources: 3 | Claims: 2 | Bridge sources: 1",
		"Contradictions: 1 (1 cross-topic)",
		"## Topic Hubs",
		"**AI Systems**",
		"**Biology**",
		"## Topic Bridges",
		"AI Systems <-> Biology",
		"## Bridge Sources",
		"[Foundation Models in Biology](<https://nature.com/articles/bridge-2026>)",
		"## Cross-Topic Contradictions",
		"[cross-topic]",
		"Larger models always improve protein design",
		"## Timeline Frontier",
		"frontier",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("atlas_graph missing %q:\n%s", want, text)
		}
	}

	// 2. Tri-state filter: include topicA, exclude topicB removes bridge source and reports excluded_overlap_sources=1.
	res, text = call(t, session, "atlas_graph", map[string]any{
		"include": []string{topicA},
		"exclude": []string{topicB},
		"match":   "any",
	}, false)
	if res.IsError {
		t.Fatalf("atlas_graph filtered error: %s", text)
	}
	for _, want := range []string{
		"excluded_overlap_sources=1",
		"Topics: 1 | Sources: 1",
		"**AI Systems**",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("atlas_graph filtered missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Foundation Models in Biology") {
		t.Errorf("excluded bridge source should not appear:\n%s", text)
	}

	// 3. Ownership check: unowned topic ID in include or exclude fails with labs.ErrNotFound.
	res, text = call(t, session, "atlas_graph", map[string]any{"include": []string{unownedTopic}}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("unowned include atlas_graph: isError=%v text=%q", res.IsError, text)
	}
	res, text = call(t, session, "atlas_graph", map[string]any{"exclude": []string{unownedTopic}}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("unowned exclude atlas_graph: isError=%v text=%q", res.IsError, text)
	}

	// 4. Invalid UUID and invalid match rejected.
	res, text = call(t, session, "atlas_graph", map[string]any{"include": []string{"bad-id"}}, false)
	if !res.IsError || !strings.Contains(text, "invalid topic id") {
		t.Errorf("invalid uuid atlas_graph: isError=%v text=%q", res.IsError, text)
	}
	res, text = call(t, session, "atlas_graph", map[string]any{"match": "xor"}, false)
	if !res.IsError || !strings.Contains(text, "match must be") {
		t.Errorf("invalid match atlas_graph: isError=%v text=%q", res.IsError, text)
	}

	// 5. Nil atlas service.
	sessionNil, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text = call(t, sessionNil, "atlas_graph", map[string]any{}, false)
	if !res.IsError || !strings.Contains(text, "atlas is not available") {
		t.Errorf("nil atlas_graph: isError=%v text=%q", res.IsError, text)
	}
}
