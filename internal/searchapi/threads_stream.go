package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"web-crawler/internal/harness"
	"web-crawler/internal/threads"

	"github.com/google/uuid"
)

// ThreadsStreamService is implemented by *threads.Service for SSE turn streaming.
type ThreadsStreamService interface {
	AskStream(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.AskRequest, emit func(threads.StreamEvent)) (threads.Turn, error)
}

// POST /api/threads/{id}/turns/stream
func (h *threadsHandler) askStream(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	streamer, ok := h.service.(ThreadsStreamService)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "thread streaming is not available"})
		return
	}

	threadID, ok := parseThreadUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrNotFound.Error()})
		return
	}

	var req threads.AskRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {question, search_only?, driver_id?}", maxThreadsBodyBytes) {
		return
	}
	if strings.TrimSpace(req.Question) == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "question is required"})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "streaming unsupported"})
		return
	}

	reqCtx := r.Context()
	if id := strings.TrimSpace(req.DriverID); id != "" {
		reqCtx = harness.WithDriverID(reqCtx, id)
	}

	// Preserve auth user and selected driver on reqCtx so per-user endpoints resolve cleanly.
	defer h.hold(reqCtx)()

	ctx, cancel := context.WithTimeout(reqCtx, h.ansTimeout())
	defer cancel()

	var (
		mu      sync.Mutex
		started bool
		failed  bool
	)

	writeEvent := func(ev threads.StreamEvent) {
		mu.Lock()
		defer mu.Unlock()
		if failed {
			return
		}

		if !started {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Connection", "keep-alive")
			w.Header().Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
			started = true
		}

		evType := strings.TrimSpace(ev.Type)
		if evType == "" {
			evType = threads.EventStage
			ev.Type = evType
		}

		payload, err := json.Marshal(ev)
		if err != nil {
			failed = true
			return
		}

		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evType, payload); err != nil {
			failed = true
			return
		}
		flusher.Flush()
	}

	turn, err := streamer.AskStream(ctx, user.ID, threadID, req, writeEvent)
	if err != nil {
		mu.Lock()
		hasStarted := started
		mu.Unlock()

		if !hasStarted {
			h.writeError(w, "ask_stream", err)
			return
		}
		if errors.Is(err, context.Canceled) {
			return
		}
		_, msg := h.mapError("ask_stream", err)
		writeEvent(threads.StreamEvent{
			Type:  threads.EventError,
			Error: msg,
		})
		return
	}

	mu.Lock()
	hasStarted := started
	mu.Unlock()
	if !hasStarted {
		turnCopy := turn
		writeEvent(threads.StreamEvent{
			Type: threads.EventTurn,
			Turn: &turnCopy,
		})
	}
}
