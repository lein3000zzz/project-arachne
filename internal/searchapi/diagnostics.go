package searchapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"web-crawler/internal/diagnostics"
)

// DiagnosticsService is optional: without it, health and provenance endpoints report 503.
type DiagnosticsService interface {
	Health(ctx context.Context, ownerID, labID string) (diagnostics.HealthReport, error)
	Provenance(ctx context.Context, ownerID, labID string, q diagnostics.ProvenanceQuery) (diagnostics.ProvenanceChain, error)
}

type diagnosticsHandler struct {
	service DiagnosticsService
	labs    *labsHandler
}

func (h *diagnosticsHandler) health(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "diagnostics are not available on this server"})
		return
	}

	h.labs.withLab(w, r, func(ctx context.Context, owner, lab string) (int, any, error) {
		if _, err := h.labs.service.Get(ctx, owner, lab); err != nil {
			return 0, nil, err
		}

		report, err := h.service.Health(ctx, owner, lab)
		if err != nil {
			return 0, nil, mapDiagnosticsError(err)
		}

		return http.StatusOK, report, nil
	})
}

func (h *diagnosticsHandler) provenance(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "diagnostics are not available on this server"})
		return
	}

	h.labs.withLab(w, r, func(ctx context.Context, owner, lab string) (int, any, error) {
		if _, err := h.labs.service.Get(ctx, owner, lab); err != nil {
			return 0, nil, err
		}

		factID := strings.TrimSpace(r.URL.Query().Get("fact_id"))
		rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
		quote := strings.TrimSpace(r.URL.Query().Get("quote"))

		if factID == "" && rawURL == "" {
			return 0, nil, statusError{http.StatusBadRequest, errors.New("fact_id or url query parameter is required")}
		}

		if factID != "" {
			parsed, ok := parseID(factID)
			if !ok {
				return 0, nil, statusError{http.StatusNotFound, diagnostics.ErrNotFound}
			}
			factID = parsed
		}

		chain, err := h.service.Provenance(ctx, owner, lab, diagnostics.ProvenanceQuery{
			FactID: factID,
			URL:    rawURL,
			Quote:  quote,
		})
		if err != nil {
			return 0, nil, mapDiagnosticsError(err)
		}

		return http.StatusOK, chain, nil
	})
}

func mapDiagnosticsError(err error) error {
	switch {
	case errors.Is(err, diagnostics.ErrNotFound):
		return statusError{http.StatusNotFound, err}
	case errors.Is(err, diagnostics.ErrInvalid):
		return statusError{http.StatusBadRequest, err}
	default:
		return err
	}
}
