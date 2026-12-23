package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubAdapter struct {
	name       string
	driverKind string
	model      string
	runFn      func(ctx context.Context, job Job, env SandboxEnv, sink EventSink) (RunResult, error)
}

func (a *stubAdapter) Name() string       { return a.name }
func (a *stubAdapter) DriverKind() string { return a.driverKind }
func (a *stubAdapter) Model() string      { return a.model }
func (a *stubAdapter) Run(ctx context.Context, job Job, env SandboxEnv, sink EventSink) (RunResult, error) {
	return a.runFn(ctx, job, env, sink)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestRunnerEndToEnd(t *testing.T) {
	const wantToken = "arachne-test-token"
	const workerID = "drv-001"

	var (
		mu             sync.Mutex
		regReq         RegisterRequest
		heartbeats     int
		streamConnects int
		claimedIDs     []string
		events         []JobEventRequest
		completed      CompleteRequest
		completedID    string
	)

	jobCompletedCh := make(chan struct{}, 1)
	hbSeenCh := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/harness/workers/register":
			var req RegisterRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			regReq = req
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(RegisterResponse{
				Driver: DriverInfo{
					ID:     workerID,
					Name:   req.Name,
					Kind:   req.Kind,
					Status: "online",
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/api/harness/workers/"+workerID+"/heartbeat":
			var hb HeartbeatRequest
			if err := json.NewDecoder(r.Body).Decode(&hb); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			heartbeats++
			mu.Unlock()
			select {
			case hbSeenCh <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodGet && r.URL.Path == "/api/harness/workers/"+workerID+"/stream":
			mu.Lock()
			streamConnects++
			attempt := streamConnects
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)

			fmt.Fprint(w, "event: ready\ndata: {}\n\n")
			if flusher != nil {
				flusher.Flush()
			}

			// Drop the first stream connection immediately to verify SSE reconnect backoff.
			if attempt == 1 {
				return
			}

			fmt.Fprint(w, "event: ping\ndata: {}\n\n")

			conflictJob, _ := json.Marshal(Job{
				ID:       "job-conflict",
				DriverID: workerID,
				Kind:     "chat_turn",
				Payload:  JobPayload{Question: "already taken"},
			})
			fmt.Fprintf(w, "event: job\ndata: %s\n\n", conflictJob)

			goodJob, _ := json.Marshal(Job{
				ID:       "job-ok",
				DriverID: workerID,
				Kind:     "chat_turn",
				Payload: JobPayload{
					System:   "You are helpful.",
					Messages: []Message{{Role: "user", Content: "compute"}},
				},
			})
			fmt.Fprintf(w, "event: job\ndata: %s\n\n", goodJob)
			if flusher != nil {
				flusher.Flush()
			}

			<-r.Context().Done()

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/harness/jobs/") && strings.HasSuffix(r.URL.Path, "/claim"):
			jobID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/harness/jobs/"), "/claim")
			var req ClaimRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.WorkerID != workerID {
				http.Error(w, "wrong worker_id", http.StatusBadRequest)
				return
			}
			if jobID == "job-conflict" {
				w.WriteHeader(http.StatusConflict)
				return
			}
			mu.Lock()
			claimedIDs = append(claimedIDs, jobID)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && r.URL.Path == "/api/harness/jobs/job-ok/events":
			var ev JobEventRequest
			if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && r.URL.Path == "/api/harness/jobs/job-ok/complete":
			var req CompleteRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			completed = req
			completedID = "job-ok"
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			select {
			case jobCompletedCh <- struct{}{}:
			default:
			}

		default:
			http.Error(w, "unexpected route: "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter := &stubAdapter{
		name:       "cli",
		driverKind: DriverKindCLI,
		model:      "stub-model",
		runFn: func(ctx context.Context, job Job, env SandboxEnv, sink EventSink) (RunResult, error) {
			if env.WorkDir == "" || env.MCPConfigPath == "" {
				return RunResult{}, errors.New("sandbox not initialized")
			}
			sink.OnStage("running")
			// Emit many tiny chunks to verify delta batching.
			for _, tok := range []string{"A", "B", "C", "D", "E"} {
				sink.OnDelta(tok)
			}
			return RunResult{
				Text:             "ABCDE",
				Model:            "stub-model",
				PromptTokens:     10,
				CompletionTokens: 5,
			}, nil
		},
	}

	client := NewClient(srv.URL, wantToken)
	client.HTTPClient = srv.Client()
	client.StreamHTTP = &http.Client{Transport: srv.Client().Transport}

	runner, err := NewRunner(RunnerConfig{
		Name:              "test-worker",
		Adapter:           adapter,
		Client:            client,
		MaxConcurrency:    2,
		HeartbeatInterval: 40 * time.Millisecond,
		DeltaFlushEvery:   50 * time.Millisecond,
		DeltaFlushBytes:   256,
		ReconnectMinWait:  20 * time.Millisecond,
		ReconnectMaxWait:  100 * time.Millisecond,
		ShutdownTimeout:   2 * time.Second,
		Logger:            discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- runner.Run(ctx)
	}()

	select {
	case <-jobCompletedCh:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for job completion")
	}

	select {
	case <-hbSeenCh:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("timed out waiting for heartbeat")
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Runner.Run returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if regReq.Name != "test-worker" || regReq.Kind != DriverKindCLI || regReq.MaxConcurrency != 2 {
		t.Fatalf("unexpected register request: %+v", regReq)
	}
	if streamConnects < 2 {
		t.Fatalf("expected SSE reconnect (>=2 connects), got %d", streamConnects)
	}
	if heartbeats < 1 {
		t.Fatalf("expected at least 1 heartbeat, got %d", heartbeats)
	}
	if len(claimedIDs) != 1 || claimedIDs[0] != "job-ok" {
		t.Fatalf("expected only job-ok claimed (409 skipped), got %v", claimedIDs)
	}
	if completedID != "job-ok" || completed.Text != "ABCDE" || completed.Model != "stub-model" || completed.PromptTokens != 10 || completed.CompletionTokens != 5 {
		t.Fatalf("unexpected completion payload: id=%s req=%+v", completedID, completed)
	}

	var deltaText strings.Builder
	stageCount := 0
	deltaPosts := 0
	for _, ev := range events {
		if ev.Kind == "stage" && ev.Stage == "running" {
			stageCount++
		}
		if ev.Kind == "delta" {
			deltaPosts++
			deltaText.WriteString(ev.Delta)
		}
	}
	if stageCount != 1 {
		t.Fatalf("expected 1 running stage event, got %d (%+v)", stageCount, events)
	}
	if deltaText.String() != "ABCDE" {
		t.Fatalf("expected combined deltas 'ABCDE', got %q", deltaText.String())
	}
	if deltaPosts > 2 {
		t.Fatalf("expected tiny deltas to be batched into <=2 HTTP posts, got %d", deltaPosts)
	}
}

func TestRunnerFailAndConcurrencyAndGracefulShutdown(t *testing.T) {
	const workerID = "drv-conc"

	var (
		mu         sync.Mutex
		failedIDs  = map[string]string{}
		completedN atomic.Int32
	)
	allDoneCh := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/harness/workers/register":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(RegisterResponse{
				Driver: DriverInfo{ID: workerID, Name: "conc-worker", Kind: DriverKindExec, Status: "online"},
			})
		case r.URL.Path == "/api/harness/workers/"+workerID+"/heartbeat":
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/harness/workers/"+workerID+"/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, "event: ready\ndata: {}\n\n")
			for _, id := range []string{"j1", "j2", "j3", "j-fail"} {
				raw, _ := json.Marshal(Job{ID: id, DriverID: workerID, Kind: "chat_turn", Payload: JobPayload{Question: id}})
				fmt.Fprintf(w, "event: job\ndata: %s\n\n", raw)
			}
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/claim"):
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/events"):
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			if completedN.Add(1) == 3 {
				mu.Lock()
				hasFail := len(failedIDs) == 1
				mu.Unlock()
				if hasFail {
					select {
					case allDoneCh <- struct{}{}:
					default:
					}
				}
			}
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/fail"):
			jobID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/harness/jobs/"), "/fail")
			var req FailRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			failedIDs[jobID] = req.Error
			mu.Unlock()
			if completedN.Load() == 3 {
				select {
				case allDoneCh <- struct{}{}:
				default:
				}
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var currentActive atomic.Int32
	var peakActive atomic.Int32

	adapter := &stubAdapter{
		name:       "exec",
		driverKind: DriverKindExec,
		runFn: func(ctx context.Context, job Job, env SandboxEnv, sink EventSink) (RunResult, error) {
			cur := currentActive.Add(1)
			defer currentActive.Add(-1)
			for {
				prev := peakActive.Load()
				if cur <= prev || peakActive.CompareAndSwap(prev, cur) {
					break
				}
			}

			time.Sleep(60 * time.Millisecond)
			if job.ID == "j-fail" {
				return RunResult{}, errors.New("adapter boom")
			}
			return RunResult{Text: "ok-" + job.ID}, nil
		},
	}

	client := NewClient(srv.URL, "tok")
	client.HTTPClient = srv.Client()
	client.StreamHTTP = &http.Client{Transport: srv.Client().Transport}

	runner, err := NewRunner(RunnerConfig{
		Name:              "conc-worker",
		Adapter:           adapter,
		Client:            client,
		MaxConcurrency:    2,
		HeartbeatInterval: 100 * time.Millisecond,
		ShutdownTimeout:   3 * time.Second,
		Logger:            discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- runner.Run(ctx)
	}()

	select {
	case <-allDoneCh:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for concurrent jobs")
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Runner.Run: %v", err)
	}

	if peakActive.Load() > 2 {
		t.Fatalf("concurrency limit violated: peak active=%d, max=2", peakActive.Load())
	}
	if completedN.Load() != 3 {
		t.Fatalf("expected 3 completed jobs, got %d", completedN.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if failedIDs["j-fail"] != "adapter boom" {
		t.Fatalf("expected j-fail reported with 'adapter boom', got %+v", failedIDs)
	}
}

func TestRunnerGracefulShutdownWaitsForActiveJob(t *testing.T) {
	const workerID = "drv-grace"

	jobStarted := make(chan struct{})
	var completed atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/harness/workers/register":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(RegisterResponse{
				Driver: DriverInfo{ID: workerID, Name: "grace", Kind: DriverKindExec, Status: "online"},
			})
		case "/api/harness/workers/" + workerID + "/heartbeat":
			w.WriteHeader(http.StatusOK)
		case "/api/harness/workers/" + workerID + "/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			raw, _ := json.Marshal(Job{ID: "j-slow", DriverID: workerID, Kind: "chat_turn", Payload: JobPayload{Question: "wait"}})
			fmt.Fprintf(w, "event: ready\ndata: {}\n\nevent: job\ndata: %s\n\n", raw)
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		case "/api/harness/jobs/j-slow/claim", "/api/harness/jobs/j-slow/events":
			w.WriteHeader(http.StatusOK)
		case "/api/harness/jobs/j-slow/complete":
			completed.Store(true)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter := &stubAdapter{
		name:       "exec",
		driverKind: DriverKindExec,
		runFn: func(ctx context.Context, job Job, env SandboxEnv, sink EventSink) (RunResult, error) {
			close(jobStarted)
			time.Sleep(150 * time.Millisecond)
			return RunResult{Text: "finished cleanly"}, nil
		},
	}

	client := NewClient(srv.URL, "tok")
	client.HTTPClient = srv.Client()
	client.StreamHTTP = &http.Client{Transport: srv.Client().Transport}

	runner, err := NewRunner(RunnerConfig{
		Name:              "grace",
		Adapter:           adapter,
		Client:            client,
		MaxConcurrency:    1,
		HeartbeatInterval: 200 * time.Millisecond,
		ShutdownTimeout:   2 * time.Second,
		Logger:            discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- runner.Run(ctx)
	}()

	select {
	case <-jobStarted:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for job to start")
	}

	// Cancel while the job is in flight; graceful shutdown must wait for it to complete.
	cancel()

	if err := <-errCh; err != nil {
		t.Fatalf("Runner.Run: %v", err)
	}
	if !completed.Load() {
		t.Fatal("expected in-flight job to complete during graceful shutdown")
	}
}

func TestHeartbeatsNameTheJobsClaimed(t *testing.T) {
	beats := make(chan HeartbeatRequest, 256)
	release := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/register"):
			_ = json.NewEncoder(w).Encode(RegisterResponse{Driver: DriverInfo{ID: "drv"}})
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			var hb HeartbeatRequest
			_ = json.NewDecoder(r.Body).Decode(&hb)
			select {
			case beats <- hb:
			default:
			}
		case strings.HasSuffix(r.URL.Path, "/stream"):
			w.Header().Set("Content-Type", "text/event-stream")
			// The second waits for the first: not claimed, not to be named.
			fmt.Fprint(w, "event: job\ndata: {\"id\":\"taken\"}\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
			fmt.Fprint(w, "event: job\ndata: {\"id\":\"waiting\"}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	defer srv.Close()

	runner, err := NewRunner(RunnerConfig{
		Name: "w", Client: NewClient(srv.URL, "t"), HeartbeatInterval: 20 * time.Millisecond, Logger: discardLogger(),
		Adapter: &stubAdapter{name: "stub", driverKind: DriverKindExec, runFn: func(context.Context, Job, SandboxEnv, EventSink) (RunResult, error) {
			<-release
			return RunResult{}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()

	named, deadline := 0, time.After(10*time.Second)
	for named < 15 {
		select {
		case hb := <-beats:
			if len(hb.ActiveJobIDs) != hb.ActiveJobs {
				t.Fatalf("heartbeat %+v: number and names differ", hb)
			}
			if hb.ActiveJobs == 0 && named == 0 {
				continue
			}
			if strings.Join(hb.ActiveJobIDs, ",") != "taken" {
				t.Fatalf("active jobs %v, want the claimed one", hb.ActiveJobIDs)
			}
			named++
		case <-deadline:
			t.Fatal("the job was never named")
		}
	}

	cancel()
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}
