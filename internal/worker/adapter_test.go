package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type recordingSink struct {
	mu     sync.Mutex
	stages []string
	deltas []string
}

func (s *recordingSink) OnStage(stage string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stages = append(s.stages, stage)
}

func (s *recordingSink) OnDelta(delta string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deltas = append(s.deltas, delta)
}

func (s *recordingSink) joinedDeltas() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.deltas, "")
}

func (s *recordingSink) snapshotStages() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.stages))
	copy(out, s.stages)
	return out
}

func TestFormatPrompt(t *testing.T) {
	got := FormatPrompt(JobPayload{
		Messages: []Message{{Role: "user", Content: "single question"}},
	})
	if got != "single question" {
		t.Fatalf("unexpected single-turn prompt: %q", got)
	}

	got = FormatPrompt(JobPayload{
		System: "Be concise.",
		Messages: []Message{
			{Role: "user", Content: "Hi"},
			{Role: "assistant", Content: "Hello"},
			{Role: "user", Content: "Summarize"},
		},
	})
	want := "System:\nBe concise.\n\nUser:\nHi\n\nAssistant:\nHello\n\nUser:\nSummarize"
	if got != want {
		t.Fatalf("multi-turn prompt mismatch:\ngot:  %q\nwant: %q", got, want)
	}

	got = FormatPrompt(JobPayload{
		System:   "Sys",
		Question: "Fallback question",
	})
	want = "System:\nSys\n\nUser:\nFallback question"
	if got != want {
		t.Fatalf("question fallback mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestSandboxEnvLifecycle(t *testing.T) {
	env, err := NewSandboxEnv("https://arachne.example.com/", "", "tok-secret")
	if err != nil {
		t.Fatalf("NewSandboxEnv: %v", err)
	}

	if env.WorkDir == "" {
		t.Fatal("expected non-empty WorkDir")
	}
	if env.MCPURL != "https://arachne.example.com/mcp?profile=harness" {
		t.Fatalf("unexpected MCPURL: %q", env.MCPURL)
	}
	if env.MCPConfigPath == "" {
		t.Fatal("expected MCPConfigPath to be created")
	}

	entries, err := os.ReadDir(env.WorkDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "mcp.json" {
		t.Fatalf("expected isolated dir with only mcp.json, got %d entries", len(entries))
	}

	raw, err := os.ReadFile(env.MCPConfigPath)
	if err != nil {
		t.Fatalf("read mcp.json: %v", err)
	}
	var cfg mcpConfigFile
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal mcp.json: %v", err)
	}
	if len(cfg.MCPServers) != 1 {
		t.Fatalf("expected 1 mcp server, got %d", len(cfg.MCPServers))
	}
	srv := cfg.MCPServers["arachne"]
	if srv.URL != "https://arachne.example.com/mcp?profile=harness" {
		t.Fatalf("unexpected mcp url: %q", srv.URL)
	}
	if srv.Headers["Authorization"] != "Bearer tok-secret" {
		t.Fatalf("unexpected auth header: %q", srv.Headers["Authorization"])
	}

	if err := env.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(env.WorkDir); !os.IsNotExist(err) {
		t.Fatalf("expected WorkDir to be removed, stat err=%v", err)
	}
}

func TestCLIAdapterPlainAndSandbox(t *testing.T) {
	t.Setenv("GO_WANT_WORKER_HELPER", "1")

	env, err := NewSandboxEnv("https://arachne.local", "", "secret-tok")
	if err != nil {
		t.Fatalf("NewSandboxEnv: %v", err)
	}

	adapter := &CLIAdapter{
		Command:       os.Args[0],
		Args:          []string{"-test.run=TestHelperProcess", "--", "cli-plain"},
		MCPConfigFlag: "--mcp-config",
		ModelName:     "local-cli-model",
	}

	sink := &recordingSink{}
	res, err := adapter.Run(context.Background(), Job{
		ID: "job-cli-1",
		Payload: JobPayload{
			Messages: []Message{{Role: "user", Content: "check sandbox"}},
		},
	}, env, sink)
	if err != nil {
		t.Fatalf("CLIAdapter.Run: %v", err)
	}

	expectedWorkDir, _ := filepath.EvalSymlinks(env.WorkDir)
	if expectedWorkDir == "" {
		expectedWorkDir = filepath.Clean(env.WorkDir)
	}

	if !strings.Contains(res.Text, "cwd="+expectedWorkDir) && !strings.Contains(res.Text, "cwd="+filepath.Clean(env.WorkDir)) {
		t.Fatalf("expected subprocess cwd inside sandbox dir %q, got output %q", env.WorkDir, res.Text)
	}
	if !strings.Contains(res.Text, "mcp=https://arachne.local/mcp?profile=harness") {
		t.Fatalf("expected mcp url in output, got %q", res.Text)
	}
	if !strings.Contains(res.Text, "prompt=check sandbox") {
		t.Fatalf("expected prompt in output, got %q", res.Text)
	}
	if sink.joinedDeltas() != res.Text {
		t.Fatalf("streamed deltas %q != final text %q", sink.joinedDeltas(), res.Text)
	}
	if res.Model != "local-cli-model" {
		t.Fatalf("expected model local-cli-model, got %q", res.Model)
	}

	if err := env.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(env.MCPConfigPath); !os.IsNotExist(err) {
		t.Fatalf("expected mcp config removed after cleanup")
	}
}

func TestCLIAdapterStreamJSON(t *testing.T) {
	t.Setenv("GO_WANT_WORKER_HELPER", "1")

	env, err := NewSandboxEnv("", "", "")
	if err != nil {
		t.Fatalf("NewSandboxEnv: %v", err)
	}
	defer env.Cleanup()

	adapter := &CLIAdapter{
		Command:    os.Args[0],
		Args:       []string{"-test.run=TestHelperProcess", "--", "cli-stream-json"},
		StreamJSON: true,
	}

	sink := &recordingSink{}
	res, err := adapter.Run(context.Background(), Job{
		ID:      "job-cli-json",
		Payload: JobPayload{Question: "say hi"},
	}, env, sink)
	if err != nil {
		t.Fatalf("CLIAdapter stream-json failed: %v", err)
	}

	if res.Text != "Hello, world!" {
		t.Fatalf("expected 'Hello, world!', got %q", res.Text)
	}
	if sink.joinedDeltas() != "Hello, world!" {
		t.Fatalf("expected streamed deltas 'Hello, world!' without duplicate result text, got %q", sink.joinedDeltas())
	}
	if res.Model != "cli-test-model" {
		t.Fatalf("expected model cli-test-model, got %q", res.Model)
	}
	if res.PromptTokens != 15 || res.CompletionTokens != 7 {
		t.Fatalf("unexpected token counts: prompt=%d completion=%d", res.PromptTokens, res.CompletionTokens)
	}
	stages := sink.snapshotStages()
	if len(stages) < 2 || stages[0] != "running" || stages[1] != "analyzing" {
		t.Fatalf("unexpected stages: %v", stages)
	}
}

func TestCLIAdapterFailureIncludesStderr(t *testing.T) {
	t.Setenv("GO_WANT_WORKER_HELPER", "1")

	env, err := NewSandboxEnv("", "", "")
	if err != nil {
		t.Fatalf("NewSandboxEnv: %v", err)
	}
	defer env.Cleanup()

	adapter := &CLIAdapter{
		Command: os.Args[0],
		Args:    []string{"-test.run=TestHelperProcess", "--", "cli-fail"},
	}

	_, err = adapter.Run(context.Background(), Job{ID: "job-fail"}, env, nil)
	if err == nil {
		t.Fatal("expected error from failing cli helper")
	}
	if !strings.Contains(err.Error(), "simulated cli failure") {
		t.Fatalf("expected stderr in error message, got %v", err)
	}
}

func TestACPAdapterJSONRPC(t *testing.T) {
	t.Setenv("GO_WANT_WORKER_HELPER", "1")

	env, err := NewSandboxEnv("https://arachne.test", "", "acp-tok")
	if err != nil {
		t.Fatalf("NewSandboxEnv: %v", err)
	}
	defer env.Cleanup()

	adapter := &ACPAdapter{
		Command: os.Args[0],
		Args:    []string{"-test.run=TestHelperProcess", "--", "acp-server"},
	}

	sink := &recordingSink{}
	res, err := adapter.Run(context.Background(), Job{
		ID:      "job-acp-1",
		Payload: JobPayload{Messages: []Message{{Role: "user", Content: "ping acp"}}},
	}, env, sink)
	if err != nil {
		t.Fatalf("ACPAdapter.Run: %v", err)
	}

	if adapter.DriverKind() != DriverKindACP {
		t.Fatalf("expected driver kind %q, got %q", DriverKindACP, adapter.DriverKind())
	}
	if res.Text != "ACP: ping acp" {
		t.Fatalf("expected 'ACP: ping acp', got %q", res.Text)
	}
	if sink.joinedDeltas() != "ACP: ping acp" {
		t.Fatalf("unexpected streamed deltas: %q", sink.joinedDeltas())
	}
	if res.Model != "acp-mock-v1" {
		t.Fatalf("expected model acp-mock-v1, got %q", res.Model)
	}
	if res.PromptTokens != 12 || res.CompletionTokens != 34 {
		t.Fatalf("unexpected token usage: prompt=%d completion=%d", res.PromptTokens, res.CompletionTokens)
	}

	stages := sink.snapshotStages()
	foundPlanning := false
	for _, st := range stages {
		if st == "planning" {
			foundPlanning = true
		}
	}
	if !foundPlanning {
		t.Fatalf("expected 'planning' stage from session/update, got %v", stages)
	}
}

func TestACPAdapterError(t *testing.T) {
	t.Setenv("GO_WANT_WORKER_HELPER", "1")

	env, err := NewSandboxEnv("https://arachne.test", "", "acp-tok")
	if err != nil {
		t.Fatalf("NewSandboxEnv: %v", err)
	}
	defer env.Cleanup()

	adapter := &ACPAdapter{
		Command: os.Args[0],
		Args:    []string{"-test.run=TestHelperProcess", "--", "acp-error"},
	}

	_, err = adapter.Run(context.Background(), Job{
		ID:      "job-acp-err",
		Payload: JobPayload{Question: "trigger error"},
	}, env, nil)
	if err == nil || !strings.Contains(err.Error(), "prompt rejected") {
		t.Fatalf("expected jsonrpc error containing 'prompt rejected', got %v", err)
	}
}

func TestOpenAIAdapterSSE(t *testing.T) {
	var receivedAuth string
	var receivedReq openAIChatRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		receivedAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&receivedReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		chunks := []string{
			`{"model":"llama-local","choices":[{"delta":{"content":"Part 1 "}}]}`,
			`{"model":"llama-local","choices":[{"delta":{"content":"Part 2"}}]}`,
			`{"model":"llama-local","choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":21,"completion_tokens":9}}`,
		}
		for _, c := range chunks {
			fmt.Fprintf(w, "data: %s\n\n", c)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	adapter := &OpenAIAdapter{
		Endpoint:   srv.URL + "/v1",
		APIKey:     "local-key",
		ModelName:  "llama-local",
		HTTPClient: srv.Client(),
	}

	sink := &recordingSink{}
	res, err := adapter.Run(context.Background(), Job{
		ID: "job-oai-1",
		Payload: JobPayload{
			System:      "System note",
			Messages:    []Message{{Role: "user", Content: "Hello GPU"}},
			MaxTokens:   128,
			Temperature: 0.3,
		},
	}, SandboxEnv{}, sink)
	if err != nil {
		t.Fatalf("OpenAIAdapter.Run: %v", err)
	}

	if receivedAuth != "Bearer local-key" {
		t.Fatalf("unexpected auth header: %q", receivedAuth)
	}
	if !receivedReq.Stream || receivedReq.Model != "llama-local" || len(receivedReq.Messages) != 2 {
		t.Fatalf("unexpected openai request: %+v", receivedReq)
	}
	if res.Text != "Part 1 Part 2" {
		t.Fatalf("expected 'Part 1 Part 2', got %q", res.Text)
	}
	if sink.joinedDeltas() != "Part 1 Part 2" {
		t.Fatalf("unexpected streamed deltas: %q", sink.joinedDeltas())
	}
	if res.PromptTokens != 21 || res.CompletionTokens != 9 {
		t.Fatalf("unexpected token usage: %+v", res)
	}
}

func TestExecAdapterStdinJSON(t *testing.T) {
	t.Setenv("GO_WANT_WORKER_HELPER", "1")

	env, err := NewSandboxEnv("https://arachne.test", "", "exec-tok")
	if err != nil {
		t.Fatalf("NewSandboxEnv: %v", err)
	}
	defer env.Cleanup()

	adapter := &ExecAdapter{
		Command:   os.Args[0],
		Args:      []string{"-test.run=TestHelperProcess", "--", "exec-echo"},
		ModelName: "custom-script",
	}

	sink := &recordingSink{}
	res, err := adapter.Run(context.Background(), Job{
		ID: "job-exec-1",
		Payload: JobPayload{
			Messages: []Message{{Role: "user", Content: "hello exec"}},
		},
	}, env, sink)
	if err != nil {
		t.Fatalf("ExecAdapter.Run: %v", err)
	}

	if res.Text != "exec[job-exec-1]: hello exec" {
		t.Fatalf("unexpected exec output: %q", res.Text)
	}
	if sink.joinedDeltas() != res.Text {
		t.Fatalf("expected deltas to match text, got %q", sink.joinedDeltas())
	}
	if res.Model != "custom-script" {
		t.Fatalf("expected model custom-script, got %q", res.Model)
	}
}
