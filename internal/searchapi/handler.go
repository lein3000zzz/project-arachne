// Package searchapi serves retrieval over HTTP.
package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/retrieval"

	"go.uber.org/zap"
)

type Searcher interface {
	Search(ctx context.Context, req retrieval.Request) ([]retrieval.Result, error)
}

// Answerer is optional: without a chat model the answer endpoints report 503.
type Answerer interface {
	Answer(ctx context.Context, req answer.Request, events answer.Events) (answer.Result, error)
	Verify(ctx context.Context, res answer.Result, events answer.VerifyEvents) (answer.Verification, error)
	Verifying() bool
}

type Config struct {
	DefaultLimit   int
	MaxLimit       int
	RequestTimeout time.Duration
	AnswerTimeout  time.Duration
	// Shown on the settings page beside a user's own endpoint.
	ServerModel ServerModel
	// How long a look on the web may take before the answer starts.
	WebLookupTimeout time.Duration
	// Serve the MCP server at /mcp, for agents signed in with API tokens.
	MCP bool
	// The engines new labs start with.
	DefaultEngines []string
	// Rows a list on the pages shows at a time.
	ListSize int
}

type Response struct {
	Query   string             `json:"query"`
	Mode    retrieval.Mode     `json:"mode"`
	Host    string             `json:"host,omitempty"`
	TookMS  int64              `json:"took_ms"`
	Results []retrieval.Result `json:"results"`
}

type errorResponse struct {
	Error string `json:"error"`
}

// Services are what the API serves; all but Auth and Searcher may be nil.
type Services struct {
	Auth            Authenticator
	Searcher        Searcher
	Answerer        Answerer
	HarnessAnswer   HarnessAnswerer
	Harness         HarnessService
	Runs            RunService
	Labs            LabService
	LabProtocol     LabProtocolService
	Engines         EngineLister
	Uploads         UploadStore
	Artifacts       ArtifactService
	Matrices        MatrixService
	Endpoints       EndpointService
	WebLookup       WebLookup
	CounterEvidence CounterEvidence
	Tokens          TokenService
	Research        ResearchService
	ResearchPRISMA  ResearchPRISMAService
	Base            BaseStats
	Facts           FactService
	Hypotheses      HypothesisService
	Questions       QuestionLog
	History         HistoryService
	Turns           Turns
	Usage           UsageService
	Diagnostics     DiagnosticsService
	Brain           BrainService
	Knowledge       KnowledgeService
	TopicAgent      TopicAgentService
	Atlas           AtlasService
	Threads         ThreadsService
	Bookmarks       BookmarkService
	ZoteroFetcher   ZoteroFetcher
	HarnessDrivers  HarnessDriverService
	HarnessWorkers  HarnessWorkerService
}

func NewHandler(logger *zap.SugaredLogger, services Services, cfg Config) http.Handler {
	mux := http.NewServeMux()
	searcher := services.Searcher

	signIn := &authHandler{logger: logger, auth: services.Auth}
	mux.HandleFunc("GET /login", signIn.loginPage)
	mux.HandleFunc("POST /api/login", signIn.login)
	mux.HandleFunc("POST /api/logout", signIn.logout)
	mux.Handle("GET /api/me", signIn.api(signIn.me))
	mux.Handle("POST /api/me/password", signIn.api(signIn.changePassword))

	// Answers are kept a while, by id, for "add to lab".
	recent := newRecentAnswers(recentAnswersKept, recentAnswersFor)

	answers := &answerHandler{logger: logger, answerer: services.Answerer, labs: services.Labs, research: services.Research, timeout: cfg.AnswerTimeout, maxResults: cfg.MaxLimit,
		recent: recent, web: services.WebLookup, webTimeout: cfg.WebLookupTimeout, questions: services.Questions,
		history: services.History, turns: services.Turns}
	mux.Handle("GET /answer", signIn.api(answers.serveJSON))
	mux.Handle("GET /answer/stream", signIn.api(answers.serveStream))
	mux.Handle("GET /answer/web/stream", signIn.api(answers.serveWebStream))

	historyAPI := &historyHandler{logger: logger, service: services.History}
	mux.Handle("GET /api/history", signIn.api(historyAPI.list))
	mux.Handle("GET /api/history/{id}", signIn.api(historyAPI.get))
	mux.Handle("DELETE /api/history/{id}", signIn.api(historyAPI.delete))
	mux.Handle("DELETE /api/history", signIn.api(historyAPI.clear))

	counterAPI := &counterHandler{logger: logger, service: services.CounterEvidence, labs: services.Labs, turns: services.Turns, timeout: cfg.WebLookupTimeout}
	mux.Handle("POST /api/counter-evidence", signIn.api(counterAPI.find))

	runsAPI := &runsHandler{logger: logger, service: services.Runs}
	mux.Handle("POST /api/runs", signIn.api(runsAPI.submit))
	mux.Handle("GET /api/runs", signIn.api(runsAPI.list))
	mux.Handle("GET /api/runs/{id}", signIn.api(runsAPI.get))

	labsAPI := &labsHandler{logger: logger, service: services.Labs, autoTagger: services.Brain, planTimeout: cfg.AnswerTimeout}
	mux.Handle("GET /api/labs", signIn.api(labsAPI.list))
	mux.Handle("POST /api/labs", signIn.api(labsAPI.create))
	mux.Handle("POST /api/labs/plan", signIn.api(labsAPI.plan))
	mux.Handle("GET /api/labs/{id}", signIn.api(labsAPI.get))
	mux.Handle("DELETE /api/labs/{id}", signIn.api(labsAPI.delete))
	mux.Handle("PUT /api/labs/{id}", signIn.api(labsAPI.rename))
	mux.Handle("PUT /api/labs/{id}/engines", signIn.api(labsAPI.setEngines))
	mux.Handle("PUT /api/labs/{id}/watch", signIn.api(labsAPI.setWatch))

	enginesAPI := &enginesHandler{logger: logger, lister: services.Engines, defaults: cfg.DefaultEngines, lookUp: services.WebLookup != nil}
	mux.Handle("GET /api/engines", signIn.api(enginesAPI.engines))
	mux.Handle("GET /api/base", signIn.api((&baseHandler{logger: logger, stats: services.Base}).get))

	usageAPI := &usageHandler{service: services.Usage, labs: labsAPI}
	mux.Handle("GET /api/usage", signIn.api(usageAPI.global))
	mux.Handle("GET /api/labs/{id}/usage", signIn.api(usageAPI.lab))
	mux.Handle("POST /api/usage/background", signIn.api(usageAPI.setBackground))

	researchAPI := &researchHandler{logger: logger, service: services.Research, labs: labsAPI}
	factsAPI := &factsHandler{service: services.Facts, labs: labsAPI}
	mux.Handle("GET /api/labs/{id}/facts", signIn.api(factsAPI.ledger))
	mux.Handle("GET /api/labs/{id}/facts/changes", signIn.api(factsAPI.changes))
	mux.Handle("GET /api/labs/{id}/evidence-graph", signIn.api(factsAPI.evidenceGraph))

	hypothesesAPI := &hypothesesHandler{logger: logger, service: services.Hypotheses, turns: services.Turns, evalTimeout: cfg.AnswerTimeout}
	mux.Handle("GET /api/labs/{id}/hypotheses", signIn.api(hypothesesAPI.list))
	mux.Handle("POST /api/labs/{id}/hypotheses", signIn.api(hypothesesAPI.create))
	mux.Handle("PUT /api/labs/{id}/hypotheses/{hypothesis}", signIn.api(hypothesesAPI.update))
	mux.Handle("DELETE /api/labs/{id}/hypotheses/{hypothesis}", signIn.api(hypothesesAPI.delete))
	mux.Handle("POST /api/labs/{id}/hypotheses/{hypothesis}/evaluate", signIn.api(hypothesesAPI.evaluate))
	mux.Handle("GET /api/labs/{id}/hypotheses/{hypothesis}/markdown", signIn.api(hypothesesAPI.markdown))

	questionsAPI := &questionsHandler{log: services.Questions, labs: labsAPI}
	mux.Handle("GET /api/labs/{id}/questions", signIn.api(questionsAPI.gaps))
	mux.Handle("POST /api/labs/{id}/questions/dismiss", signIn.api(questionsAPI.dismiss))
	mux.Handle("POST /api/labs/{id}/research", signIn.api(researchAPI.start))
	mux.Handle("GET /api/labs/{id}/research", signIn.api(researchAPI.researchMap))
	mux.Handle("PUT /api/labs/{id}/research/works/{work}", signIn.api(researchAPI.setVerdict))
	mux.Handle("POST /api/labs/{id}/research/works/{work}/read", signIn.api(researchAPI.readWork))
	mux.Handle("PUT /api/labs/{id}/research/subtopics/{subtopic}", signIn.api(researchAPI.renameSubtopic))
	mux.Handle("POST /api/labs/{id}/research/subtopics/{subtopic}/merge", signIn.api(researchAPI.mergeSubtopic))
	mux.Handle("GET /api/labs/{id}/pages", signIn.api(labsAPI.pages))
	mux.Handle("GET /api/labs/{id}/quality", signIn.api(labsAPI.quality))
	mux.Handle("POST /api/labs/{id}/quality/retry", signIn.api(labsAPI.retryFailed))
	mux.Handle("POST /api/labs/{id}/sources", signIn.api(labsAPI.addSources))
	mux.Handle("GET /api/labs/{id}/references", signIn.api(labsAPI.references))
	mux.Handle("POST /api/labs/{id}/references", signIn.api(labsAPI.addReferences))
	mux.Handle("POST /api/labs/{id}/uploads", signIn.api(labsAPI.addUploads))

	labProtocol := services.LabProtocol
	if labProtocol == nil {
		if p, ok := services.Labs.(LabProtocolService); ok {
			labProtocol = p
		}
	}

	researchPRISMA := services.ResearchPRISMA
	if researchPRISMA == nil {
		if p, ok := services.Research.(ResearchPRISMAService); ok {
			researchPRISMA = p
		}
	}

	harnessAnswer := services.HarnessAnswer
	if harnessAnswer == nil {
		if h, ok := services.Answerer.(HarnessAnswerer); ok {
			harnessAnswer = h
		}
	}

	protocolAPI := &protocolHandler{
		logger:     logger,
		labs:       labProtocol,
		research:   researchPRISMA,
		facts:      services.Facts,
		hypotheses: services.Hypotheses,
		matrices:   services.Matrices,
	}
	mux.Handle("GET /api/labs/{id}/protocol", signIn.api(protocolAPI.getProtocol))
	mux.Handle("PUT /api/labs/{id}/protocol", signIn.api(protocolAPI.setProtocol))
	mux.Handle("GET /api/labs/{id}/prisma", signIn.api(protocolAPI.prisma))
	mux.Handle("GET /api/labs/{id}/audit-bundle", signIn.api(protocolAPI.auditBundle))

	diagnosticsAPI := &diagnosticsHandler{service: services.Diagnostics, labs: labsAPI}
	mux.Handle("GET /api/labs/{id}/health", signIn.api(diagnosticsAPI.health))
	mux.Handle("GET /api/labs/{id}/provenance", signIn.api(diagnosticsAPI.provenance))
	mux.Handle("GET /api/brain/provenance", signIn.api(diagnosticsAPI.brainProvenance))

	harnessAPI := &harnessAnswerHandler{
		logger:   logger,
		service:  harnessAnswer,
		labs:     services.Labs,
		research: services.Research,
		turns:    services.Turns,
		timeout:  cfg.AnswerTimeout,
	}
	mux.Handle("POST /api/labs/{id}/compare", signIn.api(harnessAPI.compare))
	mux.Handle("POST /api/labs/{id}/decompose", signIn.api(harnessAPI.decompose))

	harnessWritebackAPI := &harnessAPIHandler{
		logger:         logger,
		service:        services.Harness,
		requestTimeout: cfg.RequestTimeout,
	}
	mux.Handle("POST /api/harness/brief", signIn.api(harnessWritebackAPI.buildBrief))
	mux.Handle("POST /api/harness/claims", signIn.api(harnessWritebackAPI.submitClaims))
	mux.Handle("POST /api/harness/concepts", signIn.api(harnessWritebackAPI.submitConcepts))
	mux.Handle("POST /api/harness/synthesis", signIn.api(harnessWritebackAPI.submitSynthesis))

	var brainHierarchy BrainHierarchyService
	if hs, ok := services.Brain.(BrainHierarchyService); ok {
		brainHierarchy = hs
	}

	brainAPI := &brainHandler{
		logger:         logger,
		service:        services.Brain,
		hierarchy:      brainHierarchy,
		answerer:       services.Answerer,
		harness:        harnessAnswer,
		searcher:       searcher,
		turns:          services.Turns,
		requestTimeout: cfg.RequestTimeout,
		answerTimeout:  cfg.AnswerTimeout,
		defaultLimit:   cfg.DefaultLimit,
		maxLimit:       cfg.MaxLimit,
	}
	mux.Handle("GET /api/brain/topics", signIn.api(brainAPI.topics))
	mux.Handle("GET /api/brain/tags", signIn.api(brainAPI.tags))
	mux.Handle("PUT /api/brain/topics/{id}/tags", signIn.api(brainAPI.setTopicTags))
	mux.Handle("POST /api/brain/topics/{id}/retag", signIn.api(brainAPI.retagTopic))
	mux.Handle("DELETE /api/brain/topics/{id}/tags/{tag}", signIn.api(brainAPI.rejectTopicTag))
	mux.Handle("PUT /api/brain/pages/tags", signIn.api(brainAPI.setPageTags))
	mux.Handle("POST /api/brain/scope/preview", signIn.api(brainAPI.previewScope))
	mux.Handle("POST /api/brain/ask", signIn.api(brainAPI.ask))
	mux.Handle("POST /api/brain/search", signIn.api(brainAPI.search))
	mux.Handle("POST /api/brain/topics/{id}/pages", signIn.api(brainAPI.tagPage))
	mux.Handle("DELETE /api/brain/topics/{id}/pages", signIn.api(brainAPI.untagPage))
	mux.Handle("GET /api/brain/hierarchy", signIn.api(brainAPI.getHierarchy))
	mux.Handle("POST /api/brain/themes/nest", signIn.api(brainAPI.nestTheme))
	mux.Handle("DELETE /api/brain/themes/nest", signIn.api(brainAPI.unnestTheme))
	mux.Handle("POST /api/brain/themes/merge", signIn.api(brainAPI.mergeThemes))
	mux.Handle("GET /api/brain/topics/{id}/overlaps", signIn.api(brainAPI.topicOverlaps))

	var questionLedger QuestionLedgerService
	if qs, ok := services.Knowledge.(QuestionLedgerService); ok {
		questionLedger = qs
	}

	knowledgeAPI := &knowledgeHandler{
		logger:         logger,
		service:        services.Knowledge,
		questions:      questionLedger,
		requestTimeout: cfg.RequestTimeout,
	}
	mux.Handle("GET /api/knowledge/concepts", signIn.api(knowledgeAPI.listConcepts))
	mux.Handle("POST /api/knowledge/concepts", signIn.api(knowledgeAPI.createConcept))
	mux.Handle("GET /api/knowledge/concepts/{id}", signIn.api(knowledgeAPI.getConcept))
	mux.Handle("PUT /api/knowledge/concepts/{id}", signIn.api(knowledgeAPI.updateConcept))
	mux.Handle("DELETE /api/knowledge/concepts/{id}", signIn.api(knowledgeAPI.deleteConcept))
	mux.Handle("POST /api/knowledge/edges", signIn.api(knowledgeAPI.createEdge))
	mux.Handle("DELETE /api/knowledge/edges/{id}", signIn.api(knowledgeAPI.deleteEdge))
	mux.Handle("POST /api/knowledge/bootstrap", signIn.api(knowledgeAPI.bootstrap))
	mux.Handle("POST /api/knowledge/crystallize", signIn.api(knowledgeAPI.crystallize))
	mux.Handle("GET /api/knowledge/hidden", signIn.api(knowledgeAPI.hiddenBridges))
	mux.Handle("GET /api/knowledge/path", signIn.api(knowledgeAPI.shortestPath))
	mux.Handle("GET /api/knowledge/questions/ledger", signIn.api(knowledgeAPI.questionLedger))
	mux.Handle("POST /api/knowledge/questions/{id}/resolve", signIn.api(knowledgeAPI.resolveQuestion))
	mux.Handle("POST /api/knowledge/questions/{id}/reopen", signIn.api(knowledgeAPI.reopenQuestion))
	mux.Handle("GET /api/atlas/overview", signIn.api(knowledgeAPI.overview))
	mux.Handle("GET /api/atlas/ideas", signIn.api(knowledgeAPI.ideasGraph))

	topicAgentAPI := &topicAgentHandler{
		logger:         logger,
		service:        services.TopicAgent,
		labs:           labsAPI,
		refreshTimeout: cfg.AnswerTimeout,
	}
	mux.Handle("GET /api/intents", signIn.api(topicAgentAPI.intents))
	mux.Handle("GET /api/topics/{id}/entry", signIn.api(topicAgentAPI.getEntry))
	mux.Handle("POST /api/topics/{id}/entry/refresh", signIn.api(topicAgentAPI.refreshEntry))
	mux.Handle("PUT /api/topics/{id}/intent", signIn.api(topicAgentAPI.setIntent))
	mux.Handle("GET /api/topics/{id}/suggestions", signIn.api(topicAgentAPI.suggestions))
	mux.Handle("POST /api/topics/{id}/agent", signIn.api(topicAgentAPI.dispatch))
	mux.Handle("GET /api/topics/{id}/agent/missions", signIn.api(topicAgentAPI.listMissions))
	mux.Handle("GET /api/briefings", signIn.api(topicAgentAPI.listBriefings))
	mux.Handle("POST /api/briefings/{id}/status", signIn.api(topicAgentAPI.setBriefingStatus))
	mux.Handle("POST /api/briefings/scan", signIn.api(topicAgentAPI.scanBriefings))

	atlasAPI := &atlasInteropHandler{
		logger:    logger,
		atlas:     services.Atlas,
		importer:  services.Labs,
		zotero:    services.ZoteroFetcher,
		knowledge: services.Knowledge,
	}
	mux.Handle("GET /api/atlas/graph", signIn.api(atlasAPI.atlasGraph))
	mux.Handle("GET /api/topics/{id}/backlinks", signIn.api(atlasAPI.topicBacklinks))
	mux.Handle("GET /api/export/obsidian", signIn.api(atlasAPI.exportObsidian))
	mux.Handle("GET /api/export/zotero", signIn.api(atlasAPI.exportZotero))
	mux.Handle("POST /api/topics/{id}/import/zotero", signIn.api(atlasAPI.importZotero))
	mux.Handle("POST /api/topics/{id}/sync/zotero", signIn.api(atlasAPI.syncZotero))
	mux.Handle("POST /api/capture/sniff", signIn.api(atlasAPI.sniffCapture))

	bookmarksAPI := &bookmarksHandler{
		logger:         logger,
		service:        services.Bookmarks,
		requestTimeout: cfg.RequestTimeout,
	}
	mux.Handle("GET /api/bookmarks", signIn.api(bookmarksAPI.list))
	mux.Handle("POST /api/bookmarks", signIn.api(bookmarksAPI.save))
	mux.Handle("DELETE /api/bookmarks/{id}", signIn.api(bookmarksAPI.remove))

	threadsAPI := &threadsHandler{
		logger:         logger,
		service:        services.Threads,
		turns:          services.Turns,
		requestTimeout: cfg.RequestTimeout,
		answerTimeout:  cfg.AnswerTimeout,
		webTimeout:     cfg.WebLookupTimeout,
	}
	mux.Handle("GET /api/threads", signIn.api(threadsAPI.list))
	mux.Handle("POST /api/threads", signIn.api(threadsAPI.create))
	mux.Handle("GET /api/threads/{id}", signIn.api(threadsAPI.get))
	mux.Handle("DELETE /api/threads/{id}", signIn.api(threadsAPI.delete))
	mux.Handle("PUT /api/threads/{id}/scope", signIn.api(threadsAPI.updateScope))
	mux.Handle("POST /api/threads/{id}/turns", signIn.api(threadsAPI.ask))
	mux.Handle("POST /api/threads/{id}/turns/stream", signIn.api(threadsAPI.askStream))
	mux.Handle("POST /api/threads/{id}/fetch", signIn.api(threadsAPI.fetch))
	mux.Handle("POST /api/threads/{id}/challenge", signIn.api(threadsAPI.challenge))
	mux.Handle("POST /api/threads/{id}/promote", signIn.api(threadsAPI.promote))
	mux.Handle("POST /api/threads/{id}/turns/{turn}/compare", signIn.api(threadsAPI.compareTurn))
	mux.Handle("POST /api/threads/{id}/turns/{turn}/second-opinion", signIn.api(threadsAPI.secondOpinion))

	artifactsAPI := &artifactsHandler{logger: logger, service: services.Artifacts, recent: recent, draftTimeout: cfg.AnswerTimeout}
	mux.Handle("POST /api/labs/{id}/artifacts/outline", signIn.api(artifactsAPI.draft))
	mux.Handle("POST /api/labs/{id}/artifacts", signIn.api(artifactsAPI.build))
	mux.Handle("GET /api/labs/{id}/artifacts", signIn.api(artifactsAPI.list))
	mux.Handle("POST /api/labs/{id}/artifacts/answers", signIn.api(artifactsAPI.saveAnswer))
	mux.Handle("GET /api/artifacts/{id}", signIn.api(artifactsAPI.get))
	mux.Handle("GET /api/artifacts/{id}/markdown", signIn.api(artifactsAPI.markdown))
	mux.Handle("GET /api/artifacts/{id}/bibtex", signIn.api(artifactsAPI.bibtex))
	mux.Handle("POST /api/artifacts/{id}/rebuild", signIn.api(artifactsAPI.rebuild))
	mux.Handle("POST /api/artifacts/{id}/sections/plan", signIn.api(artifactsAPI.draftSection))
	mux.Handle("POST /api/artifacts/{id}/sections", signIn.api(artifactsAPI.extend))
	mux.Handle("POST /api/artifacts/{id}/sections/{section}/rewrite", signIn.api(artifactsAPI.rewrite))
	mux.Handle("POST /api/artifacts/{id}/proposals", signIn.api(artifactsAPI.proposeUpdates))
	mux.Handle("DELETE /api/artifacts/{id}", signIn.api(artifactsAPI.delete))

	matricesAPI := &matricesHandler{logger: logger, service: services.Matrices, suggestTimeout: cfg.AnswerTimeout}
	mux.Handle("POST /api/labs/{id}/matrices/columns", signIn.api(matricesAPI.suggestColumns))
	mux.Handle("POST /api/labs/{id}/matrices", signIn.api(matricesAPI.build))
	mux.Handle("GET /api/labs/{id}/matrices", signIn.api(matricesAPI.list))
	mux.Handle("GET /api/matrices/{id}", signIn.api(matricesAPI.get))
	mux.Handle("DELETE /api/matrices/{id}", signIn.api(matricesAPI.delete))
	mux.Handle("GET /api/matrices/{id}/export", signIn.api(matricesAPI.export))

	endpointsAPI := &endpointsHandler{logger: logger, service: services.Endpoints, server: cfg.ServerModel}
	mux.Handle("GET /api/me/model", signIn.api(endpointsAPI.get))
	mux.Handle("PUT /api/me/model", signIn.api(endpointsAPI.set))
	mux.Handle("DELETE /api/me/model", signIn.api(endpointsAPI.delete))
	mux.Handle("POST /api/me/model/test", signIn.api(endpointsAPI.test))
	mux.Handle("GET /settings", signIn.page(serveSettings))

	registerHarnessDriverRoutes(mux, signIn, logger, services.HarnessDrivers)
	registerHarnessWorkerRoutes(mux, signIn, logger, services.HarnessWorkers)

	tokensAPI := &tokensHandler{logger: logger, service: services.Tokens}
	mux.Handle("GET /api/me/tokens", signIn.browser(tokensAPI.list))
	mux.Handle("POST /api/me/tokens", signIn.browser(tokensAPI.add))
	mux.Handle("DELETE /api/me/tokens/{name}", signIn.browser(tokensAPI.remove))

	if cfg.MCP {
		tokensAPI.mcp = mcpPath
		mux.Handle(mcpPath, newMCPHandler(signIn, &mcpTools{
			logger: logger, cfg: cfg, searcher: searcher, answers: answers, labs: labsAPI, research: researchAPI, artifacts: artifactsAPI,
			counter: counterAPI, hypotheses: hypothesesAPI, matrices: matricesAPI, protocol: protocolAPI, diagnostics: diagnosticsAPI, harness: harnessAPI,
			harnessAPI: harnessWritebackAPI,
			brain:      brainAPI, topicAgent: topicAgentAPI, atlas: atlasAPI, threads: threadsAPI, bookmarks: bookmarksAPI,
			knowledge:  knowledgeAPI,
			history: services.History, facts: services.Facts, usage: services.Usage,
		}))
	}

	uploadsAPI := &uploadsHandler{logger: logger, files: services.Uploads}
	mux.Handle("GET /uploads/{id}", signIn.page(uploadsAPI.serve))
	mux.Handle("POST /api/labs/{id}/sources/{source}/refresh", signIn.api(labsAPI.refresh))
	mux.Handle("DELETE /api/labs/{id}/sources/{source}", signIn.api(labsAPI.removeSource))

	mux.Handle("GET /search", signIn.api(func(w http.ResponseWriter, r *http.Request) {
		req, err := parseRequest(r, cfg)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), cfg.RequestTimeout)
		defer cancel()

		if req.URLs, err = labURLs(ctx, services.Labs, r); err != nil {
			status, message := labsAPI.failure(err)
			writeJSON(w, status, errorResponse{Error: message})

			return
		}

		started := time.Now()

		results, err := searcher.Search(ctx, req)
		if err != nil {
			status, message := searchFailure(logger, req, err)
			writeJSON(w, status, errorResponse{Error: message})

			return
		}

		resp := Response{
			Query:   req.Query,
			Mode:    req.Mode,
			Host:    req.Host,
			TookMS:  time.Since(started).Milliseconds(),
			Results: results,
		}
		recordSearchHistory(ctx, logger, services.History, r, req, resp)

		writeJSON(w, http.StatusOK, resp)
	}))

	mux.Handle("GET /{$}", signIn.page(serveIndex))
	mux.Handle("GET /labs/{id}", signIn.page(serveLab))
	mux.Handle("GET /topics/{id}", signIn.page(serveLab))
	mux.Handle("GET /atlas", signIn.page(serveAtlas))
	mux.Handle("GET /labs/{id}/artifacts/{artifact}", signIn.page(serveArtifact))
	mux.HandleFunc("GET /favicon.svg", serveFavicon)
	mux.HandleFunc("GET /api/ui", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]int{"list_size": cfg.ListSize})
	})
	mux.Handle("GET /static/", staticHandler())

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// Refuses state-changing requests a browser makes on another site's behalf,
	// a forged login included.
	protected := http.NewCrossOriginProtection().Handler(mux)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		protected.ServeHTTP(w, r)
	})
}

func searchFailure(logger *zap.SugaredLogger, req retrieval.Request, err error) (int, string) {
	switch {
	case errors.Is(err, retrieval.ErrEmptyQuery), errors.Is(err, retrieval.ErrInvalidRequest), errors.Is(err, retrieval.ErrUnknownMode),
		errors.Is(err, retrieval.ErrNoReranker):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "search timed out"
	}

	logger.Errorw("Search failed", "query", req.Query, "mode", req.Mode, "error", err)

	return http.StatusInternalServerError, "search failed"
}

func parseRequest(r *http.Request, cfg Config) (retrieval.Request, error) {
	q := r.URL.Query()

	req := retrieval.Request{
		Query: q.Get("q"),
		Host:  q.Get("host"),
		Mode:  retrieval.ModeHybrid,
		Limit: cfg.DefaultLimit,
	}

	if mode := q.Get("mode"); mode != "" {
		req.Mode = retrieval.Mode(mode)
	}

	if raw := q.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > cfg.MaxLimit {
			return req, fmt.Errorf("limit must be an integer in [1, %d]", cfg.MaxLimit)
		}

		req.Limit = limit
	}

	var err error

	req.PageRankWeight, req.SiteRankWeight, req.Rerank, err = rankingOptions(q)

	return req, err
}

// rankingOptions reads the optional pagerank and siterank weights and the rerank
// switch; an absent parameter leaves the configured default.
func rankingOptions(q url.Values) (pageWeight, siteWeight *float64, rerank *bool, err error) {
	weight := func(name string) (*float64, error) {
		raw := q.Get(name)
		if raw == "" {
			return nil, nil
		}

		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			return nil, fmt.Errorf("%s must be a number >= 0", name)
		}

		return &v, nil
	}

	if pageWeight, err = weight("pagerank"); err != nil {
		return nil, nil, nil, err
	}

	if siteWeight, err = weight("siterank"); err != nil {
		return nil, nil, nil, err
	}

	if raw := q.Get("rerank"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("rerank must be true or false")
		}

		rerank = &v
	}

	return pageWeight, siteWeight, rerank, nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
