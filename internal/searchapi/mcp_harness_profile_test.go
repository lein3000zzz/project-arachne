package searchapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/atlas"
	"web-crawler/internal/brain"
	"web-crawler/internal/diagnostics"
	"web-crawler/internal/facts"
	"web-crawler/internal/harness"
	"web-crawler/internal/knowledge"
	"web-crawler/internal/labs"
	"web-crawler/internal/research"
	"web-crawler/internal/threads"
	"web-crawler/internal/topicagent"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectProfile(t *testing.T, srv *httptest.Server, token, query string) *mcp.ClientSession {
	t.Helper()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-harness", Version: "1"}, nil)
	endpoint := srv.URL + mcpPath
	if query != "" {
		endpoint += "?" + query
	}

	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: bearer(token)},
		MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect(%s): %v", endpoint, err)
	}
	t.Cleanup(func() { _ = session.Close() })

	return session
}

func TestMCPHarnessProfileToolListAndDefaultUnchanged(t *testing.T) {
	srv := mcpServer(t, Services{})

	// Default /mcp exposes all 47 tools.
	fullSession := connectProfile(t, srv, testToken, "")
	fullTools, err := fullSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools default: %v", err)
	}
	if len(fullTools.Tools) != 47 {
		t.Fatalf("expected 47 tools on default /mcp, got %d", len(fullTools.Tools))
	}

	// /mcp?profile=harness exposes exactly the 9 curated composite tools.
	harnessSession := connectProfile(t, srv, testToken, "profile=harness")
	listed, err := harnessSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools harness: %v", err)
	}

	gotNames := make([]string, len(listed.Tools))
	for i, tool := range listed.Tools {
		gotNames[i] = tool.Name
	}
	slices.Sort(gotNames)

	wantNames := []string{
		"harness_atlas",
		"harness_brief",
		"harness_conflicts",
		"harness_discover",
		"harness_export",
		"harness_submit_claims",
		"harness_submit_concepts",
		"harness_submit_synthesis",
		"harness_threads",
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("harness profile tools mismatch:\n got: %v\nwant: %v", gotNames, wantNames)
	}

	// Case-insensitive query value (?profile=HARNESS) also routes to harness profile.
	upperSession := connectProfile(t, srv, testToken, "profile=HARNESS")
	upperListed, err := upperSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools HARNESS: %v", err)
	}
	if len(upperListed.Tools) != 9 {
		t.Fatalf("expected 9 tools for profile=HARNESS, got %d", len(upperListed.Tools))
	}
}

func TestMCPHarnessProfileAllTools(t *testing.T) {
	labID := tid(71)
	labUUID := uuid.MustParse(labID)
	peerLabUUID := uuid.MustParse(tid(72))
	threadID := uuid.MustParse(tid(73))
	turnID := uuid.MustParse(tid(74))
	now := time.Date(2026, 6, 4, 9, 0, 0, 0, time.UTC)

	hSvc := &fakeHarnessService{
		brief: harness.Brief{
			Query:           "battery degradation",
			ScopeSummary:    "#battery · 2 sources",
			ResolvedSources: 2,
			Snippets: []harness.BriefSnippet{{
				URL:    "https://example.org/cell",
				Title:  "Cell Aging",
				Domain: "example.org",
				Text:   "Capacity retention stays above 88% after 1000 cycles.",
				Score:  0.032,
			}},
			Facts: []harness.BriefFact{{
				ID:               "f1",
				URL:              "https://example.org/cell",
				Claim:            "Capacity stays above 88% after 1000 cycles",
				Quote:            "Capacity retention stays above 88% after 1000 cycles.",
				IndependentCount: 2,
			}},
			Conflicts:   []harness.BriefConflict{},
			GeneratedAt: now,
		},
		claimRes: harness.ClaimGateResult{
			Accepted: 1,
			Rejected: 1,
			Decisions: []harness.ClaimDecision{
				{Index: 0, URL: "https://example.org/cell", Claim: "Retention > 88%", Accepted: true, VerifiedQuote: "Capacity retention stays above 88%", FactID: "fact-1"},
				{Index: 1, URL: "https://example.org/cell", Claim: "Bad claim", Accepted: false, Reason: "quote not found verbatim in source"},
			},
		},
		conceptRes: harness.ConceptGateResult{
			Accepted:  2,
			Concepts:  []harness.ConceptDecision{{Title: "Cell aging", Accepted: true, ConceptID: tid(81), Authorship: "agent_verified"}},
			Relations: []harness.RelationDecision{{From: "aging", To: tid(80), Relation: "answers", Accepted: true, EdgeID: tid(82)}},
		},
		synthRes: harness.SynthesisGateResult{
			Accepted:      true,
			Kind:          harness.SynthesisKindThreadTurn,
			TargetID:      threadID.String(),
			TurnID:        turnID.String(),
			GroundedURLs:  []string{"https://example.org/cell"},
			InvalidURLs:   []string{},
			CitationCount: 1,
			GroundedRate:  1.0,
			Stamp: harness.EpistemicStamp{
				DriverName:       "driver-1",
				Model:            "m1",
				CitedSources:     1,
				GroundedRate:     1.0,
				IndependentTexts: 1,
				VerifiedAt:       now,
			},
		},
	}

	labDetail := labs.Detail{
		Lab: labs.Lab{
			ID:    labID,
			Name:  "Battery Research",
			Topic: "Solid state cells",
			Protocol: labs.Protocol{
				ResearchQuestion:  "How fast do sulfide cells degrade?",
				InclusionCriteria: []string{"peer-reviewed"},
			},
		},
	}

	labsSvc := &fakeLabs{}
	protoLabsSvc := &fakeProtocolLabs{
		owner:    testUser.ID,
		lab:      labDetail,
		protocol: labDetail.Protocol,
	}

	researchSvc := &fakeResearch{
		run: &research.Run{
			ID:     tid(75),
			Status: research.StatusRunning,
			Budget: research.Budget{Found: 50, Read: 10},
		},
	}

	counterSvc := &fakeCounter{
		res: weblookup.CounterResult{
			Claim: "Sulfide cells last 1000 cycles",
			Findings: []weblookup.CounterFinding{{
				URL:     "https://critique.example/note",
				Title:   "Humidity Caveats",
				Stance:  weblookup.StanceChallenges,
				Snippet: "Moisture sensitivity reduces cycle life dramatically.",
			}},
		},
	}

	factsSvc := &fakeProtocolFacts{
		graph: facts.EvidenceGraph{
			Pages:    2,
			Digested: 2,
			Stats:    facts.GraphStats{Claims: 2, ContradictEdges: 1},
			Claims: []facts.GraphClaim{
				{
					ID:        "g1",
					Claim:     "Retention > 88%",
					About:     "cycle life",
					Agree:     1,
					Pages:     1,
					Contested: true,
					Statements: []facts.LabFact{{
						ID:    "f1",
						Claim: "Retention > 88%",
						Quote: "Capacity retention stays above 88%",
						URL:   "https://example.org/cell",
					}},
				},
				{
					ID:        "g2",
					Claim:     "Retention drops below 60%",
					About:     "cycle life",
					Agree:     1,
					Pages:     1,
					Contested: true,
					Statements: []facts.LabFact{{
						ID:    "f2",
						Claim: "Retention drops below 60%",
						Quote: "Retention fell below 60% in humid air",
						URL:   "https://critique.example/note",
					}},
				},
			},
			Edges: []facts.GraphEdge{{From: "g1", To: "g2", Kind: facts.Contradict}},
		},
	}

	diagSvc := &fakeDiagnostics{
		rep: diagnostics.HealthReport{
			Health: diagnostics.CorpusHealth{
				TotalPages:       2,
				IndependentTexts: 2,
			},
			Fragility: diagnostics.FragilityReport{
				SinglePointOfFailureCount: 1,
				TotalSourcesEvaluated:     2,
				Sources: []diagnostics.SourceFragility{{
					URL:            "https://example.org/cell",
					Title:          "Cell Aging",
					SoleClaims:     2,
					FragilityScore: 80,
				}},
			},
		},
	}

	thSvc := &fakeThreadsService{
		listOut: []threads.Thread{{
			ID:          threadID,
			OwnerID:     testUser.ID,
			Title:       "Cell Aging Thread",
			IncludeTags: []string{"battery"},
			MatchMode:   "any",
			TurnCount:   1,
			SourceCount: 1,
			UpdatedAt:   now,
		}},
		threadOut: threads.Thread{
			ID:          threadID,
			OwnerID:     testUser.ID,
			Title:       "Cell Aging Thread",
			IncludeTags: []string{"battery"},
			MatchMode:   "any",
			TurnCount:   1,
			SourceCount: 1,
			Turns: []threads.Turn{{
				ID:         turnID,
				ThreadID:   threadID,
				Seq:        1,
				Kind:       threads.KindAnswer,
				Question:   "How durable are sulfide cells?",
				AnswerText: "Retention stays above 88% [1].",
			}},
		},
		turnOut: threads.Turn{
			ID:             turnID,
			ThreadID:       threadID,
			Seq:            2,
			Kind:           threads.KindAnswer,
			Question:       "What about moisture?",
			AnswerText:     "Moisture degrades electrolytes [1].",
			NeedsWebLookup: false,
		},
	}

	brSvc := &fakeBrainHierarchyService{
		fakeBrainService: fakeBrainService{
			topics: []brain.TopicSummary{{
				ID:             labUUID,
				Name:           "Battery Research",
				Tags:           []string{"battery"},
				PageCount:      2,
				ClaimCount:     2,
				ContestedCount: 1,
			}},
			tags: []brain.TagSummary{{
				Tag:        "battery",
				TopicCount: 2,
				PageCount:  4,
			}},
		},
	}

	kSvc := &fakeKnowledgeService{
		concepts: []knowledge.Concept{{
			ID:              tid(76),
			Slug:            "solid-electrolyte-interface",
			Title:           "Solid Electrolyte Interface",
			Kind:            knowledge.KindMechanism,
			Authorship:      knowledge.AuthorshipVerified,
			EpistemicStatus: knowledge.StatusConsensus,
			SourceURLs:      []string{"https://example.org/cell"},
		}},
		bootstrapRes: knowledge.BootstrapResult{CreatedConcepts: 2, CreatedEdges: 1, TopicsScanned: 1},
		bridges: []knowledge.HiddenBridge{{
			ConceptA:  knowledge.ConceptSummary{ID: tid(76), Title: "Solid Electrolyte Interface"},
			ConceptB:  knowledge.ConceptSummary{ID: tid(77), Title: "Grid Cycle Life"},
			ViaKind:   knowledge.BridgeViaSource,
			ThemeA:    "Battery Research",
			ThemeB:    "Grid Storage",
			Score:     0.8,
			Rationale: "Shared degradation dataset.",
		}},
		overviewRes: knowledge.Overview{
			Stats: knowledge.OverviewStats{Topics: 2, Concepts: 2, Relations: 1, HiddenBridges: 1},
		},
		ideasRes: knowledge.IdeasGraph{
			Nodes: []knowledge.IdeaNode{{ID: tid(76), Label: "Solid Electrolyte Interface", Kind: knowledge.KindMechanism}},
			Stats: knowledge.IdeasGraphStats{Themes: 2, Concepts: 1},
		},
	}

	atlasSvc := &fakeAtlasService{
		owner: testUser.ID,
		snap: atlas.AtlasSnapshot{
			Topics: []atlas.TopicRecord{
				{ID: labUUID.String(), Name: "Battery Research", Tags: []string{"battery"}},
				{ID: peerLabUUID.String(), Name: "Grid Storage", Tags: []string{"battery"}},
			},
			Sources: []atlas.SourceRecord{{
				URL:      "https://example.org/cell",
				Title:    "Cell Aging",
				Domain:   "example.org",
				Year:     2025,
				TopicIDs: []string{labUUID.String(), peerLabUUID.String()},
			}},
		},
	}

	srv := mcpServer(t, Services{
		Harness:         hSvc,
		Labs:            labsSvc,
		LabProtocol:     protoLabsSvc,
		Research:        researchSvc,
		CounterEvidence: counterSvc,
		Facts:           factsSvc,
		Diagnostics:     diagSvc,
		Threads:         thSvc,
		Brain:           brSvc,
		Knowledge:       kSvc,
		Atlas:           atlasSvc,
	})

	session := connectProfile(t, srv, testToken, "profile=harness")

	// 1. harness_brief
	res, text := call(t, session, "harness_brief", map[string]any{
		"query":        "battery degradation",
		"include_tags": []string{"battery"},
	}, false)
	if res.IsError {
		t.Fatalf("harness_brief error: %s", text)
	}
	var gotBrief harness.Brief
	if err := json.Unmarshal([]byte(text), &gotBrief); err != nil {
		t.Fatalf("unmarshal harness_brief: %v (%s)", err, text)
	}
	if len(gotBrief.Snippets) != 1 || len(gotBrief.Facts) != 1 {
		t.Fatalf("unexpected brief output: %+v", gotBrief)
	}

	// 2. harness_discover (add_sources, research, counter_evidence)
	res, text = call(t, session, "harness_discover", map[string]any{
		"action": "add_sources",
		"lab_id": labID,
		"urls":   []string{"https://example.org/new-paper"},
	}, false)
	if res.IsError || !strings.Contains(text, "Sources Added") {
		t.Fatalf("harness_discover add_sources failed: err=%v text=%s", res.IsError, text)
	}

	res, text = call(t, session, "harness_discover", map[string]any{
		"action":  "research",
		"lab_id":  labID,
		"request": "cycle life benchmarks",
	}, false)
	if res.IsError || !strings.Contains(text, "Research Run Started") {
		t.Fatalf("harness_discover research failed: err=%v text=%s", res.IsError, text)
	}

	res, text = call(t, session, "harness_discover", map[string]any{
		"action": "counter_evidence",
		"claim":  "Sulfide cells last 1000 cycles",
	}, false)
	if res.IsError || !strings.Contains(text, "Humidity Caveats") {
		t.Fatalf("harness_discover counter_evidence failed: err=%v text=%s", res.IsError, text)
	}

	// 3. harness_submit_claims
	res, text = call(t, session, "harness_submit_claims", map[string]any{
		"agent_name": "driver-1",
		"model":      "m1",
		"claims": []map[string]any{
			{"url": "https://example.org/cell", "claim": "Retention > 88%", "quote": "Capacity retention stays above 88%"},
		},
	}, false)
	if res.IsError {
		t.Fatalf("harness_submit_claims error: %s", text)
	}
	var gotClaims harness.ClaimGateResult
	if err := json.Unmarshal([]byte(text), &gotClaims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	if gotClaims.Accepted != 1 || gotClaims.Rejected != 1 {
		t.Fatalf("unexpected claims result: %+v", gotClaims)
	}

	// 4. harness_submit_concepts
	res, text = call(t, session, "harness_submit_concepts", map[string]any{
		"agent_name": "driver-1",
		"concepts":   []map[string]any{{"ref": "aging", "title": "Cell aging", "fact_ids": []string{"fact-1"}}},
		"relations":  []map[string]any{{"from": "aging", "to": tid(80), "relation": "answers"}},
	}, false)
	var gotConcepts harness.ConceptGateResult
	if err := json.Unmarshal([]byte(text), &gotConcepts); res.IsError || err != nil || gotConcepts.Accepted != 2 {
		t.Fatalf("harness_submit_concepts: err=%v %v text=%s", res.IsError, err, text)
	}
	if s := hSvc.lastConcepts; s.AgentName != "driver-1" || len(s.Concepts) != 1 || s.Concepts[0].FactIDs[0] != "fact-1" || s.Relations[0].To != tid(80) {
		t.Fatalf("submitted %+v", s)
	}

	// 5. harness_submit_synthesis
	res, text = call(t, session, "harness_submit_synthesis", map[string]any{
		"kind":       "thread_turn",
		"target_id":  threadID.String(),
		"question":   "Summary",
		"body":       "Capacity holds above 88% [1].",
		"cited_urls": []string{"https://example.org/cell"},
		"agent_name": "driver-1",
		"model":      "m1",
	}, false)
	if res.IsError {
		t.Fatalf("harness_submit_synthesis error: %s", text)
	}
	var gotSynth harness.SynthesisGateResult
	if err := json.Unmarshal([]byte(text), &gotSynth); err != nil {
		t.Fatalf("unmarshal synthesis: %v", err)
	}
	if !gotSynth.Accepted || gotSynth.TurnID != turnID.String() {
		t.Fatalf("unexpected synthesis result: %+v", gotSynth)
	}

	// 6. harness_conflicts
	res, text = call(t, session, "harness_conflicts", map[string]any{
		"lab_id": labID,
	}, false)
	if res.IsError || !strings.Contains(text, "Retention > 88%") || !strings.Contains(text, "Corpus Health") {
		t.Fatalf("harness_conflicts failed: err=%v text=%s", res.IsError, text)
	}

	// 7. harness_threads (list, read, create, ask)
	for _, tc := range []struct {
		name     string
		args     map[string]any
		contains string
	}{
		{"list", map[string]any{"action": "list"}, "Cell Aging Thread"},
		{"read", map[string]any{"action": "read", "thread_id": threadID.String()}, "Retention stays above 88%"},
		{"create", map[string]any{"action": "create", "title": "New Investigation", "include_tags": []string{"battery"}}, "Research Thread Created"},
		{"ask", map[string]any{"action": "ask", "thread_id": threadID.String(), "question": "What about moisture?"}, "Moisture degrades electrolytes"},
	} {
		res, text = call(t, session, "harness_threads", tc.args, false)
		if res.IsError || !strings.Contains(text, tc.contains) {
			t.Fatalf("harness_threads %s failed: err=%v text=%s", tc.name, res.IsError, text)
		}
	}

	// 7. harness_atlas (topics, tags, backlinks, graph, overview, ideas, hidden, concepts, bootstrap, nest_theme)
	for _, tc := range []struct {
		name     string
		args     map[string]any
		contains string
	}{
		{"topics", map[string]any{"action": "topics"}, "Battery Research"},
		{"tags", map[string]any{"action": "tags"}, "#battery"},
		{"backlinks", map[string]any{"action": "backlinks", "topic_id": labID}, "Grid Storage"},
		{"graph", map[string]any{"action": "graph"}, "Battery Research"},
		{"overview", map[string]any{"action": "overview"}, "Knowledge Atlas Overview"},
		{"ideas", map[string]any{"action": "ideas"}, "Solid Electrolyte Interface"},
		{"hidden", map[string]any{"action": "hidden"}, "Shared degradation dataset"},
		{"concepts", map[string]any{"action": "concepts"}, "Solid Electrolyte Interface"},
		{"bootstrap", map[string]any{"action": "bootstrap", "topic_id": labID}, "Created concepts: 2"},
		{"nest_theme", map[string]any{"action": "nest_theme", "parent_id": labID, "child_id": peerLabUUID.String(), "relation": "contains"}, "Theme Nested"},
	} {
		res, text = call(t, session, "harness_atlas", tc.args, false)
		if res.IsError || !strings.Contains(text, tc.contains) {
			t.Fatalf("harness_atlas %s failed: err=%v text=%s", tc.name, res.IsError, text)
		}
	}

	// 8. harness_export (prisma, obsidian_summary, bibtex, csljson)
	for _, tc := range []struct {
		name     string
		args     map[string]any
		contains string
	}{
		{"prisma", map[string]any{"format": "prisma", "lab_id": labID}, "PRISMA Screening Funnel"},
		{"obsidian_summary", map[string]any{"format": "obsidian_summary"}, "Obsidian Vault Summary"},
		{"bibtex", map[string]any{"format": "bibtex"}, "Cell Aging"},
		{"csljson", map[string]any{"format": "csljson"}, `"title"`},
	} {
		res, text = call(t, session, "harness_export", tc.args, false)
		if res.IsError || !strings.Contains(text, tc.contains) {
			t.Fatalf("harness_export %s failed: err=%v text=%s", tc.name, res.IsError, text)
		}
	}
}

func TestMCPHarnessBriefFallbackWithoutDedicatedService(t *testing.T) {
	srv := mcpServer(t, Services{
		Searcher: &fakeSearcher{},
	})

	session := connectProfile(t, srv, testToken, "profile=harness")
	res, text := call(t, session, "harness_brief", map[string]any{"query": "fallback query"}, false)
	if res.IsError {
		t.Fatalf("harness_brief fallback error: %s", text)
	}
	var got harness.Brief
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("unmarshal fallback brief: %v", err)
	}
	if len(got.Snippets) != 1 || got.Snippets[0].URL != "https://example.com/" || got.WeakMatch {
		t.Fatalf("unexpected fallback brief: %+v", got)
	}
}

func TestMCPHarnessAtlasAcceptsViewAliasAndSources(t *testing.T) {
	labUUID := uuid.MustParse(tid(81))
	kSvc := &fakeKnowledgeService{
		overviewRes: knowledge.Overview{
			Stats: knowledge.OverviewStats{Topics: 1, Concepts: 2, Relations: 1},
		},
		ideasRes: knowledge.IdeasGraph{
			Nodes: []knowledge.IdeaNode{{ID: tid(82), Label: "Tiled Attention", Kind: knowledge.KindMechanism}},
			Stats: knowledge.IdeasGraphStats{Themes: 1, Concepts: 1},
		},
	}
	atlasSvc := &fakeAtlasService{
		owner: testUser.ID,
		snap: atlas.AtlasSnapshot{
			Topics: []atlas.TopicRecord{{ID: labUUID.String(), Name: "GPU Kernels"}},
			Sources: []atlas.SourceRecord{{
				URL:      "https://example.org/kernel",
				Title:    "Kernel Optimization",
				Domain:   "example.org",
				TopicIDs: []string{labUUID.String()},
			}},
		},
	}

	srv := mcpServer(t, Services{Knowledge: kSvc, Atlas: atlasSvc})
	session := connectProfile(t, srv, testToken, "profile=harness")

	for _, tc := range []struct {
		view     string
		contains string
	}{
		{"overview", "Knowledge Atlas Overview"},
		{"ideas", "Tiled Attention"},
		{"sources", "GPU Kernels"},
		{"graph", "GPU Kernels"},
	} {
		res, text := call(t, session, "harness_atlas", map[string]any{"view": tc.view}, false)
		if res.IsError || !strings.Contains(text, tc.contains) {
			t.Fatalf("harness_atlas view=%s failed: err=%v text=%s", tc.view, res.IsError, text)
		}
	}
}

type fakePerLabFacts struct {
	FactService
	graphs map[string]facts.EvidenceGraph
}

func (f *fakePerLabFacts) EvidenceGraph(_ context.Context, _ string, labID string) (facts.EvidenceGraph, error) {
	g, ok := f.graphs[labID]
	if !ok {
		return facts.EvidenceGraph{}, labs.ErrNotFound
	}
	return g, nil
}

func TestMCPHarnessConflictsRollsUpNestedChildThemes(t *testing.T) {
	parentUUID := uuid.MustParse(tid(91))
	childUUID := uuid.MustParse(tid(92))
	grandchildUUID := uuid.MustParse(tid(93))
	relatedUUID := uuid.MustParse(tid(94))

	brSvc := &fakeBrainHierarchyService{
		hierarchy: brain.ThemeHierarchy{
			Topics: []brain.TopicSummary{
				{ID: parentUUID, Name: "AI Systems"},
				{ID: childUUID, Name: "Inference"},
				{ID: grandchildUUID, Name: "KV Quantization"},
				{ID: relatedUUID, Name: "Training Clusters"},
			},
			Relations: []brain.ThemeRelation{
				{ParentID: parentUUID, ChildID: childUUID, Relation: brain.RelationContains},
				{ParentID: childUUID, ChildID: grandchildUUID, Relation: brain.RelationContains},
				{ParentID: parentUUID, ChildID: relatedUUID, Relation: brain.RelationRelated},
			},
		},
	}

	factsSvc := &fakePerLabFacts{
		graphs: map[string]facts.EvidenceGraph{
			parentUUID.String(): {
				Pages: 0,
			},
			childUUID.String(): {
				Pages:    1,
				Digested: 1,
				Claims: []facts.GraphClaim{{
					ID:        "c-child",
					Claim:     "Speculative decoding doubles throughput on batch 1.",
					About:     "decoding",
					Agree:     1,
					Pages:     1,
					Contested: true,
					Statements: []facts.LabFact{{
						ID:    "f-child",
						Claim: "Speculative decoding doubles throughput on batch 1.",
						Quote: "doubles throughput on batch size 1",
						URL:   "https://example.org/spec",
					}},
				}},
			},
			grandchildUUID.String(): {
				Pages:    2,
				Digested: 2,
				Claims: []facts.GraphClaim{
					{
						ID:        "c-gc-a",
						Claim:     "INT4 KV cache has negligible perplexity loss.",
						About:     "quantization",
						Agree:     1,
						Pages:     1,
						Contested: true,
						Statements: []facts.LabFact{{
							ID:    "f-gc-a",
							Claim: "INT4 KV cache has negligible perplexity loss.",
							Quote: "negligible perplexity loss with INT4 KV cache",
							URL:   "https://example.org/kv-a",
						}},
					},
					{
						ID:        "c-gc-b",
						Claim:     "INT4 KV cache degrades recall on needle benchmarks.",
						About:     "quantization",
						Agree:     1,
						Pages:     1,
						Contested: true,
						Statements: []facts.LabFact{{
							ID:    "f-gc-b",
							Claim: "INT4 KV cache degrades recall on needle benchmarks.",
							Quote: "degrades recall on long-context needle benchmarks",
							URL:   "https://example.org/kv-b",
						}},
					},
				},
				Edges: []facts.GraphEdge{{From: "c-gc-a", To: "c-gc-b", Kind: facts.EdgeContradicts}},
			},
			relatedUUID.String(): {
				Pages:    1,
				Digested: 1,
				Claims: []facts.GraphClaim{{
					ID:        "c-related",
					Claim:     "Unrelated training cluster claim must not roll up.",
					About:     "clusters",
					Contested: true,
				}},
			},
		},
	}

	topicSvc := &fakeTopicAgent{
		entry: topicagent.TopicEntry{
			LabID: parentUUID.String(),
			Conflicts: []topicagent.ConflictItem{{
				FactID:       "f-child",
				Claim:        "Speculative decoding doubles throughput on batch 1.",
				URL:          "https://example.org/spec",
				CounterID:    "f-gc-counter",
				Counter:      "Speculative decoding hurts throughput under heavy batching.",
				CounterQuote: "hurts throughput under heavy batching",
				CounterURL:   "https://example.org/batch",
			}},
		},
	}

	srv := mcpServer(t, Services{
		Brain:      brSvc,
		Facts:      factsSvc,
		TopicAgent: topicSvc,
	})
	session := connectProfile(t, srv, testToken, "profile=harness")

	res, text := call(t, session, "harness_conflicts", map[string]any{
		"lab_id": parentUUID.String(),
	}, false)
	if res.IsError {
		t.Fatalf("harness_conflicts rollup failed: %s", text)
	}
	for _, want := range []string{
		"Rolled up 2 nested child themes",
		"Inference",
		"KV Quantization",
		"INT4 KV cache has negligible perplexity loss.",
		"Speculative decoding hurts throughput under heavy batching.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("harness_conflicts output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Unrelated training cluster claim") {
		t.Errorf("related (non-contains) theme claim leaked into parent rollup:\n%s", text)
	}
}
