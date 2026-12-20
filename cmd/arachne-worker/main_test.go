package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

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
