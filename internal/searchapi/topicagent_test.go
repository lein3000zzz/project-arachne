package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/harness"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/topicagent"

	"go.uber.org/zap"
)

type fakeTopicAgent struct {
	owner       string
	lab         string
	useLLM      bool
	preset      string
	custom      string
	dispatchReq topicagent.DispatchRequest
	limit       int
	filter      topicagent.BriefingFilter
	briefingID  string
	status      string
	driverID    string

	entry       topicagent.TopicEntry
	intent      topicagent.Intent
	suggestions []topicagent.PromptSuggestion
	mission     topicagent.Mission
	missions    []topicagent.Mission
	briefings   []topicagent.Briefing
	briefing    topicagent.Briefing
	err         error
}

func (f *fakeTopicAgent) GetEntry(_ context.Context, ownerID, labID string) (topicagent.TopicEntry, error) {
	f.owner, f.lab = ownerID, labID
	return f.entry, f.err
}

func (f *fakeTopicAgent) RefreshEntry(ctx context.Context, ownerID, labID string, useLLM bool) (topicagent.TopicEntry, error) {
	f.owner, f.lab, f.useLLM = ownerID, labID, useLLM
	f.driverID = harness.DriverIDFrom(ctx)
	return f.entry, f.err
}

func (f *fakeTopicAgent) SetIntent(_ context.Context, ownerID, labID, preset, custom string) (topicagent.Intent, error) {
	f.owner, f.lab, f.preset, f.custom = ownerID, labID, preset, custom
	return f.intent, f.err
}

func (f *fakeTopicAgent) Suggestions(_ context.Context, ownerID, labID string) ([]topicagent.PromptSuggestion, error) {
	f.owner, f.lab = ownerID, labID
	return f.suggestions, f.err
}

func (f *fakeTopicAgent) Dispatch(ctx context.Context, ownerID, labID string, req topicagent.DispatchRequest) (topicagent.Mission, error) {
	f.owner, f.lab, f.dispatchReq = ownerID, labID, req
	f.driverID = harness.DriverIDFrom(ctx)
	return f.mission, f.err
}

func (f *fakeTopicAgent) ListMissions(_ context.Context, ownerID, labID string, limit int) ([]topicagent.Mission, error) {
	f.owner, f.lab, f.limit = ownerID, labID, limit
	return f.missions, f.err
}

func (f *fakeTopicAgent) ListBriefings(_ context.Context, ownerID string, filter topicagent.BriefingFilter) ([]topicagent.Briefing, error) {
	f.owner, f.filter = ownerID, filter
	return f.briefings, f.err
}

func (f *fakeTopicAgent) SetBriefingStatus(_ context.Context, ownerID, briefingID, status string) (topicagent.Briefing, error) {
	f.owner, f.briefingID, f.status = ownerID, briefingID, status
	return f.briefing, f.err
}

func (f *fakeTopicAgent) ScanAndSaveBriefings(_ context.Context, ownerID string) ([]topicagent.Briefing, error) {
	f.owner = ownerID
	return f.briefings, f.err
}

func newTopicAgentMux(svc TopicAgentService, labSvc LabService) http.Handler {
	logger := zap.NewNop().Sugar()
	signIn := &authHandler{logger: logger, auth: &fakeAuth{}}
	labsAPI := &labsHandler{logger: logger, service: labSvc}
	topicAPI := &topicAgentHandler{logger: logger, service: svc, labs: labsAPI}

	mux := http.NewServeMux()
	mux.Handle("GET /api/topics/{id}/entry", signIn.api(topicAPI.getEntry))
	mux.Handle("POST /api/topics/{id}/entry/refresh", signIn.api(topicAPI.refreshEntry))
	mux.Handle("PUT /api/topics/{id}/intent", signIn.api(topicAPI.setIntent))
	mux.Handle("GET /api/topics/{id}/suggestions", signIn.api(topicAPI.suggestions))
	mux.Handle("POST /api/topics/{id}/agent", signIn.api(topicAPI.dispatch))
	mux.Handle("GET /api/topics/{id}/agent/missions", signIn.api(topicAPI.listMissions))
	mux.Handle("GET /api/briefings", signIn.api(topicAPI.listBriefings))
	mux.Handle("POST /api/briefings/{id}/status", signIn.api(topicAPI.setBriefingStatus))
	mux.Handle("POST /api/briefings/scan", signIn.api(topicAPI.scanBriefings))
	mux.Handle("GET /api/intents", signIn.api(topicAPI.intents))
	return mux
}

func TestTopicEntryAndRefreshEndpoints(t *testing.T) {
	labID := tid(21)
	fakeLabsSvc := &fakeLabs{}
	fakeTA := &fakeTopicAgent{
		entry: topicagent.TopicEntry{
			LabID:        labID,
			Title:        "Distributed Consensus",
			Summary:      "Summary text.",
			BodyMarkdown: "# Distributed Consensus\n",
			Frontier:     []topicagent.FrontierItem{},
			Conflicts:    []topicagent.ConflictItem{},
			Wikilinks:    []string{"Raft"},
			Version:      2,
			UpdatedAt:    time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC),
			UpdatedBy:    "deterministic",
		},
	}

	h := newTopicAgentMux(fakeTA, fakeLabsSvc)

	// GET entry
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/topics/"+labID+"/entry", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET entry: status %d: %s", rec.Code, rec.Body)
	}
	if fakeLabsSvc.owner != testUser.ID || len(fakeLabsSvc.labIDs) != 1 || fakeLabsSvc.labIDs[0] != labID {
		t.Errorf("lab ownership not checked: owner=%q labs=%v", fakeLabsSvc.owner, fakeLabsSvc.labIDs)
	}
	var got topicagent.TopicEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "Distributed Consensus" || got.Version != 2 {
		t.Errorf("decoded entry = %+v", got)
	}

	// POST refresh with use_llm=true and driver_id
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/topics/"+labID+"/entry/refresh", strings.NewReader(`{"use_llm":true,"driver_id":"drv-refresh-1"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST refresh: status %d: %s", rec.Code, rec.Body)
	}
	if !fakeTA.useLLM || fakeTA.driverID != "drv-refresh-1" {
		t.Errorf("expected use_llm=true and driver_id=drv-refresh-1, got useLLM=%v driverID=%q", fakeTA.useLLM, fakeTA.driverID)
	}

	// POST refresh with empty body also succeeds
	fakeTA.useLLM = true
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/topics/"+labID+"/entry/refresh", nil)))
	if rec.Code != http.StatusOK || fakeTA.useLLM {
		t.Errorf("empty body refresh: code=%d useLLM=%v", rec.Code, fakeTA.useLLM)
	}
}

func TestAPolishThatFailsSaysWhy(t *testing.T) {
	for cause, want := range map[error]int{
		llm.ErrNoModel: http.StatusServiceUnavailable, llm.ErrQuota: http.StatusPaymentRequired, llm.ErrRateLimit: http.StatusTooManyRequests,
		context.DeadlineExceeded: http.StatusGatewayTimeout, errors.New("connection refused"): http.StatusBadGateway,
	} {
		h := newTopicAgentMux(&fakeTopicAgent{err: fmt.Errorf("%w: %w", topicagent.ErrPolish, cause)}, &fakeLabs{})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/topics/"+tid(21)+"/entry/refresh", strings.NewReader(`{"use_llm":true}`))))
		if rec.Code != want || !strings.Contains(rec.Body.String(), topicagent.ErrPolish.Error()) {
			t.Errorf("%v: status %d, want %d: %s", cause, rec.Code, want, rec.Body)
		}
	}
}

func TestTopicIntentSuggestionsMissionsAndErrors(t *testing.T) {
	labID := tid(22)
	fakeLabsSvc := &fakeLabs{}
	fakeTA := &fakeTopicAgent{
		intent: topicagent.Intent{Preset: topicagent.IntentFrontier, Custom: "2026 papers"},
		suggestions: []topicagent.PromptSuggestion{
			{ID: "read_frontier", Label: "Read newest frontier works", Prompt: "Read now", Kind: "frontier", Reason: "2 unread"},
		},
		mission: topicagent.Mission{
			ID:           tid(90),
			OwnerID:      testUser.ID,
			LabID:        labID,
			IntentPreset: topicagent.IntentFrontier,
			Status:       topicagent.MissionRunning,
			Steps:        []topicagent.MissionStep{{Name: "plan", Status: topicagent.StepDone}},
		},
		missions: []topicagent.Mission{
			{ID: tid(90), LabID: labID, Status: topicagent.MissionDone},
		},
	}

	h := newTopicAgentMux(fakeTA, fakeLabsSvc)

	// PUT intent
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPut, "/api/topics/"+labID+"/intent", strings.NewReader(`{"preset":"frontier","custom":"2026 papers"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT intent: status %d: %s", rec.Code, rec.Body)
	}
	if fakeTA.preset != "frontier" || fakeTA.custom != "2026 papers" {
		t.Errorf("SetIntent args = (%q, %q)", fakeTA.preset, fakeTA.custom)
	}

	// GET suggestions
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/topics/"+labID+"/suggestions", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET suggestions: status %d: %s", rec.Code, rec.Body)
	}
	var sugResp struct {
		Suggestions []topicagent.PromptSuggestion `json:"suggestions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sugResp); err != nil {
		t.Fatal(err)
	}
	if len(sugResp.Suggestions) != 1 || sugResp.Suggestions[0].ID != "read_frontier" {
		t.Errorf("suggestions = %+v", sugResp.Suggestions)
	}

	// POST dispatch agent -> 202 Accepted with driver_id propagation
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/topics/"+labID+"/agent", strings.NewReader(`{"action":"research","instruction":"find recent benchmarks","driver_id":"drv-topic-1"}`))))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST agent: status %d: %s", rec.Code, rec.Body)
	}
	if fakeTA.dispatchReq.Action != "research" || fakeTA.dispatchReq.Instruction != "find recent benchmarks" || fakeTA.dispatchReq.DriverID != "drv-topic-1" || fakeTA.driverID != "drv-topic-1" {
		t.Errorf("dispatch req=%+v ctxDriver=%q", fakeTA.dispatchReq, fakeTA.driverID)
	}

	// POST dispatch conflict -> 409 Conflict
	fakeTA.err = topicagent.ErrMissionRunning
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/topics/"+labID+"/agent", strings.NewReader(`{"action":"curate"}`))))
	if rec.Code != http.StatusConflict {
		t.Errorf("duplicate mission status = %d, want 409", rec.Code)
	}
	fakeTA.err = nil

	// GET missions
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/topics/"+labID+"/agent/missions?limit=5", nil)))
	if rec.Code != http.StatusOK || fakeTA.limit != 5 {
		t.Fatalf("GET missions: status=%d limit=%d body=%s", rec.Code, fakeTA.limit, rec.Body)
	}

	// Invalid missions limit -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/topics/"+labID+"/agent/missions?limit=999", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad missions limit: %d, want 400", rec.Code)
	}

	// Auth, ownership, bad UUID, and nil service checks across topic endpoints.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/topics/"+labID+"/entry", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated: %d, want 401", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/topics/not-a-uuid/entry", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("malformed lab id: %d, want 404", rec.Code)
	}

	unowned := newTopicAgentMux(fakeTA, &fakeLabs{err: labs.ErrNotFound})
	rec = httptest.NewRecorder()
	unowned.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/topics/"+labID+"/entry", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unowned lab: %d, want 404", rec.Code)
	}

	nilSvc := newTopicAgentMux(nil, &fakeLabs{})
	rec = httptest.NewRecorder()
	nilSvc.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/topics/"+labID+"/entry", nil)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil service: %d, want 503", rec.Code)
	}
}

func TestBriefingsAndIntentsEndpoints(t *testing.T) {
	labID := tid(30)
	briefingID := tid(31)
	fakeTA := &fakeTopicAgent{
		briefings: []topicagent.Briefing{
			{ID: briefingID, OwnerID: testUser.ID, LabID: labID, Kind: topicagent.BriefingConflictFound, Severity: topicagent.SeverityHigh, Title: "Conflict", Status: topicagent.BriefingUnread},
		},
		briefing: topicagent.Briefing{ID: briefingID, OwnerID: testUser.ID, Status: topicagent.BriefingRead},
	}
	h := newTopicAgentMux(fakeTA, &fakeLabs{})

	// GET /api/intents returns all 6 presets (and works even when service is nil).
	nilMux := newTopicAgentMux(nil, &fakeLabs{})
	rec := httptest.NewRecorder()
	nilMux.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/intents", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/intents: status %d: %s", rec.Code, rec.Body)
	}
	var intentResp struct {
		Intents []topicagent.IntentInfo `json:"intents"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &intentResp); err != nil {
		t.Fatal(err)
	}
	if len(intentResp.Intents) != 6 {
		t.Errorf("intents count = %d, want 6", len(intentResp.Intents))
	}

	// GET /api/briefings with filters
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/briefings?status=unread&lab_id="+labID+"&limit=10", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET briefings: status %d: %s", rec.Code, rec.Body)
	}
	if fakeTA.filter.Status != "unread" || fakeTA.filter.LabID != labID || fakeTA.filter.Limit != 10 {
		t.Errorf("briefings filter = %+v", fakeTA.filter)
	}

	// Bad status filter -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/briefings?status=bogus", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad status filter: %d, want 400", rec.Code)
	}

	// Bad lab_id filter -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/briefings?lab_id=not-a-uuid", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad lab_id filter: %d, want 400", rec.Code)
	}

	// POST /api/briefings/{id}/status
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/briefings/"+briefingID+"/status", strings.NewReader(`{"status":"read"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST briefing status: status %d: %s", rec.Code, rec.Body)
	}
	if fakeTA.briefingID != briefingID || fakeTA.status != "read" || fakeTA.owner != testUser.ID {
		t.Errorf("SetBriefingStatus args = (%q, %q, %q)", fakeTA.owner, fakeTA.briefingID, fakeTA.status)
	}

	// Malformed briefing id -> 404
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/briefings/not-a-uuid/status", strings.NewReader(`{"status":"read"}`))))
	if rec.Code != http.StatusNotFound {
		t.Errorf("malformed briefing id: %d, want 404", rec.Code)
	}

	// Invalid briefing status -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/briefings/"+briefingID+"/status", strings.NewReader(`{"status":"archived"}`))))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid briefing status: %d, want 400", rec.Code)
	}

	// POST /api/briefings/scan
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/briefings/scan", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST briefings scan: status %d: %s", rec.Code, rec.Body)
	}
}
