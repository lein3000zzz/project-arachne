package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

type CLIAdapter struct {
	Command        string
	Args           []string
	MCPConfigFlag  string
	ModelName      string
	StreamJSON     bool
	PromptViaStdin bool
}

func (a *CLIAdapter) Name() string       { return "cli" }
func (a *CLIAdapter) DriverKind() string { return DriverKindCLI }
func (a *CLIAdapter) Model() string      { return a.ModelName }

func (a *CLIAdapter) Run(ctx context.Context, job Job, env SandboxEnv, sink EventSink) (RunResult, error) {
	if strings.TrimSpace(a.Command) == "" {
		return RunResult{}, errors.New("cli adapter requires a command")
	}
	sink = safeSink(sink)
	prompt := FormatPrompt(job.Payload)

	args := make([]string, 0, len(a.Args)+3)
	promptSubstituted := false
	mcpSubstituted := false

	for _, raw := range a.Args {
		arg := raw
		if strings.Contains(arg, "{prompt}") {
			arg = strings.ReplaceAll(arg, "{prompt}", prompt)
			promptSubstituted = true
		}
		if strings.Contains(arg, "{mcp_config}") {
			arg = strings.ReplaceAll(arg, "{mcp_config}", env.MCPConfigPath)
			mcpSubstituted = true
		}
		if strings.Contains(arg, "{model}") {
			arg = strings.ReplaceAll(arg, "{model}", a.ModelName)
		}
		args = append(args, arg)
	}

	if a.MCPConfigFlag != "" && env.MCPConfigPath != "" && !mcpSubstituted {
		args = append(args, a.MCPConfigFlag, env.MCPConfigPath)
	}

	if !promptSubstituted && !a.PromptViaStdin && prompt != "" {
		args = append(args, prompt)
	}

	cmd := exec.CommandContext(ctx, a.Command, args...)
	if env.WorkDir != "" {
		cmd.Dir = env.WorkDir
	}
	if !promptSubstituted && a.PromptViaStdin {
		cmd.Stdin = strings.NewReader(prompt)
	}

	stderr := newLimitedBuffer(64 * 1024)
	cmd.Stderr = stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return RunResult{}, fmt.Errorf("cli stdout pipe: %w", err)
	}

	sink.OnStage("running")
	if err := cmd.Start(); err != nil {
		return RunResult{}, fmt.Errorf("start cli command %q: %w", a.Command, err)
	}

	var res RunResult
	var readErr error
	if a.StreamJSON {
		res, readErr = readStreamJSON(stdout, a.ModelName, sink)
	} else {
		res, readErr = readPlainStream(stdout, a.ModelName, sink)
	}

	waitErr := cmd.Wait()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return RunResult{}, fmt.Errorf("read cli output: %w", readErr)
	}
	if waitErr != nil {
		if msg := stderr.String(); msg != "" {
			return RunResult{}, fmt.Errorf("cli command failed: %w: %s", waitErr, msg)
		}
		return RunResult{}, fmt.Errorf("cli command failed: %w", waitErr)
	}

	return res, nil
}

func readPlainStream(r io.Reader, defaultModel string, sink EventSink) (RunResult, error) {
	var full strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := string(buf[:n])
			full.WriteString(chunk)
			sink.OnDelta(chunk)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return RunResult{}, err
		}
	}
	return RunResult{
		Text:  full.String(),
		Model: defaultModel,
	}, nil
}

type streamJSONUsage struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

func (u *streamJSONUsage) apply(res *RunResult) {
	if u == nil {
		return
	}
	if u.PromptTokens > 0 {
		res.PromptTokens = u.PromptTokens
	} else if u.InputTokens > 0 {
		res.PromptTokens = u.InputTokens
	}
	if u.CompletionTokens > 0 {
		res.CompletionTokens = u.CompletionTokens
	} else if u.OutputTokens > 0 {
		res.CompletionTokens = u.OutputTokens
	}
}

type streamJSONEnvelope struct {
	Type    string           `json:"type"`
	Text    string           `json:"text"`
	Content json.RawMessage  `json:"content"`
	Delta   json.RawMessage  `json:"delta"`
	Result  string           `json:"result"`
	Model   string           `json:"model"`
	Stage   string           `json:"stage"`
	Error   json.RawMessage  `json:"error"`
	Usage   *streamJSONUsage `json:"usage"`
	Message *struct {
		Model   string           `json:"model"`
		Content json.RawMessage  `json:"content"`
		Usage   *streamJSONUsage `json:"usage"`
	} `json:"message"`
}

func readStreamJSON(r io.Reader, defaultModel string, sink EventSink) (RunResult, error) {
	br := bufio.NewReader(r)
	var streamed strings.Builder
	var finalResultText string
	res := RunResult{Model: defaultModel}

	for {
		line, err := br.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && strings.HasPrefix(trimmed, "{") {
			var env streamJSONEnvelope
			if jsonErr := json.Unmarshal([]byte(trimmed), &env); jsonErr == nil {
				if env.Model != "" {
					res.Model = env.Model
				}
				env.Usage.apply(&res)
				if env.Message != nil {
					if env.Message.Model != "" {
						res.Model = env.Message.Model
					}
					env.Message.Usage.apply(&res)
				}
				if env.Type == "stage" && env.Stage != "" {
					sink.OnStage(env.Stage)
				}

				if chunk := extractEnvelopeDelta(env); chunk != "" {
					streamed.WriteString(chunk)
					sink.OnDelta(chunk)
				}

				// Final result envelopes often repeat already-streamed text; keep it as a fallback only.
				if env.Type == "result" {
					if env.Result != "" {
						finalResultText = env.Result
					} else if env.Text != "" {
						finalResultText = env.Text
					}
				}
			}
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return RunResult{}, err
		}
	}

	if streamed.Len() > 0 {
		res.Text = streamed.String()
	} else if finalResultText != "" {
		res.Text = finalResultText
		sink.OnDelta(finalResultText)
	}
	return res, nil
}

func extractEnvelopeDelta(env streamJSONEnvelope) string {
	if env.Type == "result" {
		return ""
	}
	if len(env.Delta) > 0 {
		if text := extractTextFromRaw(env.Delta); text != "" {
			return text
		}
	}
	if env.Text != "" {
		return env.Text
	}
	if len(env.Content) > 0 {
		if text := extractTextFromRaw(env.Content); text != "" {
			return text
		}
	}
	if env.Message != nil && len(env.Message.Content) > 0 {
		if text := extractTextFromRaw(env.Message.Content); text != "" {
			return text
		}
	}
	return ""
}

func extractTextFromRaw(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	if strings.HasPrefix(trimmed, "\"") {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s
		}
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var obj struct {
			Text    string `json:"text"`
			Content string `json:"content"`
			Delta   string `json:"delta"`
		}
		if err := json.Unmarshal(raw, &obj); err == nil {
			if obj.Text != "" {
				return obj.Text
			}
			if obj.Content != "" {
				return obj.Content
			}
			return obj.Delta
		}
		return ""
	}
	if strings.HasPrefix(trimmed, "[") {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &blocks); err == nil {
			var b strings.Builder
			for _, blk := range blocks {
				if blk.Text != "" && (blk.Type == "" || blk.Type == "text") {
					b.WriteString(blk.Text)
				}
			}
			return b.String()
		}
	}
	return ""
}
