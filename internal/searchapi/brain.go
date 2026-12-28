package searchapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/auth"
	"web-crawler/internal/brain"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	defaultBrainTimeout       = 15 * time.Second
	defaultBrainAnswerTimeout = 2 * time.Minute
	defaultBrainSearchLimit   = 10
	maxBrainSearchLimit       = 50
	maxBrainBodyBytes         = 32 << 10
	maxBrainScopeTopics       = 100
	maxBrainScopeTags         = 100

	brainAskModeAnswer    = "answer"
	brainAskModeCompare   = "compare"
	brainAskModeDecompose = "decompose"
)

// BrainService is implemented directly by *brain.Service.
type BrainService interface {
	ListTopics(ctx context.Context, ownerID string) ([]brain.TopicSummary, error)
	ListTags(ctx context.Context, ownerID string) ([]brain.TagSummary, error)
	SetTopicTags(ctx context.Context, ownerID string, topicID uuid.UUID, tags []string) ([]string, error)
	SetPageTags(ctx context.Context, ownerID string, pageURL string, tags []string) ([]string, error)
	RecomputeTopicTags(ctx context.Context, ownerID string, topicID uuid.UUID) ([]string, error)
	RejectTopicTag(ctx context.Context, ownerID string, topicID uuid.UUID, tag string) ([]string, error)
	Resolve(ctx context.Context, ownerID string, filter brain.ScopeFilter) (brain.ScopeResolution, error)
	TagPage(ctx context.Context, ownerID string, topicID uuid.UUID, pageURL, assignedBy string) error
	UntagPage(ctx context.Context, ownerID string, topicID uuid.UUID, pageURL string) error
	TopicsForPage(ctx context.Context, ownerID string, pageURL string) ([]brain.TopicSummary, error)
}

type brainHandler struct {
	logger         *zap.SugaredLogger
	service        BrainService
	hierarchy      BrainHierarchyService
	answerer       Answerer
	harness        HarnessAnswerer
	searcher       Searcher
	turns          Turns
	requestTimeout time.Duration
	answerTimeout  time.Duration
	defaultLimit   int
	maxLimit       int
}

type brainScopeRequest struct {
	Include     []uuid.UUID `json:"include,omitempty"`
	Exclude     []uuid.UUID `json:"exclude,omitempty"`
	IncludeTags []string    `json:"include_tags,omitempty"`
	ExcludeTags []string    `json:"exclude_tags,omitempty"`
	Match       string      `json:"match,omitempty"`
}

type brainAskRequest struct {
	Question    string      `json:"question"`
	Include     []uuid.UUID `json:"include,omitempty"`
	Exclude     []uuid.UUID `json:"exclude,omitempty"`
	IncludeTags []string    `json:"include_tags,omitempty"`
	ExcludeTags []string    `json:"exclude_tags,omitempty"`
	Match       string      `json:"match,omitempty"`
	Mode        string      `json:"mode,omitempty"`
}

type brainAskResponse struct {
	Scope   brain.ScopeResolution `json:"scope"`
	Mode    string                `json:"mode"`
	Empty   bool                  `json:"empty,omitempty"`
	Message string                `json:"message,omitempty"`
	Result  any                   `json:"result"`
}

type brainSearchRequest struct {
	Q           string      `json:"q"`
	Include     []uuid.UUID `json:"include,omitempty"`
	Exclude     []uuid.UUID `json:"exclude,omitempty"`
	IncludeTags []string    `json:"include_tags,omitempty"`
	ExcludeTags []string    `json:"exclude_tags,omitempty"`
	Match       string      `json:"match,omitempty"`
	Limit       int         `json:"limit,omitempty"`
}

type brainSearchResponse struct {
	Scope   brain.ScopeResolution `json:"scope"`
	Results []retrieval.Result    `json:"results"`
}

type brainTagPageRequest struct {
	PageURL    string `json:"page_url"`
	AssignedBy string `json:"assigned_by,omitempty"`
}

type brainUntagPageRequest struct {
	PageURL string `json:"page_url"`
}

type brainSetTopicTagsRequest struct {
	Tags []string `json:"tags"`
}

type brainSetPageTagsRequest struct {
	PageURL string   `json:"page_url"`
	Tags    []string `json:"tags"`
}

func (h *brainHandler) topics(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	list, err := h.service.ListTopics(ctx, user.ID)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if list == nil {
		list = []brain.TopicSummary{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"topics": list})
}

func (h *brainHandler) tags(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	list, err := h.service.ListTags(ctx, user.ID)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if list == nil {
		list = []brain.TagSummary{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"tags": list})
}

func (h *brainHandler) setTopicTags(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	topicID, ok := parseTopicUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: brain.ErrNotFound.Error()})
		return
	}

	var body brainSetTopicTagsRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {tags}", maxBrainBodyBytes) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	tags, err := h.service.SetTopicTags(ctx, user.ID, topicID, body.Tags)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if tags == nil {
		tags = []string{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"topic_id": topicID,
		"tags":     tags,
	})
}

func (h *brainHandler) retagTopic(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	user, ok := auth.UserFrom(r.Context())
	if !ok || strings.TrimSpace(user.ID) == "" {
		writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "authentication required"})
		return
	}

	topicID, ok := parseTopicUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: brain.ErrNotFound.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	tags, err := h.service.RecomputeTopicTags(ctx, user.ID, topicID)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if tags == nil {
		tags = []string{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"topic_id": topicID,
		"tags":     tags,
	})
}

func (h *brainHandler) rejectTopicTag(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	user, ok := auth.UserFrom(r.Context())
	if !ok || strings.TrimSpace(user.ID) == "" {
		writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "authentication required"})
		return
	}

	topicID, ok := parseTopicUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: brain.ErrNotFound.Error()})
		return
	}

	tag := brain.NormalizeTag(r.PathValue("tag"))
	if tag == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "tag is required"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	tags, err := h.service.RejectTopicTag(ctx, user.ID, topicID, tag)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if tags == nil {
		tags = []string{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"topic_id": topicID,
		"tags":     tags,
		"rejected": tag,
	})
}

func (h *brainHandler) setPageTags(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	var body brainSetPageTagsRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {page_url, tags}", maxBrainBodyBytes) {
		return
	}

	pageURL := strings.TrimSpace(body.PageURL)
	if pageURL == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "page_url is required"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	tags, err := h.service.SetPageTags(ctx, user.ID, pageURL, body.Tags)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if tags == nil {
		tags = []string{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"page_url": pageURL,
		"tags":     tags,
	})
}

func (h *brainHandler) previewScope(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	var body brainScopeRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {include?, exclude?, include_tags?, exclude_tags?, match?}", maxBrainBodyBytes) {
		return
	}

	filter, err := scopeFilterWithTags(body.Include, body.Exclude, body.IncludeTags, body.ExcludeTags, body.Match)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	res, err := h.service.Resolve(ctx, user.ID, filter)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	writeJSON(w, http.StatusOK, res)
}

func (h *brainHandler) ask(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	var body brainAskRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {question, include?, exclude?, include_tags?, exclude_tags?, match?, mode?}", maxBrainBodyBytes) {
		return
	}

	question := strings.TrimSpace(body.Question)
	if question == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "question is required"})
		return
	}

	mode, err := normalizeBrainAskMode(body.Mode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	filter, err := scopeFilterWithTags(body.Include, body.Exclude, body.IncludeTags, body.ExcludeTags, body.Match)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	harness := h.resolveHarness()
	if mode == brainAskModeAnswer && h.answerer == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "answering is not configured"})
		return
	}
	if (mode == brainAskModeCompare || mode == brainAskModeDecompose) && harness == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "answering is not configured"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.ansTimeout())
	defer cancel()

	res, err := h.service.Resolve(ctx, user.ID, filter)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	// Avoid wasting an LLM call when the selected topic algebra leaves zero sources.
	if res.Scoped && len(res.PageURLs) == 0 {
		writeJSON(w, http.StatusOK, brainAskResponse{
			Scope:   res,
			Mode:    mode,
			Empty:   true,
			Message: "no matching sources in the selected scope",
			Result:  nil,
		})
		return
	}

	// Preserve auth user on r.Context() so per-user endpoints resolve cleanly.
	defer h.hold(r.Context())()

	if len(filter.Include) == 1 && len(filter.Exclude) == 0 && len(filter.IncludeTags) == 0 && len(filter.ExcludeTags) == 0 {
		ctx = llm.WithUsageScope(ctx, "", filter.Include[0].String())
	}

	req := answer.Request{
		Query:   question,
		OwnerID: user.ID,
		LabURLs: res.PageURLs,
		LabOnly: res.Scoped,
		Mode:    retrieval.ModeHybrid,
	}

	var out any

	switch mode {
	case brainAskModeAnswer:
		out, err = h.answerer.Answer(ctx, req, answer.Events{})
	case brainAskModeCompare:
		out, err = harness.Compare(ctx, req)
	case brainAskModeDecompose:
		out, err = harness.Decompose(ctx, req)
	}

	if err != nil {
		status, message := h.answerFailure(mode, question, err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	writeJSON(w, http.StatusOK, brainAskResponse{
		Scope:  res,
		Mode:   mode,
		Result: out,
	})
}

func (h *brainHandler) search(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}
	if h.searcher == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "search is not configured"})
		return
	}

	var body brainSearchRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {q, include?, exclude?, include_tags?, exclude_tags?, match?, limit?}", maxBrainBodyBytes) {
		return
	}

	query := strings.TrimSpace(body.Q)
	if query == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "q is required"})
		return
	}

	limit, err := h.parseLimit(body.Limit)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	filter, err := scopeFilterWithTags(body.Include, body.Exclude, body.IncludeTags, body.ExcludeTags, body.Match)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	res, err := h.service.Resolve(ctx, user.ID, filter)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if res.Scoped && len(res.PageURLs) == 0 {
		writeJSON(w, http.StatusOK, brainSearchResponse{
			Scope:   res,
			Results: []retrieval.Result{},
		})
		return
	}

	req := retrieval.Request{
		Query: query,
		Limit: limit,
		Mode:  retrieval.ModeHybrid,
	}
	if res.Scoped {
		req.URLs = res.PageURLs
	}

	results, err := h.searcher.Search(ctx, req)
	if err != nil {
		status, message := searchFailure(h.log(), req, err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if results == nil {
		results = []retrieval.Result{}
	}

	writeJSON(w, http.StatusOK, brainSearchResponse{
		Scope:   res,
		Results: results,
	})
}

func (h *brainHandler) tagPage(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	topicID, ok := parseTopicUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: brain.ErrNotFound.Error()})
		return
	}

	var body brainTagPageRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {page_url, assigned_by?}", maxBrainBodyBytes) {
		return
	}

	pageURL := strings.TrimSpace(body.PageURL)
	if pageURL == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "page_url is required"})
		return
	}

	assignedBy := strings.TrimSpace(body.AssignedBy)
	if assignedBy == "" {
		assignedBy = "user"
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	if err := h.service.TagPage(ctx, user.ID, topicID, pageURL, assignedBy); err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"topic_id":    topicID,
		"page_url":    pageURL,
		"assigned_by": assignedBy,
	})
}

func (h *brainHandler) untagPage(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "brain is not available"})
		return
	}

	topicID, ok := parseTopicUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: brain.ErrNotFound.Error()})
		return
	}

	pageURL := strings.TrimSpace(r.URL.Query().Get("page_url"))
	if pageURL == "" {
		var body brainUntagPageRequest
		if !decodeBodyLimit(w, r, &body, "page_url query param or JSON body {page_url} is required", maxBrainBodyBytes) {
			return
		}

		pageURL = strings.TrimSpace(body.PageURL)
	}

	if pageURL == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "page_url is required"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	if err := h.service.UntagPage(ctx, user.ID, topicID, pageURL); err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func scopeFilterFrom(include, exclude []uuid.UUID, match string) (brain.ScopeFilter, error) {
	return scopeFilterWithTags(include, exclude, nil, nil, match)
}

func scopeFilterWithTags(include, exclude []uuid.UUID, includeTags, excludeTags []string, match string) (brain.ScopeFilter, error) {
	if len(include)+len(exclude) > maxBrainScopeTopics {
		return brain.ScopeFilter{}, fmt.Errorf("at most %d topics per scope request", maxBrainScopeTopics)
	}
	if len(includeTags)+len(excludeTags) > maxBrainScopeTags {
		return brain.ScopeFilter{}, fmt.Errorf("at most %d tags per scope request", maxBrainScopeTags)
	}

	if err := brain.ValidateMatch(match); err != nil {
		return brain.ScopeFilter{}, err
	}

	return brain.ScopeFilter{
		Include:     include,
		Exclude:     exclude,
		IncludeTags: brain.NormalizeTags(includeTags),
		ExcludeTags: brain.NormalizeTags(excludeTags),
		Match:       brain.NormalizeMatch(match),
	}, nil
}

func normalizeBrainAskMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "", brainAskModeAnswer:
		return brainAskModeAnswer, nil
	case brainAskModeCompare:
		return brainAskModeCompare, nil
	case brainAskModeDecompose:
		return brainAskModeDecompose, nil
	default:
		return "", fmt.Errorf("mode must be %q, %q, or %q", brainAskModeAnswer, brainAskModeCompare, brainAskModeDecompose)
	}
}

func parseTopicUUID(raw string) (uuid.UUID, bool) {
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

func (h *brainHandler) resolveHarness() HarnessAnswerer {
	if h.harness != nil {
		return h.harness
	}

	if ha, ok := h.answerer.(HarnessAnswerer); ok {
		return ha
	}

	return nil
}

func (h *brainHandler) hold(ctx context.Context) func() {
	if h.turns == nil {
		return func() {}
	}

	return h.turns.Hold(ctx)
}

func (h *brainHandler) reqTimeout() time.Duration {
	if h.requestTimeout > 0 {
		return h.requestTimeout
	}

	return defaultBrainTimeout
}

func (h *brainHandler) ansTimeout() time.Duration {
	if h.answerTimeout > 0 {
		return h.answerTimeout
	}

	return defaultBrainAnswerTimeout
}

func (h *brainHandler) parseLimit(raw int) (int, error) {
	def := h.defaultLimit
	if def <= 0 {
		def = defaultBrainSearchLimit
	}

	maxLim := h.maxLimit
	if maxLim <= 0 {
		maxLim = maxBrainSearchLimit
	}

	if raw == 0 {
		return def, nil
	}
	if raw < 0 || raw > maxLim {
		return 0, fmt.Errorf("limit must be an integer in [1, %d]", maxLim)
	}

	return raw, nil
}

func (h *brainHandler) brainFailure(err error) (int, string) {
	switch {
	case errors.Is(err, brain.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, brain.ErrCycle):
		return http.StatusConflict, err.Error()
	case errors.Is(err, brain.ErrUnsupported):
		return http.StatusServiceUnavailable, err.Error()
	case errors.Is(err, brain.ErrInvalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "the request timed out"
	case errors.Is(err, context.Canceled):
		return 499, "request canceled"
	}

	h.log().Errorw("Brain request failed", "error", err)

	return http.StatusInternalServerError, "brain request failed"
}

func (h *brainHandler) answerFailure(mode, question string, err error) (int, string) {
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

	h.log().Errorw("Brain ask failed", "mode", mode, "query", question, "error", err)

	return http.StatusInternalServerError, "answering failed"
}

func (h *brainHandler) log() *zap.SugaredLogger {
	if h.logger != nil {
		return h.logger
	}

	return zap.NewNop().Sugar()
}
