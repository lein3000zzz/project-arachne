package searchapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/harness"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/topicagent"

	"go.uber.org/zap"
)

const (
	defaultRefreshTimeout = 60 * time.Second
	maxMissionsQueryLimit = 100
	maxBriefingsQuery     = 200
)

// TopicAgentService is optional: without it, topic agent endpoints report 503.
type TopicAgentService interface {
	GetEntry(ctx context.Context, ownerID, labID string) (topicagent.TopicEntry, error)
	RefreshEntry(ctx context.Context, ownerID, labID string, useLLM bool) (topicagent.TopicEntry, error)
	SetIntent(ctx context.Context, ownerID, labID, preset, custom string) (topicagent.Intent, error)
	Suggestions(ctx context.Context, ownerID, labID string) ([]topicagent.PromptSuggestion, error)
	Dispatch(ctx context.Context, ownerID, labID string, req topicagent.DispatchRequest) (topicagent.Mission, error)
	ListMissions(ctx context.Context, ownerID, labID string, limit int) ([]topicagent.Mission, error)
	ListBriefings(ctx context.Context, ownerID string, filter topicagent.BriefingFilter) ([]topicagent.Briefing, error)
	SetBriefingStatus(ctx context.Context, ownerID, briefingID, status string) (topicagent.Briefing, error)
	ScanAndSaveBriefings(ctx context.Context, ownerID string) ([]topicagent.Briefing, error)
}

type topicAgentHandler struct {
	logger         *zap.SugaredLogger
	service        TopicAgentService
	labs           *labsHandler
	refreshTimeout time.Duration
}

type refreshEntryRequest struct {
	UseLLM   bool   `json:"use_llm"`
	DriverID string `json:"driver_id,omitempty"`
}

type setIntentRequest struct {
	Preset string `json:"preset"`
	Custom string `json:"custom"`
}

type briefingStatusRequest struct {
	Status string `json:"status"`
}

// GET /api/topics/{id}/entry
func (h *topicAgentHandler) getEntry(w http.ResponseWriter, r *http.Request) {
	h.withTopic(w, r, labsTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		entry, err := h.service.GetEntry(ctx, owner, lab)
		return http.StatusOK, entry, err
	})
}

// POST /api/topics/{id}/entry/refresh
func (h *topicAgentHandler) refreshEntry(w http.ResponseWriter, r *http.Request) {
	var req refreshEntryRequest
	if !decodeOptionalLabBody(w, r, &req, "body must be JSON: {use_llm?, driver_id?}") {
		return
	}

	timeout := h.refreshTimeout
	if timeout <= 0 {
		timeout = defaultRefreshTimeout
	}

	h.withTopic(w, r, timeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		if id := strings.TrimSpace(req.DriverID); id != "" {
			ctx = harness.WithDriverID(ctx, id)
		}
		entry, err := h.service.RefreshEntry(ctx, owner, lab, req.UseLLM)
		return http.StatusOK, entry, err
	})
}

// PUT /api/topics/{id}/intent
func (h *topicAgentHandler) setIntent(w http.ResponseWriter, r *http.Request) {
	var req setIntentRequest
	if !decodeLabBody(w, r, &req, "body must be JSON: {preset, custom?}") {
		return
	}

	h.withTopic(w, r, labsTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		intent, err := h.service.SetIntent(ctx, owner, lab, req.Preset, req.Custom)
		return http.StatusOK, intent, err
	})
}

// GET /api/topics/{id}/suggestions
func (h *topicAgentHandler) suggestions(w http.ResponseWriter, r *http.Request) {
	h.withTopic(w, r, labsTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		items, err := h.service.Suggestions(ctx, owner, lab)
		return http.StatusOK, map[string]any{"suggestions": items}, err
	})
}

// POST /api/topics/{id}/agent
func (h *topicAgentHandler) dispatch(w http.ResponseWriter, r *http.Request) {
	var req topicagent.DispatchRequest
	if !decodeOptionalLabBody(w, r, &req, "body must be JSON: {action?, instruction?, intent_preset?, custom_intent?, use_llm?, driver_id?}") {
		return
	}

	h.withTopic(w, r, labsTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		if id := strings.TrimSpace(req.DriverID); id != "" {
			ctx = harness.WithDriverID(ctx, id)
		}
		mission, err := h.service.Dispatch(ctx, owner, lab, req)
		return http.StatusAccepted, mission, err
	})
}

// GET /api/topics/{id}/agent/missions
func (h *topicAgentHandler) listMissions(w http.ResponseWriter, r *http.Request) {
	limit := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxMissionsQueryLimit {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("limit must be an integer in [1, %d]", maxMissionsQueryLimit)})
			return
		}
		limit = n
	}

	h.withTopic(w, r, labsTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		missions, err := h.service.ListMissions(ctx, owner, lab, limit)
		return http.StatusOK, map[string]any{"missions": missions}, err
	})
}

// GET /api/briefings
func (h *topicAgentHandler) listBriefings(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "topic agents are not available on this server"})
		return
	}

	q := r.URL.Query()
	filter := topicagent.BriefingFilter{
		Status: strings.ToLower(strings.TrimSpace(q.Get("status"))),
		Kind:   strings.ToLower(strings.TrimSpace(q.Get("kind"))),
	}
	if filter.Status != "" && !topicagent.ValidBriefingStatus(filter.Status) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "status must be unread, read, or dismissed"})
		return
	}

	labID, ok := optionalID(strings.TrimSpace(q.Get("lab_id")))
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "lab_id must be a valid topic ID"})
		return
	}
	filter.LabID = labID

	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxBriefingsQuery {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("limit must be an integer in [1, %d]", maxBriefingsQuery)})
			return
		}
		filter.Limit = n
	}

	user, _ := auth.UserFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), labsTimeout)
	defer cancel()

	briefings, err := h.service.ListBriefings(ctx, user.ID, filter)
	if err != nil {
		h.writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"briefings": briefings})
}

// POST /api/briefings/{id}/status
func (h *topicAgentHandler) setBriefingStatus(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "topic agents are not available on this server"})
		return
	}

	briefingID, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: topicagent.ErrNotFound.Error()})
		return
	}

	var req briefingStatusRequest
	if !decodeLabBody(w, r, &req, "body must be JSON: {status: unread|read|dismissed}") {
		return
	}

	status := strings.ToLower(strings.TrimSpace(req.Status))
	if !topicagent.ValidBriefingStatus(status) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "status must be unread, read, or dismissed"})
		return
	}

	user, _ := auth.UserFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), labsTimeout)
	defer cancel()

	updated, err := h.service.SetBriefingStatus(ctx, user.ID, briefingID, status)
	if err != nil {
		h.writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

// POST /api/briefings/scan
func (h *topicAgentHandler) scanBriefings(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "topic agents are not available on this server"})
		return
	}

	user, _ := auth.UserFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), labsTimeout)
	defer cancel()

	briefings, err := h.service.ScanAndSaveBriefings(ctx, user.ID)
	if err != nil {
		h.writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"briefings": briefings})
}

// GET /api/intents
func (h *topicAgentHandler) intents(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"intents": topicagent.IntentCatalog()})
}

func (h *topicAgentHandler) withTopic(w http.ResponseWriter, r *http.Request, timeout time.Duration, do func(ctx context.Context, owner, lab string) (int, any, error)) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "topic agents are not available on this server"})
		return
	}

	h.labs.withLabFor(w, r, timeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		if _, err := h.labs.service.Get(ctx, owner, lab); err != nil {
			return 0, nil, err
		}

		status, body, err := do(ctx, owner, lab)
		if err != nil {
			return 0, nil, mapTopicAgentError(err)
		}

		return status, body, nil
	})
}

func (h *topicAgentHandler) writeError(w http.ResponseWriter, err error) {
	mapped := mapTopicAgentError(err)
	if se := (statusError{}); errors.As(mapped, &se) {
		writeJSON(w, se.status, errorResponse{Error: se.err.Error()})
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		writeJSON(w, http.StatusGatewayTimeout, errorResponse{Error: "the request timed out"})
		return
	}
	if h.logger != nil {
		h.logger.Errorw("Topic agent request failed", "error", err)
	}
	writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "topic agent request failed"})
}

func polishStatus(err error) int {
	switch {
	case errors.Is(err, llm.ErrNoModel):
		return http.StatusServiceUnavailable
	case errors.Is(err, llm.ErrQuota):
		return http.StatusPaymentRequired
	case errors.Is(err, llm.ErrRateLimit):
		return http.StatusTooManyRequests
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout
	default:
		return http.StatusBadGateway
	}
}

func mapTopicAgentError(err error) error {
	switch {
	case errors.Is(err, labs.ErrNotFound), errors.Is(err, topicagent.ErrNotFound):
		return statusError{http.StatusNotFound, err}
	case errors.Is(err, topicagent.ErrInvalid):
		return statusError{http.StatusBadRequest, err}
	case errors.Is(err, topicagent.ErrMissionRunning):
		return statusError{http.StatusConflict, err}
	case errors.Is(err, topicagent.ErrUnavailable):
		return statusError{http.StatusServiceUnavailable, err}
	case errors.Is(err, topicagent.ErrPolish):
		return statusError{polishStatus(err), err}
	default:
		return err
	}
}
