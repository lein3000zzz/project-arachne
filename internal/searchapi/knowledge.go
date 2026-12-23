package searchapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/knowledge"

	"go.uber.org/zap"
)

const (
	defaultKnowledgeTimeout   = 20 * time.Second
	defaultBootstrapTimeout   = 60 * time.Second
	maxKnowledgeBodyBytes     = 256 << 10
	maxKnowledgeListLimit     = 500
	maxKnowledgeHiddenBridges = 100
)

// KnowledgeService is implemented directly by *knowledge.Service.
type KnowledgeService interface {
	CreateConcept(ctx context.Context, ownerID string, in knowledge.ConceptInput) (knowledge.Concept, error)
	UpdateConcept(ctx context.Context, ownerID, conceptID string, upd knowledge.ConceptUpdate) (knowledge.Concept, error)
	GetConcept(ctx context.Context, ownerID, conceptID string) (knowledge.Concept, error)
	GetConceptDetail(ctx context.Context, ownerID, conceptID string) (knowledge.ConceptDetail, error)
	ListConcepts(ctx context.Context, ownerID string, filter knowledge.ListFilter) ([]knowledge.Concept, error)
	DeleteConcept(ctx context.Context, ownerID, conceptID string) error
	CreateEdge(ctx context.Context, ownerID string, in knowledge.EdgeInput) (knowledge.Edge, error)
	ListEdges(ctx context.Context, ownerID string) ([]knowledge.Edge, error)
	DeleteEdge(ctx context.Context, ownerID, edgeID string) error
	BootstrapFromFacts(ctx context.Context, ownerID, topicID string) (knowledge.BootstrapResult, error)
	CrystallizeTurn(ctx context.Context, ownerID, threadID, turnID string) (knowledge.Concept, error)
	HiddenBridges(ctx context.Context, ownerID string, maxResults int) ([]knowledge.HiddenBridge, error)
	FindPath(ctx context.Context, ownerID, fromID, toID string) (knowledge.PathResult, error)
	BuildOverview(ctx context.Context, ownerID string) (knowledge.Overview, error)
	BuildIdeasGraph(ctx context.Context, ownerID string) (knowledge.IdeasGraph, error)
}

// QuestionLedgerService is implemented by *knowledge.Service. A KnowledgeService
// without it keeps no question ledger.
type QuestionLedgerService interface {
	QuestionLedger(ctx context.Context, ownerID string, filter knowledge.LedgerFilter) (knowledge.QuestionLedger, error)
	ResolveQuestion(ctx context.Context, ownerID, questionID string, req knowledge.ResolveRequest) (knowledge.LedgerQuestion, error)
	ReopenQuestion(ctx context.Context, ownerID, questionID string) (knowledge.LedgerQuestion, error)
	AcceptAnswer(ctx context.Context, ownerID string, edge knowledge.Edge) error
}

type knowledgeHandler struct {
	logger         *zap.SugaredLogger
	service        KnowledgeService
	questions      QuestionLedgerService
	requestTimeout time.Duration
}

type knowledgeBootstrapRequest struct {
	TopicID string `json:"topic_id,omitempty"`
}

type knowledgeCrystallizeRequest struct {
	ThreadID string `json:"thread_id"`
	TurnID   string `json:"turn_id"`
}

func (h *knowledgeHandler) listConcepts(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	q := r.URL.Query()
	limit := 0
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > maxKnowledgeListLimit {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "limit must be an integer in [1, 500]"})
			return
		}
		limit = v
	}

	filter := knowledge.ListFilter{
		TopicID:    strings.TrimSpace(q.Get("topic_id")),
		Kind:       strings.TrimSpace(q.Get("kind")),
		Authorship: strings.TrimSpace(q.Get("authorship")),
		Status:     strings.TrimSpace(q.Get("status")),
		Query:      strings.TrimSpace(q.Get("q")),
		Limit:      limit,
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	concepts, err := h.service.ListConcepts(ctx, user.ID, filter)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}
	if concepts == nil {
		concepts = []knowledge.Concept{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"concepts": concepts})
}

func (h *knowledgeHandler) createConcept(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	var in knowledge.ConceptInput
	if !decodeBodyLimit(w, r, &in, "body must be JSON concept payload", maxKnowledgeBodyBytes) {
		return
	}
	in = knowledge.SanitizeConceptInput(in)

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	created, err := h.service.CreateConcept(ctx, user.ID, in)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusCreated, created)
}

func (h *knowledgeHandler) getConcept(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: knowledge.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	detail, err := h.service.GetConceptDetail(ctx, user.ID, id)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusOK, detail)
}

func (h *knowledgeHandler) updateConcept(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: knowledge.ErrNotFound.Error()})
		return
	}

	var upd knowledge.ConceptUpdate
	if !decodeBodyLimit(w, r, &upd, "body must be JSON concept update payload", maxKnowledgeBodyBytes) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	updated, err := h.service.UpdateConcept(ctx, user.ID, id, upd)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

func (h *knowledgeHandler) deleteConcept(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: knowledge.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	if err := h.service.DeleteConcept(ctx, user.ID, id); err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *knowledgeHandler) createEdge(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	var in knowledge.EdgeInput
	if !decodeBodyLimit(w, r, &in, "body must be JSON: {from_concept_id, to_concept_id, relation, rationale?, authorship?, confidence?}", maxKnowledgeBodyBytes) {
		return
	}
	in = knowledge.SanitizeEdgeInput(in)

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	edge, err := h.service.CreateEdge(ctx, user.ID, in)
	// Over HTTP it is the user who draws the edge: their answer is accepted.
	if err == nil && h.questions != nil {
		err = h.questions.AcceptAnswer(ctx, user.ID, edge)
	}
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusCreated, edge)
}

func (h *knowledgeHandler) deleteEdge(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: knowledge.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	if err := h.service.DeleteEdge(ctx, user.ID, id); err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *knowledgeHandler) bootstrap(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	var body knowledgeBootstrapRequest
	if r.Body != nil {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBrainBodyBytes))
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Error: "request body too large"})
				return
			}
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "body must be JSON: {topic_id?}"})
			return
		}
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
			if err := json.Unmarshal(trimmed, &body); err != nil {
				writeJSON(w, http.StatusBadRequest, errorResponse{Error: "body must be JSON: {topic_id?}"})
				return
			}
		}
	}

	topicID := strings.TrimSpace(body.TopicID)
	if topicID == "" {
		topicID = strings.TrimSpace(r.URL.Query().Get("topic_id"))
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.bootstrapTimeout())
	defer cancel()

	res, err := h.service.BootstrapFromFacts(ctx, user.ID, topicID)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusOK, res)
}

func (h *knowledgeHandler) crystallize(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	var body knowledgeCrystallizeRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {thread_id, turn_id}", maxBrainBodyBytes) {
		return
	}

	threadID := strings.TrimSpace(body.ThreadID)
	turnID := strings.TrimSpace(body.TurnID)
	if threadID == "" || turnID == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "thread_id and turn_id are required"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	concept, err := h.service.CrystallizeTurn(ctx, user.ID, threadID, turnID)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusCreated, concept)
}

func (h *knowledgeHandler) hiddenBridges(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	limit := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > maxKnowledgeHiddenBridges {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "limit must be an integer in [1, 100]"})
			return
		}
		limit = v
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	bridges, err := h.service.HiddenBridges(ctx, user.ID, limit)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}
	if bridges == nil {
		bridges = []knowledge.HiddenBridge{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"bridges": bridges})
}

func (h *knowledgeHandler) shortestPath(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	q := r.URL.Query()
	fromID := strings.TrimSpace(q.Get("from"))
	toID := strings.TrimSpace(q.Get("to"))
	if fromID == "" || toID == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "from and to query parameters are required"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	path, err := h.service.FindPath(ctx, user.ID, fromID, toID)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}
	if path.Nodes == nil {
		path.Nodes = []knowledge.ConceptSummary{}
	}
	if path.Edges == nil {
		path.Edges = []knowledge.Edge{}
	}

	writeJSON(w, http.StatusOK, path)
}

func (h *knowledgeHandler) overview(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	ov, err := h.service.BuildOverview(ctx, user.ID)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}
	if ov.Themes == nil {
		ov.Themes = []knowledge.ThemeSummary{}
	}
	if ov.KeystoneConcepts == nil {
		ov.KeystoneConcepts = []knowledge.ConceptSummary{}
	}
	if ov.HiddenBridges == nil {
		ov.HiddenBridges = []knowledge.HiddenBridge{}
	}
	if ov.ContestedConcepts == nil {
		ov.ContestedConcepts = []knowledge.ConceptSummary{}
	}
	if ov.OpenQuestions == nil {
		ov.OpenQuestions = []knowledge.OpenQuestionItem{}
	}
	if ov.ThemeSuggestions == nil {
		ov.ThemeSuggestions = []knowledge.ThemeSuggestionSummary{}
	}

	writeJSON(w, http.StatusOK, ov)
}

func (h *knowledgeHandler) ideasGraph(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "knowledge graph is not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	graph, err := h.service.BuildIdeasGraph(ctx, user.ID)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}
	if graph.Nodes == nil {
		graph.Nodes = []knowledge.IdeaNode{}
	}
	if graph.Edges == nil {
		graph.Edges = []knowledge.IdeaEdge{}
	}

	writeJSON(w, http.StatusOK, graph)
}

// GET /api/knowledge/questions/ledger
func (h *knowledgeHandler) questionLedger(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := knowledge.LedgerFilter{Status: q.Get("status"), TopicID: strings.TrimSpace(q.Get("topic_id"))}
	if filter.TopicID == "" {
		filter.TopicID = strings.TrimSpace(q.Get("lab_id"))
	}

	if raw := q.Get("include_resolved"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "include_resolved must be true or false"})
			return
		}
		filter.IncludeResolved = v
	}
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > maxKnowledgeListLimit {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "limit must be an integer in [1, 500]"})
			return
		}
		filter.Limit = v
	}

	h.withQuestions(w, r, func(ctx context.Context, owner string) (any, error) {
		return h.questions.QuestionLedger(ctx, owner, filter)
	})
}

// POST /api/knowledge/questions/{id}/resolve
func (h *knowledgeHandler) resolveQuestion(w http.ResponseWriter, r *http.Request) {
	var req knowledge.ResolveRequest
	if r.ContentLength != 0 && !decodeBodyLimit(w, r, &req, "body must be JSON: {action?, edge_id? | concept_id? | thread_id? and turn_id?, rationale?}", maxKnowledgeBodyBytes) {
		return
	}

	h.withQuestions(w, r, func(ctx context.Context, owner string) (any, error) {
		return h.questions.ResolveQuestion(ctx, owner, r.PathValue("id"), req)
	})
}

// POST /api/knowledge/questions/{id}/reopen
func (h *knowledgeHandler) reopenQuestion(w http.ResponseWriter, r *http.Request) {
	h.withQuestions(w, r, func(ctx context.Context, owner string) (any, error) {
		return h.questions.ReopenQuestion(ctx, owner, r.PathValue("id"))
	})
}

func (h *knowledgeHandler) withQuestions(w http.ResponseWriter, r *http.Request, do func(ctx context.Context, owner string) (any, error)) {
	if h.questions == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "the question ledger is not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	body, err := do(ctx, user.ID)
	if err != nil {
		status, msg := h.failure(err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusOK, body)
}

func (h *knowledgeHandler) reqTimeout() time.Duration {
	if h.requestTimeout > 0 {
		return h.requestTimeout
	}
	return defaultKnowledgeTimeout
}

func (h *knowledgeHandler) bootstrapTimeout() time.Duration {
	if h.requestTimeout > defaultBootstrapTimeout {
		return h.requestTimeout
	}
	return defaultBootstrapTimeout
}

func (h *knowledgeHandler) failure(err error) (int, string) {
	switch {
	case errors.Is(err, knowledge.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, knowledge.ErrUngrounded):
		return http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, knowledge.ErrConflict):
		return http.StatusConflict, err.Error()
	case errors.Is(err, knowledge.ErrInvalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, knowledge.ErrUnavailable):
		return http.StatusServiceUnavailable, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "the request timed out"
	case errors.Is(err, context.Canceled):
		return 499, "request canceled"
	}

	h.log().Errorw("Knowledge request failed", "error", err)

	return http.StatusInternalServerError, "knowledge request failed"
}

func (h *knowledgeHandler) log() *zap.SugaredLogger {
	if h.logger != nil {
		return h.logger
	}
	return zap.NewNop().Sugar()
}
