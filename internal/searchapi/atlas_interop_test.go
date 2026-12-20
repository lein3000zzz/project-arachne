package searchapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/atlas"
	"web-crawler/internal/auth"
	"web-crawler/internal/interop"
	"web-crawler/internal/labs"

	"go.uber.org/zap"
)

const (
	testAtlasOwner  = "01950000-0000-7000-8000-000000000100"
	testOtherOwner  = "01950000-0000-7000-8000-000000000200"
	testAtlasTopicA = "01950000-0000-7000-8000-000000000001"
	testAtlasTopicB = "01950000-0000-7000-8000-000000000002"
	testAtlasTopicX = "01950000-0000-7000-8000-000000000099"
)

type fakeAtlasService struct {
	owner string
	snap  atlas.AtlasSnapshot
	err   error
}

func (f *fakeAtlasService) Snapshot(_ context.Context, ownerID string) (atlas.AtlasSnapshot, error) {
	if f.err != nil {
		return atlas.AtlasSnapshot{}, f.err
	}
	if ownerID != f.owner {
		return atlas.AtlasSnapshot{}, nil
	}
	return f.snap, nil
}

func (f *fakeAtlasService) Graph(ctx context.Context, ownerID string, filter atlas.AtlasFilter) (atlas.AtlasGraph, error) {
	norm, err := filter.Normalize()
	if err != nil {
		return atlas.AtlasGraph{}, err
	}
	snap, err := f.Snapshot(ctx, ownerID)
	if err != nil {
		return atlas.AtlasGraph{}, err
	}
	return atlas.BuildAtlas(snap, norm), nil
}

type fakeSourceImporter struct {
	owner     string
	topicID   string
	existing  []string
	submitted []labs.SourceRequest
	addErr    error
}

func (f *fakeSourceImporter) Get(_ context.Context, ownerID, topicID string) (labs.Detail, error) {
	if ownerID != f.owner || topicID != f.topicID {
		return labs.Detail{}, labs.ErrNotFound
	}
	sources := make([]labs.SourceStatus, len(f.existing))
	for i, u := range f.existing {
		sources[i] = labs.SourceStatus{Source: labs.Source{URL: u}}
	}
	return labs.Detail{
		Lab:     labs.Lab{ID: topicID, Name: "AI Research"},
		Sources: sources,
	}, nil
}

func (f *fakeSourceImporter) AddSources(_ context.Context, ownerID, topicID string, sources []labs.SourceRequest) (labs.Detail, error) {
	if ownerID != f.owner || topicID != f.topicID {
		return labs.Detail{}, labs.ErrNotFound
	}
	if f.addErr != nil {
		return labs.Detail{}, f.addErr
	}
	for _, s := range sources {
		if slices.Contains(f.existing, s.URL) {
			return labs.Detail{}, labs.ErrSourceExists
		}
		f.existing = append(f.existing, s.URL)
		f.submitted = append(f.submitted, s)
	}
	return labs.Detail{Lab: labs.Lab{ID: topicID}}, nil
}

func sampleAtlasSnapshotForAPI() atlas.AtlasSnapshot {
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	return atlas.AtlasSnapshot{
		Topics: []atlas.TopicRecord{
			{ID: testAtlasTopicA, Name: "AI Systems", Intent: "Scaling models", Encyclopedia: "AI synthesis.", UpdatedAt: now},
			{ID: testAtlasTopicB, Name: "Biology", Intent: "Protein design", UpdatedAt: now},
		},
		Sources: []atlas.SourceRecord{
			{
				URL:      "https://arxiv.org/abs/2501.00001",
				Title:    "Scaling Transformers",
				DOI:      "10.48550/arXiv.2501.00001",
				Author:   "Doe, Jane",
				Year:     2025,
				TopicIDs: []string{testAtlasTopicA},
			},
			{
				URL:      "https://nature.com/articles/bridge-2025",
				Title:    "Foundation Models in Biology",
				DOI:      "10.1038/s41586-025-00001-1",
				Author:   "Smith, Bob",
				Year:     2025,
				TopicIDs: []string{testAtlasTopicA, testAtlasTopicB},
			},
			{
				URL:      "https://bio.example.org/wetlab",
				Title:    "Wet Lab Validation",
				Year:     2026,
				TopicIDs: []string{testAtlasTopicB},
			},
		},
		Facts: []atlas.FactRecord{
			{ID: "f1", URL: "https://arxiv.org/abs/2501.00001", Claim: "Compute drives accuracy", About: "scaling", Quote: "Test accuracy scales predictably with training compute."},
			{ID: "f2", URL: "https://bio.example.org/wetlab", Claim: "Wet lab results diverge", About: "validation", Quote: "Wet lab assay measurements diverge from in-silico predictions."},
		},
		FactLinks: []atlas.FactLinkRecord{
			{A: "f1", B: "f2", Relation: atlas.RelationContradict},
		},
	}
}

func newAtlasInteropMux(h *atlasInteropHandler) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/atlas/graph", h.atlasGraph)
	mux.HandleFunc("GET /api/topics/{id}/backlinks", h.topicBacklinks)
	mux.HandleFunc("GET /api/export/obsidian", h.exportObsidian)
	mux.HandleFunc("GET /api/export/zotero", h.exportZotero)
	mux.HandleFunc("POST /api/topics/{id}/import/zotero", h.importZotero)
	mux.HandleFunc("POST /api/topics/{id}/sync/zotero", h.syncZotero)
	mux.HandleFunc("POST /api/capture/sniff", h.sniffCapture)
	return mux
}

func withAtlasUser(r *http.Request, userID string) *http.Request {
	return r.WithContext(auth.WithUser(r.Context(), auth.User{ID: userID, Username: userID}))
}

func TestAtlasGraphEndpoint(t *testing.T) {
	h := &atlasInteropHandler{
		logger: zap.NewNop().Sugar(),
		atlas:  &fakeAtlasService{owner: testAtlasOwner, snap: sampleAtlasSnapshotForAPI()},
	}
	mux := newAtlasInteropMux(h)

	// 1. Full brain graph.
	req := withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/atlas/graph", nil), testAtlasOwner)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var g atlas.AtlasGraph
	if err := json.Unmarshal(rec.Body.Bytes(), &g); err != nil {
		t.Fatalf("decode graph: %v", err)
	}
	if g.Stats.TotalTopics != 2 || g.Stats.TotalSources != 3 || g.Stats.BridgeSources != 1 || g.Stats.CrossTopicContradictions != 1 {
		t.Fatalf("unexpected whole-brain stats: %+v", g.Stats)
	}

	// 2. Tri-state filter: include A, exclude B -> bridge source dropped and counted.
	req = withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/atlas/graph?include="+testAtlasTopicA+"&exclude="+testAtlasTopicB+"&match=any", nil), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var filtered atlas.AtlasGraph
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatalf("decode filtered graph: %v", err)
	}
	if filtered.Stats.TotalTopics != 1 || filtered.Stats.TotalSources != 1 || filtered.Stats.ExcludedOverlapSources != 1 {
		t.Fatalf("unexpected filtered stats: %+v", filtered.Stats)
	}

	// 3. Match=all intersection -> only bridge source survives.
	req = withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/atlas/graph?include="+testAtlasTopicA+","+testAtlasTopicB+"&match=all", nil), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("match=all status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var inter atlas.AtlasGraph
	_ = json.Unmarshal(rec.Body.Bytes(), &inter)
	if inter.Stats.TotalSources != 1 || inter.Stats.BridgeSources != 1 {
		t.Fatalf("unexpected match=all stats: %+v", inter.Stats)
	}

	// 4. Invalid query parameters -> 400.
	for _, path := range []string{
		"/api/atlas/graph?include=not-a-uuid",
		"/api/atlas/graph?exclude=bad",
		"/api/atlas/graph?match=invalid",
	} {
		req = withAtlasUser(httptest.NewRequest(http.MethodGet, path, nil), testAtlasOwner)
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", path, rec.Code)
		}
	}

	// 5. Nil service -> 503.
	nilMux := newAtlasInteropMux(&atlasInteropHandler{})
	req = withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/atlas/graph", nil), testAtlasOwner)
	rec = httptest.NewRecorder()
	nilMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil service status = %d, want 503", rec.Code)
	}
}

func TestAtlasGraphEndpointTagFiltering(t *testing.T) {
	snap := sampleAtlasSnapshotForAPI()
	snap.Topics[0].Tags = []string{"ai", "scaling"}
	snap.Topics[1].Tags = []string{"bio"}
	snap.Sources[2].Tags = []string{"favorite"}

	h := &atlasInteropHandler{
		logger: zap.NewNop().Sugar(),
		atlas:  &fakeAtlasService{owner: testAtlasOwner, snap: snap},
	}
	mux := newAtlasInteropMux(h)

	// Include #ai, exclude #bio -> bridge source removed and counted as overlap; only arxiv paper survives.
	req := withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/atlas/graph?include_tags=%23AI,scaling&exclude_tags=bio&match=any", nil), testAtlasOwner)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var g atlas.AtlasGraph
	if err := json.Unmarshal(rec.Body.Bytes(), &g); err != nil {
		t.Fatalf("decode graph: %v", err)
	}
	if !slices.Equal(g.Filter.IncludeTags, []string{"ai", "scaling"}) || !slices.Equal(g.Filter.ExcludeTags, []string{"bio"}) {
		t.Fatalf("unexpected normalized tag filter: %+v", g.Filter)
	}
	if g.Stats.TotalTopics != 1 || g.Stats.TotalSources != 1 || g.Stats.ExcludedOverlapSources != 1 {
		t.Fatalf("unexpected tag-filtered stats: %+v", g.Stats)
	}

	// Verify tags appear on topic and source nodes.
	var foundTopic, foundSource bool
	for _, n := range g.Nodes {
		if n.Kind == atlas.NodeTopic && n.TopicID == testAtlasTopicA {
			foundTopic = true
			if !slices.Equal(n.Tags, []string{"ai", "scaling"}) {
				t.Fatalf("topic node tags = %v, want [ai scaling]", n.Tags)
			}
		}
		if n.Kind == atlas.NodeSource && n.URL == "https://arxiv.org/abs/2501.00001" {
			foundSource = true
			if !slices.Equal(n.Tags, []string{"ai", "scaling"}) {
				t.Fatalf("source node tags = %v, want [ai scaling]", n.Tags)
			}
		}
	}
	if !foundTopic || !foundSource {
		t.Fatalf("expected both topic and source nodes: topic=%v source=%v", foundTopic, foundSource)
	}
}

func TestExportObsidianEndpoint(t *testing.T) {
	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	h := &atlasInteropHandler{
		logger: zap.NewNop().Sugar(),
		atlas:  &fakeAtlasService{owner: testAtlasOwner, snap: sampleAtlasSnapshotForAPI()},
		now:    func() time.Time { return fixedNow },
	}
	mux := newAtlasInteropMux(h)

	// Full vault export.
	req := withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/export/obsidian", nil), testAtlasOwner)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Errorf("Content-Type = %q, want application/zip", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "arachne-obsidian-vault.zip") {
		t.Errorf("Content-Disposition = %q", cd)
	}

	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("invalid zip returned: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, want := range []string{"00 - Atlas Index.md", "Topics/AI Systems.md", "Topics/Biology.md", "References/library.bib"} {
		if !names[want] {
			t.Errorf("missing %q in full obsidian export", want)
		}
	}

	// Single-topic export.
	req = withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/export/obsidian?topic="+testAtlasTopicA, nil), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("single-topic status = %d", rec.Code)
	}
	zr2, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("invalid single-topic zip: %v", err)
	}
	for _, f := range zr2.File {
		if f.Name == "Topics/Biology.md" {
			t.Errorf("single-topic export unexpectedly included excluded topic Biology")
		}
	}

	// Missing topic -> 404; malformed topic -> 400.
	req = withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/export/obsidian?topic="+testAtlasTopicX, nil), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown topic status = %d, want 404", rec.Code)
	}

	req = withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/export/obsidian?topic=bad", nil), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malformed topic status = %d, want 400", rec.Code)
	}
}

func TestExportZoteroEndpoint(t *testing.T) {
	h := &atlasInteropHandler{
		logger: zap.NewNop().Sugar(),
		atlas:  &fakeAtlasService{owner: testAtlasOwner, snap: sampleAtlasSnapshotForAPI()},
	}
	mux := newAtlasInteropMux(h)

	// Default format -> CSL-JSON.
	req := withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/export/zotero", nil), testAtlasOwner)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("csljson status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/vnd.citationstyles.csl+json") {
		t.Errorf("Content-Type = %q", ct)
	}
	items, err := interop.ParseCSLJSON(rec.Body.Bytes())
	if err != nil || len(items) != 3 {
		t.Fatalf("parsed %d items, err=%v", len(items), err)
	}

	// BibTeX format filtered to topic A (2 sources: arxiv + bridge).
	req = withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/export/zotero?format=bib&topic="+testAtlasTopicA, nil), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bib status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/x-bibtex") {
		t.Errorf("Content-Type = %q", ct)
	}
	bibItems, err := interop.ParseBibTeX(rec.Body.String())
	if err != nil || len(bibItems) != 2 {
		t.Fatalf("parsed %d bib items, err=%v\n%s", len(bibItems), err, rec.Body.String())
	}

	// Unknown format -> 400.
	req = withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/export/zotero?format=ris", nil), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid format status = %d, want 400", rec.Code)
	}
}

func TestImportZoteroEndpoint(t *testing.T) {
	importer := &fakeSourceImporter{
		owner:    testAtlasOwner,
		topicID:  testAtlasTopicA,
		existing: []string{"https://example.org/already-present"},
	}
	h := &atlasInteropHandler{
		logger:   zap.NewNop().Sugar(),
		importer: importer,
	}
	mux := newAtlasInteropMux(h)

	rawBib := `
@article{direct2025,
  title = {Direct URL Paper},
  url = {https://example.org/direct-paper},
  year = {2025}
}
@article{doionly2024,
  title = {DOI Only Paper},
  doi = {10.1000/test.2024},
  year = {2024}
}
@misc{arxivonly2025,
  title = {ArXiv Only Preprint},
  eprint = {2502.12345},
  archivePrefix = {arXiv},
  year = {2025}
}
@online{dup2025,
  title = {Already Imported},
  url = {https://example.org/already-present}
}
@book{offline2020,
  title = {Print Book Without Link},
  year = {2020}
}
`

	// 1. Raw BibTeX import.
	req := withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/import/zotero", strings.NewReader(rawBib)), testAtlasOwner)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("raw bibtex status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var resp zoteroImportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Format != interop.FormatBibTeX || resp.Parsed != 5 || resp.Imported != 3 || resp.Skipped != 2 {
		t.Fatalf("unexpected import response: %+v", resp)
	}
	if len(importer.submitted) != 3 {
		t.Fatalf("expected 3 submitted sources, got %d", len(importer.submitted))
	}
	wantURLs := []string{
		"https://example.org/direct-paper",
		"https://doi.org/10.1000/test.2024",
		"https://arxiv.org/abs/2502.12345",
	}
	for i, want := range wantURLs {
		if importer.submitted[i].URL != want {
			t.Errorf("submitted[%d].URL = %q, want %q", i, importer.submitted[i].URL, want)
		}
		if importer.submitted[i].Scope != labs.ScopePage {
			t.Errorf("submitted[%d].Scope = %q, want %q", i, importer.submitted[i].Scope, labs.ScopePage)
		}
	}

	// 2. JSON {"content": "..."} wrapper with CSL-JSON payload.
	envelope, _ := json.Marshal(map[string]string{
		"content": `[{"id":"csl1","title":"CSL Paper","DOI":"10.5555/csl.2026"}]`,
	})
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/import/zotero", bytes.NewReader(envelope)), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("json content wrapper status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp2 zoteroImportResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp2)
	if resp2.Format != interop.FormatCSLJSON || resp2.Imported != 1 {
		t.Fatalf("unexpected wrapped CSL import response: %+v", resp2)
	}

	// 3. Direct CSL-JSON {"items": [...]} wrapper must NOT be mistaken for {"content": "..."}.
	cslObj := `{"items":[{"id":"csl2","title":"Wrapped CSL","URL":"https://example.org/csl-wrapped"}]}`
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/import/zotero", strings.NewReader(cslObj)), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("csl object wrapper status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp3 zoteroImportResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp3)
	if resp3.Format != interop.FormatCSLJSON || resp3.Imported != 1 {
		t.Fatalf("unexpected csl object import response: %+v", resp3)
	}

	// 4. Ownership check: another user gets 404 and cannot import.
	before := len(importer.submitted)
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/import/zotero", strings.NewReader(rawBib)), testOtherOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("other owner status = %d, want 404", rec.Code)
	}
	if len(importer.submitted) != before {
		t.Fatalf("unauthorized user mutated importer")
	}

	// 5. Malformed payload -> 400; malformed topic ID -> 404.
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/import/zotero", strings.NewReader("not valid bibtex or json")), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malformed payload status = %d, want 400", rec.Code)
	}

	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/not-a-uuid/import/zotero", strings.NewReader(rawBib)), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("bad topic id status = %d, want 404", rec.Code)
	}

	// 6. Crawling disabled -> 503.
	disabledImporter := &fakeSourceImporter{
		owner:   testAtlasOwner,
		topicID: testAtlasTopicA,
		addErr:  labs.ErrCrawlingDisabled,
	}
	disabledMux := newAtlasInteropMux(&atlasInteropHandler{importer: disabledImporter})
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/import/zotero", strings.NewReader(`[{"title":"A","URL":"https://example.org/new"}]`)), testAtlasOwner)
	rec = httptest.NewRecorder()
	disabledMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("crawling disabled status = %d, want 503", rec.Code)
	}

	// Ensure response body is valid JSON on errors.
	rawErr, _ := io.ReadAll(rec.Body)
	if !json.Valid(rawErr) {
		t.Errorf("error response is not valid JSON: %s", rawErr)
	}
}

func TestTopicBacklinksEndpoint(t *testing.T) {
	snap := sampleAtlasSnapshotForAPI()
	snap.Topics[0].Tags = []string{"frontier"}
	snap.Topics[1].Tags = []string{"frontier"}

	h := &atlasInteropHandler{
		logger: zap.NewNop().Sugar(),
		atlas:  &fakeAtlasService{owner: testAtlasOwner, snap: snap},
	}
	mux := newAtlasInteropMux(h)

	req := withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/topics/"+testAtlasTopicA+"/backlinks", nil), testAtlasOwner)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var resp topicBacklinksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode backlinks: %v", err)
	}
	if resp.TopicID != testAtlasTopicA || len(resp.Backlinks) != 1 {
		t.Fatalf("unexpected backlinks response: %+v", resp)
	}
	bl := resp.Backlinks[0]
	if bl.TopicID != testAtlasTopicB || bl.TopicName != "Biology" || bl.SharedSources != 1 || !slices.Equal(bl.SharedTags, []string{"frontier"}) {
		t.Errorf("unexpected backlink entry: %+v", bl)
	}

	// Unknown topic or another owner -> 404.
	for _, tc := range []struct {
		path  string
		owner string
	}{
		{"/api/topics/" + testAtlasTopicX + "/backlinks", testAtlasOwner},
		{"/api/topics/not-a-uuid/backlinks", testAtlasOwner},
		{"/api/topics/" + testAtlasTopicA + "/backlinks", testOtherOwner},
	} {
		req = withAtlasUser(httptest.NewRequest(http.MethodGet, tc.path, nil), tc.owner)
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s (owner %s): status = %d, want 404", tc.path, tc.owner, rec.Code)
		}
	}

	// Nil atlas service -> 503.
	nilMux := newAtlasInteropMux(&atlasInteropHandler{})
	req = withAtlasUser(httptest.NewRequest(http.MethodGet, "/api/topics/"+testAtlasTopicA+"/backlinks", nil), testAtlasOwner)
	rec = httptest.NewRecorder()
	nilMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil atlas status = %d, want 503", rec.Code)
	}
}

func TestSniffCaptureEndpoint(t *testing.T) {
	mux := newAtlasInteropMux(&atlasInteropHandler{logger: zap.NewNop().Sugar()})

	// 1. JSON {"input": "..."} with bare DOI.
	req := withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/capture/sniff", strings.NewReader(`{"input":"10.1145/3591296"}`)), testAtlasOwner)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("doi sniff status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got interop.SniffResult
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode sniff: %v", err)
	}
	if got.Kind != interop.CaptureKindDOI || got.Normalized != "https://doi.org/10.1145/3591296" || got.ItemCount != 1 {
		t.Errorf("unexpected doi sniff: %+v", got)
	}

	// 2. JSON {"input": "..."} with versioned arXiv ID.
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/capture/sniff", strings.NewReader(`{"input":"2506.18096v2"}`)), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("arxiv sniff status = %d", rec.Code)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Kind != interop.CaptureKindArXiv || got.Normalized != "https://arxiv.org/abs/2506.18096" {
		t.Errorf("unexpected arxiv sniff: %+v", got)
	}

	// 3. Raw plain text question.
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/capture/sniff", strings.NewReader("What causes tail latency in LSM trees?")), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("question sniff status = %d", rec.Code)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Kind != interop.CaptureKindQuestion {
		t.Errorf("unexpected question sniff: %+v", got)
	}

	// 4. Empty body -> 400.
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/capture/sniff", strings.NewReader(`{"input":"   "}`)), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty input status = %d, want 400", rec.Code)
	}
}

func TestSyncZoteroEndpoint(t *testing.T) {
	zoteroCalls := 0
	zoteroStatus := http.StatusOK
	zoteroSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zoteroCalls++
		if zoteroStatus != http.StatusOK {
			w.WriteHeader(zoteroStatus)
			return
		}
		if r.URL.Path != "/users/777/collections/COLL1/items" {
			t.Errorf("unexpected zotero path: %s", r.URL.Path)
		}
		if r.Header.Get("Zotero-API-Version") != "3" || r.Header.Get("Zotero-API-Key") != "zk-123" {
			t.Errorf("unexpected zotero headers: ver=%q key=%q", r.Header.Get("Zotero-API-Version"), r.Header.Get("Zotero-API-Key"))
		}
		_, _ = w.Write([]byte(`{
			"items": [
				{"id": "1", "title": "New Paper", "DOI": "10.1145/3591296"},
				{"id": "2", "title": "Already Imported", "URL": "https://example.org/already-present"},
				{"id": "3", "title": "Offline Book"}
			]
		}`))
	}))
	defer zoteroSrv.Close()

	importer := &fakeSourceImporter{
		owner:    testAtlasOwner,
		topicID:  testAtlasTopicA,
		existing: []string{"https://example.org/already-present"},
	}
	h := &atlasInteropHandler{
		logger:   zap.NewNop().Sugar(),
		importer: importer,
		zotero:   &interop.ZoteroClient{BaseURL: zoteroSrv.URL, HTTPClient: zoteroSrv.Client()},
	}
	mux := newAtlasInteropMux(h)

	body := `{"user_id":"777","collection_key":"COLL1","api_key":"zk-123","limit":20}`

	// 1. Unauthorized owner is rejected BEFORE calling Zotero API.
	req := withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/sync/zotero", strings.NewReader(body)), testOtherOwner)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("other owner status = %d, want 404", rec.Code)
	}
	if zoteroCalls != 0 {
		t.Fatalf("zotero API called %d times for unauthorized owner, want 0", zoteroCalls)
	}

	// 2. Authorized sync fetches 3, imports 1, skips 2 (duplicate + no_valid_url).
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/sync/zotero", strings.NewReader(body)), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sync status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var resp zoteroSyncResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode sync response: %v", err)
	}
	if resp.Fetched != 3 || resp.Imported != 1 || resp.Skipped != 2 || len(resp.Items) != 3 {
		t.Fatalf("unexpected sync response: %+v", resp)
	}
	if len(importer.submitted) != 1 || importer.submitted[0].URL != "https://doi.org/10.1145/3591296" {
		t.Errorf("unexpected submitted sources: %+v", importer.submitted)
	}

	// 3. Missing user_id/group_id -> 400.
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/sync/zotero", strings.NewReader(`{}`)), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty sync request status = %d, want 400", rec.Code)
	}

	// 4. Upstream 404 -> 404; upstream 403 -> 502.
	zoteroStatus = http.StatusNotFound
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/sync/zotero", strings.NewReader(body)), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("upstream 404 status = %d, want 404", rec.Code)
	}

	zoteroStatus = http.StatusForbidden
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/sync/zotero", strings.NewReader(body)), testAtlasOwner)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("upstream 403 status = %d, want 502", rec.Code)
	}

	// 5. Nil importer -> 503.
	nilMux := newAtlasInteropMux(&atlasInteropHandler{})
	req = withAtlasUser(httptest.NewRequest(http.MethodPost, "/api/topics/"+testAtlasTopicA+"/sync/zotero", strings.NewReader(body)), testAtlasOwner)
	rec = httptest.NewRecorder()
	nilMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil importer status = %d, want 503", rec.Code)
	}
}
