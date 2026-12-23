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
	"web-crawler/internal/harness"
)

var _ HarnessService = (*harness.Service)(nil)

type fakeHarnessService struct {
	brief      harness.Brief
	claimRes   harness.ClaimGateResult
	conceptRes harness.ConceptGateResult
	synthRes   harness.SynthesisGateResult
	err        error
	lastUserID string
	lastBrief  harness.BriefRequest
	lastClaims harness.ClaimSubmission
	lastSynth  harness.SynthesisSubmission

	lastConcepts harness.ConceptSubmission
}

func (f *fakeHarnessService) SubmitConcepts(_ context.Context, userID string, sub harness.ConceptSubmission) (harness.ConceptGateResult, error) {
	f.lastUserID = userID
	f.lastConcepts = sub
	return f.conceptRes, f.err
}

func (f *fakeHarnessService) BuildBrief(_ context.Context, userID string, req harness.BriefRequest) (harness.Brief, error) {
	f.lastUserID = userID
	f.lastBrief = req
	if f.err != nil {
		return harness.Brief{}, f.err
	}
	return f.brief, nil
}

func (f *fakeHarnessService) SubmitClaims(_ context.Context, userID string, sub harness.ClaimSubmission) (harness.ClaimGateResult, error) {
	f.lastUserID = userID
	f.lastClaims = sub
	if f.err != nil {
		return harness.ClaimGateResult{}, f.err
	}
	return f.claimRes, nil
}

func (f *fakeHarnessService) SubmitSynthesis(_ context.Context, userID string, sub harness.SynthesisSubmission) (harness.SynthesisGateResult, error) {
	f.lastUserID = userID
	f.lastSynth = sub
	if f.err != nil {
		return harness.SynthesisGateResult{}, f.err
	}
	return f.synthRes, nil
}

func TestHarnessAPIAuthUnavailableAndErrorMapping(t *testing.T) {
	// Service nil -> 503 when authenticated.
	hNil := newTestHandler(Services{}, testConfig())
	for _, path := range []string{"/api/harness/brief", "/api/harness/claims", "/api/harness/synthesis"} {
		// Unauthenticated -> 401.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		hNil.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauthenticated: expected 401, got %d", path, rec.Code)
		}

		// Authenticated, nil service -> 503.
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		hNil.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s nil service: expected 503, got %d (%s)", path, rec.Code, rec.Body.String())
		}
	}

	// Malformed JSON -> 400.
	svc := &fakeHarnessService{}
	h := newTestHandler(Services{Harness: svc}, testConfig())
	for _, path := range []string{"/api/harness/brief", "/api/harness/claims", "/api/harness/synthesis"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{invalid`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s bad json: expected 400, got %d", path, rec.Code)
		}
	}

	// Error mapping checks.
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"invalid", harness.ErrInvalid, http.StatusBadRequest},
		{"not found", harness.ErrNotFound, http.StatusNotFound},
		{"unavailable", harness.ErrUnavailable, http.StatusServiceUnavailable},
		{"timeout", context.DeadlineExceeded, http.StatusGatewayTimeout},
		{"internal", errors.New("boom"), http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc.err = tc.err
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/harness/brief", strings.NewReader(`{"query":"test"}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			h.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("expected %d, got %d (%s)", tc.status, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestHarnessAPIEndpointsSuccess(t *testing.T) {
	now := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)
	svc := &fakeHarnessService{
		brief: harness.Brief{
			Query:           "solid state electrolytes",
			ScopeSummary:    "#battery · 2 sources",
			ResolvedSources: 2,
			Snippets: []harness.BriefSnippet{{
				URL:    "https://example.org/paper",
				Title:  "Electrolyte Review",
				Domain: "example.org",
				Text:   "Sulfide electrolytes exceed 10 mS/cm.",
				Score:  0.031,
			}},
			Facts:       []harness.BriefFact{},
			Conflicts:   []harness.BriefConflict{},
			GeneratedAt: now,
		},
		claimRes: harness.ClaimGateResult{
			Accepted: 1,
			Rejected: 0,
			Decisions: []harness.ClaimDecision{{
				Index:         0,
				URL:           "https://example.org/paper",
				Claim:         "Sulfide electrolytes exceed 10 mS/cm.",
				Accepted:      true,
				VerifiedQuote: "Sulfide electrolytes exceed 10 mS/cm.",
				FactID:        "fact-42",
			}},
		},
		synthRes: harness.SynthesisGateResult{
			Accepted:      true,
			Kind:          harness.SynthesisKindThreadTurn,
			TargetID:      tid(50),
			TurnID:        tid(51),
			GroundedURLs:  []string{"https://example.org/paper"},
			InvalidURLs:   []string{},
			CitationCount: 1,
			GroundedRate:  1.0,
			Stamp: harness.EpistemicStamp{
				DriverName:       "driver-1",
				Model:            "m1",
				CitedSources:     1,
				GroundedRate:     1.0,
				IndependentTexts: 1,
				VerifiedAt:       now,
			},
		},
	}

	h := newTestHandler(Services{Harness: svc}, testConfig())

	// 1. POST /api/harness/brief
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/harness/brief", strings.NewReader(`{"query":"solid state electrolytes","include_tags":["battery"],"limit":5}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("brief: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var gotBrief harness.Brief
	if err := json.Unmarshal(rec.Body.Bytes(), &gotBrief); err != nil {
		t.Fatalf("decode brief: %v", err)
	}
	if gotBrief.Query != "solid state electrolytes" || len(gotBrief.Snippets) != 1 || svc.lastUserID != testUser.ID {
		t.Fatalf("unexpected brief response: %+v (user=%q)", gotBrief, svc.lastUserID)
	}

	// 2. POST /api/harness/claims
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/harness/claims", strings.NewReader(`{"agent_name":"driver-1","model":"m1","claims":[{"url":"https://example.org/paper","claim":"Sulfide electrolytes exceed 10 mS/cm.","quote":"Sulfide electrolytes exceed 10 mS/cm."}]}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("claims: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var gotClaims harness.ClaimGateResult
	if err := json.Unmarshal(rec.Body.Bytes(), &gotClaims); err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	if gotClaims.Accepted != 1 || len(gotClaims.Decisions) != 1 || gotClaims.Decisions[0].FactID != "fact-42" {
		t.Fatalf("unexpected claims response: %+v", gotClaims)
	}

	// 3. POST /api/harness/synthesis
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/harness/synthesis", strings.NewReader(`{"kind":"thread_turn","target_id":"`+tid(50)+`","question":"Summary","body":"Conductivity exceeds 10 mS/cm [1].","cited_urls":["https://example.org/paper"],"agent_name":"driver-1","model":"m1"}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("synthesis: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var gotSynth harness.SynthesisGateResult
	if err := json.Unmarshal(rec.Body.Bytes(), &gotSynth); err != nil {
		t.Fatalf("decode synthesis: %v", err)
	}
	if !gotSynth.Accepted || gotSynth.TurnID != tid(51) || gotSynth.GroundedRate != 1.0 {
		t.Fatalf("unexpected synthesis response: %+v", gotSynth)
	}
}
