package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"web-crawler/internal/worker"
)

type argList []string

func (a *argList) String() string {
	return strings.Join(*a, ",")
}

func (a *argList) Set(val string) error {
	if strings.Contains(val, ",") {
		for _, part := range strings.Split(val, ",") {
			if p := strings.TrimSpace(part); p != "" {
				*a = append(*a, p)
			}
		}
		return nil
	}
	*a = append(*a, val)
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := runCLI(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "arachne-worker:", err)
			os.Exit(1)
		}
	}
}

func runCLI(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return errors.New("missing subcommand (expected connect or list-adapters)")
	}

	switch args[0] {
	case "connect":
		return runConnect(ctx, args[1:], stderr)
	case "list-adapters":
		return runListAdapters(stdout)
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  arachne-worker connect --server <url> --token <tok> --name <label> --adapter <acp|cli|openai|exec> [flags]")
	fmt.Fprintln(w, "  arachne-worker list-adapters")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Environment variables:")
	fmt.Fprintln(w, "  ARACHNE_SERVER       Default value for --server")
	fmt.Fprintln(w, "  ARACHNE_TOKEN        Default value for --token")
	fmt.Fprintln(w, "  ARACHNE_WORKER_NAME  Default value for --name")
}

type connectOptions struct {
	server      string
	token       string
	name        string
	adapterName string
	cmd         string
	args        argList
	mcpFlag     string
	streamJSON  bool
	promptStdin bool
	endpoint    string
	apiKey      string
	model       string
	concurrency int
}

func parseConnectFlags(args []string, stderr io.Writer) (connectOptions, error) {
	var opts connectOptions
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.SetOutput(stderr)

	fs.StringVar(&opts.server, "server", os.Getenv("ARACHNE_SERVER"), "Arachne server base URL (or ARACHNE_SERVER)")
	fs.StringVar(&opts.token, "token", os.Getenv("ARACHNE_TOKEN"), "Worker bearer token (or ARACHNE_TOKEN)")
	fs.StringVar(&opts.name, "name", os.Getenv("ARACHNE_WORKER_NAME"), "Worker display label (or ARACHNE_WORKER_NAME)")
	fs.StringVar(&opts.adapterName, "adapter", "", "Adapter type: acp, cli, openai, exec")
	fs.StringVar(&opts.cmd, "cmd", "", "Local executable for acp, cli, or exec adapter")
	fs.Var(&opts.args, "args", "Command arguments (comma-separated or repeated)")
	fs.StringVar(&opts.mcpFlag, "mcp-flag", "", "CLI flag name used to pass generated mcp.json path")
	fs.BoolVar(&opts.streamJSON, "stream-json", false, "Parse newline-delimited JSON output in cli adapter")
	fs.BoolVar(&opts.promptStdin, "prompt-stdin", false, "Pass prompt via stdin instead of argv in cli adapter")
	fs.StringVar(&opts.endpoint, "endpoint", "", "Base URL for openai-compatible HTTP endpoint")
	fs.StringVar(&opts.apiKey, "api-key", os.Getenv("ARACHNE_OPENAI_API_KEY"), "Bearer API key for openai-compatible endpoint")
	fs.StringVar(&opts.model, "model", "", "Model identifier reported to server and passed to adapter")
	fs.IntVar(&opts.concurrency, "concurrency", 1, "Maximum concurrent jobs")

	if err := fs.Parse(args); err != nil {
		return connectOptions{}, err
	}

	opts.server = strings.TrimSpace(opts.server)
	opts.token = strings.TrimSpace(opts.token)
	opts.name = strings.TrimSpace(opts.name)
	opts.adapterName = strings.ToLower(strings.TrimSpace(opts.adapterName))
	opts.cmd = strings.TrimSpace(opts.cmd)
	opts.endpoint = strings.TrimSpace(opts.endpoint)
	opts.model = strings.TrimSpace(opts.model)

	if opts.server == "" {
		return connectOptions{}, errors.New("--server (or ARACHNE_SERVER) is required")
	}
	if opts.token == "" {
		return connectOptions{}, errors.New("--token (or ARACHNE_TOKEN) is required")
	}
	if opts.adapterName == "" {
		return connectOptions{}, errors.New("--adapter is required (acp, cli, openai, exec)")
	}
	if opts.concurrency <= 0 {
		return connectOptions{}, errors.New("--concurrency must be >= 1")
	}
	if opts.name == "" {
		host, _ := os.Hostname()
		if host != "" {
			opts.name = host + "-" + opts.adapterName
		} else {
			opts.name = "worker-" + opts.adapterName
		}
	}

	return opts, nil
}

func buildAdapter(opts connectOptions) (worker.Adapter, error) {
	switch opts.adapterName {
	case "acp":
		if opts.cmd == "" {
			return nil, errors.New("--cmd is required for acp adapter")
		}
		return &worker.ACPAdapter{
			Command:   opts.cmd,
			Args:      append([]string(nil), opts.args...),
			ModelName: opts.model,
		}, nil
	case "cli":
		if opts.cmd == "" {
			return nil, errors.New("--cmd is required for cli adapter")
		}
		return &worker.CLIAdapter{
			Command:        opts.cmd,
			Args:           append([]string(nil), opts.args...),
			MCPConfigFlag:  opts.mcpFlag,
			ModelName:      opts.model,
			StreamJSON:     opts.streamJSON,
			PromptViaStdin: opts.promptStdin,
		}, nil
	case "openai":
		if opts.endpoint == "" {
			return nil, errors.New("--endpoint is required for openai adapter")
		}
		return &worker.OpenAIAdapter{
			Endpoint:  opts.endpoint,
			APIKey:    opts.apiKey,
			ModelName: opts.model,
		}, nil
	case "exec":
		if opts.cmd == "" {
			return nil, errors.New("--cmd is required for exec adapter")
		}
		return &worker.ExecAdapter{
			Command:   opts.cmd,
			Args:      append([]string(nil), opts.args...),
			ModelName: opts.model,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported adapter %q (expected acp, cli, openai, or exec)", opts.adapterName)
	}
}

func runConnect(ctx context.Context, args []string, stderr io.Writer) error {
	opts, err := parseConnectFlags(args, stderr)
	if err != nil {
		return err
	}

	adapter, err := buildAdapter(opts)
	if err != nil {
		return err
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	runner, err := worker.NewRunner(worker.RunnerConfig{
		Name:           opts.name,
		Adapter:        adapter,
		Client:         worker.NewClient(opts.server, opts.token),
		MaxConcurrency: opts.concurrency,
		Logger:         logger,
	})
	if err != nil {
		return err
	}

	return runner.Run(ctx)
}

func runListAdapters(w io.Writer) error {
	fmt.Fprintln(w, "Built-in adapters:")
	fmt.Fprintf(w, "  %-8s %-12s %s\n", "acp", worker.DriverKindACP, "JSON-RPC 2.0 over stdio (Agent Client Protocol) with sandboxed cwd and MCP config")
	fmt.Fprintf(w, "  %-8s %-12s %s\n", "cli", worker.DriverKindCLI, "Headless local CLI binary with plain or stream-json stdout and optional MCP config flag")
	fmt.Fprintf(w, "  %-8s %-12s %s\n", "openai", worker.DriverKindExec, "OpenAI-compatible HTTP /chat/completions streaming bridge (local or remote endpoint)")
	fmt.Fprintf(w, "  %-8s %-12s %s\n", "exec", worker.DriverKindExec, "Generic stdin-JSON to stdout-streaming subprocess adapter")

	host, _ := os.Hostname()
	tokenState := "unset"
	if strings.TrimSpace(os.Getenv("ARACHNE_TOKEN")) != "" {
		tokenState = "set"
	}
	serverVal := strings.TrimSpace(os.Getenv("ARACHNE_SERVER"))
	if serverVal == "" {
		serverVal = "unset"
	}
	nameVal := strings.TrimSpace(os.Getenv("ARACHNE_WORKER_NAME"))
	if nameVal == "" {
		nameVal = "unset"
	}

	var runtimes []string
	for _, bin := range []string{"sh", "bash", "python3", "node"} {
		if _, err := exec.LookPath(bin); err == nil {
			runtimes = append(runtimes, bin)
		}
	}
	runtimeSummary := "none"
	if len(runtimes) > 0 {
		runtimeSummary = strings.Join(runtimes, ", ")
	}

	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Local environment:")
	fmt.Fprintf(w, "  platform:            %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(w, "  hostname:            %s\n", host)
	fmt.Fprintf(w, "  temp_dir:            %s\n", os.TempDir())
	fmt.Fprintf(w, "  available_runtimes:  %s\n", runtimeSummary)
	fmt.Fprintf(w, "  ARACHNE_SERVER:      %s\n", serverVal)
	fmt.Fprintf(w, "  ARACHNE_TOKEN:       %s\n", tokenState)
	fmt.Fprintf(w, "  ARACHNE_WORKER_NAME: %s\n", nameVal)
	return nil
}
