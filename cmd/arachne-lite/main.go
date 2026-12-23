// Command arachne-lite runs the search HTTP server and crawler worker in a
// single process using env/file secrets and in-process queues (no Vault, NATS,
// or Jaeger required).
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/app"
	"web-crawler/internal/artifacts"
	"web-crawler/internal/atlas"
	"web-crawler/internal/bookmarks"
	"web-crawler/internal/brain"
	"web-crawler/internal/copies"
	"web-crawler/internal/diagnostics"
	"web-crawler/internal/endpoints"
	"web-crawler/internal/facts"
	"web-crawler/internal/harness"
	"web-crawler/internal/history"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/interop"
	"web-crawler/internal/knowledge"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/matrices"
	"web-crawler/internal/pages"
	"web-crawler/internal/platform"
	"web-crawler/internal/processor/queue"
	"web-crawler/internal/questions"
	"web-crawler/internal/research"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/review"
	"web-crawler/internal/runs"
	"web-crawler/internal/searchapi"
	"web-crawler/internal/threads"
	"web-crawler/internal/topicagent"
	"web-crawler/internal/turns"
	"web-crawler/internal/uploads"
	"web-crawler/internal/weblookup"

	"github.com/joho/godotenv"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	startupTimeout = 2 * time.Minute
	searchDBConns  = 9
)

func main() {
	if os.Getenv("APP_ENV") != "prod" {
		_ = godotenv.Load("main.env")
	}

	logger := platform.NewLogger()
	cfg := platform.LoadConfig(logger)

	secretsFile := strings.TrimSpace(os.Getenv("SECRETS_FILE"))
	sm, err := platform.NewEnvSecretManager(secretsFile)
	if err != nil {
		logger.Fatalf("Error initializing env secret manager: %v", err)
	}
	if secretsFile != "" {
		logger.Infow("Lite mode active: using env/file secrets and in-process queues", "secretsFile", secretsFile)
	} else {
		logger.Info("Lite mode active: using env secrets and in-process queues")
	}

	tp := platform.NewTracing(sm, "project-arachne-lite")

	startCtx, cancelStart := context.WithTimeout(context.Background(), startupTimeout)

	embedder := platform.NewEmbedder(logger, cfg, sm)

	dimension, err := embedder.Probe(startCtx)
	if err != nil {
		logger.Fatalw("Embedding endpoint is not usable", "model", cfg.Embedding.Model, "error", err)
	}

	store := platform.NewVectorStore(startCtx, logger, cfg, sm, dimension)

	dbConns := int32(searchDBConns + cfg.Crawler.SaverWorkers + cfg.Indexer.Workers + 3)
	db := platform.OpenDatabase(startCtx, logger, sm, dbConns)

	accounts := platform.NewAuthService(startCtx, logger, cfg, db)

	if n, err := accounts.UserCount(startCtx); err == nil && n == 0 {
		logger.Warn("No accounts yet, so nobody can sign in: create one with ./user create -admin <name>")
	}

	cancelStart()

	runsQueue := queue.NewMemoryQueue(app.LiteRunQueueBuffer(cfg))
	tasksQueue := queue.NewMemoryQueue(app.LiteTaskQueueBuffer(cfg))

	crawlerApp := app.InitLiteCrawler(app.LiteCrawlerDeps{
		Logger:     logger,
		Cfg:        cfg,
		SM:         sm,
		TP:         tp,
		DB:         db,
		Embedder:   embedder,
		Store:      store,
		Dimension:  dimension,
		RunsQueue:  runsQueue,
		TasksQueue: tasksQueue,
	})

	var reranker retrieval.Reranker

	if client := platform.NewReranker(logger, cfg, sm); client != nil {
		reranker = client
		logger.Infow("Reranking enabled", "model", client.Model(), "byDefault", cfg.Rerank.Enabled, "candidates", cfg.Rerank.Candidates)
	}

	retriever, err := retrieval.New(embedder, store, pages.NewGraphStore(db), reranker, retrieval.Config{
		QueryPrefix:      cfg.Embedding.QueryPrefix,
		Candidates:       cfg.Retrieval.Candidates,
		RRFK:             cfg.Retrieval.RRFK,
		PageRankWeight:   cfg.Retrieval.PageRankWeight,
		SiteRankWeight:   cfg.Retrieval.SiteRankWeight,
		RerankByDefault:  cfg.Rerank.Enabled,
		RerankCandidates: cfg.Rerank.Candidates,
	})
	if err != nil {
		logger.Fatal("Error initializing retriever:", err)
	}

	var (
		answerer      searchapi.Answerer
		harnessAnswer searchapi.HarnessAnswerer
		threadAnswer  threads.AnswerService
		reportAnswers artifacts.Answers
		reportChat    llm.Client
		chat          llm.Client
		serverModel   searchapi.ServerModel
		ownEndpoints  endpoints.Clients
	)

	serverChat := platform.NewChatClient(logger, cfg, sm)
	if serverChat != nil {
		serverModel = searchapi.ServerModel{Provider: cfg.Chat.Provider, Model: serverChat.Model()}
	}

	usageTracker := llm.NewUsageTracker(serverChat, llm.UsageConfig{
		MaxCallsPerHour: cfg.Usage.MaxCallsPerHour,
		MaxTokensPerDay: cfg.Usage.MaxTokensPerDay,
		PauseBackground: cfg.Usage.PauseBackground,
	})
	if serverChat != nil {
		serverChat = usageTracker
	}

	announcer := turns.NewAnnouncer(logger, db)
	gate := llm.NewGate(5 * time.Second).Announces(announcer)

	own := platform.NewEndpoints(logger, cfg, sm, db)
	if own != nil {
		ownEndpoints = own
	}

	var router *endpoints.Router
	if serverChat != nil || own != nil {
		router = endpoints.NewRouter(ownEndpoints, gate.Foreground(serverChat))
		chat = router
	}

	driverService := platform.NewHarnessDrivers(logger, cfg, sm, db, serverModel.Provider, serverModel.Model)
	var (
		driverRouter *harness.DriverRouter
		jobService   *harness.JobService
	)
	if driverService != nil {
		jobService = harness.NewJobService(harness.NewPostgresJobStore(db))
		driverRouter = harness.NewDriverRouter(driverService, chat).WithWorkerExecutor(jobService)
		chat = driverRouter
	}

	factStore := facts.NewPostgresStore(db)

	var digester *facts.Digester

	if cfg.Facts.Enabled && serverChat != nil {
		background := gate.Background(serverChat)

		digester = facts.NewDigester(logger, factStore, store, facts.NewExtractor(background), facts.DigestConfig{
			MaxChunks: cfg.Facts.MaxChunks,
			Every:     cfg.Facts.Every.Std(),
		}).WithRelater(facts.NewRelater(logger, factStore, embedder, background, review.NewPostgresStore(db), facts.RelateConfig{
			Shortlist:       cfg.Facts.Shortlist,
			NumberShortlist: cfg.Facts.NumberShortlist,
			PairsPerSweep:   cfg.Facts.PairsPerSweep,
			MaxTokens:       cfg.Facts.RelateMaxTokens,
		}))
	}

	if chat != nil {
		service, err := answer.New(retriever, chat, answer.Config{
			Sources:       cfg.Chat.ContextChunks,
			SourceRunes:   cfg.Chat.SourceRunes,
			MinRelevance:  cfg.Chat.MinRelevance,
			MinLabSources: cfg.Labs.MinSources,
			MaxTokens:     cfg.Chat.MaxTokens,
			Temperature:   cfg.Chat.Temperature,
		})
		if err != nil {
			logger.Fatal("Error initializing answering:", err)
		}

		service.ComparesPages(review.NewPostgresStore(db)).ShowsDates(pages.NewDates(db))

		if cfg.Facts.Enabled && cfg.Facts.Answers {
			service.ReadsFacts(facts.NewAnswerLedger(factStore, digester))
		}

		if cfg.Verify.Enabled {
			var serverVerifier llm.Client
			if serverChat != nil {
				vc := platform.NewVerifyClient(logger, cfg, sm, serverChat)
				if vc != nil && vc != serverChat {
					vc = usageTracker.Wrap(vc)
				}

				serverVerifier = gate.Foreground(vc)
			}

			var verifier llm.Client = endpoints.NewRouter(ownEndpoints, serverVerifier)
			if driverService != nil {
				verifier = harness.NewDriverRouter(driverService, verifier).WithWorkerExecutor(jobService)
			}

			service.Verifies(verifier, answer.VerifyConfig{
				MaxClaims: cfg.Verify.MaxClaims,
				MaxTokens: cfg.Verify.MaxTokens,
				Timeout:   cfg.Verify.Timeout.Std(),
				Conflicts: cfg.Verify.Conflicts,
			})

			logger.Infow("Answers are checked claim by claim", "maxClaims", cfg.Verify.MaxClaims)
		}

		answerer, harnessAnswer, threadAnswer, reportAnswers, reportChat = service, service, service, service, chat
		logger.Infow("Answering enabled", "serverModel", serverModel.Model, "ownEndpoints", own != nil)
	}

	services := searchapi.Services{
		Auth:          accounts,
		Tokens:        accounts,
		Searcher:      retriever,
		Answerer:      answerer,
		HarnessAnswer: harnessAnswer,
		Base:          pages.NewStatsReader(db, time.Minute),
		Usage:         usageTracker,
		Diagnostics:   diagnostics.NewService(diagnostics.NewPostgresStore(db)),
	}
	if own != nil {
		services.Endpoints = own
	}
	if driverService != nil {
		services.HarnessDrivers = driverService
		services.HarnessWorkers = jobService
	}

	var labRuns labs.Runs

	if cfg.CrawlAPI.Enabled {
		runService := runs.NewService(
			runs.NewStore(logger, db, cfg.RunState.SlotLease.Std()),
			app.NewQueueRunsProducer(runsQueue),
			runs.Limits{
				DefaultDepth: cfg.CrawlAPI.DefaultDepth,
				MaxDepth:     cfg.CrawlAPI.MaxDepth,
				DefaultLinks: cfg.CrawlAPI.DefaultLinks,
				MaxLinks:     cfg.CrawlAPI.MaxLinks,
			},
		)
		services.Runs, labRuns = runService, runService
		logger.Infow("Crawl submission enabled (in-process queue)", "maxDepth", cfg.CrawlAPI.MaxDepth, "maxLinks", cfg.CrawlAPI.MaxLinks)
	}

	uploadStore := uploads.NewStore(db, func(ctx context.Context, url string) error { return store.Replace(ctx, url, nil) })

	labStore := labs.NewPostgresStore(db)
	labService := labs.NewService(labStore, labRuns, chat, labs.Limits{
		MaxSources:     cfg.Labs.MaxSources,
		DefaultEngines: cfg.WebSearch.DefaultEngines,
		Documents:      cfg.Documents.Enabled,
	}).KeepsUploads(uploadStore)
	services.Labs, services.LabProtocol, services.Uploads = labService, labService, uploadStore

	var (
		lookRuns       weblookup.Runs
		researchSearch research.Search
		scholar        research.Scholar
	)

	web := platform.NewWebSearch(logger, cfg, sm)
	if web != nil {
		researchSearch, services.Engines = web, web
	}

	if labRuns != nil {
		lookRuns = labRuns
	}

	if client := platform.NewOpenAlex(logger, cfg, sm); client != nil {
		scholar = client
	}

	var webLookupSvc *weblookup.Service
	if web != nil {
		webLookupSvc = weblookup.New(web, lookRuns, weblookup.NewPostgresPages(db), chat, weblookup.Config{
			Engines:      cfg.WebSearch.DefaultEngines,
			Results:      cfg.WebLookup.Results,
			Read:         cfg.WebLookup.Read,
			FreshFor:     cfg.WebLookup.FreshFor.Std(),
			Timeout:      cfg.WebLookup.Timeout.Std(),
			ChooseTokens: cfg.WebLookup.ChooseTokens,
			Poll:         time.Second,
		})
		services.CounterEvidence = webLookupSvc

		if cfg.WebLookup.Enabled && lookRuns != nil {
			services.WebLookup = webLookupSvc
		}
	}

	researchService := research.NewService(logger, research.NewPostgresStore(db), labService, researchSearch, scholar, chat, research.Config{
		Budget:        research.Budget{Found: cfg.Research.Found, Read: cfg.Research.Read},
		MaxBudget:     research.Budget{Found: cfg.Research.MaxFound, Read: cfg.Research.MaxRead},
		Rounds:        cfg.Research.Rounds,
		JudgeBatch:    cfg.Research.JudgeBatch,
		SearchResults: cfg.Research.SearchResults,
		PaperResults:  cfg.Research.PaperResults,
		PerWork:       cfg.Research.PerWork,
		MaxTokens:     cfg.Research.MaxTokens,
		RoundWait:     cfg.Research.RoundWait.Std(),
		Timeout:       cfg.Research.Timeout.Std(),
		Poll:          5 * time.Second,
		Documents:     cfg.Documents.Enabled,
	}).WithEmbedder(embedder)
	researchService.Recover(context.Background())

	if cfg.Research.Enabled {
		services.Research = researchService
		services.ResearchPRISMA = researchService
	}

	artifactService := artifacts.NewService(logger, artifacts.NewPostgresStore(db), labService, reportAnswers, reportChat, artifacts.Config{
		MaxSections:   cfg.Artifacts.MaxSections,
		SectionTokens: cfg.Artifacts.SectionTokens,
		OutlineTokens: cfg.Artifacts.OutlineTokens,
		Timeout:       cfg.Artifacts.Timeout.Std(),
		Verify:        cfg.Artifacts.Verify,
	})
	artifactService.ShowsDates(pages.NewDates(db)).WithChunks(store)
	artifactService.Recover(context.Background())
	services.Artifacts = artifactService

	matrixService := matrices.NewService(logger, matrices.NewPostgresStore(db), labService, store, chat).ShowsDates(pages.NewDates(db))
	matrixService.Recover(context.Background())
	services.Matrices = matrixService

	if cfg.Facts.Enabled {
		services.Facts = facts.NewLedgerService(factStore).FindsBy(embedder)
	}

	services.Hypotheses = hypotheses.NewService(hypotheses.NewPostgresStore(db), labService, services.Facts, chat)

	questionStore := questions.NewStore(db)
	services.Questions = questionStore
	services.History = history.NewService(history.NewPostgresStore(db))
	if driverRouter != nil {
		services.Turns = serverTurns{gate: gate, router: driverRouter}
	} else if router != nil {
		services.Turns = serverTurns{gate: gate, router: router}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	brainService := brain.NewService(brain.NewPostgresStore(db))
	services.Brain = brainService
	knowledgeStore := knowledge.NewPostgresStore(db)
	knowledgeService := knowledge.NewService(
		knowledgeStore,
		knowledge.WithFactSource(knowledgeStore),
		knowledge.WithTurnSource(knowledgeStore),
		knowledge.WithPageVerifier(knowledgeStore),
		knowledge.WithGapSource(questionStore),
	)
	services.Knowledge = knowledgeService
	services.Atlas = atlas.NewService(atlas.NewPostgresStore(db))
	services.Bookmarks = bookmarks.NewService(bookmarks.NewPostgresStore(db))
	services.ZoteroFetcher = &interop.ZoteroClient{}

	topicOpts := []topicagent.Option{topicagent.WithBaseContext(ctx)}
	if chat != nil {
		topicOpts = append(topicOpts, topicagent.WithChat(chat))
	}
	if cfg.Research.Enabled {
		topicOpts = append(topicOpts, topicagent.WithResearch(topicResearchAdapter{service: researchService}))
	}
	if webLookupSvc != nil {
		topicOpts = append(topicOpts, topicagent.WithCounter(topicCounterAdapter{service: webLookupSvc}))
	}
	topicAgentService := topicagent.NewService(topicagent.NewPostgresStore(db), topicOpts...)
	services.TopicAgent = topicAgentService

	var (
		threadWebLookup threads.WebLookupService
		threadCounter   threads.CounterService
	)
	if webLookupSvc != nil {
		threadCounter = webLookupSvc
		if cfg.WebLookup.Enabled && lookRuns != nil {
			threadWebLookup = webLookupSvc
		}
	}
	services.Threads = threads.NewService(threads.Deps{
		Store:     threads.NewPostgresStore(db),
		Brain:     brainService,
		Answer:    threadAnswer,
		Searcher:  retriever,
		WebLookup: threadWebLookup,
		Counter:   threadCounter,
		Topics:    labService,
		Intents:   topicAgentService,
		Chat:      chat,
		Leads:     knowledgeService,
	})

	harnessStore := harness.NewPostgresWritebackStore(db, func(ctx context.Context, pageURL string) ([]harness.IndexedChunk, error) {
		rows, err := store.Chunks(ctx, pageURL)
		if err != nil {
			return nil, err
		}
		chunks := make([]harness.IndexedChunk, len(rows))
		for i, row := range rows {
			chunks[i] = harness.IndexedChunk{
				Ordinal:   int(row.Ordinal),
				IndexHash: row.ContentHash,
				Text:      row.Text,
			}
		}
		return chunks, nil
	})
	briefOpts := []harness.BriefOption{
		harness.WithBrain(brainService),
		harness.WithDates(pages.NewDates(db)),
		harness.WithLeads(knowledgeService),
	}
	if cfg.Facts.Enabled {
		briefOpts = append(briefOpts,
			harness.WithFacts(factStore),
			harness.WithConflictLookup(harnessStore),
		)
	}
	services.Harness = harness.NewService(
		harness.NewBriefService(retriever, briefOpts...),
		harness.NewGate(harnessStore, harnessStore, harnessStore, harnessStore, harness.WithConcepts(knowledgeService)),
	)

	handler := searchapi.NewHandler(logger, services, searchapi.Config{
		ServerModel:      serverModel,
		WebLookupTimeout: cfg.WebLookup.Timeout.Std(),
		MCP:              cfg.MCP.Enabled,
		DefaultEngines:   cfg.WebSearch.DefaultEngines,
		ListSize:         cfg.UI.ListSize,
		DefaultLimit:     cfg.Retrieval.DefaultLimit,
		MaxLimit:         cfg.Retrieval.MaxLimit,
		RequestTimeout:   cfg.Search.RequestTimeout.Std(),
		AnswerTimeout:    cfg.Chat.RequestTimeout.Std(),
	})

	server := &http.Server{
		Addr:              cfg.Search.Listen,
		Handler:           otelhttp.NewHandler(handler, "search"),
		ReadHeaderTimeout: 10 * time.Second,
	}

	if err := crawlerApp.StartApp(ctx); err != nil {
		logger.Fatalf("Failed to start crawler: %v", err)
	}

	go func() {
		logger.Infow("Arachne lite listening", "addr", cfg.Search.Listen, "collection", store.Collection(), "model", embedder.Model())

		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Fatal("Search server failed:", err)
		}
	}()

	var bgWG sync.WaitGroup

	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		copies.Backfill(ctx, logger, review.NewPostgresStore(db), store)
	}()

	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		artifacts.Watch(ctx, logger, artifacts.NewPostgresStore(db), store, time.Minute)
	}()

	if labRuns != nil {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			labs.NewWatcher(logger, labStore, labService, 5*time.Minute).Run(ctx)
		}()
	}

	if digester != nil {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			digester.Run(ctx)
		}()
		logger.Infow("Digesting lab pages into facts", "maxChunks", cfg.Facts.MaxChunks, "model", serverChat.Model(), "answersReadFacts", cfg.Facts.Answers)
	}

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Shutdown.Timeout.Std())
	defer cancel()

	// Drain HTTP and search-side background work first while DB, vector store,
	// and the runs queue are still open; StopApp closes shared handles last.
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Warnw("Search server did not drain in time", "error", err)
	}

	if err := artifactService.Shutdown(shutdownCtx); err != nil {
		logger.Warnw("Artifact builds did not stop in time", "error", err)
	}

	if err := matrixService.Shutdown(shutdownCtx); err != nil {
		logger.Warnw("Matrix builds did not stop in time", "error", err)
	}

	if err := researchService.Shutdown(shutdownCtx); err != nil {
		logger.Warnw("Research did not stop in time", "error", err)
	}

	topicDone := make(chan struct{})
	go func() {
		defer close(topicDone)
		topicAgentService.Wait()
	}()
	select {
	case <-topicDone:
	case <-shutdownCtx.Done():
		logger.Warn("Topic agent missions did not stop in time")
	}

	bgWG.Wait()
	announcer.Close()

	if err := crawlerApp.StopApp(shutdownCtx); err != nil {
		logger.Warnw("Crawler did not stop cleanly", "error", err)
	}

	logger.Info("Exited cleanly")
}

type serverTurns struct {
	gate   *llm.Gate
	router interface{ UsesServer(context.Context) bool }
}

func (t serverTurns) Hold(ctx context.Context) (release func()) {
	if !t.router.UsesServer(ctx) {
		return func() {}
	}

	return t.gate.Hold()
}

type topicResearchAdapter struct {
	service *research.Service
}

func (a topicResearchAdapter) StartResearch(ctx context.Context, ownerID, labID, instruction string, intent topicagent.Intent) (string, error) {
	request := strings.TrimSpace(instruction)
	if request == "" {
		request = topicagent.PromptDirective(intent)
	}

	run, err := a.service.Start(ctx, ownerID, labID, research.Ask{Request: request})
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("research run %s (%s)", run.ID, run.Status), nil
}

type topicCounterAdapter struct {
	service *weblookup.Service
}

func (a topicCounterAdapter) RunCounterEvidence(ctx context.Context, ownerID, _, claim, contextText string) (string, error) {
	res, err := a.service.FindCounter(ctx, ownerID, weblookup.CounterRequest{
		Claim:   claim,
		Context: contextText,
	})
	if err != nil {
		return "", err
	}

	challenges := 0
	for _, f := range res.Findings {
		if f.Stance == weblookup.StanceChallenges {
			challenges++
		}
	}

	return fmt.Sprintf("counter-evidence found %d findings (%d challenging)", len(res.Findings), challenges), nil
}
