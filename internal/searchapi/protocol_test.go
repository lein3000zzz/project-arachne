package searchapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/facts"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"
	"web-crawler/internal/matrices"
	"web-crawler/internal/research"

	"go.uber.org/zap"
)

type fakeProtocolLabs struct {
	owner        string
	lab          labs.Detail
	protocol     labs.Protocol
	pages        []labs.Page
	qualityPages []labs.QualityPage
	err          error
}

func (f *fakeProtocolLabs) check(ownerID, labID string) error {
	if f.err != nil {
		return f.err
	}

	if ownerID != f.owner || labID != f.lab.ID {
		return labs.ErrNotFound
	}

	return nil
}

func (f *fakeProtocolLabs) Get(_ context.Context, ownerID, labID string) (labs.Detail, error) {
	if err := f.check(ownerID, labID); err != nil {
		return labs.Detail{}, err
	}

	out := f.lab
	out.Protocol = f.protocol

	return out, nil
}

func (f *fakeProtocolLabs) GetProtocol(_ context.Context, ownerID, labID string) (labs.Protocol, error) {
	if err := f.check(ownerID, labID); err != nil {
		return labs.Protocol{}, err
	}

	return f.protocol, nil
}

func (f *fakeProtocolLabs) SetProtocol(_ context.Context, ownerID, labID string, protocol labs.Protocol) (labs.Protocol, error) {
	if err := f.check(ownerID, labID); err != nil {
		return labs.Protocol{}, err
	}

	clean, err := protocol.Normalize()
	if err != nil {
		return labs.Protocol{}, err
	}

	f.protocol = clean
	return clean, nil
}

func (f *fakeProtocolLabs) Pages(_ context.Context, ownerID, labID string, _ int) ([]labs.Page, error) {
	if err := f.check(ownerID, labID); err != nil {
		return nil, err
	}

	return slices.Clone(f.pages), nil
}

func (f *fakeProtocolLabs) QualityPages(_ context.Context, ownerID, labID string) ([]labs.QualityPage, error) {
	if err := f.check(ownerID, labID); err != nil {
		return nil, err
	}

	return slices.Clone(f.qualityPages), nil
}

type fakeProtocolResearch struct {
	owner string
	labID string
	works []research.Work
	flow  research.PRISMAFlow
	err   error
}

func (f *fakeProtocolResearch) Map(_ context.Context, ownerID, labID string) (research.Map, error) {
	if f.err != nil {
		return research.Map{}, f.err
	}

	if ownerID != f.owner || labID != f.labID {
		return research.Map{}, labs.ErrNotFound
	}

	return research.Map{Works: slices.Clone(f.works)}, nil
}

func (f *fakeProtocolResearch) PRISMA(_ context.Context, ownerID, labID string) (research.PRISMAFlow, error) {
	if f.err != nil {
		return research.PRISMAFlow{}, f.err
	}

	if ownerID != f.owner || labID != f.labID {
		return research.PRISMAFlow{}, labs.ErrNotFound
	}

	return f.flow, nil
}

type fakeProtocolFacts struct {
	FactService
	graph facts.EvidenceGraph
	err   error
}

func (f *fakeProtocolFacts) EvidenceGraph(context.Context, string, string) (facts.EvidenceGraph, error) {
	return f.graph, f.err
}

type fakeProtocolHypotheses struct {
	HypothesisService
	list []hypotheses.Hypothesis
	err  error
}

func (f *fakeProtocolHypotheses) List(context.Context, string, string) ([]hypotheses.Hypothesis, error) {
	return f.list, f.err
}

type fakeProtocolMatrices struct {
	MatrixService
	list []matrices.Matrix
	err  error
}

func (f *fakeProtocolMatrices) List(context.Context, string, string) ([]matrices.Matrix, error) {
	return f.list, f.err
}

func newProtocolMux(h *protocolHandler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/labs/{id}/protocol", h.getProtocol)
	mux.HandleFunc("PUT /api/labs/{id}/protocol", h.setProtocol)
	mux.HandleFunc("GET /api/labs/{id}/prisma", h.prisma)
	mux.HandleFunc("GET /api/labs/{id}/audit-bundle", h.auditBundle)

	return mux
}

func asUser(r *http.Request, id string) *http.Request {
	return r.WithContext(auth.WithUser(r.Context(), auth.User{ID: id, Username: id}))
}

func TestProtocolGetAndSetEndpoints(t *testing.T) {
	labID := tid(11)
	fl := &fakeProtocolLabs{
		owner: testUser.ID,
		lab:   labs.Detail{Lab: labs.Lab{ID: labID, Name: "Solid-State Batteries"}},
	}

	h := &protocolHandler{logger: zap.NewNop().Sugar(), labs: fl}
	mux := newProtocolMux(h)

	// Initial GET returns empty JSON object.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/protocol", nil), testUser.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET initial protocol: %d %s", rec.Code, rec.Body)
	}

	var empty labs.Protocol
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil || !empty.IsEmpty() {
		t.Fatalf("GET initial protocol = (%+v, %v)", empty, err)
	}

	// PUT sets and normalizes protocol.
	body := `{"research_question":"  Which coatings last longest? ","inclusion_criteria":[" peer-reviewed ",""],"exclusion_criteria":["blogs"],"min_year":2020,"max_year":2026,"languages":["en","de"]}`
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodPut, "/api/labs/"+labID+"/protocol", strings.NewReader(body)), testUser.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT protocol: %d %s", rec.Code, rec.Body)
	}

	var saved labs.Protocol
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatalf("unmarshal saved protocol: %v", err)
	}

	if saved.ResearchQuestion != "Which coatings last longest?" || !slices.Equal(saved.InclusionCriteria, []string{"peer-reviewed"}) || saved.MinYear != 2020 {
		t.Fatalf("saved = %+v", saved)
	}

	// GET returns updated protocol.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/protocol", nil), testUser.ID))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"min_year":2020`) {
		t.Fatalf("GET updated protocol: %d %s", rec.Code, rec.Body)
	}

	// Invalid year range -> 400.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodPut, "/api/labs/"+labID+"/protocol", strings.NewReader(`{"min_year":2026,"max_year":2020}`)), testUser.ID))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid year range: %d, want 400", rec.Code)
	}

	// Unknown JSON field -> 400.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodPut, "/api/labs/"+labID+"/protocol", strings.NewReader(`{"unknown":1}`)), testUser.ID))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field: %d, want 400", rec.Code)
	}

	// Another user cannot GET or PUT -> 404.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/protocol", nil), "other-user"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("other user GET: %d, want 404", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodPut, "/api/labs/"+labID+"/protocol", strings.NewReader(`{"min_year":2022}`)), "other-user"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("other user PUT: %d, want 404", rec.Code)
	}

	// Malformed UUID -> 404.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/not-a-uuid/protocol", nil), testUser.ID))
	if rec.Code != http.StatusNotFound {
		t.Errorf("malformed id: %d, want 404", rec.Code)
	}

	// Nil service -> 503.
	nilMux := newProtocolMux(&protocolHandler{})
	rec = httptest.NewRecorder()
	nilMux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/protocol", nil), testUser.ID))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil service GET: %d, want 503", rec.Code)
	}
}

func TestPRISMAEndpoint(t *testing.T) {
	labID := tid(12)
	works := []research.Work{
		{ID: "w1", URL: "https://arxiv.org/abs/2401.00001", Verdict: research.VerdictKeep, SourceID: "s1", Read: research.ReadIn, Finds: []research.Find{{Channel: research.ChannelSearch}}},
		{ID: "w2", URL: "https://example.org/ad", Verdict: research.VerdictDrop, Reason: "Ad page", Finds: []research.Find{{Channel: research.ChannelSearch}}},
	}

	flow := research.BuildPRISMA(works, 1, 5, nil)
	fr := &fakeProtocolResearch{owner: testUser.ID, labID: labID, works: works, flow: flow}
	fl := &fakeProtocolLabs{owner: testUser.ID, lab: labs.Detail{Lab: labs.Lab{ID: labID, Name: "Lab"}}}

	mux := newProtocolMux(&protocolHandler{logger: zap.NewNop().Sugar(), labs: fl, research: fr})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/prisma", nil), testUser.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET prisma: %d %s", rec.Code, rec.Body)
	}

	var got research.PRISMAFlow
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal prisma: %v", err)
	}

	if got.IdentifiedTotal != 2 || got.Included != 1 || got.ExcludedScreening != 1 || got.DigestedClaims != 5 {
		t.Fatalf("got prisma = %+v", got)
	}

	// Wrong owner -> 404.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/prisma", nil), "other"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("other owner prisma: %d, want 404", rec.Code)
	}

	// Fallback when research is nil still verifies lab ownership and includes fact stats.
	manualMux := newProtocolMux(&protocolHandler{
		logger: zap.NewNop().Sugar(),
		labs:   fl,
		facts:  &fakeProtocolFacts{graph: facts.EvidenceGraph{Digested: 2, Stats: facts.GraphStats{Claims: 7}}},
	})

	rec = httptest.NewRecorder()
	manualMux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/prisma", nil), testUser.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("manual prisma: %d %s", rec.Code, rec.Body)
	}

	var manualFlow research.PRISMAFlow
	if err := json.Unmarshal(rec.Body.Bytes(), &manualFlow); err != nil {
		t.Fatalf("unmarshal manual prisma: %v", err)
	}
	if manualFlow.DigestedPages != 2 || manualFlow.DigestedClaims != 7 || len(manualFlow.StageNotes) == 0 {
		t.Fatalf("manualFlow = %+v", manualFlow)
	}

	rec = httptest.NewRecorder()
	manualMux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/prisma", nil), "other"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("manual prisma wrong owner: %d, want 404", rec.Code)
	}
}

func TestAuditBundleEndpoint(t *testing.T) {
	labID := tid(13)
	now := time.Date(2026, 6, 20, 9, 0, 0, 0, time.UTC)

	works := []research.Work{
		{
			ID: "w1", URL: "https://arxiv.org/abs/2405.00001", Kind: research.KindPaper, Title: "Battery Interfaces",
			Year: 2024, DOI: "10.48550/arxiv.2405.00001", Verdict: research.VerdictKeep, SourceID: "s1", Read: research.ReadIn,
			Finds: []research.Find{{Channel: research.ChannelSearch}},
		},
	}

	fl := &fakeProtocolLabs{
		owner: testUser.ID,
		lab: labs.Detail{
			Lab: labs.Lab{ID: labID, Name: "Solid-State Batteries!", Topic: "electrolytes", Sources: 1, Pages: 1},
			Sources: []labs.SourceStatus{
				{Source: labs.Source{ID: "s1", LabID: labID, Kind: labs.KindResearch, URL: "https://arxiv.org/abs/2405.00001"}},
			},
		},
		protocol: labs.Protocol{ResearchQuestion: "How stable are sulfide interfaces?", MinYear: 2020},
		pages:    []labs.Page{{URL: "https://arxiv.org/abs/2405.00001", Title: "Battery Interfaces", Status: 200, FetchedAt: &now}},
		qualityPages: []labs.QualityPage{
			{URL: "https://arxiv.org/abs/2405.00001", Hash: "hash-xyz", Decision: "index"},
		},
	}

	fr := &fakeProtocolResearch{
		owner: testUser.ID,
		labID: labID,
		works: works,
		flow:  research.BuildPRISMA(works, 1, 3, nil),
	}

	ff := &fakeProtocolFacts{
		graph: facts.EvidenceGraph{
			Claims:  []facts.GraphClaim{{ID: "c1", Claim: "Sulfide coatings improve stability."}},
			Sources: []facts.GraphSource{{URL: "https://arxiv.org/abs/2405.00001", Title: "Battery Interfaces", FactCount: 3}},
			Stats:   facts.GraphStats{Claims: 1, Sources: 1},
		},
	}

	fh := &fakeProtocolHypotheses{
		list: []hypotheses.Hypothesis{{ID: "h1", LabID: labID, Statement: "Coatings extend cycle life.", Status: hypotheses.StatusSupported}},
	}

	fm := &fakeProtocolMatrices{
		list: []matrices.Matrix{{ID: "m1", LabID: labID, Title: "Electrolytes", Status: matrices.StatusDone}},
	}

	mux := newProtocolMux(&protocolHandler{
		logger:     zap.NewNop().Sugar(),
		labs:       fl,
		research:   fr,
		facts:      ff,
		hypotheses: fh,
		matrices:   fm,
		now:        func() time.Time { return now },
	})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/audit-bundle", nil), testUser.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET audit-bundle: %d %s", rec.Code, rec.Body)
	}

	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Errorf("Content-Type = %q, want application/zip", ct)
	}

	wantDisp := `attachment; filename="arachne-audit-solid-state-batteries.zip"`
	if disp := rec.Header().Get("Content-Disposition"); disp != wantDisp {
		t.Errorf("Content-Disposition = %q, want %q", disp, wantDisp)
	}

	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}

	var gotNames []string
	var manifestRaw []byte

	for _, f := range zr.File {
		gotNames = append(gotNames, f.Name)
		if f.Name == "manifest.json" {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open manifest: %v", err)
			}
			manifestRaw, _ = io.ReadAll(rc)
			_ = rc.Close()
		}
	}

	wantNames := []string{
		"README.md",
		"bibliography.bib",
		"evidence-graph.json",
		"hypotheses.json",
		"hypotheses.md",
		"manifest.json",
		"matrices.json",
		"prisma.json",
		"protocol.json",
	}

	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("bundle entries = %v, want %v", gotNames, wantNames)
	}

	if !strings.Contains(string(manifestRaw), `"content_hash": "hash-xyz"`) {
		t.Errorf("manifest.json missing content_hash:\n%s", manifestRaw)
	}

	// Wrong owner -> 404.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/audit-bundle", nil), "other"))
	if rec.Code != http.StatusNotFound {
		t.Errorf("wrong owner audit-bundle: %d, want 404", rec.Code)
	}

	// Unavailable optional services do not fail the bundle.
	resilientMux := newProtocolMux(&protocolHandler{
		logger:     zap.NewNop().Sugar(),
		labs:       fl,
		research:   &fakeProtocolResearch{err: research.ErrUnavailable},
		hypotheses: &fakeProtocolHypotheses{err: hypotheses.ErrUnavailable},
		matrices:   &fakeProtocolMatrices{err: matrices.ErrUnavailable},
		now:        func() time.Time { return now },
	})

	rec = httptest.NewRecorder()
	resilientMux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/audit-bundle", nil), testUser.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("audit-bundle with unavailable optionals: %d %s", rec.Code, rec.Body)
	}

	// Unexpected DB error propagates 500.
	errMux := newProtocolMux(&protocolHandler{
		logger: zap.NewNop().Sugar(),
		labs:   &fakeProtocolLabs{err: errors.New("db down")},
	})

	rec = httptest.NewRecorder()
	errMux.ServeHTTP(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/audit-bundle", nil), testUser.ID))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("db error audit-bundle: %d, want 500", rec.Code)
	}
}
