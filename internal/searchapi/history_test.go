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
	"web-crawler/internal/history"
	"web-crawler/internal/weblookup"
)

type memHistoryStore struct {
	mu      sync.Mutex
	next    int
	now     time.Time
	entries []history.Detail
	failAdd error
}

func newMemHistoryStore() *memHistoryStore {
	return &memHistoryStore{now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
}

func (m *memHistoryStore) Add(_ context.Context, d history.Detail) (history.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.failAdd != nil {
		return history.Entry{}, m.failAdd
	}

	m.next++
	m.now = m.now.Add(time.Second)
	d.ID = tid(500 + m.next)
	d.CreatedAt = m.now
	d.LabIDs = slices.Clone(d.LabIDs)
	d.Result = slices.Clone(d.Result)
	m.entries = append(m.entries, d)

	return d.Entry, nil
}

func (m *memHistoryStore) UpdateResult(_ context.Context, ownerID, id string, result json.RawMessage, abstain bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i := range m.entries {
		if m.entries[i].OwnerID == ownerID && m.entries[i].ID == id {
			m.entries[i].Result = slices.Clone(result)
			m.entries[i].Abstain = abstain
			return nil
		}
	}

	return history.ErrNotFound
}

func (m *memHistoryStore) List(_ context.Context, ownerID string, filter history.Filter) ([]history.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	q := strings.ToLower(filter.Query)
	out := make([]history.Entry, 0)

	for i := len(m.entries) - 1; i >= 0; i-- {
		d := m.entries[i]
		if d.OwnerID != ownerID {
			continue
		}
		if filter.Kind != "" && d.Kind != filter.Kind {
			continue
		}
		if filter.LabID != "" && !slices.Contains(d.LabIDs, filter.LabID) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(d.Query), q) && !strings.Contains(strings.ToLower(d.AnswerPreview), q) {
			continue
		}

		out = append(out, d.Entry)
		if len(out) >= filter.Limit {
			break
		}
	}

	return out, nil
}

func (m *memHistoryStore) Get(_ context.Context, ownerID, id string) (history.Detail, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, d := range m.entries {
		if d.OwnerID == ownerID && d.ID == id {
			return d, nil
		}
	}

	return history.Detail{}, history.ErrNotFound
}

func (m *memHistoryStore) Delete(_ context.Context, ownerID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, d := range m.entries {
		if d.OwnerID == ownerID && d.ID == id {
			m.entries = append(m.entries[:i], m.entries[i+1:]...)
			return nil
		}
	}

	return history.ErrNotFound
}

func (m *memHistoryStore) Clear(_ context.Context, ownerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	kept := m.entries[:0]
	for _, d := range m.entries {
		if d.OwnerID != ownerID {
			kept = append(kept, d)
		}
	}
	m.entries = kept

	return nil
}

type multiUserAuth struct {
	fakeAuth
	users map[string]auth.User
}

func (a *multiUserAuth) AuthenticateToken(_ context.Context, token string) (auth.User, error) {
	if u, ok := a.users[token]; ok {
		return u, nil
	}
	return auth.User{}, auth.ErrUnauthenticated
}

type fakeWebLookupForHistory struct {
	pages []string
}

func (f *fakeWebLookupForHistory) Look(_ context.Context, _, _ string, _ weblookup.Events) ([]string, error) {
	return f.pages, nil
}

func TestHistoryEndpointsAndOwnership(t *testing.T) {
	store := newMemHistoryStore()
	svc := history.NewService(store)

	userA := auth.User{ID: tid(1), Username: "alice"}
	userB := auth.User{ID: tid(2), Username: "bob"}
	authSvc := &multiUserAuth{users: map[string]auth.User{"tok-a": userA, "tok-b": userB}}

	handler := newTestHandler(Services{Auth: authSvc, History: svc}, testConfig())

	reqAs := func(tok, method, target string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		return do(handler, r)
	}

	lab1 := tid(10)
	eA1, err := svc.Add(context.Background(), history.Detail{
		Entry: history.Entry{
			OwnerID: userA.ID, Kind: history.KindAnswer, Query: "go channels",
			LabIDs: []string{lab1}, AnswerPreview: "Use buffered channels", SourcesCount: 2, CitedCount: 1,
		},
		Result: json.RawMessage(`{"answer":"Use buffered channels [1]."}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	eA2, err := svc.Add(context.Background(), history.Detail{
		Entry:  history.Entry{OwnerID: userA.ID, Kind: history.KindSearch, Query: "postgres vacuum", SourcesCount: 4},
		Result: json.RawMessage(`{"query":"postgres vacuum","results":[]}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	eB, err := svc.Add(context.Background(), history.Detail{
		Entry:  history.Entry{OwnerID: userB.ID, Kind: history.KindAnswer, Query: "secret query"},
		Result: json.RawMessage(`{"answer":"private"}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// List all for userA
	rec := reqAs("tok-a", http.MethodGet, "/api/history")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", rec.Code, rec.Body)
	}
	var listResp struct {
		Entries []history.Entry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil || len(listResp.Entries) != 2 {
		t.Fatalf("list entries = %+v, err = %v", listResp.Entries, err)
	}

	// Filter by kind, lab, q, limit
	rec = reqAs("tok-a", http.MethodGet, "/api/history?kind=answer&lab="+lab1+"&q=buffered&limit=5")
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered list status %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil || len(listResp.Entries) != 1 || listResp.Entries[0].ID != eA1.ID {
		t.Fatalf("filtered entries = %+v, err = %v", listResp.Entries, err)
	}

	// Invalid query params
	if rec := reqAs("tok-a", http.MethodGet, "/api/history?kind=invalid"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad kind status = %d, want 400", rec.Code)
	}
	if rec := reqAs("tok-a", http.MethodGet, "/api/history?limit=0"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad limit status = %d, want 400", rec.Code)
	}
	if rec := reqAs("tok-a", http.MethodGet, "/api/history?lab=not-a-uuid"); rec.Code != http.StatusOK {
		t.Errorf("bad lab status = %d, want 200 empty", rec.Code)
	}

	// Get detail for own vs other user vs bad UUID
	rec = reqAs("tok-a", http.MethodGet, "/api/history/"+eA1.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("get own status %d: %s", rec.Code, rec.Body)
	}
	var detail history.Detail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil || detail.ID != eA1.ID || !strings.Contains(string(detail.Result), "buffered channels") {
		t.Fatalf("detail = %+v, err = %v", detail, err)
	}

	if rec := reqAs("tok-a", http.MethodGet, "/api/history/"+eB.ID); rec.Code != http.StatusNotFound {
		t.Errorf("get other user status = %d, want 404", rec.Code)
	}
	if rec := reqAs("tok-a", http.MethodGet, "/api/history/not-a-uuid"); rec.Code != http.StatusNotFound {
		t.Errorf("get bad id status = %d, want 404", rec.Code)
	}

	// Delete other user -> 404; delete own -> 204; repeat -> 404
	if rec := reqAs("tok-a", http.MethodDelete, "/api/history/"+eB.ID); rec.Code != http.StatusNotFound {
		t.Errorf("delete other status = %d, want 404", rec.Code)
	}
	if rec := reqAs("tok-a", http.MethodDelete, "/api/history/"+eA2.ID); rec.Code != http.StatusNoContent {
		t.Errorf("delete own status = %d, want 204", rec.Code)
	}
	if rec := reqAs("tok-a", http.MethodDelete, "/api/history/"+eA2.ID); rec.Code != http.StatusNotFound {
		t.Errorf("delete missing status = %d, want 404", rec.Code)
	}

	// Clear userA leaves userB intact
	if rec := reqAs("tok-a", http.MethodDelete, "/api/history"); rec.Code != http.StatusNoContent {
		t.Errorf("clear status = %d, want 204", rec.Code)
	}
	rec = reqAs("tok-a", http.MethodGet, "/api/history")
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil || len(listResp.Entries) != 0 {
		t.Errorf("after clear userA = %+v", listResp.Entries)
	}
	rec = reqAs("tok-b", http.MethodGet, "/api/history")
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil || len(listResp.Entries) != 1 || listResp.Entries[0].ID != eB.ID {
		t.Errorf("after clear userB = %+v", listResp.Entries)
	}
}

type historyFakeAnswerer struct {
	fakeAnswerer
	text string
}

func (f *historyFakeAnswerer) Answer(ctx context.Context, req answer.Request, events answer.Events) (answer.Result, error) {
	res, err := f.fakeAnswerer.Answer(ctx, req, events)
	if err != nil {
		return res, err
	}
	if f.text != "" {
		res.Answer = f.text
	}
	return res, nil
}

func TestAutomaticHistoryRecording(t *testing.T) {
	store := newMemHistoryStore()
	svc := history.NewService(store)

	abstain := &answer.Abstain{
		Recommend:     true,
		Weak:          true,
		VerifiedShare: 0.2,
		TermCoverage:  0.15,
		Reasons:       []string{"weak_retrieval", "low_verification"},
	}
	answerer := &historyFakeAnswerer{
		fakeAnswerer: fakeAnswerer{verifying: true, abstain: abstain},
		text:         "Use buffered channels safely in Go [1].",
	}
	handler := newTestHandler(Services{
		Searcher:  &fakeSearcher{},
		Answerer:  answerer,
		WebLookup: &fakeWebLookupForHistory{pages: []string{"https://go.dev/"}},
		History:   svc,
	}, testConfig())

	// 1. GET /answer
	rec := do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/answer?q=json+answer&host=go.dev&mode=bm25", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("/answer status %d: %s", rec.Code, rec.Body)
	}

	// 2. GET /answer/stream (with verification & abstain update)
	rec = do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/answer/stream?q=stream+answer", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("/answer/stream status %d: %s", rec.Code, rec.Body)
	}
	streamBody := rec.Body.String()
	if !strings.Contains(streamBody, `"history_id":"`) {
		t.Errorf("done SSE event missing history_id:\n%s", streamBody)
	}

	// 3. GET /answer/web/stream
	rec = do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/answer/web/stream?q=web+answer&verify=0", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("/answer/web/stream status %d: %s", rec.Code, rec.Body)
	}

	// 4. GET /search
	rec = do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/search?q=raw+search&mode=dense&host=example.com", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("/search status %d: %s", rec.Code, rec.Body)
	}

	entries, err := svc.List(context.Background(), testUser.ID, history.Filter{Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("recorded %d entries, want 4: %+v", len(entries), entries)
	}

	// Reverse chronological: [0]=search, [1]=web, [2]=stream, [3]=json
	if entries[0].Kind != history.KindSearch || entries[0].Query != "raw search" || entries[0].SourcesCount != 1 {
		t.Errorf("search entry = %+v", entries[0])
	}
	searchDetail, err := svc.Get(context.Background(), testUser.ID, entries[0].ID)
	if err != nil || !strings.Contains(string(searchDetail.Result), `"https://example.com/"`) {
		t.Errorf("search detail = %+v, err = %v", searchDetail, err)
	}

	if entries[1].Kind != history.KindWeb || entries[1].Query != "web answer" {
		t.Errorf("web entry = %+v", entries[1])
	}
	webDetail, err := svc.Get(context.Background(), testUser.ID, entries[1].ID)
	if err != nil || !strings.Contains(string(webDetail.Result), `"web":true`) {
		t.Errorf("web detail = %+v, err = %v", webDetail, err)
	}

	if entries[2].Kind != history.KindAnswer || entries[2].Query != "stream answer" || !entries[2].Abstain {
		t.Errorf("stream entry = %+v (want abstain=true after Verify)", entries[2])
	}
	streamDetail, err := svc.Get(context.Background(), testUser.ID, entries[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	var snap verifiedAnswer
	if err := json.Unmarshal(streamDetail.Result, &snap); err != nil {
		t.Fatalf("unmarshal stream snapshot: %v", err)
	}
	if snap.Verification == nil || len(snap.Verification.Claims) != 1 || snap.Verification.Abstain == nil || !snap.Verification.Abstain.Recommend {
		t.Errorf("stream snapshot verification = %+v", snap.Verification)
	}
	if !strings.Contains(snap.HTML, `class="mark supported"`) {
		t.Errorf("stream snapshot HTML missing verified claim mark: %s", snap.HTML)
	}

	if entries[3].Kind != history.KindAnswer || entries[3].Query != "json answer" || entries[3].Host != "go.dev" || entries[3].Mode != "bm25" || !entries[3].Abstain {
		t.Errorf("json entry = %+v", entries[3])
	}
}

func TestHistoryWriteFailureNeverFailsRequests(t *testing.T) {
	store := newMemHistoryStore()
	store.failAdd = errors.New("db offline")
	svc := history.NewService(store)

	handler := newTestHandler(Services{
		Searcher: &fakeSearcher{},
		Answerer: &fakeAnswerer{},
		History:  svc,
	}, testConfig())

	if rec := do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/search?q=test", nil))); rec.Code != http.StatusOK {
		t.Errorf("/search failed when history failed: %d %s", rec.Code, rec.Body)
	}
	if rec := do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/answer?q=test", nil))); rec.Code != http.StatusOK {
		t.Errorf("/answer failed when history failed: %d %s", rec.Code, rec.Body)
	}
	if rec := do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/answer/stream?q=test", nil))); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: done") {
		t.Errorf("/answer/stream failed when history failed: %d %s", rec.Code, rec.Body)
	}
}
