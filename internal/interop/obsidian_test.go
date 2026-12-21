package interop

import (
	"archive/zip"
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/atlas"
	"web-crawler/internal/knowledge"
)

func readZipMap(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	files := make(map[string]string, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read entry %s: %v", f.Name, err)
		}
		files[f.Name] = string(data)
	}
	return files
}

func TestBuildObsidianVaultComplete(t *testing.T) {
	now := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	pub2025 := time.Date(2025, 9, 1, 0, 0, 0, 0, time.UTC)

	input := VaultInput{
		Title:       "Research Brain",
		GeneratedAt: now,
		Topics: []VaultTopic{
			{
				ID:           "t1",
				Name:         "Квантовые вычисления",
				Intent:       "Отслеживание коррекции ошибок",
				Encyclopedia: "Поверхностные коды снижают логическую ошибку при росте расстояния кода.",
				UpdatedAt:    now,
			},
			{
				ID:        "t2",
				Name:      "Cryptography / Security",
				Intent:    "Post-quantum migration",
				UpdatedAt: now,
			},
		},
		Sources: []VaultSource{
			{
				URL:            "https://nature.com/articles/quantum-bridge",
				Title:          "Quantum Error Correction Below Threshold",
				Domain:         "nature.com",
				DOI:            "10.1038/s41586-025-00010-x",
				Author:         "Acharya, Rajeev",
				ContainerTitle: "Nature",
				Year:           2025,
				PublishedAt:    &pub2025,
				Abstract:       "Surface code suppresses logical error rates exponentially.",
				TopicIDs:       []string{"t1", "t2"},
			},
			{
				URL:      "https://crypt.example.org/pqc-risk",
				Title:    "Post-Quantum Timeline Skepticism",
				Domain:   "crypt.example.org",
				Year:     2026,
				Abstract: "Hardware noise still constrains logical qubit scaling.",
				TopicIDs: []string{"t2"},
			},
		},
		Claims: []VaultClaim{
			{
				ID:               "c1",
				Text:             "Surface codes cut logical error rate below threshold",
				Subject:          "error correction",
				Quote:            "Surface code logical error rates fell by half with each distance step.",
				Languages:        []string{"en", "ru"},
				IndependentTexts: 2,
				Contested:        true,
				CrossLanguage:    true,
				SourceURLs:       []string{"https://nature.com/articles/quantum-bridge"},
				TopicIDs:         []string{"t1", "t2"},
				ContradictsIDs:   []string{"c2"},
			},
			{
				ID:               "c2",
				Text:             "Hardware noise prevents practical cryptographically relevant qubits before 2040",
				Subject:          "error correction",
				Quote:            "Correlated cosmic ray bursts and crosstalk prevent fault-tolerant factoring before 2040.",
				Languages:        []string{"en"},
				IndependentTexts: 1,
				Contested:        true,
				SourceURLs:       []string{"https://crypt.example.org/pqc-risk"},
				TopicIDs:         []string{"t2"},
				ContradictsIDs:   []string{"c1"},
			},
		},
	}

	raw, err := BuildObsidianVault(input)
	if err != nil {
		t.Fatalf("BuildObsidianVault failed: %v", err)
	}

	files := readZipMap(t, raw)

	// Verify 00 - Atlas Index.md
	indexMD, ok := files["00 - Atlas Index.md"]
	if !ok {
		t.Fatalf("missing 00 - Atlas Index.md")
	}
	for _, want := range []string{
		"type: atlas-index",
		"[[Topics/Квантовые вычисления|Квантовые вычисления]]",
		"[[Topics/Cryptography Security|Cryptography / Security]]",
		"[[Sources/Quantum Error Correction Below Threshold|Quantum Error Correction Below Threshold]]",
		"> [!warning] Contested Claims",
	} {
		if !strings.Contains(indexMD, want) {
			t.Errorf("index missing %q:\n%s", want, indexMD)
		}
	}

	// Verify Russian topic preserves Cyrillic filename and Living Encyclopedia prose.
	ruTopic, ok := files["Topics/Квантовые вычисления.md"]
	if !ok {
		t.Fatalf("missing Russian topic file; keys=%v", mapKeys(files))
	}
	for _, want := range []string{
		"type: topic",
		"Поверхностные коды снижают логическую ошибку",
		"> [!warning] Contradictions",
		"[[Sources/Quantum Error Correction Below Threshold|",
		"[[Claims/Surface codes cut logical error rate below threshold|",
	} {
		if !strings.Contains(ruTopic, want) {
			t.Errorf("Russian topic missing %q:\n%s", want, ruTopic)
		}
	}

	// Verify fallback claim synthesis when topic has no custom Encyclopedia prose.
	cryptoTopic, ok := files["Topics/Cryptography Security.md"]
	if !ok {
		t.Fatalf("missing sanitized Cryptography Security topic")
	}
	if !strings.Contains(cryptoTopic, "(`contested`") {
		t.Errorf("expected structured claim synthesis fallback in topic without custom prose:\n%s", cryptoTopic)
	}

	// Verify claim note has verbatim quote, #:~:text= link, supporting source, and contradicting claim.
	claimMD, ok := files["Claims/Surface codes cut logical error rate below threshold.md"]
	if !ok {
		t.Fatalf("missing claim note; keys=%v", mapKeys(files))
	}
	for _, want := range []string{
		"type: claim",
		`epistemic_status: "contested"`,
		"independent_texts: 2",
		"contested: true",
		"#:~:text=",
		"[[Sources/Quantum Error Correction Below Threshold|",
		"[[Claims/Hardware noise prevents practical cryptographically relevant qubits before 2040|",
	} {
		if !strings.Contains(claimMD, want) {
			t.Errorf("claim note missing %q:\n%s", want, claimMD)
		}
	}

	// Verify References/library.bib matches every source's citekey.
	bib, ok := files["References/library.bib"]
	if !ok {
		t.Fatalf("missing References/library.bib")
	}
	bibItems, err := ParseBibTeX(bib)
	if err != nil {
		t.Fatalf("exported library.bib failed ParseBibTeX: %v\n%s", err, bib)
	}
	bibKeys := map[string]bool{}
	for _, item := range bibItems {
		bibKeys[item.CiteKey] = true
	}

	for name, content := range files {
		if !strings.HasPrefix(name, "Sources/") {
			continue
		}
		var citekey string
		for _, line := range strings.Split(content, "\n") {
			if strings.HasPrefix(line, "citekey: ") {
				citekey = strings.Trim(strings.TrimPrefix(line, "citekey: "), `"`)
				break
			}
		}
		if citekey == "" {
			t.Errorf("source %s missing citekey in frontmatter", name)
		}
		if !bibKeys[citekey] {
			t.Errorf("source %s citekey %q not found in References/library.bib (keys=%v)", name, citekey, bibKeys)
		}
	}
}

func TestSanitizeFilenameAndDeduplication(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":                "etc passwd",
		`Report: A/B*C?D"E<F>G|H#I^J[K]L`: "Report A B C D E F G H I J K L",
		"Обзор LLM: модели 2026 года":     "Обзор LLM модели 2026 года",
		"   ...   ": "Untitled",
		"":          "Untitled",
	}
	for raw, want := range cases {
		got := SanitizeFilename(raw)
		if got != want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", raw, got, want)
		}
		if strings.Contains(got, "..") || strings.ContainsAny(got, `/\`) {
			t.Errorf("SanitizeFilename(%q) leaked traversal/path separator: %q", raw, got)
		}
	}

	// Verify colliding titles deduplicate deterministically inside the ZIP.
	input := VaultInput{
		GeneratedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Topics:      []VaultTopic{{ID: "t1", Name: "Topic"}},
		Sources: []VaultSource{
			{URL: "https://a.example.org/1", Title: "Overview: Deep Learning", TopicIDs: []string{"t1"}},
			{URL: "https://b.example.org/2", Title: "Overview/ Deep Learning", TopicIDs: []string{"t1"}},
			{URL: "https://c.example.org/3", Title: "../../Overview: Deep Learning", TopicIDs: []string{"t1"}},
		},
	}

	raw1, err := BuildObsidianVault(input)
	if err != nil {
		t.Fatalf("BuildObsidianVault 1: %v", err)
	}
	files := readZipMap(t, raw1)
	for _, want := range []string{
		"Sources/Overview Deep Learning.md",
		"Sources/Overview Deep Learning (2).md",
		"Sources/Overview Deep Learning (3).md",
	} {
		if _, ok := files[want]; !ok {
			t.Errorf("expected deduplicated file %q; got %v", want, mapKeys(files))
		}
	}

	// Reversing input slices must produce byte-for-byte identical ZIP output.
	slices.Reverse(input.Sources)
	raw2, err := BuildObsidianVault(input)
	if err != nil {
		t.Fatalf("BuildObsidianVault 2: %v", err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Fatalf("BuildObsidianVault output was not deterministic across input order")
	}
}

func TestVaultInputFromAtlas(t *testing.T) {
	now := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	snap := atlas.AtlasSnapshot{
		Topics: []atlas.TopicRecord{
			{ID: "01950000-0000-7000-8000-000000000001", Name: "AI", Intent: "Scaling", Encyclopedia: "Living prose.", UpdatedAt: now},
		},
		Sources: []atlas.SourceRecord{
			{URL: "https://arxiv.org/abs/2501.00001", Title: "Scaling 2025", Year: 2025, DOI: "10.48550/arXiv.2501.00001", TopicIDs: []string{"01950000-0000-7000-8000-000000000001"}},
		},
		Facts: []atlas.FactRecord{
			{ID: "f1", URL: "https://arxiv.org/abs/2501.00001", Claim: "Loss scales smoothly", About: "scaling", Quote: "Test loss decreases smoothly with compute."},
		},
	}
	g := atlas.BuildAtlas(snap, atlas.AtlasFilter{})
	vi := VaultInputFromAtlas(snap, g, now)

	raw, err := BuildObsidianVault(vi)
	if err != nil {
		t.Fatalf("BuildObsidianVault from Atlas failed: %v", err)
	}
	files := readZipMap(t, raw)
	if !strings.Contains(files["Topics/AI.md"], "Living prose.") {
		t.Errorf("expected encyclopedia prose carried over from AtlasSnapshot")
	}
	if _, ok := files["Sources/Scaling 2025.md"]; !ok {
		t.Errorf("expected source note from Atlas")
	}
	if _, ok := files["Claims/Loss scales smoothly.md"]; !ok {
		t.Errorf("expected claim note from Atlas")
	}
}

func TestBuildObsidianVaultWithConcepts(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	concepts := []knowledge.Concept{
		{
			ID:               "c1",
			Slug:             "flash-attention",
			Title:            "FlashAttention",
			Kind:             knowledge.KindMechanism,
			Summary:          "IO-aware tiled attention.",
			BodyMarkdown:     "Avoids materializing the full attention matrix in HBM.",
			Authorship:       knowledge.AuthorshipVerified,
			EpistemicStatus:  knowledge.StatusConsensus,
			IndependentTexts: 3,
			Contested:        false,
			Tags:             []string{"gpu", "transformers"},
			TopicIDs:         []string{"t1"},
			SourceURLs:       []string{"https://arxiv.org/abs/2205.14135"},
			OpenQuestions:    []string{"Does FP8 hurt long-context recall?"},
		},
		{
			ID:               "c2",
			Slug:             "linear-attention",
			Title:            "Linear Attention",
			Kind:             knowledge.KindUserNote,
			Summary:          "Personal note comparing kernelized attention.",
			Authorship:       knowledge.AuthorshipUserNote,
			EpistemicStatus:  knowledge.StatusPersonal,
			IndependentTexts: 0,
			Contested:        true,
			Tags:             []string{"ideas"},
			TopicIDs:         []string{"t1"},
		},
	}
	edges := []knowledge.Edge{
		{
			ID:            "e1",
			FromConceptID: "c1",
			ToConceptID:   "c2",
			Relation:      knowledge.RelContrastsWith,
			Rationale:     "Exact softmax vs kernel approximation.",
		},
		{
			ID:            "e2",
			FromConceptID: "c2",
			ToConceptID:   "c1",
			Relation:      knowledge.RelCauses,
			Rationale:     "Motivates hardware-aware exact kernels.",
		},
	}

	input := VaultInput{
		Title:       "Research Brain",
		GeneratedAt: now,
		Topics:      []VaultTopic{{ID: "t1", Name: "Systems", Slug: "systems", UpdatedAt: now}},
		Sources:     []VaultSource{{URL: "https://arxiv.org/abs/2205.14135", Title: "FlashAttention Paper", Year: 2022, TopicIDs: []string{"t1"}}},
		Concepts:    VaultConceptsFromKnowledge(concepts, edges),
	}

	raw1, err := BuildObsidianVault(input)
	if err != nil {
		t.Fatalf("BuildObsidianVault with concepts: %v", err)
	}
	files := readZipMap(t, raw1)

	indexMD := files["00 - Atlas Index.md"]
	if !strings.Contains(indexMD, "concepts: 2") || !strings.Contains(indexMD, "[[Concepts/flash-attention|FlashAttention]]") {
		t.Errorf("index missing concepts section:\n%s", indexMD)
	}

	c1MD, ok := files["Concepts/flash-attention.md"]
	if !ok {
		t.Fatalf("missing Concepts/flash-attention.md; keys=%v", mapKeys(files))
	}
	for _, want := range []string{
		"type: concept",
		`title: "FlashAttention"`,
		`kind: "mechanism"`,
		`authorship: "verified"`,
		`epistemic_status: "consensus"`,
		"independent_texts: 3",
		"contested: false",
		`  - "gpu"`,
		`  - "Systems"`,
		"contrasts_with:: [[Concepts/linear-attention|Linear Attention]]",
		"Does FP8 hurt long-context recall?",
		"[[Topics/Systems|Systems]]",
		"[[Sources/FlashAttention Paper|FlashAttention Paper]][^1]",
		"[^1]: FlashAttention Paper — https://arxiv.org/abs/2205.14135",
	} {
		if !strings.Contains(c1MD, want) {
			t.Errorf("Concepts/flash-attention.md missing %q:\n%s", want, c1MD)
		}
	}

	c2MD, ok := files["Concepts/linear-attention.md"]
	if !ok {
		t.Fatalf("missing Concepts/linear-attention.md")
	}
	for _, want := range []string{
		`authorship: "user_note"`,
		`epistemic_status: "personal"`,
		"causes:: [[Concepts/flash-attention|FlashAttention]]",
	} {
		if !strings.Contains(c2MD, want) {
			t.Errorf("Concepts/linear-attention.md missing %q:\n%s", want, c2MD)
		}
	}

	// Deterministic across reversed concept input order.
	slices.Reverse(input.Concepts)
	raw2, err := BuildObsidianVault(input)
	if err != nil {
		t.Fatalf("BuildObsidianVault reversed: %v", err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Fatalf("BuildObsidianVault with concepts was not deterministic")
	}
}

func mapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
