package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/harness"

	"go.uber.org/zap"
)

const (
	harnessWorkerTimeout   = 15 * time.Second
	workerStreamPingEvery  = 20 * time.Second
	defaultWorkerJobsLimit = 25
	maxWorkerJobsLimit     = 100

	maxWorkerRegisterBody  = 32 << 10
	maxWorkerHeartbeatBody = 32 << 10
	maxWorkerClaimBody     = 4 << 10
	maxWorkerEventBody     = 256 << 10
	maxWorkerResultBody    = 4 << 20
	maxWorkerFailBody      = 32 << 10
)

type HarnessWorkerService interface {
	RegisterWorker(ctx context.Context, user auth.User, req harness.WorkerRegisterRequest) (harness.Driver, error)
	Heartbeat(ctx context.Context, user auth.User, driverID string, req harness.WorkerHeartbeatRequest) error
	StreamWorkerJobs(ctx context.Context, user auth.User, driverID string) (<-chan harness.Job, func(), error)
	ClaimJob(ctx context.Context, user auth.User, jobID, workerID string) (harness.Job, error)
	PushEvent(ctx context.Context, user auth.User, jobID string, ev harness.JobEvent) error
	CompleteJob(ctx context.Context, user auth.User, jobID string, res harness.JobResult) (harness.Job, error)
	FailJob(ctx context.Context, user auth.User, jobID, errMsg string) (harness.Job, error)
	ListJobs(ctx context.Context, userID string, limit int) ([]harness.Job, error)
}

type harnessWorkersHandler struct {
	logger       *zap.SugaredLogger
	service      HarnessWorkerService
	pingInterval time.Duration
}

type workerClaimRequest struct {
	WorkerID string `json:"worker_id"`
}

type workerJobEventRequest struct {
	Kind  string `json:"kind"`
	Stage string `json:"stage,omitempty"`
	Delta string `json:"delta,omitempty"`
}

type workerFailRequest struct {
	Error string `json:"error"`
}

func registerHarnessWorkerRoutes(mux *http.ServeMux, signIn *authHandler, logger *zap.SugaredLogger, svc HarnessWorkerService) {
	h := &harnessWorkersHandler{
		logger:       logger,
		service:      svc,
		pingInterval: workerStreamPingEvery,
	}
	mux.Handle("POST /api/harness/workers/register", signIn.api(h.register))
	mux.Handle("POST /api/harness/workers/{id}/heartbeat", signIn.api(h.heartbeat))
	mux.Handle("GET /api/harness/workers/{id}/stream", signIn.api(h.stream))
	mux.Handle("POST /api/harness/jobs/{id}/claim", signIn.api(h.claim))
	mux.Handle("POST /api/harness/jobs/{id}/events", signIn.api(h.pushEvent))
	mux.Handle("POST /api/harness/jobs/{id}/complete", signIn.api(h.complete))
	mux.Handle("POST /api/harness/jobs/{id}/fail", signIn.api(h.failJob))
	mux.Handle("GET /api/harness/jobs", signIn.api(h.listJobs))
}

func (h *harnessWorkersHandler) register(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "harness workers are not available"})
		return
	}

	var req harness.WorkerRegisterRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {name, kind, model?, max_concurrency?, capabilities?, metadata?}", maxWorkerRegisterBody) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessWorkerTimeout)
	defer cancel()

	driver, err := h.service.RegisterWorker(ctx, user, req)
	if err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"driver": driver})
}

func (h *harnessWorkersHandler) heartbeat(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "harness workers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrDriverNotFound.Error()})
		return
	}

	var req harness.WorkerHeartbeatRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {status?, active_jobs?, active_job_ids?, metadata?}", maxWorkerHeartbeatBody) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessWorkerTimeout)
	defer cancel()

	if err := h.service.Heartbeat(ctx, user, id, req); err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *harnessWorkersHandler) stream(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "harness workers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrDriverNotFound.Error()})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "streaming unsupported"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	jobsCh, cancelStream, err := h.service.StreamWorkerJobs(r.Context(), user, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer cancelStream()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(event string, data any) error {
		payload, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, payload); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	if err := send("ready", map[string]any{"driver_id": id}); err != nil {
		return
	}

	pingEvery := h.pingInterval
	if pingEvery <= 0 {
		pingEvery = workerStreamPingEvery
	}
	ticker := time.NewTicker(pingEvery)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if err := send("ping", map[string]any{"ts": time.Now().UTC().Format(time.RFC3339)}); err != nil {
				return
			}
		case job, ok := <-jobsCh:
			if !ok {
				return
			}
			if err := send("job", job); err != nil {
				return
			}
		}
	}
}

func (h *harnessWorkersHandler) claim(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "harness workers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrJobNotFound.Error()})
		return
	}

	var req workerClaimRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {worker_id}", maxWorkerClaimBody) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessWorkerTimeout)
	defer cancel()

	job, err := h.service.ClaimJob(ctx, user, id, req.WorkerID)
	if err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (h *harnessWorkersHandler) pushEvent(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "harness workers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrJobNotFound.Error()})
		return
	}

	var req workerJobEventRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {kind, stage?, delta?}", maxWorkerEventBody) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessWorkerTimeout)
	defer cancel()

	if err := h.service.PushEvent(ctx, user, id, harness.JobEvent{
		Kind:  req.Kind,
		Stage: req.Stage,
		Delta: req.Delta,
	}); err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *harnessWorkersHandler) complete(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "harness workers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrJobNotFound.Error()})
		return
	}

	var req harness.JobResult
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {text, model?, prompt_tokens?, completion_tokens?}", maxWorkerResultBody) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessWorkerTimeout)
	defer cancel()

	job, err := h.service.CompleteJob(ctx, user, id, req)
	if err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (h *harnessWorkersHandler) failJob(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "harness workers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrJobNotFound.Error()})
		return
	}

	var req workerFailRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {error}", maxWorkerFailBody) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessWorkerTimeout)
	defer cancel()

	job, err := h.service.FailJob(ctx, user, id, req.Error)
	if err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (h *harnessWorkersHandler) listJobs(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "harness workers are not available"})
		return
	}

	limit := defaultWorkerJobsLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxWorkerJobsLimit {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("limit must be an integer in [1, %d]", maxWorkerJobsLimit)})
			return
		}
		limit = n
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessWorkerTimeout)
	defer cancel()

	jobs, err := h.service.ListJobs(ctx, user.ID, limit)
	if err != nil {
		h.fail(w, err)
		return
	}
	if jobs == nil {
		jobs = []harness.Job{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (h *harnessWorkersHandler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, harness.ErrDriverInvalid), errors.Is(err, harness.ErrJobInvalid):
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrDriverForbidden), errors.Is(err, harness.ErrJobForbidden):
		writeJSON(w, http.StatusForbidden, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrDriverNotFound), errors.Is(err, harness.ErrJobNotFound):
		writeJSON(w, http.StatusNotFound, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrJobAlreadyClaimed), errors.Is(err, harness.ErrJobFinished), errors.Is(err, harness.ErrJobLeaseExpired):
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrWorkerOffline):
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: err.Error()})
	case errors.Is(err, context.DeadlineExceeded):
		writeJSON(w, http.StatusGatewayTimeout, errorResponse{Error: "the worker request timed out"})
	default:
		h.logger.Errorw("Harness worker request failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "the worker request failed"})
	}
}
