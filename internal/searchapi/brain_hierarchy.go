package searchapi

import (
	"context"
	"net/http"
	"strings"
	"web-crawler/internal/auth"
	"web-crawler/internal/brain"

	"github.com/google/uuid"
)

// BrainHierarchyService is an optional extension of BrainService implemented by
// *brain.Service for theme DAG relations, lossless merges, and overlap detection.
type BrainHierarchyService interface {
	GetHierarchy(ctx context.Context, ownerID string) (brain.ThemeHierarchy, error)
	NestTheme(ctx context.Context, ownerID string, parentID, childID uuid.UUID, relation string) error
	UnnestTheme(ctx context.Context, ownerID string, parentID, childID uuid.UUID) error
	MergeThemes(ctx context.Context, ownerID string, targetID, sourceID uuid.UUID) (brain.MergeResult, error)
	SuggestOverlaps(ctx context.Context, ownerID string, topicID uuid.UUID) ([]brain.ThemeOverlap, error)
}

type brainNestThemeRequest struct {
	ParentID string `json:"parent_id"`
	ChildID  string `json:"child_id"`
	Relation string `json:"relation,omitempty"`
}

type brainUnnestThemeRequest struct {
	ParentID string `json:"parent_id"`
	ChildID  string `json:"child_id"`
}

type brainMergeThemesRequest struct {
	TargetID string `json:"target_id"`
	SourceID string `json:"source_id"`
}

func (h *brainHandler) resolveHierarchy() BrainHierarchyService {
	if h.hierarchy != nil {
		return h.hierarchy
	}
	if hs, ok := h.service.(BrainHierarchyService); ok {
		return hs
	}
	return nil
}

func (h *brainHandler) getHierarchy(w http.ResponseWriter, r *http.Request) {
	hs := h.resolveHierarchy()
	if hs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "theme hierarchy is not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	hierarchy, err := hs.GetHierarchy(ctx, user.ID)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	if hierarchy.Topics == nil {
		hierarchy.Topics = []brain.TopicSummary{}
	}
	if hierarchy.Relations == nil {
		hierarchy.Relations = []brain.ThemeRelation{}
	}
	if hierarchy.Roots == nil {
		hierarchy.Roots = []uuid.UUID{}
	}
	if hierarchy.ChildrenByParent == nil {
		hierarchy.ChildrenByParent = map[string][]uuid.UUID{}
	}
	if hierarchy.ParentsByChild == nil {
		hierarchy.ParentsByChild = map[string][]uuid.UUID{}
	}

	writeJSON(w, http.StatusOK, hierarchy)
}

func (h *brainHandler) nestTheme(w http.ResponseWriter, r *http.Request) {
	hs := h.resolveHierarchy()
	if hs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "theme hierarchy is not available"})
		return
	}

	var body brainNestThemeRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {parent_id, child_id, relation?}", maxBrainBodyBytes) {
		return
	}

	parentID, ok := parseTopicUUID(body.ParentID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "parent_id must be a valid UUID"})
		return
	}
	childID, ok := parseTopicUUID(body.ChildID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "child_id must be a valid UUID"})
		return
	}
	if parentID == childID {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "parent_id and child_id must differ"})
		return
	}

	relation, err := brain.NormalizeRelation(body.Relation)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	if err := hs.NestTheme(ctx, user.ID, parentID, childID, relation); err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"parent_id": parentID,
		"child_id":  childID,
		"relation":  relation,
	})
}

func (h *brainHandler) unnestTheme(w http.ResponseWriter, r *http.Request) {
	hs := h.resolveHierarchy()
	if hs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "theme hierarchy is not available"})
		return
	}

	parentRaw := strings.TrimSpace(r.URL.Query().Get("parent_id"))
	childRaw := strings.TrimSpace(r.URL.Query().Get("child_id"))

	if parentRaw == "" || childRaw == "" {
		var body brainUnnestThemeRequest
		if !decodeBodyLimit(w, r, &body, "parent_id and child_id query params or JSON body {parent_id, child_id} are required", maxBrainBodyBytes) {
			return
		}
		if parentRaw == "" {
			parentRaw = strings.TrimSpace(body.ParentID)
		}
		if childRaw == "" {
			childRaw = strings.TrimSpace(body.ChildID)
		}
	}

	parentID, ok := parseTopicUUID(parentRaw)
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "parent_id must be a valid UUID"})
		return
	}
	childID, ok := parseTopicUUID(childRaw)
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "child_id must be a valid UUID"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	if err := hs.UnnestTheme(ctx, user.ID, parentID, childID); err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *brainHandler) mergeThemes(w http.ResponseWriter, r *http.Request) {
	hs := h.resolveHierarchy()
	if hs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "theme hierarchy is not available"})
		return
	}

	var body brainMergeThemesRequest
	if !decodeBodyLimit(w, r, &body, "body must be JSON: {target_id, source_id}", maxBrainBodyBytes) {
		return
	}

	targetID, ok := parseTopicUUID(body.TargetID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "target_id must be a valid UUID"})
		return
	}
	sourceID, ok := parseTopicUUID(body.SourceID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "source_id must be a valid UUID"})
		return
	}
	if targetID == sourceID {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "cannot merge a theme into itself"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	res, err := hs.MergeThemes(ctx, user.ID, targetID, sourceID)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}
	if res.Tags == nil {
		res.Tags = []string{}
	}

	writeJSON(w, http.StatusOK, res)
}

func (h *brainHandler) topicOverlaps(w http.ResponseWriter, r *http.Request) {
	hs := h.resolveHierarchy()
	if hs == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "theme hierarchy is not available"})
		return
	}

	topicID, ok := parseTopicUUID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: brain.ErrNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), h.reqTimeout())
	defer cancel()

	overlaps, err := hs.SuggestOverlaps(ctx, user.ID, topicID)
	if err != nil {
		status, message := h.brainFailure(err)
		writeJSON(w, status, errorResponse{Error: message})
		return
	}
	if overlaps == nil {
		overlaps = []brain.ThemeOverlap{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"topic_id": topicID.String(),
		"overlaps": overlaps,
	})
}
