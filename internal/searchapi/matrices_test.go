package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/matrices"

	"go.uber.org/zap"
)

type fakeMatrices struct {
	owner   string
	lab     string
	title   string
	prompt  string
	columns []matrices.Column
	deleted string
	matrix  matrices.Matrix
	err     error
}

func (f *fakeMatrices) SuggestColumns(_ context.Context, ownerID, labID, prompt string) ([]matrices.Column, error) {
	f.owner, f.lab, f.prompt = ownerID, labID, prompt
	if f.err != nil {
		return nil, f.err
	}

	return []matrices.Column{
		{Key: "method", Name: "Method", Description: "Approach used"},
		{Key: "result", Name: "Result", Description: "Key numbers"},
	}, nil
}

func (f *fakeMatrices) Build(_ context.Context, ownerID, labID, title, prompt string, columns []matrices.Column) (matrices.Matrix, error) {
	f.owner, f.lab, f.title, f.prompt, f.columns = ownerID, labID, title, prompt, columns
	if f.err != nil {
		return matrices.Matrix{}, f.err
	}

	return matrices.Matrix{
		ID:      tid(9),
		LabID:   labID,
		OwnerID: ownerID,
		Title:   title,
		Prompt:  prompt,
		Columns: columns,
		Rows:    []matrices.Row{},
		Status:  matrices.StatusRunning,
	}, nil
}

func (f *fakeMatrices) List(_ context.Context, ownerID, labID string) ([]matrices.Matrix, error) {
	f.owner, f.lab = ownerID, labID
	if f.err != nil {
		return nil, f.err
	}

	return []matrices.Matrix{sampleMatrix(tid(9), labID, ownerID)}, nil
}

func (f *fakeMatrices) Get(_ context.Context, ownerID, id string) (matrices.Matrix, error) {
	f.owner = ownerID
	if f.err != nil {
		return matrices.Matrix{}, f.err
	}

	if f.matrix.ID != "" {
		return f.matrix, nil
	}

	return sampleMatrix(id, tid(4), ownerID), nil
}

func (f *fakeMatrices) Delete(_ context.Context, ownerID, id string) error {
	f.owner, f.deleted = ownerID, id
	return f.err
}

func sampleMatrix(id, labID, ownerID string) matrices.Matrix {
	pub := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)

	return matrices.Matrix{
		ID:      id,
		LabID:   labID,
		OwnerID: ownerID,
		Title:   "Runtime Comparison",
		Prompt:  "Compare stack sizes",
		Columns: []matrices.Column{{Key: "stack", Name: "Stack Size"}},
		Rows: []matrices.Row{{
			URL:       "https://go.dev/doc/faq",
			Title:     "Go FAQ",
			Host:      "go.dev",
			Published: &pub,
			Cells: map[string]matrices.Cell{
				"stack": {
					Column: "stack",
					Value:  "2 KB",
					Quote:  "Goroutines start with a small 2 KB stack.",
					Status: matrices.CellFound,
				},
			},
		}},
		Status: matrices.StatusDone,
	}
}

func serveMatrices(service MatrixService, method, target, body string) *httptest.ResponseRecorder {
	h := &matricesHandler{logger: zap.NewNop().Sugar(), service: service, suggestTimeout: time.Second}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/labs/{id}/matrices/columns", h.suggestColumns)
	mux.HandleFunc("POST /api/labs/{id}/matrices", h.build)
	mux.HandleFunc("GET /api/labs/{id}/matrices", h.list)
	mux.HandleFunc("GET /api/matrices/{id}", h.get)
	mux.HandleFunc("DELETE /api/matrices/{id}", h.delete)
	mux.HandleFunc("GET /api/matrices/{id}/export", h.export)

	req := httptest.NewRequest(method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(auth.WithUser(req.Context(), testUser)))

	return rec
}

func TestMatrixSuggestBuildListGetDelete(t *testing.T) {
	service := &fakeMatrices{}

	// Suggest columns with prompt and with empty body.
	rec := serveMatrices(service, http.MethodPost, "/api/labs/"+tid(4)+"/matrices/columns", `{"prompt":"compare memory"}`)
	if rec.Code != http.StatusOK || service.owner != testUser.ID || service.lab != tid(4) || service.prompt != "compare memory" ||
		!strings.Contains(rec.Body.String(), `"columns"`) {
		t.Fatalf("suggest: %d %s", rec.Code, rec.Body)
	}

	if rec := serveMatrices(service, http.MethodPost, "/api/labs/"+tid(4)+"/matrices/columns", ""); rec.Code != http.StatusOK {
		t.Errorf("suggest empty body: %d %s", rec.Code, rec.Body)
	}

	if rec := serveMatrices(service, http.MethodPost, "/api/labs/"+tid(4)+"/matrices/columns", `{"unknown":1}`); rec.Code != http.StatusBadRequest {
		t.Errorf("suggest unknown field: %d", rec.Code)
	}

	// Build returns 202 Accepted.
	rec = serveMatrices(service, http.MethodPost, "/api/labs/"+tid(4)+"/matrices",
		`{"title":"Stacks","prompt":"compare","columns":[{"key":"stack","name":"Stack Size"}]}`)
	if rec.Code != http.StatusAccepted || service.title != "Stacks" || len(service.columns) != 1 || service.columns[0].Name != "Stack Size" {
		t.Fatalf("build: %d %s", rec.Code, rec.Body)
	}

	var built matrices.Matrix
	if err := json.Unmarshal(rec.Body.Bytes(), &built); err != nil || built.ID != tid(9) || built.Status != matrices.StatusRunning {
		t.Errorf("decoded build = %+v, err = %v", built, err)
	}

	// List returns {"matrices": [...]}.
	rec = serveMatrices(service, http.MethodGet, "/api/labs/"+tid(4)+"/matrices", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}

	var listed struct {
		Matrices []matrices.Matrix `json:"matrices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed.Matrices) != 1 || listed.Matrices[0].ID != tid(9) {
		t.Errorf("decoded list = %+v, err = %v", listed, err)
	}

	// Get returns full Matrix.
	rec = serveMatrices(service, http.MethodGet, "/api/matrices/"+tid(9), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Runtime Comparison"`) {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}

	// Delete returns 204 No Content.
	rec = serveMatrices(service, http.MethodDelete, "/api/matrices/"+tid(9), "")
	if rec.Code != http.StatusNoContent || service.deleted != tid(9) {
		t.Fatalf("delete: %d, deleted=%q", rec.Code, service.deleted)
	}
}

func TestMatrixErrorsAndNilService(t *testing.T) {
	for err, want := range map[error]int{
		matrices.ErrNotFound:     http.StatusNotFound,
		matrices.ErrInvalid:      http.StatusBadRequest,
		matrices.ErrUnavailable:  http.StatusServiceUnavailable,
		llm.ErrNoModel:           http.StatusServiceUnavailable,
		labs.ErrNotFound:         http.StatusNotFound,
		context.DeadlineExceeded: http.StatusGatewayTimeout,
		errors.New("boom"):       http.StatusInternalServerError,
	} {
		rec := serveMatrices(&fakeMatrices{err: err}, http.MethodPost, "/api/labs/"+tid(4)+"/matrices", `{"columns":[{"name":"A"}]}`)
		if rec.Code != want {
			t.Errorf("%v: %d, want %d", err, rec.Code, want)
		}
	}

	if rec := serveMatrices(&fakeMatrices{}, http.MethodGet, "/api/matrices/not-a-uuid", ""); rec.Code != http.StatusNotFound {
		t.Errorf("invalid matrix id: %d", rec.Code)
	}

	if rec := serveMatrices(&fakeMatrices{}, http.MethodGet, "/api/labs/not-a-uuid/matrices", ""); rec.Code != http.StatusNotFound {
		t.Errorf("invalid lab id: %d", rec.Code)
	}

	if rec := serveMatrices(nil, http.MethodGet, "/api/matrices/"+tid(9), ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil service get: %d", rec.Code)
	}
}

func TestMatrixExportFormats(t *testing.T) {
	service := &fakeMatrices{}
	id := tid(7)

	cases := []struct {
		query       string
		contentType string
		filename    string
		contains    string
	}{
		{"", "text/markdown; charset=utf-8", `filename="matrix-` + id + `.md"`, "#:~:text="},
		{"?format=md", "text/markdown; charset=utf-8", `filename="matrix-` + id + `.md"`, "## Quotes"},
		{"?format=csv", "text/csv; charset=utf-8", `filename="matrix-` + id + `.csv"`, "Stack Size (Quote)"},
		{"?format=tex", "application/x-tex; charset=utf-8", `filename="matrix-` + id + `.tex"`, `\begin{tabular}`},
	}

	for _, c := range cases {
		rec := serveMatrices(service, http.MethodGet, "/api/matrices/"+id+"/export"+c.query, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", c.query, rec.Code, rec.Body)
		}

		if got := rec.Header().Get("Content-Type"); got != c.contentType {
			t.Errorf("%s: Content-Type = %q, want %q", c.query, got, c.contentType)
		}

		if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, c.filename) {
			t.Errorf("%s: Content-Disposition = %q, want %q", c.query, got, c.filename)
		}

		if !strings.Contains(rec.Body.String(), c.contains) {
			t.Errorf("%s: body missing %q:\n%s", c.query, c.contains, rec.Body)
		}
	}

	if rec := serveMatrices(service, http.MethodGet, "/api/matrices/"+id+"/export?format=xlsx", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid format: %d", rec.Code)
	}

	if rec := serveMatrices(&fakeMatrices{err: matrices.ErrNotFound}, http.MethodGet, "/api/matrices/"+id+"/export", ""); rec.Code != http.StatusNotFound || rec.Header().Get("Content-Disposition") != "" {
		t.Errorf("not found export: %d %v", rec.Code, rec.Header())
	}

	if rec := serveMatrices(nil, http.MethodGet, "/api/matrices/"+id+"/export", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil service export: %d", rec.Code)
	}
}

func TestMatrixRoutesRegisteredAndRequireAuth(t *testing.T) {
	service := &fakeMatrices{}
	handler := NewHandler(zap.NewNop().Sugar(), Services{
		Auth:     &fakeAuth{},
		Searcher: &fakeSearcher{},
		Matrices: service,
	}, Config{DefaultLimit: 10, MaxLimit: 50, RequestTimeout: time.Second, AnswerTimeout: time.Second})

	endpoints := []struct {
		method string
		path   string
		body   string
		want   int
	}{
		{http.MethodPost, "/api/labs/" + tid(4) + "/matrices/columns", `{"prompt":"p"}`, http.StatusOK},
		{http.MethodPost, "/api/labs/" + tid(4) + "/matrices", `{"title":"T","columns":[{"name":"A"}]}`, http.StatusAccepted},
		{http.MethodGet, "/api/labs/" + tid(4) + "/matrices", "", http.StatusOK},
		{http.MethodGet, "/api/matrices/" + tid(9), "", http.StatusOK},
		{http.MethodGet, "/api/matrices/" + tid(9) + "/export?format=csv", "", http.StatusOK},
		{http.MethodDelete, "/api/matrices/" + tid(9), "", http.StatusNoContent},
	}

	for _, ep := range endpoints {
		unauth := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, unauth)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s %s: %d, want 401", ep.method, ep.path, rec.Code)
		}

		authed := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
		authed.Header.Set("Authorization", "Bearer "+testToken)
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, authed)

		if rec.Code != ep.want {
			t.Errorf("authenticated %s %s: %d (%s), want %d", ep.method, ep.path, rec.Code, rec.Body, ep.want)
		}
	}
}
