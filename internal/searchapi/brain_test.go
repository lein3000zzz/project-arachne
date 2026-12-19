package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/brain"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

var _ BrainService = (*brain.Service)(nil)

type fakeBrainService struct {
	topics      []brain.TopicSummary
	resolution  brain.ScopeResolution
	err         error
	tagErr      error
	untagErr    error
	lastOwner   string
	lastFilter  brain.ScopeFilter
	lastTopicID uuid.UUID
	lastPageURL string
	lastBy      string
}

func (f *fakeBrainService) ListTopics(_ context.Context, ownerID string) ([]brain.TopicSummary, error) {
	f.lastOwner = ownerID
	if f.err != nil {
		return nil, f.err
	}
	return f.topics, nil
}

func (f *fakeBrainService) Resolve(_ context.Context, ownerID string, filter brain.ScopeFilter) (brain.ScopeResolution, error) {
	f.lastOwner = ownerID
	f.lastFilter = filter
	if f.err != nil {
		return brain.ScopeResolution{}, f.err
	}
	return f.resolution, nil
}

func (f *fakeBrainService) TagPage(_ context.Context, ownerID string, topicID uuid.UUID, pageURL, assignedBy string) error {
	f.lastOwner = ownerID
	f.lastTopicID = topicID
	f.lastPageURL = pageURL
	f.lastBy = assignedBy
	if f.tagErr != nil {
		return f.tagErr
	}
	return f.err
}

func (f *fakeBrainService) UntagPage(_ context.Context, ownerID string, topicID uuid.UUID, pageURL string) error {
	f.lastOwner = ownerID
	f.lastTopicID = topicID
	f.lastPageURL = pageURL
	if f.untagErr != nil {
		return f.untagErr
	}
	return f.err
}

func (f *fakeBrainService) TopicsForPage(_ context.Context, ownerID string, pageURL string) ([]brain.TopicSummary, error) {
	f.lastOwner = ownerID
	f.lastPageURL = pageURL
	if f.err != nil {
		return nil, f.err
	}
	return f.topics, nil
}

type fakeBrainAnswerer struct {
	res    answer.Result
	err    error
	calls  int
	gotReq answer.Request
}

func (f *fakeBrainAnswerer) Answer(_ context.Context, req answer.Request, _ answer.Events) (answer.Result, error) {
	f.calls++
	f.gotReq = req
	if f.err != nil {
		return answer.Result{}, f.err
	}
	return f.res, nil
}

func (f *fakeBrainAnswerer) Verify(_ context.Context, _ answer.Result, _ answer.VerifyEvents) (answer.Verification, error) {
	return answer.Verification{}, nil
}

func (f *fakeBrainAnswerer) Verifying() bool { return false }

type fakeBrainSearcher struct {
	results []retrieval.Result
	err     error
	calls   int
	gotReq  retrieval.Request
}

func (f *fakeBrainSearcher) Search(_ context.Context, req retrieval.Request) ([]retrieval.Result, error) {
	f.calls++
	f.gotReq = req
	if f.err != nil {
		return nil, f.err
	}
	return f.results, nil
}

func newBrainTestMux(h *brainHandler) http.Handler {
	mux := http.NewServeMux()
	signIn := &authHandler{logger: zap.NewNop().Sugar(), auth: &fakeAuth{}}
	mux.Handle("GET /api/brain/topics", signIn.api(h.topics))
	mux.Handle("POST /api/brain/scope/preview", signIn.api(h.previewScope))
	mux.Handle("POST /api/brain/ask", signIn.api(h.ask))
	mux.Handle("POST /api/brain/search", signIn.api(h.search))
	mux.Handle("POST /api/brain/topics/{id}/pages", signIn.api(h.tagPage))
	mux.Handle("DELETE /api/brain/topics/{id}/pages", signIn.api(h.untagPage))
	return mux
}

func TestBrainTopicsAndAuth(t *testing.T) {
	id1 := uuid.MustParse(tid(11))
	svc := &fakeBrainService{
		topics: []brain.TopicSummary{
			{
				ID:             id1,
				Name:           "Solid-State Batteries",
				Slug:           "solid-state-batteries",
				Description:    "Electrolyte conductivity",
				IntentPreset:   "research",
				PageCount:      12,
				ClaimCount:     48,
				ContestedCount: 3,
				NewestYear:     2025,
				UpdatedAt:      time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			},
		},
	}

	mux := newBrainTestMux(&brainHandler{service: svc})

	// Unauthenticated -> 401.
	rec := do(mux, httptest.NewRequest(http.MethodGet, "/api/brain/topics", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}

	// Authenticated -> 200.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/topics", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}

	var out struct {
		Topics []brain.TopicSummary `json:"topics"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Topics) != 1 || out.Topics[0].ID != id1 || out.Topics[0].ContestedCount != 3 || svc.lastOwner != testUser.ID {
		t.Fatalf("unexpected topics response: %+v owner=%q", out.Topics, svc.lastOwner)
	}
}

func TestBrainPreviewScope(t *testing.T) {
	id1 := uuid.MustParse(tid(11))
	id2 := uuid.MustParse(tid(12))
	svc := &fakeBrainService{
		resolution: brain.ScopeResolution{
			PageURLs:             []string{"https://a.example"},
			Scoped:               true,
			IncludeCount:         1,
			ExcludeCount:         1,
			Match:                brain.MatchAll,
			MatchingPages:        1,
			ExcludedOverlapPages: 2,
			MatchingClaims:       9,
			Summary:              "1 topic, excluding 1 (2 overlapping removed) · 1 source, 9 claims",
		},
	}

	mux := newBrainTestMux(&brainHandler{service: svc})

	body := `{"include":["` + id1.String() + `"],"exclude":["` + id2.String() + `"],"match":"all"}`
	rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/scope/preview", strings.NewReader(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}

	var got brain.ScopeResolution
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Scoped || got.ExcludedOverlapPages != 2 || got.MatchingClaims != 9 {
		t.Fatalf("unexpected preview: %+v", got)
	}
	if !slices.Equal(svc.lastFilter.Include, []uuid.UUID{id1}) || !slices.Equal(svc.lastFilter.Exclude, []uuid.UUID{id2}) || svc.lastFilter.Match != brain.MatchAll {
		t.Fatalf("unexpected filter forwarded: %+v", svc.lastFilter)
	}

	// Bad match -> 400.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/scope/preview", strings.NewReader(`{"match":"invalid"}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid match status = %d, want 400", rec.Code)
	}

	// Unowned topic -> 404.
	svc.err = brain.ErrNotFound
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/scope/preview", strings.NewReader(`{}`))))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("not found status = %d, want 404", rec.Code)
	}
}

func TestBrainAskModesAndZeroSourceShortCircuit(t *testing.T) {
	id1 := uuid.MustParse(tid(21))
	id2 := uuid.MustParse(tid(22))

	t.Run("answer mode", func(t *testing.T) {
		svc := &fakeBrainService{
			resolution: brain.ScopeResolution{
				PageURLs:      []string{"https://a.example", "https://b.example"},
				Scoped:        true,
				IncludeCount:  1,
				Match:         brain.MatchAny,
				MatchingPages: 2,
			},
		}
		ans := &fakeBrainAnswerer{res: answer.Result{Answer: "Grounded answer [1].", Cited: []int{1}}}
		turns := &fakeHarnessTurns{}

		mux := newBrainTestMux(&brainHandler{service: svc, answerer: ans, turns: turns})
		body := `{"question":"What is the conductivity?","include":["` + id1.String() + `"]}`
		rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/ask", strings.NewReader(body))))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}

		var out struct {
			Scope  brain.ScopeResolution `json:"scope"`
			Mode   string                `json:"mode"`
			Empty  bool                  `json:"empty"`
			Result answer.Result         `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Mode != brainAskModeAnswer || out.Empty || out.Result.Answer != "Grounded answer [1]." {
			t.Fatalf("unexpected ask response: %+v", out)
		}
		if ans.calls != 1 || !ans.gotReq.LabOnly || !slices.Equal(ans.gotReq.LabURLs, []string{"https://a.example", "https://b.example"}) {
			t.Fatalf("answer request = %+v calls=%d", ans.gotReq, ans.calls)
		}
		if turns.held != 1 || turns.released != 1 {
			t.Fatalf("turns = %+v", turns)
		}
	})

	t.Run("compare and decompose modes", func(t *testing.T) {
		svc := &fakeBrainService{
			resolution: brain.ScopeResolution{
				PageURLs:      []string{"https://a.example"},
				Scoped:        true,
				IncludeCount:  1,
				Match:         brain.MatchAny,
				MatchingPages: 1,
			},
		}
		harness := &fakeHarnessAnswerer{
			compareRes:   answer.CompareResult{Question: "Q", Diff: answer.CompareDiff{VerifiedSupportRate: 1}},
			decomposeRes: answer.DecomposeResult{Question: "Q", Decomposed: true, Answer: "Synth [1]."},
		}
		mux := newBrainTestMux(&brainHandler{service: svc, harness: harness})

		rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/ask",
			strings.NewReader(`{"question":"Q","include":["`+id1.String()+`"],"mode":"compare"}`))))
		if rec.Code != http.StatusOK {
			t.Fatalf("compare status = %d: %s", rec.Code, rec.Body)
		}
		if harness.gotLabID != id1.String() || !harness.gotReq.LabOnly {
			t.Fatalf("compare context/req: labID=%q req=%+v", harness.gotLabID, harness.gotReq)
		}

		rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/ask",
			strings.NewReader(`{"question":"Q","include":["`+id1.String()+`","`+id2.String()+`"],"mode":"decompose"}`))))
		if rec.Code != http.StatusOK {
			t.Fatalf("decompose status = %d: %s", rec.Code, rec.Body)
		}
		var out struct {
			Mode   string                 `json:"mode"`
			Result answer.DecomposeResult `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Mode != brainAskModeDecompose || !out.Result.Decomposed {
			t.Fatalf("unexpected decompose response: %+v", out)
		}
	})

	t.Run("zero matching sources short-circuits without calling LLM", func(t *testing.T) {
		svc := &fakeBrainService{
			resolution: brain.ScopeResolution{
				PageURLs:             []string{},
				Scoped:               true,
				IncludeCount:         1,
				ExcludeCount:         1,
				Match:                brain.MatchAny,
				MatchingPages:        0,
				ExcludedOverlapPages: 3,
				Summary:              "1 topic, excluding 1 (3 overlapping removed) · 0 sources",
			},
		}
		ans := &fakeBrainAnswerer{err: errors.New("LLM must not be called")}
		turns := &fakeHarnessTurns{}
		mux := newBrainTestMux(&brainHandler{service: svc, answerer: ans, turns: turns})

		rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/ask",
			strings.NewReader(`{"question":"Anything?","include":["`+id1.String()+`"],"exclude":["`+id1.String()+`"]}`))))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}
		if ans.calls != 0 || turns.held != 0 {
			t.Fatalf("expected LLM and turns not to be called, got ans.calls=%d turns.held=%d", ans.calls, turns.held)
		}

		var out brainAskResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !out.Empty || out.Result != nil || out.Scope.MatchingPages != 0 || !strings.Contains(out.Message, "no matching sources") {
			t.Fatalf("unexpected empty scope response: %+v", out)
		}
	})

	t.Run("validation and error mapping", func(t *testing.T) {
		svc := &fakeBrainService{
			resolution: brain.ScopeResolution{PageURLs: []string{"https://a.example"}, Scoped: true, MatchingPages: 1},
		}
		mux := newBrainTestMux(&brainHandler{
			service:  svc,
			answerer: &fakeBrainAnswerer{err: llm.ErrQuota},
		})

		// Empty question -> 400.
		rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/ask", strings.NewReader(`{"question":"  "}`))))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("empty question status = %d, want 400", rec.Code)
		}

		// Invalid mode -> 400.
		rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/ask", strings.NewReader(`{"question":"x","mode":"bogus"}`))))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid mode status = %d, want 400", rec.Code)
		}

		// LLM quota error -> 402.
		rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/ask", strings.NewReader(`{"question":"x"}`))))
		if rec.Code != http.StatusPaymentRequired {
			t.Fatalf("quota error status = %d, want 402", rec.Code)
		}

		// Missing answerer -> 503.
		noAnsMux := newBrainTestMux(&brainHandler{service: svc})
		rec = do(noAnsMux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/ask", strings.NewReader(`{"question":"x"}`))))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil answerer status = %d, want 503", rec.Code)
		}
	})
}

func TestBrainSearch(t *testing.T) {
	id1 := uuid.MustParse(tid(31))

	t.Run("scoped hybrid search filters by resolved URLs", func(t *testing.T) {
		svc := &fakeBrainService{
			resolution: brain.ScopeResolution{
				PageURLs:      []string{"https://a.example"},
				Scoped:        true,
				IncludeCount:  1,
				MatchingPages: 1,
			},
		}
		searcher := &fakeBrainSearcher{
			results: []retrieval.Result{{URL: "https://a.example", Title: "Alpha", Score: 0.9}},
		}
		mux := newBrainTestMux(&brainHandler{service: svc, searcher: searcher, defaultLimit: 10, maxLimit: 50})

		body := `{"q":"electrolyte","include":["` + id1.String() + `"],"limit":5}`
		rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/search", strings.NewReader(body))))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}

		var out brainSearchResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Results) != 1 || out.Results[0].URL != "https://a.example" {
			t.Fatalf("unexpected results: %+v", out.Results)
		}
		if searcher.gotReq.Mode != retrieval.ModeHybrid || searcher.gotReq.Limit != 5 || !slices.Equal(searcher.gotReq.URLs, []string{"https://a.example"}) {
			t.Fatalf("unexpected search req: %+v", searcher.gotReq)
		}
	})

	t.Run("unscoped search does not restrict URLs", func(t *testing.T) {
		svc := &fakeBrainService{
			resolution: brain.ScopeResolution{
				PageURLs:      []string{"https://a.example"},
				Scoped:        false,
				MatchingPages: 1,
			},
		}
		searcher := &fakeBrainSearcher{results: []retrieval.Result{}}
		mux := newBrainTestMux(&brainHandler{service: svc, searcher: searcher})

		rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/search", strings.NewReader(`{"q":"electrolyte"}`))))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}
		if searcher.gotReq.URLs != nil || searcher.gotReq.Limit != defaultBrainSearchLimit {
			t.Fatalf("unexpected unscoped search req: %+v", searcher.gotReq)
		}
	})

	t.Run("scoped empty search short-circuits without calling searcher", func(t *testing.T) {
		svc := &fakeBrainService{
			resolution: brain.ScopeResolution{PageURLs: []string{}, Scoped: true, MatchingPages: 0},
		}
		searcher := &fakeBrainSearcher{err: errors.New("should not be called")}
		mux := newBrainTestMux(&brainHandler{service: svc, searcher: searcher})

		rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/search", strings.NewReader(`{"q":"test"}`))))
		if rec.Code != http.StatusOK || searcher.calls != 0 {
			t.Fatalf("status=%d calls=%d, want 200 and 0", rec.Code, searcher.calls)
		}
	})

	t.Run("validation", func(t *testing.T) {
		mux := newBrainTestMux(&brainHandler{service: &fakeBrainService{}, searcher: &fakeBrainSearcher{}, maxLimit: 25})
		for _, body := range []string{`{"q":"   "}`, `{"q":"x","limit":-1}`, `{"q":"x","limit":99}`} {
			rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/search", strings.NewReader(body))))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("body %s: status = %d, want 400", body, rec.Code)
			}
		}
	})
}

func TestBrainTagAndUntagPage(t *testing.T) {
	id1 := uuid.MustParse(tid(41))
	svc := &fakeBrainService{}
	mux := newBrainTestMux(&brainHandler{service: svc})

	// Tag page.
	rec := do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/topics/"+id1.String()+"/pages",
		strings.NewReader(`{"page_url":"https://doc.example/1","assigned_by":"agent"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("tagPage status = %d: %s", rec.Code, rec.Body)
	}
	if svc.lastOwner != testUser.ID || svc.lastTopicID != id1 || svc.lastPageURL != "https://doc.example/1" || svc.lastBy != "agent" {
		t.Fatalf("tagPage forwarded owner=%q topic=%v url=%q by=%q", svc.lastOwner, svc.lastTopicID, svc.lastPageURL, svc.lastBy)
	}

	// Untag via query param.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/brain/topics/"+id1.String()+"/pages?page_url=https://doc.example/1", nil)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("untagPage query status = %d: %s", rec.Code, rec.Body)
	}
	if svc.lastPageURL != "https://doc.example/1" {
		t.Fatalf("untagPage query url = %q", svc.lastPageURL)
	}

	// Untag via JSON body.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/brain/topics/"+id1.String()+"/pages",
		strings.NewReader(`{"page_url":"https://doc.example/2"}`))))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("untagPage body status = %d: %s", rec.Code, rec.Body)
	}
	if svc.lastPageURL != "https://doc.example/2" {
		t.Fatalf("untagPage body url = %q", svc.lastPageURL)
	}

	// Malformed topic UUID -> 404.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/topics/not-a-uuid/pages",
		strings.NewReader(`{"page_url":"https://doc.example/1"}`))))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("malformed id status = %d, want 404", rec.Code)
	}

	// Empty page_url -> 400.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/topics/"+id1.String()+"/pages",
		strings.NewReader(`{"page_url":"  "}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty page_url status = %d, want 400", rec.Code)
	}

	// Unowned topic -> 404.
	svc.tagErr = brain.ErrNotFound
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/topics/"+id1.String()+"/pages",
		strings.NewReader(`{"page_url":"https://doc.example/1"}`))))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unowned topic tag status = %d, want 404", rec.Code)
	}

	svc.untagErr = brain.ErrNotFound
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/brain/topics/"+id1.String()+"/pages?page_url=https://doc.example/1", nil)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unowned topic untag status = %d, want 404", rec.Code)
	}
}
