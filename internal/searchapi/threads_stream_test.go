package searchapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"web-crawler/internal/llm"
	"web-crawler/internal/threads"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

var _ ThreadsStreamService = (*threads.Service)(nil)

type fakeStreamingThreadsService struct {
	fakeThreadsService
	mu         sync.Mutex
	events     []threads.StreamEvent
	streamErr  error
	failBefore bool
	streamTurn threads.Turn
	calls      int
}

func (f *fakeStreamingThreadsService) AskStream(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.AskRequest, emit func(threads.StreamEvent)) (threads.Turn, error) {
	f.mu.Lock()
	f.captureCtx(ctx, ownerID)
	f.lastThreadID = threadID
	f.lastAsk = req
	f.calls++
	events := append([]threads.StreamEvent(nil), f.events...)
	streamErr := f.streamErr
	failBefore := f.failBefore
	streamTurn := f.streamTurn
	f.mu.Unlock()

	if failBefore && streamErr != nil {
		return threads.Turn{}, streamErr
	}

	for _, ev := range events {
		if emit != nil {
			emit(ev)
		}
	}

	if streamErr != nil {
		return threads.Turn{}, streamErr
	}
	return streamTurn, nil
}

type flushCountingRecorder struct {
	*httptest.ResponseRecorder
	flushes int
}

func (r *flushCountingRecorder) Flush() {
	r.flushes++
	r.ResponseRecorder.Flush()
}

type nonFlushingRecorder struct {
	header http.Header
	code   int
	body   strings.Builder
}

func (r *nonFlushingRecorder) Header() http.Header {
	if r.header == nil {
		r.header = make(http.Header)
	}
	return r.header
}

func (r *nonFlushingRecorder) Write(p []byte) (int, error) {
	return r.body.Write(p)
}

func (r *nonFlushingRecorder) WriteHeader(code int) {
	r.code = code
}

type parsedSSEFrame struct {
	Event string
	Data  threads.StreamEvent
}

func parseSSEFrames(t *testing.T, raw string) []parsedSSEFrame {
	t.Helper()

	var frames []parsedSSEFrame
	scanner := bufio.NewScanner(strings.NewReader(raw))
	var curEvent, curData string

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if curEvent != "" || curData != "" {
				var ev threads.StreamEvent
				if err := json.Unmarshal([]byte(curData), &ev); err != nil {
					t.Fatalf("unmarshal SSE data %q: %v", curData, err)
				}
				frames = append(frames, parsedSSEFrame{Event: curEvent, Data: ev})
				curEvent, curData = "", ""
			}
			continue
		}
		if after, ok := strings.CutPrefix(line, "event: "); ok {
			curEvent = after
		} else if after, ok := strings.CutPrefix(line, "data: "); ok {
			curData = after
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan SSE: %v", err)
	}
	return frames
}

func newThreadsStreamTestMux(h *threadsHandler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/threads/{id}/turns/stream", h.askStream)
	return mux
}

func TestAskStreamSSEHappyPathAndHeaders(t *testing.T) {
	t.Parallel()

	userID := uuid.NewString()
	threadID := uuid.New()
	turnID := uuid.New()

	finalTurn := threads.Turn{
		ID:            turnID,
		ThreadID:      threadID,
		Seq:           1,
		Kind:          threads.KindAnswer,
		Question:      "What is Raft?",
		ResolvedQuery: "What is Raft?",
		RoutedMode:    threads.ModeAnswer,
		AnswerText:    "Raft is consensus [1].",
	}
	finalRail := threads.EvidenceRail{
		Sources: []threads.RailSource{
			{URL: "https://raft.github.io", Title: "Raft", Domain: "raft.github.io", CitedInTurns: []int{1}, VerifiedCount: 1},
		},
		TotalVerified:  1,
		TotalSupported: 1,
	}

	svc := &fakeStreamingThreadsService{
		events: []threads.StreamEvent{
			{Type: threads.EventStage, Stage: threads.StageRetrieving, Detail: "Searching knowledge base"},
			{Type: threads.EventStage, Stage: threads.StageAnswering, Detail: "Reading 1 source"},
			{Type: threads.EventToken, Text: "Raft is "},
			{Type: threads.EventToken, Text: "consensus [1]."},
			{Type: threads.EventStage, Stage: threads.StageVerifying, Detail: "Verifying claims against sources"},
			{Type: threads.EventTurn, Turn: &finalTurn, Rail: &finalRail},
		},
		streamTurn: finalTurn,
	}
	turns := &fakeThreadTurns{}
	h := &threadsHandler{logger: zap.NewNop().Sugar(), service: svc, turns: turns}
	mux := newThreadsStreamTestMux(h)

	rec := &flushCountingRecorder{ResponseRecorder: httptest.NewRecorder()}
	req := authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream", `{"question":"What is Raft?"}`, userID)
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}
	if got := rec.Header().Get("Connection"); got != "keep-alive" {
		t.Errorf("Connection = %q, want keep-alive", got)
	}
	if got := rec.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", got)
	}

	if rec.flushes != 6 {
		t.Errorf("flushes = %d, want 6 (one per event)", rec.flushes)
	}
	if turns.holds != 1 || turns.releases != 1 || turns.lastOwner != userID {
		t.Errorf("turns hold/release mismatch: holds=%d releases=%d owner=%q", turns.holds, turns.releases, turns.lastOwner)
	}
	if svc.lastOwner != userID || svc.lastCtxUser != userID || svc.lastThreadID != threadID {
		t.Errorf("context/auth propagation mismatch: owner=%q ctxUser=%q thread=%s", svc.lastOwner, svc.lastCtxUser, svc.lastThreadID)
	}

	frames := parseSSEFrames(t, rec.Body.String())
	if len(frames) != 6 {
		t.Fatalf("parsed %d SSE frames, want 6", len(frames))
	}
	if frames[0].Event != "stage" || frames[0].Data.Stage != "retrieving" {
		t.Errorf("frame 0 = %+v", frames[0])
	}
	if frames[1].Event != "stage" || frames[1].Data.Stage != "answering" || frames[1].Data.Detail != "Reading 1 source" {
		t.Errorf("frame 1 = %+v", frames[1])
	}
	if frames[2].Event != "token" || frames[2].Data.Text != "Raft is " {
		t.Errorf("frame 2 = %+v", frames[2])
	}
	if frames[3].Event != "token" || frames[3].Data.Text != "consensus [1]." {
		t.Errorf("frame 3 = %+v", frames[3])
	}
	if frames[4].Event != "stage" || frames[4].Data.Stage != "verifying" {
		t.Errorf("frame 4 = %+v", frames[4])
	}
	if frames[5].Event != "turn" || frames[5].Data.Turn == nil || frames[5].Data.Turn.ID != turnID || frames[5].Data.Rail == nil || len(frames[5].Data.Rail.Sources) != 1 {
		t.Errorf("frame 5 = %+v", frames[5])
	}
}

func TestAskStreamGapCardEmptyScopeEvent(t *testing.T) {
	t.Parallel()

	userID := uuid.NewString()
	threadID := uuid.New()
	gapTurn := threads.Turn{
		ID:             uuid.New(),
		ThreadID:       threadID,
		Seq:            1,
		Kind:           threads.KindAnswer,
		Question:       "How does quantum error correction work?",
		Weak:           true,
		Abstained:      true,
		NeedsWebLookup: true,
		SuggestedTags:  []string{"quantum", "error-correction"},
	}
	emptyRail := threads.EvidenceRail{Sources: []threads.RailSource{}}

	svc := &fakeStreamingThreadsService{
		events: []threads.StreamEvent{
			{Type: threads.EventTurn, Turn: &gapTurn, Rail: &emptyRail},
		},
		streamTurn: gapTurn,
	}
	h := &threadsHandler{logger: zap.NewNop().Sugar(), service: svc}
	mux := newThreadsStreamTestMux(h)

	rec := &flushCountingRecorder{ResponseRecorder: httptest.NewRecorder()}
	mux.ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream", `{"question":"How does quantum error correction work?"}`, userID))

	if rec.Code != http.StatusOK || rec.flushes != 1 {
		t.Fatalf("status=%d flushes=%d", rec.Code, rec.flushes)
	}
	frames := parseSSEFrames(t, rec.Body.String())
	if len(frames) != 1 || frames[0].Event != "turn" || frames[0].Data.Turn == nil || !frames[0].Data.Turn.NeedsWebLookup || len(frames[0].Data.Turn.SuggestedTags) != 2 {
		t.Fatalf("unexpected gap card SSE frames: %+v", frames)
	}
}

func TestAskStreamErrorHandlingAndGuards(t *testing.T) {
	t.Parallel()

	userID := uuid.NewString()
	threadID := uuid.New()

	t.Run("unauthenticated returns 401", func(t *testing.T) {
		h := &threadsHandler{logger: zap.NewNop().Sugar(), service: &fakeStreamingThreadsService{}}
		rec := httptest.NewRecorder()
		newThreadsStreamTestMux(h).ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream", `{"question":"hi"}`, ""))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("nil service returns 503", func(t *testing.T) {
		h := &threadsHandler{logger: zap.NewNop().Sugar(), service: nil}
		rec := httptest.NewRecorder()
		newThreadsStreamTestMux(h).ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream", `{"question":"hi"}`, userID))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("status = %d, want 503", rec.Code)
		}
	})

	t.Run("non-streaming service returns 503", func(t *testing.T) {
		h := &threadsHandler{logger: zap.NewNop().Sugar(), service: &fakeThreadsService{}}
		rec := httptest.NewRecorder()
		newThreadsStreamTestMux(h).ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream", `{"question":"hi"}`, userID))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("status = %d, want 503", rec.Code)
		}
	})

	t.Run("invalid thread UUID returns 404", func(t *testing.T) {
		h := &threadsHandler{logger: zap.NewNop().Sugar(), service: &fakeStreamingThreadsService{}}
		rec := httptest.NewRecorder()
		newThreadsStreamTestMux(h).ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/not-a-uuid/turns/stream", `{"question":"hi"}`, userID))
		if rec.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("empty question returns 400", func(t *testing.T) {
		h := &threadsHandler{logger: zap.NewNop().Sugar(), service: &fakeStreamingThreadsService{}}
		rec := httptest.NewRecorder()
		newThreadsStreamTestMux(h).ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream", `{"question":"   "}`, userID))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("non-flusher writer returns 500", func(t *testing.T) {
		h := &threadsHandler{logger: zap.NewNop().Sugar(), service: &fakeStreamingThreadsService{}}
		rec := &nonFlushingRecorder{}
		newThreadsStreamTestMux(h).ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream", `{"question":"hi"}`, userID))
		if rec.code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rec.code)
		}
	})

	t.Run("unowned thread before SSE returns 404 JSON", func(t *testing.T) {
		svc := &fakeStreamingThreadsService{failBefore: true, streamErr: threads.ErrNotFound}
		turns := &fakeThreadTurns{}
		h := &threadsHandler{logger: zap.NewNop().Sugar(), service: svc, turns: turns}
		rec := httptest.NewRecorder()
		newThreadsStreamTestMux(h).ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream", `{"question":"hi"}`, userID))
		if rec.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
		}
		if turns.holds != 1 || turns.releases != 1 {
			t.Errorf("expected turns release on pre-stream error; holds=%d releases=%d", turns.holds, turns.releases)
		}
	})

	t.Run("mid-stream quota error emits SSE error event", func(t *testing.T) {
		svc := &fakeStreamingThreadsService{
			events: []threads.StreamEvent{
				{Type: threads.EventStage, Stage: threads.StageRetrieving, Detail: "Searching knowledge base"},
			},
			streamErr: llm.ErrQuota,
		}
		h := &threadsHandler{logger: zap.NewNop().Sugar(), service: svc}
		rec := &flushCountingRecorder{ResponseRecorder: httptest.NewRecorder()}
		newThreadsStreamTestMux(h).ServeHTTP(rec, authedReq(http.MethodPost, "/api/threads/"+threadID.String()+"/turns/stream", `{"question":"hi"}`, userID))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		frames := parseSSEFrames(t, rec.Body.String())
		if len(frames) != 2 || frames[0].Event != "stage" || frames[1].Event != "error" || !strings.Contains(frames[1].Data.Error, "quota") {
			t.Fatalf("unexpected mid-stream error frames: %+v", frames)
		}
	})
}
