package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

type ExecAdapter struct {
	Command   string
	Args      []string
	ModelName string
}

func (a *ExecAdapter) Name() string       { return "exec" }
func (a *ExecAdapter) DriverKind() string { return DriverKindExec }
func (a *ExecAdapter) Model() string      { return a.ModelName }

type execInput struct {
	JobID     string     `json:"job_id"`
	DriverID  string     `json:"driver_id,omitempty"`
	Kind      string     `json:"kind,omitempty"`
	Prompt    string     `json:"prompt"`
	Payload   JobPayload `json:"payload"`
	WorkDir   string     `json:"work_dir,omitempty"`
	MCPConfig string     `json:"mcp_config,omitempty"`
	MCPURL    string     `json:"mcp_url,omitempty"`
}

func (a *ExecAdapter) Run(ctx context.Context, job Job, env SandboxEnv, sink EventSink) (RunResult, error) {
	if strings.TrimSpace(a.Command) == "" {
		return RunResult{}, errors.New("exec adapter requires a command")
	}
	sink = safeSink(sink)

	inBytes, err := json.Marshal(execInput{
		JobID:     job.ID,
		DriverID:  job.DriverID,
		Kind:      job.Kind,
		Prompt:    FormatPrompt(job.Payload),
		Payload:   job.Payload,
		WorkDir:   env.WorkDir,
		MCPConfig: env.MCPConfigPath,
		MCPURL:    env.MCPURL,
	})
	if err != nil {
		return RunResult{}, fmt.Errorf("marshal exec input: %w", err)
	}
	inBytes = append(inBytes, '\n')

	cmd := exec.CommandContext(ctx, a.Command, a.Args...)
	if env.WorkDir != "" {
		cmd.Dir = env.WorkDir
	}
	cmd.Stdin = bytes.NewReader(inBytes)

	stderr := newLimitedBuffer(64 * 1024)
	cmd.Stderr = stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return RunResult{}, fmt.Errorf("exec stdout pipe: %w", err)
	}

	sink.OnStage("running")
	if err := cmd.Start(); err != nil {
		return RunResult{}, fmt.Errorf("start exec command %q: %w", a.Command, err)
	}

	res, readErr := readPlainStream(stdout, a.ModelName, sink)
	waitErr := cmd.Wait()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return RunResult{}, fmt.Errorf("read exec output: %w", readErr)
	}
	if waitErr != nil {
		if msg := stderr.String(); msg != "" {
			return RunResult{}, fmt.Errorf("exec command failed: %w: %s", waitErr, msg)
		}
		return RunResult{}, fmt.Errorf("exec command failed: %w", waitErr)
	}

	return res, nil
}
