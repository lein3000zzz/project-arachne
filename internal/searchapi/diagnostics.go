package searchapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/diagnostics"
)

const brainProvenanceTimeout = 20 * time.Second

// DiagnosticsService is optional: without it, health and provenance endpoints report 503.
type DiagnosticsService interface {
	Health(ctx context.Context, ownerID, labID string) (diagnostics.HealthReport, error)
	Provenance(ctx context.Context, ownerID, labID string, q diagnostics.ProvenanceQuery) (diagnostics.ProvenanceChain, error)
	OwnerProvenance(ctx context.Context, ownerID string, q diagnostics.ProvenanceQuery) (diagnostics.ProvenanceChain, error)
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

		q, err := parseProvenanceQuery(r)
		if err != nil {
			return 0, nil, err
		}

		chain, err := h.service.Provenance(ctx, owner, lab, q)
		if err != nil {
			return 0, nil, mapDiagnosticsError(err)
		}

		return http.StatusOK, chain, nil
	})
}

// GET /api/brain/provenance?fact_id=... or ?url=...&quote=...
func (h *diagnosticsHandler) brainProvenance(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "diagnostics are not available on this server"})
		return
	}

	user, ok := auth.UserFrom(r.Context())
	if !ok || strings.TrimSpace(user.ID) == "" {
		writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "authentication required"})
		return
	}

	q, err := parseProvenanceQuery(r)
	if err != nil {
		if se := (statusError{}); errors.As(err, &se) {
			writeJSON(w, se.status, errorResponse{Error: se.err.Error()})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), brainProvenanceTimeout)
	defer cancel()

	chain, err := h.service.OwnerProvenance(ctx, user.ID, q)
	if err != nil {
		switch {
		case errors.Is(err, diagnostics.ErrNotFound):
			writeJSON(w, http.StatusNotFound, errorResponse{Error: err.Error()})
		case errors.Is(err, diagnostics.ErrInvalid):
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		case errors.Is(err, context.DeadlineExceeded):
			writeJSON(w, http.StatusGatewayTimeout, errorResponse{Error: "provenance lookup timed out"})
		case errors.Is(err, context.Canceled):
			writeJSON(w, 499, errorResponse{Error: "request canceled"})
		default:
			if h.labs != nil && h.labs.logger != nil {
				h.labs.logger.Errorw("Brain provenance lookup failed", "error", err)
			}
			writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "provenance lookup failed"})
		}
		return
	}

	writeJSON(w, http.StatusOK, chain)
}

func parseProvenanceQuery(r *http.Request) (diagnostics.ProvenanceQuery, error) {
	factID := strings.TrimSpace(r.URL.Query().Get("fact_id"))
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	quote := strings.TrimSpace(r.URL.Query().Get("quote"))

	if factID == "" && rawURL == "" {
		return diagnostics.ProvenanceQuery{}, statusError{http.StatusBadRequest, errors.New("fact_id or url query parameter is required")}
	}

	if factID != "" {
		parsed, ok := parseID(factID)
		if !ok {
			return diagnostics.ProvenanceQuery{}, statusError{http.StatusNotFound, diagnostics.ErrNotFound}
		}
		factID = parsed
	}

	return diagnostics.ProvenanceQuery{
		FactID: factID,
		URL:    rawURL,
		Quote:  quote,
	}, nil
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
