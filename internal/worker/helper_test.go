package worker

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestHelperProcess acts as a mock subprocess binary for CLI, ACP, and Exec adapter tests.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_WORKER_HELPER") != "1" {
		return
	}

	args := os.Args
	idx := -1
	for i, a := range args {
		if a == "--" {
			idx = i
			break
		}
	}
	if idx == -1 || idx+1 >= len(args) {
		fmt.Fprintln(os.Stderr, "missing helper mode after --")
		os.Exit(2)
	}

	mode := args[idx+1]
	rest := args[idx+2:]

	switch mode {
	case "cli-plain":
		runHelperCLIPlain(rest)
	case "cli-stream-json":
		runHelperCLIStreamJSON(rest)
	case "cli-fail":
		fmt.Fprintln(os.Stderr, "simulated cli failure")
		os.Exit(1)
	case "acp-server":
		runHelperACP(false)
	case "acp-error":
		runHelperACP(true)
	case "exec-echo":
		runHelperExec()
	default:
		fmt.Fprintf(os.Stderr, "unknown helper mode: %s\n", mode)
		os.Exit(2)
	}
	os.Exit(0)
}

func runHelperCLIPlain(args []string) {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	var mcpPath, prompt string
	for i := 0; i < len(args); i++ {
		if args[i] == "--mcp-config" && i+1 < len(args) {
			mcpPath = args[i+1]
			i++
			continue
		}
		prompt = args[i]
	}

	if mcpPath == "" {
		fmt.Fprintln(os.Stderr, "missing --mcp-config")
		os.Exit(1)
	}
	raw, err := os.ReadFile(mcpPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read mcp config: %v\n", err)
		os.Exit(1)
	}
	var cfg mcpConfigFile
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "parse mcp config: %v\n", err)
		os.Exit(1)
	}
	srv, ok := cfg.MCPServers["arachne"]
	if !ok || srv.URL == "" {
		fmt.Fprintln(os.Stderr, "missing arachne mcp server entry")
		os.Exit(1)
	}

	fmt.Fprintf(os.Stdout, "cwd=%s\n", filepath.Clean(cwd))
	fmt.Fprintf(os.Stdout, "mcp=%s\n", srv.URL)
	fmt.Fprintf(os.Stdout, "prompt=%s", prompt)
}

func runHelperCLIStreamJSON(args []string) {
	lines := []string{
		`{"type":"stage","stage":"analyzing"}`,
		`{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hello, "}}`,
		`{"type":"delta","delta":"world!"}`,
		`{"type":"result","result":"Hello, world!","model":"cli-test-model","usage":{"input_tokens":15,"output_tokens":7}}`,
	}
	for _, line := range lines {
		fmt.Fprintln(os.Stdout, line)
	}
}

func runHelperACP(failPrompt bool) {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	br := bufio.NewReader(os.Stdin)
	writeJSON := func(v any) {
		raw, _ := json.Marshal(v)
		fmt.Fprintln(os.Stdout, string(raw))
	}

	for {
		line, err := br.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			var req jsonRPCMessage
			if jsonErr := json.Unmarshal([]byte(trimmed), &req); jsonErr != nil {
				fmt.Fprintf(os.Stderr, "bad jsonrpc: %v\n", jsonErr)
				os.Exit(1)
			}

			switch req.Method {
			case "initialize":
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "mock-acp", "version": "1.0.0"},
					},
				})
			case "session/new":
				var params struct {
					CWD        string         `json:"cwd"`
					MCPServers []acpMCPServer `json:"mcpServers"`
				}
				if err := json.Unmarshal(req.Params, &params); err != nil {
					fmt.Fprintf(os.Stderr, "bad session/new params: %v\n", err)
					os.Exit(1)
				}
				if filepath.Clean(params.CWD) != filepath.Clean(cwd) {
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error":   map[string]any{"code": -32000, "message": "cwd mismatch"},
					})
					continue
				}
				if len(params.MCPServers) != 1 || params.MCPServers[0].Name != "arachne" {
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error":   map[string]any{"code": -32001, "message": "expected single arachne mcp server"},
					})
					continue
				}
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"sessionId": "sess-123"},
				})
			case "session/prompt":
				if failPrompt {
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error":   map[string]any{"code": -32010, "message": "prompt rejected"},
					})
					continue
				}
				var params struct {
					SessionID string `json:"sessionId"`
					Prompt    []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"prompt"`
				}
				_ = json.Unmarshal(req.Params, &params)
				promptText := ""
				if len(params.Prompt) > 0 {
					promptText = params.Prompt[0].Text
				}

				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": params.SessionID,
						"update":    map[string]any{"sessionUpdate": "plan"},
					},
				})
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": params.SessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "ACP: "},
						},
					},
				})
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": params.SessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": promptText},
						},
					},
				})
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"stopReason": "end_turn",
						"model":      "acp-mock-v1",
						"usage": map[string]any{
							"input_tokens":  12,
							"output_tokens": 34,
						},
					},
				})
			}
		}
		if err != nil {
			if err == io.EOF {
				return
			}
			os.Exit(1)
		}
	}
}

func runHelperExec() {
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var in execInput
	if err := json.Unmarshal(raw, &in); err != nil {
		fmt.Fprintf(os.Stderr, "invalid stdin json: %v\n", err)
		os.Exit(1)
	}
	cwd, _ := os.Getwd()
	if filepath.Clean(cwd) != filepath.Clean(in.WorkDir) {
		fmt.Fprintf(os.Stderr, "cwd %s != work_dir %s\n", cwd, in.WorkDir)
		os.Exit(1)
	}
	if in.MCPConfig != "" {
		if _, err := os.Stat(in.MCPConfig); err != nil {
			fmt.Fprintf(os.Stderr, "missing mcp config %s: %v\n", in.MCPConfig, err)
			os.Exit(1)
		}
	}
	fmt.Fprintf(os.Stdout, "exec[%s]: %s", in.JobID, in.Prompt)
}
