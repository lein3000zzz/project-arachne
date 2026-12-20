package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/auth"
	"web-crawler/internal/brain"
	"web-crawler/internal/harness"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/threads"
	"web-crawler/internal/topicagent"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	defaultThreadsTimeout       = 15 * time.Second
	defaultThreadsAnswerTimeout = 2 * time.Minute
	defaultThreadsWebTimeout    = 2 * time.Minute
	maxThreadsBodyBytes         = 32 << 10
	maxThreadsListLimit         = 200
)

// ThreadsService is implemented directly by *threads.Service.
type ThreadsService interface {
	List(ctx context.Context, ownerID string, limit int) ([]threads.Thread, error)
	Create(ctx context.Context, ownerID string, req threads.CreateRequest) (threads.Thread, error)
	Get(ctx context.Context, ownerID string, threadID uuid.UUID) (threads.Thread, error)
	Delete(ctx context.Context, ownerID string, threadID uuid.UUID) error
	UpdateScope(ctx context.Context, ownerID string, threadID uuid.UUID, includeTags, excludeTags []string, matchMode string) (threads.Thread, error)
	Ask(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.AskRequest) (threads.Turn, error)
	FetchAndAnswer(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.FetchRequest) (threads.FetchResult, error)
	Challenge(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.ChallengeRequest) (threads.Turn, error)
	CompareTurn(ctx context.Context, ownerID string, threadID, turnID uuid.UUID) (answer.CompareResult, error)
	SecondOpinion(ctx context.Context, ownerID, threadID, turnID, driverID string) (harness.SecondOpinion, error)
	PromoteToTopic(ctx context.Context, ownerID string, threadID uuid.UUID, req threads.PromoteRequest) (threads.PromoteResult, error)
}

type threadsHandler struct {
	logger         *zap.SugaredLogger
	service        ThreadsService
	turns          Turns
	requestTimeout time.Duration
	answerTimeout  time.Duration
	webTimeout     time.Duration
}

type threadScopeRequest struct {
	IncludeTags []string `json:"include_tags,omitempty"`
	ExcludeTags []string `json:"exclude_tags,omitempty"`
	MatchMode   string   `json:"match_mode,omitempty"`
}

// GET /api/threads
func (h *threadsHandler) list(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	limit := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxThreadsListLimit {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("limit must be an integer in [1, %d]", maxThreadsListLimit)})
			return
		}
		limit = n
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	list, err := h.service.List(ctx, user.ID, limit)
	if err != nil {
		h.writeError(w, "list", err)
		return
	}
	if list == nil {
		list = []threads.Thread{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"threads": list})
}

// POST /api/threads
func (h *threadsHandler) create(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	var req threads.CreateRequest
	if !decodeOptionalThreadBody(w, r, &req, "body must be JSON: {title?, include_tags?, exclude_tags?, match_mode?, topic_id?}") {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	created, err := h.service.Create(ctx, user.ID, req)
	if err != nil {
		h.writeError(w, "create", err)
		return
	}

	writeJSON(w, http.StatusCreated, created)
}

// GET /api/threads/{id}
func (h *threadsHandler) get(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	threadID, ok := parseThreadUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrNotFound.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	thread, err := h.service.Get(ctx, user.ID, threadID)
	if err != nil {
		h.writeError(w, "get", err)
		return
	}

	writeJSON(w, http.StatusOK, thread)
}

// DELETE /api/threads/{id}
func (h *threadsHandler) delete(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	threadID, ok := parseThreadUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrNotFound.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	if err := h.service.Delete(ctx, user.ID, threadID); err != nil {
		h.writeError(w, "delete", err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// PUT /api/threads/{id}/scope
func (h *threadsHandler) updateScope(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	threadID, ok := parseThreadUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrNotFound.Error()})
		return
	}

	var req threadScopeRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {include_tags?, exclude_tags?, match_mode?}", maxThreadsBodyBytes) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	updated, err := h.service.UpdateScope(ctx, user.ID, threadID, req.IncludeTags, req.ExcludeTags, req.MatchMode)
	if err != nil {
		h.writeError(w, "update_scope", err)
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

// POST /api/threads/{id}/turns
func (h *threadsHandler) ask(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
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

	reqCtx := r.Context()
	if id := strings.TrimSpace(req.DriverID); id != "" {
		reqCtx = harness.WithDriverID(reqCtx, id)
	}

	// Preserve auth user and selected driver on reqCtx so per-user endpoints resolve cleanly.
	defer h.hold(reqCtx)()

	ctx, cancel := context.WithTimeout(reqCtx, h.ansTimeout())
	defer cancel()

	turn, err := h.service.Ask(ctx, user.ID, threadID, req)
	if err != nil {
		h.writeError(w, "ask", err)
		return
	}

	writeJSON(w, http.StatusCreated, turn)
}

// POST /api/threads/{id}/fetch
func (h *threadsHandler) fetch(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	threadID, ok := parseThreadUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrNotFound.Error()})
		return
	}

	var req threads.FetchRequest
	if !decodeOptionalThreadBody(w, r, &req, "body must be JSON: {question?, turn_id?, tags?}") {
		return
	}

	defer h.hold(r.Context())()

	ctx, cancel := context.WithTimeout(r.Context(), h.webLookupTimeout())
	defer cancel()

	res, err := h.service.FetchAndAnswer(ctx, user.ID, threadID, req)
	if err != nil {
		h.writeError(w, "fetch", err)
		return
	}

	writeJSON(w, http.StatusOK, res)
}

// POST /api/threads/{id}/challenge
func (h *threadsHandler) challenge(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	threadID, ok := parseThreadUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrNotFound.Error()})
		return
	}

	var req threads.ChallengeRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {claim?, turn_id?}", maxThreadsBodyBytes) {
		return
	}

	defer h.hold(r.Context())()

	ctx, cancel := context.WithTimeout(r.Context(), h.webLookupTimeout())
	defer cancel()

	turn, err := h.service.Challenge(ctx, user.ID, threadID, req)
	if err != nil {
		h.writeError(w, "challenge", err)
		return
	}

	writeJSON(w, http.StatusOK, turn)
}

// POST /api/threads/{id}/promote
func (h *threadsHandler) promote(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	threadID, ok := parseThreadUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrNotFound.Error()})
		return
	}

	var req threads.PromoteRequest
	if !decodeOptionalThreadBody(w, r, &req, "body must be JSON: {name?, description?, tags?, intent_preset?, custom_intent?}") {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	res, err := h.service.PromoteToTopic(ctx, user.ID, threadID, req)
	if err != nil {
		h.writeError(w, "promote", err)
		return
	}

	writeJSON(w, http.StatusCreated, res)
}

// POST /api/threads/{id}/turns/{turn}/compare
func (h *threadsHandler) compareTurn(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	threadID, ok := parseThreadUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrNotFound.Error()})
		return
	}

	turnID, ok := parseThreadUUID(r.PathValue("turn"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrTurnNotFound.Error()})
		return
	}

	defer h.hold(r.Context())()

	ctx, cancel := context.WithTimeout(r.Context(), h.ansTimeout())
	defer cancel()

	res, err := h.service.CompareTurn(ctx, user.ID, threadID, turnID)
	if err != nil {
		h.writeError(w, "compare", err)
		return
	}

	writeJSON(w, http.StatusOK, res)
}

type threadSecondOpinionRequest struct {
	DriverID string `json:"driver_id,omitempty"`
}

// POST /api/threads/{id}/turns/{turn}/second-opinion
func (h *threadsHandler) secondOpinion(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	threadID, ok := parseThreadUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrNotFound.Error()})
		return
	}

	turnID, ok := parseThreadUUID(r.PathValue("turn"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: threads.ErrTurnNotFound.Error()})
		return
	}

	var req threadSecondOpinionRequest
	if !decodeOptionalThreadBody(w, r, &req, "body must be JSON: {driver_id?}") {
		return
	}

	reqCtx := r.Context()
	if id := strings.TrimSpace(req.DriverID); id != "" {
		reqCtx = harness.WithDriverID(reqCtx, id)
	}

	defer h.hold(reqCtx)()

	ctx, cancel := context.WithTimeout(reqCtx, h.ansTimeout())
	defer cancel()

	opinion, err := h.service.SecondOpinion(ctx, user.ID, threadID.String(), turnID.String(), req.DriverID)
	if err != nil {
		h.writeError(w, "second_opinion", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"second_opinion": opinion,
		"turn_id":        turnID.String(),
	})
}

func (h *threadsHandler) requireReady(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "research threads are not available"})
		return auth.User{}, false
	}

	user, ok := auth.UserFrom(r.Context())
	if !ok || strings.TrimSpace(user.ID) == "" {
		writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "authentication required"})
		return auth.User{}, false
	}

	return user, true
}

func (h *threadsHandler) hold(ctx context.Context) func() {
	if h.turns == nil {
		return func() {}
	}
	return h.turns.Hold(ctx)
}

func (h *threadsHandler) reqTimeout() time.Duration {
	if h.requestTimeout > 0 {
		return h.requestTimeout
	}
	return defaultThreadsTimeout
}

func (h *threadsHandler) ansTimeout() time.Duration {
	if h.answerTimeout > 0 {
		return h.answerTimeout
	}
	return defaultThreadsAnswerTimeout
}

func (h *threadsHandler) webLookupTimeout() time.Duration {
	if h.webTimeout > 0 {
		return h.webTimeout
	}
	return defaultThreadsWebTimeout
}

func (h *threadsHandler) writeError(w http.ResponseWriter, op string, err error) {
	status, msg := h.mapError(op, err)
	writeJSON(w, status, errorResponse{Error: msg})
}

func (h *threadsHandler) mapError(op string, err error) (int, string) {
	switch {
	case errors.Is(err, threads.ErrNotFound), errors.Is(err, threads.ErrTurnNotFound),
		errors.Is(err, brain.ErrNotFound), errors.Is(err, labs.ErrNotFound),
		errors.Is(err, answer.ErrNoSources), errors.Is(err, weblookup.ErrNothingFound),
		errors.Is(err, harness.ErrDriverNotFound), errors.Is(err, harness.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, harness.ErrDriverForbidden):
		return http.StatusForbidden, err.Error()
	case errors.Is(err, threads.ErrInvalid), errors.Is(err, brain.ErrInvalid),
		errors.Is(err, labs.ErrInvalid), errors.Is(err, topicagent.ErrInvalid),
		errors.Is(err, harness.ErrInvalid), errors.Is(err, harness.ErrDriverInvalid),
		errors.Is(err, weblookup.ErrEmptyClaim),
		errors.Is(err, retrieval.ErrEmptyQuery), errors.Is(err, retrieval.ErrInvalidRequest),
		errors.Is(err, retrieval.ErrUnknownMode), errors.Is(err, retrieval.ErrNoReranker):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, threads.ErrUnavailable), errors.Is(err, weblookup.ErrUnavailable),
		errors.Is(err, weblookup.ErrNoEngines), errors.Is(err, llm.ErrNoModel),
		errors.Is(err, labs.ErrCrawlingDisabled),
		errors.Is(err, harness.ErrUnavailable), errors.Is(err, harness.ErrWorkerOffline):
		return http.StatusServiceUnavailable, err.Error()
	case errors.Is(err, weblookup.ErrBusy):
		return http.StatusTooManyRequests, err.Error()
	case errors.Is(err, llm.ErrQuota):
		return http.StatusPaymentRequired, "the chat provider rejected the request: out of credits or quota"
	case errors.Is(err, llm.ErrRateLimit):
		return http.StatusTooManyRequests, "the chat provider rate-limited the request: try again shortly"
	case errors.Is(err, llm.ErrBudgetExceeded):
		return http.StatusTooManyRequests, err.Error()
	case errors.Is(err, llm.ErrAuth):
		return http.StatusBadGateway, "the chat provider rejected the API key"
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "the request timed out"
	case errors.Is(err, context.Canceled):
		return 499, "request canceled"
	}

	h.log().Errorw("Thread request failed", "op", op, "error", err)

	return http.StatusInternalServerError, "research thread request failed"
}

func (h *threadsHandler) log() *zap.SugaredLogger {
	if h.logger != nil {
		return h.logger
	}
	return zap.NewNop().Sugar()
}

func parseThreadUUID(raw string) (uuid.UUID, bool) {
	normalized, ok := parseID(raw)
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(normalized)
	if err != nil {
		return uuid.Nil, false
	}
	return id, true
}

func decodeOptionalThreadBody(w http.ResponseWriter, r *http.Request, into any, usage string) bool {
	if r.Body == nil {
		return true
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxThreadsBodyBytes))
	dec.DisallowUnknownFields()

	if err := dec.Decode(into); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: usage})
		return false
	}

	return true
}
