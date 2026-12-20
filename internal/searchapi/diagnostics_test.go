package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"web-crawler/internal/diagnostics"
	"web-crawler/internal/labs"

	"go.uber.org/zap"
)

var _ DiagnosticsService = (*diagnostics.Service)(nil)

type fakeDiagnostics struct {
	owner string
	lab   string
	query diagnostics.ProvenanceQuery
	rep   diagnostics.HealthReport
	chain diagnostics.ProvenanceChain
	err   error
}

func (f *fakeDiagnostics) Health(_ context.Context, ownerID, labID string) (diagnostics.HealthReport, error) {
	f.owner, f.lab = ownerID, labID
	return f.rep, f.err
}

func (f *fakeDiagnostics) Provenance(_ context.Context, ownerID, labID string, q diagnostics.ProvenanceQuery) (diagnostics.ProvenanceChain, error) {
	f.owner, f.lab, f.query = ownerID, labID, q
	return f.chain, f.err
}

func (f *fakeDiagnostics) OwnerProvenance(_ context.Context, ownerID string, q diagnostics.ProvenanceQuery) (diagnostics.ProvenanceChain, error) {
	f.owner, f.lab, f.query = ownerID, "", q
	return f.chain, f.err
}

func newDiagnosticsMux(svc DiagnosticsService, labSvc LabService) http.Handler {
	logger := zap.NewNop().Sugar()
	signIn := &authHandler{logger: logger, auth: &fakeAuth{}}
	labsAPI := &labsHandler{logger: logger, service: labSvc}
	diagAPI := &diagnosticsHandler{service: svc, labs: labsAPI}

	mux := http.NewServeMux()
	mux.Handle("GET /api/labs/{id}/health", signIn.api(diagAPI.health))
	mux.Handle("GET /api/labs/{id}/provenance", signIn.api(diagAPI.provenance))
	mux.Handle("GET /api/brain/provenance", signIn.api(diagAPI.brainProvenance))
	return mux
}

func TestDiagnosticsHealthEndpoint(t *testing.T) {
	labID := tid(12)
	fakeLabsSvc := &fakeLabs{}
	fakeDiag := &fakeDiagnostics{
		rep: diagnostics.HealthReport{
			Health: diagnostics.CorpusHealth{
				TotalPages:         4,
				IndependentTexts:   2,
				CopyInflationRatio: 2.0,
				TotalClaims:        3,
				DomainDiversity:    diagnostics.DomainDiversity{UniqueDomains: 2, TopDomains: []diagnostics.BucketCount{}},
				LanguageDiversity:  diagnostics.LanguageDiversity{Breakdown: []diagnostics.BucketCount{}},
				Temporal:           diagnostics.TemporalHealth{YearHistogram: []diagnostics.YearCount{}},
				ReviewAudit:        diagnostics.ReviewAudit{Kept: 4, RejectedByReason: []diagnostics.BucketCount{}},
				Warnings:           []diagnostics.HealthWarning{{Code: "high_copy_inflation", Severity: "high", Message: "copy inflation", Action: "add_sources"}},
			},
			Fragility: diagnostics.FragilityReport{
				SinglePointOfFailureCount: 1,
				TotalSourcesEvaluated:     4,
				Sources: []diagnostics.SourceFragility{
					{URL: "https://a.dev/1", SoleClaims: 2, FragilityScore: 4, RiskLevel: "medium"},
				},
			},
		},
	}

	h := newDiagnosticsMux(fakeDiag, fakeLabsSvc)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/health", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET health: status %d: %s", rec.Code, rec.Body)
	}

	if fakeLabsSvc.owner != testUser.ID || len(fakeLabsSvc.labIDs) != 1 || fakeLabsSvc.labIDs[0] != labID {
		t.Errorf("lab ownership check not called properly: owner=%q labs=%v", fakeLabsSvc.owner, fakeLabsSvc.labIDs)
	}
	if fakeDiag.owner != testUser.ID || fakeDiag.lab != labID {
		t.Errorf("diagnostics called with owner=%q lab=%q", fakeDiag.owner, fakeDiag.lab)
	}

	var got diagnostics.HealthReport
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Health.TotalPages != 4 || got.Health.CopyInflationRatio != 2.0 || got.Fragility.SinglePointOfFailureCount != 1 {
		t.Errorf("decoded health report = %+v", got)
	}

	// Unauthenticated -> 401
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/health", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated health: %d, want 401", rec.Code)
	}

	// Malformed lab ID -> 404
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/not-a-uuid/health", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("bad lab id health: %d, want 404", rec.Code)
	}

	// Unowned lab -> 404
	unowned := newDiagnosticsMux(fakeDiag, &fakeLabs{err: labs.ErrNotFound})
	rec = httptest.NewRecorder()
	unowned.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/health", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unowned lab health: %d, want 404", rec.Code)
	}

	// Nil service -> 503
	nilSvc := newDiagnosticsMux(nil, &fakeLabs{})
	rec = httptest.NewRecorder()
	nilSvc.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/health", nil)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil diagnostics health: %d, want 503", rec.Code)
	}
}

func TestDiagnosticsProvenanceEndpoint(t *testing.T) {
	labID := tid(15)
	factID := tid(99)
	fakeLabsSvc := &fakeLabs{}
	fakeDiag := &fakeDiagnostics{
		chain: diagnostics.ProvenanceChain{
			Claim: diagnostics.ProvenanceClaim{
				FactID:           factID,
				Claim:            "Salinity rose 12%.",
				IndependentTexts: 2,
				RawPages:         3,
				CrossLanguage:    true,
			},
			SupportCluster: []diagnostics.SupportClusterItem{
				{URL: "https://a.dev/1", Domain: "a.dev", Quote: "Salinity rose 12%.", DuplicateURLs: []string{}},
			},
			Contradictions: []diagnostics.ContradictionItem{},
			DownstreamImpact: diagnostics.DownstreamImpact{
				Hypotheses: []diagnostics.HypothesisImpact{},
				Artifacts:  []diagnostics.ArtifactImpact{},
			},
			EpistemicStatus: diagnostics.EpistemicVerdict{
				Status:      diagnostics.EpistemicCorroboratedCrossLang,
				Explanation: "Corroborated across 2 independent texts in 2 languages.",
			},
		},
	}

	h := newDiagnosticsMux(fakeDiag, fakeLabsSvc)

	// Lookup by fact_id
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/provenance?fact_id="+factID, nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET provenance by fact_id: status %d: %s", rec.Code, rec.Body)
	}
	if fakeDiag.query.FactID != factID || fakeDiag.owner != testUser.ID || fakeDiag.lab != labID {
		t.Errorf("unexpected provenance call: owner=%q lab=%q query=%+v", fakeDiag.owner, fakeDiag.lab, fakeDiag.query)
	}

	var got diagnostics.ProvenanceChain
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Claim.FactID != factID || got.EpistemicStatus.Status != diagnostics.EpistemicCorroboratedCrossLang {
		t.Errorf("decoded provenance = %+v", got)
	}

	// Lookup by url + quote
	q := url.Values{"url": {"https://a.dev/1"}, "quote": {"Salinity rose 12%."}}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/provenance?"+q.Encode(), nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET provenance by url+quote: status %d: %s", rec.Code, rec.Body)
	}
	if fakeDiag.query.URL != "https://a.dev/1" || fakeDiag.query.Quote != "Salinity rose 12%." {
		t.Errorf("url+quote query = %+v", fakeDiag.query)
	}

	// Missing query params -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/provenance", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing params: %d, want 400", rec.Code)
	}

	// Malformed fact_id -> 404
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/provenance?fact_id=not-a-uuid", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("malformed fact_id: %d, want 404", rec.Code)
	}

	// Service ErrNotFound -> 404
	fakeDiag.err = diagnostics.ErrNotFound
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/provenance?fact_id="+factID, nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("not found fact: %d, want 404", rec.Code)
	}

	// Service ErrInvalid -> 400
	fakeDiag.err = diagnostics.ErrInvalid
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/provenance?url=https://a.dev/1", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid provenance: %d, want 400", rec.Code)
	}

	// Unowned lab -> 404
	fakeDiag.err = nil
	unowned := newDiagnosticsMux(fakeDiag, &fakeLabs{err: labs.ErrNotFound})
	rec = httptest.NewRecorder()
	unowned.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/provenance?fact_id="+factID, nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unowned lab provenance: %d, want 404", rec.Code)
	}

	// Unauthenticated -> 401
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/provenance?fact_id="+factID, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated provenance: %d, want 401", rec.Code)
	}

	// Nil service -> 503
	nilSvc := newDiagnosticsMux(nil, &fakeLabs{})
	rec = httptest.NewRecorder()
	nilSvc.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/labs/"+labID+"/provenance?fact_id="+factID, nil)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil diagnostics provenance: %d, want 503", rec.Code)
	}
}

func TestBrainProvenanceEndpoint(t *testing.T) {
	factID := tid(77)
	fakeDiag := &fakeDiagnostics{
		chain: diagnostics.ProvenanceChain{
			Claim: diagnostics.ProvenanceClaim{
				FactID:           factID,
				Claim:            "Raft elects a single leader per term.",
				IndependentTexts: 2,
				RawPages:         2,
			},
			SupportCluster: []diagnostics.SupportClusterItem{
				{URL: "https://raft.github.io/paper", Domain: "raft.github.io", Quote: "At most one leader can be elected in a given term.", DuplicateURLs: []string{}},
			},
			Contradictions: []diagnostics.ContradictionItem{},
			DownstreamImpact: diagnostics.DownstreamImpact{
				Hypotheses: []diagnostics.HypothesisImpact{},
				Artifacts:  []diagnostics.ArtifactImpact{},
			},
			EpistemicStatus: diagnostics.EpistemicVerdict{
				Status:      diagnostics.EpistemicCorroborated,
				Explanation: "Corroborated by 2 independent texts across 2 pages.",
			},
		},
	}

	h := newDiagnosticsMux(fakeDiag, nil)

	// Lookup by fact_id
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/provenance?fact_id="+factID, nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET brain provenance by fact_id: status %d: %s", rec.Code, rec.Body)
	}
	if fakeDiag.owner != testUser.ID || fakeDiag.query.FactID != factID {
		t.Errorf("unexpected OwnerProvenance call: owner=%q query=%+v", fakeDiag.owner, fakeDiag.query)
	}

	var got diagnostics.ProvenanceChain
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Claim.FactID != factID || got.EpistemicStatus.Status != diagnostics.EpistemicCorroborated {
		t.Errorf("decoded brain provenance = %+v", got)
	}

	// Lookup by url + quote
	q := url.Values{"url": {"https://raft.github.io/paper"}, "quote": {"At most one leader"}}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/provenance?"+q.Encode(), nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET brain provenance by url+quote: status %d: %s", rec.Code, rec.Body)
	}
	if fakeDiag.query.URL != "https://raft.github.io/paper" || fakeDiag.query.Quote != "At most one leader" {
		t.Errorf("url+quote query = %+v", fakeDiag.query)
	}

	// Missing query params -> 400
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/provenance", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing params: %d, want 400", rec.Code)
	}

	// Malformed fact_id -> 404
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/provenance?fact_id=not-a-uuid", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("malformed fact_id: %d, want 404", rec.Code)
	}

	// Service ErrNotFound -> 404
	fakeDiag.err = diagnostics.ErrNotFound
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/provenance?url=https://unknown.dev/", nil)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("not found: %d, want 404", rec.Code)
	}

	// Service ErrInvalid -> 400
	fakeDiag.err = diagnostics.ErrInvalid
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/provenance?url=https://a.dev/", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid: %d, want 400", rec.Code)
	}

	// Timeout -> 504
	fakeDiag.err = context.DeadlineExceeded
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/provenance?url=https://a.dev/", nil)))
	if rec.Code != http.StatusGatewayTimeout {
		t.Errorf("timeout: %d, want 504", rec.Code)
	}

	// Internal error -> 500
	fakeDiag.err = errors.New("boom")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/provenance?url=https://a.dev/", nil)))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("internal error: %d, want 500", rec.Code)
	}

	// Unauthenticated -> 401
	fakeDiag.err = nil
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/brain/provenance?fact_id="+factID, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated: %d, want 401", rec.Code)
	}

	// Nil service -> 503
	nilSvc := newDiagnosticsMux(nil, nil)
	rec = httptest.NewRecorder()
	nilSvc.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/provenance?fact_id="+factID, nil)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil diagnostics: %d, want 503", rec.Code)
	}
}
