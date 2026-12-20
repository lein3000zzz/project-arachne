package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ACPAdapter struct {
	Command   string
	Args      []string
	ModelName string
}

func (a *ACPAdapter) Name() string       { return "acp" }
func (a *ACPAdapter) DriverKind() string { return DriverKindACP }
func (a *ACPAdapter) Model() string      { return a.ModelName }

type jsonRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *jsonRPCError) Error() string {
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

type jsonRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type acpMCPHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type acpMCPServer struct {
	Name    string         `json:"name"`
	Type    string         `json:"type"`
	URL     string         `json:"url"`
	Headers []acpMCPHeader `json:"headers,omitempty"`
}

type acpRPCConn struct {
	stdin   io.WriteCloser
	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[string]chan jsonRPCMessage
	nextID    int64

	done chan struct{}
	err  error
}

func newACPRPCConn(stdin io.WriteCloser, stdout io.Reader, onNotify func(method string, params json.RawMessage)) *acpRPCConn {
	c := &acpRPCConn{
		stdin:   stdin,
		pending: make(map[string]chan jsonRPCMessage),
		done:    make(chan struct{}),
	}
	go c.readLoop(stdout, onNotify)
	return c
}

func (c *acpRPCConn) readLoop(r io.Reader, onNotify func(method string, params json.RawMessage)) {
	defer close(c.done)
	br := bufio.NewReader(r)

	for {
		line, err := br.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" && strings.HasPrefix(trimmed, "{") {
			var msg jsonRPCMessage
			if jsonErr := json.Unmarshal([]byte(trimmed), &msg); jsonErr == nil {
				hasID := len(msg.ID) > 0 && strings.TrimSpace(string(msg.ID)) != "null"
				switch {
				case hasID && msg.Method == "":
					key := normalizeJSONID(msg.ID)
					c.pendingMu.Lock()
					ch, ok := c.pending[key]
					if ok {
						delete(c.pending, key)
					}
					c.pendingMu.Unlock()
					if ok {
						ch <- msg
					}
				case !hasID && msg.Method != "":
					if onNotify != nil {
						onNotify(msg.Method, msg.Params)
					}
				case hasID && msg.Method != "":
					// Reply with method-not-found so server-initiated requests never deadlock the session.
					_ = c.writeRaw(map[string]any{
						"jsonrpc": "2.0",
						"id":      msg.ID,
						"error": map[string]any{
							"code":    -32601,
							"message": "method not supported by worker client",
						},
					})
				}
			}
		}

		if err != nil {
			if !errors.Is(err, io.EOF) {
				c.err = err
			}
			return
		}
	}
}

func normalizeJSONID(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return strconv.FormatInt(n, 10)
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	return s
}

func (c *acpRPCConn) writeRaw(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(raw)
	return err
}

func (c *acpRPCConn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.pendingMu.Lock()
	c.nextID++
	id := c.nextID
	key := strconv.FormatInt(id, 10)
	ch := make(chan jsonRPCMessage, 1)
	c.pending[key] = ch
	c.pendingMu.Unlock()

	cleanup := func() {
		c.pendingMu.Lock()
		delete(c.pending, key)
		c.pendingMu.Unlock()
	}

	if err := c.writeRaw(jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}); err != nil {
		cleanup()
		return nil, fmt.Errorf("acp send %s: %w", method, err)
	}

	select {
	case msg := <-ch:
		if msg.Error != nil {
			return nil, fmt.Errorf("acp %s: %w", method, msg.Error)
		}
		return msg.Result, nil
	case <-c.done:
		cleanup()
		if c.err != nil {
			return nil, fmt.Errorf("acp %s stream error: %w", method, c.err)
		}
		return nil, fmt.Errorf("acp %s: process closed stdout before responding", method)
	case <-ctx.Done():
		cleanup()
		return nil, ctx.Err()
	}
}

func (a *ACPAdapter) Run(ctx context.Context, job Job, env SandboxEnv, sink EventSink) (RunResult, error) {
	if strings.TrimSpace(a.Command) == "" {
		return RunResult{}, errors.New("acp adapter requires a command")
	}
	sink = safeSink(sink)

	cmd := exec.CommandContext(ctx, a.Command, a.Args...)
	if env.WorkDir != "" {
		cmd.Dir = env.WorkDir
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return RunResult{}, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return RunResult{}, fmt.Errorf("acp stdout pipe: %w", err)
	}
	stderr := newLimitedBuffer(64 * 1024)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return RunResult{}, fmt.Errorf("start acp command %q: %w", a.Command, err)
	}

	var textMu sync.Mutex
	var streamed strings.Builder

	conn := newACPRPCConn(stdin, stdout, func(method string, params json.RawMessage) {
		if method != "session/update" {
			return
		}
		stage, delta := parseACPSessionUpdate(params)
		if stage != "" {
			sink.OnStage(stage)
		}
		if delta != "" {
			textMu.Lock()
			streamed.WriteString(delta)
			textMu.Unlock()
			sink.OnDelta(delta)
		}
	})

	finishProcess := func() error {
		_ = stdin.Close()
		select {
		case <-conn.done:
		case <-time.After(2 * time.Second):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-conn.done
		}
		return cmd.Wait()
	}

	sink.OnStage("initializing")
	if _, err := conn.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientInfo": map[string]any{
			"name":    "arachne-worker",
			"version": "1.0.0",
		},
		"clientCapabilities": map[string]any{},
	}); err != nil {
		_ = finishProcess()
		return RunResult{}, wrapStderr(err, stderr.String())
	}

	mcpServers := make([]acpMCPServer, 0, 1)
	if env.MCPURL != "" {
		srv := acpMCPServer{
			Name: "arachne",
			Type: "http",
			URL:  env.MCPURL,
		}
		if env.Token != "" {
			srv.Headers = []acpMCPHeader{{
				Name:  "Authorization",
				Value: "Bearer " + env.Token,
			}}
		}
		mcpServers = append(mcpServers, srv)
	}

	newSessionRaw, err := conn.call(ctx, "session/new", map[string]any{
		"cwd":        env.WorkDir,
		"mcpServers": mcpServers,
	})
	if err != nil {
		_ = finishProcess()
		return RunResult{}, wrapStderr(err, stderr.String())
	}

	var sessionResp struct {
		SessionID    string `json:"sessionId"`
		SessionIDAlt string `json:"session_id"`
	}
	if err := json.Unmarshal(newSessionRaw, &sessionResp); err != nil {
		_ = finishProcess()
		return RunResult{}, fmt.Errorf("acp decode session/new result: %w", err)
	}
	sessionID := sessionResp.SessionID
	if sessionID == "" {
		sessionID = sessionResp.SessionIDAlt
	}
	if sessionID == "" {
		_ = finishProcess()
		return RunResult{}, errors.New("acp session/new did not return a sessionId")
	}

	sink.OnStage("running")
	promptRaw, err := conn.call(ctx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt": []map[string]any{
			{
				"type": "text",
				"text": FormatPrompt(job.Payload),
			},
		},
	})
	if err != nil {
		_ = finishProcess()
		return RunResult{}, wrapStderr(err, stderr.String())
	}

	_ = finishProcess()

	res := RunResult{Model: a.ModelName}
	var promptResult struct {
		Text    string           `json:"text"`
		Content json.RawMessage  `json:"content"`
		Model   string           `json:"model"`
		Usage   *streamJSONUsage `json:"usage"`
	}
	if len(promptRaw) > 0 && json.Unmarshal(promptRaw, &promptResult) == nil {
		if promptResult.Model != "" {
			res.Model = promptResult.Model
		}
		promptResult.Usage.apply(&res)
	}

	textMu.Lock()
	collected := streamed.String()
	textMu.Unlock()

	if collected != "" {
		res.Text = collected
	} else {
		fallback := promptResult.Text
		if fallback == "" && len(promptResult.Content) > 0 {
			fallback = extractTextFromRaw(promptResult.Content)
		}
		if fallback != "" {
			res.Text = fallback
			sink.OnDelta(fallback)
		}
	}

	return res, nil
}

func parseACPSessionUpdate(raw json.RawMessage) (stage string, delta string) {
	if len(raw) == 0 {
		return "", ""
	}
	var payload struct {
		Type   string `json:"type"`
		Text   string `json:"text"`
		Delta  string `json:"delta"`
		Update *struct {
			SessionUpdate string          `json:"sessionUpdate"`
			Type          string          `json:"type"`
			Text          string          `json:"text"`
			Delta         string          `json:"delta"`
			Content       json.RawMessage `json:"content"`
			Title         string          `json:"title"`
		} `json:"update"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", ""
	}

	if payload.Update != nil {
		kind := payload.Update.SessionUpdate
		if kind == "" {
			kind = payload.Update.Type
		}
		switch kind {
		case "agent_message_chunk", "text_delta", "message_chunk", "":
			if payload.Update.Text != "" {
				return "", payload.Update.Text
			}
			if payload.Update.Delta != "" {
				return "", payload.Update.Delta
			}
			if len(payload.Update.Content) > 0 {
				return "", extractTextFromRaw(payload.Update.Content)
			}
		case "tool_call", "tool_call_update":
			if payload.Update.Title != "" {
				return "tool:" + payload.Update.Title, ""
			}
			return "tool_call", ""
		case "plan":
			return "planning", ""
		}
	}

	if payload.Type == "agent_message_chunk" || payload.Type == "text_delta" || payload.Type == "" {
		if payload.Delta != "" {
			return "", payload.Delta
		}
		if payload.Text != "" {
			return "", payload.Text
		}
	}

	return "", ""
}

func wrapStderr(err error, stderr string) error {
	if stderr == "" {
		return err
	}
	return fmt.Errorf("%w (stderr: %s)", err, stderr)
}
