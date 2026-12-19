package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type openAIClient struct {
	transport

	// OpenAI's own reasoning models reject max_tokens and want this instead;
	// most compatible servers only know max_tokens.
	completionTokens bool
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type openAIToolCall struct {
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Function openAIFunction `json:"function"`
}

// Arguments is a JSON document inside a string, as the protocol has it.
type openAIFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAITool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type openAIRequest struct {
	Model               string          `json:"model"`
	Messages            []openAIMessage `json:"messages"`
	MaxTokens           int             `json:"max_tokens,omitempty"`
	MaxCompletionTokens int             `json:"max_completion_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	Stream              bool            `json:"stream"`
	StreamOptions       struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	ResponseFormat *openAIResponseFormat `json:"response_format,omitempty"`
	Tools          []openAITool          `json:"tools,omitempty"`
}

type openAIResponseFormat struct {
	Type string `json:"type"`
}

type openAIChunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int            `json:"index"`
				ID       string         `json:"id"`
				Function openAIFunction `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens         int `json:"prompt_tokens"`
		CompletionTokens     int `json:"completion_tokens"`
		PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
		PromptTokensDetails  *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (c *openAIClient) Stream(ctx context.Context, req Request, onDelta func(string) error) (Response, error) {
	body := openAIRequest{Model: c.cfg.Model, Temperature: req.Temperature, Stream: true}
	body.StreamOptions.IncludeUsage = true

	if req.JSON {
		body.ResponseFormat = &openAIResponseFormat{Type: "json_object"}
	}

	if c.completionTokens {
		body.MaxCompletionTokens = req.MaxTokens
	} else {
		body.MaxTokens = req.MaxTokens
	}

	if req.System != "" {
		body.Messages = append(body.Messages, openAIMessage{Role: "system", Content: req.System})
	}

	for _, m := range req.Messages {
		msg := openAIMessage{Role: string(m.Role), Content: m.Content, ToolCallID: m.ToolCallID}

		for _, call := range m.ToolCalls {
			msg.ToolCalls = append(msg.ToolCalls, openAIToolCall{
				ID: call.ID, Type: "function", Function: openAIFunction{Name: call.Name, Arguments: string(arguments(call.Arguments))},
			})
		}

		body.Messages = append(body.Messages, msg)
	}

	for _, tool := range req.Tools {
		t := openAITool{Type: "function"}
		t.Function.Name, t.Function.Description, t.Function.Parameters = tool.Name, tool.Description, tool.Parameters
		body.Tools = append(body.Tools, t)
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}

	return c.withRetries(ctx, onDelta, func(ctx context.Context, onDelta func(string) error) (Response, bool, bool, error) {
		return c.attempt(ctx, payload, onDelta)
	})
}

func (c *openAIClient) attempt(ctx context.Context, payload []byte, onDelta func(string) error) (Response, bool, bool, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return Response{}, false, false, err
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	if c.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}

	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		return Response{}, false, true, fmt.Errorf("%w: %w", ErrRequest, err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(httpResp.Body, errorBodyLimit))
		return Response{}, false, retryableStatus(httpResp.StatusCode),
			statusError(httpResp.StatusCode, truncate(body))
	}

	var (
		resp     Response
		text     strings.Builder
		calls    toolCalls
		streamed bool
		finished bool
	)

	err = readSSE(httpResp.Body, func(e sseEvent) (bool, error) {
		if e.data == "[DONE]" {
			finished = true
			return true, nil
		}

		var chunk openAIChunk
		if err := json.Unmarshal([]byte(e.data), &chunk); err != nil {
			return false, fmt.Errorf("%w: %w", ErrMalformed, err)
		}

		if chunk.Error != nil {
			return false, fmt.Errorf("%w: %s", ErrRequest, chunk.Error.Message)
		}

		if chunk.Usage != nil {
			cached := chunk.Usage.PromptCacheHitTokens
			if chunk.Usage.PromptTokensDetails != nil && chunk.Usage.PromptTokensDetails.CachedTokens > 0 {
				cached = chunk.Usage.PromptTokensDetails.CachedTokens
			}

			resp.Usage = Usage{
				InputTokens:  chunk.Usage.PromptTokens,
				OutputTokens: chunk.Usage.CompletionTokens,
				CachedTokens: cached,
			}
		}

		for _, choice := range chunk.Choices {
			if choice.FinishReason != nil {
				resp.StopReason = *choice.FinishReason
			}

			for _, delta := range choice.Delta.ToolCalls {
				calls.add(delta.Index, delta.ID, delta.Function.Name, delta.Function.Arguments)
			}

			if choice.Delta.Content == "" {
				continue
			}

			streamed = true
			text.WriteString(choice.Delta.Content)

			if err := onDelta(choice.Delta.Content); err != nil {
				return false, err
			}
		}

		return false, nil
	})

	resp.Text = text.String()
	resp.ToolCalls = calls.done()

	if err == nil && !finished {
		err = fmt.Errorf("%w: the stream ended before the reply did", ErrRequest)
	}

	if err != nil {
		return resp, streamed, !streamed && ctx.Err() == nil, err
	}

	return resp, streamed, false, nil
}
