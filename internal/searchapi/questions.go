package searchapi

import (
	"context"
	"net/http"
	"web-crawler/internal/questions"
)

// QuestionLog is optional: without it, labs list no gaps.
type QuestionLog interface {
	Asked(ctx context.Context, labIDs []string, question, gap string) error
	Gaps(ctx context.Context, ownerID, labID string) ([]questions.Question, error)
	Dismiss(ctx context.Context, ownerID, labID, question string) error
}

type questionsHandler struct {
	log  QuestionLog
	labs *labsHandler
}

// gaps is the questions a lab could not answer from its own pages.
func (h *questionsHandler) gaps(w http.ResponseWriter, r *http.Request) {
	if h.log == nil {
		writeJSON(w, http.StatusOK, map[string]any{"gaps": []questions.Question{}})
		return
	}

	h.labs.withLab(w, r, func(ctx context.Context, owner, lab string) (int, any, error) {
		gaps, err := h.log.Gaps(ctx, owner, lab)
		if gaps == nil {
			gaps = []questions.Question{}
		}

		return http.StatusOK, map[string]any{"gaps": gaps}, err
	})
}

type dismissRequest struct {
	Question string `json:"question"`
}

func (h *questionsHandler) dismiss(w http.ResponseWriter, r *http.Request) {
	if h.log == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "questions are not kept on this server"})
		return
	}

	var req dismissRequest
	if !decodeLabBody(w, r, &req, "body must be JSON: {question}") {
		return
	}

	h.labs.withLab(w, r, func(ctx context.Context, owner, lab string) (int, any, error) {
		return http.StatusOK, map[string]bool{"dismissed": true}, h.log.Dismiss(ctx, owner, lab, req.Question)
	})
}
