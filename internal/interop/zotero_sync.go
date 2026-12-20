package interop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultZoteroBaseURL   = "https://api.zotero.org"
	defaultZoteroSyncLimit = 50
	maxZoteroSyncLimit     = 100
	maxZoteroResponseBytes = 10 << 20
)

var (
	ErrInvalidZoteroSync = errors.New("invalid zotero sync request")
	ErrZoteroAuth        = errors.New("zotero authentication failed")
	ErrZoteroNotFound    = errors.New("zotero library or collection not found")
	ErrZoteroRateLimit   = errors.New("zotero rate limit exceeded")
)

// ZoteroSyncRequest specifies a remote Zotero v3 library or collection to pull.
type ZoteroSyncRequest struct {
	UserID        string `json:"user_id,omitempty"`
	GroupID       string `json:"group_id,omitempty"`
	CollectionKey string `json:"collection_key,omitempty"`
	APIKey        string `json:"api_key,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

// ZoteroClient fetches bibliographic items from the Zotero Web API v3.
type ZoteroClient struct {
	BaseURL    string
	HTTPClient *http.Client
}

// FetchItems pulls CSL-JSON items from a Zotero user or group library/collection.
func (c *ZoteroClient) FetchItems(ctx context.Context, req ZoteroSyncRequest) ([]ZoteroItem, error) {
	userID := strings.TrimSpace(req.UserID)
	groupID := strings.TrimSpace(req.GroupID)
	collectionKey := strings.TrimSpace(req.CollectionKey)
	apiKey := strings.TrimSpace(req.APIKey)

	if userID == "" && groupID == "" {
		return nil, fmt.Errorf("%w: user_id or group_id is required", ErrInvalidZoteroSync)
	}
	if userID != "" && groupID != "" {
		return nil, fmt.Errorf("%w: specify either user_id or group_id, not both", ErrInvalidZoteroSync)
	}
	if userID != "" && !validZoteroSegment(userID) {
		return nil, fmt.Errorf("%w: invalid user_id", ErrInvalidZoteroSync)
	}
	if groupID != "" && !validZoteroSegment(groupID) {
		return nil, fmt.Errorf("%w: invalid group_id", ErrInvalidZoteroSync)
	}
	if collectionKey != "" && !validZoteroSegment(collectionKey) {
		return nil, fmt.Errorf("%w: invalid collection_key", ErrInvalidZoteroSync)
	}

	limit := req.Limit
	if limit <= 0 {
		limit = defaultZoteroSyncLimit
	}
	if limit > maxZoteroSyncLimit {
		limit = maxZoteroSyncLimit
	}

	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		base = defaultZoteroBaseURL
	}

	var path string
	if groupID != "" {
		path = "/groups/" + url.PathEscape(groupID)
	} else {
		path = "/users/" + url.PathEscape(userID)
	}
	if collectionKey != "" {
		path += "/collections/" + url.PathEscape(collectionKey)
	}
	path += "/items"

	q := url.Values{}
	q.Set("format", "csljson")
	q.Set("limit", strconv.Itoa(limit))

	endpoint := base + path + "?" + q.Encode()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build zotero request: %w", err)
	}

	httpReq.Header.Set("Zotero-API-Version", "3")
	httpReq.Header.Set("Accept", "application/json")
	if apiKey != "" {
		httpReq.Header.Set("Zotero-API-Key", apiKey)
	}

	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("zotero api request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxZoteroResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read zotero response: %w", err)
	}
	if len(body) > maxZoteroResponseBytes {
		return nil, fmt.Errorf("zotero response exceeds %d bytes", maxZoteroResponseBytes)
	}

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("%w (status %d)", ErrZoteroAuth, resp.StatusCode)
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrZoteroNotFound
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, ErrZoteroRateLimit
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, fmt.Errorf("zotero api returned status %d", resp.StatusCode)
	}

	items, err := ParseCSLJSON(body)
	if err != nil {
		return nil, fmt.Errorf("parse zotero csl-json: %w", err)
	}
	if items == nil {
		return []ZoteroItem{}, nil
	}
	return items, nil
}

func validZoteroSegment(seg string) bool {
	if seg == "" || strings.Contains(seg, "..") {
		return false
	}
	return !strings.ContainsAny(seg, "/\\?# \t\r\n")
}
