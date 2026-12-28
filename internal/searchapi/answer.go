package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/auth"
	"web-crawler/internal/history"
	"web-crawler/internal/llm"
	"web-crawler/internal/markdown"
	"web-crawler/internal/questions"
	"web-crawler/internal/research"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/weblookup"

	"go.uber.org/zap"
)

type answerHandler struct {
	logger     *zap.SugaredLogger
	answerer   Answerer
	labs       LabService
	research   ResearchService
	timeout    time.Duration
	maxResults int
	recent     *recentAnswers
	web        WebLookup
	webTimeout time.Duration
	questions  QuestionLog
	history    HistoryService
	turns      Turns
}

// Turns is optional: without it, answers do not hold back background work
// on the shared model. ctx carries who asks: a user whose calls go to their
// own endpoint need not hold the server's model.
type Turns interface {
	Hold(ctx context.Context) (release func())
}

// hold makes the model the answer's from its first step, searching included.
func (h *answerHandler) hold(ctx context.Context) (release func()) {
	if h.turns == nil {
		return func() {}
	}

	return h.turns.Hold(ctx)
}

type WebLookup interface {
	Look(ctx context.Context, userID, question string, events weblookup.Events) ([]string, error)
}

func (h *answerHandler) request(r *http.Request) (answer.Request, error) {
	req, err := answerRequest(r)
	if err != nil {
		return req, err
	}

	if raw := r.URL.Query().Get("results"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > h.maxResults {
			return req, fmt.Errorf("results must be an integer in [0, %d]", h.maxResults)
		}

		req.Results = n
	}

	return req, nil
}

func answerRequest(r *http.Request) (answer.Request, error) {
	q := r.URL.Query()
	user, _ := auth.UserFrom(r.Context())

	req := answer.Request{Query: q.Get("q"), Host: q.Get("host"), OwnerID: user.ID, Mode: retrieval.ModeHybrid}
	if mode := q.Get("mode"); mode != "" {
		req.Mode = retrieval.Mode(mode)
	}

	if req.Query == "" {
		return req, retrieval.ErrEmptyQuery
	}

	var err error

	if req.PageRankWeight, req.SiteRankWeight, req.Rerank, err = rankingOptions(q); err != nil {
		return req, err
	}

	return req, conditions(q, &req)
}

// conditions reads the switches that set one question's conditions apart, so
// they can be compared on the same server without a restart: facts=0 reads
// passages instead of the ledger's facts, lab_only=1 never widens to the
// shared base, excerpt sets how many characters of a passage are read,
// temperature the model's. note=0 (read where coverage is) leaves out the
// coverage note.
func conditions(q url.Values, req *answer.Request) error {
	req.Passages = q.Get("facts") == "0"
	req.FactsOnly = q.Get("facts") == "only"
	req.NoDates = q.Get("dates") == "0"
	req.LabOnly = q.Get("lab_only") == "1"

	if raw := q.Get("excerpt"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < minExcerpt || n > maxExcerpt {
			return fmt.Errorf("excerpt must be an integer in [%d, %d]", minExcerpt, maxExcerpt)
		}

		req.SourceRunes = n
	}

	if raw := q.Get("temperature"); raw != "" {
		t, err := strconv.ParseFloat(raw, 64)
		if err != nil || t < 0 || t > maxTemperature {
			return fmt.Errorf("temperature must be a number in [0, %g]", maxTemperature)
		}

		req.Temperature = &t
	}

	return nil
}

const (
	minExcerpt     = 100
	maxExcerpt     = 4000
	maxTemperature = 1.5
)

func (h *answerHandler) context(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), h.timeout)
}

func (h *answerHandler) serveJSON(w http.ResponseWriter, r *http.Request) {
	if h.answerer == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "answering is not configured"})
		return
	}

	req, err := h.request(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	defer h.hold(r.Context())()

	ctx, cancel := h.context(r)
	defer cancel()

	if req.LabURLs, err = labURLs(ctx, h.labs, r); err != nil {
		status, message := labFailure(h.logger, err)
		writeJSON(w, status, errorResponse{Error: message})

		return
	}

	var fits []research.Fit
	if r.URL.Query().Get("note") != "0" {
		if fits = h.coverage(ctx, r, req.Query); fits != nil {
			req.Note = thinNote(fits)
		}
	}

	res, err := h.answerer.Answer(ctx, req, answer.Events{})
	h.noteAsked(ctx, r, req, res, err)

	if err != nil {
		status, message := h.failure(req, err)
		writeJSON(w, status, errorResponse{Error: message})

		return
	}

	verify := h.verifies(r)
	out := verifiedAnswer{Result: res, ID: h.keep(r, req, res, !verify), Coverage: fits}

	var claims []answer.Claim

	if verify {
		v, err := h.answerer.Verify(ctx, res, answer.VerifyEvents{})
		if err != nil {
			h.logger.Warnw("Verifying an answer failed", "error", err)
		} else {
			out.Verification, claims = &v, v.Claims
		}

		h.recent.check(out.ID, v)
	}

	out.HTML = answerHTML(res.Answer, len(res.Sources), claims)
	h.recordAnswer(ctx, r, req, out)

	writeJSON(w, http.StatusOK, out)
}

type verifiedAnswer struct {
	answer.Result
	// The answer's Markdown rendered: citations linked, claims marked.
	HTML string `json:"html"`
	// What "add to lab" names it by, while it is kept.
	ID           string               `json:"id,omitempty"`
	Verification *answer.Verification `json:"verification,omitempty"`
	// How well the labs asked cover the question, when they were researched.
	Coverage []research.Fit `json:"coverage,omitempty"`
	Web      bool           `json:"web,omitempty"`
	WebPages []string       `json:"web_pages,omitempty"`
}

// answerHTML renders an answer for the page, its citations linking to the
// sources listed under it.
func answerHTML(text string, sources int, claims []answer.Claim) string {
	return markdown.Render(text, markdown.Options{CiteHref: "#src-%d", Sources: sources, Claims: claims})
}

// While an answer streams, its rendering is sent this often: Markdown reads
// as it is meant to as it arrives, without a render per token.
const htmlEvery = 150 * time.Millisecond

func (h *answerHandler) keep(r *http.Request, req answer.Request, res answer.Result, checked bool) string {
	user, _ := auth.UserFrom(r.Context())
	return h.recent.add(user.ID, req.Query, res, checked)
}

// noteAsked keeps how the labs asked answered, for their gaps. An answer
// never fails for it.
func (h *answerHandler) noteAsked(ctx context.Context, r *http.Request, req answer.Request, res answer.Result, err error) {
	ids, _ := labIDsOf(r)
	h.askedOf(ctx, ids, req, res, err)
}

func (h *answerHandler) askedOf(ctx context.Context, labIDs []string, req answer.Request, res answer.Result, err error) {
	if h.questions == nil || len(labIDs) == 0 {
		return
	}

	// Answered with the web's help, or several labs' together, it says nothing
	// of whether each lab could answer alone: no gap is cleared.
	gap, ok := questions.GapOf(res, err)
	if !ok || (gap == "" && (req.Fresh || len(labIDs) > 1)) {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), questionsTimeout)
	defer cancel()

	if err := h.questions.Asked(ctx, labIDs, req.Query, gap); err != nil {
		h.logger.Warnw("Failed to keep a question asked of labs", "error", err)
	}
}

const questionsTimeout = 5 * time.Second

// verifies: the answer is checked unless the request says verify=0 - the
// check costs a model call per claim.
func (h *answerHandler) verifies(r *http.Request) bool {
	return h.answerer.Verifying() && r.URL.Query().Get("verify") != "0"
}

// serveStream sends server-sent events: the listed results and the sources
// once, the answer as delta events while it is generated - and html events,
// its rendering so far - then done, or error at any point. A checked answer
// goes on: claims, how it splits into claims, with the rendering carrying a
// pending mark for each; a claim event for each verdict; then verified.
func (h *answerHandler) serveStream(w http.ResponseWriter, r *http.Request) {
	h.stream(w, r, h.timeout, nil, nil)
}

// serveWebStream looks on the web for the question first - searched, then
// reading events while the pages picked are crawled, then looked with the
// pages read - and answers from those pages, with the labs ticked, before the
// rest of the index. When the web gives nothing, looked says why and the index
// answers as it would have.
func (h *answerHandler) serveWebStream(w http.ResponseWriter, r *http.Request) {
	if h.web == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: weblookup.ErrUnavailable.Error()})
		return
	}

	var webPages []string

	h.stream(w, r, h.timeout+h.webTimeout, &webPages, func(ctx context.Context, req *answer.Request, send func(string, any) error) error {
		user, _ := auth.UserFrom(ctx)

		pages, err := h.web.Look(ctx, user.ID, req.Query, weblookup.Events{
			Searched: func(query string, found []weblookup.Found, failed map[string]string) error {
				return send("searched", map[string]any{"query": query, "results": found, "failed": failed})
			},
			Reading: func(reading []weblookup.Reading) error { return send("reading", reading) },
		})
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return err
			}

			return send("looked", map[string]any{"pages": []string{}, "error": h.webFailure(err)})
		}

		webPages = pages

		for _, p := range pages {
			if !slices.Contains(req.LabURLs, p) {
				req.LabURLs = append(req.LabURLs, p)
			}
		}

		req.Fresh = len(pages) > 0

		// Before the sources: the page tags these as from the web, not a lab.
		return send("looked", map[string]any{"pages": pages})
	})
}

// webFailure says why looking on the web did not work.
func (h *answerHandler) webFailure(err error) string {
	switch {
	case errors.Is(err, weblookup.ErrUnavailable), errors.Is(err, weblookup.ErrNoEngines), errors.Is(err, weblookup.ErrNothingFound),
		errors.Is(err, weblookup.ErrBusy):
		return err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "looking on the web took too long"
	}

	h.logger.Warnw("Looking on the web failed", "error", err)

	return "the web could not be searched"
}

// stream answers over server-sent events; before, when given, runs once the
// stream is open - looking on the web - and may change the request. Its error
// ends the stream: the reader is gone.
func (h *answerHandler) stream(w http.ResponseWriter, r *http.Request, timeout time.Duration, webPages *[]string,
	before func(ctx context.Context, req *answer.Request, send func(string, any) error) error) {
	if h.answerer == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "answering is not configured"})
		return
	}

	req, err := h.request(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "streaming unsupported"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	if req.LabURLs, err = labURLs(ctx, h.labs, r); err != nil {
		status, message := labFailure(h.logger, err)
		writeJSON(w, status, errorResponse{Error: message})

		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(event string, data any) error {
		payload, err := json.Marshal(data)
		if err != nil {
			return err
		}

		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, payload); err != nil {
			return err
		}

		flusher.Flush()

		return nil
	}

	// How well the labs' research covers the question, said before the
	// answer and, where it is thin, to the model.
	fits := h.coverage(ctx, r, req.Query)
	if fits != nil {
		if err := send("coverage", fits); err != nil {
			return
		}

		if r.URL.Query().Get("note") != "0" {
			req.Note = thinNote(fits)
		}
	}

	if before != nil {
		if err := before(ctx, &req, send); err != nil {
			return
		}
	}

	// Only now: a look on the web waits for its pages to be reviewed, and
	// reviews wait while the model is held.
	defer h.hold(ctx)()

	// A write failing means the reader is gone; returning the error stops the
	// model generating for nobody.
	var (
		written  strings.Builder
		sources  int
		rendered time.Time
	)

	res, err := h.answerer.Answer(ctx, req, answer.Events{
		Results: func(found []answer.Found) error { return send("results", found) },
		Sources: func(list []answer.Source) error {
			sources = len(list)
			return send("sources", list)
		},
		Delta: func(text string) error {
			if err := send("delta", map[string]string{"text": text}); err != nil {
				return err
			}

			written.WriteString(text)

			if time.Since(rendered) < htmlEvery {
				return nil
			}

			rendered = time.Now()

			return send("html", map[string]string{"html": answerHTML(written.String(), sources, nil)})
		},
	})
	h.noteAsked(ctx, r, req, res, err)

	if err != nil {
		_, message := h.failure(req, err)
		_ = send("error", errorResponse{Error: message})

		return
	}

	verify := h.verifies(r)
	id := h.keep(r, req, res, !verify)
	html := answerHTML(res.Answer, len(res.Sources), nil)

	snap := verifiedAnswer{
		Result:   res,
		HTML:     html,
		ID:       id,
		Coverage: fits,
		Web:      before != nil,
	}
	if webPages != nil && len(*webPages) > 0 {
		snap.WebPages = *webPages
	}

	histID := h.recordAnswer(ctx, r, req, snap)

	if err := send("html", map[string]string{"html": html}); err != nil {
		return
	}

	donePayload := map[string]any{"cited": res.Cited, "scope": res.Scope, "weak": res.Weak, "model": res.Model, "usage": res.Usage,
		"verifying": verify, "id": id, "web": before != nil, "read": res.Read}
	if histID != "" {
		donePayload["history_id"] = histID
	}

	if err := send("done", donePayload); err != nil || !verify {
		return
	}

	v, err := h.answerer.Verify(ctx, res, answer.VerifyEvents{
		Claims: func(parts []answer.Part, claims []answer.Claim) error {
			return send("claims", map[string]any{"parts": parts, "claims": claims, "html": answerHTML(res.Answer, len(res.Sources), claims)})
		},
		Claim:     func(i int, c answer.Claim) error { return send("claim", map[string]any{"i": i, "claim": c}) },
		Conflicts: func(c []answer.Conflict) error { return send("conflicts", c) },
	})
	if err != nil {
		h.logger.Warnw("Verifying an answer failed", "error", err)
		_ = send("error", errorResponse{Error: "the answer could not be checked"})

		return
	}

	h.recent.check(id, v)
	snap.Verification = &v
	snap.HTML = answerHTML(res.Answer, len(res.Sources), v.Claims)
	h.updateAnswerHistory(ctx, r, histID, snap)

	verified := map[string]any{"model": v.Model, "seconds": v.Seconds}
	if v.Abstain != nil {
		verified["abstain"] = v.Abstain
	}

	_ = send("verified", verified)
}

func (h *answerHandler) recordAnswer(ctx context.Context, r *http.Request, req answer.Request, snap verifiedAnswer) string {
	if h.history == nil {
		return ""
	}

	user, ok := auth.UserFrom(r.Context())
	if !ok || user.ID == "" {
		return ""
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		h.logger.Warnw("Failed to encode answer history snapshot", "error", err)
		return ""
	}

	kind := history.KindAnswer
	if snap.Web {
		kind = history.KindWeb
	}

	abstain := snap.Verification != nil && snap.Verification.Abstain != nil && snap.Verification.Abstain.Recommend
	labIDs, _ := labIDsOf(r)

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancel()

	entry, err := h.history.Add(writeCtx, history.Detail{
		Entry: history.Entry{
			OwnerID:       user.ID,
			Kind:          kind,
			Query:         req.Query,
			LabIDs:        labIDs,
			Mode:          string(req.Mode),
			Host:          req.Host,
			Scope:         string(snap.Scope),
			AnswerPreview: snap.Answer,
			SourcesCount:  len(snap.Sources),
			CitedCount:    len(snap.Cited),
			Weak:          snap.Weak,
			Abstain:       abstain,
		},
		Result: raw,
	})
	if err != nil {
		h.logger.Warnw("Failed to save answer history", "error", err)
		return ""
	}

	return entry.ID
}

func (h *answerHandler) updateAnswerHistory(ctx context.Context, r *http.Request, histID string, snap verifiedAnswer) {
	if h.history == nil || histID == "" {
		return
	}

	user, ok := auth.UserFrom(r.Context())
	if !ok || user.ID == "" {
		return
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		h.logger.Warnw("Failed to encode verified answer history snapshot", "error", err)
		return
	}

	abstain := snap.Verification != nil && snap.Verification.Abstain != nil && snap.Verification.Abstain.Recommend

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancel()

	if err := h.history.UpdateResult(writeCtx, user.ID, histID, raw, abstain); err != nil {
		h.logger.Warnw("Failed to update verified answer history", "error", err)
	}
}

func (h *answerHandler) failure(req answer.Request, err error) (int, string) {
	switch {
	case errors.Is(err, answer.ErrNoSources):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, llm.ErrNoModel):
		return http.StatusServiceUnavailable, llm.ErrNoModel.Error()
	case errors.Is(err, llm.ErrQuota):
		return http.StatusPaymentRequired, "the chat provider rejected the request: out of credits or quota"
	case errors.Is(err, llm.ErrRateLimit):
		return http.StatusTooManyRequests, "the chat provider rate-limited the request: try again shortly"
	case errors.Is(err, llm.ErrAuth):
		return http.StatusBadGateway, "the chat provider rejected the API key"
	case errors.Is(err, retrieval.ErrEmptyQuery), errors.Is(err, retrieval.ErrInvalidRequest), errors.Is(err, retrieval.ErrUnknownMode),
		errors.Is(err, retrieval.ErrNoReranker):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "answering timed out"
	case errors.Is(err, context.Canceled):
		return 499, "request canceled"
	}

	h.logger.Errorw("Answer failed", "query", req.Query, "error", err)

	return http.StatusInternalServerError, "answering failed"
}

const coverageTimeout = 10 * time.Second

// coverage is the labs' fit to the question, or nil when no lab is asked,
// none was researched, or it cannot be told: an answer is never held up for it.
func (h *answerHandler) coverage(ctx context.Context, r *http.Request, question string) []research.Fit {
	ids, err := labIDsOf(r)
	if err != nil || len(ids) == 0 || h.research == nil {
		return nil
	}

	user, _ := auth.UserFrom(r.Context())

	// The embedder is shared with indexing: when it is busy, the answer goes
	// ahead without a coverage line rather than wait for one.
	ctx, cancel := context.WithTimeout(ctx, coverageTimeout)
	defer cancel()

	fits, err := h.research.Coverage(ctx, user.ID, ids, question)
	if err != nil {
		if !errors.Is(err, research.ErrUnavailable) && !errors.Is(err, context.DeadlineExceeded) {
			h.logger.Warnw("Failed to tell how the labs cover a question", "error", err)
		}

		return nil
	}

	if !slices.ContainsFunc(fits, func(f research.Fit) bool { return f.Researched }) {
		return nil
	}

	return fits
}

// thinNote tells the model where the labs hold little on the question, so it
// says what is missing rather than fill it in from what it half knows.
func thinNote(fits []research.Fit) string {
	var thin []string

	for _, f := range fits {
		for _, s := range f.Subtopics {
			if !s.Thin {
				continue
			}

			found := "too little found to tell how much exists"
			if s.Share != nil {
				found = fmt.Sprintf("at most about %d%% of what exists found", int(*s.Share*100+0.5))
			}

			thin = append(thin, fmt.Sprintf("%q (%s, %d of its documents read)", s.Name, found, s.In))
		}
	}

	if len(thin) == 0 {
		return ""
	}

	return "The labs hold little on " + strings.Join(thin, " and ") +
		". Where the sources do not cover the question, say what is missing instead of filling it in."
}
