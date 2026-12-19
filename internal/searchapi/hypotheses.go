package searchapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"

	"go.uber.org/zap"
)

const (
	hypothesesTimeout      = 15 * time.Second
	defaultEvaluateTimeout = 60 * time.Second
	maxHypothesisBodyBytes = 16 << 10
)

type HypothesisService interface {
	Create(ctx context.Context, ownerID, labID, statement, notes string) (hypotheses.Hypothesis, error)
	List(ctx context.Context, ownerID, labID string) ([]hypotheses.Hypothesis, error)
	Get(ctx context.Context, ownerID, labID, id string) (hypotheses.Hypothesis, error)
	Update(ctx context.Context, ownerID, labID, id string, in hypotheses.UpdateInput) (hypotheses.Hypothesis, error)
	Delete(ctx context.Context, ownerID, labID, id string) error
	Evaluate(ctx context.Context, ownerID, labID, id string) (hypotheses.Hypothesis, error)
	ExportMarkdown(ctx context.Context, ownerID, labID, id string) (string, error)
}

type hypothesesHandler struct {
	logger      *zap.SugaredLogger
	service     HypothesisService
	turns       Turns
	evalTimeout time.Duration
}

type createHypothesisRequest struct {
	Statement string `json:"statement"`
	Notes     string `json:"notes"`
}

type updateHypothesisRequest struct {
	Statement *string `json:"statement"`
	Notes     *string `json:"notes"`
	Status    *string `json:"status"`
}

func (h *hypothesesHandler) list(w http.ResponseWriter, r *http.Request) {
	h.inLab(w, r, hypothesesTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		list, err := h.service.List(ctx, owner, lab)
		if err != nil {
			return 0, nil, err
		}

		if list == nil {
			list = []hypotheses.Hypothesis{}
		}

		return http.StatusOK, map[string]any{"hypotheses": list}, nil
	})
}

func (h *hypothesesHandler) create(w http.ResponseWriter, r *http.Request) {
	var req createHypothesisRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {statement, notes?}", maxHypothesisBodyBytes) {
		return
	}

	h.inLab(w, r, hypothesesTimeout, func(ctx context.Context, owner, lab string) (int, any, error) {
		created, err := h.service.Create(ctx, owner, lab, req.Statement, req.Notes)
		return http.StatusCreated, created, err
	})
}

func (h *hypothesesHandler) update(w http.ResponseWriter, r *http.Request) {
	var req updateHypothesisRequest
	if !decodeBodyLimit(w, r, &req, "body must be JSON: {statement?, notes?, status?}", maxHypothesisBodyBytes) {
		return
	}

	h.withHypothesis(w, r, hypothesesTimeout, func(ctx context.Context, owner, lab, id string) (int, any, error) {
		updated, err := h.service.Update(ctx, owner, lab, id, hypotheses.UpdateInput{
			Statement: req.Statement,
			Notes:     req.Notes,
			Status:    req.Status,
		})
		return http.StatusOK, updated, err
	})
}

func (h *hypothesesHandler) delete(w http.ResponseWriter, r *http.Request) {
	h.withHypothesis(w, r, hypothesesTimeout, func(ctx context.Context, owner, lab, id string) (int, any, error) {
		return http.StatusNoContent, nil, h.service.Delete(ctx, owner, lab, id)
	})
}

func (h *hypothesesHandler) evaluate(w http.ResponseWriter, r *http.Request) {
	timeout := h.evalTimeout
	if timeout <= 0 {
		timeout = defaultEvaluateTimeout
	}

	h.withHypothesis(w, r, timeout, func(ctx context.Context, owner, lab, id string) (int, any, error) {
		if h.turns != nil {
			defer h.turns.Hold(ctx)()
		}

		evaluated, err := h.service.Evaluate(ctx, owner, lab, id)
		return http.StatusOK, evaluated, err
	})
}

func (h *hypothesesHandler) markdown(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "hypotheses are not available"})
		return
	}

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "md"
	}

	switch format {
	case "md", "tex", "bib":
	default:
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "format must be md, tex, or bib"})
		return
	}

	lab, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	id, ok := parseID(r.PathValue("hypothesis"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: hypotheses.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), hypothesesTimeout)
	defer cancel()

	var (
		body        string
		contentType string
		err         error
	)

	switch format {
	case "md":
		contentType = "text/markdown; charset=utf-8"
		body, err = h.service.ExportMarkdown(ctx, user.ID, lab, id)
	case "tex":
		contentType = "application/x-tex; charset=utf-8"
		var hyp hypotheses.Hypothesis
		hyp, err = h.service.Get(ctx, user.ID, lab, id)
		if err == nil {
			body = hypotheses.ExportLaTeX(hyp)
		}
	case "bib":
		contentType = "text/x-bibtex; charset=utf-8"
		var hyp hypotheses.Hypothesis
		hyp, err = h.service.Get(ctx, user.ID, lab, id)
		if err == nil {
			body = hypotheses.ExportBibTeX(hyp)
		}
	}

	if err != nil {
		status, message := h.failure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="hypothesis-`+id+`.`+format+`"`)
	_, _ = io.WriteString(w, body)
}

func (h *hypothesesHandler) inLab(w http.ResponseWriter, r *http.Request, timeout time.Duration, do func(ctx context.Context, owner, lab string) (int, any, error)) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "hypotheses are not available"})
		return
	}

	lab, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	h.run(w, r, timeout, func(ctx context.Context, owner string) (int, any, error) {
		return do(ctx, owner, lab)
	})
}

func (h *hypothesesHandler) withHypothesis(w http.ResponseWriter, r *http.Request, timeout time.Duration, do func(ctx context.Context, owner, lab, id string) (int, any, error)) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "hypotheses are not available"})
		return
	}

	lab, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	id, ok := parseID(r.PathValue("hypothesis"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: hypotheses.ErrNotFound.Error()})
		return
	}

	h.run(w, r, timeout, func(ctx context.Context, owner string) (int, any, error) {
		return do(ctx, owner, lab, id)
	})
}

func (h *hypothesesHandler) run(w http.ResponseWriter, r *http.Request, timeout time.Duration, do func(ctx context.Context, owner string) (int, any, error)) {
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

func (h *hypothesesHandler) failure(err error) (int, string) {
	switch {
	case errors.Is(err, hypotheses.ErrNotFound), errors.Is(err, labs.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, hypotheses.ErrInvalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, hypotheses.ErrUnavailable), errors.Is(err, llm.ErrNoModel):
		return http.StatusServiceUnavailable, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "hypothesis request timed out"
	}

	h.logger.Errorw("Hypothesis request failed", "error", err)

	return http.StatusInternalServerError, "hypothesis request failed"
}
