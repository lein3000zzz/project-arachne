package searchapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/harness"

	"go.uber.org/zap"
)

const (
	defaultHarnessWritebackTimeout = 30 * time.Second
	maxHarnessWritebackBodyBytes   = 1 << 20
)

// HarnessService is implemented directly by *harness.Service.
type HarnessService interface {
	BuildBrief(ctx context.Context, userID string, req harness.BriefRequest) (harness.Brief, error)
	SubmitClaims(ctx context.Context, userID string, sub harness.ClaimSubmission) (harness.ClaimGateResult, error)
	SubmitConcepts(ctx context.Context, userID string, sub harness.ConceptSubmission) (harness.ConceptGateResult, error)
	SubmitSynthesis(ctx context.Context, userID string, sub harness.SynthesisSubmission) (harness.SynthesisGateResult, error)
}

type harnessAPIHandler struct {
	logger         *zap.SugaredLogger
	service        HarnessService
	requestTimeout time.Duration
}

// POST /api/harness/brief
func (h *harnessAPIHandler) buildBrief(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	var req harness.BriefRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {query, include_tags?, exclude_tags?, match_mode?, lab_id?, limit?}", maxHarnessWritebackBodyBytes) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	brief, err := h.service.BuildBrief(ctx, user.ID, req)
	if err != nil {
		h.writeError(w, "brief", err)
		return
	}

	writeJSON(w, http.StatusOK, brief)
}

// POST /api/harness/claims
func (h *harnessAPIHandler) submitClaims(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	var sub harness.ClaimSubmission
	if !decodeBodyLimit(w, r, &sub, "body must be JSON: {claims: [{url, claim, about?, quote, agent_name?, model?}], agent_name?, model?}", maxHarnessWritebackBodyBytes) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	res, err := h.service.SubmitClaims(ctx, user.ID, sub)
	if err != nil {
		h.writeError(w, "claims", err)
		return
	}

	writeJSON(w, http.StatusOK, res)
}

// POST /api/harness/concepts
func (h *harnessAPIHandler) submitConcepts(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	var sub harness.ConceptSubmission
	if !decodeBodyLimit(w, r, &sub, "body must be JSON: {concepts: [{ref?, title, kind?, summary?, body_markdown?, fact_ids, topic_ids?, tags?, open_questions?, contested?}], "+
		"relations: [{from, to, relation, rationale?, confidence?}], agent_name?, model?}", maxHarnessWritebackBodyBytes) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	res, err := h.service.SubmitConcepts(ctx, user.ID, sub)
	if err != nil {
		h.writeError(w, "concepts", err)
		return
	}

	writeJSON(w, http.StatusOK, res)
}

// POST /api/harness/synthesis
func (h *harnessAPIHandler) submitSynthesis(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	var sub harness.SynthesisSubmission
	if !decodeBodyLimit(w, r, &sub, "body must be JSON: {kind, target_id, question?, body, cited_urls?, agent_name?, model?}", maxHarnessWritebackBodyBytes) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	res, err := h.service.SubmitSynthesis(ctx, user.ID, sub)
	if err != nil {
		h.writeError(w, "synthesis", err)
		return
	}

	writeJSON(w, http.StatusOK, res)
}

func (h *harnessAPIHandler) requireReady(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "harness service is not available on this server"})
		return auth.User{}, false
	}

	user, ok := auth.UserFrom(r.Context())
	if !ok || strings.TrimSpace(user.ID) == "" {
		writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "authentication required"})
		return auth.User{}, false
	}

	return user, true
}

func (h *harnessAPIHandler) reqTimeout() time.Duration {
	if h.requestTimeout > 0 {
		return h.requestTimeout
	}
	return defaultHarnessWritebackTimeout
}

func (h *harnessAPIHandler) writeError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, harness.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: err.Error()})
	case errors.Is(err, context.DeadlineExceeded):
		writeJSON(w, http.StatusGatewayTimeout, errorResponse{Error: "harness request timed out"})
	case errors.Is(err, context.Canceled):
		writeJSON(w, 499, errorResponse{Error: "request canceled"})
	default:
		if h.logger != nil {
			h.logger.Errorw("Harness request failed", "op", op, "error", err)
		}
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "harness request failed"})
	}
}
