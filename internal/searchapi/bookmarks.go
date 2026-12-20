package searchapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/bookmarks"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	defaultBookmarksTimeout = 15 * time.Second
	maxBookmarksBodyBytes   = 32 << 10
)

// BookmarkService is implemented directly by *bookmarks.Service.
type BookmarkService interface {
	List(ctx context.Context, ownerID, kind, collection string) ([]bookmarks.Bookmark, error)
	Save(ctx context.Context, ownerID string, req bookmarks.SaveRequest) (bookmarks.Bookmark, error)
	Delete(ctx context.Context, ownerID string, id uuid.UUID) error
	Collections(ctx context.Context, ownerID string) ([]string, error)
}

type bookmarksHandler struct {
	logger         *zap.SugaredLogger
	service        BookmarkService
	requestTimeout time.Duration
}

// GET /api/bookmarks?kind=...&collection=...
func (h *bookmarksHandler) list(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	collection := strings.TrimSpace(r.URL.Query().Get("collection"))

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	items, err := h.service.List(ctx, user.ID, kind, collection)
	if err != nil {
		h.writeError(w, "list", err)
		return
	}
	if items == nil {
		items = []bookmarks.Bookmark{}
	}

	cols, err := h.service.Collections(ctx, user.ID)
	if err != nil {
		h.writeError(w, "collections", err)
		return
	}
	if cols == nil {
		cols = []string{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"bookmarks":   items,
		"collections": cols,
	})
}

// POST /api/bookmarks
func (h *bookmarksHandler) save(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	var req bookmarks.SaveRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {kind, target_id, title?, url?, note?, collection?}", maxBookmarksBodyBytes) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	saved, err := h.service.Save(ctx, user.ID, req)
	if err != nil {
		h.writeError(w, "save", err)
		return
	}

	writeJSON(w, http.StatusCreated, saved)
}

// DELETE /api/bookmarks/{id}
func (h *bookmarksHandler) remove(w http.ResponseWriter, r *http.Request) {
	user, ok := h.requireReady(w, r)
	if !ok {
		return
	}

	id, ok := parseBookmarkUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: bookmarks.ErrNotFound.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	if err := h.service.Delete(ctx, user.ID, id); err != nil {
		h.writeError(w, "delete", err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *bookmarksHandler) requireReady(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "bookmarks are not available"})
		return auth.User{}, false
	}

	user, ok := auth.UserFrom(r.Context())
	if !ok || strings.TrimSpace(user.ID) == "" {
		writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "authentication required"})
		return auth.User{}, false
	}

	return user, true
}

func (h *bookmarksHandler) reqTimeout() time.Duration {
	if h.requestTimeout > 0 {
		return h.requestTimeout
	}
	return defaultBookmarksTimeout
}

func (h *bookmarksHandler) writeError(w http.ResponseWriter, op string, err error) {
	status, msg := h.mapError(op, err)
	writeJSON(w, status, errorResponse{Error: msg})
}

func (h *bookmarksHandler) mapError(op string, err error) (int, string) {
	switch {
	case errors.Is(err, bookmarks.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, bookmarks.ErrInvalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "the request timed out"
	case errors.Is(err, context.Canceled):
		return 499, "request canceled"
	}

	h.log().Errorw("Bookmark request failed", "op", op, "error", err)
	return http.StatusInternalServerError, "bookmark request failed"
}

func (h *bookmarksHandler) log() *zap.SugaredLogger {
	if h.logger != nil {
		return h.logger
	}
	return zap.NewNop().Sugar()
}

func parseBookmarkUUID(raw string) (uuid.UUID, bool) {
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
