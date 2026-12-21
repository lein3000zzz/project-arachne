package searchapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/atlas"
	"web-crawler/internal/auth"
	"web-crawler/internal/brain"
	"web-crawler/internal/interop"
	"web-crawler/internal/knowledge"
	"web-crawler/internal/labs"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	atlasTimeout         = 30 * time.Second
	maxZoteroImportBytes = 4 << 20
)

// AtlasService provides the whole-brain graph and snapshot for an owner.
type AtlasService interface {
	Graph(ctx context.Context, ownerID string, filter atlas.AtlasFilter) (atlas.AtlasGraph, error)
	Snapshot(ctx context.Context, ownerID string) (atlas.AtlasSnapshot, error)
}

// SourceImporter verifies topic ownership and submits imported URLs to a topic.
// LabService satisfies this interface directly.
type SourceImporter interface {
	Get(ctx context.Context, ownerID, topicID string) (labs.Detail, error)
	AddSources(ctx context.Context, ownerID, topicID string, sources []labs.SourceRequest) (labs.Detail, error)
}

// ZoteroFetcher pulls bibliographic items from the Zotero Web API v3.
type ZoteroFetcher interface {
	FetchItems(ctx context.Context, req interop.ZoteroSyncRequest) ([]interop.ZoteroItem, error)
}

type atlasInteropHandler struct {
	logger    *zap.SugaredLogger
	atlas     AtlasService
	importer  SourceImporter
	zotero    ZoteroFetcher
	knowledge KnowledgeService
	now       func() time.Time
}

func (h *atlasInteropHandler) zoteroClient() ZoteroFetcher {
	if h.zotero != nil {
		return h.zotero
	}
	return &interop.ZoteroClient{}
}

func (h *atlasInteropHandler) log() *zap.SugaredLogger {
	if h.logger != nil {
		return h.logger
	}
	return zap.NewNop().Sugar()
}

func (h *atlasInteropHandler) clock() time.Time {
	if h.now != nil {
		return h.now().UTC()
	}
	return time.Now().UTC()
}

// atlasGraph serves GET /api/atlas/graph?include=&exclude=&include_tags=&exclude_tags=&match=any|all.
func (h *atlasInteropHandler) atlasGraph(w http.ResponseWriter, r *http.Request) {
	if h.atlas == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "atlas is not available on this server"})
		return
	}

	q := r.URL.Query()
	include, err := parseCommaUUIDs(q.Get("include"), "include")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}
	exclude, err := parseCommaUUIDs(q.Get("exclude"), "exclude")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	filter, err := (atlas.AtlasFilter{
		Include:     include,
		Exclude:     exclude,
		IncludeTags: parseCommaTags(q.Get("include_tags")),
		ExcludeTags: parseCommaTags(q.Get("exclude_tags")),
		Match:       q.Get("match"),
	}).Normalize()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), atlasTimeout)
	defer cancel()

	graph, err := h.atlas.Graph(ctx, user.ID, filter)
	if err != nil {
		if errors.Is(err, atlas.ErrInvalid) {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
			return
		}
		h.log().Errorw("Atlas graph query failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "failed to build atlas graph"})
		return
	}

	writeJSON(w, http.StatusOK, graph)
}

// exportObsidian serves GET /api/export/obsidian?topic=<uuid>.
func (h *atlasInteropHandler) exportObsidian(w http.ResponseWriter, r *http.Request) {
	if h.atlas == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "atlas is not available on this server"})
		return
	}

	topicID, ok := optionalID(strings.TrimSpace(r.URL.Query().Get("topic")))
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "topic must be a valid UUID"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), atlasTimeout)
	defer cancel()

	snap, graph, status, msg := h.loadFilteredExport(ctx, user.ID, topicID)
	if status != 0 {
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	input := interop.VaultInputFromAtlas(snap, graph, h.clock())
	input.Concepts = h.loadVaultConcepts(ctx, user.ID, topicID)
	raw, err := interop.BuildObsidianVault(input)
	if err != nil {
		h.log().Errorw("Failed to build Obsidian vault", "error", err)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "failed to build obsidian vault"})
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="arachne-obsidian-vault.zip"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// exportZotero serves GET /api/export/zotero?format=csljson|bib&topic=<uuid>.
func (h *atlasInteropHandler) exportZotero(w http.ResponseWriter, r *http.Request) {
	if h.atlas == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "atlas is not available on this server"})
		return
	}

	q := r.URL.Query()
	format := strings.ToLower(strings.TrimSpace(q.Get("format")))
	if format == "" {
		format = interop.FormatCSLJSON
	}
	if format == "bibtex" {
		format = "bib"
	}
	if format != interop.FormatCSLJSON && format != "bib" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "format must be csljson or bib"})
		return
	}

	topicID, ok := optionalID(strings.TrimSpace(q.Get("topic")))
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "topic must be a valid UUID"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), atlasTimeout)
	defer cancel()

	snap, graph, status, msg := h.loadFilteredExport(ctx, user.ID, topicID)
	if status != 0 {
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	items := interop.ZoteroItemsFromAtlas(snap, graph)

	switch format {
	case interop.FormatCSLJSON:
		raw, err := interop.ExportCSLJSON(items)
		if err != nil {
			h.log().Errorw("Failed to export CSL-JSON", "error", err)
			writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "failed to export zotero csl-json"})
			return
		}
		w.Header().Set("Content-Type", "application/vnd.citationstyles.csl+json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="arachne-library.json"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	case "bib":
		bib := interop.ExportBibTeX(items)
		w.Header().Set("Content-Type", "text/x-bibtex; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="arachne-library.bib"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(bib)))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, bib)
	}
}

type zoteroImportItemResult struct {
	Title   string `json:"title"`
	URL     string `json:"url,omitempty"`
	DOI     string `json:"doi,omitempty"`
	CiteKey string `json:"citekey,omitempty"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
}

type zoteroImportResponse struct {
	Format   string                   `json:"format"`
	Parsed   int                      `json:"parsed"`
	Imported int                      `json:"imported"`
	Skipped  int                      `json:"skipped"`
	Items    []zoteroImportItemResult `json:"items"`
}

type zoteroSyncResponse struct {
	Fetched  int                      `json:"fetched"`
	Imported int                      `json:"imported"`
	Skipped  int                      `json:"skipped"`
	Items    []zoteroImportItemResult `json:"items"`
}

type topicBacklinksResponse struct {
	TopicID   string                `json:"topic_id"`
	Backlinks []atlas.TopicBacklink `json:"backlinks"`
}

// topicBacklinks serves GET /api/topics/{id}/backlinks.
func (h *atlasInteropHandler) topicBacklinks(w http.ResponseWriter, r *http.Request) {
	if h.atlas == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "atlas is not available on this server"})
		return
	}

	topicID, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}
	topicUUID, err := uuid.Parse(topicID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), atlasTimeout)
	defer cancel()

	graph, err := h.atlas.Graph(ctx, user.ID, atlas.AtlasFilter{})
	if err != nil {
		h.log().Errorw("Atlas backlinks query failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "failed to compute topic backlinks"})
		return
	}

	found := false
	for _, n := range graph.Nodes {
		if n.Kind == atlas.NodeTopic && strings.EqualFold(n.TopicID, topicID) {
			found = true
			break
		}
	}
	if !found {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	backlinks := atlas.BacklinksForTopic(graph, topicUUID)
	if backlinks == nil {
		backlinks = []atlas.TopicBacklink{}
	}

	writeJSON(w, http.StatusOK, topicBacklinksResponse{
		TopicID:   topicID,
		Backlinks: backlinks,
	})
}

// sniffCapture serves POST /api/capture/sniff.
func (h *atlasInteropHandler) sniffCapture(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxZoteroImportBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Error: "capture payload exceeds maximum allowed size"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "input is required"})
		return
	}

	input := string(trimmed)
	if trimmed[0] == '{' {
		var req struct {
			Input *string `json:"input"`
			Text  *string `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &req); err == nil && (req.Input != nil || req.Text != nil) {
			if req.Input != nil {
				input = *req.Input
			} else {
				input = *req.Text
			}
		}
	}

	if strings.TrimSpace(input) == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "input is required"})
		return
	}

	writeJSON(w, http.StatusOK, interop.SniffCapture(input))
}

// syncZotero serves POST /api/topics/{id}/sync/zotero.
func (h *atlasInteropHandler) syncZotero(w http.ResponseWriter, r *http.Request) {
	if h.importer == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "zotero sync is not available on this server"})
		return
	}

	topicID, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxZoteroImportBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Error: "sync request exceeds maximum allowed size"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	var syncReq interop.ZoteroSyncRequest
	if err := json.Unmarshal(bytes.TrimSpace(raw), &syncReq); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "invalid JSON request body"})
		return
	}

	if strings.TrimSpace(syncReq.UserID) == "" && strings.TrimSpace(syncReq.GroupID) == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "user_id or group_id is required"})
		return
	}
	if strings.TrimSpace(syncReq.UserID) != "" && strings.TrimSpace(syncReq.GroupID) != "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "specify either user_id or group_id, not both"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), atlasTimeout)
	defer cancel()

	// Verify topic ownership before calling the remote Zotero API.
	detail, err := h.importer.Get(ctx, user.ID, topicID)
	if err != nil {
		status, msg := labFailure(h.log(), err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	fetchedItems, err := h.zoteroClient().FetchItems(ctx, syncReq)
	if err != nil {
		switch {
		case errors.Is(err, interop.ErrInvalidZoteroSync):
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		case errors.Is(err, interop.ErrZoteroNotFound):
			writeJSON(w, http.StatusNotFound, errorResponse{Error: err.Error()})
		case errors.Is(err, interop.ErrZoteroRateLimit):
			writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: err.Error()})
		case errors.Is(err, interop.ErrZoteroAuth):
			writeJSON(w, http.StatusBadGateway, errorResponse{Error: err.Error()})
		default:
			h.log().Warnw("Zotero API sync failed", "topic_id", topicID, "error", err)
			writeJSON(w, http.StatusBadGateway, errorResponse{Error: "failed to fetch items from zotero"})
		}
		return
	}

	imported, skipped, results, status, msg := h.importZoteroItems(ctx, user.ID, topicID, detail, fetchedItems)
	if status != 0 {
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusOK, zoteroSyncResponse{
		Fetched:  len(fetchedItems),
		Imported: imported,
		Skipped:  skipped,
		Items:    results,
	})
}

// importZotero serves POST /api/topics/{id}/import/zotero.
func (h *atlasInteropHandler) importZotero(w http.ResponseWriter, r *http.Request) {
	if h.importer == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "zotero import is not available on this server"})
		return
	}

	topicID, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: labs.ErrNotFound.Error()})
		return
	}

	rawBody, err := readZoteroPayload(w, r)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorResponse{Error: "import payload exceeds maximum allowed size"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), atlasTimeout)
	defer cancel()

	// Verify topic ownership before parsing or submitting sources.
	detail, err := h.importer.Get(ctx, user.ID, topicID)
	if err != nil {
		status, msg := labFailure(h.log(), err)
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	parsedItems, format, err := interop.ParseZoteroAuto(rawBody)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	imported, skipped, results, status, msg := h.importZoteroItems(ctx, user.ID, topicID, detail, parsedItems)
	if status != 0 {
		writeJSON(w, status, errorResponse{Error: msg})
		return
	}

	writeJSON(w, http.StatusOK, zoteroImportResponse{
		Format:   format,
		Parsed:   len(parsedItems),
		Imported: imported,
		Skipped:  skipped,
		Items:    results,
	})
}

func (h *atlasInteropHandler) importZoteroItems(
	ctx context.Context,
	ownerID, topicID string,
	detail labs.Detail,
	items []interop.ZoteroItem,
) (int, int, []zoteroImportItemResult, int, string) {
	existing := make(map[string]bool, len(detail.Sources))
	for _, s := range detail.Sources {
		if u := strings.TrimSpace(s.Source.URL); u != "" {
			existing[u] = true
		}
	}

	results := make([]zoteroImportItemResult, 0, len(items))
	var imported, skipped int

	for _, item := range items {
		resolvedURL := interop.ResolveItemURL(item)
		entry := zoteroImportItemResult{
			Title:   item.Title,
			URL:     resolvedURL,
			DOI:     item.DOI,
			CiteKey: item.CiteKey,
		}

		if resolvedURL == "" {
			entry.Status = "skipped"
			entry.Reason = "no_valid_url"
			skipped++
			results = append(results, entry)
			continue
		}

		if existing[resolvedURL] {
			entry.Status = "skipped"
			entry.Reason = "duplicate"
			skipped++
			results = append(results, entry)
			continue
		}

		_, err := h.importer.AddSources(ctx, ownerID, topicID, []labs.SourceRequest{
			{URL: resolvedURL, Scope: labs.ScopePage},
		})
		if err != nil {
			switch {
			case errors.Is(err, labs.ErrSourceExists):
				existing[resolvedURL] = true
				entry.Status = "skipped"
				entry.Reason = "duplicate"
				skipped++
				results = append(results, entry)
				continue
			case errors.Is(err, labs.ErrInvalid):
				entry.Status = "skipped"
				entry.Reason = "invalid_url"
				skipped++
				results = append(results, entry)
				continue
			default:
				status, msg := labFailure(h.log(), err)
				return 0, 0, nil, status, msg
			}
		}

		existing[resolvedURL] = true
		entry.Status = "imported"
		imported++
		results = append(results, entry)
	}

	return imported, skipped, results, 0, ""
}

func (h *atlasInteropHandler) loadFilteredExport(ctx context.Context, ownerID, topicID string) (atlas.AtlasSnapshot, atlas.AtlasGraph, int, string) {
	snap, err := h.atlas.Snapshot(ctx, ownerID)
	if err != nil {
		h.log().Errorw("Failed to load atlas snapshot for export", "error", err)
		return atlas.AtlasSnapshot{}, atlas.AtlasGraph{}, http.StatusInternalServerError, "failed to load atlas data"
	}

	var filter atlas.AtlasFilter
	if topicID != "" {
		found := false
		for _, t := range snap.Topics {
			if strings.EqualFold(strings.TrimSpace(t.ID), topicID) {
				found = true
				break
			}
		}
		if !found {
			return atlas.AtlasSnapshot{}, atlas.AtlasGraph{}, http.StatusNotFound, labs.ErrNotFound.Error()
		}
		filter = atlas.AtlasFilter{
			Include: []string{topicID},
			Match:   atlas.MatchAny,
		}
	}

	graph := atlas.BuildAtlas(snap, filter)
	return snap, graph, 0, ""
}

func (h *atlasInteropHandler) loadVaultConcepts(ctx context.Context, ownerID, topicID string) []interop.VaultConcept {
	if h.knowledge == nil {
		return nil
	}

	concepts, err := h.knowledge.ListConcepts(ctx, ownerID, knowledge.ListFilter{TopicID: topicID})
	if err != nil {
		h.log().Warnw("Failed to load concepts for Obsidian export", "error", err)
		return nil
	}
	if len(concepts) == 0 {
		return nil
	}

	edges, err := h.knowledge.ListEdges(ctx, ownerID)
	if err != nil {
		h.log().Warnw("Failed to load concept edges for Obsidian export", "error", err)
		edges = nil
	}

	return interop.VaultConceptsFromKnowledge(concepts, edges)
}

func readZoteroPayload(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxZoteroImportBytes))
	if err != nil {
		return nil, err
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, interop.ErrEmptyImport
	}

	// Unwrap {"content": "..."} while leaving CSL-JSON {"items": [...]} intact.
	if trimmed[0] == '{' {
		var envelope struct {
			Content *string `json:"content"`
		}
		if err := json.Unmarshal(trimmed, &envelope); err == nil && envelope.Content != nil {
			inner := strings.TrimSpace(*envelope.Content)
			if inner == "" {
				return nil, interop.ErrEmptyImport
			}
			return []byte(inner), nil
		}
	}

	return trimmed, nil
}

func parseCommaUUIDs(raw, param string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}

	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, ok := parseID(part)
		if !ok {
			return nil, fmt.Errorf("%s must contain valid UUIDs separated by commas", param)
		}
		out = append(out, id)
	}
	return out, nil
}

func parseCommaTags(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	return brain.NormalizeTags(strings.Split(raw, ","))
}
