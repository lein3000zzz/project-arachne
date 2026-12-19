package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/matrices"

	"go.uber.org/zap"
)

type MatrixService interface {
	SuggestColumns(ctx context.Context, ownerID, labID, prompt string) ([]matrices.Column, error)
	Build(ctx context.Context, ownerID, labID, title, prompt string, columns []matrices.Column) (matrices.Matrix, error)
	List(ctx context.Context, ownerID, labID string) ([]matrices.Matrix, error)
	Get(ctx context.Context, ownerID, id string) (matrices.Matrix, error)
	Delete(ctx context.Context, ownerID, id string) error
}

type matricesHandler struct {
	logger         *zap.SugaredLogger
	service        MatrixService
	suggestTimeout time.Duration
}

const matricesTimeout = 15 * time.Second

type suggestMatrixColumnsRequest struct {
	Prompt string `json:"prompt"`
}

type buildMatrixRequest struct {
	Title   string            `json:"title"`
	Prompt  string            `json:"prompt"`
	Columns []matrices.Column `json:"columns"`
}

func (h *matricesHandler) suggestColumns(w http.ResponseWriter, r *http.Request) {
	var req suggestMatrixColumnsRequest
	if !decodeOptionalLabBody(w, r, &req, "body must be JSON: {prompt?}") {
		return
	}

	h.inLab(w, r, h.suggestTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		cols, err := h.service.SuggestColumns(ctx, owner, lab, req.Prompt)
		return http.StatusOK, map[string]any{"columns": cols}, err
	})
}

func (h *matricesHandler) build(w http.ResponseWriter, r *http.Request) {
	var req buildMatrixRequest
	if !decodeLabBody(w, r, &req, "body must be JSON: {title?, prompt?, columns: [{key?, name, description?}]}") {
		return
	}

	h.inLab(w, r, matricesTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		m, err := h.service.Build(ctx, owner, lab, req.Title, req.Prompt, req.Columns)
		return http.StatusAccepted, m, err
	})
}

func (h *matricesHandler) list(w http.ResponseWriter, r *http.Request) {
	h.inLab(w, r, matricesTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		list, err := h.service.List(ctx, owner, lab)
		return http.StatusOK, map[string]any{"matrices": list}, err
	})
}

func (h *matricesHandler) get(w http.ResponseWriter, r *http.Request) {
	h.matrix(w, r, func(ctx context.Context, owner, id string) (int, any, error) {
		m, err := h.service.Get(ctx, owner, id)
		return http.StatusOK, m, err
	})
}

func (h *matricesHandler) delete(w http.ResponseWriter, r *http.Request) {
	h.matrix(w, r, func(ctx context.Context, owner, id string) (int, any, error) {
		return http.StatusNoContent, nil, h.service.Delete(ctx, owner, id)
	})
}

func (h *matricesHandler) export(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "md"
	}

	var (
		contentType string
		render      func(matrices.Matrix) string
	)

	switch format {
	case "md":
		contentType, render = "text/markdown; charset=utf-8", matrices.ExportMarkdown
	case "csv":
		contentType, render = "text/csv; charset=utf-8", matrices.ExportCSV
	case "tex":
		contentType, render = "application/x-tex; charset=utf-8", matrices.ExportLaTeX
	default:
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "format must be md, csv, or tex"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: matrices.ErrNotFound.Error()})
		return
	}

	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "evidence matrices are not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), matricesTimeout)
	defer cancel()

	m, err := h.service.Get(ctx, user.ID, id)
	if err != nil {
		status, message := h.failure(err)
		writeJSON(w, status, errorResponse{Error: message})

		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="matrix-`+m.ID+`.`+format+`"`)
	_, _ = io.WriteString(w, render(m))
}

func (h *matricesHandler) inLab(w http.ResponseWriter, r *http.Request, timeout time.Duration, do func(ctx context.Context, owner, lab string) (int, any, error)) {
	lab, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	h.run(w, r, timeout, func(ctx context.Context, owner string) (int, any, error) { return do(ctx, owner, lab) })
}

func (h *matricesHandler) matrix(w http.ResponseWriter, r *http.Request, do func(ctx context.Context, owner, id string) (int, any, error)) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: matrices.ErrNotFound.Error()})
		return
	}

	h.run(w, r, matricesTimeout, func(ctx context.Context, owner string) (int, any, error) { return do(ctx, owner, id) })
}

func (h *matricesHandler) run(w http.ResponseWriter, r *http.Request, timeout time.Duration, do func(ctx context.Context, owner string) (int, any, error)) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "evidence matrices are not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	status, body, err := do(ctx, user.ID)
	if err != nil {
		status, message := h.failure(err)
		writeJSON(w, status, errorResponse{Error: message})

		return
	}

	if body == nil {
		w.WriteHeader(status)
		return
	}

	writeJSON(w, status, body)
}

func (h *matricesHandler) failure(err error) (int, string) {
	switch {
	case errors.Is(err, matrices.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, matrices.ErrInvalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, matrices.ErrUnavailable):
		return http.StatusServiceUnavailable, err.Error()
	case errors.Is(err, llm.ErrNoModel):
		return http.StatusServiceUnavailable, llm.ErrNoModel.Error()
	}

	return labFailure(h.logger, err)
}

func decodeOptionalLabBody(w http.ResponseWriter, r *http.Request, into any, usage string) bool {
	if r.Body == nil {
		return true
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLabBodyBytes))
	dec.DisallowUnknownFields()

	if err := dec.Decode(into); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: usage})
		return false
	}

	return true
}
