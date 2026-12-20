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
	"web-crawler/internal/atlas"
	"web-crawler/internal/auth"
	"web-crawler/internal/bookmarks"
	"web-crawler/internal/brain"
	"web-crawler/internal/diagnostics"
	"web-crawler/internal/interop"
	"web-crawler/internal/labs"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/threads"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

type fakeZoteroFetcher struct {
	items   []interop.ZoteroItem
	err     error
	lastReq interop.ZoteroSyncRequest
	calls   int
}

func (f *fakeZoteroFetcher) FetchItems(_ context.Context, req interop.ZoteroSyncRequest) ([]interop.ZoteroItem, error) {
	f.calls++
	f.lastReq = req
	if f.err != nil {
		return nil, f.err
	}
	return f.items, nil
}

func TestNewHandlerWiresAllWave2Routes(t *testing.T) {
	bookmarkID := uuid.MustParse(tid(91))
	topicID := uuid.MustParse(tid(92))
	peerTopicID := uuid.MustParse(tid(93))
	threadID := uuid.MustParse(tid(94))
	turnID := uuid.MustParse(tid(95))
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)

	bmSvc := &fakeBookmarkService{
		items: []bookmarks.Bookmark{{
			ID:         bookmarkID,
			OwnerID:    testUser.ID,
			Kind:       bookmarks.KindSource,
			TargetID:   "https://example.org/paper",
			Title:      "Solid-State Electrolytes",
			URL:        "https://example.org/paper",
			Collection: "reading-list",
			CreatedAt:  now,
		}},
		collections: []string{"reading-list"},
		saved: bookmarks.Bookmark{
			ID:         bookmarkID,
			OwnerID:    testUser.ID,
			Kind:       bookmarks.KindSource,
			TargetID:   "https://example.org/paper",
			Title:      "Solid-State Electrolytes",
			URL:        "https://example.org/paper",
			Collection: "reading-list",
			CreatedAt:  now,
		},
	}

	brSvc := &fakeBrainService{
		retagTags:  []string{"battery", "solid-state"},
		rejectTags: []string{"battery"},
	}

	atlasSvc := &fakeAtlasService{
		owner: testUser.ID,
		snap: atlas.AtlasSnapshot{
			Topics: []atlas.TopicRecord{
				{ID: topicID.String(), Name: "Solid-State Batteries", Tags: []string{"battery", "electrolyte"}},
				{ID: peerTopicID.String(), Name: "Grid Storage", Tags: []string{"battery"}},
			},
			Sources: []atlas.SourceRecord{
				{URL: "https://example.org/shared", Title: "Shared Battery Review", TopicIDs: []string{topicID.String(), peerTopicID.String()}},
			},
		},
	}

	zotero := &fakeZoteroFetcher{
		items: []interop.ZoteroItem{
			{Title: "Zotero Paper", URL: "https://zotero.example.org/paper-1"},
		},
	}

	labSvc := &fakeLabs{}
	streamTurn := threads.Turn{
		ID:         turnID,
		ThreadID:   threadID,
		Seq:        1,
		Kind:       threads.KindAnswer,
		Question:   "How do solid electrolytes fail?",
		AnswerText: "Dendrite propagation drives shorting [1].",
	}
	threadSvc := &fakeStreamingThreadsService{
		events: []threads.StreamEvent{
			{Type: threads.EventStage, Stage: threads.StageRetrieving},
			{Type: threads.EventToken, Text: "Dendrite propagation"},
			{Type: threads.EventTurn, Turn: &streamTurn},
		},
		streamTurn: streamTurn,
	}
	turns := &fakeThreadTurns{}

	diagSvc := &fakeDiagnostics{
		chain: diagnostics.ProvenanceChain{
			Claim: diagnostics.ProvenanceClaim{
				Claim: "Dendrites pierce ceramic separators",
				About: "dendrites",
			},
		},
	}

	h := newTestHandler(Services{
		Bookmarks:     bmSvc,
		Brain:         brSvc,
		Atlas:         atlasSvc,
		Labs:          labSvc,
		ZoteroFetcher: zotero,
		Threads:       threadSvc,
		Turns:         turns,
		Diagnostics:   diagSvc,
	}, testConfig())

	cases := []struct {
		method     string
		path       string
		body       string
		wantStatus int
		wantIn     string
		wantCT     string
	}{
		{http.MethodGet, "/api/bookmarks?kind=source&collection=reading-list", "", http.StatusOK, `"Solid-State Electrolytes"`, "application/json"},
		{http.MethodPost, "/api/bookmarks", `{"kind":"source","target_id":"https://example.org/paper","title":"Solid-State Electrolytes","collection":"reading-list"}`, http.StatusCreated, `"reading-list"`, "application/json"},
		{http.MethodDelete, "/api/bookmarks/" + bookmarkID.String(), "", http.StatusNoContent, "", ""},
		{http.MethodPost, "/api/brain/topics/" + topicID.String() + "/retag", "", http.StatusOK, `"solid-state"`, "application/json"},
		{http.MethodDelete, "/api/brain/topics/" + topicID.String() + "/tags/solid-state", "", http.StatusOK, `"rejected":"solid-state"`, "application/json"},
		{http.MethodGet, "/api/topics/" + topicID.String() + "/backlinks", "", http.StatusOK, `"Grid Storage"`, "application/json"},
		{http.MethodPost, "/api/capture/sniff", `{"input":"10.48550/arXiv.2501.00001"}`, http.StatusOK, `"doi"`, "application/json"},
		{http.MethodPost, "/api/topics/" + topicID.String() + "/sync/zotero", `{"user_id":"12345","collection_key":"ABCD"}`, http.StatusOK, `"imported":1`, "application/json"},
		{http.MethodPost, "/api/threads/" + threadID.String() + "/turns/stream", `{"question":"How do solid electrolytes fail?"}`, http.StatusOK, "event: turn", "text/event-stream"},
		{http.MethodGet, "/api/brain/provenance?url=https://example.org/shared", "", http.StatusOK, `"Dendrites pierce ceramic separators"`, "application/json"},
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
		if tc.wantCT != "" && !strings.Contains(rec.Header().Get("Content-Type"), tc.wantCT) {
			t.Errorf("%s %s: Content-Type=%q, want %q", tc.method, tc.path, rec.Header().Get("Content-Type"), tc.wantCT)
		}
	}

	if zotero.calls != 1 || zotero.lastReq.UserID != "12345" || zotero.lastReq.CollectionKey != "ABCD" {
		t.Errorf("zotero sync not forwarded cleanly: calls=%d req=%+v", zotero.calls, zotero.lastReq)
	}
	if diagSvc.owner != testUser.ID || diagSvc.query.URL != "https://example.org/shared" {
		t.Errorf("brain provenance not forwarded cleanly: owner=%q query=%+v", diagSvc.owner, diagSvc.query)
	}
	if turns.holds != 1 || turns.releases != 1 {
		t.Errorf("expected 1 turn hold/release for askStream, got %+v", turns)
	}
}

func TestLabCreateAutoTagsBestEffort(t *testing.T) {
	labSvc := &fakeLabs{}
	brSvc := &fakeBrainService{retagTags: []string{"golang", "concurrency"}}
	h := newTestHandler(Services{Labs: labSvc, Brain: brSvc}, testConfig())

	// 1. POST /api/labs invokes RecomputeTopicTags on the newly created topic ID.
	rec := do(h, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs", strings.NewReader(`{"name":"Go Concurrency","topic":"channels"}`))))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/labs status = %d: %s", rec.Code, rec.Body)
	}
	wantTopicID := uuid.MustParse(tid(7))
	if brSvc.lastOwner != testUser.ID || brSvc.lastTopicID != wantTopicID {
		t.Fatalf("expected auto-retag for owner=%s topic=%s, got owner=%s topic=%s", testUser.ID, wantTopicID, brSvc.lastOwner, brSvc.lastTopicID)
	}

	// 2. Best-effort: auto-retag error must not fail topic creation.
	brSvc.retagErr = errors.New("db hiccup")
	brSvc.lastTopicID = uuid.Nil
	rec = do(h, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs", strings.NewReader(`{"name":"Go Runtime","topic":"scheduler"}`))))
	if rec.Code != http.StatusCreated || brSvc.lastTopicID != wantTopicID {
		t.Fatalf("best-effort create status=%d topic=%s: %s", rec.Code, brSvc.lastTopicID, rec.Body)
	}

	// 3. MCP create_lab also triggers auto-retag best-effort.
	brSvc.retagErr = nil
	brSvc.lastTopicID = uuid.Nil
	session, _, err := connect(t, mcpServer(t, Services{Labs: labSvc, Brain: brSvc}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text := call(t, session, "create_lab", map[string]any{"name": "Rust Async", "topic": "tokio runtime"}, false)
	if res.IsError || brSvc.lastTopicID != wantTopicID {
		t.Fatalf("MCP create_lab: isError=%v topic=%s text=%s", res.IsError, brSvc.lastTopicID, text)
	}
}

type autoTagBrainSpy struct {
	mu           sync.Mutex
	canonical    []brain.TagSummary
	pageTags     map[string][]string
	recomputedID uuid.UUID
	recomputed   []string
	retagCalls   int
	retagErr     error
	taggedPages  []string
}

func (b *autoTagBrainSpy) Resolve(context.Context, string, brain.ScopeFilter) (brain.ScopeResolution, error) {
	return brain.ScopeResolution{}, nil
}

func (b *autoTagBrainSpy) ListTags(context.Context, string) ([]brain.TagSummary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.canonical), nil
}

func (b *autoTagBrainSpy) SetPageTags(_ context.Context, _ string, pageURL string, tags []string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pageTags == nil {
		b.pageTags = make(map[string][]string)
	}
	norm := brain.NormalizeTags(tags)
	b.pageTags[pageURL] = norm
	return norm, nil
}

func (b *autoTagBrainSpy) SetTopicTags(_ context.Context, _ string, _ uuid.UUID, tags []string) ([]string, error) {
	return brain.NormalizeTags(tags), nil
}

func (b *autoTagBrainSpy) TagPage(_ context.Context, _ string, _ uuid.UUID, pageURL, _ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.taggedPages = append(b.taggedPages, pageURL)
	return nil
}

func (b *autoTagBrainSpy) RecomputeTopicTags(_ context.Context, _ string, topicID uuid.UUID) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.retagCalls++
	b.recomputedID = topicID
	if b.retagErr != nil {
		return nil, b.retagErr
	}
	return slices.Clone(b.recomputed), nil
}

type stubFetchAnswerer struct {
	res answer.Result
}

func (s *stubFetchAnswerer) Answer(context.Context, answer.Request, answer.Events) (answer.Result, error) {
	return s.res, nil
}
func (s *stubFetchAnswerer) Verify(context.Context, answer.Result, answer.VerifyEvents) (answer.Verification, error) {
	return answer.Verification{}, nil
}
func (s *stubFetchAnswerer) Verifying() bool { return false }
func (s *stubFetchAnswerer) Decompose(context.Context, answer.Request) (answer.DecomposeResult, error) {
	return answer.DecomposeResult{}, nil
}
func (s *stubFetchAnswerer) Compare(context.Context, answer.Request) (answer.CompareResult, error) {
	return answer.CompareResult{}, nil
}

type stubFetchWebLookup struct {
	urls []string
}

func (s *stubFetchWebLookup) Look(context.Context, string, string, weblookup.Events) ([]string, error) {
	return s.urls, nil
}

type stubTopicCreator struct {
	topicID string
}

func (s *stubTopicCreator) Create(_ context.Context, _, name, topic string, _ []labs.SourceRequest, _ []string) (labs.Detail, error) {
	return labs.Detail{Lab: labs.Lab{ID: s.topicID, Name: name, Topic: topic}}, nil
}

func (s *stubTopicCreator) AddSources(_ context.Context, _, labID string, _ []labs.SourceRequest) (labs.Detail, error) {
	return labs.Detail{Lab: labs.Lab{ID: labID}}, nil
}

func TestThreadsAutoTagOnFetchAndPromote(t *testing.T) {
	ctx := context.Background()
	store := newMemThreadsStore()
	br := &autoTagBrainSpy{
		canonical:  []brain.TagSummary{{Tag: "solid-state-battery", TopicCount: 1, PageCount: 3}},
		recomputed: []string{"electrolyte", "solid-state-battery"},
	}
	topicUUID := uuid.MustParse(tid(96))
	svc := threads.NewService(threads.Deps{
		Store: store,
		Brain: br,
		Answer: &stubFetchAnswerer{
			res: answer.Result{
				Answer: "Sulfide electrolytes enable high ionic conductivity [1].",
				Sources: []answer.Source{
					{N: 1, Result: retrieval.Result{
						URL:   "https://battery.example.org/sulfide",
						Title: "Solid-State Battery Sulfide Electrolytes",
					}},
				},
				Cited: []int{1},
				Model: "test-model",
			},
		},
		WebLookup: &stubFetchWebLookup{urls: []string{"https://battery.example.org/sulfide"}},
		Topics:    &stubTopicCreator{topicID: topicUUID.String()},
	})

	th, err := svc.Create(ctx, testUser.ID, threads.CreateRequest{Title: "Solid-State Batteries"})
	if err != nil {
		t.Fatalf("Create thread: %v", err)
	}

	// 1. FetchAndAnswer with empty req.Tags deterministically computes canonical page tags.
	fetched, err := svc.FetchAndAnswer(ctx, testUser.ID, th.ID, threads.FetchRequest{
		Question: "How conductive are sulfide electrolytes in solid-state batteries?",
	})
	if err != nil {
		t.Fatalf("FetchAndAnswer: %v", err)
	}
	gotPageTags := br.pageTags["https://battery.example.org/sulfide"]
	if len(gotPageTags) == 0 || !slices.Contains(gotPageTags, "solid-state-battery") {
		t.Fatalf("expected deterministic page tags reusing canonical solid-state-battery, got %v", gotPageTags)
	}
	if !slices.Equal(fetched.Tags, gotPageTags) {
		t.Fatalf("FetchResult.Tags=%v, want %v", fetched.Tags, gotPageTags)
	}

	// 2. PromoteToTopic links sources first, then calls RecomputeTopicTags best-effort.
	promoted, err := svc.PromoteToTopic(ctx, testUser.ID, th.ID, threads.PromoteRequest{
		Name: "Solid-State Battery Electrolytes",
	})
	if err != nil {
		t.Fatalf("PromoteToTopic: %v", err)
	}
	if br.retagCalls != 1 || br.recomputedID != topicUUID {
		t.Fatalf("expected RecomputeTopicTags(topic=%s) once, got calls=%d id=%s", topicUUID, br.retagCalls, br.recomputedID)
	}
	if len(br.taggedPages) != 1 || br.taggedPages[0] != "https://battery.example.org/sulfide" {
		t.Fatalf("expected source linked before retag, got %v", br.taggedPages)
	}
	if !slices.Equal(promoted.Tags, []string{"electrolyte", "solid-state-battery"}) {
		t.Fatalf("promoted.Tags = %v, want recomputed agent tags", promoted.Tags)
	}
}

type memBookmarkStore struct {
	mu    sync.Mutex
	items []bookmarks.Bookmark
}

func (m *memBookmarkStore) List(_ context.Context, ownerID, kind, collection string) ([]bookmarks.Bookmark, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []bookmarks.Bookmark{}
	for _, b := range m.items {
		if b.OwnerID != ownerID {
			continue
		}
		if kind != "" && b.Kind != kind {
			continue
		}
		if collection != "" && b.Collection != collection {
			continue
		}
		out = append(out, b)
	}
	return out, nil
}

func (m *memBookmarkStore) Save(_ context.Context, item bookmarks.Bookmark) (bookmarks.Bookmark, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.items {
		if m.items[i].OwnerID == item.OwnerID && m.items[i].Kind == item.Kind && m.items[i].TargetID == item.TargetID {
			item.ID = m.items[i].ID
			m.items[i] = item
			return item, nil
		}
	}
	m.items = append(m.items, item)
	return item, nil
}

func (m *memBookmarkStore) Delete(_ context.Context, ownerID string, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, b := range m.items {
		if b.OwnerID == ownerID && b.ID == id {
			m.items = append(m.items[:i], m.items[i+1:]...)
			return nil
		}
	}
	return bookmarks.ErrNotFound
}

func (m *memBookmarkStore) Collections(_ context.Context, ownerID string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, b := range m.items {
		if b.OwnerID == ownerID && b.Collection != "" {
			out = append(out, b.Collection)
		}
	}
	return out, nil
}

func TestMCPBookmarksAndTopicBacklinks(t *testing.T) {
	topicA := uuid.MustParse(tid(97))
	topicB := uuid.MustParse(tid(98))
	bmSvc := bookmarks.NewService(&memBookmarkStore{})

	atlasSvc := &fakeAtlasService{
		owner: testUser.ID,
		snap: atlas.AtlasSnapshot{
			Topics: []atlas.TopicRecord{
				{ID: topicA.String(), Name: "Quantum Error Correction", Tags: []string{"quantum", "surface-code"}},
				{ID: topicB.String(), Name: "Fault-Tolerant Computing", Tags: []string{"quantum"}},
			},
			Sources: []atlas.SourceRecord{
				{URL: "https://arxiv.org/abs/2502.00001", Title: "Surface Codes Review", TopicIDs: []string{topicA.String(), topicB.String()}},
				{URL: "https://arxiv.org/abs/2502.00002", Title: "Logical Qubits", TopicIDs: []string{topicA.String()}},
				{URL: "https://arxiv.org/abs/2502.00003", Title: "Fault Tolerance Bounds", TopicIDs: []string{topicB.String()}},
			},
			Facts: []atlas.FactRecord{
				{ID: "f1", URL: "https://arxiv.org/abs/2502.00002", Claim: "Threshold is ~1%", About: "surface code threshold"},
				{ID: "f2", URL: "https://arxiv.org/abs/2502.00003", Claim: "Threshold improves with decoding", About: "surface code threshold"},
			},
		},
	}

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
	srv := httptest.NewServer(NewHandler(zap.NewNop().Sugar(), Services{
		Auth:      multiAuth,
		Bookmarks: bmSvc,
		Atlas:     atlasSvc,
	}, cfg))
	t.Cleanup(srv.Close)

	aliceSession, _, err := connect(t, srv, testToken)
	if err != nil {
		t.Fatal(err)
	}
	bobSession, _, err := connect(t, srv, otherToken)
	if err != nil {
		t.Fatal(err)
	}

	// 1. save_bookmark saves personal bookmarks and normalizes collection.
	res, text := call(t, aliceSession, "save_bookmark", map[string]any{
		"kind":       "source",
		"target_id":  "https://arxiv.org/abs/2502.00001",
		"title":      "Surface Codes Review",
		"url":        "https://arxiv.org/abs/2502.00001",
		"collection": "Reading List",
		"note":       "Key figure 3",
	}, false)
	if res.IsError {
		t.Fatalf("save_bookmark error: %s", text)
	}
	var saved bookmarkView
	if err := json.Unmarshal([]byte(text), &saved); err != nil {
		t.Fatalf("unmarshal save_bookmark: %v (%s)", err, text)
	}
	if _, err := uuid.Parse(saved.ID); err != nil || saved.Kind != bookmarks.KindSource || saved.Collection != "reading-list" || saved.Note != "Key figure 3" {
		t.Fatalf("unexpected saved bookmark: %+v", saved)
	}

	// Save a topic bookmark in another collection to verify filters.
	res, text = call(t, aliceSession, "save_bookmark", map[string]any{
		"kind":       "topic",
		"target_id":  topicA.String(),
		"title":      "Quantum Error Correction",
		"collection": "thesis",
	}, false)
	if res.IsError {
		t.Fatalf("save_bookmark topic error: %s", text)
	}

	// 2. list_bookmarks filters by kind and collection, and isolates per user.
	res, text = call(t, aliceSession, "list_bookmarks", map[string]any{
		"kind":       "source",
		"collection": "Reading List",
	}, false)
	if res.IsError {
		t.Fatalf("list_bookmarks error: %s", text)
	}
	var listed listBookmarksOutput
	if err := json.Unmarshal([]byte(text), &listed); err != nil {
		t.Fatalf("unmarshal list_bookmarks: %v (%s)", err, text)
	}
	if len(listed.Bookmarks) != 1 || listed.Bookmarks[0].TargetID != "https://arxiv.org/abs/2502.00001" {
		t.Fatalf("unexpected filtered bookmarks: %+v", listed.Bookmarks)
	}
	if !slices.Equal(listed.Collections, []string{"reading-list", "thesis"}) {
		t.Fatalf("unexpected collections: %v", listed.Collections)
	}

	// Bob sees zero of Alice's bookmarks.
	res, bobText := call(t, bobSession, "list_bookmarks", nil, false)
	if res.IsError {
		t.Fatalf("bob list_bookmarks error: %s", bobText)
	}
	var bobListed listBookmarksOutput
	if err := json.Unmarshal([]byte(bobText), &bobListed); err != nil || len(bobListed.Bookmarks) != 0 {
		t.Fatalf("bob should see 0 bookmarks, got %s err=%v", bobText, err)
	}

	// Invalid kind rejected cleanly.
	res, text = call(t, aliceSession, "save_bookmark", map[string]any{"kind": "bogus", "target_id": "x"}, false)
	if !res.IsError || !strings.Contains(text, "kind must be") {
		t.Fatalf("bad kind should fail cleanly: isError=%v text=%s", res.IsError, text)
	}

	// 3. topic_backlinks returns automatic Zettelkasten links with shared_tags, shared_subjects, shared_sources, score.
	res, text = call(t, aliceSession, "topic_backlinks", map[string]any{"topic": topicA.String()}, false)
	if res.IsError {
		t.Fatalf("topic_backlinks error: %s", text)
	}
	var bl topicBacklinksResponse
	if err := json.Unmarshal([]byte(text), &bl); err != nil {
		t.Fatalf("unmarshal topic_backlinks: %v (%s)", err, text)
	}
	if bl.TopicID != topicA.String() || len(bl.Backlinks) != 1 {
		t.Fatalf("unexpected backlinks: %+v", bl)
	}
	peer := bl.Backlinks[0]
	if peer.TopicID != topicB.String() || peer.TopicName != "Fault-Tolerant Computing" ||
		peer.SharedSources != 1 || !slices.Equal(peer.SharedTags, []string{"quantum"}) ||
		!slices.Equal(peer.SharedSubjects, []string{"surface code threshold"}) || peer.Score <= 0 {
		t.Fatalf("unexpected backlink details: %+v", peer)
	}

	// Bob cannot inspect Alice's topic backlinks; malformed UUID also returns ErrNotFound.
	res, text = call(t, bobSession, "topic_backlinks", map[string]any{"topic": topicA.String()}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Fatalf("bob topic_backlinks on alice topic: isError=%v text=%q", res.IsError, text)
	}
	res, text = call(t, aliceSession, "topic_backlinks", map[string]any{"topic": "not-a-uuid"}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Fatalf("malformed topic_backlinks: isError=%v text=%q", res.IsError, text)
	}

	// 4. Unavailable services and internal error redaction.
	unavailSession, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"list_bookmarks", nil},
		{"save_bookmark", map[string]any{"kind": "source", "target_id": "https://example.org"}},
		{"topic_backlinks", map[string]any{"topic": topicA.String()}},
	} {
		res, text = call(t, unavailSession, tc.name, tc.args, false)
		if !res.IsError || !strings.Contains(text, "not available") {
			t.Errorf("%s without service: isError=%v text=%q", tc.name, res.IsError, text)
		}
	}

	errSession, _, err := connect(t, mcpServer(t, Services{
		Bookmarks: &fakeBookmarkService{err: errors.New("pq: secret db detail")},
		Atlas:     &fakeAtlasService{err: errors.New("pq: secret atlas detail")},
	}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text = call(t, errSession, "list_bookmarks", nil, false)
	if !res.IsError || strings.Contains(text, "pq:") {
		t.Errorf("list_bookmarks leaked internal error: %q", text)
	}
	res, text = call(t, errSession, "topic_backlinks", map[string]any{"topic": topicA.String()}, false)
	if !res.IsError || strings.Contains(text, "pq:") {
		t.Errorf("topic_backlinks leaked internal error: %q", text)
	}
}
