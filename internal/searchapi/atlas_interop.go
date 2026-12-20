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
	"web-crawler/internal/labs"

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

type atlasInteropHandler struct {
	logger   *zap.SugaredLogger
	atlas    AtlasService
	importer SourceImporter
	now      func() time.Time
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

	existing := make(map[string]bool, len(detail.Sources))
	for _, s := range detail.Sources {
		if u := strings.TrimSpace(s.Source.URL); u != "" {
			existing[u] = true
		}
	}

	resp := zoteroImportResponse{
		Format: format,
		Parsed: len(parsedItems),
		Items:  make([]zoteroImportItemResult, 0, len(parsedItems)),
	}

	for _, item := range parsedItems {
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
			resp.Skipped++
			resp.Items = append(resp.Items, entry)
			continue
		}

		if existing[resolvedURL] {
			entry.Status = "skipped"
			entry.Reason = "duplicate"
			resp.Skipped++
			resp.Items = append(resp.Items, entry)
			continue
		}

		_, err := h.importer.AddSources(ctx, user.ID, topicID, []labs.SourceRequest{
			{URL: resolvedURL, Scope: labs.ScopePage},
		})
		if err != nil {
			switch {
			case errors.Is(err, labs.ErrSourceExists):
				existing[resolvedURL] = true
				entry.Status = "skipped"
				entry.Reason = "duplicate"
				resp.Skipped++
				resp.Items = append(resp.Items, entry)
				continue
			case errors.Is(err, labs.ErrInvalid):
				entry.Status = "skipped"
				entry.Reason = "invalid_url"
				resp.Skipped++
				resp.Items = append(resp.Items, entry)
				continue
			default:
				status, msg := labFailure(h.log(), err)
				writeJSON(w, status, errorResponse{Error: msg})
				return
			}
		}

		existing[resolvedURL] = true
		entry.Status = "imported"
		resp.Imported++
		resp.Items = append(resp.Items, entry)
	}

	writeJSON(w, http.StatusOK, resp)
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
