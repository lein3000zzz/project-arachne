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
	"web-crawler/internal/auth"
	"web-crawler/internal/harness"
)

type fakeHarnessDrivers struct {
	drivers []harness.Driver
	created harness.Driver
	updated harness.Driver
	testRes harness.DriverTestResult
	gotUser auth.User
	gotID   string
	gotIn   harness.DriverInput
	deleted string
	err     error
}

func (f *fakeHarnessDrivers) ListDrivers(_ context.Context, _ string) ([]harness.Driver, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.drivers, nil
}

func (f *fakeHarnessDrivers) CreateDriver(_ context.Context, user auth.User, in harness.DriverInput) (harness.Driver, error) {
	f.gotUser, f.gotIn = user, in
	if f.err != nil {
		return harness.Driver{}, f.err
	}
	return f.created, nil
}

func (f *fakeHarnessDrivers) UpdateDriver(_ context.Context, user auth.User, driverID string, in harness.DriverInput) (harness.Driver, error) {
	f.gotUser, f.gotID, f.gotIn = user, driverID, in
	if f.err != nil {
		return harness.Driver{}, f.err
	}
	return f.updated, nil
}

func (f *fakeHarnessDrivers) DeleteDriver(_ context.Context, user auth.User, driverID string) error {
	f.gotUser, f.deleted = user, driverID
	return f.err
}

func (f *fakeHarnessDrivers) SetDefaultDriver(_ context.Context, user auth.User, driverID string) (harness.Driver, error) {
	f.gotUser, f.gotID = user, driverID
	if f.err != nil {
		return harness.Driver{}, f.err
	}
	return f.updated, nil
}

func (f *fakeHarnessDrivers) TestDriver(_ context.Context, user auth.User, driverID string) (harness.DriverTestResult, error) {
	f.gotUser, f.gotID = user, driverID
	if f.err != nil {
		return harness.DriverTestResult{}, f.err
	}
	return f.testRes, nil
}

func serveHarnessDriversAPI(svc HarnessDriverService, method, target, body string) *httptest.ResponseRecorder {
	handler := newTestHandler(Services{HarnessDrivers: svc}, Config{
		DefaultLimit:   10,
		MaxLimit:       50,
		RequestTimeout: time.Second,
		AnswerTimeout:  time.Second,
	})
	req := signedIn(httptest.NewRequest(method, target, strings.NewReader(body)))
	req.Host = "arachne.example.org"
	req.Header.Set("X-Forwarded-Proto", "https")
	return do(handler, req)
}

func TestHarnessDriversCRUDAndActions(t *testing.T) {
	driverID := tid(42)
	svc := &fakeHarnessDrivers{
		drivers: []harness.Driver{
			{ID: driverID, Name: "Grok", Kind: harness.KindHTTPXAI, Model: harness.DefaultXAIModel, Online: true},
		},
		created: harness.Driver{ID: driverID, Name: "Grok", Kind: harness.KindHTTPXAI, Model: harness.DefaultXAIModel, KeySet: true, KeyHint: "…1234"},
		updated: harness.Driver{ID: driverID, Name: "Grok Pro", Kind: harness.KindHTTPXAI, Model: "grok-3", IsDefault: true},
		testRes: harness.DriverTestResult{DriverID: driverID, Kind: harness.KindHTTPXAI, Model: "grok-3", Online: true, Reply: "OK", Seconds: 0.2},
	}

	// GET /api/harness/drivers
	rec := serveHarnessDriversAPI(svc, http.MethodGet, "/api/harness/drivers", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), driverID) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}

	// POST /api/harness/drivers
	createBody := `{"name":"Grok","kind":"http_xai","api_key":"xai-secret-1234"}`
	rec = serveHarnessDriversAPI(svc, http.MethodPost, "/api/harness/drivers", createBody)
	if rec.Code != http.StatusCreated || svc.gotUser.ID != testUser.ID || svc.gotIn.Kind != harness.KindHTTPXAI || strings.Contains(rec.Body.String(), "xai-secret-1234") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}

	// PUT /api/harness/drivers/{id}
	rec = serveHarnessDriversAPI(svc, http.MethodPut, "/api/harness/drivers/"+driverID, `{"name":"Grok Pro","model":"grok-3"}`)
	if rec.Code != http.StatusOK || svc.gotID != driverID || !strings.Contains(rec.Body.String(), `"Grok Pro"`) {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}

	// POST /api/harness/drivers/{id}/default
	rec = serveHarnessDriversAPI(svc, http.MethodPost, "/api/harness/drivers/"+driverID+"/default", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"is_default":true`) {
		t.Fatalf("set default: %d %s", rec.Code, rec.Body)
	}

	// POST /api/harness/drivers/{id}/test
	rec = serveHarnessDriversAPI(svc, http.MethodPost, "/api/harness/drivers/"+driverID+"/test", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"reply":"OK"`) {
		t.Fatalf("test: %d %s", rec.Code, rec.Body)
	}

	// DELETE /api/harness/drivers/{id}
	rec = serveHarnessDriversAPI(svc, http.MethodDelete, "/api/harness/drivers/"+driverID, "")
	if rec.Code != http.StatusNoContent || svc.deleted != driverID {
		t.Fatalf("delete: %d deleted=%q", rec.Code, svc.deleted)
	}

	// Malformed UUID returns 404 without calling service.
	rec = serveHarnessDriversAPI(svc, http.MethodDelete, "/api/harness/drivers/not-a-uuid", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("malformed uuid delete: %d, want 404", rec.Code)
	}

	// Nil service returns 503 for driver endpoints.
	rec = serveHarnessDriversAPI(nil, http.MethodGet, "/api/harness/drivers", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil service list: %d, want 503", rec.Code)
	}
}

func TestHarnessDriversErrorMapping(t *testing.T) {
	driverID := tid(7)

	cases := []struct {
		err  error
		want int
	}{
		{fmt.Errorf("%w: bad kind", harness.ErrDriverInvalid), http.StatusBadRequest},
		{harness.ErrDriverForbidden, http.StatusForbidden},
		{harness.ErrDriverNotFound, http.StatusNotFound},
		{harness.ErrSealUnavailable, http.StatusServiceUnavailable},
		{harness.ErrWorkerOffline, http.StatusServiceUnavailable},
		{fmt.Errorf("%w: 401", harness.ErrDriverTest), http.StatusBadGateway},
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
		{errors.New("db offline"), http.StatusInternalServerError},
	}

	for _, tc := range cases {
		rec := serveHarnessDriversAPI(&fakeHarnessDrivers{err: tc.err}, http.MethodPost, "/api/harness/drivers/"+driverID+"/test", "")
		if rec.Code != tc.want {
			t.Errorf("%v: status %d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}

func TestHarnessConnectAndSkillEndpoints(t *testing.T) {
	// Connect kits and skill.md work even if HarnessDrivers service is nil.
	rec := serveHarnessDriversAPI(nil, http.MethodGet, "/api/harness/connect/acp", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("connect acp: %d %s", rec.Code, rec.Body)
	}

	var kit harness.ConnectKit
	if err := json.Unmarshal(rec.Body.Bytes(), &kit); err != nil {
		t.Fatal(err)
	}
	if kit.Client != "acp" || kit.MCPEndpoint != "https://arachne.example.org/mcp?profile=harness" || kit.SkillURL != "https://arachne.example.org/api/harness/skill.md" {
		t.Errorf("unexpected connect kit: %+v", kit)
	}

	// Alias support via HTTP.
	rec = serveHarnessDriversAPI(nil, http.MethodGet, "/api/harness/connect/xai", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"client":"grok"`) {
		t.Errorf("connect xai alias: %d %s", rec.Code, rec.Body)
	}

	// Unknown client -> 400.
	rec = serveHarnessDriversAPI(nil, http.MethodGet, "/api/harness/connect/nope", "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("connect unknown: %d, want 400", rec.Code)
	}

	// GET /api/harness/skill.md
	rec = serveHarnessDriversAPI(nil, http.MethodGet, "/api/harness/skill.md", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("skill.md: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
		t.Errorf("skill.md Content-Type = %q", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "https://arachne.example.org/mcp?profile=harness") || !strings.Contains(body, "harness_brief") {
		t.Errorf("skill.md unexpected body: %s", body)
	}
}
