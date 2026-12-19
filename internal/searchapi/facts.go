package searchapi

import (
	"context"
	"net/http"
	"time"
	"web-crawler/internal/facts"
)

// FactService is optional: without it, labs have no ledger.
type FactService interface {
	Ledger(ctx context.Context, ownerID, labID string) (facts.Ledger, error)
	Find(ctx context.Context, ownerID, labID string, q facts.FactQuery) (facts.Found, error)
	Changes(ctx context.Context, ownerID, labID string, since time.Time) (facts.Changes, error)
	EvidenceGraph(ctx context.Context, ownerID, labID string) (facts.EvidenceGraph, error)
}

type factsHandler struct {
	service FactService
	labs    *labsHandler
}

// ledger is a lab's facts, and how far digesting its pages has come.
func (h *factsHandler) ledger(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "facts are not kept on this server"})
		return
	}

	h.labs.withLab(w, r, func(ctx context.Context, owner, lab string) (int, any, error) {
		l, err := h.service.Ledger(ctx, owner, lab)
		return http.StatusOK, l, err
	})
}

// changes is what the lab came to know, and stopped knowing, since the time
// given: since the user last looked.
func (h *factsHandler) changes(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "facts are not kept on this server"})
		return
	}

	since, err := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "since must be a time, as 2026-12-01T10:00:00Z"})
		return
	}

	h.labs.withLab(w, r, func(ctx context.Context, owner, lab string) (int, any, error) {
		c, err := h.service.Changes(ctx, owner, lab, since)
		return http.StatusOK, c, err
	})
}

func (h *factsHandler) evidenceGraph(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "facts are not kept on this server"})
		return
	}

	h.labs.withLab(w, r, func(ctx context.Context, owner, lab string) (int, any, error) {
		g, err := h.service.EvidenceGraph(ctx, owner, lab)
		return http.StatusOK, g, err
	})
}
