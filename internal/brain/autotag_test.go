package brain

import (
	"slices"
	"testing"
)

func TestComputeTopicTagsNoCrossContamination(t *testing.T) {
	tags := ComputeTopicTags(AutoTagInput{
		Name:              "Napoleon history",
		Description:       "Overview of Napoleon Bonaparte and European military campaigns",
		SourceTitles:      []string{"The History of Napoleon's Campaigns in Europe", "A Study of Waterloo"},
		ExistingCanonical: []string{"rust", "go", "kubernetes", "compiler", "systems-programming"},
	})

	if len(tags) == 0 || len(tags) > 5 {
		t.Fatalf("unexpected tag count: %v", tags)
	}
	if !slices.Contains(tags, "napoleon") || !slices.Contains(tags, "history") {
		t.Fatalf("expected napoleon and history in %v", tags)
	}
	for _, forbidden := range []string{"rust", "go", "kubernetes", "compiler", "systems-programming"} {
		if slices.Contains(tags, forbidden) {
			t.Fatalf("contaminated with unrelated canonical tag %q: %v", forbidden, tags)
		}
	}
}

func TestComputeTopicTagsNapoleonMinimalName(t *testing.T) {
	tags := ComputeTopicTags(AutoTagInput{
		Name:              "Napoleon history",
		ExistingCanonical: []string{"rust", "go"},
	})

	want := []string{"napoleon", "history"}
	if !slices.Equal(tags, want) {
		t.Fatalf("ComputeTopicTags = %v, want %v", tags, want)
	}
}

func TestComputeTopicTagsCanonicalReuseWhenRelevant(t *testing.T) {
	t.Run("stem reuse avoids synonym sprawl", func(t *testing.T) {
		tags := ComputeTopicTags(AutoTagInput{
			Name:              "Lithium Batteries",
			Description:       "Electrolytes and dendrite suppression in solid electrolytes",
			Subjects:          []string{"electrolytes", "batteries"},
			ExistingCanonical: []string{"battery", "electrolyte", "rust", "go"},
		})

		if !slices.Contains(tags, "battery") {
			t.Fatalf("expected canonical 'battery' to be reused, got %v", tags)
		}
		if slices.Contains(tags, "batteries") {
			t.Fatalf("expected 'batteries' to collapse into canonical 'battery', got %v", tags)
		}
		if !slices.Contains(tags, "electrolyte") {
			t.Fatalf("expected canonical 'electrolyte' to be reused, got %v", tags)
		}
		if slices.Contains(tags, "rust") || slices.Contains(tags, "go") {
			t.Fatalf("unrelated canonical tags leaked: %v", tags)
		}
	})

	t.Run("multi-word canonical bigram reuse suppresses redundant parts", func(t *testing.T) {
		tags := ComputeTopicTags(AutoTagInput{
			Name:              "Distributed Systems Architecture",
			Description:       "Consensus protocols for distributed systems and Raft replication",
			ExistingCanonical: []string{"distributed-systems", "machine-learning", "rust"},
		})

		if !slices.Contains(tags, "distributed-systems") {
			t.Fatalf("expected canonical bigram 'distributed-systems', got %v", tags)
		}
		if slices.Contains(tags, "distributed") || slices.Contains(tags, "systems") {
			t.Fatalf("redundant unigrams should be suppressed when bigram is selected: %v", tags)
		}
		if slices.Contains(tags, "machine-learning") || slices.Contains(tags, "rust") {
			t.Fatalf("unrelated canonical tags leaked: %v", tags)
		}
	})
}

func TestComputeTopicTagsRussianText(t *testing.T) {
	tags := ComputeTopicTags(AutoTagInput{
		Name:              "Квантовая физика и вычисления",
		Description:       "Обзор алгоритмов квантовых вычислений и коррекции ошибок кубитов",
		Subtopics:         []string{"Кубиты", "Квантовые алгоритмы"},
		SourceTitles:      []string{"Введение в квантовую физику", "Исследование стабильности кубитов"},
		ExistingCanonical: []string{"физика", "rust", "go"},
	})

	if len(tags) == 0 || len(tags) > 5 {
		t.Fatalf("unexpected Russian tag count: %v", tags)
	}
	if !slices.Contains(tags, "физика") {
		t.Fatalf("expected canonical Russian tag 'физика', got %v", tags)
	}
	for _, noise := range []string{"обзор", "введение", "исследование", "и", "в", "rust", "go"} {
		if slices.Contains(tags, noise) {
			t.Fatalf("unexpected stopword/noise/unrelated tag %q in %v", noise, tags)
		}
	}
}

func TestComputeTopicTagsRejectedSuppression(t *testing.T) {
	tags := ComputeTopicTags(AutoTagInput{
		Name:              "Napoleon History and Warfare",
		Description:       "Military history of France under Napoleon",
		SourceTitles:      []string{"History of France", "Napoleon Warfare"},
		ExistingCanonical: []string{"history", "napoleon"},
		Rejected:          []string{"#History", "WARFARE"},
	})

	if slices.Contains(tags, "history") || slices.Contains(tags, "warfare") {
		t.Fatalf("rejected tags must never be returned, got %v", tags)
	}
	if !slices.Contains(tags, "napoleon") {
		t.Fatalf("expected non-rejected tag 'napoleon', got %v", tags)
	}
}

func TestComputeTopicTagsNoiseFilteringAndFallback(t *testing.T) {
	t.Run("filters generic noise when domain terms exist", func(t *testing.T) {
		tags := ComputeTopicTags(AutoTagInput{
			Name:        "Performance Study and Overview of Postgres Indexing",
			Description: "A comprehensive analysis and comparison guide using B-tree approaches",
		})

		if !slices.Contains(tags, "postgres") || !slices.Contains(tags, "indexing") {
			t.Fatalf("expected domain terms postgres and indexing, got %v", tags)
		}
		for _, noise := range []string{"performance", "study", "overview", "analysis", "comparison", "guide", "using", "approaches"} {
			if slices.Contains(tags, noise) {
				t.Fatalf("generic noise word %q should be filtered: %v", noise, tags)
			}
		}
	})

	t.Run("falls back to soft noise word when only candidate", func(t *testing.T) {
		tags := ComputeTopicTags(AutoTagInput{
			Name: "Systems",
		})
		if !slices.Equal(tags, []string{"systems"}) {
			t.Fatalf("expected fallback ['systems'], got %v", tags)
		}
	})

	t.Run("empty input returns empty non-nil slice", func(t *testing.T) {
		tags := ComputeTopicTags(AutoTagInput{Name: "the and of 2025"})
		if tags == nil || len(tags) != 0 {
			t.Fatalf("expected empty non-nil slice, got %#v", tags)
		}
	})
}

func TestComputeTopicTagsDeterminismAndMaxTags(t *testing.T) {
	in1 := AutoTagInput{
		Name:              "Solid-State Lithium Batteries",
		Description:       "Ceramic electrolytes, garnet lattices, sulfide conductors, and anode interfaces",
		Subtopics:         []string{"Sulfide Electrolytes", "Garnet Ceramics", "Lithium Metal Anodes"},
		Subjects:          []string{"electrolytes", "dendrites", "conductivity"},
		SourceTitles:      []string{"Sulfide Solid Electrolytes for Batteries", "Dendrite Growth in Lithium Anodes"},
		ExistingCanonical: []string{"batteries", "battery", "solid-state", "rust"},
		MaxTags:           3,
	}
	in2 := in1
	in2.ExistingCanonical = []string{"rust", "solid-state", "battery", "batteries"}

	got1 := ComputeTopicTags(in1)
	got2 := ComputeTopicTags(in2)

	if len(got1) != 3 {
		t.Fatalf("len = %d, want 3: %v", len(got1), got1)
	}
	if !slices.Equal(got1, got2) {
		t.Fatalf("non-deterministic output across canonical ordering: %v vs %v", got1, got2)
	}
}

func TestComputePageTags(t *testing.T) {
	title := "Borrow Checker Internals in Rust"
	body := `
	The Rust compiler enforces memory safety via ownership, lifetimes, and the borrow checker.
	Unlike garbage collection, ownership tracking happens at compile time without runtime overhead.
	See https://doc.rust-lang.org/nomicon/index.html for details on lifetimes and borrow checking.
	`
	tags := ComputePageTags(title, body, []string{"rust", "go", "napoleon", "borrow-checker"})

	if !slices.Contains(tags, "rust") || !slices.Contains(tags, "borrow-checker") {
		t.Fatalf("expected rust and borrow-checker, got %v", tags)
	}
	for _, bad := range []string{"go", "napoleon", "https", "org", "html"} {
		if slices.Contains(tags, bad) {
			t.Fatalf("unexpected tag %q in page tags: %v", bad, tags)
		}
	}
	if len(tags) > 5 {
		t.Fatalf("expected at most 5 tags, got %v", tags)
	}
}

func TestAutoTagFiltersSerializationLiterals(t *testing.T) {
	literals := []string{"null", "undefined", "nil", "nan", "true", "false", "none", "void"}

	tags := ComputeTopicTags(AutoTagInput{
		Name:              "Postgres JSONB Handling of null undefined nil NaN true false none void",
		Description:       "Handling null and undefined fields cleanly in Postgres",
		ExistingCanonical: append([]string{"postgres"}, literals...),
	})
	if !slices.Contains(tags, "postgres") {
		t.Fatalf("expected postgres tag, got %v", tags)
	}
	for _, lit := range literals {
		if slices.Contains(tags, lit) {
			t.Fatalf("serialization literal %q must never be emitted as a tag: %v", lit, tags)
		}
	}

	// Even when serialization literals are the only words present, return empty slice.
	onlyLiterals := ComputePageTags("null undefined nil", "NaN true false none void null", literals)
	if len(onlyLiterals) != 0 {
		t.Fatalf("expected no tags for literal-only input, got %v", onlyLiterals)
	}
}
