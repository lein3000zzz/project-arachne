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
	"web-crawler/internal/answer"
	"web-crawler/internal/auth"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/research"
	"web-crawler/internal/retrieval"

	"go.uber.org/zap"
)

var _ HarnessAnswerer = (*answer.Service)(nil)

type fakeHarnessAnswerer struct {
	compareRes   answer.CompareResult
	decomposeRes answer.DecomposeResult
	err          error

	gotReq   answer.Request
	gotUser  auth.User
	gotLabID string
}

func (f *fakeHarnessAnswerer) Compare(ctx context.Context, req answer.Request) (answer.CompareResult, error) {
	f.gotReq = req
	f.gotUser, _ = auth.UserFrom(ctx)
	_, f.gotLabID = llm.UsageScopeFrom(ctx)

	if f.err != nil {
		return answer.CompareResult{}, f.err
	}

	return f.compareRes, nil
}

func (f *fakeHarnessAnswerer) Decompose(ctx context.Context, req answer.Request) (answer.DecomposeResult, error) {
	f.gotReq = req
	f.gotUser, _ = auth.UserFrom(ctx)
	_, f.gotLabID = llm.UsageScopeFrom(ctx)

	if f.err != nil {
		return answer.DecomposeResult{}, f.err
	}

	return f.decomposeRes, nil
}

type fakeHarnessTurns struct {
	held     int
	released int
	user     auth.User
}

func (t *fakeHarnessTurns) Hold(ctx context.Context) func() {
	t.held++
	t.user, _ = auth.UserFrom(ctx)

	return func() {
		t.released++
	}
}

type fakeHarnessResearch struct {
	ResearchService
	fits []research.Fit
}

func (r *fakeHarnessResearch) Coverage(context.Context, string, []string, string) ([]research.Fit, error) {
	return r.fits, nil
}

func newHarnessTestMux(h *harnessAnswerHandler) http.Handler {
	mux := http.NewServeMux()
	signIn := &authHandler{logger: zap.NewNop().Sugar(), auth: &fakeAuth{}}
	mux.Handle("POST /api/labs/{id}/compare", signIn.api(h.compare))
	mux.Handle("POST /api/labs/{id}/decompose", signIn.api(h.decompose))
	return mux
}

func TestHarnessCompareSuccessAndContextPropagation(t *testing.T) {
	labID := tid(42)
	share := 0.2
	svc := &fakeHarnessAnswerer{
		compareRes: answer.CompareResult{
			Question: "How do goroutines work?",
			Baseline: answer.CompareArm{Mode: answer.CompareModeBaseline, Answer: "Raw [1]."},
			Harness:  answer.CompareArm{Mode: answer.CompareModeHarness, Answer: "Verified [1].", VerifiedClaims: 1, SupportedClaims: 1},
			Diff:     answer.CompareDiff{VerifiedSupportRate: 1.0, Summary: "Harness verified 1/1 claims supported (100%), 0 conflicts, latency +5ms"},
		},
	}
	labSvc := &fakeLabs{}
	turns := &fakeHarnessTurns{}
	resSvc := &fakeHarnessResearch{
		fits: []research.Fit{{
			Researched: true,
			Subtopics:  []research.SubtopicFit{{Name: "Scheduling", Thin: true, Share: &share, In: 2}},
		}},
	}

	mux := newHarnessTestMux(&harnessAnswerHandler{
		logger:   zap.NewNop().Sugar(),
		service:  svc,
		labs:     labSvc,
		research: resSvc,
		turns:    turns,
		timeout:  5 * time.Second,
	})

	// Omitted lab_only defaults to true.
	req := httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/compare", strings.NewReader(`{"question":"  How do goroutines work?  "}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, signedIn(req))

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	var out answer.CompareResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	if out.Baseline.Mode != answer.CompareModeBaseline || out.Harness.Mode != answer.CompareModeHarness || out.Diff.VerifiedSupportRate != 1.0 {
		t.Errorf("unexpected response: %+v", out)
	}

	if labSvc.owner != testUser.ID || len(labSvc.labIDs) != 1 || labSvc.labIDs[0] != labID {
		t.Errorf("ownership check = owner:%q labs:%v", labSvc.owner, labSvc.labIDs)
	}

	if svc.gotUser.ID != testUser.ID || svc.gotLabID != labID {
		t.Errorf("context propagation: user=%+v labID=%q", svc.gotUser, svc.gotLabID)
	}

	if svc.gotReq.Query != "How do goroutines work?" || !svc.gotReq.LabOnly || svc.gotReq.OwnerID != testUser.ID || svc.gotReq.Mode != retrieval.ModeHybrid || len(svc.gotReq.LabURLs) != 1 {
		t.Errorf("answer request = %+v", svc.gotReq)
	}

	if !strings.Contains(svc.gotReq.Note, "Scheduling") {
		t.Errorf("expected coverage note to be forwarded, got %q", svc.gotReq.Note)
	}

	if turns.held != 1 || turns.released != 1 || turns.user.ID != testUser.ID {
		t.Errorf("turns = %+v", turns)
	}

	// Explicit lab_only: false is honored.
	req2 := httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/compare", strings.NewReader(`{"question":"How do goroutines work?","lab_only":false}`))
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, signedIn(req2))

	if rec2.Code != http.StatusOK || svc.gotReq.LabOnly {
		t.Errorf("lab_only=false: status=%d got LabOnly=%v", rec2.Code, svc.gotReq.LabOnly)
	}
}

func TestHarnessDecomposeSuccess(t *testing.T) {
	labID := tid(55)
	svc := &fakeHarnessAnswerer{
		decomposeRes: answer.DecomposeResult{
			Question:   "Compare Rust and Go?",
			Decomposed: true,
			Answer:     "Rust uses ownership [1], Go uses GC [2].",
			Hops: []answer.SubHop{
				{Index: 1, Question: "How does Rust manage memory?", Status: answer.HopSupported, VerifiedCount: 1, SupportedCount: 1},
				{Index: 2, Question: "How does Go manage memory?", Status: answer.HopSupported, VerifiedCount: 1, SupportedCount: 1},
			},
			Cited: []int{1, 2},
		},
	}

	mux := newHarnessTestMux(&harnessAnswerHandler{
		logger:  zap.NewNop().Sugar(),
		service: svc,
		labs:    &fakeLabs{},
	})

	req := httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/decompose", strings.NewReader(`{"question":"Compare Rust and Go?","lab_only":true}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, signedIn(req))

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	var out answer.DecomposeResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	if !out.Decomposed || len(out.Hops) != 2 || out.Hops[0].Status != answer.HopSupported {
		t.Errorf("unexpected decompose response: %+v", out)
	}

	if svc.gotLabID != labID || svc.gotUser.ID != testUser.ID || !svc.gotReq.LabOnly {
		t.Errorf("request propagation failed: labID=%q user=%+v req=%+v", svc.gotLabID, svc.gotUser, svc.gotReq)
	}
}

func TestHarnessValidationAuthAndOwnership(t *testing.T) {
	labID := tid(10)

	for _, endpoint := range []string{"compare", "decompose"} {
		t.Run(endpoint, func(t *testing.T) {
			mux := newHarnessTestMux(&harnessAnswerHandler{
				service: &fakeHarnessAnswerer{},
				labs:    &fakeLabs{},
			})

			// Unauthenticated -> 401.
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/"+endpoint, strings.NewReader(`{"question":"x"}`)))
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("unauthenticated: status %d, want 401", rec.Code)
			}

			// Malformed lab ID -> 404.
			rec = httptest.NewRecorder()
			mux.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs/not-a-uuid/"+endpoint, strings.NewReader(`{"question":"x"}`))))
			if rec.Code != http.StatusNotFound {
				t.Errorf("bad lab id: status %d, want 404", rec.Code)
			}

			// Bad JSON / unknown field / empty question -> 400.
			for _, body := range []string{`{invalid`, `{"question":"x","extra":1}`, `{"question":"   "}`, `{}`} {
				rec = httptest.NewRecorder()
				mux.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/"+endpoint, strings.NewReader(body))))
				if rec.Code != http.StatusBadRequest {
					t.Errorf("body %s: status %d, want 400", body, rec.Code)
				}
			}

			// Unowned / missing lab -> 404.
			unownedMux := newHarnessTestMux(&harnessAnswerHandler{
				service: &fakeHarnessAnswerer{},
				labs:    &fakeLabs{err: labs.ErrNotFound},
			})
			rec = httptest.NewRecorder()
			unownedMux.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/"+endpoint, strings.NewReader(`{"question":"x"}`))))
			if rec.Code != http.StatusNotFound {
				t.Errorf("unowned lab: status %d, want 404", rec.Code)
			}

			// Nil service / nil labs -> 503.
			for _, h := range []*harnessAnswerHandler{
				{service: nil, labs: &fakeLabs{}},
				{service: &fakeHarnessAnswerer{}, labs: nil},
			} {
				rec = httptest.NewRecorder()
				newHarnessTestMux(h).ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/"+endpoint, strings.NewReader(`{"question":"x"}`))))
				if rec.Code != http.StatusServiceUnavailable {
					t.Errorf("nil dependency: status %d, want 503", rec.Code)
				}
			}
		})
	}
}

func TestHarnessErrorMapping(t *testing.T) {
	labID := tid(99)

	cases := []struct {
		err  error
		want int
	}{
		{answer.ErrNoSources, http.StatusNotFound},
		{llm.ErrNoModel, http.StatusServiceUnavailable},
		{llm.ErrQuota, http.StatusPaymentRequired},
		{llm.ErrRateLimit, http.StatusTooManyRequests},
		{llm.ErrBudgetExceeded, http.StatusTooManyRequests},
		{llm.ErrAuth, http.StatusBadGateway},
		{retrieval.ErrEmptyQuery, http.StatusBadRequest},
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
		{errors.New("boom"), http.StatusInternalServerError},
	}

	for _, tc := range cases {
		mux := newHarnessTestMux(&harnessAnswerHandler{
			service: &fakeHarnessAnswerer{err: tc.err},
			labs:    &fakeLabs{},
		})

		for _, endpoint := range []string{"compare", "decompose"} {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodPost, "/api/labs/"+labID+"/"+endpoint, strings.NewReader(`{"question":"test"}`))))
			if rec.Code != tc.want {
				t.Errorf("%s err=%v: status %d, want %d (body=%s)", endpoint, tc.err, rec.Code, tc.want, rec.Body.String())
			}
		}
	}
}
