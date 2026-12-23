package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/harness"
	"web-crawler/internal/llm"
	"web-crawler/internal/worker"
)

type workerMultiUserAuth struct {
	tokens map[string]auth.User
}

func (a *workerMultiUserAuth) Login(context.Context, string, string, string, string) (auth.Session, error) {
	return auth.Session{}, auth.ErrInvalidCredentials
}

func (a *workerMultiUserAuth) Logout(context.Context, string) error { return nil }

func (a *workerMultiUserAuth) Authenticate(context.Context, string) (auth.User, time.Time, error) {
	return auth.User{}, time.Time{}, auth.ErrUnauthenticated
}

func (a *workerMultiUserAuth) AuthenticateToken(_ context.Context, token string) (auth.User, error) {
	u, ok := a.tokens[token]
	if !ok {
		return auth.User{}, auth.ErrUnauthenticated
	}
	return u, nil
}

func (a *workerMultiUserAuth) ChangePassword(context.Context, auth.User, string, string, string, string) (auth.Session, error) {
	return auth.Session{}, auth.ErrInvalidCredentials
}

type memHarnessStore struct {
	mu      sync.Mutex
	nextSeq int
	drivers map[string]harness.DriverRecord
	jobs    map[string]harness.Job
	order   []string
}

func newMemHarnessStore() *memHarnessStore {
	return &memHarnessStore{
		drivers: make(map[string]harness.DriverRecord),
		jobs:    make(map[string]harness.Job),
	}
}

func (m *memHarnessStore) nextUUID() string {
	m.nextSeq++
	return fmt.Sprintf("00000000-0000-7000-8000-%012d", 1000+m.nextSeq)
}

func cloneAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (m *memHarnessStore) List(_ context.Context, userID string) ([]harness.DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []harness.DriverRecord
	for _, rec := range m.drivers {
		if rec.Driver.OwnerID == userID || rec.Driver.Shared {
			rec.Driver.Capabilities = cloneAnyMap(rec.Driver.Capabilities)
			rec.Driver.Metadata = cloneAnyMap(rec.Driver.Metadata)
			out = append(out, rec)
		}
	}
	return out, nil
}

func (m *memHarnessStore) Get(_ context.Context, id string) (harness.DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.drivers[id]
	if !ok {
		return harness.DriverRecord{}, harness.ErrDriverNotFound
	}
	rec.Driver.Capabilities = cloneAnyMap(rec.Driver.Capabilities)
	rec.Driver.Metadata = cloneAnyMap(rec.Driver.Metadata)
	return rec, nil
}

func (m *memHarnessStore) GetDefault(_ context.Context, userID string) (harness.DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rec := range m.drivers {
		if rec.Driver.OwnerID == userID && rec.Driver.IsDefault {
			return rec, nil
		}
	}
	return harness.DriverRecord{}, harness.ErrDriverNotFound
}

func (m *memHarnessStore) Create(_ context.Context, d harness.Driver, sealedKey []byte) (harness.DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d.ID == "" {
		d.ID = m.nextUUID()
	}
	d.Capabilities = cloneAnyMap(d.Capabilities)
	d.Metadata = cloneAnyMap(d.Metadata)
	rec := harness.DriverRecord{Driver: d, SealedKey: sealedKey}
	m.drivers[d.ID] = rec
	return rec, nil
}

func (m *memHarnessStore) Update(_ context.Context, d harness.Driver, sealedKey []byte) (harness.DriverRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.drivers[d.ID]; !ok {
		return harness.DriverRecord{}, harness.ErrDriverNotFound
	}
	d.Capabilities = cloneAnyMap(d.Capabilities)
	d.Metadata = cloneAnyMap(d.Metadata)
	rec := harness.DriverRecord{Driver: d, SealedKey: sealedKey}
	m.drivers[d.ID] = rec
	return rec, nil
}

func (m *memHarnessStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.drivers[id]; !ok {
		return harness.ErrDriverNotFound
	}
	delete(m.drivers, id)
	return nil
}

func (m *memHarnessStore) SetDefault(_ context.Context, ownerID, driverID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.drivers[driverID]; !ok {
		return harness.ErrDriverNotFound
	}
	for id, rec := range m.drivers {
		if rec.Driver.OwnerID == ownerID {
			rec.Driver.IsDefault = id == driverID
			m.drivers[id] = rec
		}
	}
	return nil
}

func (m *memHarnessStore) TouchLastSeen(_ context.Context, id, status string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.drivers[id]
	if !ok {
		return harness.ErrDriverNotFound
	}
	ts := at
	rec.Driver.LastSeenAt = &ts
	if status != "" {
		rec.Driver.Status = status
	}
	m.drivers[id] = rec
	return nil
}

func (m *memHarnessStore) UpsertWorkerDriver(_ context.Context, d harness.Driver, seenAt time.Time) (harness.Driver, error) {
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
			rec.Driver.Capabilities = cloneAnyMap(d.Capabilities)
			rec.Driver.Metadata = cloneAnyMap(d.Metadata)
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
	d.Capabilities = cloneAnyMap(d.Capabilities)
	d.Metadata = cloneAnyMap(d.Metadata)
	m.drivers[d.ID] = harness.DriverRecord{Driver: d}
	return d, nil
}

func (m *memHarnessStore) GetDriver(_ context.Context, driverID string) (harness.Driver, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.drivers[driverID]
	if !ok {
		return harness.Driver{}, harness.ErrDriverNotFound
	}
	d := rec.Driver
	d.Capabilities = cloneAnyMap(d.Capabilities)
	d.Metadata = cloneAnyMap(d.Metadata)
	return d, nil
}

func (m *memHarnessStore) UpdateDriverHeartbeat(_ context.Context, driverID, status string, seenAt time.Time, metadata map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.drivers[driverID]
	if !ok {
		return harness.ErrDriverNotFound
	}
	ts := seenAt
	rec.Driver.LastSeenAt = &ts
	if status != "" {
		rec.Driver.Status = status
	}
	rec.Driver.Metadata = cloneAnyMap(metadata)
	rec.Driver.UpdatedAt = seenAt
	m.drivers[driverID] = rec
	return nil
}

func (m *memHarnessStore) CreateJob(_ context.Context, job harness.Job) (harness.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job.ID == "" {
		job.ID = m.nextUUID()
	}
	if job.Kind == "" {
		job.Kind = harness.JobKindChatTurn
	}
	if job.Status == "" {
		job.Status = harness.JobStatusQueued
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
	}
	m.jobs[job.ID] = job
	m.order = append(m.order, job.ID)
	return job, nil
}

func (m *memHarnessStore) GetJob(_ context.Context, jobID string) (harness.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return harness.Job{}, harness.ErrJobNotFound
	}
	return job, nil
}

func (m *memHarnessStore) ListQueuedJobsForDriver(_ context.Context, driverID, driverOwnerID string, driverShared bool) ([]harness.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []harness.Job
	for _, id := range m.order {
		job := m.jobs[id]
		if job.DriverID != driverID || job.Status != harness.JobStatusQueued {
			continue
		}
		if !driverShared && job.OwnerID != driverOwnerID {
			continue
		}
		out = append(out, job)
	}
	return out, nil
}

func (m *memHarnessStore) ClaimJob(_ context.Context, jobID, driverOwnerID, workerID string, startedAt, leaseUntil time.Time) (harness.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return harness.Job{}, harness.ErrJobNotFound
	}
	rec, ok := m.drivers[job.DriverID]
	if !ok {
		return harness.Job{}, harness.ErrJobNotFound
	}
	if rec.Driver.OwnerID != driverOwnerID {
		return harness.Job{}, harness.ErrJobForbidden
	}
	if job.Status != harness.JobStatusQueued {
		return harness.Job{}, harness.ErrJobAlreadyClaimed
	}
	if workerID == "" {
		workerID = job.DriverID
	}
	st := startedAt
	lu := leaseUntil
	job.Status = harness.JobStatusClaimed
	job.ClaimedBy = workerID
	job.StartedAt = &st
	job.LeaseUntil = &lu
	m.jobs[jobID] = job
	return job, nil
}

func (m *memHarnessStore) UpdateJobProgress(_ context.Context, jobID, stage string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return harness.ErrJobNotFound
	}
	job.ProgressStage = stage
	if job.Status == harness.JobStatusClaimed || job.Status == harness.JobStatusRunning {
		job.Status = harness.JobStatusRunning
	}
	m.jobs[jobID] = job
	return nil
}

func (m *memHarnessStore) RenewJobLease(_ context.Context, jobID string, leaseUntil time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job := m.jobs[jobID]; (job.Status == harness.JobStatusClaimed || job.Status == harness.JobStatusRunning) && leaseUntil.After(*job.LeaseUntil) {
		job.LeaseUntil = &leaseUntil
		m.jobs[jobID] = job
	}
	return nil
}

func (m *memHarnessStore) RenewDriverLeases(_ context.Context, driverID string, jobIDs []string, leaseUntil time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, job := range m.jobs {
		running := job.Status == harness.JobStatusClaimed || job.Status == harness.JobStatusRunning
		if running && job.DriverID == driverID && (len(jobIDs) == 0 || slices.Contains(jobIDs, id)) {
			job.LeaseUntil = &leaseUntil
			m.jobs[id] = job
		}
	}
	return nil
}

func (m *memHarnessStore) ExpireJobs(_ context.Context, now time.Time, errMsg string) ([]harness.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []harness.Job
	for id, job := range m.jobs {
		if (job.Status == harness.JobStatusClaimed || job.Status == harness.JobStatusRunning) && job.LeaseUntil.Before(now) {
			job.Status, job.Error, job.FinishedAt = harness.JobStatusFailed, errMsg, &now
			m.jobs[id] = job
			out = append(out, job)
		}
	}
	return out, nil
}

func (m *memHarnessStore) CompleteJob(_ context.Context, jobID string, res harness.JobResult, finishedAt time.Time) (harness.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return harness.Job{}, harness.ErrJobNotFound
	}
	if job.FinishedAt != nil {
		return harness.Job{}, finishedJobError(job)
	}
	ft := finishedAt
	resCopy := res
	job.Status = harness.JobStatusCompleted
	job.Result = &resCopy
	job.FinishedAt = &ft
	m.jobs[jobID] = job
	return job, nil
}

func (m *memHarnessStore) FailJob(_ context.Context, jobID, errMsg string, finishedAt time.Time) (harness.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return harness.Job{}, harness.ErrJobNotFound
	}
	if job.FinishedAt != nil {
		return harness.Job{}, finishedJobError(job)
	}
	ft := finishedAt
	job.Status = harness.JobStatusFailed
	job.Error = errMsg
	job.FinishedAt = &ft
	m.jobs[jobID] = job
	return job, nil
}

func (m *memHarnessStore) CancelJob(_ context.Context, jobID, errMsg string, finishedAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok {
		return harness.ErrJobNotFound
	}
	if job.Status == harness.JobStatusQueued || job.Status == harness.JobStatusClaimed || job.Status == harness.JobStatusRunning {
		ft := finishedAt
		job.Status = harness.JobStatusCancelled
		job.Error = errMsg
		job.FinishedAt = &ft
		m.jobs[jobID] = job
	}
	return nil
}

func (m *memHarnessStore) ListJobsByOwner(_ context.Context, ownerID string, limit int) ([]harness.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []harness.Job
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

func finishedJobError(job harness.Job) error {
	if job.Error == harness.ErrJobLeaseExpired.Error() {
		return harness.ErrJobLeaseExpired
	}
	return harness.ErrJobFinished
}

type mockWorkerAdapter struct {
	mu      sync.Mutex
	failErr error
	chunks  []string
}

func (a *mockWorkerAdapter) Name() string       { return "mock-acp" }
func (a *mockWorkerAdapter) DriverKind() string { return worker.DriverKindACP }
func (a *mockWorkerAdapter) Model() string      { return "mock-model-1" }

func (a *mockWorkerAdapter) Run(_ context.Context, job worker.Job, _ worker.SandboxEnv, sink worker.EventSink) (worker.RunResult, error) {
	a.mu.Lock()
	failErr := a.failErr
	chunks := append([]string(nil), a.chunks...)
	a.mu.Unlock()

	if failErr != nil {
		return worker.RunResult{}, failErr
	}

	sink.OnStage("analyzing")
	var out strings.Builder
	for _, chunk := range chunks {
		sink.OnDelta(chunk)
		out.WriteString(chunk)
	}
	return worker.RunResult{
		Text:             out.String(),
		Model:            a.Model(),
		PromptTokens:     21,
		CompletionTokens: 9,
	}, nil
}

// flushNotifyWriter signals once when the SSE handler flushes its initial ready frame.
type flushNotifyWriter struct {
	http.ResponseWriter
	onFlush func()
}

func (f *flushNotifyWriter) Flush() {
	if fl, ok := f.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
	if f.onFlush != nil {
		f.onFlush()
	}
}

func TestHarnessWorkersEndToEndAndMultiUserIsolation(t *testing.T) {
	userA := auth.User{ID: tid(10), Username: "alice"}
	userB := auth.User{ID: tid(20), Username: "bob"}
	tokenA := "tok-alice"
	tokenB := "tok-bob"

	store := newMemHarnessStore()
	driverSvc, err := harness.NewDriverService(store, nil, harness.DriverServiceConfig{})
	if err != nil {
		t.Fatal(err)
	}
	jobSvc := harness.NewJobService(store)
	router := harness.NewDriverRouter(driverSvc, nil).WithWorkerExecutor(jobSvc)

	authSvc := &workerMultiUserAuth{
		tokens: map[string]auth.User{
			tokenA: userA,
			tokenB: userB,
		},
	}

	apiHandler := newTestHandler(Services{
		Auth:           authSvc,
		HarnessDrivers: driverSvc,
		HarnessWorkers: jobSvc,
	}, Config{
		DefaultLimit:   10,
		MaxLimit:       50,
		RequestTimeout: 5 * time.Second,
		AnswerTimeout:  5 * time.Second,
	})

	streamReady := make(chan struct{})
	var readyOnce sync.Once
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stream") && r.Header.Get("Authorization") == "Bearer "+tokenA {
			w = &flushNotifyWriter{
				ResponseWriter: w,
				onFlush: func() {
					readyOnce.Do(func() { close(streamReady) })
				},
			}
		}
		apiHandler.ServeHTTP(w, r)
	})

	ts := httptest.NewServer(wrapped)
	defer ts.Close()

	adapter := &mockWorkerAdapter{chunks: []string{"Alpha ", "Beta ", "Gamma"}}
	workerClient := worker.NewClient(ts.URL, tokenA)
	runner, err := worker.NewRunner(worker.RunnerConfig{
		Name:              "Alice Laptop",
		Adapter:           adapter,
		Client:            workerClient,
		MaxConcurrency:    2,
		HeartbeatInterval: 200 * time.Millisecond,
		DeltaFlushEvery:   10 * time.Millisecond,
		DeltaFlushBytes:   4,
		ShutdownTimeout:   2 * time.Second,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	runnerCtx, cancelRunner := context.WithCancel(context.Background())
	runnerDone := make(chan error, 1)
	go func() {
		runnerDone <- runner.Run(runnerCtx)
	}()
	defer func() {
		cancelRunner()
		<-runnerDone
	}()

	// 1. Wait until the worker has registered AND opened the SSE stream (ready flushed).
	select {
	case <-streamReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for worker SSE stream ready")
	}

	// Verify the worker appears online via GET /api/harness/drivers.
	reqDrivers, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/harness/drivers", nil)
	reqDrivers.Header.Set("Authorization", "Bearer "+tokenA)
	respDrivers, err := http.DefaultClient.Do(reqDrivers)
	if err != nil {
		t.Fatalf("GET /api/harness/drivers: %v", err)
	}
	var listOut struct {
		Drivers []harness.Driver `json:"drivers"`
	}
	if err := json.NewDecoder(respDrivers.Body).Decode(&listOut); err != nil {
		t.Fatal(err)
	}
	respDrivers.Body.Close()
	if respDrivers.StatusCode != http.StatusOK || len(listOut.Drivers) != 1 {
		t.Fatalf("drivers response: status=%d count=%d", respDrivers.StatusCode, len(listOut.Drivers))
	}
	workerDriver := listOut.Drivers[0]
	if !workerDriver.Online || workerDriver.Name != "Alice Laptop" || workerDriver.Kind != harness.KindWorkerACP {
		t.Fatalf("unexpected registered worker driver: %+v", workerDriver)
	}

	// 2 & 3. Dispatch chat via DriverRouter.Stream -> worker claims, streams deltas, completes.
	callCtx, cancelCall := context.WithTimeout(
		harness.WithDriverID(auth.WithUser(context.Background(), userA), workerDriver.ID),
		5*time.Second,
	)
	defer cancelCall()

	var deltas []string
	resp, err := router.Stream(callCtx, llm.Request{
		System:   "Answer briefly.",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "List three letters"}},
	}, func(d string) error {
		deltas = append(deltas, d)
		return nil
	})
	if err != nil {
		t.Fatalf("DriverRouter.Stream: %v", err)
	}
	if resp.Text != "Alpha Beta Gamma" {
		t.Fatalf("resp.Text = %q, want %q", resp.Text, "Alpha Beta Gamma")
	}
	if strings.Join(deltas, "") != "Alpha Beta Gamma" || len(deltas) == 0 {
		t.Fatalf("expected live streamed deltas totaling %q, got %#v", "Alpha Beta Gamma", deltas)
	}
	if resp.Usage.InputTokens != 21 || resp.Usage.OutputTokens != 9 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}

	// Verify GET /api/harness/jobs shows the completed job for User A and not for User B.
	jobsA := fetchJobs(t, ts.URL, tokenA)
	if len(jobsA) != 1 || jobsA[0].Status != harness.JobStatusCompleted || jobsA[0].ProgressStage != "analyzing" {
		t.Fatalf("unexpected jobs for userA: %+v", jobsA)
	}
	jobA := jobsA[0]

	jobsB := fetchJobs(t, ts.URL, tokenB)
	if len(jobsB) != 0 {
		t.Fatalf("expected 0 jobs for userB, got %d", len(jobsB))
	}

	// 4. Multi-user isolation: User B cannot heartbeat, stream, claim, push events, complete, or fail User A's worker/job.
	// Create a queued job for User A to test claim isolation directly too.
	queuedJob, err := store.CreateJob(context.Background(), harness.Job{
		OwnerID:  userA.ID,
		DriverID: workerDriver.ID,
		Kind:     harness.JobKindChatTurn,
		Status:   harness.JobStatusQueued,
	})
	if err != nil {
		t.Fatal(err)
	}

	isolationCases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"heartbeat", http.MethodPost, "/api/harness/workers/" + workerDriver.ID + "/heartbeat", `{"status":"online","active_jobs":0}`},
		{"stream", http.MethodGet, "/api/harness/workers/" + workerDriver.ID + "/stream", ""},
		{"claim", http.MethodPost, "/api/harness/jobs/" + queuedJob.ID + "/claim", `{"worker_id":"` + workerDriver.ID + `"}`},
		{"events", http.MethodPost, "/api/harness/jobs/" + queuedJob.ID + "/events", `{"kind":"stage","stage":"hijack"}`},
		{"complete", http.MethodPost, "/api/harness/jobs/" + queuedJob.ID + "/complete", `{"text":"hijacked"}`},
		{"fail", http.MethodPost, "/api/harness/jobs/" + queuedJob.ID + "/fail", `{"error":"hijacked"}`},
		{"complete_done", http.MethodPost, "/api/harness/jobs/" + jobA.ID + "/complete", `{"text":"overwrite"}`},
	}

	for _, tc := range isolationCases {
		status := doAuthed(t, ts.URL, tokenB, tc.method, tc.path, tc.body)
		if status != http.StatusForbidden && status != http.StatusNotFound {
			t.Errorf("userB %s: status=%d, want 403 or 404", tc.name, status)
		}
	}

	// User A claiming queuedJob succeeds once, then second claim returns 409 Conflict.
	if status := doAuthed(t, ts.URL, tokenA, http.MethodPost, "/api/harness/jobs/"+queuedJob.ID+"/claim", `{"worker_id":"`+workerDriver.ID+`"}`); status != http.StatusOK {
		t.Fatalf("first claim by userA: status=%d, want 200", status)
	}
	if status := doAuthed(t, ts.URL, tokenA, http.MethodPost, "/api/harness/jobs/"+queuedJob.ID+"/claim", `{"worker_id":"`+workerDriver.ID+`"}`); status != http.StatusConflict {
		t.Fatalf("second claim by userA: status=%d, want 409", status)
	}

	// Adapter failure propagates cleanly through the real runner.
	adapter.mu.Lock()
	adapter.failErr = errors.New("tool execution denied")
	adapter.mu.Unlock()

	failCtx, cancelFail := context.WithTimeout(
		harness.WithDriverID(auth.WithUser(context.Background(), userA), workerDriver.ID),
		5*time.Second,
	)
	defer cancelFail()

	_, err = router.Stream(failCtx, llm.Request{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "trigger failure"}},
	}, nil)
	if !errors.Is(err, harness.ErrJobFailed) || !strings.Contains(err.Error(), "tool execution denied") {
		t.Fatalf("expected ErrJobFailed containing adapter error, got %v", err)
	}
}

func TestHarnessWorkersValidationAndNilService(t *testing.T) {
	handler := newTestHandler(Services{HarnessWorkers: nil}, testConfig())

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/harness/workers/register", `{"name":"W","kind":"worker_acp"}`},
		{http.MethodPost, "/api/harness/workers/" + tid(1) + "/heartbeat", `{"status":"online"}`},
		{http.MethodGet, "/api/harness/workers/" + tid(1) + "/stream", ""},
		{http.MethodPost, "/api/harness/jobs/" + tid(1) + "/claim", `{"worker_id":"w"}`},
		{http.MethodPost, "/api/harness/jobs/" + tid(1) + "/events", `{"kind":"stage","stage":"x"}`},
		{http.MethodPost, "/api/harness/jobs/" + tid(1) + "/complete", `{"text":"ok"}`},
		{http.MethodPost, "/api/harness/jobs/" + tid(1) + "/fail", `{"error":"boom"}`},
		{http.MethodGet, "/api/harness/jobs", ""},
	} {
		rec := do(handler, signedIn(httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("nil service %s %s: status=%d, want 503", tc.method, tc.path, rec.Code)
		}
	}

	store := newMemHarnessStore()
	jobSvc := harness.NewJobService(store)
	liveHandler := newTestHandler(Services{HarnessWorkers: jobSvc}, testConfig())

	// Malformed UUIDs return 404.
	for _, path := range []string{
		"/api/harness/workers/bad-id/heartbeat",
		"/api/harness/workers/bad-id/stream",
		"/api/harness/jobs/bad-id/claim",
		"/api/harness/jobs/bad-id/events",
		"/api/harness/jobs/bad-id/complete",
		"/api/harness/jobs/bad-id/fail",
	} {
		method := http.MethodPost
		if strings.HasSuffix(path, "/stream") {
			method = http.MethodGet
		}
		rec := do(liveHandler, signedIn(httptest.NewRequest(method, path, strings.NewReader(`{}`))))
		if rec.Code != http.StatusNotFound {
			t.Errorf("bad uuid %s %s: status=%d, want 404", method, path, rec.Code)
		}
	}

	// Bad limit on GET /api/harness/jobs returns 400.
	for _, bad := range []string{"0", "101", "abc"} {
		rec := do(liveHandler, signedIn(httptest.NewRequest(http.MethodGet, "/api/harness/jobs?limit="+bad, nil)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("bad limit %s: status=%d, want 400", bad, rec.Code)
		}
	}

	// Worker restart keeps same driver_id through HTTP register endpoint.
	regBody := `{"name":"CLI Box","kind":"worker_cli","model":"cli-v1","max_concurrency":2}`
	rec1 := do(liveHandler, signedIn(httptest.NewRequest(http.MethodPost, "/api/harness/workers/register", strings.NewReader(regBody))))
	rec2 := do(liveHandler, signedIn(httptest.NewRequest(http.MethodPost, "/api/harness/workers/register", strings.NewReader(regBody))))
	if rec1.Code != http.StatusOK || rec2.Code != http.StatusOK {
		t.Fatalf("register codes: %d, %d", rec1.Code, rec2.Code)
	}
	var out1, out2 worker.RegisterResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &out1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &out2); err != nil {
		t.Fatal(err)
	}
	if out1.Driver.ID == "" || out1.Driver.ID != out2.Driver.ID {
		t.Fatalf("expected stable driver ID across restarts: %+v vs %+v", out1, out2)
	}
}

func fetchJobs(t *testing.T, baseURL, token string) []harness.Job {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/harness/jobs?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET /api/harness/jobs: status=%d body=%s", resp.StatusCode, raw)
	}
	var out struct {
		Jobs []harness.Job `json:"jobs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Jobs
}

func doAuthed(t *testing.T, baseURL, token, method, path, body string) int {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, baseURL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestHarnessWorkerLeaseOverHTTP(t *testing.T) {
	user := auth.User{ID: tid(10), Username: "alice"}
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	store := newMemHarnessStore()
	svc := harness.NewJobService(store, harness.WithJobClock(func() time.Time { return now }), harness.WithJobLeaseDuration(time.Minute))
	ts := httptest.NewServer(newTestHandler(Services{
		Auth:           &workerMultiUserAuth{tokens: map[string]auth.User{"tok": user}},
		HarnessWorkers: svc,
	}, testConfig()))
	defer ts.Close()

	drv, err := svc.RegisterWorker(context.Background(), user, harness.WorkerRegisterRequest{Name: "W", Kind: harness.KindWorkerCLI})
	if err != nil {
		t.Fatal(err)
	}
	job, err := store.CreateJob(context.Background(), harness.Job{OwnerID: user.ID, DriverID: drv.ID})
	if err != nil {
		t.Fatal(err)
	}

	jobPath := "/api/harness/jobs/" + job.ID
	post := func(path, body string, want int) {
		t.Helper()
		if got := doAuthed(t, ts.URL, "tok", http.MethodPost, path, body); got != want {
			t.Errorf("POST %s: status %d, want %d", path, got, want)
		}
	}
	lease := func() time.Duration {
		t.Helper()
		got, err := store.GetJob(context.Background(), job.ID)
		if err != nil || got.LeaseUntil == nil {
			t.Fatalf("job %+v, %v", got, err)
		}
		return got.LeaseUntil.Sub(now)
	}

	post(jobPath+"/claim", `{"worker_id":"w"}`, http.StatusOK)

	now = now.Add(45 * time.Second)
	post(jobPath+"/events", `{"kind":"delta","delta":"x"}`, http.StatusOK)
	if lease() != time.Minute {
		t.Errorf("lease ends in %s after an event, want a whole one", lease())
	}

	now = now.Add(45 * time.Second)
	post("/api/harness/workers/"+drv.ID+"/heartbeat", `{"active_jobs":1,"active_job_ids":["`+job.ID+`"]}`, http.StatusOK)
	if lease() != time.Minute {
		t.Errorf("lease ends in %s after a heartbeat, want a whole one", lease())
	}

	now = now.Add(2 * time.Minute)
	jobs := fetchJobs(t, ts.URL, "tok")
	if len(jobs) != 1 || jobs[0].Status != harness.JobStatusFailed || jobs[0].Error != "worker lease expired" {
		t.Fatalf("jobs = %+v, want the silent worker's job failed", jobs)
	}

	post(jobPath+"/events", `{"kind":"delta","delta":"late"}`, http.StatusConflict)
	post(jobPath+"/complete", `{"text":"late"}`, http.StatusConflict)
	post(jobPath+"/fail", `{"error":"late"}`, http.StatusConflict)
}

type slowAdapter struct {
	mockWorkerAdapter
	took time.Duration
}

func (a *slowAdapter) Run(context.Context, worker.Job, worker.SandboxEnv, worker.EventSink) (worker.RunResult, error) {
	time.Sleep(a.took)
	return worker.RunResult{Text: "done"}, nil
}

// Both processes say nothing for several leases, and only one of them has the
// job claimed last.
func TestTwoWorkersUnderOneNameKeepTheirJobs(t *testing.T) {
	const lease = 800 * time.Millisecond

	user := auth.User{ID: tid(10), Username: "alice"}
	store := newMemHarnessStore()
	svc := harness.NewJobService(store, harness.WithJobLeaseDuration(lease))
	ts := httptest.NewServer(newTestHandler(Services{
		Auth:           &workerMultiUserAuth{tokens: map[string]auth.User{"tok": user}},
		HarnessWorkers: svc,
	}, testConfig()))
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
	}()

	for range 2 {
		runner, err := worker.NewRunner(worker.RunnerConfig{
			Name: "local-acp", Adapter: &slowAdapter{took: 3 * lease}, Client: worker.NewClient(ts.URL, "tok"),
			HeartbeatInterval: lease / 8, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		workers.Go(func() { _ = runner.Run(ctx) })
	}

	drv, err := svc.RegisterWorker(ctx, user, harness.WorkerRegisterRequest{Name: "local-acp", Kind: harness.KindWorkerACP})
	if err != nil {
		t.Fatal(err)
	}

	turnCtx, cancelTurns := context.WithTimeout(ctx, 20*time.Second)
	defer cancelTurns()

	var turns sync.WaitGroup
	for i := range 2 {
		turns.Go(func() {
			time.Sleep(time.Duration(i) * lease / 4)
			if resp, err := svc.ExecuteChat(turnCtx, user.ID, drv, llm.Request{}, nil); err != nil || resp.Text != "done" {
				t.Errorf("turn %d: %+v, %v", i, resp, err)
			}
		})
	}
	turns.Wait()
}
