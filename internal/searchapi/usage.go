package searchapi

import (
	"context"
	"net/http"
	"web-crawler/internal/llm"
)

// UsageService exposes live LLM usage metrics and the background pause toggle.
type UsageService interface {
	Snapshot() llm.UsageSnapshot
	LabSnapshot(labID string) llm.LabUsageSnapshot
	SetBackgroundPaused(paused bool)
	BackgroundPaused() bool
}

type usageHandler struct {
	service UsageService
	labs    *labsHandler
}

type backgroundPauseRequest struct {
	Paused *bool `json:"paused"`
}

func (h *usageHandler) global(w http.ResponseWriter, _ *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "usage tracking is not available on this server"})
		return
	}

	writeJSON(w, http.StatusOK, h.service.Snapshot())
}

func (h *usageHandler) lab(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "usage tracking is not available on this server"})
		return
	}

	h.labs.withLab(w, r, func(ctx context.Context, owner, lab string) (int, any, error) {
		if _, err := h.labs.service.Get(ctx, owner, lab); err != nil {
			return 0, nil, err
		}

		return http.StatusOK, h.service.LabSnapshot(lab), nil
	})
}

func (h *usageHandler) setBackground(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "usage tracking is not available on this server"})
		return
	}

	var req backgroundPauseRequest
	if !decodeLabBody(w, r, &req, "body must be JSON: {paused: true|false}") {
		return
	}

	if req.Paused == nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "body must be JSON: {paused: true|false}"})
		return
	}

	h.service.SetBackgroundPaused(*req.Paused)
	writeJSON(w, http.StatusOK, map[string]bool{"background_paused": h.service.BackgroundPaused()})
}
