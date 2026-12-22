package atlas

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
	"web-crawler/internal/copies"
)

const (
	topicAI      = "01950000-0000-7000-8000-000000000001"
	topicBio     = "01950000-0000-7000-8000-000000000002"
	topicPolicy  = "01950000-0000-7000-8000-000000000003"
	subtopicLLM  = "01950000-0000-7000-8000-000000000011"
	subtopicProt = "01950000-0000-7000-8000-000000000012"
)

func sampleSnapshot() AtlasSnapshot {
	t2021 := time.Date(2021, 5, 10, 0, 0, 0, 0, time.UTC)
	t2024 := time.Date(2024, 3, 15, 0, 0, 0, 0, time.UTC)
	t2025 := time.Date(2025, 1, 20, 0, 0, 0, 0, time.UTC)
	t2026 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

	return AtlasSnapshot{
		Topics: []TopicRecord{
			{ID: topicAI, Name: "AI Systems", Intent: "Track foundation model scaling"},
			{ID: topicBio, Name: "Computational Biology", Intent: "Protein folding & drug discovery"},
			{ID: topicPolicy, Name: "AI Policy", Intent: "Regulation and governance"},
		},
		Subtopics: []SubtopicRecord{
			{ID: subtopicLLM, TopicID: topicAI, Name: "Scaling Laws", Focus: "Compute-optimal training", Position: 1},
			{ID: subtopicProt, TopicID: topicBio, Name: "Protein Structure", Focus: "AlphaFold variants", Position: 1},
		},
		Sources: []SourceRecord{
			{
				URL:           "https://arxiv.org/abs/2101.00001",
				Title:         "Foundations of Scaling",
				Year:          2021,
				PublishedAt:   &t2021,
				CitationCount: 120,
				ReadStatus:    "digested",
				TopicIDs:      []string{topicAI},
				SubtopicIDs:   []string{subtopicLLM},
			},
			{
				URL:           "https://nature.com/articles/bridge-fold-2024",
				Title:         "Foundation Models for Protein Folding",
				DOI:           "10.1038/s41586-024-00001-1",
				Year:          2024,
				PublishedAt:   &t2024,
				CitationCount: 45,
				ReadStatus:    "digested",
				TopicIDs:      []string{topicAI, topicBio},
				SubtopicIDs:   []string{subtopicLLM, subtopicProt},
			},
			{
				URL:           "https://bio.example.org/wetlab-2025",
				Title:         "Wet-Lab Verification of Predicted Folds",
				Year:          2025,
				PublishedAt:   &t2025,
				CitationCount: 8,
				ReadStatus:    "indexed",
				TopicIDs:      []string{topicBio},
				SubtopicIDs:   []string{subtopicProt},
			},
			{
				URL:           "https://policy.example.gov/ai-act-2026",
				Title:         "Compute Thresholds in Global Governance",
				Year:          2026,
				PublishedAt:   &t2026,
				CitationCount: 2,
				ReadStatus:    "digested",
				TopicIDs:      []string{topicAI, topicPolicy},
			},
			{
				URL:           "https://policy.example.gov/safety-audit-2026",
				Title:         "Mandatory Bio-Risk Audits for Frontier Models",
				Year:          2026,
				PublishedAt:   &t2026,
				CitationCount: 0,
				ReadStatus:    "indexed",
				TopicIDs:      []string{topicPolicy},
			},
			{
				URL:        "https://undated.example.org/notes",
				Title:      "Undated Lab Notes",
				ReadStatus: "pending",
				TopicIDs:   []string{topicAI},
			},
		},
		Citations: []CitationRecord{
			// Bridge paper cites older AI scaling paper.
			{FromURL: "https://nature.com/articles/bridge-fold-2024", ToURL: "https://arxiv.org/abs/2101.00001"},
			// Bio paper cites bridge paper.
			{FromURL: "https://bio.example.org/wetlab-2025", ToURL: "https://nature.com/articles/bridge-fold-2024"},
			// Policy-only paper cites Bio-only paper (cross-topic citation between Policy and Bio!).
			{FromURL: "https://policy.example.gov/safety-audit-2026", ToURL: "https://bio.example.org/wetlab-2025"},
		},
		Facts: []FactRecord{
			{
				ID:    "f1",
				URL:   "https://arxiv.org/abs/2101.00001",
				Claim: "Training compute predicts validation loss smoothly across orders of magnitude.",
				About: "scaling laws",
				Quote: "Validation loss follows a smooth power law in training compute across six orders of magnitude.",
			},
			{
				ID:    "f2",
				URL:   "https://nature.com/articles/bridge-fold-2024",
				Claim: "Foundation models predict multimeric protein structures with sub-angstrom accuracy.",
				About: "protein folding",
				Quote: "Multimeric protein complexes achieve sub-angstrom backbone accuracy in benchmark tests.",
			},
			{
				ID:    "f3",
				URL:   "https://bio.example.org/wetlab-2025",
				Claim: "Predicted protein structures frequently diverge from cryo-EM conformations in disordered loops.",
				About: "protein folding",
				Quote: "Cryo-EM structures diverge substantially from predicted conformations across flexible loop regions.",
			},
			{
				ID:    "f4",
				URL:   "https://policy.example.gov/safety-audit-2026",
				Claim: "Training compute thresholds alone fail to capture emergent capability jumps.",
				About: "scaling laws",
				Quote: "Compute thresholds alone do not reliably predict emergent capability discontinuities.",
			},
			{
				ID:    "f5-stale",
				URL:   "https://arxiv.org/abs/2101.00001",
				Claim: "Obsolete statement",
				About: "scaling laws",
				Quote: "Old text no longer on page.",
				Stale: true,
			},
		},
		FactLinks: []FactLinkRecord{
			// Same-topic contradiction (both f2 and f3 belong to topicBio; f2 also in topicAI).
			{A: "f2", B: "f3", Relation: RelationContradict},
			// Strictly cross-topic contradiction (f1 only in topicAI, f4 only in topicPolicy).
			{A: "f1", B: "f4", Relation: RelationContradict},
		},
	}
}

func TestBuildAtlasWholeBrain(t *testing.T) {
	g := BuildAtlas(sampleSnapshot(), AtlasFilter{})

	if g.Stats.TotalTopics != 3 {
		t.Fatalf("TotalTopics = %d, want 3", g.Stats.TotalTopics)
	}
	if g.Stats.TotalSources != 6 {
		t.Fatalf("TotalSources = %d, want 6", g.Stats.TotalSources)
	}
	if g.Stats.TotalClaims != 4 {
		t.Fatalf("TotalClaims = %d, want 4 (stale excluded)", g.Stats.TotalClaims)
	}
	if g.Stats.BridgeSources != 2 {
		t.Fatalf("BridgeSources = %d, want 2", g.Stats.BridgeSources)
	}
	if g.Stats.Contradictions != 2 {
		t.Fatalf("Contradictions = %d, want 2", g.Stats.Contradictions)
	}
	if g.Stats.CrossTopicContradictions != 1 {
		t.Fatalf("CrossTopicContradictions = %d, want 1", g.Stats.CrossTopicContradictions)
	}
	if g.Stats.ExcludedOverlapSources != 0 {
		t.Fatalf("ExcludedOverlapSources = %d, want 0", g.Stats.ExcludedOverlapSources)
	}

	// Verify bridge flags on source nodes.
	bridgeCount := 0
	for _, n := range g.Nodes {
		if n.Kind == NodeSource && n.IsBridge {
			bridgeCount++
			if len(n.TopicIDs) < 2 {
				t.Errorf("bridge source %s has %d topics", n.URL, len(n.TopicIDs))
			}
		}
	}
	if bridgeCount != 2 {
		t.Errorf("bridge node count = %d, want 2", bridgeCount)
	}

	// Verify cross-topic contradiction edge flag.
	var foundCrossContra, foundInTopicContra bool
	for _, e := range g.Edges {
		if e.Kind != EdgeContradicts {
			continue
		}
		if e.From == "claim:f1" && e.To == "claim:f4" {
			foundCrossContra = true
			if !e.CrossTopic {
				t.Errorf("expected f1<->f4 contradiction to be cross_topic=true")
			}
		}
		if e.From == "claim:f2" && e.To == "claim:f3" {
			foundInTopicContra = true
			if e.CrossTopic {
				t.Errorf("expected f2<->f3 contradiction (shared topicBio) to be cross_topic=false")
			}
		}
	}
	if !foundCrossContra || !foundInTopicContra {
		t.Fatalf("missing contradiction edges: cross=%v inTopic=%v", foundCrossContra, foundInTopicContra)
	}

	// Verify topic <-> topic bridge edges (AI<->Bio via shared source + citation + claim, Bio<->Policy via citation, AI<->Policy via shared source).
	bridgeEdges := map[[2]string]AtlasEdge{}
	for _, e := range g.Edges {
		if e.Kind == EdgeBridge {
			bridgeEdges[[2]string{e.From, e.To}] = e
		}
	}
	aiBio, ok := bridgeEdges[[2]string{"topic:" + topicAI, "topic:" + topicBio}]
	if !ok {
		t.Fatalf("expected AI<->Bio bridge edge")
	}
	if aiBio.SharedSources != 1 || aiBio.SharedClaims != 1 || aiBio.Weight < 2 {
		t.Errorf("unexpected AI<->Bio bridge weights: %+v", aiBio)
	}
	bioPolicy, ok := bridgeEdges[[2]string{"topic:" + topicBio, "topic:" + topicPolicy}]
	if !ok || bioPolicy.SharedCitations != 1 {
		t.Errorf("expected Bio<->Policy bridge edge from cross-topic citation, got %+v (ok=%v)", bioPolicy, ok)
	}

	// Verify subtopic tree hierarchy.
	subtopics := 0
	for _, n := range g.Nodes {
		if n.Kind == NodeSubtopic {
			subtopics++
			if n.ParentID != "topic:"+n.TopicID {
				t.Errorf("subtopic %s parent = %q, want topic:%s", n.ID, n.ParentID, n.TopicID)
			}
		}
	}
	if subtopics != 2 {
		t.Errorf("subtopic count = %d, want 2", subtopics)
	}

	// Verify timeline ordering and frontier detection (5 dated sources; undated excluded).
	if len(g.Timeline) != 5 {
		t.Fatalf("len(Timeline) = %d, want 5", len(g.Timeline))
	}
	for i := 1; i < len(g.Timeline); i++ {
		if g.Timeline[i].Year < g.Timeline[i-1].Year {
			t.Errorf("timeline not sorted by year: %d before %d", g.Timeline[i-1].Year, g.Timeline[i].Year)
		}
	}
	// 2021 paper is old and cited -> not frontier; 2025 paper is cited by 2026 -> not frontier;
	// both 2026 papers are uncited tips in [maxYear-1, maxYear] -> frontier.
	frontierByURL := map[string]bool{}
	for _, item := range g.Timeline {
		frontierByURL[item.URL] = item.IsFrontier
	}
	if frontierByURL["https://arxiv.org/abs/2101.00001"] {
		t.Errorf("2021 cited paper should not be frontier")
	}
	if frontierByURL["https://bio.example.org/wetlab-2025"] {
		t.Errorf("2025 paper cited by 2026 paper should not be frontier")
	}
	if !frontierByURL["https://policy.example.gov/safety-audit-2026"] || !frontierByURL["https://policy.example.gov/ai-act-2026"] {
		t.Errorf("2026 uncited papers should be frontier: %+v", frontierByURL)
	}
}

func TestBuildAtlasTriStateExcludeWins(t *testing.T) {
	snap := sampleSnapshot()

	// Include AI, Exclude Bio -> the AI+Bio bridge paper MUST be excluded and counted as an excluded overlap source!
	g := BuildAtlas(snap, AtlasFilter{
		Include: []string{topicAI},
		Exclude: []string{topicBio},
		Match:   MatchAny,
	})

	if g.Stats.TotalTopics != 1 {
		t.Fatalf("TotalTopics = %d, want 1", g.Stats.TotalTopics)
	}
	if g.Stats.ExcludedOverlapSources != 1 {
		t.Fatalf("ExcludedOverlapSources = %d, want 1", g.Stats.ExcludedOverlapSources)
	}
	for _, n := range g.Nodes {
		if n.Kind == NodeSource && n.URL == "https://nature.com/articles/bridge-fold-2024" {
			t.Fatalf("bridge source belonging to excluded topicBio must not survive")
		}
		if n.Kind == NodeSubtopic && n.TopicID == topicBio {
			t.Fatalf("subtopic of excluded topicBio must not survive")
		}
	}

	// Include [AI, Policy] AND Exclude [Policy] -> Exclude wins over Include for both topic and overlapping source!
	g2 := BuildAtlas(snap, AtlasFilter{
		Include: []string{topicAI, topicPolicy},
		Exclude: []string{topicPolicy},
		Match:   MatchAny,
	})
	if g2.Stats.TotalTopics != 1 {
		t.Fatalf("TotalTopics = %d, want 1 (Policy excluded)", g2.Stats.TotalTopics)
	}
	if g2.Stats.ExcludedOverlapSources != 2 {
		t.Fatalf("ExcludedOverlapSources = %d, want 2 (both Policy sources matched Include before Exclude)", g2.Stats.ExcludedOverlapSources)
	}

	// Exclude alone (no Include): excluding Bio drops Bio-only paper AND AI+Bio bridge paper;
	// only the bridge paper overlaps with a non-excluded topic (AI), so ExcludedOverlapSources == 1.
	g3 := BuildAtlas(snap, AtlasFilter{
		Exclude: []string{topicBio},
	})
	if g3.Stats.TotalTopics != 2 {
		t.Fatalf("TotalTopics = %d, want 2", g3.Stats.TotalTopics)
	}
	if g3.Stats.ExcludedOverlapSources != 1 {
		t.Fatalf("ExcludedOverlapSources = %d, want 1", g3.Stats.ExcludedOverlapSources)
	}
}

func TestBuildAtlasMatchAllIntersection(t *testing.T) {
	snap := sampleSnapshot()

	g := BuildAtlas(snap, AtlasFilter{
		Include: []string{topicAI, topicBio},
		Match:   MatchAll,
	})

	if g.Stats.TotalTopics != 2 {
		t.Fatalf("TotalTopics = %d, want 2", g.Stats.TotalTopics)
	}
	if g.Stats.TotalSources != 1 {
		t.Fatalf("TotalSources = %d, want 1 (only AI∩Bio bridge paper)", g.Stats.TotalSources)
	}
	if g.Stats.BridgeSources != 1 {
		t.Fatalf("BridgeSources = %d, want 1", g.Stats.BridgeSources)
	}
	for _, n := range g.Nodes {
		if n.Kind == NodeSource && n.URL != "https://nature.com/articles/bridge-fold-2024" {
			t.Errorf("unexpected non-intersection source: %s", n.URL)
		}
	}
}

func TestBuildAtlasSameClaimGroupingIndependentAndCrossLanguage(t *testing.T) {
	mirrorText := "The benchmark model reached ninety five percent accuracy on clinical tasks across three hospitals with independent evaluation cohorts and blinded radiologist review under strict prospective validation protocols."
	sketch := copies.SketchOf(copies.SetOf(mirrorText))

	snap := AtlasSnapshot{
		Topics: []TopicRecord{
			{ID: topicAI, Name: "AI"},
		},
		Sources: []SourceRecord{
			{URL: "https://en.example.org/original", Title: "Original EN", TopicIDs: []string{topicAI}, Sketch: sketch},
			{URL: "https://mirror.example.org/repost", Title: "Mirror EN", TopicIDs: []string{topicAI}, Sketch: sketch},
			{URL: "https://ru.example.org/independent", Title: "Independent RU", TopicIDs: []string{topicAI}},
		},
		Facts: []FactRecord{
			{
				ID:    "fact-a",
				URL:   "https://en.example.org/original",
				Claim: "Model reaches 95% accuracy on clinical tasks.",
				About: "clinical ai",
				Quote: "The benchmark model reached ninety five percent accuracy on clinical tasks.",
			},
			{
				ID:    "fact-b",
				URL:   "https://mirror.example.org/repost",
				Claim: "Model reaches 95% accuracy on clinical tasks.",
				About: "clinical ai",
				Quote: "Rephrased summary from a mirrored copy of the same article.",
			},
			{
				ID:    "fact-c",
				URL:   "https://ru.example.org/independent",
				Claim: "Модель достигает 95% точности в клинических задачах.",
				About: "clinical ai",
				Quote: "Клиническая модель показала точность девяносто пять процентов на независимой выборке.",
			},
		},
		FactLinks: []FactLinkRecord{
			{A: "fact-a", B: "fact-b", Relation: RelationSame},
			{A: "fact-a", B: "fact-c", Relation: RelationSame},
		},
	}

	g := BuildAtlas(snap, AtlasFilter{})
	if g.Stats.TotalClaims != 1 {
		t.Fatalf("TotalClaims = %d, want 1 grouped claim", g.Stats.TotalClaims)
	}

	var claim AtlasNode
	for _, n := range g.Nodes {
		if n.Kind == NodeClaim {
			claim = n
		}
	}
	if claim.FactID != "fact-a" {
		t.Errorf("FactID = %q, want fact-a", claim.FactID)
	}
	// Original + mirror share identical sketch -> 1 text; RU is independent -> total 2 independent texts.
	if claim.IndependentTexts != 2 {
		t.Errorf("IndependentTexts = %d, want 2", claim.IndependentTexts)
	}
	if !claim.CrossLanguage {
		t.Errorf("expected CrossLanguage=true for en+ru corroboration")
	}
	if !slices.Equal(claim.Languages, []string{"en", "ru"}) {
		t.Errorf("Languages = %v, want [en ru]", claim.Languages)
	}
}

func TestBuildAtlasDeterministicAcrossInputOrder(t *testing.T) {
	snap1 := sampleSnapshot()
	snap2 := sampleSnapshot()
	slices.Reverse(snap2.Topics)
	slices.Reverse(snap2.Subtopics)
	slices.Reverse(snap2.Sources)
	slices.Reverse(snap2.Citations)
	slices.Reverse(snap2.Facts)
	slices.Reverse(snap2.FactLinks)

	raw1, err := json.Marshal(BuildAtlas(snap1, AtlasFilter{}))
	if err != nil {
		t.Fatalf("marshal 1: %v", err)
	}
	raw2, err := json.Marshal(BuildAtlas(snap2, AtlasFilter{}))
	if err != nil {
		t.Fatalf("marshal 2: %v", err)
	}
	if string(raw1) != string(raw2) {
		t.Fatalf("BuildAtlas output differed after reversing inputs:\n1: %s\n2: %s", raw1, raw2)
	}
}

type fakeAtlasStore struct {
	snap AtlasSnapshot
	err  error
}

func (f fakeAtlasStore) Snapshot(context.Context, string) (AtlasSnapshot, error) {
	return f.snap, f.err
}

func TestServiceValidatesFilter(t *testing.T) {
	svc := NewService(fakeAtlasStore{snap: sampleSnapshot()})

	_, err := svc.Graph(context.Background(), "owner-1", AtlasFilter{Match: "xor"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}

	g, err := svc.Graph(context.Background(), "owner-1", AtlasFilter{Include: []string{topicAI}, Match: "ANY"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if g.Filter.Match != MatchAny || g.Stats.TotalTopics != 1 {
		t.Fatalf("unexpected graph result: filter=%+v stats=%+v", g.Filter, g.Stats)
	}
}

func TestBuildAtlasTagsAndTriStateTagScope(t *testing.T) {
	snap := sampleSnapshot()
	snap.Topics[0].Tags = []string{"#AI", "ML"}
	snap.Topics[1].Tags = []string{"bio"}
	snap.Topics[2].Tags = []string{"policy"}
	// Give the bio-only source a direct page tag #ml, and the undated AI source a direct page tag #draft.
	snap.Sources[2].Tags = []string{"#ML"}
	snap.Sources[5].Tags = []string{"draft"}

	// 1. Unfiltered graph attaches topic tags and effective source tags (own ∪ topics).
	whole := BuildAtlas(snap, AtlasFilter{})
	nodeByID := make(map[string]AtlasNode, len(whole.Nodes))
	for _, n := range whole.Nodes {
		nodeByID[n.ID] = n
	}
	if !slices.Equal(nodeByID["topic:"+topicAI].Tags, []string{"ai", "ml"}) {
		t.Fatalf("topicAI tags = %v, want [ai ml]", nodeByID["topic:"+topicAI].Tags)
	}
	if !slices.Equal(nodeByID["source:https://nature.com/articles/bridge-fold-2024"].Tags, []string{"ai", "bio", "ml"}) {
		t.Fatalf("bridge source tags = %v, want [ai bio ml]", nodeByID["source:https://nature.com/articles/bridge-fold-2024"].Tags)
	}
	if !slices.Equal(nodeByID["source:https://bio.example.org/wetlab-2025"].Tags, []string{"bio", "ml"}) {
		t.Fatalf("wetlab source tags = %v, want [bio ml]", nodeByID["source:https://bio.example.org/wetlab-2025"].Tags)
	}

	// 2. IncludeTags:["ml"], ExcludeTags:["bio", "draft"] -> ExcludeTags ALWAYS wins and counts overlaps!
	// Positive matches for #ml: arxiv(ai,ml), bridge(ai,bio,ml), wetlab(bio,ml), ai-act(ai,ml,policy), undated(ai,ml,draft) -> 5 sources.
	// Excluded by #bio or #draft: bridge, wetlab, undated -> 3 overlap sources removed; 2 survive (arxiv, ai-act).
	g := BuildAtlas(snap, AtlasFilter{
		IncludeTags: []string{"#ML"},
		ExcludeTags: []string{"#bio", "draft"},
		Match:       MatchAny,
	})
	if g.Stats.TotalSources != 2 {
		t.Fatalf("TotalSources = %d, want 2", g.Stats.TotalSources)
	}
	if g.Stats.ExcludedOverlapSources != 3 {
		t.Fatalf("ExcludedOverlapSources = %d, want 3", g.Stats.ExcludedOverlapSources)
	}
	// Topic Bio has tag #bio so it must be excluded; AI (has #ml) and Policy (owns surviving ai-act) stay active.
	if g.Stats.TotalTopics != 2 {
		t.Fatalf("TotalTopics = %d, want 2 (AI and Policy)", g.Stats.TotalTopics)
	}
	for _, n := range g.Nodes {
		if n.Kind == NodeTopic && n.TopicID == topicBio {
			t.Fatalf("topicBio with excluded tag #bio must not survive")
		}
		if n.Kind == NodeSource && (n.URL == "https://nature.com/articles/bridge-fold-2024" ||
			n.URL == "https://bio.example.org/wetlab-2025" ||
			n.URL == "https://undated.example.org/notes") {
			t.Fatalf("excluded source %s must not survive", n.URL)
		}
	}

	// 3. MatchAll across IncludeTags:["ml", "bio"] -> only bridge and wetlab survive.
	inter := BuildAtlas(snap, AtlasFilter{
		IncludeTags: []string{"ml", "bio"},
		Match:       MatchAll,
	})
	if inter.Stats.TotalSources != 2 {
		t.Fatalf("MatchAll TotalSources = %d, want 2 (bridge + wetlab)", inter.Stats.TotalSources)
	}
	if inter.Stats.TotalTopics != 2 {
		t.Fatalf("MatchAll TotalTopics = %d, want 2 (AI + Bio)", inter.Stats.TotalTopics)
	}

	// 4. ExcludeTags alone ("draft") -> removes only undated source and increments ExcludedOverlapSources.
	excOnly := BuildAtlas(snap, AtlasFilter{
		ExcludeTags: []string{"draft"},
	})
	if excOnly.Stats.TotalSources != 5 || excOnly.Stats.ExcludedOverlapSources != 1 {
		t.Fatalf("exclude-only stats = %+v, want 5 sources and 1 overlap", excOnly.Stats)
	}
}

func TestBuildAtlasIndexedVsFrontierStatsAndWorkTitleFallback(t *testing.T) {
	snap := AtlasSnapshot{
		Topics: []TopicRecord{
			{ID: topicAI, Name: "AI Systems"},
		},
		Sources: []SourceRecord{
			// Indexed page with junk numeric PDF title "146"
			{
				URL:           "https://arxiv.org/pdf/1706.03762.pdf",
				Title:         "146",
				ReadStatus:    "indexed",
				IsIndexedPage: true,
				TopicIDs:      []string{topicAI},
			},
			// Same URL in works with clean paper title -> must win over "146" and count as indexed page (not frontier work).
			{
				URL:            "https://arxiv.org/pdf/1706.03762.pdf",
				Title:          "Attention Is All You Need",
				ReadStatus:     "keep",
				IsFrontierWork: true,
				TopicIDs:       []string{topicAI},
			},
			// Direct topic_page entry -> counts as indexed page.
			{
				URL:           "https://example.org/direct-topic-page",
				Title:         "Direct Topic Page",
				ReadStatus:    "pending",
				IsIndexedPage: true,
				TopicIDs:      []string{topicAI},
			},
			// Unread frontier works (keep / maybe) -> count as frontier works.
			{
				URL:            "https://arxiv.org/abs/2501.00001",
				Title:          "Unread Frontier Work A",
				ReadStatus:     "keep",
				IsFrontierWork: true,
				TopicIDs:       []string{topicAI},
			},
			{
				URL:            "https://arxiv.org/abs/2501.00002",
				Title:          "Unread Frontier Work B",
				ReadStatus:     "maybe",
				IsFrontierWork: true,
				TopicIDs:       []string{topicAI},
			},
		},
	}

	g := BuildAtlas(snap, AtlasFilter{})
	if g.Stats.TotalSources != 4 {
		t.Fatalf("TotalSources = %d, want 4", g.Stats.TotalSources)
	}
	if g.Stats.IndexedPages != 2 {
		t.Fatalf("IndexedPages = %d, want 2", g.Stats.IndexedPages)
	}
	if g.Stats.FrontierWorks != 2 {
		t.Fatalf("FrontierWorks = %d, want 2", g.Stats.FrontierWorks)
	}

	var pdfNode *AtlasNode
	for i := range g.Nodes {
		if g.Nodes[i].Kind == NodeSource && g.Nodes[i].URL == "https://arxiv.org/pdf/1706.03762.pdf" {
			pdfNode = &g.Nodes[i]
			break
		}
	}
	if pdfNode == nil {
		t.Fatalf("missing merged PDF source node")
	}
	if pdfNode.Title != "Attention Is All You Need" {
		t.Fatalf("merged PDF title = %q, want clean works.title fallback", pdfNode.Title)
	}
}
