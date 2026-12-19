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
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
)

type fakeHypotheses struct {
	owner     string
	labID     string
	id        string
	statement string
	notes     string
	update    hypotheses.UpdateInput
	list      []hypotheses.Hypothesis
	item      hypotheses.Hypothesis
	markdown  string
	err       error
	calls     int
}

func (f *fakeHypotheses) Create(_ context.Context, ownerID, labID, statement, notes string) (hypotheses.Hypothesis, error) {
	f.calls++
	f.owner, f.labID, f.statement, f.notes = ownerID, labID, statement, notes
	if f.err != nil {
		return hypotheses.Hypothesis{}, f.err
	}

	if f.item.ID != "" {
		return f.item, nil
	}

	return hypotheses.Hypothesis{
		ID:        tid(81),
		LabID:     labID,
		OwnerID:   ownerID,
		Statement: statement,
		Notes:     notes,
		Status:    hypotheses.StatusOpen,
	}, nil
}

func (f *fakeHypotheses) List(_ context.Context, ownerID, labID string) ([]hypotheses.Hypothesis, error) {
	f.calls++
	f.owner, f.labID = ownerID, labID
	if f.err != nil {
		return nil, f.err
	}

	return f.list, nil
}

func (f *fakeHypotheses) Get(_ context.Context, ownerID, labID, id string) (hypotheses.Hypothesis, error) {
	f.calls++
	f.owner, f.labID, f.id = ownerID, labID, id
	if f.err != nil {
		return hypotheses.Hypothesis{}, f.err
	}

	return f.item, nil
}

func (f *fakeHypotheses) Update(_ context.Context, ownerID, labID, id string, in hypotheses.UpdateInput) (hypotheses.Hypothesis, error) {
	f.calls++
	f.owner, f.labID, f.id, f.update = ownerID, labID, id, in
	if f.err != nil {
		return hypotheses.Hypothesis{}, f.err
	}

	return f.item, nil
}

func (f *fakeHypotheses) Delete(_ context.Context, ownerID, labID, id string) error {
	f.calls++
	f.owner, f.labID, f.id = ownerID, labID, id
	return f.err
}

func (f *fakeHypotheses) Evaluate(_ context.Context, ownerID, labID, id string) (hypotheses.Hypothesis, error) {
	f.calls++
	f.owner, f.labID, f.id = ownerID, labID, id
	if f.err != nil {
		return hypotheses.Hypothesis{}, f.err
	}

	return f.item, nil
}

func (f *fakeHypotheses) ExportMarkdown(_ context.Context, ownerID, labID, id string) (string, error) {
	f.calls++
	f.owner, f.labID, f.id = ownerID, labID, id
	if f.err != nil {
		return "", f.err
	}

	return f.markdown, nil
}

func TestHypothesesRequireAuthAndService(t *testing.T) {
	fh := &fakeHypotheses{}
	handler := newTestHandler(Services{Searcher: &fakeSearcher{}, Hypotheses: fh}, testConfig())

	labID, hypID := tid(10), tid(20)
	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/labs/" + labID + "/hypotheses", ""},
		{http.MethodPost, "/api/labs/" + labID + "/hypotheses", `{"statement":"H1"}`},
		{http.MethodPut, "/api/labs/" + labID + "/hypotheses/" + hypID, `{"status":"supported"}`},
		{http.MethodDelete, "/api/labs/" + labID + "/hypotheses/" + hypID, ""},
		{http.MethodPost, "/api/labs/" + labID + "/hypotheses/" + hypID + "/evaluate", ""},
		{http.MethodGet, "/api/labs/" + labID + "/hypotheses/" + hypID + "/markdown", ""},
	}

	for _, rt := range routes {
		rec := do(handler, httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body)))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauthenticated: %d, want 401", rt.method, rt.path, rec.Code)
		}
	}

	if fh.calls != 0 {
		t.Errorf("unauthenticated requests invoked service %d times", fh.calls)
	}

	nilHandler := newTestHandler(Services{Searcher: &fakeSearcher{}}, testConfig())
	for _, rt := range routes {
		rec := do(nilHandler, signedIn(httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s nil service: %d, want 503", rt.method, rt.path, rec.Code)
		}
	}
}

func TestHypothesesCRUDAndMarkdown(t *testing.T) {
	labID, hypID := tid(11), tid(21)
	fh := &fakeHypotheses{}
	handler := newTestHandler(Services{Searcher: &fakeSearcher{}, Hypotheses: fh}, testConfig())

	// List returns [] even when service returns nil slice.
	rec := do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/hypotheses", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"hypotheses":[]`) {
		t.Errorf("list body = %s, want empty array", rec.Body)
	}
	if fh.owner != testUser.ID || fh.labID != labID {
		t.Errorf("list received owner=%q lab=%q", fh.owner, fh.labID)
	}

	// Create returns 201 Created.
	rec = do(handler, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/hypotheses",
		strings.NewReader(`{"statement":"H1: Fusion nets power","notes":"Q-factor > 1"}`))))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if fh.statement != "H1: Fusion nets power" || fh.notes != "Q-factor > 1" {
		t.Errorf("create received statement=%q notes=%q", fh.statement, fh.notes)
	}

	// Update passes pointer fields cleanly.
	fh.item = hypotheses.Hypothesis{ID: hypID, LabID: labID, Statement: "H1 updated", Status: hypotheses.StatusSupported}
	rec = do(handler, signedIn(httptest.NewRequest(http.MethodPut, "/api/labs/"+labID+"/hypotheses/"+hypID,
		strings.NewReader(`{"statement":"H1 updated","status":"supported"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	if fh.id != hypID || fh.update.Statement == nil || *fh.update.Statement != "H1 updated" ||
		fh.update.Notes != nil || fh.update.Status == nil || *fh.update.Status != "supported" {
		t.Errorf("update received id=%q in=%+v", fh.id, fh.update)
	}

	// Markdown export sets headers and returns body.
	fh.markdown = "# Hypothesis: H1 updated\n\n- **Status:** supported\n"
	rec = do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/hypotheses/"+hypID+"/markdown", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("markdown: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/markdown; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "hypothesis-"+hypID+".md") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if rec.Body.String() != fh.markdown {
		t.Errorf("markdown body = %q", rec.Body.String())
	}

	// Format query parameter supports tex and bib, rejecting unknown formats.
	pub := time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)
	fh.item = hypotheses.Hypothesis{
		ID:        hypID,
		LabID:     labID,
		Statement: "H1 updated",
		Status:    hypotheses.StatusSupported,
		Dossier: &hypotheses.Dossier{
			Summary: "Supported.",
			Supports: []hypotheses.EvidenceItem{{
				FactID: "f1", Claim: "Confirmed", Quote: "Confirmed in lab.",
				URL: "https://science.example/paper", Title: "Lab Study", Published: &pub, Stance: hypotheses.StanceSupports,
			}},
			Health: hypotheses.Health{SupportingTexts: 2, FactsChecked: 1},
		},
	}

	rec = do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/hypotheses/"+hypID+"/markdown?format=tex", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("tex: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-tex; charset=utf-8" {
		t.Errorf("tex Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "hypothesis-"+hypID+".tex") {
		t.Errorf("tex Content-Disposition = %q", cd)
	}
	if !strings.Contains(rec.Body.String(), `\section{Hypothesis: H1 updated}`) {
		t.Errorf("tex body = %s", rec.Body.String())
	}

	rec = do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/hypotheses/"+hypID+"/markdown?format=bib", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("bib: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/x-bibtex; charset=utf-8" {
		t.Errorf("bib Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "hypothesis-"+hypID+".bib") {
		t.Errorf("bib Content-Disposition = %q", cd)
	}
	if !strings.Contains(rec.Body.String(), "@online{science2025lab,") {
		t.Errorf("bib body = %s", rec.Body.String())
	}

	rec = do(handler, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/hypotheses/"+hypID+"/markdown?format=xml", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid format: %d, want 400", rec.Code)
	}

	// Delete returns 204 No Content.
	rec = do(handler, signedIn(httptest.NewRequest(http.MethodDelete, "/api/labs/"+labID+"/hypotheses/"+hypID, nil)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
}

func TestHypothesesEvaluateHoldsTurns(t *testing.T) {
	labID, hypID := tid(12), tid(22)
	turns := &fakeTurns{}
	evalAt := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)
	fh := &fakeHypotheses{
		item: hypotheses.Hypothesis{
			ID:          hypID,
			LabID:       labID,
			Statement:   "H2: Batteries dropped below $100/kWh",
			Status:      hypotheses.StatusSupported,
			EvaluatedAt: &evalAt,
			Dossier: &hypotheses.Dossier{
				Summary:    "Supported by 2 independent reports.",
				Supports:   []hypotheses.EvidenceItem{{FactID: "f1", Claim: "Pack prices hit $97/kWh", Stance: hypotheses.StanceSupports, Agree: 2}},
				Challenges: []hypotheses.EvidenceItem{},
				Nuances:    []hypotheses.EvidenceItem{},
				Health:     hypotheses.Health{SupportingTexts: 2, FactsChecked: 3},
				Model:      "test-model",
			},
		},
	}

	handler := newTestHandler(Services{Searcher: &fakeSearcher{}, Hypotheses: fh, Turns: turns}, testConfig())
	rec := do(handler, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/hypotheses/"+hypID+"/evaluate", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("evaluate: %d %s", rec.Code, rec.Body)
	}

	held, released := turns.counts()
	if held != 1 || released != 1 {
		t.Errorf("turns held=%d released=%d, want 1/1", held, released)
	}

	var got hypotheses.Hypothesis
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != hypID || got.Status != hypotheses.StatusSupported || got.Dossier == nil || got.Dossier.Health.SupportingTexts != 2 {
		t.Errorf("evaluated response = %+v", got)
	}
}

func TestHypothesesValidationAndErrorMapping(t *testing.T) {
	labID, hypID := tid(13), tid(23)

	t.Run("bad ids return 404 without calling service", func(t *testing.T) {
		fh := &fakeHypotheses{}
		handler := newTestHandler(Services{Searcher: &fakeSearcher{}, Hypotheses: fh}, testConfig())

		badPaths := []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/labs/not-a-uuid/hypotheses"},
			{http.MethodPost, "/api/labs/not-a-uuid/hypotheses"},
			{http.MethodPut, "/api/labs/" + labID + "/hypotheses/not-a-uuid"},
			{http.MethodDelete, "/api/labs/" + labID + "/hypotheses/not-a-uuid"},
			{http.MethodPost, "/api/labs/" + labID + "/hypotheses/not-a-uuid/evaluate"},
			{http.MethodGet, "/api/labs/" + labID + "/hypotheses/not-a-uuid/markdown"},
		}

		for _, bp := range badPaths {
			body := ""
			if bp.method == http.MethodPost || bp.method == http.MethodPut {
				body = `{"statement":"ok"}`
			}
			rec := do(handler, signedIn(httptest.NewRequest(bp.method, bp.path, strings.NewReader(body))))
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s: status %d, want 404", bp.method, bp.path, rec.Code)
			}
		}

		if fh.calls != 0 {
			t.Errorf("invalid IDs called service %d times", fh.calls)
		}
	})

	t.Run("bad json returns 400", func(t *testing.T) {
		fh := &fakeHypotheses{}
		handler := newTestHandler(Services{Searcher: &fakeSearcher{}, Hypotheses: fh}, testConfig())

		for _, req := range []*http.Request{
			httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/hypotheses", strings.NewReader(`{"statement":"x","extra":1}`)),
			httptest.NewRequest(http.MethodPut, "/api/labs/"+labID+"/hypotheses/"+hypID, strings.NewReader(`not-json`)),
		} {
			rec := do(handler, signedIn(req))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s: status %d, want 400", req.Method, req.URL.Path, rec.Code)
			}
		}
	})

	t.Run("service errors map to expected status codes", func(t *testing.T) {
		cases := []struct {
			err  error
			want int
		}{
			{hypotheses.ErrNotFound, http.StatusNotFound},
			{labs.ErrNotFound, http.StatusNotFound},
			{hypotheses.ErrInvalid, http.StatusBadRequest},
			{hypotheses.ErrUnavailable, http.StatusServiceUnavailable},
			{llm.ErrNoModel, http.StatusServiceUnavailable},
			{context.DeadlineExceeded, http.StatusGatewayTimeout},
			{errors.New("secret pg error"), http.StatusInternalServerError},
		}

		for _, tc := range cases {
			fh := &fakeHypotheses{err: tc.err}
			handler := newTestHandler(Services{Searcher: &fakeSearcher{}, Hypotheses: fh}, testConfig())
			rec := do(handler, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/hypotheses/"+hypID+"/evaluate", nil)))
			if rec.Code != tc.want {
				t.Errorf("err %v: status %d, want %d (%s)", tc.err, rec.Code, tc.want, rec.Body)
			}
			if tc.want == http.StatusInternalServerError && strings.Contains(rec.Body.String(), "secret pg error") {
				t.Errorf("internal error leaked: %s", rec.Body)
			}
		}
	})
}
