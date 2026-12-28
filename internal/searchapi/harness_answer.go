package searchapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/auth"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/research"
	"web-crawler/internal/retrieval"

	"go.uber.org/zap"
)

const (
	defaultHarnessTimeout = 2 * time.Minute
	maxHarnessBodyBytes   = 16 << 10
)

// HarnessAnswerer runs side-by-side baseline-vs-harness comparison and
// multi-hop question decomposition. *answer.Service implements this directly.
type HarnessAnswerer interface {
	Compare(ctx context.Context, req answer.Request) (answer.CompareResult, error)
	Decompose(ctx context.Context, req answer.Request) (answer.DecomposeResult, error)
}

type harnessAnswerHandler struct {
	logger   *zap.SugaredLogger
	service  HarnessAnswerer
	labs     LabService
	research ResearchService
	turns    Turns
	timeout  time.Duration
}

type harnessQuestionRequest struct {
	Question string `json:"question"`
	// Absent defaults to true because both endpoints are lab-scoped.
	LabOnly *bool `json:"lab_only,omitempty"`
}

func (h *harnessAnswerHandler) compare(w http.ResponseWriter, r *http.Request) {
	h.run(w, r, "compare", func(ctx context.Context, req answer.Request) (any, error) {
		return h.service.Compare(ctx, req)
	})
}

func (h *harnessAnswerHandler) decompose(w http.ResponseWriter, r *http.Request) {
	h.run(w, r, "decompose", func(ctx context.Context, req answer.Request) (any, error) {
		return h.service.Decompose(ctx, req)
	})
}

func (h *harnessAnswerHandler) run(w http.ResponseWriter, r *http.Request, op string, exec func(ctx context.Context, req answer.Request) (any, error)) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "answering is not configured"})
		return
	}

	if h.labs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "labs are not available"})
		return
	}

	labID, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	var body harnessQuestionRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {question, lab_only?}", maxHarnessBodyBytes) {
		return
	}

	question := strings.TrimSpace(body.Question)
	if question == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "question is required"})
		return
	}

	labOnly := true
	if body.LabOnly != nil {
		labOnly = *body.LabOnly
	}

	// Preserve auth user on r.Context() so per-user endpoints resolve cleanly
	// and users with their own endpoint do not hold the shared server model.
	defer h.hold(r.Context())()

	timeout := h.timeout
	if timeout <= 0 {
		timeout = defaultHarnessTimeout
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	ctx = llm.WithUsageScope(ctx, "", labID)

	user, _ := auth.UserFrom(ctx)
	urls, err := labPages(ctx, h.labs, user.ID, []string{labID})
	if err != nil {
		status, message := labFailure(h.log(), err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	req := answer.Request{
		Query:   question,
		OwnerID: user.ID,
		LabURLs: urls,
		LabOnly: labOnly,
		Mode:    retrieval.ModeHybrid,
		Note:    h.coverageNote(ctx, user.ID, labID, question),
	}

	out, err := exec(ctx, req)
	if err != nil {
		status, message := h.failure(op, question, err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	writeJSON(w, http.StatusOK, out)
}

func (h *harnessAnswerHandler) hold(ctx context.Context) func() {
	if h.turns == nil {
		return func() {}
	}

	return h.turns.Hold(ctx)
}

func (h *harnessAnswerHandler) coverageNote(ctx context.Context, userID, labID, question string) string {
	if h.research == nil {
		return ""
	}

	covCtx, cancel := context.WithTimeout(ctx, coverageTimeout)
	defer cancel()

	fits, err := h.research.Coverage(covCtx, userID, []string{labID}, question)
	if err != nil {
		if !errors.Is(err, research.ErrUnavailable) && !errors.Is(err, context.DeadlineExceeded) {
			h.log().Warnw("Failed to compute lab coverage for harness answer", "lab_id", labID, "error", err)
		}

		return ""
	}

	if !slices.ContainsFunc(fits, func(f research.Fit) bool { return f.Researched }) {
		return ""
	}

	return thinNote(fits)
}

func (h *harnessAnswerHandler) failure(op, question string, err error) (int, string) {
	switch {
	case errors.Is(err, answer.ErrNoSources):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, llm.ErrNoModel):
		return http.StatusServiceUnavailable, llm.ErrNoModel.Error()
	case errors.Is(err, llm.ErrQuota):
		return http.StatusPaymentRequired, "the chat provider rejected the request: out of credits or quota"
	case errors.Is(err, llm.ErrRateLimit):
		return http.StatusTooManyRequests, "the chat provider rate-limited the request: try again shortly"
	case errors.Is(err, llm.ErrBudgetExceeded):
		return http.StatusTooManyRequests, err.Error()
	case errors.Is(err, llm.ErrAuth):
		return http.StatusBadGateway, "the chat provider rejected the API key"
	case errors.Is(err, retrieval.ErrEmptyQuery), errors.Is(err, retrieval.ErrInvalidRequest),
		errors.Is(err, retrieval.ErrUnknownMode), errors.Is(err, retrieval.ErrNoReranker):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "answering timed out"
	case errors.Is(err, context.Canceled):
		return 499, "request canceled"
	}

	h.log().Errorw("Harness answer failed", "op", op, "query", question, "error", err)

	return http.StatusInternalServerError, "answering failed"
}

func (h *harnessAnswerHandler) log() *zap.SugaredLogger {
	if h.logger != nil {
		return h.logger
	}

	return zap.NewNop().Sugar()
}
