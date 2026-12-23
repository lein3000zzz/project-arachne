package harness

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/llm"
)

type memJobStore struct {
	mu      sync.Mutex
	nextSeq int
	drivers map[string]DriverRecord
	jobs    map[string]Job
	order   []string
}

func newMemJobStore() *memJobStore {
	return &memJobStore{
		drivers: make(map[string]DriverRecord),
		jobs:    make(map[string]Job),
	}
}

func (m *memJobStore) nextUUID() string {
	m.nextSeq++
	return fmt.Sprintf("00000000-0000-7000-8000-%012d", m.nextSeq)
}

// DriverStore methods so memJobStore can back both DriverService and JobService in tests.
func (m *memJobStore) List(_ context.Context, userID string) ([]DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []DriverRecord
	for _, rec := range m.drivers {
		if rec.Driver.OwnerID == userID || rec.Driver.Shared {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (m *memJobStore) Get(_ context.Context, id string) (DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.drivers[id]
	if !ok {
		return DriverRecord{}, ErrDriverNotFound
	}
	rec.Driver.Capabilities = cloneMap(rec.Driver.Capabilities)
	rec.Driver.Metadata = cloneMap(rec.Driver.Metadata)
	return rec, nil
}

func (m *memJobStore) GetDefault(_ context.Context, userID string) (DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rec := range m.drivers {
		if rec.Driver.OwnerID == userID && rec.Driver.IsDefault {
			return rec, nil
		}
	}
	for _, rec := range m.drivers {
		if rec.Driver.Shared && rec.Driver.IsDefault {
			return rec, nil
		}
	}
	return DriverRecord{}, ErrDriverNotFound
}

func (m *memJobStore) Create(_ context.Context, d Driver, sealedKey []byte) (DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d.ID == "" {
		d.ID = m.nextUUID()
	}
	now := time.Now().UTC()
	d.CreatedAt = now
	d.UpdatedAt = now
	d.Capabilities = cloneMap(d.Capabilities)
	d.Metadata = cloneMap(d.Metadata)
	rec := DriverRecord{Driver: d, SealedKey: sealedKey}
	m.drivers[d.ID] = rec
	return rec, nil
}

func (m *memJobStore) Update(_ context.Context, d Driver, sealedKey []byte) (DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.drivers[d.ID]; !ok {
		return DriverRecord{}, ErrDriverNotFound
	}
	d.UpdatedAt = time.Now().UTC()
	d.Capabilities = cloneMap(d.Capabilities)
	d.Metadata = cloneMap(d.Metadata)
	rec := DriverRecord{Driver: d, SealedKey: sealedKey}
	m.drivers[d.ID] = rec
	return rec, nil
}

func (m *memJobStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.drivers[id]; !ok {
		return ErrDriverNotFound
	}
	delete(m.drivers, id)
	return nil
}

func (m *memJobStore) SetDefault(_ context.Context, ownerID, driverID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.drivers[driverID]; !ok {
		return ErrDriverNotFound
	}
	for id, rec := range m.drivers {
		if rec.Driver.OwnerID == ownerID {
			rec.Driver.IsDefault = id == driverID
			m.drivers[id] = rec
		}
	}
	return nil
}

func (m *memJobStore) TouchLastSeen(_ context.Context, id, status string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.drivers[id]
	if !ok {
		return ErrDriverNotFound
	}
	ts := at
	rec.Driver.LastSeenAt = &ts
	if status != "" {
		rec.Driver.Status = status
	}
	m.drivers[id] = rec
	return nil
}

// JobStore methods.
func (m *memJobStore) UpsertWorkerDriver(_ context.Context, d Driver, seenAt time.Time) (Driver, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ts := seenAt
	for id, rec := range m.drivers {
		if rec.Driver.OwnerID == d.OwnerID && rec.Driver.Name == d.Name && rec.Driver.Kind == d.Kind {
			rec.Driver.Provider = d.Provider
			rec.Driver.Model = d.Model
			rec.Driver.MaxConcurrency = d.MaxConcurrency
			rec.Driver.Status = "online"
			rec.Driver.LastSeenAt = &ts
			rec.Driver.Capabilities = cloneMap(d.Capabilities)
			rec.Driver.Metadata = cloneMap(d.Metadata)
			rec.Driver.UpdatedAt = seenAt
			m.drivers[id] = rec
			return rec.Driver, nil
		}
	}

	d.ID = m.nextUUID()
	d.Status = "online"
	d.LastSeenAt = &ts
	d.CreatedAt = seenAt
	d.UpdatedAt = seenAt
	d.Capabilities = cloneMap(d.Capabilities)
	d.Metadata = cloneMap(d.Metadata)
	m.drivers[d.ID] = DriverRecord{Driver: d}
	return d, nil
}

func (m *memJobStore) GetDriver(_ context.Context, driverID string) (Driver, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.drivers[driverID]
	if !ok {
		return Driver{}, ErrDriverNotFound
	}
	d := rec.Driver
	d.Capabilities = cloneMap(d.Capabilities)
	d.Metadata = cloneMap(d.Metadata)
	return d, nil
}

func (m *memJobStore) UpdateDriverHeartbeat(_ context.Context, driverID, status string, seenAt time.Time, metadata map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.drivers[driverID]
	if !ok {
		return ErrDriverNotFound
	}
	ts := seenAt
	rec.Driver.LastSeenAt = &ts
	if status != "" {
		rec.Driver.Status = status
	}
	rec.Driver.Metadata = cloneMap(metadata)
	rec.Driver.UpdatedAt = seenAt
	m.drivers[driverID] = rec
	return nil
}

func (m *memJobStore) CreateJob(_ context.Context, job Job) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job.ID == "" {
		job.ID = m.nextUUID()
	}
	if job.Kind == "" {
		job.Kind = JobKindChatTurn
	}
	if job.Status == "" {
		job.Status = JobStatusQueued
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
	}
	m.jobs[job.ID] = job
	m.order = append(m.order, job.ID)
	return job, nil
}

func (m *memJobStore) GetJob(_ context.Context, jobID string) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return Job{}, ErrJobNotFound
	}
	return job, nil
}

func (m *memJobStore) ListQueuedJobsForDriver(_ context.Context, driverID, driverOwnerID string, driverShared bool) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Job
	for _, id := range m.order {
		job := m.jobs[id]
		if job.DriverID != driverID || job.Status != JobStatusQueued {
			continue
		}
		if !driverShared && job.OwnerID != driverOwnerID {
			continue
		}
		out = append(out, job)
	}
	return out, nil
}

func (m *memJobStore) ClaimJob(_ context.Context, jobID, driverOwnerID, workerID string, startedAt, leaseUntil time.Time) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return Job{}, ErrJobNotFound
	}
	rec, ok := m.drivers[job.DriverID]
	if !ok {
		return Job{}, ErrJobNotFound
	}
	if rec.Driver.OwnerID != driverOwnerID {
		return Job{}, ErrJobForbidden
	}
	if job.Status != JobStatusQueued {
		return Job{}, ErrJobAlreadyClaimed
	}
	if workerID == "" {
		workerID = job.DriverID
	}
	st := startedAt
	lu := leaseUntil
	job.Status = JobStatusClaimed
	job.ClaimedBy = workerID
	job.StartedAt = &st
	job.LeaseUntil = &lu
	m.jobs[jobID] = job
	return job, nil
}

func (m *memJobStore) UpdateJobProgress(_ context.Context, jobID, stage string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return ErrJobNotFound
	}
	job.ProgressStage = stage
	if job.Status == JobStatusClaimed || job.Status == JobStatusRunning {
		job.Status = JobStatusRunning
	}
	m.jobs[jobID] = job
	return nil
}

func (m *memJobStore) RenewJobLease(_ context.Context, jobID string, leaseUntil time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job := m.jobs[jobID]; (job.Status == JobStatusClaimed || job.Status == JobStatusRunning) && leaseUntil.After(*job.LeaseUntil) {
		job.LeaseUntil = &leaseUntil
		m.jobs[jobID] = job
	}
	return nil
}

func (m *memJobStore) RenewDriverLeases(_ context.Context, driverID string, jobIDs []string, leaseUntil time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, job := range m.jobs {
		running := job.Status == JobStatusClaimed || job.Status == JobStatusRunning
		if running && job.DriverID == driverID && (len(jobIDs) == 0 || slices.Contains(jobIDs, id)) {
			job.LeaseUntil = &leaseUntil
			m.jobs[id] = job
		}
	}
	return nil
}

func (m *memJobStore) ExpireJobs(_ context.Context, now time.Time, errMsg string) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Job
	for id, job := range m.jobs {
		if (job.Status == JobStatusClaimed || job.Status == JobStatusRunning) && job.LeaseUntil.Before(now) {
			job.Status, job.Error, job.FinishedAt = JobStatusFailed, errMsg, &now
			m.jobs[id] = job
			out = append(out, job)
		}
	}
	return out, nil
}

func (m *memJobStore) CompleteJob(_ context.Context, jobID string, res JobResult, finishedAt time.Time) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return Job{}, ErrJobNotFound
	}
	if job.FinishedAt != nil {
		return Job{}, job.finishedError()
	}
	ft := finishedAt
	resCopy := res
	job.Status = JobStatusCompleted
	job.Result = &resCopy
	job.FinishedAt = &ft
	m.jobs[jobID] = job
	return job, nil
}

func (m *memJobStore) FailJob(_ context.Context, jobID, errMsg string, finishedAt time.Time) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return Job{}, ErrJobNotFound
	}
	if job.FinishedAt != nil {
		return Job{}, job.finishedError()
	}
	ft := finishedAt
	job.Status = JobStatusFailed
	job.Error = errMsg
	job.FinishedAt = &ft
	m.jobs[jobID] = job
	return job, nil
}

func (m *memJobStore) CancelJob(_ context.Context, jobID, errMsg string, finishedAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return ErrJobNotFound
	}
	if job.Status == JobStatusQueued || job.Status == JobStatusClaimed || job.Status == JobStatusRunning {
		ft := finishedAt
		job.Status = JobStatusCancelled
		job.Error = errMsg
		job.FinishedAt = &ft
		m.jobs[jobID] = job
	}
	return nil
}

func (m *memJobStore) ListJobsByOwner(_ context.Context, ownerID string, limit int) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Job
	for i := len(m.order) - 1; i >= 0; i-- {
		job := m.jobs[m.order[i]]
		if job.OwnerID != ownerID {
			continue
		}
		out = append(out, job)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

var (
	_ DriverStore = (*memJobStore)(nil)
	_ JobStore    = (*memJobStore)(nil)
)

func TestJobServiceRegisterUpsertAndHeartbeat(t *testing.T) {
	store := newMemJobStore()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	svc := NewJobService(store, WithJobClock(func() time.Time { return now }))

	userA := auth.User{ID: "00000000-0000-7000-8000-000000000001", Username: "alice"}
	userB := auth.User{ID: "00000000-0000-7000-8000-000000000002", Username: "bob"}

	// Reject non-worker kinds.
	if _, err := svc.RegisterWorker(context.Background(), userA, WorkerRegisterRequest{
		Name: "OpenAI",
		Kind: KindHTTPOpenAI,
	}); !errors.Is(err, ErrDriverInvalid) {
		t.Fatalf("expected ErrDriverInvalid for http kind, got %v", err)
	}

	first, err := svc.RegisterWorker(context.Background(), userA, WorkerRegisterRequest{
		Name:           "Workstation",
		Kind:           KindWorkerACP,
		Model:          "sonnet",
		MaxConcurrency: 2,
		Metadata:       map[string]any{"host": "box-1"},
	})
	if err != nil {
		t.Fatalf("register first: %v", err)
	}
	if !first.Online || first.Status != "online" || first.OwnerID != userA.ID {
		t.Fatalf("unexpected first driver: %+v", first)
	}

	// Re-registering with the same owner + name + kind preserves driver_id.
	now = now.Add(30 * time.Second)
	second, err := svc.RegisterWorker(context.Background(), userA, WorkerRegisterRequest{
		Name:           "Workstation",
		Kind:           KindWorkerACP,
		Model:          "opus",
		MaxConcurrency: 4,
		Metadata:       map[string]any{"host": "box-1", "version": "2"},
	})
	if err != nil {
		t.Fatalf("register second: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("expected same driver ID %s on restart, got %s", first.ID, second.ID)
	}
	if second.Model != "opus" || second.MaxConcurrency != 4 {
		t.Fatalf("expected updated model/concurrency, got %+v", second)
	}

	// User B registering the same name gets a separate driver.
	other, err := svc.RegisterWorker(context.Background(), userB, WorkerRegisterRequest{
		Name: "Workstation",
		Kind: KindWorkerACP,
	})
	if err != nil {
		t.Fatalf("register userB: %v", err)
	}
	if other.ID == first.ID {
		t.Fatalf("expected distinct driver ID for userB")
	}

	// Heartbeat merges metadata and records active_jobs.
	now = now.Add(20 * time.Second)
	if err := svc.Heartbeat(context.Background(), userA, first.ID, WorkerHeartbeatRequest{
		Status:     "online",
		ActiveJobs: 3,
		Metadata:   map[string]any{"load": 0.4},
	}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	updated, err := store.GetDriver(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Metadata["active_jobs"] != 3 || updated.Metadata["host"] != "box-1" || updated.Metadata["load"] != 0.4 {
		t.Fatalf("unexpected merged metadata: %#v", updated.Metadata)
	}
	if updated.LastSeenAt == nil || !updated.LastSeenAt.Equal(now) {
		t.Fatalf("expected last_seen_at %v, got %v", now, updated.LastSeenAt)
	}

	// User B cannot heartbeat User A's worker.
	if err := svc.Heartbeat(context.Background(), userB, first.ID, WorkerHeartbeatRequest{Status: "online"}); !errors.Is(err, ErrDriverForbidden) {
		t.Fatalf("expected ErrDriverForbidden for userB heartbeat, got %v", err)
	}
}

func TestJobServiceClaimAtomicityAndIsolation(t *testing.T) {
	store := newMemJobStore()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	svc := NewJobService(store, WithJobClock(func() time.Time { return now }))

	userA := auth.User{ID: "00000000-0000-7000-8000-000000000001"}
	userB := auth.User{ID: "00000000-0000-7000-8000-000000000002"}

	drv, err := svc.RegisterWorker(context.Background(), userA, WorkerRegisterRequest{
		Name: "Worker A",
		Kind: KindWorkerCLI,
	})
	if err != nil {
		t.Fatal(err)
	}

	job, err := store.CreateJob(context.Background(), Job{
		OwnerID:  userA.ID,
		DriverID: drv.ID,
		Kind:     JobKindChatTurn,
		Status:   JobStatusQueued,
	})
	if err != nil {
		t.Fatal(err)
	}

	// User B cannot claim User A's job.
	if _, err := svc.ClaimJob(context.Background(), userB, job.ID, drv.ID); !errors.Is(err, ErrJobForbidden) {
		t.Fatalf("expected ErrJobForbidden, got %v", err)
	}

	// Concurrent claims from User A: exactly one wins, the rest get ErrJobAlreadyClaimed.
	const contenders = 8
	var wins atomic.Int32
	var conflicts atomic.Int32
	var wg sync.WaitGroup
	for i := range contenders {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			claimed, err := svc.ClaimJob(context.Background(), userA, job.ID, fmt.Sprintf("worker-%d", idx))
			if err == nil {
				wins.Add(1)
				if claimed.LeaseUntil == nil || !claimed.LeaseUntil.Equal(now.Add(defaultJobLeaseDuration)) {
					t.Errorf("unexpected lease_until: %v", claimed.LeaseUntil)
				}
			} else if errors.Is(err, ErrJobAlreadyClaimed) {
				conflicts.Add(1)
			} else {
				t.Errorf("unexpected claim error: %v", err)
			}
		}(i)
	}
	wg.Wait()

	if wins.Load() != 1 || conflicts.Load() != contenders-1 {
		t.Fatalf("wins=%d conflicts=%d, want 1 and %d", wins.Load(), conflicts.Load(), contenders-1)
	}
}

func TestJobServiceExecuteChatAndDriverRouterFallback(t *testing.T) {
	store := newMemJobStore()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	driverSvc, err := NewDriverService(store, nil, DriverServiceConfig{Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	jobSvc := NewJobService(store, WithJobClock(clock))

	userA := auth.User{ID: "00000000-0000-7000-8000-000000000001"}
	drv, err := jobSvc.RegisterWorker(context.Background(), userA, WorkerRegisterRequest{
		Name:  "ACP Worker",
		Kind:  KindWorkerACP,
		Model: "worker-model",
	})
	if err != nil {
		t.Fatal(err)
	}

	fallback := &stubLLMClient{model: "server-model", reply: "from fallback"}
	router := NewDriverRouter(driverSvc, fallback).WithWorkerExecutor(jobSvc)

	// Connect worker stream before dispatching a job.
	streamCtx, cancelStream := context.WithCancel(context.Background())
	defer cancelStream()

	jobsCh, stopStream, err := jobSvc.StreamWorkerJobs(streamCtx, userA, drv.ID)
	if err != nil {
		t.Fatalf("stream worker jobs: %v", err)
	}
	defer stopStream()

	// Simulated worker goroutine claims, reports stage + deltas, and completes.
	go func() {
		job, ok := <-jobsCh
		if !ok {
			return
		}
		if _, err := jobSvc.ClaimJob(context.Background(), userA, job.ID, drv.ID); err != nil {
			t.Errorf("claim: %v", err)
			return
		}
		if err := jobSvc.PushEvent(context.Background(), userA, job.ID, JobEvent{Kind: JobEventStage, Stage: "thinking"}); err != nil {
			t.Errorf("push stage: %v", err)
			return
		}
		for _, chunk := range []string{"Hello ", "from ", "worker!"} {
			if err := jobSvc.PushEvent(context.Background(), userA, job.ID, JobEvent{Kind: JobEventDelta, Delta: chunk}); err != nil {
				t.Errorf("push delta: %v", err)
				return
			}
		}
		if _, err := jobSvc.CompleteJob(context.Background(), userA, job.ID, JobResult{
			Text:             "Hello from worker!",
			Model:            "worker-model",
			PromptTokens:     12,
			CompletionTokens: 5,
		}); err != nil {
			t.Errorf("complete: %v", err)
		}
	}()

	reqCtx := WithDriverID(auth.WithUser(context.Background(), userA), drv.ID)
	var deltas []string
	temp := 0.2
	resp, err := router.Stream(reqCtx, llm.Request{
		System:      "Be concise.",
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: "Say hi"}},
		MaxTokens:   64,
		Temperature: &temp,
	}, func(d string) error {
		deltas = append(deltas, d)
		return nil
	})
	if err != nil {
		t.Fatalf("router.Stream: %v", err)
	}

	if resp.Text != "Hello from worker!" {
		t.Fatalf("resp.Text = %q, want %q", resp.Text, "Hello from worker!")
	}
	if resp.Usage.InputTokens != 12 || resp.Usage.OutputTokens != 5 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}
	if !slices.Equal(deltas, []string{"Hello ", "from ", "worker!"}) {
		t.Fatalf("unexpected deltas: %#v", deltas)
	}

	// Verify stored job recorded stage and completion.
	jobs, err := jobSvc.ListJobs(context.Background(), userA.ID, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("list jobs: len=%d err=%v", len(jobs), err)
	}
	if jobs[0].Status != JobStatusCompleted || jobs[0].ProgressStage != "thinking" {
		t.Fatalf("unexpected job state: %+v", jobs[0])
	}

	// Advance clock past WorkerOnlineWindow: explicit selection fails with ErrWorkerOffline,
	// while default worker falls back cleanly to server model.
	if err := store.SetDefault(context.Background(), userA.ID, drv.ID); err != nil {
		t.Fatal(err)
	}
	now = now.Add(WorkerOnlineWindow + 5*time.Second)

	if _, err := router.Stream(reqCtx, llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}, nil); !errors.Is(err, ErrWorkerOffline) {
		t.Fatalf("expected ErrWorkerOffline for explicit offline worker, got %v", err)
	}

	defaultCtx := auth.WithUser(context.Background(), userA)
	fbResp, err := router.Stream(defaultCtx, llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("expected fallback for offline default worker, got err: %v", err)
	}
	if fbResp.Text != "from fallback" {
		t.Fatalf("fallback text = %q, want %q", fbResp.Text, "from fallback")
	}
}

func TestJobServiceQueuedBeforeConnectAndCancellation(t *testing.T) {
	store := newMemJobStore()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	svc := NewJobService(store, WithJobClock(func() time.Time { return now }))

	userA := auth.User{ID: "00000000-0000-7000-8000-000000000001"}
	drv, err := svc.RegisterWorker(context.Background(), userA, WorkerRegisterRequest{
		Name: "Exec Worker",
		Kind: KindWorkerExec,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Enqueue a job before the worker connects to the stream.
	preQueued, err := store.CreateJob(context.Background(), Job{
		OwnerID:  userA.ID,
		DriverID: drv.ID,
		Kind:     JobKindChatTurn,
		Status:   JobStatusQueued,
		Payload:  JobPayload{Question: "pre-queued"},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch, stop, err := svc.StreamWorkerJobs(ctx, userA, drv.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	select {
	case got := <-ch:
		if got.ID != preQueued.ID {
			t.Fatalf("got pre-queued job %s, want %s", got.ID, preQueued.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for pre-queued job")
	}

	// Context cancellation cancels the job cleanly in storage.
	execCtx, cancelExec := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := svc.ExecuteChat(execCtx, userA.ID, drv, llm.Request{
			Messages: []llm.Message{{Role: llm.RoleUser, Content: "wait forever"}},
		}, nil)
		errCh <- err
	}()

	var liveJob Job
	select {
	case liveJob = <-ch:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for live job")
	}

	cancelExec()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	stored, err := store.GetJob(context.Background(), liveJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != JobStatusCancelled {
		t.Fatalf("expected job status cancelled, got %q", stored.Status)
	}
}

func TestJobServiceFailureAndNonStreamingDeltaDelivery(t *testing.T) {
	store := newMemJobStore()
	svc := NewJobService(store)
	userA := auth.User{ID: "00000000-0000-7000-8000-000000000001"}

	drv, err := svc.RegisterWorker(context.Background(), userA, WorkerRegisterRequest{
		Name: "Batch Worker",
		Kind: KindWorkerExec,
	})
	if err != nil {
		t.Fatal(err)
	}

	ch, stop, err := svc.StreamWorkerJobs(context.Background(), userA, drv.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	// Non-streaming completion still forwards final text to onDelta once.
	go func() {
		job := <-ch
		_, _ = svc.ClaimJob(context.Background(), userA, job.ID, drv.ID)
		_, _ = svc.CompleteJob(context.Background(), userA, job.ID, JobResult{Text: "batch output"})
	}()

	var gotDelta string
	resp, err := svc.ExecuteChat(context.Background(), userA.ID, drv, llm.Request{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "run"}},
	}, func(d string) error {
		gotDelta += d
		return nil
	})
	if err != nil {
		t.Fatalf("ExecuteChat batch: %v", err)
	}
	if resp.Text != "batch output" || gotDelta != "batch output" {
		t.Fatalf("resp=%q gotDelta=%q", resp.Text, gotDelta)
	}

	// Failure event propagates ErrJobFailed.
	go func() {
		job := <-ch
		_, _ = svc.ClaimJob(context.Background(), userA, job.ID, drv.ID)
		_, _ = svc.FailJob(context.Background(), userA, job.ID, "adapter crashed")
	}()

	_, err = svc.ExecuteChat(context.Background(), userA.ID, drv, llm.Request{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "fail"}},
	}, nil)
	if !errors.Is(err, ErrJobFailed) || !strings.Contains(err.Error(), "adapter crashed") {
		t.Fatalf("expected ErrJobFailed with message, got %v", err)
	}
}

func TestJobBrokerTerminalDeliveryUnderBackpressure(t *testing.T) {
	b := NewJobBroker()
	ch, unsub := b.SubscribeJob("job-1")
	defer unsub()

	// Saturate buffer with deltas, then publish terminal completion.
	for range jobSubBufferSize + 20 {
		b.PublishJobEvent("job-1", JobEvent{Kind: JobEventDelta, Delta: "x"})
	}
	b.PublishJobEvent("job-1", JobEvent{Kind: JobEventCompleted, Result: &JobResult{Text: "done"}})

	sawCompleted := false
	for range jobSubBufferSize {
		select {
		case ev := <-ch:
			if ev.Kind == JobEventCompleted && ev.Result != nil && ev.Result.Text == "done" {
				sawCompleted = true
			}
		default:
		}
	}
	if !sawCompleted {
		t.Fatal("expected terminal completed event to be delivered even when buffer was full")
	}

	// Ensure unsubscribing twice is safe.
	unsub()
	unsub()
}

type stubLLMClient struct {
	model string
	reply string
}

func (s *stubLLMClient) Stream(_ context.Context, _ llm.Request, onDelta func(string) error) (llm.Response, error) {
	if onDelta != nil && s.reply != "" {
		if err := onDelta(s.reply); err != nil {
			return llm.Response{}, err
		}
	}
	return llm.Response{Text: s.reply}, nil
}

func (s *stubLLMClient) Model() string { return s.model }

type leaseHarness struct {
	t     *testing.T
	store *memJobStore
	svc   *JobService
	user  auth.User
	drv   Driver
	now   time.Time
}

func newLeaseHarness(t *testing.T) *leaseHarness {
	t.Helper()

	h := &leaseHarness{t: t, store: newMemJobStore(), user: auth.User{ID: "00000000-0000-7000-8000-000000000001"}, now: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)}
	h.svc = NewJobService(h.store, WithJobClock(func() time.Time { return h.now }), WithJobLeaseDuration(time.Minute))

	var err error
	if h.drv, err = h.svc.RegisterWorker(context.Background(), h.user, WorkerRegisterRequest{Name: "W", Kind: KindWorkerCLI, MaxConcurrency: 4}); err != nil {
		t.Fatal(err)
	}

	return h
}

func (h *leaseHarness) claimed() string {
	h.t.Helper()

	job, err := h.store.CreateJob(context.Background(), Job{OwnerID: h.user.ID, DriverID: h.drv.ID})
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.svc.ClaimJob(context.Background(), h.user, job.ID, "w"); err != nil {
		h.t.Fatal(err)
	}

	return job.ID
}

func (h *leaseHarness) job(id string) Job {
	h.t.Helper()

	job, err := h.store.GetJob(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}

	return job
}

func (h *leaseHarness) wantLease(what, id string, left time.Duration) {
	h.t.Helper()

	if got := h.job(id).LeaseUntil.Sub(h.now); got != left {
		h.t.Errorf("%s: lease ends in %s, want %s", what, got, left)
	}
}

func (h *leaseHarness) heartbeat(active ...string) {
	h.t.Helper()

	if err := h.svc.Heartbeat(context.Background(), h.user, h.drv.ID, WorkerHeartbeatRequest{ActiveJobs: len(active), ActiveJobIDs: active}); err != nil {
		h.t.Fatal(err)
	}
}

func TestJobEventsRenewTheLease(t *testing.T) {
	h := newLeaseHarness(t)
	ctx := context.Background()
	id := h.claimed()

	for _, ev := range []JobEvent{{Kind: JobEventStage, Stage: "reading"}, {Kind: JobEventDelta, Delta: "x"}} {
		h.now = h.now.Add(40 * time.Second)
		if err := h.svc.PushEvent(ctx, h.user, id, ev); err != nil {
			t.Fatal(err)
		}
		h.wantLease(ev.Kind, id, time.Minute)
	}

	// One write per delta would be many a second for nothing.
	h.now = h.now.Add(time.Second)
	if err := h.svc.PushEvent(ctx, h.user, id, JobEvent{Kind: JobEventDelta, Delta: "y"}); err != nil {
		t.Fatal(err)
	}
	h.wantLease("a delta right after", id, 59*time.Second)
}

func TestHeartbeatsRenewOnlyTheJobsTheWorkerRuns(t *testing.T) {
	h := newLeaseHarness(t)

	// The worker crashed with this one, came back and took another.
	lost := h.claimed()
	h.now = h.now.Add(20 * time.Second)
	h.heartbeat()
	h.wantLease("no active jobs", lost, 40*time.Second)

	current := h.claimed()
	h.now = h.now.Add(30 * time.Second)
	h.heartbeat(current)
	h.wantLease("the running job", current, time.Minute)
	h.wantLease("the lost job", lost, 10*time.Second)

	h.now = h.now.Add(30 * time.Second)
	h.heartbeat(current)

	if job := h.job(lost); job.Status != JobStatusFailed || job.Error != "worker lease expired" || job.FinishedAt == nil {
		t.Errorf("lost job = %+v, want it failed by its lease", job)
	}
	if job := h.job(current); job.Status != JobStatusClaimed {
		t.Errorf("running job = %+v, want it untouched", job)
	}
}

func TestAnExpiredJobTakesNoLateResults(t *testing.T) {
	h := newLeaseHarness(t)
	ctx := context.Background()
	id := h.claimed()

	h.now = h.now.Add(2 * time.Minute)
	if jobs, err := h.svc.ListJobs(ctx, h.user.ID, 10); err != nil || len(jobs) != 1 || jobs[0].Error != "worker lease expired" {
		t.Fatalf("jobs = %+v, %v: listing jobs expires the stale ones first", jobs, err)
	}

	if err := h.svc.PushEvent(ctx, h.user, id, JobEvent{Kind: JobEventDelta, Delta: "late"}); !errors.Is(err, ErrJobLeaseExpired) {
		t.Errorf("late event: %v", err)
	}
	if _, err := h.svc.CompleteJob(ctx, h.user, id, JobResult{Text: "late"}); !errors.Is(err, ErrJobLeaseExpired) {
		t.Errorf("late result: %v", err)
	}
	if _, err := h.svc.FailJob(ctx, h.user, id, "late"); !errors.Is(err, ErrJobLeaseExpired) {
		t.Errorf("late failure: %v", err)
	}
	if job := h.job(id); job.Status != JobStatusFailed || job.Result != nil {
		t.Errorf("job = %+v: the turn was told it failed", job)
	}

	done := h.claimed()
	if _, err := h.svc.CompleteJob(ctx, h.user, done, JobResult{Text: "first"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.CompleteJob(ctx, h.user, done, JobResult{Text: "second"}); !errors.Is(err, ErrJobFinished) {
		t.Errorf("second result: %v", err)
	}
}

// chatWith runs a turn whose worker does what work says once it has the job.
func chatWith(t *testing.T, lease time.Duration, work func(svc *JobService, store *memJobStore, user auth.User, drv Driver, job Job)) (llm.Response, error) {
	t.Helper()

	store := newMemJobStore()
	svc := NewJobService(store, WithJobLeaseDuration(lease))
	user := auth.User{ID: "00000000-0000-7000-8000-000000000001"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	drv, err := svc.RegisterWorker(ctx, user, WorkerRegisterRequest{Name: "W", Kind: KindWorkerExec})
	if err != nil {
		t.Fatal(err)
	}
	jobs, stop, err := svc.StreamWorkerJobs(ctx, user, drv.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	worked := make(chan struct{})
	go func() {
		defer close(worked)
		job := <-jobs
		if _, err := svc.ClaimJob(ctx, user, job.ID, drv.ID); err != nil {
			t.Errorf("claim: %v", err)
			return
		}
		work(svc, store, user, drv, job)
	}()

	resp, err := svc.ExecuteChat(ctx, user.ID, drv, llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}, nil)
	<-worked

	return resp, err
}

func TestATurnEndsWhenItsWorkerDies(t *testing.T) {
	started := time.Now()
	_, err := chatWith(t, 100*time.Millisecond, func(*JobService, *memJobStore, auth.User, Driver, Job) {})

	if !errors.Is(err, ErrJobFailed) || !errors.Is(err, ErrJobLeaseExpired) || !strings.Contains(err.Error(), "worker lease expired") {
		t.Errorf("err = %v, want the lease named", err)
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Errorf("the turn hung for %s", waited)
	}
}

func TestATurnSeesAFailureRecordedByAnotherProcess(t *testing.T) {
	_, err := chatWith(t, time.Second, func(_ *JobService, store *memJobStore, _ auth.User, _ Driver, job Job) {
		_, _ = store.FailJob(context.Background(), job.ID, "swept elsewhere", time.Now())
	})

	if !errors.Is(err, ErrJobFailed) || !strings.Contains(err.Error(), "swept elsewhere") {
		t.Errorf("err = %v", err)
	}
}

func TestASilentWorkerWithHeartbeatsOutlastsItsLease(t *testing.T) {
	const lease = 500 * time.Millisecond

	resp, err := chatWith(t, lease, func(svc *JobService, _ *memJobStore, user auth.User, drv Driver, job Job) {
		for range 15 {
			time.Sleep(lease / 5)
			if err := svc.Heartbeat(context.Background(), user, drv.ID, WorkerHeartbeatRequest{ActiveJobs: 1}); err != nil {
				t.Errorf("heartbeat: %v", err)
			}
		}
		if _, err := svc.CompleteJob(context.Background(), user, job.ID, JobResult{Text: "thought it over"}); err != nil {
			t.Errorf("complete: %v", err)
		}
	})

	if err != nil || resp.Text != "thought it over" {
		t.Errorf("resp = %+v, %v", resp, err)
	}
}

// Two processes under one name share a driver, as the connect kit's fixed names
// make likely, and a result may fail to arrive: the job claimed last is not
// always the one being run.
func TestAHeartbeatForAnOlderJobRenewsThatOne(t *testing.T) {
	h := newLeaseHarness(t)

	older, newer := h.claimed(), h.claimed()
	h.now = h.now.Add(50 * time.Second)
	h.heartbeat(older)
	h.wantLease("the job named", older, time.Minute)
	h.wantLease("the job not named", newer, 10*time.Second)
}

func TestAWorkerSendingOnlyANumberKeepsAllItsJobs(t *testing.T) {
	h := newLeaseHarness(t)

	older, newer := h.claimed(), h.claimed()
	h.now = h.now.Add(50 * time.Second)
	if err := h.svc.Heartbeat(context.Background(), h.user, h.drv.ID, WorkerHeartbeatRequest{ActiveJobs: 1}); err != nil {
		t.Fatal(err)
	}
	h.wantLease("the older job", older, time.Minute)
	h.wantLease("the newer job", newer, time.Minute)
}

func TestATurnTakesAnAnswerRecordedByAnotherProcess(t *testing.T) {
	resp, err := chatWith(t, 500*time.Millisecond, func(svc *JobService, store *memJobStore, user auth.User, _ Driver, job Job) {
		if err := svc.PushEvent(context.Background(), user, job.ID, JobEvent{Kind: JobEventDelta, Delta: "from "}); err != nil {
			t.Errorf("push: %v", err)
		}
		// Its events go to its own listeners alone.
		if _, err := NewJobService(store).CompleteJob(context.Background(), user, job.ID, JobResult{Text: "from afar", CompletionTokens: 2}); err != nil {
			t.Errorf("complete: %v", err)
		}
	})

	if err != nil || resp.Text != "from afar" || resp.Usage.OutputTokens != 2 {
		t.Errorf("resp = %+v, %v", resp, err)
	}
}

func TestATurnSeesItsJobCancelledByAnotherProcess(t *testing.T) {
	_, err := chatWith(t, 500*time.Millisecond, func(_ *JobService, store *memJobStore, _ auth.User, _ Driver, job Job) {
		_ = store.CancelJob(context.Background(), job.ID, "stopped", time.Now())
	})

	if !errors.Is(err, ErrJobCancelled) {
		t.Errorf("err = %v, want ErrJobCancelled", err)
	}
}

func TestATurnNoLivingWorkerTakesIsGivenUp(t *testing.T) {
	store := newMemJobStore()
	var ahead atomic.Int64
	svc := NewJobService(store, WithJobLeaseDuration(100*time.Millisecond), WithJobClock(func() time.Time {
		return time.Now().Add(time.Duration(ahead.Load()))
	}))
	user := auth.User{ID: "00000000-0000-7000-8000-000000000001"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	drv, err := svc.RegisterWorker(ctx, user, WorkerRegisterRequest{Name: "W", Kind: KindWorkerExec})
	if err != nil {
		t.Fatal(err)
	}

	ended := make(chan error, 1)
	go func() {
		_, err := svc.ExecuteChat(ctx, user.ID, drv, llm.Request{}, nil)
		ended <- err
	}()

	// Heard from lately, it may just be busy.
	select {
	case err := <-ended:
		t.Fatalf("given up on a worker still online: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	ahead.Store(int64(WorkerOnlineWindow + time.Second))
	if err := <-ended; !errors.Is(err, ErrJobFailed) || !errors.Is(err, ErrWorkerOffline) {
		t.Errorf("err = %v, want the worker reported offline", err)
	}

	if jobs, _ := svc.ListJobs(ctx, user.ID, 1); len(jobs) != 1 || jobs[0].Status != JobStatusFailed {
		t.Errorf("jobs = %+v: a worker coming back must not run it", jobs)
	}
}
