package searchapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/atlas"
	"web-crawler/internal/knowledge"
)

var _ KnowledgeService = (*knowledge.Service)(nil)

type fakeKnowledgeService struct {
	concepts        []knowledge.Concept
	conceptDetail   knowledge.ConceptDetail
	createdConcept  knowledge.Concept
	updatedConcept  knowledge.Concept
	createdEdge     knowledge.Edge
	edges           []knowledge.Edge
	bootstrapRes    knowledge.BootstrapResult
	crystallized    knowledge.Concept
	bridges         []knowledge.HiddenBridge
	pathRes         knowledge.PathResult
	overviewRes     knowledge.Overview
	ideasRes        knowledge.IdeasGraph

	err             error
	createErr       error
	getErr          error
	updateErr       error
	deleteErr       error
	edgeErr         error
	deleteEdgeErr   error
	bootstrapErr    error
	crystallizeErr  error
	hiddenErr       error
	pathErr         error
	overviewErr     error
	ideasErr        error

	lastOwner       string
	lastFilter      knowledge.ListFilter
	lastConceptID   string
	lastEdgeID      string
	lastTopicID     string
	lastThreadID    string
	lastTurnID      string
	lastHiddenLimit int
	lastFromID      string
	lastToID        string
	lastInput       knowledge.ConceptInput
	lastUpdate      knowledge.ConceptUpdate
	lastEdgeInput   knowledge.EdgeInput
}

func (f *fakeKnowledgeService) CreateConcept(_ context.Context, ownerID string, in knowledge.ConceptInput) (knowledge.Concept, error) {
	f.lastOwner = ownerID
	f.lastInput = in
	if f.createErr != nil {
		return knowledge.Concept{}, f.createErr
	}
	if f.err != nil {
		return knowledge.Concept{}, f.err
	}
	return f.createdConcept, nil
}

func (f *fakeKnowledgeService) UpdateConcept(_ context.Context, ownerID, conceptID string, upd knowledge.ConceptUpdate) (knowledge.Concept, error) {
	f.lastOwner = ownerID
	f.lastConceptID = conceptID
	f.lastUpdate = upd
	if f.updateErr != nil {
		return knowledge.Concept{}, f.updateErr
	}
	if f.err != nil {
		return knowledge.Concept{}, f.err
	}
	return f.updatedConcept, nil
}

func (f *fakeKnowledgeService) GetConcept(_ context.Context, ownerID, conceptID string) (knowledge.Concept, error) {
	f.lastOwner = ownerID
	f.lastConceptID = conceptID
	if f.getErr != nil {
		return knowledge.Concept{}, f.getErr
	}
	if f.err != nil {
		return knowledge.Concept{}, f.err
	}
	return f.conceptDetail.Concept, nil
}

func (f *fakeKnowledgeService) GetConceptDetail(_ context.Context, ownerID, conceptID string) (knowledge.ConceptDetail, error) {
	f.lastOwner = ownerID
	f.lastConceptID = conceptID
	if f.getErr != nil {
		return knowledge.ConceptDetail{}, f.getErr
	}
	if f.err != nil {
		return knowledge.ConceptDetail{}, f.err
	}
	return f.conceptDetail, nil
}

func (f *fakeKnowledgeService) ListConcepts(_ context.Context, ownerID string, filter knowledge.ListFilter) ([]knowledge.Concept, error) {
	f.lastOwner = ownerID
	f.lastFilter = filter
	if f.err != nil {
		return nil, f.err
	}
	return f.concepts, nil
}

func (f *fakeKnowledgeService) DeleteConcept(_ context.Context, ownerID, conceptID string) error {
	f.lastOwner = ownerID
	f.lastConceptID = conceptID
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.err
}

func (f *fakeKnowledgeService) CreateEdge(_ context.Context, ownerID string, in knowledge.EdgeInput) (knowledge.Edge, error) {
	f.lastOwner = ownerID
	f.lastEdgeInput = in
	if f.edgeErr != nil {
		return knowledge.Edge{}, f.edgeErr
	}
	if f.err != nil {
		return knowledge.Edge{}, f.err
	}
	return f.createdEdge, nil
}

func (f *fakeKnowledgeService) ListEdges(_ context.Context, ownerID string) ([]knowledge.Edge, error) {
	f.lastOwner = ownerID
	if f.err != nil {
		return nil, f.err
	}
	return f.edges, nil
}

func (f *fakeKnowledgeService) DeleteEdge(_ context.Context, ownerID, edgeID string) error {
	f.lastOwner = ownerID
	f.lastEdgeID = edgeID
	if f.deleteEdgeErr != nil {
		return f.deleteEdgeErr
	}
	return f.err
}

func (f *fakeKnowledgeService) BootstrapFromFacts(_ context.Context, ownerID, topicID string) (knowledge.BootstrapResult, error) {
	f.lastOwner = ownerID
	f.lastTopicID = topicID
	if f.bootstrapErr != nil {
		return knowledge.BootstrapResult{}, f.bootstrapErr
	}
	if f.err != nil {
		return knowledge.BootstrapResult{}, f.err
	}
	return f.bootstrapRes, nil
}

func (f *fakeKnowledgeService) CrystallizeTurn(_ context.Context, ownerID, threadID, turnID string) (knowledge.Concept, error) {
	f.lastOwner = ownerID
	f.lastThreadID = threadID
	f.lastTurnID = turnID
	if f.crystallizeErr != nil {
		return knowledge.Concept{}, f.crystallizeErr
	}
	if f.err != nil {
		return knowledge.Concept{}, f.err
	}
	return f.crystallized, nil
}

func (f *fakeKnowledgeService) HiddenBridges(_ context.Context, ownerID string, maxResults int) ([]knowledge.HiddenBridge, error) {
	f.lastOwner = ownerID
	f.lastHiddenLimit = maxResults
	if f.hiddenErr != nil {
		return nil, f.hiddenErr
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.bridges, nil
}

func (f *fakeKnowledgeService) FindPath(_ context.Context, ownerID, fromID, toID string) (knowledge.PathResult, error) {
	f.lastOwner = ownerID
	f.lastFromID = fromID
	f.lastToID = toID
	if f.pathErr != nil {
		return knowledge.PathResult{}, f.pathErr
	}
	if f.err != nil {
		return knowledge.PathResult{}, f.err
	}
	return f.pathRes, nil
}

func (f *fakeKnowledgeService) BuildOverview(_ context.Context, ownerID string) (knowledge.Overview, error) {
	f.lastOwner = ownerID
	if f.overviewErr != nil {
		return knowledge.Overview{}, f.overviewErr
	}
	if f.err != nil {
		return knowledge.Overview{}, f.err
	}
	return f.overviewRes, nil
}

func (f *fakeKnowledgeService) BuildIdeasGraph(_ context.Context, ownerID string) (knowledge.IdeasGraph, error) {
	f.lastOwner = ownerID
	if f.ideasErr != nil {
		return knowledge.IdeasGraph{}, f.ideasErr
	}
	if f.err != nil {
		return knowledge.IdeasGraph{}, f.err
	}
	return f.ideasRes, nil
}

func TestKnowledgeEndpoints(t *testing.T) {
	now := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	c1 := knowledge.Concept{
		ID:               tid(111),
		OwnerID:          testUser.ID,
		Slug:             "flash-attention",
		Title:            "FlashAttention",
		Kind:             knowledge.KindMechanism,
		Summary:          "IO-aware tiled exact attention.",
		Authorship:       knowledge.AuthorshipVerified,
		EpistemicStatus:  knowledge.StatusConsensus,
		IndependentTexts: 3,
		SourceURLs:       []string{"https://arxiv.org/abs/2205.14135"},
		TopicIDs:         []string{tid(1)},
		Tags:             []string{"gpu", "transformers"},
		OpenQuestions:    []string{"How does FP8 scaling behave on long contexts?"},
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	c2 := knowledge.Concept{
		ID:              tid(112),
		OwnerID:         testUser.ID,
		Slug:            "memory-bandwidth-bound",
		Title:           "Memory Bandwidth Bound",
		Kind:            knowledge.KindConcept,
		Authorship:      knowledge.AuthorshipVerified,
		EpistemicStatus: knowledge.StatusConsensus,
		SourceURLs:      []string{"https://arxiv.org/abs/2205.14135"},
		TopicIDs:        []string{tid(2)},
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	edge := knowledge.Edge{
		ID:            tid(113),
		OwnerID:       testUser.ID,
		FromConceptID: c1.ID,
		ToConceptID:   c2.ID,
		Relation:      knowledge.RelAnswers,
		Rationale:     "Tiling minimizes HBM reads/writes.",
		Authorship:    knowledge.AuthorshipVerified,
		Confidence:    0.95,
		CreatedAt:     now,
	}

	svc := &fakeKnowledgeService{
		concepts: []knowledge.Concept{c1, c2},
		conceptDetail: knowledge.ConceptDetail{
			Concept: c1,
			Incoming: []knowledge.EdgeWithPeer{},
			Outgoing: []knowledge.EdgeWithPeer{{
				Edge: edge,
				Peer: knowledge.ConceptSummary{ID: c2.ID, Slug: c2.Slug, Title: c2.Title, Kind: c2.Kind},
			}},
			Topics:          []knowledge.TopicRef{{ID: tid(1), Name: "Systems", Slug: "systems"}},
			SupportingFacts: []knowledge.FactEvidence{{ID: "f1", URL: c1.SourceURLs[0], Claim: "FlashAttention reduces HBM traffic."}},
		},
		createdConcept: c1,
		updatedConcept: knowledge.Concept{ID: c1.ID, Slug: c1.Slug, Title: "FlashAttention v3", Kind: c1.Kind, Authorship: c1.Authorship, EpistemicStatus: c1.EpistemicStatus},
		createdEdge:    edge,
		edges:          []knowledge.Edge{edge},
		bootstrapRes:   knowledge.BootstrapResult{CreatedConcepts: 4, UpdatedConcepts: 1, CreatedEdges: 2, TopicsScanned: 2},
		crystallized:   c1,
		bridges: []knowledge.HiddenBridge{{
			ConceptA:  knowledge.ConceptSummary{ID: c1.ID, Title: c1.Title},
			ConceptB:  knowledge.ConceptSummary{ID: c2.ID, Title: c2.Title},
			ViaKind:   knowledge.BridgeViaSource,
			ViaSource: c1.SourceURLs[0],
			ThemeA:    "Systems",
			ThemeB:    "Hardware",
			Score:     0.85,
			Rationale: "Shared foundational paper across themes.",
		}},
		pathRes: knowledge.PathResult{
			FromID: c1.ID,
			ToID:   c2.ID,
			Found:  true,
			Hops:   1,
			Nodes:  []knowledge.ConceptSummary{{ID: c1.ID, Title: c1.Title}, {ID: c2.ID, Title: c2.Title}},
			Edges:  []knowledge.Edge{edge},
		},
		overviewRes: knowledge.Overview{
			Stats: knowledge.OverviewStats{Topics: 2, Concepts: 2, Relations: 1, HiddenBridges: 1},
		},
		ideasRes: knowledge.IdeasGraph{
			Nodes: []knowledge.IdeaNode{{ID: c1.ID, Label: c1.Title, Kind: c1.Kind}},
			Edges: []knowledge.IdeaEdge{{ID: edge.ID, From: c1.ID, To: c2.ID, Kind: edge.Relation}},
			Stats: knowledge.IdeasGraphStats{Concepts: 2, Relations: 1},
		},
	}

	h := newTestHandler(Services{Knowledge: svc}, testConfig())

	t.Run("GET /api/knowledge/concepts with query filters", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/knowledge/concepts?topic_id="+tid(1)+"&kind=mechanism&authorship=verified&status=consensus&q=flash&limit=20", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Concepts []knowledge.Concept `json:"concepts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(out.Concepts) != 2 || svc.lastFilter.TopicID != tid(1) || svc.lastFilter.Query != "flash" || svc.lastFilter.Limit != 20 {
			t.Fatalf("unexpected list response or filter: len=%d filter=%+v", len(out.Concepts), svc.lastFilter)
		}
	})

	t.Run("POST /api/knowledge/concepts 201 and 422 on ungrounded", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/concepts",
			strings.NewReader(`{"title":"FlashAttention","kind":"mechanism","source_urls":["https://arxiv.org/abs/2205.14135"]}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status=%d want 201 body=%s", rec.Code, rec.Body.String())
		}
		if svc.lastInput.Authorship != knowledge.AuthorshipAgentVerified {
			t.Fatalf("default external concept authorship = %q, want %q", svc.lastInput.Authorship, knowledge.AuthorshipAgentVerified)
		}

		// Explicit authorship="verified" from external API must be downgraded to agent_verified.
		spoofReq := httptest.NewRequest(http.MethodPost, "/api/knowledge/concepts",
			strings.NewReader(`{"title":"Spoofed","kind":"concept","authorship":"verified","source_urls":["https://arxiv.org/abs/2205.14135"]}`))
		spoofReq.Header.Set("Authorization", "Bearer "+testToken)
		spoofRec := httptest.NewRecorder()
		h.ServeHTTP(spoofRec, spoofReq)
		if spoofRec.Code != http.StatusCreated {
			t.Fatalf("spoof status=%d want 201 body=%s", spoofRec.Code, spoofRec.Body.String())
		}
		if svc.lastInput.Authorship != knowledge.AuthorshipAgentVerified {
			t.Fatalf("spoofed verified authorship = %q, want %q", svc.lastInput.Authorship, knowledge.AuthorshipAgentVerified)
		}

		// user_note stays user_note.
		noteReq := httptest.NewRequest(http.MethodPost, "/api/knowledge/concepts",
			strings.NewReader(`{"title":"My Note","kind":"user_note","body_markdown":"scratchpad"}`))
		noteReq.Header.Set("Authorization", "Bearer "+testToken)
		noteRec := httptest.NewRecorder()
		h.ServeHTTP(noteRec, noteReq)
		if noteRec.Code != http.StatusCreated {
			t.Fatalf("note status=%d want 201 body=%s", noteRec.Code, noteRec.Body.String())
		}
		if svc.lastInput.Authorship != knowledge.AuthorshipUserNote {
			t.Fatalf("user_note authorship = %q, want %q", svc.lastInput.Authorship, knowledge.AuthorshipUserNote)
		}

		svc.createErr = knowledge.ErrUngrounded
		unReq := httptest.NewRequest(http.MethodPost, "/api/knowledge/concepts", strings.NewReader(`{"title":"Ungrounded"}`))
		unReq.Header.Set("Authorization", "Bearer "+testToken)
		unRec := httptest.NewRecorder()
		h.ServeHTTP(unRec, unReq)
		if unRec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("ungrounded status=%d want 422 body=%s", unRec.Code, unRec.Body.String())
		}
		svc.createErr = nil
	})

	t.Run("GET PUT DELETE /api/knowledge/concepts/{id}", func(t *testing.T) {
		getReq := httptest.NewRequest(http.MethodGet, "/api/knowledge/concepts/"+c1.ID, nil)
		getReq.Header.Set("Authorization", "Bearer "+testToken)
		getRec := httptest.NewRecorder()
		h.ServeHTTP(getRec, getReq)
		if getRec.Code != http.StatusOK {
			t.Fatalf("get status=%d body=%s", getRec.Code, getRec.Body.String())
		}
		var det knowledge.ConceptDetail
		if err := json.Unmarshal(getRec.Body.Bytes(), &det); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		if det.Concept.ID != c1.ID || len(det.Outgoing) != 1 {
			t.Fatalf("unexpected detail: %+v", det)
		}

		putReq := httptest.NewRequest(http.MethodPut, "/api/knowledge/concepts/"+c1.ID, strings.NewReader(`{"title":"FlashAttention v3"}`))
		putReq.Header.Set("Authorization", "Bearer "+testToken)
		putRec := httptest.NewRecorder()
		h.ServeHTTP(putRec, putReq)
		if putRec.Code != http.StatusOK {
			t.Fatalf("put status=%d body=%s", putRec.Code, putRec.Body.String())
		}

		delReq := httptest.NewRequest(http.MethodDelete, "/api/knowledge/concepts/"+c1.ID, nil)
		delReq.Header.Set("Authorization", "Bearer "+testToken)
		delRec := httptest.NewRecorder()
		h.ServeHTTP(delRec, delReq)
		if delRec.Code != http.StatusNoContent {
			t.Fatalf("delete status=%d body=%s", delRec.Code, delRec.Body.String())
		}
	})

	t.Run("POST/DELETE /api/knowledge/edges", func(t *testing.T) {
		postReq := httptest.NewRequest(http.MethodPost, "/api/knowledge/edges",
			strings.NewReader(`{"from_concept_id":"`+c1.ID+`","to_concept_id":"`+c2.ID+`","relation":"answers"}`))
		postReq.Header.Set("Authorization", "Bearer "+testToken)
		postRec := httptest.NewRecorder()
		h.ServeHTTP(postRec, postReq)
		if postRec.Code != http.StatusCreated {
			t.Fatalf("post edge status=%d body=%s", postRec.Code, postRec.Body.String())
		}

		delReq := httptest.NewRequest(http.MethodDelete, "/api/knowledge/edges/"+edge.ID, nil)
		delReq.Header.Set("Authorization", "Bearer "+testToken)
		delRec := httptest.NewRecorder()
		h.ServeHTTP(delRec, delReq)
		if delRec.Code != http.StatusNoContent {
			t.Fatalf("delete edge status=%d body=%s", delRec.Code, delRec.Body.String())
		}
	})

	t.Run("POST /api/knowledge/bootstrap empty and with topic_id", func(t *testing.T) {
		req1 := httptest.NewRequest(http.MethodPost, "/api/knowledge/bootstrap", nil)
		req1.Header.Set("Authorization", "Bearer "+testToken)
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusOK {
			t.Fatalf("empty bootstrap status=%d body=%s", rec1.Code, rec1.Body.String())
		}
		if svc.lastTopicID != "" {
			t.Fatalf("expected empty topic_id, got %q", svc.lastTopicID)
		}

		req2 := httptest.NewRequest(http.MethodPost, "/api/knowledge/bootstrap", strings.NewReader(`{"topic_id":"`+tid(1)+`"}`))
		req2.Header.Set("Authorization", "Bearer "+testToken)
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK || svc.lastTopicID != tid(1) {
			t.Fatalf("scoped bootstrap status=%d topic=%q", rec2.Code, svc.lastTopicID)
		}
	})

	t.Run("POST /api/knowledge/crystallize", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/knowledge/crystallize",
			strings.NewReader(`{"thread_id":"`+tid(50)+`","turn_id":"`+tid(51)+`"}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("crystallize status=%d body=%s", rec.Code, rec.Body.String())
		}
		if svc.lastThreadID != tid(50) || svc.lastTurnID != tid(51) {
			t.Fatalf("unexpected thread/turn: %q %q", svc.lastThreadID, svc.lastTurnID)
		}
	})

	t.Run("GET /api/knowledge/hidden and /api/knowledge/path", func(t *testing.T) {
		hReq := httptest.NewRequest(http.MethodGet, "/api/knowledge/hidden?limit=5", nil)
		hReq.Header.Set("Authorization", "Bearer "+testToken)
		hRec := httptest.NewRecorder()
		h.ServeHTTP(hRec, hReq)
		if hRec.Code != http.StatusOK || svc.lastHiddenLimit != 5 {
			t.Fatalf("hidden status=%d limit=%d body=%s", hRec.Code, svc.lastHiddenLimit, hRec.Body.String())
		}
		var hb struct {
			Bridges []knowledge.HiddenBridge `json:"bridges"`
		}
		if err := json.Unmarshal(hRec.Body.Bytes(), &hb); err != nil || len(hb.Bridges) != 1 {
			t.Fatalf("unexpected bridges: %+v err=%v", hb, err)
		}

		pReq := httptest.NewRequest(http.MethodGet, "/api/knowledge/path?from="+c1.ID+"&to="+c2.ID, nil)
		pReq.Header.Set("Authorization", "Bearer "+testToken)
		pRec := httptest.NewRecorder()
		h.ServeHTTP(pRec, pReq)
		if pRec.Code != http.StatusOK {
			t.Fatalf("path status=%d body=%s", pRec.Code, pRec.Body.String())
		}
		var pr knowledge.PathResult
		if err := json.Unmarshal(pRec.Body.Bytes(), &pr); err != nil || !pr.Found || pr.Hops != 1 {
			t.Fatalf("unexpected path: %+v err=%v", pr, err)
		}

		badPath := httptest.NewRequest(http.MethodGet, "/api/knowledge/path?from="+c1.ID, nil)
		badPath.Header.Set("Authorization", "Bearer "+testToken)
		badRec := httptest.NewRecorder()
		h.ServeHTTP(badRec, badPath)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("missing to param status=%d want 400", badRec.Code)
		}
	})

	t.Run("GET /api/atlas/overview and /api/atlas/ideas", func(t *testing.T) {
		ovReq := httptest.NewRequest(http.MethodGet, "/api/atlas/overview", nil)
		ovReq.Header.Set("Authorization", "Bearer "+testToken)
		ovRec := httptest.NewRecorder()
		h.ServeHTTP(ovRec, ovReq)
		if ovRec.Code != http.StatusOK {
			t.Fatalf("overview status=%d body=%s", ovRec.Code, ovRec.Body.String())
		}
		var ov knowledge.Overview
		if err := json.Unmarshal(ovRec.Body.Bytes(), &ov); err != nil || ov.Stats.Concepts != 2 {
			t.Fatalf("unexpected overview: %+v err=%v", ov, err)
		}

		idReq := httptest.NewRequest(http.MethodGet, "/api/atlas/ideas", nil)
		idReq.Header.Set("Authorization", "Bearer "+testToken)
		idRec := httptest.NewRecorder()
		h.ServeHTTP(idRec, idReq)
		if idRec.Code != http.StatusOK {
			t.Fatalf("ideas status=%d body=%s", idRec.Code, idRec.Body.String())
		}
		var ig knowledge.IdeasGraph
		if err := json.Unmarshal(idRec.Body.Bytes(), &ig); err != nil || len(ig.Nodes) != 1 || len(ig.Edges) != 1 {
			t.Fatalf("unexpected ideas graph: %+v err=%v", ig, err)
		}
	})
}

func TestKnowledgeEndpointsReturn503WhenUnconfigured(t *testing.T) {
	h := newTestHandler(Services{}, testConfig())
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/knowledge/concepts"},
		{http.MethodPost, "/api/knowledge/concepts"},
		{http.MethodGet, "/api/knowledge/concepts/c1"},
		{http.MethodPut, "/api/knowledge/concepts/c1"},
		{http.MethodDelete, "/api/knowledge/concepts/c1"},
		{http.MethodPost, "/api/knowledge/edges"},
		{http.MethodDelete, "/api/knowledge/edges/e1"},
		{http.MethodPost, "/api/knowledge/bootstrap"},
		{http.MethodPost, "/api/knowledge/crystallize"},
		{http.MethodGet, "/api/knowledge/hidden"},
		{http.MethodGet, "/api/knowledge/path?from=a&to=b"},
		{http.MethodGet, "/api/atlas/overview"},
		{http.MethodGet, "/api/atlas/ideas"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: status=%d want 503", tc.method, tc.path, rec.Code)
		}
	}
}

func TestObsidianExportIncludesConceptsWhenKnowledgeWired(t *testing.T) {
	now := time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC)
	topicID := tid(121)
	atlasSvc := &fakeAtlasService{
		owner: testUser.ID,
		snap: atlas.AtlasSnapshot{
			Topics: []atlas.TopicRecord{{ID: topicID, Name: "AI Systems", Slug: "ai-systems", UpdatedAt: now}},
			Sources: []atlas.SourceRecord{{
				URL:      "https://arxiv.org/abs/2205.14135",
				Title:    "FlashAttention",
				Year:     2022,
				TopicIDs: []string{topicID},
			}},
		},
	}

	c1 := knowledge.Concept{
		ID:               tid(122),
		Slug:             "flash-attention",
		Title:            "FlashAttention",
		Kind:             knowledge.KindMechanism,
		Summary:          "Exact tiled attention.",
		Authorship:       knowledge.AuthorshipVerified,
		EpistemicStatus:  knowledge.StatusConsensus,
		IndependentTexts: 2,
		Tags:             []string{"gpu"},
		TopicIDs:         []string{topicID},
		SourceURLs:       []string{"https://arxiv.org/abs/2205.14135"},
		OpenQuestions:    []string{"Does it generalize to sparse patterns?"},
	}
	c2 := knowledge.Concept{
		ID:              tid(123),
		Slug:            "hbm-bottleneck",
		Title:           "HBM Bottleneck",
		Kind:            knowledge.KindConcept,
		Authorship:      knowledge.AuthorshipUserNote,
		EpistemicStatus: knowledge.StatusPersonal,
		TopicIDs:        []string{topicID},
	}
	kSvc := &fakeKnowledgeService{
		concepts: []knowledge.Concept{c1, c2},
		edges: []knowledge.Edge{{
			ID:            tid(124),
			FromConceptID: c1.ID,
			ToConceptID:   c2.ID,
			Relation:      knowledge.RelAnswers,
			Rationale:     "Avoids materializing NxN matrix in HBM.",
		}},
	}

	h := newTestHandler(Services{Atlas: atlasSvc, Knowledge: kSvc}, testConfig())
	req := httptest.NewRequest(http.MethodGet, "/api/export/obsidian", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		files[f.Name] = string(b)
	}

	note, ok := files["Concepts/flash-attention.md"]
	if !ok {
		t.Fatalf("missing Concepts/flash-attention.md in zip")
	}
	for _, want := range []string{
		`authorship: "verified"`,
		`epistemic_status: "consensus"`,
		`independent_texts: 2`,
		`answers:: [[Concepts/hbm-bottleneck|HBM Bottleneck]]`,
		"Does it generalize to sparse patterns?",
		"[^1]:",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("concept note missing %q:\n%s", want, note)
		}
	}
}
