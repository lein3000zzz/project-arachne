package worker

const (
	DriverKindACP  = "worker_acp"
	DriverKindCLI  = "worker_cli"
	DriverKindExec = "worker_exec"
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type JobPayload struct {
	System      string    `json:"system,omitempty"`
	Messages    []Message `json:"messages,omitempty"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Temperature float64   `json:"temperature,omitempty"`
	Question    string    `json:"question,omitempty"`
	MCPURL      string    `json:"mcp_url,omitempty"`
}

type Job struct {
	ID       string     `json:"id"`
	DriverID string     `json:"driver_id"`
	Kind     string     `json:"kind"`
	Payload  JobPayload `json:"payload"`
}

type RunResult struct {
	Text             string `json:"text"`
	Model            string `json:"model,omitempty"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
}

type EventSink interface {
	OnStage(stage string)
	OnDelta(delta string)
}

type nopSink struct{}

func (nopSink) OnStage(string) {}
func (nopSink) OnDelta(string) {}

func safeSink(s EventSink) EventSink {
	if s == nil {
		return nopSink{}
	}
	return s
}

type RegisterRequest struct {
	Name           string         `json:"name"`
	Kind           string         `json:"kind"`
	Model          string         `json:"model,omitempty"`
	MaxConcurrency int            `json:"max_concurrency"`
	Capabilities   map[string]any `json:"capabilities,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

type DriverInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
}

type RegisterResponse struct {
	Driver DriverInfo `json:"driver"`
}

type HeartbeatRequest struct {
	Status     string `json:"status"`
	ActiveJobs int    `json:"active_jobs"`
	// Claimed and not yet reported on: the server keeps these leased to the worker.
	ActiveJobIDs []string       `json:"active_job_ids,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
}

type ClaimRequest struct {
	WorkerID string `json:"worker_id"`
}

type JobEventRequest struct {
	Kind  string `json:"kind"`
	Stage string `json:"stage,omitempty"`
	Delta string `json:"delta,omitempty"`
}

type CompleteRequest struct {
	Text             string `json:"text"`
	Model            string `json:"model,omitempty"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`
	CompletionTokens int    `json:"completion_tokens,omitempty"`
}

type FailRequest struct {
	Error string `json:"error"`
}
