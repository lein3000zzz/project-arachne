package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultHeartbeatInterval = 25 * time.Second
	defaultShutdownTimeout   = 30 * time.Second
	defaultDeltaFlushEvery   = 80 * time.Millisecond
	defaultDeltaFlushBytes   = 256
	defaultReconnectMinWait  = 1 * time.Second
	defaultReconnectMaxWait  = 30 * time.Second
)

type RunnerConfig struct {
	Name              string
	Adapter           Adapter
	Client            *Client
	MaxConcurrency    int
	HeartbeatInterval time.Duration
	ShutdownTimeout   time.Duration
	DeltaFlushEvery   time.Duration
	DeltaFlushBytes   int
	ReconnectMinWait  time.Duration
	ReconnectMaxWait  time.Duration
	Capabilities      map[string]any
	Metadata          map[string]any
	Logger            *slog.Logger
}

type Runner struct {
	cfg RunnerConfig

	activeMu sync.Mutex
	active   map[string]struct{}

	inFlightMu sync.Mutex
	inFlight   map[string]struct{}
}

func NewRunner(cfg RunnerConfig) (*Runner, error) {
	if cfg.Adapter == nil {
		return nil, errors.New("runner requires an adapter")
	}
	if cfg.Client == nil {
		return nil, errors.New("runner requires a client")
	}
	if strings.TrimSpace(cfg.Name) == "" {
		return nil, errors.New("runner requires a worker name")
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = 1
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = defaultHeartbeatInterval
	}
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = defaultShutdownTimeout
	}
	if cfg.DeltaFlushEvery <= 0 {
		cfg.DeltaFlushEvery = defaultDeltaFlushEvery
	}
	if cfg.DeltaFlushBytes <= 0 {
		cfg.DeltaFlushBytes = defaultDeltaFlushBytes
	}
	if cfg.ReconnectMinWait <= 0 {
		cfg.ReconnectMinWait = defaultReconnectMinWait
	}
	if cfg.ReconnectMaxWait <= 0 {
		cfg.ReconnectMaxWait = defaultReconnectMaxWait
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}

	return &Runner{
		cfg:      cfg,
		active:   make(map[string]struct{}),
		inFlight: make(map[string]struct{}),
	}, nil
}

func (r *Runner) Run(ctx context.Context) error {
	caps := mergeMaps(map[string]any{
		"adapter":   r.cfg.Adapter.Name(),
		"streaming": true,
	}, r.cfg.Capabilities)

	host, _ := os.Hostname()
	meta := mergeMaps(map[string]any{
		"adapter":  r.cfg.Adapter.Name(),
		"os":       runtime.GOOS,
		"arch":     runtime.GOARCH,
		"hostname": host,
	}, r.cfg.Metadata)

	driver, err := r.cfg.Client.Register(ctx, RegisterRequest{
		Name:           r.cfg.Name,
		Kind:           r.cfg.Adapter.DriverKind(),
		Model:          r.cfg.Adapter.Model(),
		MaxConcurrency: r.cfg.MaxConcurrency,
		Capabilities:   caps,
		Metadata:       meta,
	})
	if err != nil {
		return fmt.Errorf("register worker: %w", err)
	}

	r.cfg.Logger.Info("worker registered",
		"worker_id", driver.ID,
		"name", r.cfg.Name,
		"kind", r.cfg.Adapter.DriverKind(),
		"adapter", r.cfg.Adapter.Name(),
		"max_concurrency", r.cfg.MaxConcurrency,
	)

	hbCtx, cancelHB := context.WithCancel(ctx)
	var hbWG sync.WaitGroup
	hbWG.Add(1)
	go func() {
		defer hbWG.Done()
		r.heartbeatLoop(hbCtx, driver.ID, meta)
	}()

	// Jobs run on a detached context so SIGINT/SIGTERM lets in-flight work finish within ShutdownTimeout.
	jobCtx, cancelJobs := context.WithCancel(context.Background())
	defer cancelJobs()

	sem := make(chan struct{}, r.cfg.MaxConcurrency)
	var jobsWG sync.WaitGroup

	backoff := r.cfg.ReconnectMinWait
	for ctx.Err() == nil {
		streamErr := r.cfg.Client.StreamJobs(ctx, driver.ID, func(eventType string, data []byte) {
			switch eventType {
			case "ready":
				backoff = r.cfg.ReconnectMinWait
				r.cfg.Logger.Info("job stream connected", "worker_id", driver.ID)
			case "ping":
				backoff = r.cfg.ReconnectMinWait
			case "job":
				backoff = r.cfg.ReconnectMinWait
				var job Job
				if err := json.Unmarshal(data, &job); err != nil {
					r.cfg.Logger.Warn("failed to decode job event", "err", err)
					return
				}
				if job.ID == "" {
					r.cfg.Logger.Warn("ignoring job event without id")
					return
				}
				if !r.markInFlight(job.ID) {
					return
				}

				jobsWG.Add(1)
				go func(j Job) {
					defer jobsWG.Done()
					defer r.clearInFlight(j.ID)

					select {
					case sem <- struct{}{}:
					case <-ctx.Done():
						return
					}
					defer func() { <-sem }()

					r.handleJob(jobCtx, driver.ID, j)
				}(job)
			}
		})

		if ctx.Err() != nil {
			break
		}

		if streamErr != nil {
			r.cfg.Logger.Warn("job stream disconnected, reconnecting", "err", streamErr, "backoff", backoff)
		} else {
			r.cfg.Logger.Info("job stream closed by server, reconnecting", "backoff", backoff)
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}

		backoff *= 2
		if backoff > r.cfg.ReconnectMaxWait {
			backoff = r.cfg.ReconnectMaxWait
		}
	}

	cancelHB()
	hbWG.Wait()

	// Wait for in-flight jobs up to ShutdownTimeout before cancelling them.
	done := make(chan struct{})
	go func() {
		jobsWG.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(r.cfg.ShutdownTimeout):
		r.cfg.Logger.Warn("shutdown timeout reached, cancelling active jobs", "active_jobs", len(r.activeJobs()))
		cancelJobs()
		<-done
	}

	return nil
}

func (r *Runner) heartbeatLoop(ctx context.Context, workerID string, meta map[string]any) {
	send := func() {
		hbCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		active := r.activeJobs()
		err := r.cfg.Client.Heartbeat(hbCtx, workerID, HeartbeatRequest{
			Status:       "online",
			ActiveJobs:   len(active),
			ActiveJobIDs: active,
			Metadata:     meta,
		})
		if err != nil && ctx.Err() == nil {
			r.cfg.Logger.Warn("heartbeat failed", "worker_id", workerID, "err", err)
		}
	}

	send()

	ticker := time.NewTicker(r.cfg.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			send()
		}
	}
}

func (r *Runner) handleJob(ctx context.Context, workerID string, job Job) {
	claimCtx, cancelClaim := context.WithTimeout(ctx, 15*time.Second)
	claimed, err := r.cfg.Client.ClaimJob(claimCtx, job.ID, workerID)
	cancelClaim()
	if err != nil {
		r.cfg.Logger.Warn("claim job failed", "job_id", job.ID, "err", err)
		return
	}
	if !claimed {
		r.cfg.Logger.Debug("job already claimed, skipping", "job_id", job.ID)
		return
	}

	r.setActive(job.ID, true)
	defer r.setActive(job.ID, false)

	r.cfg.Logger.Info("job claimed", "job_id", job.ID, "kind", job.Kind)

	env, err := NewSandboxEnv(r.cfg.Client.BaseURL, job.Payload.MCPURL, r.cfg.Client.Token)
	if err != nil {
		r.reportFailure(job.ID, fmt.Sprintf("prepare sandbox: %v", err))
		return
	}
	defer func() {
		if cleanErr := env.Cleanup(); cleanErr != nil {
			r.cfg.Logger.Warn("sandbox cleanup error", "job_id", job.ID, "err", cleanErr)
		}
	}()

	sink := newThrottledSink(ctx, r.cfg.Client, job.ID, r.cfg.DeltaFlushEvery, r.cfg.DeltaFlushBytes, r.cfg.Logger)
	res, runErr := r.cfg.Adapter.Run(ctx, job, env, sink)
	sink.Close()

	if runErr != nil {
		r.cfg.Logger.Warn("job failed", "job_id", job.ID, "err", runErr)
		r.reportFailure(job.ID, runErr.Error())
		return
	}

	model := res.Model
	if model == "" {
		model = r.cfg.Adapter.Model()
	}

	reportCtx, cancelReport := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelReport()
	if err := r.cfg.Client.CompleteJob(reportCtx, job.ID, CompleteRequest{
		Text:             res.Text,
		Model:            model,
		PromptTokens:     res.PromptTokens,
		CompletionTokens: res.CompletionTokens,
	}); err != nil {
		r.cfg.Logger.Warn("report job completion failed", "job_id", job.ID, "err", err)
		return
	}
	r.cfg.Logger.Info("job completed", "job_id", job.ID, "chars", len(res.Text))
}

func (r *Runner) reportFailure(jobID, errMsg string) {
	reportCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := r.cfg.Client.FailJob(reportCtx, jobID, errMsg); err != nil {
		r.cfg.Logger.Warn("report job failure failed", "job_id", jobID, "err", err)
	}
}

func (r *Runner) setActive(jobID string, active bool) {
	r.activeMu.Lock()
	defer r.activeMu.Unlock()
	if active {
		r.active[jobID] = struct{}{}
	} else {
		delete(r.active, jobID)
	}
}

func (r *Runner) activeJobs() []string {
	r.activeMu.Lock()
	defer r.activeMu.Unlock()
	return slices.Sorted(maps.Keys(r.active))
}

func (r *Runner) markInFlight(jobID string) bool {
	r.inFlightMu.Lock()
	defer r.inFlightMu.Unlock()
	if _, exists := r.inFlight[jobID]; exists {
		return false
	}
	r.inFlight[jobID] = struct{}{}
	return true
}

func (r *Runner) clearInFlight(jobID string) {
	r.inFlightMu.Lock()
	delete(r.inFlight, jobID)
	r.inFlightMu.Unlock()
}

func mergeMaps(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

type throttledSink struct {
	ctx        context.Context
	client     *Client
	jobID      string
	flushEvery time.Duration
	flushBytes int
	logger     *slog.Logger

	mu        sync.Mutex
	buf       strings.Builder
	closed    bool
	triggerCh chan struct{}
	stageCh   chan string
	stopCh    chan struct{}
	doneCh    chan struct{}
}

func newThrottledSink(ctx context.Context, client *Client, jobID string, flushEvery time.Duration, flushBytes int, logger *slog.Logger) *throttledSink {
	s := &throttledSink{
		ctx:        ctx,
		client:     client,
		jobID:      jobID,
		flushEvery: flushEvery,
		flushBytes: flushBytes,
		logger:     logger,
		triggerCh:  make(chan struct{}, 1),
		stageCh:    make(chan string),
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
	}
	go s.loop()
	return s
}

func (s *throttledSink) OnStage(stage string) {
	if strings.TrimSpace(stage) == "" {
		return
	}
	select {
	case s.stageCh <- stage:
	case <-s.stopCh:
	}
}

func (s *throttledSink) OnDelta(delta string) {
	if delta == "" {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.buf.WriteString(delta)
	shouldFlush := s.buf.Len() >= s.flushBytes
	s.mu.Unlock()

	if shouldFlush {
		select {
		case s.triggerCh <- struct{}{}:
		default:
		}
	}
}

func (s *throttledSink) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		<-s.doneCh
		return
	}
	s.closed = true
	s.mu.Unlock()

	close(s.stopCh)
	<-s.doneCh
}

func (s *throttledSink) loop() {
	ticker := time.NewTicker(s.flushEvery)
	defer ticker.Stop()
	defer close(s.doneCh)

	for {
		select {
		case <-s.triggerCh:
			s.flush()
		case <-ticker.C:
			s.flush()
		case stage := <-s.stageCh:
			s.flush()
			s.postEvent(JobEventRequest{Kind: "stage", Stage: stage})
		case <-s.stopCh:
			s.flush()
			return
		}
	}
}

func (s *throttledSink) flush() {
	s.mu.Lock()
	if s.buf.Len() == 0 {
		s.mu.Unlock()
		return
	}
	chunk := s.buf.String()
	s.buf.Reset()
	s.mu.Unlock()

	s.postEvent(JobEventRequest{Kind: "delta", Delta: chunk})
}

func (s *throttledSink) postEvent(req JobEventRequest) {
	postCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.client.PostEvent(postCtx, s.jobID, req); err != nil && s.ctx.Err() == nil {
		s.logger.Warn("post job event failed", "job_id", s.jobID, "kind", req.Kind, "err", err)
	}
}
