package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/history"
	"web-crawler/internal/retrieval"

	"go.uber.org/zap"
)

const historyTimeout = 5 * time.Second

// HistoryService is optional: without it history is neither kept nor served.
type HistoryService interface {
	Add(ctx context.Context, d history.Detail) (history.Entry, error)
	UpdateResult(ctx context.Context, ownerID, id string, result json.RawMessage, abstain bool) error
	List(ctx context.Context, ownerID string, filter history.Filter) ([]history.Entry, error)
	Get(ctx context.Context, ownerID, id string) (history.Detail, error)
	Delete(ctx context.Context, ownerID, id string) error
	Clear(ctx context.Context, ownerID string) error
}

type historyHandler struct {
	logger  *zap.SugaredLogger
	service HistoryService
}

func (h *historyHandler) list(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []history.Entry{}})
		return
	}

	q := r.URL.Query()
	filter := history.Filter{
		Query: strings.TrimSpace(q.Get("q")),
		Kind:  history.Kind(strings.TrimSpace(q.Get("kind"))),
	}

	if filter.Kind != "" && !history.ValidKind(filter.Kind) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "kind must be answer, web, or search"})
		return
	}

	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "limit must be a positive integer"})
			return
		}

		filter.Limit = limit
	}

	if rawLab := strings.TrimSpace(q.Get("lab")); rawLab != "" {
		labID, ok := optionalID(rawLab)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{"entries": []history.Entry{}})
			return
		}

		filter.LabID = labID
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), historyTimeout)
	defer cancel()

	entries, err := h.service.List(ctx, user.ID, filter)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	if entries == nil {
		entries = []history.Entry{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (h *historyHandler) get(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "history is not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: history.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), historyTimeout)
	defer cancel()

	detail, err := h.service.Get(ctx, user.ID, id)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusOK, detail)
}

func (h *historyHandler) delete(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "history is not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: history.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), historyTimeout)
	defer cancel()

	if err := h.service.Delete(ctx, user.ID, id); err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *historyHandler) clear(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "history is not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), historyTimeout)
	defer cancel()

	if err := h.service.Clear(ctx, user.ID); err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *historyHandler) failure(err error) (int, string) {
	switch {
	case errors.Is(err, history.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, history.ErrInvalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "history request timed out"
	}

	h.logger.Warnw("History request failed", "error", err)

	return http.StatusInternalServerError, "history request failed"
}

func recordSearchHistory(ctx context.Context, logger *zap.SugaredLogger, svc HistoryService, r *http.Request, req retrieval.Request, resp Response) {
	if svc == nil {
		return
	}

	user, ok := auth.UserFrom(r.Context())
	if !ok || user.ID == "" {
		return
	}

	raw, err := json.Marshal(resp)
	if err != nil {
		logger.Warnw("Failed to encode search history snapshot", "error", err)
		return
	}

	labIDs, _ := labIDsOf(r)

	preview := ""
	if len(resp.Results) > 0 {
		first := resp.Results[0]
		switch {
		case first.Title != "" && first.Snippet != "":
			preview = first.Title + " — " + first.Snippet
		case first.Title != "":
			preview = first.Title
		default:
			preview = first.Snippet
		}
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancel()

	if _, err := svc.Add(writeCtx, history.Detail{
		Entry: history.Entry{
			OwnerID:       user.ID,
			Kind:          history.KindSearch,
			Query:         req.Query,
			LabIDs:        labIDs,
			Mode:          string(req.Mode),
			Host:          req.Host,
			AnswerPreview: preview,
			SourcesCount:  len(resp.Results),
		},
		Result: raw,
	}); err != nil {
		logger.Warnw("Failed to save search history", "error", err)
	}
}
