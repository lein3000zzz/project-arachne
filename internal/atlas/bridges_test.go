package atlas

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestBuildAtlasSemanticBridgesAndBacklinks(t *testing.T) {
	idRust := "01950000-0000-7000-8000-000000000101"
	idKernel := "01950000-0000-7000-8000-000000000102"
	idCompilers := "01950000-0000-7000-8000-000000000103"
	idCooking := "01950000-0000-7000-8000-000000000104"

	snap := AtlasSnapshot{
		Topics: []TopicRecord{
			{ID: idRust, Name: "Rust Systems", Tags: []string{"#Systems", "memory"}},
			{ID: idKernel, Name: "OS Kernels", Tags: []string{"systems"}},
			{ID: idCompilers, Name: "Compiler Design", Tags: []string{"ir"}},
			{ID: idCooking, Name: "Sourdough Baking", Tags: []string{"food"}},
		},
		Sources: []SourceRecord{
			{
				URL:      "https://doc.rust-lang.org/nomicon/ownership.html",
				Title:    "The Rustonomicon: Ownership",
				TopicIDs: []string{idRust},
			},
			{
				URL:      "https://kernel.example.org/slab-allocator",
				Title:    "Slab Allocator Internals",
				TopicIDs: []string{idKernel},
			},
			{
				URL:      "https://doc.rust-lang.org/rustc/codegen.html",
				Title:    "Rustc Codegen Architecture",
				TopicIDs: []string{idCompilers},
			},
			{
				URL:      "https://papers.example.org/region-inference",
				Title:    "Region-Based Memory Management",
				TopicIDs: []string{idRust, idKernel},
			},
			{
				URL:      "https://foundation.example.org/llvm-alias-analysis",
				Title:    "LLVM Alias Analysis",
				TopicIDs: []string{idCompilers},
			},
			{
				URL:      "https://baking.example.org/hydration",
				Title:    "High Hydration Crumb Structure",
				TopicIDs: []string{idCooking},
			},
		},
		Citations: []CitationRecord{
			// Both Rust and Compilers cite LLVM Alias Analysis from distinct sources.
			{FromURL: "https://doc.rust-lang.org/nomicon/ownership.html", ToURL: "https://foundation.example.org/llvm-alias-analysis"},
			{FromURL: "https://doc.rust-lang.org/rustc/codegen.html", ToURL: "https://foundation.example.org/llvm-alias-analysis"},
		},
		Facts: []FactRecord{
			{
				ID:    "f-rust-1",
				URL:   "https://doc.rust-lang.org/nomicon/ownership.html",
				Claim: "Borrow checking prevents use-after-free at compile time.",
				About: "Memory Safety ",
				Quote: "Compile-time borrow checking eliminates dangling references.",
			},
			{
				ID:    "f-kernel-1",
				URL:   "https://kernel.example.org/slab-allocator",
				Claim: "Slab caches isolate object lifetimes per type.",
				About: "memory safety",
				Quote: "Dedicated slab caches reduce cross-type memory corruption.",
			},
			{
				ID:    "f-kernel-2",
				URL:   "https://kernel.example.org/slab-allocator",
				Claim: "Per-CPU magazines eliminate global lock contention.",
				About: "Allocators",
				Quote: "Per-CPU magazines avoid taking the global heap lock.",
			},
			{
				ID:    "f-comp-1",
				URL:   "https://doc.rust-lang.org/rustc/codegen.html",
				Claim: "Noalias metadata unlocks aggressive loop vectorization.",
				About: "memory safety.",
				Quote: "Mutable references emit LLVM noalias attributes.",
			},
		},
	}

	graph := BuildAtlas(snap, AtlasFilter{})

	semByPair := map[[2]string]AtlasEdge{}
	for _, e := range graph.Edges {
		if e.Kind == EdgeSemanticBridge {
			semByPair[[2]string{e.From, e.To}] = e
		}
	}

	// Rust <-> Kernel share tag #systems and subject "memory safety".
	rustKernel, ok := semByPair[[2]string{"topic:" + idRust, "topic:" + idKernel}]
	if !ok {
		t.Fatalf("expected semantic_bridge between Rust and Kernel; edges=%+v", semByPair)
	}
	if !slices.Equal(rustKernel.SharedTags, []string{"systems"}) {
		t.Errorf("Rust<->Kernel SharedTags = %v, want [systems]", rustKernel.SharedTags)
	}
	if !slices.Equal(rustKernel.SharedSubjects, []string{"memory safety"}) {
		t.Errorf("Rust<->Kernel SharedSubjects = %v, want [memory safety]", rustKernel.SharedSubjects)
	}

	// Rust <-> Compilers share domain doc.rust-lang.org, subject "memory safety", and co-cited LLVM paper.
	rustComp, ok := semByPair[[2]string{"topic:" + idRust, "topic:" + idCompilers}]
	if !ok {
		t.Fatalf("expected semantic_bridge between Rust and Compilers")
	}
	if !slices.Contains(rustComp.SharedDomains, "doc.rust-lang.org") {
		t.Errorf("Rust<->Compilers SharedDomains = %v, want doc.rust-lang.org", rustComp.SharedDomains)
	}
	if !slices.Equal(rustComp.SharedSubjects, []string{"memory safety"}) {
		t.Errorf("Rust<->Compilers SharedSubjects = %v, want [memory safety]", rustComp.SharedSubjects)
	}
	if rustComp.SharedCitations != 1 {
		t.Errorf("Rust<->Compilers SharedCitations = %d, want 1", rustComp.SharedCitations)
	}

	// Cooking has no bridges to anyone.
	for pair := range semByPair {
		if pair[0] == "topic:"+idCooking || pair[1] == "topic:"+idCooking {
			t.Errorf("unexpected semantic bridge involving isolated Cooking topic: %v", pair)
		}
	}

	// BacklinksForTopic(Rust) should return Kernel and Compilers sorted descending by score.
	backlinks := BacklinksForTopic(graph, uuid.MustParse(idRust))
	if len(backlinks) != 2 {
		t.Fatalf("BacklinksForTopic(Rust) len = %d, want 2: %+v", len(backlinks), backlinks)
	}
	if backlinks[0].Score < backlinks[1].Score {
		t.Errorf("backlinks not sorted descending by score: %+v", backlinks)
	}

	byPeer := map[string]TopicBacklink{}
	for _, bl := range backlinks {
		byPeer[bl.TopicID] = bl
		if bl.Reason == "" || bl.TopicName == "" {
			t.Errorf("incomplete backlink metadata: %+v", bl)
		}
	}
	if bl := byPeer[idKernel]; bl.SharedSources != 1 || !slices.Equal(bl.SharedTags, []string{"systems"}) || !slices.Equal(bl.SharedSubjects, []string{"memory safety"}) {
		t.Errorf("unexpected Kernel backlink: %+v", bl)
	}
	if bl := byPeer[idCompilers]; bl.SharedSources != 0 || !slices.Equal(bl.SharedSubjects, []string{"memory safety"}) || !strings.Contains(bl.Reason, "memory safety") {
		t.Errorf("unexpected Compilers backlink: %+v", bl)
	}

	// Isolated topic has zero backlinks (non-nil empty slice).
	if got := BacklinksForTopic(graph, uuid.MustParse(idCooking)); got == nil || len(got) != 0 {
		t.Errorf("BacklinksForTopic(Cooking) = %#v, want empty slice", got)
	}
	if got := BacklinksForTopic(graph, uuid.Nil); got == nil || len(got) != 0 {
		t.Errorf("BacklinksForTopic(Nil) = %#v, want empty slice", got)
	}
}

func TestBuildAtlasNoTagLeakageAcrossSharedSource(t *testing.T) {
	idA := "01950000-0000-7000-8000-000000000201"
	idB := "01950000-0000-7000-8000-000000000202"

	snap := AtlasSnapshot{
		Topics: []TopicRecord{
			{ID: idA, Name: "Topic A", Tags: []string{"only-a"}},
			{ID: idB, Name: "Topic B", Tags: []string{"only-b"}},
		},
		Sources: []SourceRecord{
			{
				URL:      "https://shared.example.org/bridge-paper",
				Title:    "Shared Bridge Paper",
				TopicIDs: []string{idA, idB},
			},
		},
	}

	graph := BuildAtlas(snap, AtlasFilter{})
	for _, e := range graph.Edges {
		if e.Kind == EdgeSemanticBridge {
			t.Fatalf("expected no semantic_bridge from shared URL alone (tag/domain must not leak), got %+v", e)
		}
	}

	// Hard bridge still produces a backlink.
	bls := BacklinksForTopic(graph, uuid.MustParse(idA))
	if len(bls) != 1 || bls[0].TopicID != idB || bls[0].SharedSources != 1 || len(bls[0].SharedTags) != 0 {
		t.Fatalf("unexpected backlinks for shared-source pair: %+v", bls)
	}
}

func TestBuildAtlasCleansJunkDisplayTitles(t *testing.T) {
	idA := "01950000-0000-7000-8000-000000000301"
	snap := AtlasSnapshot{
		Topics: []TopicRecord{{ID: idA, Name: "Systems"}},
		Sources: []SourceRecord{
			{
				URL:      "https://example.org/papers/zero-copy-io.pdf",
				Title:    "i",
				Year:     2025,
				TopicIDs: []string{idA},
			},
			{
				URL:      "https://example.org/papers/2026-draft",
				Title:    "Just a moment...",
				Abstract: "Deterministic Concurrency Control in Distributed Databases\nMore abstract text.",
				Year:     2026,
				TopicIDs: []string{idA},
			},
		},
	}

	graph := BuildAtlas(snap, AtlasFilter{})

	nodeTitles := map[string]string{}
	for _, n := range graph.Nodes {
		if n.Kind == NodeSource {
			nodeTitles[n.URL] = n.Label
			if n.Title != n.Label {
				t.Errorf("source %s: Title=%q != Label=%q", n.URL, n.Title, n.Label)
			}
		}
	}
	if nodeTitles["https://example.org/papers/zero-copy-io.pdf"] != "zero copy io" {
		t.Errorf("junk title 'i' cleaned to %q, want %q", nodeTitles["https://example.org/papers/zero-copy-io.pdf"], "zero copy io")
	}
	if nodeTitles["https://example.org/papers/2026-draft"] != "Deterministic Concurrency Control in Distributed Databases" {
		t.Errorf("interstitial title cleaned to %q", nodeTitles["https://example.org/papers/2026-draft"])
	}

	timelineTitles := map[string]string{}
	for _, ti := range graph.Timeline {
		timelineTitles[ti.URL] = ti.Title
	}
	if timelineTitles["https://example.org/papers/zero-copy-io.pdf"] != "zero copy io" {
		t.Errorf("timeline junk title cleaned to %q", timelineTitles["https://example.org/papers/zero-copy-io.pdf"])
	}
}
