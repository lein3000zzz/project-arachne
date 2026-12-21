package searchapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/brain"

	"github.com/google/uuid"
)

var _ BrainHierarchyService = (*brain.Service)(nil)

type fakeBrainHierarchyService struct {
	fakeBrainService
	hierarchy    brain.ThemeHierarchy
	overlaps     []brain.ThemeOverlap
	mergeRes     brain.MergeResult
	nestErr      error
	unnestErr    error
	mergeErr     error
	overlapsErr  error
	hierarchyErr error

	lastParentID uuid.UUID
	lastChildID  uuid.UUID
	lastRelation string
	lastTargetID uuid.UUID
	lastSourceID uuid.UUID
}

func (f *fakeBrainHierarchyService) GetHierarchy(_ context.Context, ownerID string) (brain.ThemeHierarchy, error) {
	f.lastOwner = ownerID
	if f.hierarchyErr != nil {
		return brain.ThemeHierarchy{}, f.hierarchyErr
	}
	return f.hierarchy, nil
}

func (f *fakeBrainHierarchyService) NestTheme(_ context.Context, ownerID string, parentID, childID uuid.UUID, relation string) error {
	f.lastOwner = ownerID
	f.lastParentID = parentID
	f.lastChildID = childID
	f.lastRelation = relation
	return f.nestErr
}

func (f *fakeBrainHierarchyService) UnnestTheme(_ context.Context, ownerID string, parentID, childID uuid.UUID) error {
	f.lastOwner = ownerID
	f.lastParentID = parentID
	f.lastChildID = childID
	return f.unnestErr
}

func (f *fakeBrainHierarchyService) MergeThemes(_ context.Context, ownerID string, targetID, sourceID uuid.UUID) (brain.MergeResult, error) {
	f.lastOwner = ownerID
	f.lastTargetID = targetID
	f.lastSourceID = sourceID
	if f.mergeErr != nil {
		return brain.MergeResult{}, f.mergeErr
	}
	return f.mergeRes, nil
}

func (f *fakeBrainHierarchyService) SuggestOverlaps(_ context.Context, ownerID string, topicID uuid.UUID) ([]brain.ThemeOverlap, error) {
	f.lastOwner = ownerID
	f.lastTopicID = topicID
	if f.overlapsErr != nil {
		return nil, f.overlapsErr
	}
	return f.overlaps, nil
}

func TestBrainHierarchyEndpoints(t *testing.T) {
	parentID := uuid.MustParse(tid(101))
	childID := uuid.MustParse(tid(102))
	now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)

	svc := &fakeBrainHierarchyService{
		hierarchy: brain.ThemeHierarchy{
			Topics: []brain.TopicSummary{
				{ID: parentID, Name: "AI Systems", Slug: "ai-systems", UpdatedAt: now},
				{ID: childID, Name: "Mechanistic Interpretability", Slug: "mech-interp", UpdatedAt: now},
			},
			Relations: []brain.ThemeRelation{
				{ParentID: parentID, ChildID: childID, Relation: brain.RelationContains, CreatedAt: now},
			},
			Roots:            []uuid.UUID{parentID},
			ChildrenByParent: map[string][]uuid.UUID{parentID.String(): {childID}},
			ParentsByChild:   map[string][]uuid.UUID{childID.String(): {parentID}},
		},
		overlaps: []brain.ThemeOverlap{
			{
				OtherTopicID:  parentID,
				OtherName:     "AI Systems",
				Action:        brain.OverlapNestUnder,
				Score:         0.78,
				SharedTags:    []string{"ai"},
				SharedSources: 2,
				Reason:        "broader parent theme; 2 shared sources",
			},
		},
		mergeRes: brain.MergeResult{
			TargetID:       parentID,
			MergedSourceID: childID,
			TargetName:     "AI Systems",
			MovedSources:   3,
			MovedPages:     5,
			MovedThreads:   1,
			MovedConcepts:  4,
			Tags:           []string{"ai", "interpretability"},
		},
	}

	h := newTestHandler(Services{Brain: svc}, testConfig())

	t.Run("GET /api/brain/hierarchy", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/brain/hierarchy", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var got brain.ThemeHierarchy
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(got.Topics) != 2 || len(got.Relations) != 1 || len(got.Roots) != 1 {
			t.Fatalf("unexpected hierarchy: %+v", got)
		}
		if svc.lastOwner != testUser.ID {
			t.Fatalf("owner=%q want %q", svc.lastOwner, testUser.ID)
		}
	})

	t.Run("POST /api/brain/themes/nest success and error mapping", func(t *testing.T) {
		body := `{"parent_id":"` + parentID.String() + `","child_id":"` + childID.String() + `","relation":"related"}`
		req := httptest.NewRequest(http.MethodPost, "/api/brain/themes/nest", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp["ok"] != true || resp["relation"] != "related" || resp["parent_id"] != parentID.String() || resp["child_id"] != childID.String() {
			t.Fatalf("unexpected nest response: %+v", resp)
		}

		// Self-link returns 400.
		selfReq := httptest.NewRequest(http.MethodPost, "/api/brain/themes/nest",
			strings.NewReader(`{"parent_id":"`+parentID.String()+`","child_id":"`+parentID.String()+`"}`))
		selfReq.Header.Set("Authorization", "Bearer "+testToken)
		selfRec := httptest.NewRecorder()
		h.ServeHTTP(selfRec, selfReq)
		if selfRec.Code != http.StatusBadRequest {
			t.Fatalf("self-link status=%d want 400 body=%s", selfRec.Code, selfRec.Body.String())
		}

		// Invalid UUID returns 400.
		badReq := httptest.NewRequest(http.MethodPost, "/api/brain/themes/nest",
			strings.NewReader(`{"parent_id":"not-a-uuid","child_id":"`+childID.String()+`"}`))
		badReq.Header.Set("Authorization", "Bearer "+testToken)
		badRec := httptest.NewRecorder()
		h.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("invalid uuid status=%d want 400", badRec.Code)
		}

		// Cycle error returns 409.
		svc.nestErr = brain.ErrCycle
		cycReq := httptest.NewRequest(http.MethodPost, "/api/brain/themes/nest", strings.NewReader(body))
		cycReq.Header.Set("Authorization", "Bearer "+testToken)
		cycRec := httptest.NewRecorder()
		h.ServeHTTP(cycRec, cycReq)
		if cycRec.Code != http.StatusConflict {
			t.Fatalf("cycle status=%d want 409 body=%s", cycRec.Code, cycRec.Body.String())
		}

		// NotFound error returns 404.
		svc.nestErr = brain.ErrNotFound
		nfReq := httptest.NewRequest(http.MethodPost, "/api/brain/themes/nest", strings.NewReader(body))
		nfReq.Header.Set("Authorization", "Bearer "+testToken)
		nfRec := httptest.NewRecorder()
		h.ServeHTTP(nfRec, nfReq)
		if nfRec.Code != http.StatusNotFound {
			t.Fatalf("not found status=%d want 404 body=%s", nfRec.Code, nfRec.Body.String())
		}
		svc.nestErr = nil
	})

	t.Run("DELETE /api/brain/themes/nest query and body", func(t *testing.T) {
		reqQ := httptest.NewRequest(http.MethodDelete, "/api/brain/themes/nest?parent_id="+parentID.String()+"&child_id="+childID.String(), nil)
		reqQ.Header.Set("Authorization", "Bearer "+testToken)
		recQ := httptest.NewRecorder()
		h.ServeHTTP(recQ, reqQ)
		if recQ.Code != http.StatusNoContent {
			t.Fatalf("query delete status=%d body=%s", recQ.Code, recQ.Body.String())
		}

		reqB := httptest.NewRequest(http.MethodDelete, "/api/brain/themes/nest",
			strings.NewReader(`{"parent_id":"`+parentID.String()+`","child_id":"`+childID.String()+`"}`))
		reqB.Header.Set("Authorization", "Bearer "+testToken)
		recB := httptest.NewRecorder()
		h.ServeHTTP(recB, reqB)
		if recB.Code != http.StatusNoContent {
			t.Fatalf("body delete status=%d body=%s", recB.Code, recB.Body.String())
		}
	})

	t.Run("POST /api/brain/themes/merge", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/brain/themes/merge",
			strings.NewReader(`{"target_id":"`+parentID.String()+`","source_id":"`+childID.String()+`"}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("merge status=%d body=%s", rec.Code, rec.Body.String())
		}
		var got brain.MergeResult
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode merge: %v", err)
		}
		if got.TargetID != parentID || got.MergedSourceID != childID || got.MovedConcepts != 4 {
			t.Fatalf("unexpected merge result: %+v", got)
		}
	})

	t.Run("GET /api/brain/topics/{id}/overlaps", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/brain/topics/"+childID.String()+"/overlaps", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("overlaps status=%d body=%s", rec.Code, rec.Body.String())
		}
		var got struct {
			TopicID  string               `json:"topic_id"`
			Overlaps []brain.ThemeOverlap `json:"overlaps"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode overlaps: %v", err)
		}
		if got.TopicID != childID.String() || len(got.Overlaps) != 1 || got.Overlaps[0].Action != brain.OverlapNestUnder {
			t.Fatalf("unexpected overlaps: %+v", got)
		}
	})
}

func TestBrainHierarchyUnavailableWithoutOptionalInterface(t *testing.T) {
	// fakeBrainService does not implement BrainHierarchyService -> endpoints must return 503.
	h := newTestHandler(Services{Brain: &fakeBrainService{}}, testConfig())

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/brain/hierarchy", ""},
		{http.MethodPost, "/api/brain/themes/nest", `{}`},
		{http.MethodDelete, "/api/brain/themes/nest", ""},
		{http.MethodPost, "/api/brain/themes/merge", `{}`},
		{http.MethodGet, "/api/brain/topics/" + tid(1) + "/overlaps", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: status=%d want 503", tc.method, tc.path, rec.Code)
		}
	}
}
