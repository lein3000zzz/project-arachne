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

func (m *memJobStore) CompleteJob(_ context.Context, jobID string, res JobResult, finishedAt time.Time) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return Job{}, ErrJobNotFound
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
