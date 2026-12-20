package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type OpenAIAdapter struct {
	Endpoint   string
	APIKey     string
	ModelName  string
	HTTPClient *http.Client
}

func (a *OpenAIAdapter) Name() string       { return "openai" }
func (a *OpenAIAdapter) DriverKind() string { return DriverKindExec }
func (a *OpenAIAdapter) Model() string      { return a.ModelName }

type openAIChatRequest struct {
	Model       string    `json:"model,omitempty"`
	Messages    []Message `json:"messages"`
	Stream      bool      `json:"stream"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Temperature float64   `json:"temperature,omitempty"`
}

type openAIUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

type openAIStreamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *openAIUsage `json:"usage"`
}

func (a *OpenAIAdapter) Run(ctx context.Context, job Job, _ SandboxEnv, sink EventSink) (RunResult, error) {
	endpoint := strings.TrimSpace(a.Endpoint)
	if endpoint == "" {
		return RunResult{}, errors.New("openai adapter requires an endpoint")
	}
	sink = safeSink(sink)

	targetURL := strings.TrimRight(endpoint, "/")
	if !strings.HasSuffix(targetURL, "/chat/completions") {
		targetURL += "/chat/completions"
	}

	msgs := make([]Message, 0, len(job.Payload.Messages)+2)
	if sys := strings.TrimSpace(job.Payload.System); sys != "" {
		msgs = append(msgs, Message{Role: "system", Content: sys})
	}
	hasNonSystem := false
	for _, m := range job.Payload.Messages {
		if strings.TrimSpace(m.Content) == "" {
			continue
		}
		role := strings.TrimSpace(m.Role)
		if role == "" {
			role = "user"
		}
		if !strings.EqualFold(role, "system") {
			hasNonSystem = true
		}
		msgs = append(msgs, Message{Role: role, Content: m.Content})
	}
	if !hasNonSystem && strings.TrimSpace(job.Payload.Question) != "" {
		msgs = append(msgs, Message{Role: "user", Content: job.Payload.Question})
	}

	payload := openAIChatRequest{
		Model:       a.ModelName,
		Messages:    msgs,
		Stream:      true,
		MaxTokens:   job.Payload.MaxTokens,
		Temperature: job.Payload.Temperature,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return RunResult{}, fmt.Errorf("marshal openai request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return RunResult{}, fmt.Errorf("build openai request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if a.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.APIKey)
	}

	client := a.HTTPClient
	if client == nil {
		client = &http.Client{}
	}

	sink.OnStage("running")
	resp, err := client.Do(req)
	if err != nil {
		return RunResult{}, fmt.Errorf("openai request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return RunResult{}, fmt.Errorf("openai endpoint returned %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") && !strings.Contains(ct, "text/event-stream") {
		var full openAIStreamChunk
		if err := json.NewDecoder(resp.Body).Decode(&full); err != nil {
			return RunResult{}, fmt.Errorf("decode openai json response: %w", err)
		}
		res := RunResult{Model: a.ModelName}
		if full.Model != "" {
			res.Model = full.Model
		}
		if len(full.Choices) > 0 {
			text := full.Choices[0].Message.Content
			if text == "" {
				text = full.Choices[0].Delta.Content
			}
			res.Text = text
			if text != "" {
				sink.OnDelta(text)
			}
		}
		if full.Usage != nil {
			res.PromptTokens = full.Usage.PromptTokens
			res.CompletionTokens = full.Usage.CompletionTokens
		}
		return res, nil
	}

	return readOpenAISSE(resp.Body, a.ModelName, sink)
}

func readOpenAISSE(r io.Reader, defaultModel string, sink EventSink) (RunResult, error) {
	br := bufio.NewReader(r)
	var text strings.Builder
	res := RunResult{Model: defaultModel}
	var dataLines []string

	flush := func() bool {
		if len(dataLines) == 0 {
			return false
		}
		raw := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = dataLines[:0]
		if raw == "" {
			return false
		}
		if raw == "[DONE]" {
			return true
		}

		var chunk openAIStreamChunk
		if err := json.Unmarshal([]byte(raw), &chunk); err != nil {
			return false
		}
		if chunk.Model != "" {
			res.Model = chunk.Model
		}
		if chunk.Usage != nil {
			if chunk.Usage.PromptTokens > 0 {
				res.PromptTokens = chunk.Usage.PromptTokens
			}
			if chunk.Usage.CompletionTokens > 0 {
				res.CompletionTokens = chunk.Usage.CompletionTokens
			}
		}
		for _, choice := range chunk.Choices {
			if choice.Delta.Content != "" {
				text.WriteString(choice.Delta.Content)
				sink.OnDelta(choice.Delta.Content)
			}
		}
		return false
	}

	for {
		line, err := br.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if done := flush(); done {
				break
			}
		} else if strings.HasPrefix(trimmed, "data:") {
			val := strings.TrimPrefix(trimmed, "data:")
			val = strings.TrimPrefix(val, " ")
			dataLines = append(dataLines, val)
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				flush()
				break
			}
			return RunResult{}, fmt.Errorf("read openai sse stream: %w", err)
		}
	}

	res.Text = text.String()
	return res, nil
}
