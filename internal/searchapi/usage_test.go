package searchapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
)

type stubLLM struct {
	model string
	usage llm.Usage
}

func (s *stubLLM) Model() string { return s.model }

func (s *stubLLM) Stream(_ context.Context, _ llm.Request, _ func(string) error) (llm.Response, error) {
	return llm.Response{Text: "ok", Usage: s.usage}, nil
}

func TestUsageGlobalAndBackgroundToggleEndpoints(t *testing.T) {
	tracker := llm.NewUsageTracker(&stubLLM{
		model: "qwen3:4b",
		usage: llm.Usage{InputTokens: 80, OutputTokens: 15, CachedTokens: 40},
	}, llm.UsageConfig{MaxCallsPerHour: 100, MaxTokensPerDay: 50000})

	labID := tid(11)
	if _, err := tracker.Stream(llm.WithUsageScope(context.Background(), llm.ScopeAnswer, labID), llm.Request{System: "sys"}, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := tracker.Stream(llm.WithUsageScope(llm.WithBackground(context.Background()), llm.ScopeRelate, labID), llm.Request{System: "rel"}, nil); err != nil {
		t.Fatal(err)
	}

	h := newTestHandler(Services{Usage: tracker, Labs: &fakeLabs{}}, Config{DefaultLimit: 10, MaxLimit: 50})

	// GET /api/usage
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/usage", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/usage: status %d: %s", rec.Code, rec.Body)
	}

	var snap llm.UsageSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}

	if snap.Totals.Calls != 2 || snap.Totals.PromptTokens != 160 || snap.Totals.CompletionTokens != 30 || snap.Totals.CachedTokens != 80 {
		t.Errorf("totals = %+v", snap.Totals)
	}

	if snap.ByScope[llm.ScopeAnswer].Calls != 1 || snap.ByScope[llm.ScopeRelate].Calls != 1 {
		t.Errorf("by_scope = %+v", snap.ByScope)
	}

	if snap.BackgroundPaused || snap.Limits.MaxCallsPerHour != 100 || snap.Limits.MaxTokensPerDay != 50000 || len(snap.Recent) != 2 {
		t.Errorf("snapshot metadata = %+v", snap)
	}

	// POST /api/usage/background -> pause
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/usage/background", strings.NewReader(`{"paused":true}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/usage/background true: status %d: %s", rec.Code, rec.Body)
	}

	var toggleResp map[string]bool
	if err := json.Unmarshal(rec.Body.Bytes(), &toggleResp); err != nil {
		t.Fatal(err)
	}

	if !toggleResp["background_paused"] || !tracker.BackgroundPaused() {
		t.Errorf("expected background_paused=true, got resp=%v tracker=%v", toggleResp, tracker.BackgroundPaused())
	}

	// POST /api/usage/background -> resume
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/usage/background", strings.NewReader(`{"paused":false}`))))
	if rec.Code != http.StatusOK || tracker.BackgroundPaused() {
		t.Fatalf("POST /api/usage/background false: status %d paused=%v", rec.Code, tracker.BackgroundPaused())
	}

	// POST /api/usage/background -> missing field rejected
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/usage/background", strings.NewReader(`{}`))))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing paused field: status %d, want 400", rec.Code)
	}
}

func TestLabUsageVerifiesOwnership(t *testing.T) {
	tracker := llm.NewUsageTracker(&stubLLM{
		model: "qwen3:4b",
		usage: llm.Usage{InputTokens: 50, OutputTokens: 10},
	}, llm.UsageConfig{})

	labA, labB := tid(10), tid(20)
	_, _ = tracker.Stream(llm.WithUsageScope(context.Background(), llm.ScopeAnswer, labA), llm.Request{}, nil)
	_, _ = tracker.Stream(llm.WithUsageScope(context.Background(), llm.ScopeVerify, labB), llm.Request{}, nil)

	ownedLabs := &fakeLabs{}
	h := newTestHandler(Services{Usage: tracker, Labs: ownedLabs}, Config{DefaultLimit: 10, MaxLimit: 50})

	// Owned lab returns only its scoped metrics.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labA+"/usage", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/labs/{id}/usage: status %d: %s", rec.Code, rec.Body)
	}

	if ownedLabs.owner != testUser.ID || len(ownedLabs.labIDs) != 1 || ownedLabs.labIDs[0] != labA {
		t.Errorf("ownership check was not invoked properly: owner=%q labIDs=%v", ownedLabs.owner, ownedLabs.labIDs)
	}

	var labSnap llm.LabUsageSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &labSnap); err != nil {
		t.Fatal(err)
	}

	if labSnap.LabID != labA || labSnap.Totals.Calls != 1 || labSnap.Totals.PromptTokens != 50 || len(labSnap.Recent) != 1 {
		t.Errorf("lab snapshot = %+v", labSnap)
	}

	// Unowned / missing lab returns 404.
	unowned := newTestHandler(Services{Usage: tracker, Labs: &fakeLabs{err: labs.ErrNotFound}}, Config{DefaultLimit: 10, MaxLimit: 50})
	rec = httptest.NewRecorder()
	unowned.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labB+"/usage", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unowned lab usage: status %d, want 404", rec.Code)
	}

	// Malformed lab ID returns 404.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/not-a-uuid/usage", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("bad lab id: status %d, want 404", rec.Code)
	}
}

func TestUsageEndpointsRequireAuthAndHandleNilService(t *testing.T) {
	h := newTestHandler(Services{Labs: &fakeLabs{}}, Config{DefaultLimit: 10, MaxLimit: 50})

	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/usage", nil),
		httptest.NewRequest(http.MethodGet, "/api/labs/"+tid(1)+"/usage", nil),
		httptest.NewRequest(http.MethodPost, "/api/usage/background", strings.NewReader(`{"paused":true}`)),
	} {
		// Unauthenticated -> 401.
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.Clone(context.Background()))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s unauthenticated: status %d, want 401", req.URL.Path, rec.Code)
		}

		// Signed in with nil UsageService -> 503.
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, signedIn(req))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s nil usage service: status %d, want 503", req.URL.Path, rec.Code)
		}
	}
}
