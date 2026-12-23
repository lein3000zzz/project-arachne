package app

import (
	"context"
	"errors"
	"strings"
	"time"
	"web-crawler/internal/appconfig"
	"web-crawler/internal/domain/config"
	"web-crawler/internal/pages"
	"web-crawler/internal/processor"
	"web-crawler/internal/processor/queue"
	"web-crawler/internal/runs"
	"web-crawler/internal/urlnorm"
	"web-crawler/internal/webcrawler"
	"web-crawler/internal/webcrawler/runstates"

	"github.com/lein3000zzz/vault-config-manager/pkg/manager"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
)

type CrawlerApp struct {
	logger          *zap.SugaredLogger
	crawler         webcrawler.Crawler
	processorQueue  processor.Processor
	pageRepo        pages.PageRepo
	runStateManager runstates.RunStateManager
	runs            RunRecorder
	tracerProvider  *tracesdk.TracerProvider
	secretManager   manager.SecretManager

	maxConcurrentRuns int
	cfg               appconfig.Config
}

// RunRecorder keeps the record of runs that progress reports are read from. A
// failure to record never affects the crawl; what is on record tells a run
// delivered again after it finished from one still to crawl.
type RunRecorder interface {
	Started(ctx context.Context, run *config.Run, startURL string) error
	Finished(ctx context.Context, run *config.Run, note string) error
	Get(ctx context.Context, id string) (runs.Run, error)
}

type runOutcome int

const (
	// The message is finished with.
	runHandled runOutcome = iota
	// Not now: the queue delivers it again later.
	runPostponed
	// Shutdown came first: left unacked, it is redelivered after the restart.
	runInterrupted
)

const (
	runSlotWait = 30 * time.Second
	// Short, for the oldest postponed run to be the next one tried.
	runRetryDelay = 5 * time.Second
)

func NewCrawlerApp(logger *zap.SugaredLogger, crawler webcrawler.Crawler, pagesRepo pages.PageRepo, processorQueue processor.Processor, runStateManager runstates.RunStateManager, runs RunRecorder, tp *tracesdk.TracerProvider, cfg appconfig.Config) *CrawlerApp {
	return &CrawlerApp{
		runs:              runs,
		logger:            logger,
		crawler:           crawler,
		processorQueue:    processorQueue,
		pageRepo:          pagesRepo,
		runStateManager:   runStateManager,
		maxConcurrentRuns: cfg.Crawler.RunWorkers,
		tracerProvider:    tp,
		cfg:               cfg,
	}
}

func (app *CrawlerApp) StartApp(ctx context.Context) error {
	err := app.pageRepo.EnsureConnectivity()
	if err != nil {
		app.logger.Errorf("Error ensuring connectivity: %v", err)
		return err
	}

	crawlerCfg := app.buildCrawlerConfig()

	go app.processorQueue.StartRunConsumer()
	go app.processorQueue.StartTaskConsumer()

	go app.pageRepo.StartSaverWorkers(app.cfg.Crawler.SaverWorkers)

	go app.crawler.StartCrawler(crawlerCfg)

	go app.startRunListener(ctx)

	return nil
}

func (app *CrawlerApp) startRunListener(ctx context.Context) {
	tracer := app.tracerProvider.Tracer("CrawlerApp.RunListener")

	ctx, span := tracer.Start(ctx, "RunListener")
	defer span.End()

	span.SetAttributes(attribute.Int("max_concurrent_runs", app.maxConcurrentRuns))
	app.logger.Info("Run listener started")

	runsChan := app.processorQueue.GetRunsChan()

	for run := range runsChan {
		if ctx.Err() != nil {
			app.logger.Info("Shutting down; pending runs are redelivered after restart")
			return
		}

		switch app.processRun(ctx, tracer, run) {
		case runHandled:
			run.Ack()
		case runPostponed:
			run.Nak(runRetryDelay)
		case runInterrupted:
		}
	}

	span.AddEvent("Runs channel closed, exiting RunListener...")
	app.logger.Info("Runs channel closed, exiting RunListener...")
}

func (app *CrawlerApp) processRun(ctx context.Context, tracer trace.Tracer, run *config.Run) runOutcome {
	if run.MaxDepth < 1 || run.MaxLinks < 1 {
		app.logger.Warnw("Dropping run that can never crawl anything", "runID", run.ID, "maxDepth", run.MaxDepth, "maxLinks", run.MaxLinks)
		app.recordDropped(run, "depth and link limit must be at least 1")

		return runHandled
	}

	startURL, ok := urlnorm.FromUserInput(run.StartURL)
	if !ok {
		app.logger.Warnw("Dropping run with an unusable start URL", "runID", run.ID, "startURL", run.StartURL)
		app.recordDropped(run, "the start URL is not a web address")

		return runHandled
	}

	if run.Scope != "" {
		scope, ok := urlnorm.FromUserInput(run.Scope)
		if !ok || !strings.HasPrefix(startURL, scope) {
			app.logger.Warnw("Dropping run whose start URL is outside its scope", "runID", run.ID, "startURL", startURL, "scope", run.Scope)
			app.recordDropped(run, "the start URL is outside the scope")

			return runHandled
		}

		// Canonical, so it compares with the canonical URLs links are made of.
		run.Scope = scope
	}

	// Asked before the wait too: a finished run has no use for a slot.
	if finished, err := app.alreadyFinished(ctx, run); err != nil {
		return app.postpone(ctx, run, "Failed to look up the run", err)
	} else if finished {
		return runHandled
	}

	slotCtx, cancel := context.WithTimeout(ctx, runSlotWait)
	defer cancel()

	if err := app.waitForRunSlot(slotCtx, tracer, run); err != nil {
		return app.postpone(ctx, run, "No run slot yet", err)
	}

	// Another copy of the message may have been crawled during the wait. Its state
	// in Redis is gone by then, so nothing else would stop a second crawl.
	finished, err := app.alreadyFinished(ctx, run)
	if err != nil {
		// The slot stays: it may be a copy's that is being crawled right now.
		return app.postpone(ctx, run, "Failed to look up the run", err)
	}

	if finished {
		_ = app.releaseRunSlot(run)
		return runHandled
	}

	firstTask := &config.Task{
		URL:          startURL,
		Run:          run,
		CurrentDepth: 0,
	}

	if err := app.processorQueue.SendTask(firstTask); err != nil {
		app.handleDispatchError(ctx, tracer, run, err)

		switch {
		case errors.Is(err, queue.ErrQueueClosed):
			return runInterrupted
		case errors.Is(err, processor.ErrInvalidURL), errors.Is(err, processor.ErrRunLimitExceeded):
			app.recordDropped(run, "the start page could not be queued")
			return runHandled
		}

		return app.postpone(ctx, run, "The first task was not queued", err)
	}

	if app.runs != nil {
		if err := app.runs.Started(ctx, run, startURL); err != nil {
			app.logger.Warnw("Failed to record the start of the run", "runID", run.ID, "error", err)
		}
	}

	return runHandled
}

func (app *CrawlerApp) postpone(ctx context.Context, run *config.Run, why string, err error) runOutcome {
	if ctx.Err() != nil {
		return runInterrupted
	}

	app.logger.Warnw(why+"; the run is tried again later", "runID", run.ID, "error", err)

	return runPostponed
}

func (app *CrawlerApp) alreadyFinished(ctx context.Context, run *config.Run) (bool, error) {
	if app.runs == nil {
		return false, nil
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	recorded, err := app.runs.Get(ctx, run.ID)
	if errors.Is(err, runs.ErrNotFound) {
		return false, nil
	}

	if err != nil || recorded.FinishedAt == nil {
		return false, err
	}

	app.logger.Infow("Skipping a run that already finished", "runID", run.ID, "finishedAt", recorded.FinishedAt)

	return true, nil
}

func (app *CrawlerApp) recordDropped(run *config.Run, note string) {
	if app.runs == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := app.runs.Finished(ctx, run, note); err != nil {
		app.logger.Warnw("Failed to record a dropped run", "runID", run.ID, "error", err)
	}
}

func (app *CrawlerApp) waitForRunSlot(ctx context.Context, tracer trace.Tracer, run *config.Run) error {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		_, span := tracer.Start(ctx, "AcquireSlot")
		span.SetAttributes(
			attribute.String("run_id", run.ID),
			attribute.Int("max_concurrent_runs", app.maxConcurrentRuns),
		)

		acquired, _, err := app.runStateManager.AcquireRunSlot(ctx, run.ID, app.maxConcurrentRuns, app.cfg.RunState.SlotLease.Std())
		span.SetAttributes(attribute.Bool("acquired", acquired))

		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "Slot acquisition error")
			span.End()
			return err
		}

		if acquired {
			span.SetStatus(codes.Ok, "Slot acquired")
			span.End()
			return nil
		}

		span.End()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			continue
		}
	}
}

func (app *CrawlerApp) handleDispatchError(ctx context.Context, tracerProvider trace.Tracer, run *config.Run, err error) {
	app.logger.Errorf("Error sending first task for run %s: %v", run.ID, err)

	_, span := tracerProvider.Start(ctx, "HandleDispatchError")
	defer span.End()

	span.RecordError(err)
	span.SetStatus(codes.Error, "First task send failed")

	if releaseErr := app.releaseRunSlot(run); releaseErr != nil {
		span.RecordError(releaseErr)
	}
}

func (app *CrawlerApp) releaseRunSlot(run *config.Run) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := app.runStateManager.ReleaseRunSlot(ctx, run.ID)
	if err != nil {
		app.logger.Errorw("Failed to release a run slot; it frees itself when the lease expires", "runID", run.ID, "error", err)
	}

	return err
}

func (app *CrawlerApp) buildCrawlerConfig() *webcrawler.CrawlerConfig {
	return &webcrawler.CrawlerConfig{
		TaskConsumerChan: app.processorQueue.GetTasksChan(),
		SaverChan:        app.pageRepo.GetSaverChan(),
		TaskSender:       app.processorQueue,
		WorkersNumber:    app.cfg.Crawler.TaskWorkers,
	}
}

func (app *CrawlerApp) ShutdownTimeout() time.Duration {
	return app.cfg.Shutdown.Timeout.Std()
}

// StopApp shuts down in stages because each stage closes channels the next one's
// goroutines write to. Stopping the queues closes the crawl workers' input; the
// crawler waits for them before closing its own outputs; the page savers' input is
// closed only after that.
func (app *CrawlerApp) StopApp(ctx context.Context) error {
	stages := [][]func(context.Context) error{
		{app.processorQueue.StopProcessor},
		{app.crawler.Shutdown},
		{
			app.pageRepo.Shutdown,
			app.tracerProvider.Shutdown,
			// app.runStateManager.ReleaseRunSlot, // Optional for now. Vital for distributed setups, but more work will
			// be needed here for sure
			app.runStateManager.Stop,
		},
	}

	var errs []error

	for _, stage := range stages {
		eg := &errgroup.Group{}
		for _, shutdown := range stage {
			eg.Go(func() error {
				subCtx, cancel := context.WithTimeout(ctx, app.cfg.Shutdown.ComponentTimeout.Std())
				defer cancel()

				return shutdown(subCtx)
			})
		}

		errs = append(errs, eg.Wait())
	}

	return errors.Join(errs...)
}
