package interop

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestZoteroClientFetchUserCollectionItems(t *testing.T) {
	var (
		gotPath    string
		gotFormat  string
		gotLimit   string
		gotVersion string
		gotKey     string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotFormat = r.URL.Query().Get("format")
		gotLimit = r.URL.Query().Get("limit")
		gotVersion = r.Header.Get("Zotero-API-Version")
		gotKey = r.Header.Get("Zotero-API-Key")

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"items": [
				{
					"id": "z1",
					"type": "article-journal",
					"title": "Attention Is All You Need",
					"DOI": "10.48550/arXiv.1706.03762",
					"author": [{"family": "Vaswani", "given": "Ashish"}],
					"issued": {"date-parts": [[2017]]}
				},
				{
					"id": "z2",
					"type": "webpage",
					"title": "Rustonomicon",
					"URL": "https://doc.rust-lang.org/nomicon/"
				}
			]
		}`))
	}))
	defer srv.Close()

	client := &ZoteroClient{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	}

	items, err := client.FetchItems(context.Background(), ZoteroSyncRequest{
		UserID:        "123456",
		CollectionKey: "ABCD1234",
		APIKey:        "secret-key",
		Limit:         25,
	})
	if err != nil {
		t.Fatalf("FetchItems error: %v", err)
	}

	if gotPath != "/users/123456/collections/ABCD1234/items" {
		t.Errorf("path = %q, want /users/123456/collections/ABCD1234/items", gotPath)
	}
	if gotFormat != "csljson" || gotLimit != "25" {
		t.Errorf("query format=%q limit=%q, want csljson & 25", gotFormat, gotLimit)
	}
	if gotVersion != "3" || gotKey != "secret-key" {
		t.Errorf("headers version=%q key=%q, want 3 & secret-key", gotVersion, gotKey)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if items[0].URL != "https://doi.org/10.48550/arXiv.1706.03762" || items[0].Year != 2017 {
		t.Errorf("unexpected item[0]: %+v", items[0])
	}
	if items[1].URL != "https://doc.rust-lang.org/nomicon/" {
		t.Errorf("unexpected item[1]: %+v", items[1])
	}
}

func TestZoteroClientPathsAndHeaders(t *testing.T) {
	var paths []string
	var apiKeys []string
	var limits []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		apiKeys = append(apiKeys, r.Header.Get("Zotero-API-Key"))
		limits = append(limits, r.URL.Query().Get("limit"))
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	client := &ZoteroClient{BaseURL: srv.URL, HTTPClient: srv.Client()}

	// 1. User library root (no collection, no API key, default limit).
	items, err := client.FetchItems(context.Background(), ZoteroSyncRequest{UserID: "42"})
	if err != nil || len(items) != 0 {
		t.Fatalf("user root fetch: items=%d err=%v", len(items), err)
	}

	// 2. Group library root (limit clamped to 100).
	_, err = client.FetchItems(context.Background(), ZoteroSyncRequest{GroupID: "99", Limit: 500})
	if err != nil {
		t.Fatalf("group root fetch: %v", err)
	}

	// 3. Group collection.
	_, err = client.FetchItems(context.Background(), ZoteroSyncRequest{GroupID: "99", CollectionKey: "COL9"})
	if err != nil {
		t.Fatalf("group collection fetch: %v", err)
	}

	wantPaths := []string{
		"/users/42/items",
		"/groups/99/items",
		"/groups/99/collections/COL9/items",
	}
	for i, want := range wantPaths {
		if paths[i] != want {
			t.Errorf("call %d path = %q, want %q", i, paths[i], want)
		}
		if apiKeys[i] != "" {
			t.Errorf("call %d unexpectedly sent Zotero-API-Key=%q", i, apiKeys[i])
		}
	}
	if limits[0] != "50" || limits[1] != "100" {
		t.Errorf("limits = %v, want [50 100 ...]", limits)
	}
}

func TestZoteroClientValidationAndErrors(t *testing.T) {
	status := http.StatusOK
	body := `[]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	client := &ZoteroClient{BaseURL: srv.URL, HTTPClient: srv.Client()}

	// Validation errors.
	for _, bad := range []ZoteroSyncRequest{
		{},
		{UserID: "1", GroupID: "2"},
		{UserID: "../evil"},
		{UserID: "1", CollectionKey: "a/b"},
	} {
		if _, err := client.FetchItems(context.Background(), bad); !errors.Is(err, ErrInvalidZoteroSync) {
			t.Errorf("FetchItems(%+v) err = %v, want ErrInvalidZoteroSync", bad, err)
		}
	}

	// Upstream HTTP errors.
	status = http.StatusForbidden
	if _, err := client.FetchItems(context.Background(), ZoteroSyncRequest{UserID: "1"}); !errors.Is(err, ErrZoteroAuth) {
		t.Errorf("403 err = %v, want ErrZoteroAuth", err)
	}

	status = http.StatusNotFound
	if _, err := client.FetchItems(context.Background(), ZoteroSyncRequest{UserID: "1"}); !errors.Is(err, ErrZoteroNotFound) {
		t.Errorf("404 err = %v, want ErrZoteroNotFound", err)
	}

	status = http.StatusTooManyRequests
	if _, err := client.FetchItems(context.Background(), ZoteroSyncRequest{UserID: "1"}); !errors.Is(err, ErrZoteroRateLimit) {
		t.Errorf("429 err = %v, want ErrZoteroRateLimit", err)
	}

	status = http.StatusOK
	body = `not json`
	if _, err := client.FetchItems(context.Background(), ZoteroSyncRequest{UserID: "1"}); !errors.Is(err, ErrMalformed) {
		t.Errorf("malformed json err = %v, want ErrMalformed", err)
	}
}
