package searchapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"web-crawler/internal/answer"
	"web-crawler/internal/auth"
	"web-crawler/internal/harness"
	"web-crawler/internal/llm"
	"web-crawler/internal/threads"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

var _ ThreadsService = (*threads.Service)(nil)

type fakeThreadsService struct {
	listOut    []threads.Thread
	threadOut  threads.Thread
	turnOut    threads.Turn
	fetchOut   threads.FetchResult
	compareOut answer.CompareResult
	opinionOut harness.SecondOpinion
	promoteOut threads.PromoteResult
	err        error

	lastOwner       string
	lastCtxUser     string
	lastCtxDriverID string
	lastDriverID    string
	lastLimit       int
	lastThreadID    uuid.UUID
	lastTurnID      uuid.UUID
	lastThreadStr   string
	lastTurnStr     string
	lastCreate      threads.CreateRequest
	lastAsk         threads.AskRequest
	lastFetch       threads.FetchRequest
	lastChall       threads.ChallengeRequest
	lastPromote     threads.PromoteRequest
	lastIncTags     []string
	lastExcTags     []string
	lastMatch       string
	lastTopics      *[]uuid.UUID
}

func (f *fakeThreadsService) captureCtx(ctx context.Context, ownerID string) {
	f.lastOwner = ownerID
	if u, ok := auth.UserFrom(ctx); ok {
		f.lastCtxUser = u.ID
	}
	f.lastCtxDriverID = harness.DriverIDFrom(ctx)
}

func (f *fakeThreadsService) List(ctx context.Context, ownerID string, limit int) ([]threads.Thread, error) {
	f.captureCtx(ctx, ownerID)
	f.lastLimit = limit
	if f.err != nil {
		return nil, f.err
	}
	return f.listOut, nil
}

func (f *fakeThreadsService) Create(ctx context.Context, ownerID string, req threads.CreateRequest) (threads.Thread, error) {
	f.captureCtx(ctx, ownerID)
	f.lastCreate = req
	if f.err != nil {
		return threads.Thread{}, f.err
	}
	return f.threadOut, nil
}

func (f *fakeThreadsService) Get(ctx context.Context, ownerID string, threadID uuid.UUID) (threads.Thread, error) {
	f.captureCtx(ctx, ownerID)
	f.lastThreadID = threadID
	if f.err != nil {
		return threads.Thread{}, f.err
	}
	return f.threadOut, nil
}

func (f *fakeThreadsService) Delete(ctx context.Context, ownerID string, threadID uuid.UUID) error {
	f.captureCtx(ctx, ownerID)
	f.lastThreadID = threadID
	return f.err
}

func (f *fakeThreadsService) UpdateScope(ctx context.Context, ownerID string, threadID uuid.UUID, scope threads.ScopeUpdate) (threads.Thread, error) {
	f.captureCtx(ctx, ownerID)
	f.lastThreadID = threadID
	f.lastIncTags = slices.Clone(scope.IncludeTags)
	f.lastExcTags = slices.Clone(scope.ExcludeTags)
	f.lastMatch = scope.MatchMode
	f.lastTopics = scope.IncludeTopicIDs
	if f.err != nil {
		return threads.Thread{}, f.err
	}
	return f.threadOut, nil
}

func (f *fakeThreadsService) Ask(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.AskRequest) (threads.Turn, error) {
	f.captureCtx(ctx, ownerID)
	f.lastThreadID = threadID
	f.lastAsk = req
	if f.err != nil {
		return threads.Turn{}, f.err
	}
	return f.turnOut, nil
}

func (f *fakeThreadsService) FetchAndAnswer(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.FetchRequest) (threads.FetchResult, error) {
	f.captureCtx(ctx, ownerID)
	f.lastThreadID = threadID
	f.lastFetch = req
	if f.err != nil {
		return threads.FetchResult{}, f.err
	}
	return f.fetchOut, nil
}

func (f *fakeThreadsService) Challenge(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.ChallengeRequest) (threads.Turn, error) {
	f.captureCtx(ctx, ownerID)
	f.lastThreadID = threadID
	f.lastChall = req
	if f.err != nil {
		return threads.Turn{}, f.err
	}
	return f.turnOut, nil
}

func (f *fakeThreadsService) CompareTurn(ctx context.Context, ownerID string, threadID, turnID uuid.UUID) (answer.CompareResult, error) {
	f.captureCtx(ctx, ownerID)
	f.lastThreadID = threadID
	f.lastTurnID = turnID
	if f.err != nil {
		return answer.CompareResult{}, f.err
	}
	return f.compareOut, nil
}

func (f *fakeThreadsService) SecondOpinion(ctx context.Context, ownerID, threadID, turnID, driverID string) (harness.SecondOpinion, error) {
	f.captureCtx(ctx, ownerID)
	f.lastThreadStr = threadID
	f.lastTurnStr = turnID
	f.lastDriverID = driverID
	if f.err != nil {
		return harness.SecondOpinion{}, f.err
	}
	return f.opinionOut, nil
}

func (f *fakeThreadsService) PromoteToTopic(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.PromoteRequest) (threads.PromoteResult, error) {
	f.captureCtx(ctx, ownerID)
	f.lastThreadID = threadID
	f.lastPromote = req
	if f.err != nil {
		return threads.PromoteResult{}, f.err
	}
	return f.promoteOut, nil
}

type fakeThreadTurns struct {
	holds     int
	releases  int
	lastOwner string
}

func (t *fakeThreadTurns) Hold(ctx context.Context) func() {
	t.holds++
	if u, ok := auth.UserFrom(ctx); ok {
		t.lastOwner = u.ID
	}
	return func() {
		t.releases++
	}
}

func newThreadsTestMux(h *threadsHandler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/threads", h.list)
	mux.HandleFunc("POST /api/threads", h.create)
	mux.HandleFunc("GET /api/threads/{id}", h.get)
	mux.HandleFunc("DELETE /api/threads/{id}", h.delete)
	mux.HandleFunc("PUT /api/threads/{id}/scope", h.updateScope)
	mux.HandleFunc("POST /api/threads/{id}/turns", h.ask)
	mux.HandleFunc("POST /api/threads/{id}/fetch", h.fetch)
	mux.HandleFunc("POST /api/threads/{id}/challenge", h.challenge)
	mux.HandleFunc("POST /api/threads/{id}/promote", h.promote)
	mux.HandleFunc("POST /api/threads/{id}/turns/{turn}/compare", h.compareTurn)
	mux.HandleFunc("POST /api/threads/{id}/turns/{turn}/second-opinion", h.secondOpinion)
	mux.HandleFunc("POST /api/threads/{id}/turns/stream", h.askStream)
	return mux
}

func authedReq(method, path, body, userID string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if userID != "" {
		req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: userID, Username: "alice"}))
	}
	return req
}

func TestThreadsHandlerAllEndpoints(t *testing.T) {
	t.Parallel()

	userID := uuid.NewString()
	threadID := uuid.New()
	turnID := uuid.New()
	topicID := uuid.New()

	svc := &fakeThreadsService{
		listOut: []threads.Thread{
			{ID: threadID, OwnerID: userID, Title: "Raft Study", MatchMode: "any"},
		},
		threadOut: threads.Thread{
			ID:          threadID,
			OwnerID:     userID,
			Title:       "Raft Study",
			IncludeTags: []string{"distributed"},
			ExcludeTags: []string{"draft"},
			MatchMode:   "all",
		},
		turnOut: threads.Turn{
			ID:             turnID,
			ThreadID:       threadID,
			Seq:            1,
			Kind:           threads.KindAnswer,
			Question:       "What is Raft?",
			AnswerText:     "Raft is consensus [1].",
			NeedsWebLookup: true,
			SuggestedTags:  []string{"raft"},
		},
		fetchOut: threads.FetchResult{
			Turn:        threads.Turn{ID: turnID, ThreadID: threadID, Seq: 2, Kind: threads.KindWebFetch, NeedsWebLookup: false},
			FetchedURLs: []string{"https://raft.github.io"},
			Tags:        []string{"raft"},
		},
		compareOut: answer.CompareResult{
			Question: "What is Raft?",
			Diff:     answer.CompareDiff{VerifiedSupportRate: 1.0, Summary: "ok"},
		},
		promoteOut: threads.PromoteResult{
			TopicID:       topicID,
			Name:          "Raft Topic",
			Tags:          []string{"distributed"},
			SourcesLinked: 2,
		},
	}
	turns := &fakeThreadTurns{}
	h := &threadsHandler{logger: zap.NewNop().Sugar(), service: svc, turns: turns}
	mux := newThreadsTestMux(h)

	// 1. GET /api/threads
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodGet, "/api/threads?limit=25", "", userID))
	if rec.Code != http.StatusOK || svc.lastLimit != 25 || svc.lastOwner != userID {
		t.Fatalf("list: status=%d limit=%d owner=%q body=%s", rec.Code, svc.lastLimit, svc.lastOwner, rec.Body.String())
	}

	// 2. POST /api/threads (with empty body allowed)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads", `{"title":"Raft Study","include_tags":["distributed"],"match_mode":"all"}`, userID))
	if rec.Code != http.StatusCreated || svc.lastCreate.Title != "Raft Study" {
		t.Fatalf("create: status=%d req=%+v body=%s", rec.Code, svc.lastCreate, rec.Body.String())
	}

	// 3. GET /api/threads/{id}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodGet, "/api/threads/"+threadID.String(), "", userID))
	if rec.Code != http.StatusOK || svc.lastThreadID != threadID {
		t.Fatalf("get: status=%d id=%s body=%s", rec.Code, svc.lastThreadID, rec.Body.String())
	}

	// 4. PUT /api/threads/{id}/scope
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPut, "/api/threads/"+threadID.String()+"/scope",
		`{"include_tags":["distributed"],"exclude_tags":["draft"],"match_mode":"all"}`, userID))
	if rec.Code != http.StatusOK || svc.lastMatch != "all" || !slices.Equal(svc.lastIncTags, []string{"distributed"}) {
		t.Fatalf("updateScope: status=%d match=%q inc=%v", rec.Code, svc.lastMatch, svc.lastIncTags)
	}

	// 5. POST /api/threads/{id}/turns (holds turn & propagates user ctx)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns",
		`{"question":"What is Raft?","search_only":false}`, userID))
	if rec.Code != http.StatusCreated || svc.lastAsk.Question != "What is Raft?" || svc.lastCtxUser != userID {
		t.Fatalf("ask: status=%d ask=%+v ctxUser=%q", rec.Code, svc.lastAsk, svc.lastCtxUser)
	}
	if turns.holds != 1 || turns.releases != 1 || turns.lastOwner != userID {
		t.Fatalf("ask turn hold mismatch: %+v", turns)
	}

	// 6. POST /api/threads/{id}/fetch (holds turn)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/fetch",
		`{"question":"What is Raft?","tags":["raft"]}`, userID))
	if rec.Code != http.StatusOK || !slices.Equal(svc.lastFetch.Tags, []string{"raft"}) {
		t.Fatalf("fetch: status=%d req=%+v body=%s", rec.Code, svc.lastFetch, rec.Body.String())
	}
	if turns.holds != 2 || turns.releases != 2 {
		t.Fatalf("fetch turn hold mismatch: %+v", turns)
	}

	// 7. POST /api/threads/{id}/challenge (holds turn)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/challenge",
		`{"claim":"Raft is faster than Paxos"}`, userID))
	if rec.Code != http.StatusOK || svc.lastChall.Claim != "Raft is faster than Paxos" {
		t.Fatalf("challenge: status=%d req=%+v", rec.Code, svc.lastChall)
	}
	if turns.holds != 3 || turns.releases != 3 {
		t.Fatalf("challenge turn hold mismatch: %+v", turns)
	}

	// 8. POST /api/threads/{id}/turns/{turn}/compare (holds turn)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/"+turnID.String()+"/compare", "", userID))
	if rec.Code != http.StatusOK || svc.lastTurnID != turnID {
		t.Fatalf("compareTurn: status=%d turnID=%s body=%s", rec.Code, svc.lastTurnID, rec.Body.String())
	}
	if turns.holds != 4 || turns.releases != 4 {
		t.Fatalf("compareTurn turn hold mismatch: %+v", turns)
	}

	// 9. POST /api/threads/{id}/promote
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/promote",
		`{"name":"Raft Topic","tags":["distributed"],"intent_preset":"frontier"}`, userID))
	if rec.Code != http.StatusCreated || svc.lastPromote.IntentPreset != "frontier" {
		t.Fatalf("promote: status=%d req=%+v body=%s", rec.Code, svc.lastPromote, rec.Body.String())
	}
	var promoted threads.PromoteResult
	if err := json.Unmarshal(rec.Body.Bytes(), &promoted); err != nil || promoted.TopicID != topicID || promoted.SourcesLinked != 2 {
		t.Fatalf("promote response = %+v err=%v", promoted, err)
	}

	// 10. DELETE /api/threads/{id}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodDelete, "/api/threads/"+threadID.String(), "", userID))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestThreadsHandlerAuthValidationAndErrors(t *testing.T) {
	t.Parallel()

	userID := uuid.NewString()
	threadID := uuid.New()
	turnID := uuid.New()

	t.Run("nil_service_returns_503", func(t *testing.T) {
		t.Parallel()
		mux := newThreadsTestMux(&threadsHandler{logger: zap.NewNop().Sugar()})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, authedReq(http.MethodGet, "/api/threads", "", userID))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
	})

	t.Run("missing_auth_returns_401", func(t *testing.T) {
		t.Parallel()
		mux := newThreadsTestMux(&threadsHandler{service: &fakeThreadsService{}})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, authedReq(http.MethodGet, "/api/threads", "", ""))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("invalid_uuids_return_404", func(t *testing.T) {
		t.Parallel()
		mux := newThreadsTestMux(&threadsHandler{service: &fakeThreadsService{}})
		for _, path := range []string{
			"/api/threads/not-a-uuid",
			"/api/threads/" + threadID.String() + "/turns/not-a-uuid/compare",
		} {
			method := http.MethodGet
			if strings.HasSuffix(path, "/compare") {
				method = http.MethodPost
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, authedReq(method, path, "", userID))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s status = %d, want 404", path, rec.Code)
			}
		}
	})

	t.Run("bad_limit_and_empty_question_return_400", func(t *testing.T) {
		t.Parallel()
		mux := newThreadsTestMux(&threadsHandler{service: &fakeThreadsService{}})

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, authedReq(http.MethodGet, "/api/threads?limit=999", "", userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad limit status = %d, want 400", rec.Code)
		}

		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns", `{"question":"   "}`, userID))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("empty question status = %d, want 400", rec.Code)
		}
	})

	t.Run("error_status_mapping", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			err  error
			want int
		}{
			{"not_found", threads.ErrNotFound, http.StatusNotFound},
			{"turn_not_found", threads.ErrTurnNotFound, http.StatusNotFound},
			{"invalid", threads.ErrInvalid, http.StatusBadRequest},
			{"web_busy", weblookup.ErrBusy, http.StatusTooManyRequests},
			{"web_unavailable", weblookup.ErrUnavailable, http.StatusServiceUnavailable},
			{"quota", llm.ErrQuota, http.StatusPaymentRequired},
			{"rate_limit", llm.ErrRateLimit, http.StatusTooManyRequests},
			{"auth", llm.ErrAuth, http.StatusBadGateway},
			{"timeout", context.DeadlineExceeded, http.StatusGatewayTimeout},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				mux := newThreadsTestMux(&threadsHandler{service: &fakeThreadsService{err: tc.err}})
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/"+turnID.String()+"/compare", "", userID))
				if rec.Code != tc.want {
					t.Fatalf("err=%v status=%d, want %d", tc.err, rec.Code, tc.want)
				}
			})
		}
	})
}

func TestThreadsHandlerDriverIDPassthroughAndSecondOpinion(t *testing.T) {
	t.Parallel()

	userID := uuid.NewString()
	threadID := uuid.New()
	turnID := uuid.New()
	driverID := uuid.NewString()

	streamSvc := &fakeStreamingThreadsService{
		fakeThreadsService: fakeThreadsService{
			turnOut: threads.Turn{
				ID:         turnID,
				ThreadID:   threadID,
				Seq:        1,
				Kind:       threads.KindAnswer,
				Question:   "What is Raft?",
				AnswerText: "Raft is consensus [1].",
				DriverID:   driverID,
				DriverName: "Alt Worker",
			},
			opinionOut: harness.SecondOpinion{
				ID:               "op-123",
				DriverID:         driverID,
				DriverName:       "Alt Worker",
				Model:            "alt-model",
				AnswerText:       "Second opinion [1].",
				CitedSources:     1,
				GroundedRate:     1.0,
				IndependentTexts: 1,
				ConflictsFlagged: 0,
			},
		},
		events: []threads.StreamEvent{
			{Type: threads.EventTurn, Turn: &threads.Turn{ID: turnID, ThreadID: threadID, DriverID: driverID}},
		},
	}
	turns := &fakeThreadTurns{}
	h := &threadsHandler{logger: zap.NewNop().Sugar(), service: streamSvc, turns: turns}
	mux := newThreadsTestMux(h)

	// 1. POST /api/threads/{id}/turns passes driver_id in request and ctx
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns",
		`{"question":"What is Raft?","driver_id":"`+driverID+`"}`, userID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("ask with driver_id: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if streamSvc.lastAsk.DriverID != driverID || streamSvc.lastCtxDriverID != driverID {
		t.Errorf("ask driver passthrough: req=%q ctx=%q, want %q", streamSvc.lastAsk.DriverID, streamSvc.lastCtxDriverID, driverID)
	}

	// 2. POST /api/threads/{id}/turns/stream passes driver_id in request and ctx
	streamRec := &flushCountingRecorder{ResponseRecorder: httptest.NewRecorder()}
	mux.ServeHTTP(streamRec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream",
		`{"question":"Stream Raft?","driver_id":"`+driverID+`"}`, userID))
	if streamRec.Code != http.StatusOK {
		t.Fatalf("askStream with driver_id: status=%d body=%s", streamRec.Code, streamRec.Body.String())
	}
	if streamSvc.lastAsk.DriverID != driverID || streamSvc.lastCtxDriverID != driverID {
		t.Errorf("askStream driver passthrough: req=%q ctx=%q, want %q", streamSvc.lastAsk.DriverID, streamSvc.lastCtxDriverID, driverID)
	}

	// 3. POST /api/threads/{id}/turns/{turn}/second-opinion happy path
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/"+turnID.String()+"/second-opinion",
		`{"driver_id":"`+driverID+`"}`, userID))
	if rec.Code != http.StatusOK {
		t.Fatalf("secondOpinion: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if streamSvc.lastThreadStr != threadID.String() || streamSvc.lastTurnStr != turnID.String() || streamSvc.lastDriverID != driverID || streamSvc.lastCtxDriverID != driverID {
		t.Errorf("secondOpinion args: thread=%q turn=%q driver=%q ctxDriver=%q", streamSvc.lastThreadStr, streamSvc.lastTurnStr, streamSvc.lastDriverID, streamSvc.lastCtxDriverID)
	}
	if turns.holds != 3 || turns.releases != 3 {
		t.Errorf("expected turn holds=3 releases=3, got %+v", turns)
	}

	var resp struct {
		SecondOpinion harness.SecondOpinion `json:"second_opinion"`
		TurnID        string                `json:"turn_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode secondOpinion response: %v", err)
	}
	if resp.TurnID != turnID.String() || resp.SecondOpinion.ID != "op-123" || resp.SecondOpinion.DriverName != "Alt Worker" {
		t.Errorf("unexpected secondOpinion payload: %+v", resp)
	}

	// 4. Invalid turn UUID returns 404
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/not-a-uuid/second-opinion",
		`{"driver_id":"`+driverID+`"}`, userID))
	if rec.Code != http.StatusNotFound {
		t.Errorf("bad turn id status = %d, want 404", rec.Code)
	}

	// 5. Harness error mapping on second-opinion
	for _, tc := range []struct {
		err  error
		want int
	}{
		{harness.ErrDriverNotFound, http.StatusNotFound},
		{harness.ErrInvalid, http.StatusBadRequest},
		{harness.ErrWorkerOffline, http.StatusServiceUnavailable},
	} {
		errMux := newThreadsTestMux(&threadsHandler{service: &fakeThreadsService{err: tc.err}})
		rec = httptest.NewRecorder()
		errMux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/"+turnID.String()+"/second-opinion",
			`{"driver_id":"`+driverID+`"}`, userID))
		if rec.Code != tc.want {
			t.Errorf("err=%v status=%d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}
