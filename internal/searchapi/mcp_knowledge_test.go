package searchapi

import (
	"strings"
	"testing"
	"time"
	"web-crawler/internal/brain"
	"web-crawler/internal/knowledge"

	"github.com/google/uuid"
)

func TestMCPKnowledgeAndThemeHierarchyTools(t *testing.T) {
	now := time.Date(2026, 7, 4, 9, 0, 0, 0, time.UTC)
	topicA := uuid.MustParse(tid(131))
	topicB := uuid.MustParse(tid(132))
	c1 := knowledge.Concept{
		ID:               tid(133),
		OwnerID:          testUser.ID,
		Slug:             "kv-cache-quantization",
		Title:            "KV Cache Quantization",
		Kind:             knowledge.KindMechanism,
		Summary:          "Compresses attention key/value tensors to lower precision.",
		BodyMarkdown:     "INT4 KV cache cuts memory footprint by 4x.",
		Authorship:       knowledge.AuthorshipVerified,
		EpistemicStatus:  knowledge.StatusConsensus,
		IndependentTexts: 2,
		SourceURLs:       []string{"https://example.org/kv"},
		TopicIDs:         []string{topicA.String()},
		Tags:             []string{"inference"},
		OpenQuestions:    []string{"What is the perplexity cliff at 128k tokens?"},
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	c2 := knowledge.Concept{
		ID:              tid(134),
		OwnerID:         testUser.ID,
		Slug:            "long-context-latency",
		Title:           "Long Context Latency",
		Kind:            knowledge.KindConcept,
		Authorship:      knowledge.AuthorshipVerified,
		EpistemicStatus: knowledge.StatusThin,
		SourceURLs:      []string{"https://example.org/kv"},
		TopicIDs:        []string{topicB.String()},
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	edge := knowledge.Edge{
		ID:            tid(135),
		OwnerID:       testUser.ID,
		FromConceptID: c1.ID,
		ToConceptID:   c2.ID,
		Relation:      knowledge.RelCauses,
		Rationale:     "Lower memory traffic speeds decode tokens.",
		Authorship:    knowledge.AuthorshipAgentVerified,
		Confidence:    0.9,
		CreatedAt:     now,
	}

	kSvc := &fakeKnowledgeService{
		concepts: []knowledge.Concept{c1, c2},
		conceptDetail: knowledge.ConceptDetail{
			Concept: c1,
			Outgoing: []knowledge.EdgeWithPeer{{
				Edge: edge,
				Peer: knowledge.ConceptSummary{ID: c2.ID, Slug: c2.Slug, Title: c2.Title, Kind: c2.Kind},
			}},
			Topics:          []knowledge.TopicRef{{ID: topicA.String(), Name: "LLM Inference"}},
			SupportingFacts: []knowledge.FactEvidence{{ID: "f1", URL: c1.SourceURLs[0], Claim: "INT4 KV cache reduces memory by 4x."}},
		},
		createdConcept: c1,
		updatedConcept: knowledge.Concept{ID: c1.ID, Slug: c1.Slug, Title: "KV Cache Quantization v2", Kind: c1.Kind, Authorship: c1.Authorship, EpistemicStatus: c1.EpistemicStatus},
		createdEdge:    edge,
		edges:          []knowledge.Edge{edge},
		bootstrapRes:   knowledge.BootstrapResult{CreatedConcepts: 3, UpdatedConcepts: 1, CreatedEdges: 2, TopicsScanned: 2},
		crystallized:   c1,
		bridges: []knowledge.HiddenBridge{{
			ConceptA: knowledge.ConceptSummary{ID: c1.ID, Title: c1.Title},
			ConceptB: knowledge.ConceptSummary{ID: c2.ID, Title: c2.Title},
			ViaKind:  knowledge.BridgeViaSource,
			ThemeA:   "LLM Inference",
			ThemeB:   "Serving",
			Score:    0.82,
			Rationale: "Shared benchmark source.",
		}},
		pathRes: knowledge.PathResult{
			FromID: c1.ID,
			ToID:   c2.ID,
			Found:  true,
			Hops:   1,
			Nodes:  []knowledge.ConceptSummary{{ID: c1.ID, Title: c1.Title, Kind: c1.Kind}, {ID: c2.ID, Title: c2.Title, Kind: c2.Kind}},
			Edges:  []knowledge.Edge{edge},
		},
		overviewRes: knowledge.Overview{
			Stats:            knowledge.OverviewStats{Topics: 2, Concepts: 2, Relations: 1, HiddenBridges: 1},
			Themes:           []knowledge.ThemeSummary{{ID: topicA.String(), Name: "LLM Inference", ConceptCount: 1, SourceCount: 2}},
			KeystoneConcepts: []knowledge.ConceptSummary{{ID: c1.ID, Title: c1.Title, EpistemicStatus: c1.EpistemicStatus, Degree: 1, SourceCount: 1}},
		},
		ideasRes: knowledge.IdeasGraph{
			Nodes: []knowledge.IdeaNode{{ID: c1.ID, Label: c1.Title, Kind: c1.Kind, Authorship: c1.Authorship, EpistemicStatus: c1.EpistemicStatus}},
			Edges: []knowledge.IdeaEdge{{ID: edge.ID, From: c1.ID, To: c2.ID, Kind: edge.Relation}},
			Stats: knowledge.IdeasGraphStats{Themes: 2, Concepts: 2, Relations: 1},
		},
	}

	brSvc := &fakeBrainHierarchyService{
		hierarchy: brain.ThemeHierarchy{
			Topics: []brain.TopicSummary{
				{ID: topicA, Name: "LLM Inference"},
				{ID: topicB, Name: "Serving"},
			},
			Relations: []brain.ThemeRelation{
				{ParentID: topicA, ChildID: topicB, Relation: brain.RelationContains},
			},
			Roots:            []uuid.UUID{topicA},
			ChildrenByParent: map[string][]uuid.UUID{topicA.String(): {topicB}},
			ParentsByChild:   map[string][]uuid.UUID{topicB.String(): {topicA}},
		},
		overlaps: []brain.ThemeOverlap{{
			OtherTopicID:  topicB,
			OtherName:     "Serving",
			Action:        brain.OverlapAbsorbChild,
			Score:         0.72,
			SharedSources: 2,
			Reason:        "narrower sub-theme",
		}},
		mergeRes: brain.MergeResult{
			TargetID:       topicA,
			MergedSourceID: topicB,
			TargetName:     "LLM Inference",
			MovedSources:   2,
			MovedConcepts:  3,
		},
	}

	srv := mcpServer(t, Services{Brain: brSvc, Knowledge: kSvc})
	session, _, err := connect(t, srv, testToken)
	if err != nil {
		t.Fatal(err)
	}

	// 1. knowledge_concepts actions
	for _, tc := range []struct {
		name     string
		args     map[string]any
		contains string
	}{
		{"list", map[string]any{"action": "list", "query": "KV"}, "KV Cache Quantization"},
		{"get", map[string]any{"action": "get", "concept_id": c1.ID}, "INT4 KV cache cuts memory"},
		{"create", map[string]any{"action": "create", "title": "KV Cache Quantization", "kind": "mechanism", "source_urls": []string{"https://example.org/kv"}}, "Concept Created"},
		{"update", map[string]any{"action": "update", "concept_id": c1.ID, "title": "KV Cache Quantization v2"}, "KV Cache Quantization v2"},
		{"delete", map[string]any{"action": "delete", "concept_id": c1.ID}, "Concept Deleted"},
		{"bootstrap", map[string]any{"action": "bootstrap", "topic_id": topicA.String()}, "Created concepts: 3"},
		{"crystallize", map[string]any{"action": "crystallize", "thread_id": tid(140), "turn_id": tid(141)}, "Turn Crystallized"},
	} {
		res, text := call(t, session, "knowledge_concepts", tc.args, false)
		if res.IsError || !strings.Contains(text, tc.contains) {
			t.Fatalf("knowledge_concepts %s failed: err=%v text=%s", tc.name, res.IsError, text)
		}
		if tc.name == "create" && kSvc.lastInput.Authorship != knowledge.AuthorshipAgentVerified {
			t.Fatalf("MCP create default authorship = %q, want %q", kSvc.lastInput.Authorship, knowledge.AuthorshipAgentVerified)
		}
	}

	// MCP caller cannot spoof authorship="verified" on concept create.
	res, text := call(t, session, "knowledge_concepts", map[string]any{
		"action":      "create",
		"title":       "Spoofed MCP Concept",
		"kind":        "concept",
		"authorship":  "verified",
		"source_urls": []string{"https://example.org/kv"},
	}, false)
	if res.IsError {
		t.Fatalf("knowledge_concepts spoofed create failed: %s", text)
	}
	if kSvc.lastInput.Authorship != knowledge.AuthorshipAgentVerified {
		t.Fatalf("MCP spoofed verified authorship = %q, want %q", kSvc.lastInput.Authorship, knowledge.AuthorshipAgentVerified)
	}

	// MCP user_note stays user_note.
	res, text = call(t, session, "knowledge_concepts", map[string]any{
		"action":        "create",
		"title":         "My MCP Note",
		"kind":          "user_note",
		"body_markdown": "personal note",
	}, false)
	if res.IsError {
		t.Fatalf("knowledge_concepts user_note create failed: %s", text)
	}
	if kSvc.lastInput.Authorship != knowledge.AuthorshipUserNote {
		t.Fatalf("MCP user_note authorship = %q, want %q", kSvc.lastInput.Authorship, knowledge.AuthorshipUserNote)
	}

	// 2. knowledge_graph actions
	for _, tc := range []struct {
		name     string
		args     map[string]any
		contains string
	}{
		{"overview", map[string]any{"action": "overview"}, "Knowledge Atlas Overview"},
		{"ideas", map[string]any{"action": "ideas"}, "Ideas Graph"},
		{"hidden", map[string]any{"action": "hidden", "limit": 5}, "Shared benchmark source"},
		{"path", map[string]any{"action": "path", "from_concept_id": c1.ID, "to_concept_id": c2.ID}, "Hops: 1"},
		{"link", map[string]any{"action": "link", "from_concept_id": c1.ID, "to_concept_id": c2.ID, "relation": "causes"}, "Knowledge Edge Linked"},
		{"unlink", map[string]any{"action": "unlink", "edge_id": edge.ID}, "Knowledge Edge Removed"},
	} {
		res, text := call(t, session, "knowledge_graph", tc.args, false)
		if res.IsError || !strings.Contains(text, tc.contains) {
			t.Fatalf("knowledge_graph %s failed: err=%v text=%s", tc.name, res.IsError, text)
		}
	}
	if !kSvc.lastEdgeInput.ByAgent || !kSvc.lastInput.ByAgent {
		t.Errorf("an edge or a concept from an agent passed for the user's: %+v, %+v", kSvc.lastEdgeInput, kSvc.lastInput)
	}

	// 3. theme_hierarchy actions
	for _, tc := range []struct {
		name     string
		args     map[string]any
		contains string
	}{
		{"hierarchy", map[string]any{"action": "hierarchy"}, "LLM Inference"},
		{"overlaps", map[string]any{"action": "overlaps", "topic_id": topicA.String()}, "absorb_child"},
		{"nest", map[string]any{"action": "nest", "parent_id": topicA.String(), "child_id": topicB.String(), "relation": "contains"}, "Theme Nested"},
		{"unnest", map[string]any{"action": "unnest", "parent_id": topicA.String(), "child_id": topicB.String()}, "Theme Unnested"},
		{"merge", map[string]any{"action": "merge", "target_id": topicA.String(), "source_id": topicB.String()}, "Moved concepts: 3"},
	} {
		res, text := call(t, session, "theme_hierarchy", tc.args, false)
		if res.IsError || !strings.Contains(text, tc.contains) {
			t.Fatalf("theme_hierarchy %s failed: err=%v text=%s", tc.name, res.IsError, text)
		}
	}
}
