package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"web-crawler/internal/harness"
	"web-crawler/internal/worker"
)

func TestListAdapters(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := runCLI(context.Background(), []string{"list-adapters"}, &stdout, &stderr); err != nil {
		t.Fatalf("list-adapters failed: %v", err)
	}

	out := stdout.String()
	for _, want := range []string{"acp", "cli", "openai", "exec", "worker_acp", "worker_cli", "worker_exec", "Local environment:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in list-adapters output:\n%s", want, out)
		}
	}
}

func TestParseConnectFlagsAndBuildAdapters(t *testing.T) {
	t.Setenv("ARACHNE_SERVER", "https://server.local")
	t.Setenv("ARACHNE_TOKEN", "env-token")
	t.Setenv("ARACHNE_WORKER_NAME", "env-worker")

	tests := []struct {
		name      string
		args      []string
		wantName  string
		wantKind  string
		wantModel string
	}{
		{
			name:      "acp with csv and repeated args",
			args:      []string{"--adapter", "acp", "--cmd", "/bin/mock-acp", "--args", "--a,--b", "--args", "--c", "--model", "m1"},
			wantName:  "acp",
			wantKind:  worker.DriverKindACP,
			wantModel: "m1",
		},
		{
			name:      "cli with mcp flag and stream-json",
			args:      []string{"--adapter", "cli", "--cmd", "/bin/mock-cli", "--mcp-flag", "--mcp-config", "--stream-json", "--model", "m2", "--concurrency", "2"},
			wantName:  "cli",
			wantKind:  worker.DriverKindCLI,
			wantModel: "m2",
		},
		{
			name:      "openai with endpoint and api key",
			args:      []string{"--adapter", "openai", "--endpoint", "http://127.0.0.1:11434/v1", "--api-key", "k1", "--model", "m3"},
			wantName:  "openai",
			wantKind:  worker.DriverKindExec,
			wantModel: "m3",
		},
		{
			name:      "exec with script",
			args:      []string{"--adapter", "exec", "--cmd", "/bin/sh", "--args", "-c,cat"},
			wantName:  "exec",
			wantKind:  worker.DriverKindExec,
			wantModel: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			opts, err := parseConnectFlags(tc.args, &stderr)
			if err != nil {
				t.Fatalf("parseConnectFlags: %v", err)
			}
			if opts.server != "https://server.local" || opts.token != "env-token" || opts.name != "env-worker" {
				t.Fatalf("expected env defaults, got %+v", opts)
			}
			ad, err := buildAdapter(opts)
			if err != nil {
				t.Fatalf("buildAdapter: %v", err)
			}
			if ad.Name() != tc.wantName || ad.DriverKind() != tc.wantKind || ad.Model() != tc.wantModel {
				t.Fatalf("adapter mismatch: got (%q,%q,%q) want (%q,%q,%q)", ad.Name(), ad.DriverKind(), ad.Model(), tc.wantName, tc.wantKind, tc.wantModel)
			}
		})
	}
}

func TestParseConnectFlagsValidation(t *testing.T) {
	t.Setenv("ARACHNE_SERVER", "")
	t.Setenv("ARACHNE_TOKEN", "")
	t.Setenv("ARACHNE_WORKER_NAME", "")

	var stderr bytes.Buffer
	if _, err := parseConnectFlags([]string{"--adapter", "cli"}, &stderr); err == nil {
		t.Fatal("expected error when --server is missing")
	}

	opts, err := parseConnectFlags([]string{"--server", "http://localhost:8080", "--token", "tok", "--adapter", "openai"}, &stderr)
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if _, err := buildAdapter(opts); err == nil {
		t.Fatal("expected error when --endpoint is missing for openai adapter")
	}
}

func TestConnectKitCommandsRun(t *testing.T) {
	t.Setenv("ARACHNE_SERVER", "")
	t.Setenv("ARACHNE_TOKEN", "")
	t.Setenv("ARACHNE_WORKER_NAME", "")

	// The worker gets as far as registering, and no further.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	kinds := map[string]string{"acp": worker.DriverKindACP, "cli": worker.DriverKindCLI}

	for _, client := range []string{"acp", "cli", "grok", "generic"} {
		kit, err := harness.BuildConnectKit(client, "https://research.example.org/")
		if err != nil {
			t.Fatal(err)
		}

		kind, runs := kinds[client]
		if runs != (kit.WorkerCommand != "") {
			t.Errorf("%s: worker command %q", client, kit.WorkerCommand)
		}
		if kit.WorkerCommand == "" {
			continue
		}

		args := strings.Fields(kit.WorkerCommand)
		if len(args) < 2 || args[0] != "arachne-worker" || args[1] != "connect" {
			t.Fatalf("%s: %q does not start the worker", client, kit.WorkerCommand)
		}

		var stderr bytes.Buffer
		opts, err := parseConnectFlags(args[2:], &stderr)
		if err != nil {
			t.Fatalf("%s: %q: %v\n%s", client, kit.WorkerCommand, err, stderr.String())
		}
		if opts.server != "https://research.example.org" || opts.token != "<ARACHNE_API_TOKEN>" || opts.name != "local-"+client || opts.cmd != "<AGENT_BINARY>" {
			t.Errorf("%s: parsed %+v", client, opts)
		}
		if adapter, err := buildAdapter(opts); err != nil || adapter.DriverKind() != kind {
			t.Errorf("%s: adapter %v, %v", client, adapter, err)
		}

		if err := runCLI(ctx, args[1:], &stderr, &stderr); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %q: %v\n%s", client, kit.WorkerCommand, err, stderr.String())
		}
	}
}
