package bundle

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/facts"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"
	"web-crawler/internal/matrices"
	"web-crawler/internal/research"
)

func readZipEntries(t *testing.T, data []byte) ([]string, map[string][]byte) {
	t.Helper()

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}

	names := make([]string, 0, len(zr.File))
	files := make(map[string][]byte, len(zr.File))

	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}

		body, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}

		if len(body) == 0 {
			t.Errorf("zip entry %s is empty", f.Name)
		}

		names = append(names, f.Name)
		files[f.Name] = body
	}

	return names, files
}

func TestBuildFullAuditBundleDeterministicAndValid(t *testing.T) {
	now := time.Date(2026, 6, 15, 14, 30, 0, 0, time.UTC)
	pub1 := time.Date(2024, 3, 10, 0, 0, 0, 0, time.UTC)
	fetched1 := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)

	protocol := labs.Protocol{
		ResearchQuestion:  "What improves cycle life in solid-state batteries?",
		InclusionCriteria: []string{"experimental cell testing", "room temperature"},
		ExclusionCriteria: []string{"pure simulation"},
		MinYear:           2020,
		MaxYear:           2026,
		Languages:         []string{"en", "de"},
		SourceTypes:       []string{"paper", "preprint"},
		Notes:             "Prioritize multi-lab replications.",
	}

	works := []research.Work{
		{
			ID:         "w-2",
			URL:        "https://arxiv.org/abs/2403.00001",
			Kind:       research.KindPaper,
			Title:      "Sulfide Electrolytes & Interface Stability",
			Year:       2024,
			DOI:        "10.48550/arxiv.2403.00001",
			OpenAlexID: "W12345",
			Verdict:    research.VerdictKeep,
			Reason:     "Matches inclusion: experimental cell testing",
			SourceID:   "src-1",
			Read:       research.ReadIn,
			Finds:      []research.Find{{Channel: research.ChannelSearch}, {Channel: research.ChannelReference}},
		},
		{
			ID:       "w-1",
			URL:      "https://example.org/blog/hype",
			Kind:     research.KindWeb,
			Title:    "Hype post",
			Year:     2021,
			Verdict:  research.VerdictDrop,
			Reason:   "Violates exclusion: marketing piece",
			Finds:    []research.Find{{Channel: research.ChannelSearch}},
		},
		{
			ID:       "w-3",
			URL:      "https://publisher.example/paywalled",
			Kind:     research.KindPaper,
			Title:    "Paywalled Study",
			Year:     2023,
			Verdict:  research.VerdictKeep,
			SourceID: "src-2",
			Read:     research.ReadBlocked,
			Finds:    []research.Find{{Channel: research.ChannelCiting}},
		},
	}

	prisma := research.BuildPRISMA(works, 1, 8, map[string]int{"navigation_only": 1})

	graph := &facts.EvidenceGraph{
		Claims: []facts.GraphClaim{{ID: "c-1", Claim: "Sulfide coatings extend cycle life by 30%."}},
		Sources: []facts.GraphSource{
			{URL: "https://arxiv.org/abs/2403.00001", Title: "Sulfide Electrolytes & Interface Stability", Host: "arxiv.org", Published: &pub1, FactCount: 8},
		},
		Edges:    []facts.GraphEdge{{From: "https://arxiv.org/abs/2403.00001", To: "c-1", Kind: facts.EdgeSupports}},
		Stats:    facts.GraphStats{Claims: 1, Sources: 1, SupportEdges: 1},
		Pages:    1,
		Digested: 1,
	}

	hyps := []hypotheses.Hypothesis{
		{
			ID:          "h-1",
			LabID:       "lab-1",
			Statement:   "Thin halide coatings reduce dendrite propagation.",
			Status:      hypotheses.StatusSupported,
			EvaluatedAt: &now,
			Dossier: &hypotheses.Dossier{
				Summary: "Supported by 1 independent study.",
				Health:  hypotheses.Health{SupportingTexts: 1, FactsChecked: 8},
			},
		},
	}

	mats := []matrices.Matrix{
		{
			ID:      "m-1",
			LabID:   "lab-1",
			Title:   "Electrolyte Benchmark",
			Status:  matrices.StatusDone,
			Columns: []matrices.Column{{Key: "conductivity", Name: "Conductivity"}},
		},
	}

	input := Input{
		Lab: labs.Lab{
			ID:       "lab-1",
			Name:     "Solid-State Batteries",
			Topic:    "electrolytes and interfaces",
			Sources:  2,
			Pages:    1,
			Protocol: protocol,
		},
		GeneratedAt: now,
		Protocol:    protocol,
		PRISMA:      prisma,
		Works:       works,
		Sources: []labs.Source{
			{ID: "src-1", LabID: "lab-1", Kind: labs.KindResearch, URL: "https://arxiv.org/abs/2403.00001"},
			{ID: "src-manual", LabID: "lab-1", Kind: labs.KindLink, URL: "https://battery.example.org/report"},
		},
		Pages: []labs.Page{
			{URL: "https://arxiv.org/abs/2403.00001", Title: "Sulfide Electrolytes & Interface Stability", Status: 200, FetchedAt: &fetched1},
			{URL: "https://battery.example.org/report", Title: "Annual Battery Report", Status: 200, FetchedAt: &fetched1},
		},
		QualityPages: []labs.QualityPage{
			{URL: "https://arxiv.org/abs/2403.00001", Hash: "sha256-abc123", Decision: "index"},
			{URL: "https://battery.example.org/report", Hash: "sha256-def456", Decision: "index"},
		},
		EvidenceGraph: graph,
		Hypotheses:    hyps,
		Matrices:      mats,
	}

	raw1, err := Build(input)
	if err != nil {
		t.Fatalf("Build #1: %v", err)
	}

	raw2, err := Build(input)
	if err != nil {
		t.Fatalf("Build #2: %v", err)
	}

	if !bytes.Equal(raw1, raw2) {
		t.Fatal("Build output is not byte-for-byte deterministic")
	}

	names, files := readZipEntries(t, raw1)

	wantNames := []string{
		"README.md",
		"bibliography.bib",
		"evidence-graph.json",
		"hypotheses.json",
		"hypotheses.md",
		"manifest.json",
		"matrices.json",
		"prisma.json",
		"protocol.json",
	}

	if !slices.Equal(names, wantNames) {
		t.Fatalf("zip entries = %v, want %v", names, wantNames)
	}

	// Verify all JSON files parse cleanly.
	for _, jf := range []string{"protocol.json", "prisma.json", "manifest.json", "evidence-graph.json", "hypotheses.json", "matrices.json"} {
		if !json.Valid(files[jf]) {
			t.Errorf("%s is not valid JSON:\n%s", jf, files[jf])
		}
	}

	// Verify manifest contents and sorting.
	var manifest []ManifestEntry
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil {
		t.Fatalf("unmarshal manifest.json: %v", err)
	}

	if len(manifest) != 4 {
		t.Fatalf("manifest len = %d, want 4: %+v", len(manifest), manifest)
	}

	if manifest[0].URL != "https://arxiv.org/abs/2403.00001" ||
		manifest[0].ContentHash != "sha256-abc123" ||
		manifest[0].PublishedAt == nil ||
		manifest[0].FetchedAt == nil ||
		manifest[0].DOI != "10.48550/arxiv.2403.00001" {
		t.Errorf("manifest[0] = %+v", manifest[0])
	}

	// Verify README content.
	readme := string(files["README.md"])
	for _, want := range []string{
		"# Audit Bundle: Solid-State Batteries",
		"2026-06-15T14:30:00Z",
		"What improves cycle life in solid-state batteries?",
		"## PRISMA Screening Funnel",
		"| Identified (total finds) | 4 |",
		"| Duplicates removed | 1 |",
		"| Included (indexed) | 1 |",
		"**Hypotheses:** 1",
		"**Evidence matrices:** 1",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md missing %q:\n%s", want, readme)
		}
	}

	// Verify hypotheses.md content.
	hypMD := string(files["hypotheses.md"])
	if !strings.Contains(hypMD, "Thin halide coatings reduce dendrite propagation.") {
		t.Errorf("hypotheses.md missing statement:\n%s", hypMD)
	}

	// Verify bibliography.bib contains only included entries (not dropped/blocked), with escaped '&' and DOI.
	bib := string(files["bibliography.bib"])
	if !strings.Contains(bib, "@online{arxiv2024sulfide,") {
		t.Errorf("bibliography.bib missing arxiv entry:\n%s", bib)
	}
	if !strings.Contains(bib, `title = {Sulfide Electrolytes \& Interface Stability}`) {
		t.Errorf("bibliography.bib did not escape ampersand:\n%s", bib)
	}
	if !strings.Contains(bib, `doi = {10.48550/arxiv.2403.00001}`) {
		t.Errorf("bibliography.bib missing doi:\n%s", bib)
	}
	if !strings.Contains(bib, "https://battery.example.org/report") {
		t.Errorf("bibliography.bib missing included manual page:\n%s", bib)
	}
	if strings.Contains(bib, "hype") || strings.Contains(bib, "paywalled") {
		t.Errorf("bibliography.bib should exclude dropped and blocked works:\n%s", bib)
	}
}

func TestBuildMinimalBundleOmitsOptionalFiles(t *testing.T) {
	raw, err := Build(Input{
		Lab:         labs.Lab{ID: "lab-empty", Name: "Empty Lab"},
		GeneratedAt: time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Build minimal: %v", err)
	}

	names, files := readZipEntries(t, raw)

	want := []string{"README.md", "bibliography.bib", "manifest.json", "prisma.json", "protocol.json"}
	if !slices.Equal(names, want) {
		t.Fatalf("minimal zip entries = %v, want %v", names, want)
	}

	if strings.TrimSpace(string(files["manifest.json"])) != "[]" {
		t.Errorf("empty manifest.json = %q, want []", files["manifest.json"])
	}

	if !strings.Contains(string(files["bibliography.bib"]), "No included sources") {
		t.Errorf("empty bibliography.bib = %q", files["bibliography.bib"])
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"Solid-State Batteries":           "solid-state-batteries",
		"  CRISPR / Cas9 (2020–2026)!  ":  "crispr-cas9-2020-2026",
		"   ":                             "lab",
		"!!!":                             "lab",
		strings.Repeat("a", 80):           strings.Repeat("a", 48),
	}

	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}
