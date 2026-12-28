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
	tags        []brain.TagSummary
	savedTags   []string
	resolution  brain.ScopeResolution
	err         error
	tagErr      error
	untagErr    error
	lastOwner   string
	lastFilter  brain.ScopeFilter
	lastTopicID uuid.UUID
	lastPageURL string
	lastBy      string
	lastTags    []string
	lastReject  string
	retagTags   []string
	rejectTags  []string
	retagErr    error
	rejectErr   error
}

func (f *fakeBrainService) ListTopics(_ context.Context, ownerID string) ([]brain.TopicSummary, error) {
	f.lastOwner = ownerID
	if f.err != nil {
		return nil, f.err
	}
	return f.topics, nil
}

func (f *fakeBrainService) ListTags(_ context.Context, ownerID string) ([]brain.TagSummary, error) {
	f.lastOwner = ownerID
	if f.err != nil {
		return nil, f.err
	}
	return f.tags, nil
}

func (f *fakeBrainService) SetTopicTags(_ context.Context, ownerID string, topicID uuid.UUID, tags []string) ([]string, error) {
	f.lastOwner = ownerID
	f.lastTopicID = topicID
	f.lastTags = slices.Clone(tags)
	if f.tagErr != nil {
		return nil, f.tagErr
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.savedTags != nil {
		return f.savedTags, nil
	}
	norm := brain.NormalizeTags(tags)
	if norm == nil {
		return []string{}, nil
	}
	return norm, nil
}

func (f *fakeBrainService) SetPageTags(_ context.Context, ownerID string, pageURL string, tags []string) ([]string, error) {
	f.lastOwner = ownerID
	f.lastPageURL = pageURL
	f.lastTags = slices.Clone(tags)
	if f.tagErr != nil {
		return nil, f.tagErr
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.savedTags != nil {
		return f.savedTags, nil
	}
	norm := brain.NormalizeTags(tags)
	if norm == nil {
		return []string{}, nil
	}
	return norm, nil
}

func (f *fakeBrainService) RecomputeTopicTags(_ context.Context, ownerID string, topicID uuid.UUID) ([]string, error) {
	f.lastOwner = ownerID
	f.lastTopicID = topicID
	if f.retagErr != nil {
		return nil, f.retagErr
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.retagTags != nil {
		return slices.Clone(f.retagTags), nil
	}
	return []string{}, nil
}

func (f *fakeBrainService) RejectTopicTag(_ context.Context, ownerID string, topicID uuid.UUID, tag string) ([]string, error) {
	f.lastOwner = ownerID
	f.lastTopicID = topicID
	f.lastReject = tag
	if f.rejectErr != nil {
		return nil, f.rejectErr
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.rejectTags != nil {
		return slices.Clone(f.rejectTags), nil
	}
	return []string{}, nil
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
	mux.Handle("GET /api/brain/tags", signIn.api(h.tags))
	mux.Handle("PUT /api/brain/topics/{id}/tags", signIn.api(h.setTopicTags))
	mux.Handle("POST /api/brain/topics/{id}/retag", signIn.api(h.retagTopic))
	mux.Handle("DELETE /api/brain/topics/{id}/tags/{tag}", signIn.api(h.rejectTopicTag))
	mux.Handle("PUT /api/brain/pages/tags", signIn.api(h.setPageTags))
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
		if ans.calls != 1 || !ans.gotReq.LabOnly || ans.gotReq.OwnerID != testUser.ID || !slices.Equal(ans.gotReq.LabURLs, []string{"https://a.example", "https://b.example"}) {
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

func TestBrainTagsEndpointsAndScopeTagForwarding(t *testing.T) {
	id1 := uuid.MustParse(tid(51))
	svc := &fakeBrainService{
		tags: []brain.TagSummary{
			{Tag: "rust", TopicCount: 1, PageCount: 4},
			{Tag: "zig", TopicCount: 1, PageCount: 2},
		},
		resolution: brain.ScopeResolution{
			PageURLs:             []string{"https://rust.example/1"},
			Scoped:               true,
			IncludeCount:         1,
			ExcludeCount:         1,
			Match:                brain.MatchAny,
			MatchingPages:        1,
			ExcludedOverlapPages: 1,
			Summary:              "#rust, -#zig (1 overlapping removed) · 1 source",
		},
	}
	ans := &fakeBrainAnswerer{res: answer.Result{Answer: "Scoped answer [1]."}}
	searcher := &fakeBrainSearcher{results: []retrieval.Result{{URL: "https://rust.example/1"}}}
	mux := newBrainTestMux(&brainHandler{service: svc, answerer: ans, searcher: searcher})

	// GET /api/brain/tags
	rec := do(mux, signedIn(httptest.NewRequest(http.MethodGet, "/api/brain/tags", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET tags status = %d: %s", rec.Code, rec.Body)
	}
	var tagsResp struct {
		Tags []brain.TagSummary `json:"tags"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tagsResp); err != nil {
		t.Fatal(err)
	}
	if len(tagsResp.Tags) != 2 || tagsResp.Tags[0].Tag != "rust" || tagsResp.Tags[0].PageCount != 4 {
		t.Fatalf("unexpected tags response: %+v", tagsResp.Tags)
	}

	// PUT /api/brain/topics/{id}/tags
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPut, "/api/brain/topics/"+id1.String()+"/tags",
		strings.NewReader(`{"tags":["#Rust","Systems Prog"]}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT topic tags status = %d: %s", rec.Code, rec.Body)
	}
	var topicTagsResp struct {
		TopicID uuid.UUID `json:"topic_id"`
		Tags    []string  `json:"tags"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &topicTagsResp); err != nil {
		t.Fatal(err)
	}
	if topicTagsResp.TopicID != id1 || !slices.Equal(topicTagsResp.Tags, []string{"rust", "systems-prog"}) {
		t.Fatalf("unexpected setTopicTags response: %+v", topicTagsResp)
	}

	// PUT /api/brain/pages/tags
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPut, "/api/brain/pages/tags",
		strings.NewReader(`{"page_url":"https://rust.example/1","tags":["#Async","favorite"]}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT page tags status = %d: %s", rec.Code, rec.Body)
	}
	var pageTagsResp struct {
		PageURL string   `json:"page_url"`
		Tags    []string `json:"tags"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pageTagsResp); err != nil {
		t.Fatal(err)
	}
	if pageTagsResp.PageURL != "https://rust.example/1" || !slices.Equal(pageTagsResp.Tags, []string{"async", "favorite"}) {
		t.Fatalf("unexpected setPageTags response: %+v", pageTagsResp)
	}

	// Empty page_url -> 400; malformed topic UUID -> 404.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPut, "/api/brain/pages/tags", strings.NewReader(`{"page_url":" ","tags":["a"]}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty page_url status = %d, want 400", rec.Code)
	}
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPut, "/api/brain/topics/bad-id/tags", strings.NewReader(`{"tags":["a"]}`))))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bad topic id status = %d, want 404", rec.Code)
	}

	// previewScope forwards include_tags and exclude_tags.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/scope/preview",
		strings.NewReader(`{"include_tags":["#Rust"],"exclude_tags":["#Zig"],"match":"all"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("previewScope status = %d: %s", rec.Code, rec.Body)
	}
	if !slices.Equal(svc.lastFilter.IncludeTags, []string{"rust"}) || !slices.Equal(svc.lastFilter.ExcludeTags, []string{"zig"}) || svc.lastFilter.Match != brain.MatchAll {
		t.Fatalf("previewScope filter = %+v", svc.lastFilter)
	}

	// ask forwards include_tags and exclude_tags.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/ask",
		strings.NewReader(`{"question":"Compare?","include_tags":["rust"],"exclude_tags":["zig"]}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("ask status = %d: %s", rec.Code, rec.Body)
	}
	if !slices.Equal(svc.lastFilter.IncludeTags, []string{"rust"}) || !slices.Equal(svc.lastFilter.ExcludeTags, []string{"zig"}) {
		t.Fatalf("ask filter = %+v", svc.lastFilter)
	}

	// search forwards include_tags and exclude_tags.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/search",
		strings.NewReader(`{"q":"borrow checker","include_tags":["rust"],"exclude_tags":["zig"]}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("search status = %d: %s", rec.Code, rec.Body)
	}
	if !slices.Equal(svc.lastFilter.IncludeTags, []string{"rust"}) || !slices.Equal(svc.lastFilter.ExcludeTags, []string{"zig"}) {
		t.Fatalf("search filter = %+v", svc.lastFilter)
	}
}

func TestBrainRetagAndRejectTopicTag(t *testing.T) {
	id1 := uuid.MustParse(tid(61))
	svc := &fakeBrainService{
		retagTags:  []string{"history", "napoleon"},
		rejectTags: []string{"napoleon"},
	}
	mux := newBrainTestMux(&brainHandler{service: svc})

	// Unauthenticated -> 401.
	rec := do(mux, httptest.NewRequest(http.MethodPost, "/api/brain/topics/"+id1.String()+"/retag", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth retag status = %d, want 401", rec.Code)
	}
	rec = do(mux, httptest.NewRequest(http.MethodDelete, "/api/brain/topics/"+id1.String()+"/tags/history", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth reject status = %d, want 401", rec.Code)
	}

	// POST /api/brain/topics/{id}/retag -> 200.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/topics/"+id1.String()+"/retag", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("retag status = %d: %s", rec.Code, rec.Body)
	}
	var retagResp struct {
		TopicID uuid.UUID `json:"topic_id"`
		Tags    []string  `json:"tags"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &retagResp); err != nil {
		t.Fatal(err)
	}
	if retagResp.TopicID != id1 || !slices.Equal(retagResp.Tags, []string{"history", "napoleon"}) {
		t.Fatalf("unexpected retag response: %+v", retagResp)
	}
	if svc.lastOwner != testUser.ID || svc.lastTopicID != id1 {
		t.Fatalf("retag forwarded owner=%q topic=%v", svc.lastOwner, svc.lastTopicID)
	}

	// DELETE /api/brain/topics/{id}/tags/{tag} -> 200 with normalized rejected tag.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/brain/topics/"+id1.String()+"/tags/History", nil)))
	if rec.Code != http.StatusOK {
		t.Fatalf("reject tag status = %d: %s", rec.Code, rec.Body)
	}
	var rejectResp struct {
		TopicID  uuid.UUID `json:"topic_id"`
		Tags     []string  `json:"tags"`
		Rejected string    `json:"rejected"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rejectResp); err != nil {
		t.Fatal(err)
	}
	if rejectResp.TopicID != id1 || !slices.Equal(rejectResp.Tags, []string{"napoleon"}) || rejectResp.Rejected != "history" {
		t.Fatalf("unexpected reject response: %+v", rejectResp)
	}
	if svc.lastReject != "history" {
		t.Fatalf("reject forwarded tag = %q, want history", svc.lastReject)
	}

	// Bad topic UUID -> 404.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/topics/not-a-uuid/retag", nil)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bad id retag status = %d, want 404", rec.Code)
	}
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/brain/topics/not-a-uuid/tags/history", nil)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bad id reject status = %d, want 404", rec.Code)
	}

	// Empty/punctuation-only tag -> 400.
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/brain/topics/"+id1.String()+"/tags/---", nil)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty normalized tag status = %d, want 400", rec.Code)
	}

	// Unowned topic -> 404.
	svc.retagErr = brain.ErrNotFound
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/topics/"+id1.String()+"/retag", nil)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unowned retag status = %d, want 404", rec.Code)
	}
	svc.rejectErr = brain.ErrNotFound
	rec = do(mux, signedIn(httptest.NewRequest(http.MethodDelete, "/api/brain/topics/"+id1.String()+"/tags/history", nil)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unowned reject status = %d, want 404", rec.Code)
	}

	// Nil service -> 503.
	nilMux := newBrainTestMux(&brainHandler{})
	rec = do(nilMux, signedIn(httptest.NewRequest(http.MethodPost, "/api/brain/topics/"+id1.String()+"/retag", nil)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil service retag status = %d, want 503", rec.Code)
	}
}
