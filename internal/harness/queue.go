package harness

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"web-crawler/internal/auth"
	"web-crawler/internal/llm"
)

const (
	JobKindChatTurn = "chat_turn"

	JobStatusQueued    = "queued"
	JobStatusClaimed   = "claimed"
	JobStatusRunning   = "running"
	JobStatusCompleted = "completed"
	JobStatusFailed    = "failed"
	JobStatusCancelled = "cancelled"

	JobEventStage     = "stage"
	JobEventDelta     = "delta"
	JobEventCompleted = "completed"
	JobEventFailed    = "failed"

	// A few missed heartbeats, and well short of the time a chat turn is given:
	// a longer lease would never run out before the turn itself.
	defaultJobLeaseDuration = 2 * time.Minute
	defaultJobListLimit     = 25
	maxJobListLimit         = 100
	workerSubBufferSize     = 64
	jobSubBufferSize        = 512

	// How often a waiting turn looks whether its worker's lease ran out.
	maxLeaseCheckInterval = 15 * time.Second
)

var (
	ErrJobNotFound       = errors.New("harness job not found")
	ErrJobForbidden      = errors.New("not allowed to access this harness job")
	ErrJobAlreadyClaimed = errors.New("harness job is already claimed")
	ErrJobInvalid        = errors.New("invalid harness job request")
	ErrJobFailed         = errors.New("worker job failed")
	ErrJobCancelled      = errors.New("harness job was cancelled")
	ErrJobFinished       = errors.New("harness job is already finished")
	// ErrJobLeaseExpired is also the error kept on a job whose worker went silent.
	ErrJobLeaseExpired = errors.New("worker lease expired")
)

type JobMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type JobPayload struct {
	System      string       `json:"system,omitempty"`
	Messages    []JobMessage `json:"messages,omitempty"`
	MaxTokens   int          `json:"max_tokens,omitempty"`
	Temperature *float64     `json:"temperature,omitempty"`
	Question    string       `json:"question,omitempty"`
	MCPURL      string       `json:"mcp_url,omitempty"`
}

type JobResult struct {
	Text             string `json:"text"`
	Model            string `json:"model,omitempty"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
}

type JobEvent struct {
	Kind   string     `json:"kind"`
	Stage  string     `json:"stage,omitempty"`
	Delta  string     `json:"delta,omitempty"`
	Result *JobResult `json:"result,omitempty"`
	Error  string     `json:"error,omitempty"`
}

func (e JobEvent) isTerminal() bool {
	return e.Kind == JobEventCompleted || e.Kind == JobEventFailed
}

type Job struct {
	ID            string     `json:"id"`
	OwnerID       string     `json:"owner_id"`
	DriverID      string     `json:"driver_id"`
	Kind          string     `json:"kind"`
	Status        string     `json:"status"`
	Payload       JobPayload `json:"payload"`
	Result        *JobResult `json:"result,omitempty"`
	Error         string     `json:"error,omitempty"`
	ProgressStage string     `json:"progress_stage,omitempty"`
	ClaimedBy     string     `json:"claimed_by,omitempty"`
	LeaseUntil    *time.Time `json:"lease_until,omitempty"`
	CreatedAt     time.Time  `json:"created_at,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
}

func (j Job) inProgress() bool {
	return j.Status == JobStatusClaimed || j.Status == JobStatusRunning
}

func (j Job) leaseExpired() bool {
	return j.Status == JobStatusFailed && j.Error == ErrJobLeaseExpired.Error()
}

// finishedError says why a job that is over takes no more results.
func (j Job) finishedError() error {
	if j.leaseExpired() {
		return ErrJobLeaseExpired
	}

	return ErrJobFinished
}

type WorkerRegisterRequest struct {
	Name           string         `json:"name"`
	Kind           DriverKind     `json:"kind"`
	Model          string         `json:"model,omitempty"`
	MaxConcurrency int            `json:"max_concurrency"`
	Capabilities   map[string]any `json:"capabilities,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

type WorkerHeartbeatRequest struct {
	Status     string `json:"status"`
	ActiveJobs int    `json:"active_jobs"`
	// The jobs being run. Workers of before it was sent give their number alone.
	ActiveJobIDs []string       `json:"active_job_ids,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
}

type JobStore interface {
	UpsertWorkerDriver(ctx context.Context, d Driver, seenAt time.Time) (Driver, error)
	GetDriver(ctx context.Context, driverID string) (Driver, error)
	UpdateDriverHeartbeat(ctx context.Context, driverID, status string, seenAt time.Time, metadata map[string]any) error

	CreateJob(ctx context.Context, job Job) (Job, error)
	GetJob(ctx context.Context, jobID string) (Job, error)
	ListQueuedJobsForDriver(ctx context.Context, driverID, driverOwnerID string, driverShared bool) ([]Job, error)
	ClaimJob(ctx context.Context, jobID, driverOwnerID, workerID string, startedAt, leaseUntil time.Time) (Job, error)
	UpdateJobProgress(ctx context.Context, jobID, stage string) error
	// RenewJobLease extends the lease of a job in progress, and never shortens it.
	RenewJobLease(ctx context.Context, jobID string, leaseUntil time.Time) error
	// RenewDriverLeases does so for those of the jobs given that are the driver's,
	// or for all of the driver's when none are.
	RenewDriverLeases(ctx context.Context, driverID string, jobIDs []string, leaseUntil time.Time) error
	// ExpireJobs fails every job in progress whose lease ended before now.
	ExpireJobs(ctx context.Context, now time.Time, errMsg string) ([]Job, error)
	// CompleteJob and FailJob end a job once: one that is over already stays as it
	// is, and the error says why.
	CompleteJob(ctx context.Context, jobID string, res JobResult, finishedAt time.Time) (Job, error)
	FailJob(ctx context.Context, jobID, errMsg string, finishedAt time.Time) (Job, error)
	CancelJob(ctx context.Context, jobID, errMsg string, finishedAt time.Time) error
	ListJobsByOwner(ctx context.Context, ownerID string, limit int) ([]Job, error)
}

// JobBroker provides in-memory pub/sub for worker job dispatch and live job
// progress/delta streaming so workers and callers avoid database polling.
type JobBroker struct {
	mu         sync.RWMutex
	nextID     uint64
	workerSubs map[string]map[uint64]chan Job
	jobSubs    map[string]map[uint64]chan JobEvent
}

func NewJobBroker() *JobBroker {
	return &JobBroker{
		workerSubs: make(map[string]map[uint64]chan Job),
		jobSubs:    make(map[string]map[uint64]chan JobEvent),
	}
}

func (b *JobBroker) SubscribeWorker(driverID string) (<-chan Job, func()) {
	ch := make(chan Job, workerSubBufferSize)

	b.mu.Lock()
	b.nextID++
	id := b.nextID
	if b.workerSubs[driverID] == nil {
		b.workerSubs[driverID] = make(map[uint64]chan Job)
	}
	b.workerSubs[driverID][id] = ch
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			if subs, ok := b.workerSubs[driverID]; ok {
				if c, exists := subs[id]; exists {
					delete(subs, id)
					close(c)
				}
				if len(subs) == 0 {
					delete(b.workerSubs, driverID)
				}
			}
			b.mu.Unlock()
		})
	}

	return ch, unsubscribe
}

func (b *JobBroker) PublishWorkerJob(driverID string, job Job) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	for _, ch := range b.workerSubs[driverID] {
		select {
		case ch <- job:
		default:
		}
	}
}

func (b *JobBroker) SubscribeJob(jobID string) (<-chan JobEvent, func()) {
	ch := make(chan JobEvent, jobSubBufferSize)

	b.mu.Lock()
	b.nextID++
	id := b.nextID
	if b.jobSubs[jobID] == nil {
		b.jobSubs[jobID] = make(map[uint64]chan JobEvent)
	}
	b.jobSubs[jobID][id] = ch
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			if subs, ok := b.jobSubs[jobID]; ok {
				if c, exists := subs[id]; exists {
					delete(subs, id)
					close(c)
				}
				if len(subs) == 0 {
					delete(b.jobSubs, jobID)
				}
			}
			b.mu.Unlock()
		})
	}

	return ch, unsubscribe
}

func (b *JobBroker) PublishJobEvent(jobID string, ev JobEvent) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	for _, ch := range b.jobSubs[jobID] {
		select {
		case ch <- ev:
		default:
			if ev.isTerminal() {
				// Evict one buffered non-terminal event so terminal completion/failure is never dropped.
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- ev:
				default:
				}
			}
		}
	}
}

type JobServiceOption func(*JobService)

func WithJobBroker(broker *JobBroker) JobServiceOption {
	return func(s *JobService) {
		if broker != nil {
			s.broker = broker
		}
	}
}

func WithJobClock(now func() time.Time) JobServiceOption {
	return func(s *JobService) {
		if now != nil {
			s.now = now
		}
	}
}

func WithJobLeaseDuration(d time.Duration) JobServiceOption {
	return func(s *JobService) {
		if d > 0 {
			s.leaseDuration = d
		}
	}
}

type JobService struct {
	store         JobStore
	broker        *JobBroker
	now           func() time.Time
	leaseDuration time.Duration
}

var _ WorkerExecutor = (*JobService)(nil)

func NewJobService(store JobStore, opts ...JobServiceOption) *JobService {
	svc := &JobService{
		store:         store,
		broker:        NewJobBroker(),
		now:           time.Now,
		leaseDuration: defaultJobLeaseDuration,
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}

func (s *JobService) Broker() *JobBroker {
	return s.broker
}

func (s *JobService) RegisterWorker(ctx context.Context, user auth.User, req WorkerRegisterRequest) (Driver, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxDriverNameRunes || strings.ContainsFunc(name, unicode.IsControl) {
		return Driver{}, fmt.Errorf("%w: name must be 1-%d characters", ErrDriverInvalid, maxDriverNameRunes)
	}

	if !req.Kind.IsWorker() {
		return Driver{}, fmt.Errorf("%w: worker kind must be worker_acp, worker_cli, or worker_exec", ErrDriverInvalid)
	}

	model := strings.TrimSpace(req.Model)
	if model != "" && (utf8.RuneCountInString(model) > maxDriverModelRunes || strings.ContainsFunc(model, unicode.IsControl)) {
		return Driver{}, fmt.Errorf("%w: model must be at most %d characters", ErrDriverInvalid, maxDriverModelRunes)
	}

	maxConc := req.MaxConcurrency
	if maxConc <= 0 {
		maxConc = 1
	}
	if maxConc > maxDriverConcurrency {
		return Driver{}, fmt.Errorf("%w: max_concurrency must be at most %d", ErrDriverInvalid, maxDriverConcurrency)
	}

	now := s.now().UTC()
	caps := cloneMap(req.Capabilities)
	if caps == nil {
		caps = map[string]any{}
	}
	meta := cloneMap(req.Metadata)
	if meta == nil {
		meta = map[string]any{}
	}

	d, err := s.store.UpsertWorkerDriver(ctx, Driver{
		OwnerID:        user.ID,
		Name:           name,
		Kind:           req.Kind,
		Provider:       req.Kind.DefaultProvider(),
		Model:          model,
		MaxConcurrency: maxConc,
		Status:         "online",
		Capabilities:   caps,
		Metadata:       meta,
	}, now)
	if err != nil {
		return Driver{}, err
	}

	d.Online = true
	if d.Capabilities == nil {
		d.Capabilities = map[string]any{}
	}
	if d.Metadata == nil {
		d.Metadata = map[string]any{}
	}

	return d, nil
}

func (s *JobService) Heartbeat(ctx context.Context, user auth.User, driverID string, req WorkerHeartbeatRequest) error {
	driver, err := s.requireOwnedWorker(ctx, user, driverID)
	if err != nil {
		return err
	}

	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = "online"
	}

	merged := cloneMap(driver.Metadata)
	if merged == nil {
		merged = map[string]any{}
	}
	for k, v := range req.Metadata {
		merged[k] = v
	}
	merged["active_jobs"] = req.ActiveJobs

	now := s.now().UTC()
	if err := s.store.UpdateDriverHeartbeat(ctx, driverID, status, now, merged); err != nil {
		return err
	}

	// A model may think for longer than a lease without a word. Only the jobs named
	// are renewed: a worker started again after a crash has none of its earlier
	// ones, and two processes under one name share a driver. From a number alone
	// the lost job cannot be told from the live ones, so none is given up.
	if req.ActiveJobs > 0 {
		if err := s.store.RenewDriverLeases(ctx, driverID, req.ActiveJobIDs, now.Add(s.leaseDuration)); err != nil {
			return err
		}
	}

	return s.expireJobs(ctx)
}

// expireJobs fails the jobs whose worker went silent and tells whoever waits for
// them. Workers' heartbeats, lists of jobs and waiting turns all come through
// here, so no job outlives its lease for long.
func (s *JobService) expireJobs(ctx context.Context) error {
	expired, err := s.store.ExpireJobs(ctx, s.now().UTC(), ErrJobLeaseExpired.Error())
	if err != nil {
		return err
	}

	for _, job := range expired {
		s.broker.PublishJobEvent(job.ID, JobEvent{Kind: JobEventFailed, Error: job.Error})
	}

	return nil
}

// renewLease keeps the job with a worker that is heard from. Deltas come many a
// second, so a lease all but whole is left as it is.
func (s *JobService) renewLease(ctx context.Context, job Job) error {
	until := s.now().UTC().Add(s.leaseDuration)
	if !job.inProgress() || (job.LeaseUntil != nil && until.Sub(*job.LeaseUntil) < s.leaseDuration/10) {
		return nil
	}

	return s.store.RenewJobLease(ctx, job.ID, until)
}

func (s *JobService) StreamWorkerJobs(ctx context.Context, user auth.User, driverID string) (<-chan Job, func(), error) {
	driver, err := s.requireOwnedWorker(ctx, user, driverID)
	if err != nil {
		return nil, nil, err
	}

	meta := cloneMap(driver.Metadata)
	if meta == nil {
		meta = map[string]any{}
	}
	if err := s.store.UpdateDriverHeartbeat(ctx, driverID, "online", s.now().UTC(), meta); err != nil {
		return nil, nil, err
	}

	if err := s.expireJobs(ctx); err != nil {
		return nil, nil, err
	}

	// Subscribe before loading queued rows so a job created during the query is not missed.
	liveCh, unsubLive := s.broker.SubscribeWorker(driverID)

	queued, err := s.store.ListQueuedJobsForDriver(ctx, driverID, driver.OwnerID, driver.Shared)
	if err != nil {
		unsubLive()
		return nil, nil, err
	}

	out := make(chan Job, len(queued)+workerSubBufferSize)
	stopCh := make(chan struct{})

	var stopOnce sync.Once
	cancel := func() {
		stopOnce.Do(func() {
			close(stopCh)
		})
	}

	go func() {
		defer unsubLive()
		defer close(out)

		seen := make(map[string]struct{}, len(queued))
		for _, job := range queued {
			seen[job.ID] = struct{}{}
			select {
			case out <- job:
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			}
		}

		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case job, ok := <-liveCh:
				if !ok {
					return
				}
				if _, dup := seen[job.ID]; dup {
					delete(seen, job.ID)
					continue
				}
				select {
				case out <- job:
				case <-ctx.Done():
					return
				case <-stopCh:
					return
				}
			}
		}
	}()

	return out, cancel, nil
}

func (s *JobService) ClaimJob(ctx context.Context, user auth.User, jobID, workerID string) (Job, error) {
	now := s.now().UTC()
	return s.store.ClaimJob(ctx, jobID, user.ID, strings.TrimSpace(workerID), now, now.Add(s.leaseDuration))
}

func (s *JobService) PushEvent(ctx context.Context, user auth.User, jobID string, ev JobEvent) error {
	ev.Kind = strings.TrimSpace(ev.Kind)
	if ev.Kind != JobEventStage && ev.Kind != JobEventDelta {
		return fmt.Errorf("%w: event kind must be stage or delta", ErrJobInvalid)
	}

	job, err := s.requireOwnedJob(ctx, user, jobID)
	if err != nil {
		return err
	}

	if job.leaseExpired() {
		return ErrJobLeaseExpired
	}

	if err := s.renewLease(ctx, job); err != nil {
		return err
	}

	if ev.Kind == JobEventStage {
		ev.Stage = strings.TrimSpace(ev.Stage)
		if err := s.store.UpdateJobProgress(ctx, jobID, ev.Stage); err != nil {
			return err
		}
	}

	s.broker.PublishJobEvent(jobID, ev)
	return nil
}

func (s *JobService) CompleteJob(ctx context.Context, user auth.User, jobID string, res JobResult) (Job, error) {
	if _, err := s.requireOwnedJob(ctx, user, jobID); err != nil {
		return Job{}, err
	}

	job, err := s.store.CompleteJob(ctx, jobID, res, s.now().UTC())
	if err != nil {
		return Job{}, err
	}

	resCopy := res
	s.broker.PublishJobEvent(jobID, JobEvent{
		Kind:   JobEventCompleted,
		Result: &resCopy,
	})

	return job, nil
}

func (s *JobService) FailJob(ctx context.Context, user auth.User, jobID, errMsg string) (Job, error) {
	if _, err := s.requireOwnedJob(ctx, user, jobID); err != nil {
		return Job{}, err
	}

	msg := strings.TrimSpace(errMsg)
	if msg == "" {
		msg = "worker reported failure"
	}

	job, err := s.store.FailJob(ctx, jobID, msg, s.now().UTC())
	if err != nil {
		return Job{}, err
	}

	s.broker.PublishJobEvent(jobID, JobEvent{
		Kind:  JobEventFailed,
		Error: msg,
	})

	return job, nil
}

func (s *JobService) ListJobs(ctx context.Context, userID string, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = defaultJobListLimit
	}
	if limit > maxJobListLimit {
		limit = maxJobListLimit
	}

	if err := s.expireJobs(ctx); err != nil {
		return nil, err
	}

	jobs, err := s.store.ListJobsByOwner(ctx, userID, limit)
	if err != nil {
		return nil, err
	}
	if jobs == nil {
		return []Job{}, nil
	}
	return jobs, nil
}

func (s *JobService) ExecuteChat(ctx context.Context, ownerID string, driver Driver, req llm.Request, onDelta func(string) error) (llm.Response, error) {
	if !driver.Kind.IsWorker() {
		return llm.Response{}, fmt.Errorf("%w: driver kind %s is not a worker", ErrDriverInvalid, driver.Kind)
	}
	if !driver.Online {
		return llm.Response{}, ErrWorkerOffline
	}

	msgs := make([]JobMessage, len(req.Messages))
	for i, m := range req.Messages {
		msgs[i] = JobMessage{
			Role:    string(m.Role),
			Content: m.Content,
		}
	}

	payload := JobPayload{
		System:    req.System,
		Messages:  msgs,
		MaxTokens: req.MaxTokens,
	}
	if req.Temperature != nil {
		t := *req.Temperature
		payload.Temperature = &t
	}

	created, err := s.store.CreateJob(ctx, Job{
		OwnerID:  ownerID,
		DriverID: driver.ID,
		Kind:     JobKindChatTurn,
		Status:   JobStatusQueued,
		Payload:  payload,
	})
	if err != nil {
		return llm.Response{}, err
	}

	// Subscribe before notifying the worker so fast worker replies cannot race ahead of the listener.
	eventCh, unsubscribe := s.broker.SubscribeJob(created.ID)
	defer unsubscribe()

	s.broker.PublishWorkerJob(driver.ID, created)

	leaseCheck := time.NewTicker(min(max(s.leaseDuration/10, time.Millisecond), maxLeaseCheckInterval))
	defer leaseCheck.Stop()

	turn := chatTurn{onDelta: onDelta}
	for {
		select {
		case <-ctx.Done():
			s.cancelJobDetached(created.ID, ctx.Err().Error())
			return llm.Response{}, ctx.Err()
		case <-leaseCheck.C:
			end := s.endedElsewhere(ctx, created.ID)
			if end == nil {
				continue
			}

			// What was streamed before the end comes first.
			for drained := false; !drained; {
				select {
				case ev, ok := <-eventCh:
					if !ok {
						return llm.Response{}, ErrJobCancelled
					}
					if resp, done, err := turn.handle(ev); done || err != nil {
						return s.endTurn(created.ID, resp, done, err)
					}
				default:
					drained = true
				}
			}

			resp, done, err := turn.handle(*end)
			return s.endTurn(created.ID, resp, done, err)
		case ev, ok := <-eventCh:
			if !ok {
				return llm.Response{}, ErrJobCancelled
			}
			if resp, done, err := turn.handle(ev); done || err != nil {
				return s.endTurn(created.ID, resp, done, err)
			}
		}
	}
}

// endTurn cancels a job still going when its turn could not go on.
func (s *JobService) endTurn(jobID string, resp llm.Response, done bool, err error) (llm.Response, error) {
	if !done {
		s.cancelJobDetached(jobID, err.Error())
	}

	return resp, err
}

// chatTurn puts a turn's answer together from the events of its job.
type chatTurn struct {
	onDelta  func(string) error
	streamed strings.Builder
}

// handle takes one event; done says the job is over.
func (t *chatTurn) handle(ev JobEvent) (resp llm.Response, done bool, err error) {
	switch ev.Kind {
	case JobEventDelta:
		if ev.Delta == "" {
			return llm.Response{}, false, nil
		}
		t.streamed.WriteString(ev.Delta)
		if t.onDelta != nil {
			return llm.Response{}, false, t.onDelta(ev.Delta)
		}
	case JobEventCompleted:
		var (
			text  string
			usage llm.Usage
		)
		if ev.Result != nil {
			text = ev.Result.Text
			usage = llm.Usage{
				InputTokens:  ev.Result.PromptTokens,
				OutputTokens: ev.Result.CompletionTokens,
			}
		}
		if text == "" {
			text = t.streamed.String()
		}
		if t.streamed.Len() == 0 && text != "" && t.onDelta != nil {
			if err := t.onDelta(text); err != nil {
				return llm.Response{}, true, err
			}
		}
		return llm.Response{
			Text:       text,
			StopReason: "stop",
			Usage:      usage,
		}, true, nil
	case JobEventFailed:
		msg := strings.TrimSpace(ev.Error)
		if msg == "" {
			msg = "worker job failed"
		}
		return llm.Response{}, true, jobFailure(msg)
	}

	return llm.Response{}, false, nil
}

// endedElsewhere looks the job up and gives the event that ended it, if one
// did: its worker went silent, or another process ended it and told only its own
// listeners. Not being able to look is no reason to give a turn up.
func (s *JobService) endedElsewhere(ctx context.Context, jobID string) *JobEvent {
	if err := s.expireJobs(ctx); err != nil {
		return nil
	}

	job, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return nil
	}

	switch job.Status {
	case JobStatusCompleted:
		return &JobEvent{Kind: JobEventCompleted, Result: job.Result}
	case JobStatusFailed:
		return &JobEvent{Kind: JobEventFailed, Error: job.Error}
	case JobStatusCancelled:
		return &JobEvent{Kind: JobEventFailed, Error: ErrJobCancelled.Error()}
	case JobStatusQueued:
		return s.failUnclaimed(ctx, job)
	}

	return nil
}

// failUnclaimed gives up on a job whose worker is gone: with no lease to run
// out, nothing else would. A busy worker keeps sending heartbeats.
func (s *JobService) failUnclaimed(ctx context.Context, job Job) *JobEvent {
	driver, err := s.store.GetDriver(ctx, job.DriverID)
	if err != nil {
		return nil
	}

	now := s.now().UTC()
	if driver.LastSeenAt != nil && now.Sub(*driver.LastSeenAt) <= WorkerOnlineWindow {
		return nil
	}

	if _, err := s.store.FailJob(ctx, job.ID, ErrWorkerOffline.Error(), now); err != nil {
		return nil
	}

	return &JobEvent{Kind: JobEventFailed, Error: ErrWorkerOffline.Error()}
}

func jobFailure(msg string) error {
	for _, known := range []error{ErrJobLeaseExpired, ErrWorkerOffline, ErrJobCancelled} {
		if msg == known.Error() {
			return fmt.Errorf("%w: %w", ErrJobFailed, known)
		}
	}

	return fmt.Errorf("%w: %s", ErrJobFailed, msg)
}

func (s *JobService) cancelJobDetached(jobID, reason string) {
	cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.store.CancelJob(cancelCtx, jobID, reason, s.now().UTC())
}

func (s *JobService) requireOwnedWorker(ctx context.Context, user auth.User, driverID string) (Driver, error) {
	driver, err := s.store.GetDriver(ctx, driverID)
	if err != nil {
		return Driver{}, err
	}
	if driver.OwnerID != user.ID {
		return Driver{}, ErrDriverForbidden
	}
	if !driver.Kind.IsWorker() {
		return Driver{}, fmt.Errorf("%w: driver %s is not a worker", ErrDriverInvalid, driverID)
	}
	return driver, nil
}

func (s *JobService) requireOwnedJob(ctx context.Context, user auth.User, jobID string) (Job, error) {
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return Job{}, err
	}
	driver, err := s.store.GetDriver(ctx, job.DriverID)
	if err != nil {
		if errors.Is(err, ErrDriverNotFound) {
			return Job{}, ErrJobNotFound
		}
		return Job{}, err
	}
	if driver.OwnerID != user.ID {
		return Job{}, ErrJobForbidden
	}
	return job, nil
}
