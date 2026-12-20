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
	"net/url"
	"strings"
	"time"
)

type Client struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
	StreamHTTP *http.Client
}

func NewClient(baseURL, token string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		Token:   strings.TrimSpace(token),
		HTTPClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		StreamHTTP: &http.Client{
			Timeout: 0,
		},
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *Client) streamClient() *http.Client {
	if c.StreamHTTP != nil {
		return c.StreamHTTP
	}
	return &http.Client{Timeout: 0}
}

func (c *Client) baseURL() string {
	return strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody any, respOut any) (int, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return 0, fmt.Errorf("marshal request %s %s: %w", method, path, err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL()+path, bodyReader)
	if err != nil {
		return 0, fmt.Errorf("build request %s %s: %w", method, path, err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, fmt.Errorf("request %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, fmt.Errorf("%s %s returned %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	if respOut != nil {
		if err := json.NewDecoder(resp.Body).Decode(respOut); err != nil {
			return resp.StatusCode, fmt.Errorf("decode response %s %s: %w", method, path, err)
		}
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	}

	return resp.StatusCode, nil
}

func (c *Client) Register(ctx context.Context, req RegisterRequest) (DriverInfo, error) {
	var out RegisterResponse
	if _, err := c.doJSON(ctx, http.MethodPost, "/api/harness/workers/register", req, &out); err != nil {
		return DriverInfo{}, err
	}
	if strings.TrimSpace(out.Driver.ID) == "" {
		return DriverInfo{}, errors.New("register response missing driver.id")
	}
	return out.Driver, nil
}

func (c *Client) Heartbeat(ctx context.Context, workerID string, req HeartbeatRequest) error {
	path := "/api/harness/workers/" + url.PathEscape(workerID) + "/heartbeat"
	_, err := c.doJSON(ctx, http.MethodPost, path, req, nil)
	return err
}

func (c *Client) ClaimJob(ctx context.Context, jobID, workerID string) (bool, error) {
	path := "/api/harness/jobs/" + url.PathEscape(jobID) + "/claim"
	status, err := c.doJSON(ctx, http.MethodPost, path, ClaimRequest{WorkerID: workerID}, nil)
	if status == http.StatusConflict {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (c *Client) PostEvent(ctx context.Context, jobID string, req JobEventRequest) error {
	path := "/api/harness/jobs/" + url.PathEscape(jobID) + "/events"
	_, err := c.doJSON(ctx, http.MethodPost, path, req, nil)
	return err
}

func (c *Client) CompleteJob(ctx context.Context, jobID string, req CompleteRequest) error {
	path := "/api/harness/jobs/" + url.PathEscape(jobID) + "/complete"
	_, err := c.doJSON(ctx, http.MethodPost, path, req, nil)
	return err
}

func (c *Client) FailJob(ctx context.Context, jobID, errMsg string) error {
	path := "/api/harness/jobs/" + url.PathEscape(jobID) + "/fail"
	_, err := c.doJSON(ctx, http.MethodPost, path, FailRequest{Error: errMsg}, nil)
	return err
}

func (c *Client) StreamJobs(ctx context.Context, workerID string, onEvent func(eventType string, data []byte)) error {
	path := "/api/harness/workers/" + url.PathEscape(workerID) + "/stream"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL()+path, nil)
	if err != nil {
		return fmt.Errorf("build stream request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := c.streamClient().Do(req)
	if err != nil {
		return fmt.Errorf("connect job stream: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("job stream returned %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	return parseSSEStream(resp.Body, onEvent)
}

func parseSSEStream(r io.Reader, onEvent func(eventType string, data []byte)) error {
	br := bufio.NewReader(r)
	var eventName string
	var dataLines []string

	dispatch := func() {
		if eventName == "" && len(dataLines) == 0 {
			return
		}
		ev := eventName
		if ev == "" {
			ev = "message"
		}
		payload := []byte(strings.Join(dataLines, "\n"))
		eventName = ""
		dataLines = dataLines[:0]
		if onEvent != nil {
			onEvent(ev, payload)
		}
	}

	for {
		line, err := br.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")

		switch {
		case trimmed == "":
			dispatch()
		case strings.HasPrefix(trimmed, ":"):
			// SSE comment / keepalive frame.
		case strings.HasPrefix(trimmed, "event:"):
			eventName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
		case strings.HasPrefix(trimmed, "data:"):
			val := strings.TrimPrefix(trimmed, "data:")
			val = strings.TrimPrefix(val, " ")
			dataLines = append(dataLines, val)
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				dispatch()
				return nil
			}
			return err
		}
	}
}
