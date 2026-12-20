package searchapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/bookmarks"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

var _ BookmarkService = (*bookmarks.Service)(nil)

type fakeBookmarkService struct {
	items          []bookmarks.Bookmark
	collections    []string
	saved          bookmarks.Bookmark
	err            error
	collectionsErr error
	deleteErr      error

	lastOwner      string
	lastKind       string
	lastCollection string
	lastReq        bookmarks.SaveRequest
	lastDeleteID   uuid.UUID
}

func (f *fakeBookmarkService) List(_ context.Context, ownerID, kind, collection string) ([]bookmarks.Bookmark, error) {
	f.lastOwner = ownerID
	f.lastKind = kind
	f.lastCollection = collection
	if f.err != nil {
		return nil, f.err
	}
	return f.items, nil
}

func (f *fakeBookmarkService) Save(_ context.Context, ownerID string, req bookmarks.SaveRequest) (bookmarks.Bookmark, error) {
	f.lastOwner = ownerID
	f.lastReq = req
	if f.err != nil {
		return bookmarks.Bookmark{}, f.err
	}
	return f.saved, nil
}

func (f *fakeBookmarkService) Delete(_ context.Context, ownerID string, id uuid.UUID) error {
	f.lastOwner = ownerID
	f.lastDeleteID = id
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.err
}

func (f *fakeBookmarkService) Collections(_ context.Context, ownerID string) ([]string, error) {
	f.lastOwner = ownerID
	if f.collectionsErr != nil {
		return nil, f.collectionsErr
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.collections, nil
}

func newBookmarksTestMux(h *bookmarksHandler) http.Handler {
	mux := http.NewServeMux()
	signIn := &authHandler{logger: zap.NewNop().Sugar(), auth: &fakeAuth{}}
	mux.Handle("GET /api/bookmarks", signIn.api(h.list))
	mux.Handle("POST /api/bookmarks", signIn.api(h.save))
	mux.Handle("DELETE /api/bookmarks/{id}", signIn.api(h.remove))
	return mux
}

func TestBookmarksAuthAndServiceUnavailable(t *testing.T) {
	id := uuid.MustParse(tid(71))
	mux := newBookmarksTestMux(&bookmarksHandler{service: &fakeBookmarkService{}})

	// Unauthenticated via middleware -> 401.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/bookmarks"},
		{http.MethodPost, "/api/bookmarks"},
		{http.MethodDelete, "/api/bookmarks/" + id.String()},
	} {
		rec := do(mux, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauth status = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// Direct call without user in context -> 401 (strict owner check inside handler).
	h := &bookmarksHandler{service: &fakeBookmarkService{}}
	rec := httptest.NewRecorder()
	h.list(rec, httptest.NewRequest(http.MethodGet, "/api/bookmarks", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("direct list without user status = %d, want 401", rec.Code)
	}

	// Nil service -> 503.
	nilMux := newBookmarksTestMux(&bookmarksHandler{})
	rec = do(nilMux, signedIn(httptest.NewRequest(http.MethodGet, "/api/bookmarks", nil)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil service status = %d, want 503", rec.Code)
	}
}

func TestBookmarksListSaveAndDelete(t *testing.T) {
	id1 := uuid.MustParse(tid(72))
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

	svc := &fakeBookmarkService{
		items: []bookmarks.Bookmark{
			{
				ID:         id1,
				OwnerID:    testUser.ID,
				Kind:       bookmarks.KindSource,
				TargetID:   "https://example.com/article",
				Title:      "Electrolyte Conductivity",
				URL:        "https://example.com/article",
				Note:       "Table 2",
				Collection: "reading-list",
				CreatedAt:  now,
			},
		},
		collections: []string{"reading-list", "thesis"},
		saved: bookmarks.Bookmark{
			ID:         id1,
			OwnerID:    testUser.ID,
			Kind:       bookmarks.KindSource,
			TargetID:   "https://example.com/article",
			Title:      "Electrolyte Conductivity",
			URL:        "https://example.com/article",
			Note:       "Table 2",
			Collection: "reading-list",
			CreatedAt:  now,
		},
	}

	mux := newBookmarksTestMux(&bookmarksHandler{service: svc})

	// GET /api/bookmarks?kind=source&collection=reading-list
	rec := do(mux, signedIn(httptest.NewRequest(http.MethodGet, "/api/bookmarks?kind=source&collection=reading-list", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET bookmarks status = %d: %s", rec.Code, rec.Body)
	}
	var listResp struct {
		Bookmarks   []bookmarks.Bookmark `json:"bookmarks"`
		Collections []string             `json:"collections"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Bookmarks) != 1 || listResp.Bookmarks[0].ID != id1 {
		t.Fatalf("unexpected bookmarks: %+v", listResp.Bookmarks)
	}
	if !slices.Equal(listResp.Collections, []string{"reading-list", "thesis"}) {
		t.Fatalf("unexpected collections: %v", listResp.Collections)
	}
	if svc.lastOwner != testUser.ID || svc.lastKind != "source" || svc.lastCollection != "reading-list" {
		t.Fatalf("forwarded owner=%q kind=%q collection=%q", svc.lastOwner, svc.lastKind, svc.lastCollection)
	}

	// POST /api/bookmarks
	body := `{"kind":"source","target_id":"https://example.com/article","title":"Electrolyte Conductivity","url":"https://example.com/article","note":"Table 2","collection":"Reading List"}`
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/bookmarks", strings.NewReader(body))))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST bookmarks status = %d: %s", rec.Code, rec.Body)
	}
	var saved bookmarks.Bookmark
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.ID != id1 || saved.Collection != "reading-list" || svc.lastReq.TargetID != "https://example.com/article" {
		t.Fatalf("unexpected save response=%+v req=%+v", saved, svc.lastReq)
	}

	// DELETE /api/bookmarks/{id}
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/bookmarks/"+id1.String(), nil)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE bookmark status = %d: %s", rec.Code, rec.Body)
	}
	if svc.lastDeleteID != id1 || svc.lastOwner != testUser.ID {
		t.Fatalf("delete forwarded id=%v owner=%q", svc.lastDeleteID, svc.lastOwner)
	}

	// Malformed ID -> 404.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/bookmarks/not-a-uuid", nil)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bad id delete status = %d, want 404", rec.Code)
	}

	// Unowned or missing bookmark -> 404.
	svc.deleteErr = bookmarks.ErrNotFound
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/bookmarks/"+id1.String(), nil)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("not found delete status = %d, want 404", rec.Code)
	}

	// Bad JSON body -> 400.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/bookmarks", strings.NewReader(`{invalid`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json status = %d, want 400", rec.Code)
	}

	// Service ErrInvalid -> 400.
	svc.err = bookmarks.ErrInvalid
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/bookmarks", strings.NewReader(`{"kind":"bogus","target_id":"1"}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid save status = %d, want 400", rec.Code)
	}
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodGet, "/api/bookmarks?kind=bogus", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid list kind status = %d, want 400", rec.Code)
	}
}

func TestBookmarksOwnerIsolationDirectContext(t *testing.T) {
	// Verify two different authenticated users are passed distinct ownerIDs.
	svc := &fakeBookmarkService{
		items:       []bookmarks.Bookmark{},
		collections: []string{},
	}
	h := &bookmarksHandler{service: svc}

	reqA := httptest.NewRequest(http.MethodGet, "/api/bookmarks", nil)
	reqA = reqA.WithContext(auth.WithUser(reqA.Context(), auth.User{ID: "owner-a", Username: "alice"}))
	recA := httptest.NewRecorder()
	h.list(recA, reqA)
	if recA.Code != http.StatusOK || svc.lastOwner != "owner-a" {
		t.Fatalf("owner-a list status=%d owner=%q", recA.Code, svc.lastOwner)
	}

	reqB := httptest.NewRequest(http.MethodGet, "/api/bookmarks", nil)
	reqB = reqB.WithContext(auth.WithUser(reqB.Context(), auth.User{ID: "owner-b", Username: "bob"}))
	recB := httptest.NewRecorder()
	h.list(recB, reqB)
	if recB.Code != http.StatusOK || svc.lastOwner != "owner-b" {
		t.Fatalf("owner-b list status=%d owner=%q", recB.Code, svc.lastOwner)
	}
}
