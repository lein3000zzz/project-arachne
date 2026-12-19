package diagnostics

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/copies"
	"web-crawler/internal/hypotheses"
)

func almostEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func testSketch(t *testing.T, text string) copies.Sketch {
	t.Helper()
	sk := copies.SketchOf(copies.SetOf(text))
	if len(sk) == 0 {
		t.Fatalf("test text too short for MinHash sketch: %q", text)
	}
	return sk
}

func dateUTC(year int, month time.Month, day int) *time.Time {
	t := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	return &t
}

func TestEntropyMetrics(t *testing.T) {
	t.Run("empty and non-positive counts", func(t *testing.T) {
		for _, counts := range []map[string]int{nil, {}, {"a": 0, "b": -2}} {
			if got := ShannonEntropy(counts); got != 0 {
				t.Errorf("ShannonEntropy(%v) = %v, want 0", counts, got)
			}
			if got := NormalizedEvenness(counts); got != 0 {
				t.Errorf("NormalizedEvenness(%v) = %v, want 0", counts, got)
			}
			if got := EffectiveCount(counts); got != 0 {
				t.Errorf("EffectiveCount(%v) = %v, want 0", counts, got)
			}
			if got := GiniCoefficient(counts); got != 0 {
				t.Errorf("GiniCoefficient(%v) = %v, want 0", counts, got)
			}
			if got := TopShare(counts, 1); got != 0 {
				t.Errorf("TopShare(%v, 1) = %v, want 0", counts, got)
			}
		}
	})

	t.Run("single bucket", func(t *testing.T) {
		c := map[string]int{"only.dev": 7}
		if got := ShannonEntropy(c); got != 0 {
			t.Errorf("H = %v, want 0", got)
		}
		if got := NormalizedEvenness(c); got != 1 {
			t.Errorf("J = %v, want 1", got)
		}
		if got := EffectiveCount(c); got != 1 {
			t.Errorf("Neff = %v, want 1", got)
		}
		if got := GiniCoefficient(c); got != 0 {
			t.Errorf("Gini = %v, want 0", got)
		}
		if got := TopShare(c, 1); got != 1 {
			t.Errorf("TopShare(1) = %v, want 1", got)
		}
		if got := TopShare(c, 0); got != 0 {
			t.Errorf("TopShare(0) = %v, want 0", got)
		}
	})

	t.Run("uniform distribution", func(t *testing.T) {
		c := map[string]int{"a.dev": 5, "b.dev": 5, "c.dev": 5, "d.dev": 5}
		if got := ShannonEntropy(c); !almostEqual(got, 2.0, 1e-9) {
			t.Errorf("H = %v, want 2.0", got)
		}
		if got := NormalizedEvenness(c); !almostEqual(got, 1.0, 1e-9) {
			t.Errorf("J = %v, want 1.0", got)
		}
		if got := EffectiveCount(c); !almostEqual(got, 4.0, 1e-9) {
			t.Errorf("Neff = %v, want 4.0", got)
		}
		if got := GiniCoefficient(c); !almostEqual(got, 0.0, 1e-9) {
			t.Errorf("Gini = %v, want 0.0", got)
		}
		if got := TopShare(c, 1); !almostEqual(got, 0.25, 1e-9) {
			t.Errorf("TopShare(1) = %v, want 0.25", got)
		}
		if got := TopShare(c, 3); !almostEqual(got, 0.75, 1e-9) {
			t.Errorf("TopShare(3) = %v, want 0.75", got)
		}
	})

	t.Run("skewed distribution", func(t *testing.T) {
		c := map[string]int{"mono.dev": 97, "b.dev": 1, "c.dev": 1, "d.dev": 1}
		if got := GiniCoefficient(c); !almostEqual(got, 0.72, 1e-9) {
			t.Errorf("Gini = %v, want 0.72", got)
		}
		if got := TopShare(c, 1); !almostEqual(got, 0.97, 1e-9) {
			t.Errorf("TopShare(1) = %v, want 0.97", got)
		}
		if got := ShannonEntropy(c); got <= 0 || got >= 0.3 {
			t.Errorf("H = %v, expected in (0, 0.3)", got)
		}
		if got := EffectiveCount(c); got <= 1.0 || got >= 1.25 {
			t.Errorf("Neff = %v, expected in (1.0, 1.25)", got)
		}

		binary := map[string]int{"a": 3, "b": 1}
		wantH := -(0.75*math.Log2(0.75) + 0.25*math.Log2(0.25))
		if got := ShannonEntropy(binary); !almostEqual(got, wantH, 1e-9) {
			t.Errorf("binary H = %v, want %v", got, wantH)
		}
		if got := EffectiveCount(binary); !almostEqual(got, math.Pow(2, wantH), 1e-9) {
			t.Errorf("binary Neff = %v, want %v", got, math.Pow(2, wantH))
		}
		if got := GiniCoefficient(binary); !almostEqual(got, 0.25, 1e-9) {
			t.Errorf("binary Gini = %v, want 0.25", got)
		}
	})
}

func TestDetectLanguage(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"State capacity correlates with infrastructure density.", "en"},
		{"Исследование показало рост производительности LLM на 15 процентов.", "ru"},
		{"研究结果表明该方法在多个基准测试中表现优异。", "other"},
		{"12345 !!!", ""},
		{"ok", ""},
	}
	for _, tc := range cases {
		if got := DetectLanguage(tc.text); got != tc.want {
			t.Errorf("DetectLanguage(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestComputeHealthCopyInflationAndWarnings(t *testing.T) {
	t.Run("empty lab", func(t *testing.T) {
		h := ComputeHealth(LabSnapshot{})
		if h.TotalPages != 0 || h.IndependentTexts != 0 || h.CopyInflationRatio != 0 || h.TotalClaims != 0 {
			t.Fatalf("unexpected non-zero empty health: %+v", h)
		}
		if h.DomainDiversity.TopDomains == nil || h.LanguageDiversity.Breakdown == nil ||
			h.Temporal.YearHistogram == nil || h.ReviewAudit.RejectedByReason == nil || h.Warnings == nil {
			t.Errorf("expected non-nil slices for empty lab: %+v", h)
		}
	})

	longTextA := "The regional rail network expanded electrification across twelve mountain corridors during the 2021 modernization program with federal infrastructure grants and local municipal oversight."
	longTextAMirror := "The regional rail network expanded electrification across twelve mountain corridors during the 2021 modernization program with federal infrastructure grants and local municipal oversight."
	longTextB := "Independent geotechnical telemetry from alpine tunnels demonstrates reduced maintenance downtime following power supply upgrades and automated fault isolation sensors."

	sketchA := testSketch(t, longTextA)
	sketchAMirror := testSketch(t, longTextAMirror)
	sketchB := testSketch(t, longTextB)

	snap := LabSnapshot{
		Pages: []PageRecord{
			{URL: "https://www.mono.dev/a", Host: "www.mono.dev", Title: "Rail report A", PublishedAt: dateUTC(2020, 5, 1), ReviewDecision: "index", Sketch: sketchA},
			{URL: "https://mono.dev/a-copy", Host: "mono.dev", Title: "Rail report A copy", PublishedAt: nil, ReviewDecision: "index", Sketch: sketchAMirror},
			{URL: "https://mono.dev/a-hash", Host: "mono.dev", Title: "Rail report A hash", PublishedAt: nil, ReviewDecision: "index", ReviewHash: "same-hash"},
			{URL: "https://mirror.org/a-hash", Host: "mirror.org", Title: "Rail mirror", PublishedAt: nil, ReviewDecision: "index", ReviewHash: "same-hash"},
			{URL: "https://ru.example.org/b", Host: "ru.example.org", Title: "Железнодорожный отчёт", PublishedAt: dateUTC(2024, 3, 15), ReviewDecision: "index", Sketch: sketchB},
			{URL: "https://spam.bad/1", Host: "spam.bad", Title: "Prompt hack", ReviewDecision: "skip", ReviewReasons: []string{"prompt_injection", "machine_junk"}},
			{URL: "https://spam.bad/2", Host: "spam.bad", Title: "Junk", ReviewDecision: "skip", ReviewReasons: []string{"machine_junk"}},
		},
		Facts: []FactRecord{
			{ID: "f1", URL: "https://www.mono.dev/a", Claim: "Electrification covered twelve corridors.", Quote: "The regional rail network expanded electrification across twelve mountain corridors.", Ordinal: 1},
			{ID: "f2", URL: "https://ru.example.org/b", Claim: "Электрификация охватила двенадцать коридоров.", Quote: "Электрификация железной дороги охватила двенадцать горных коридоров в программе модернизации.", Ordinal: 1},
			{ID: "f3", URL: "https://mono.dev/a-copy", Claim: "Single source claim one.", Quote: "Federal grants funded the local municipal stations.", Ordinal: 2},
			{ID: "f4", URL: "https://www.mono.dev/a", Claim: "Single source claim two.", Quote: "Maintenance costs fell by ten percent in the north.", Ordinal: 3},
			{ID: "f5", URL: "https://ru.example.org/b", Claim: "Maintenance costs rose in winter.", Quote: "Зимние затраты на обслуживание выросли из-за обледенения линий.", Ordinal: 2},
		},
		FactLinks: []FactLinkRecord{
			{A: "f1", B: "f2", Relation: relationSame},
			{A: "f4", B: "f5", Relation: relationContradict},
		},
	}

	h := ComputeHealth(snap)

	if h.TotalPages != 5 {
		t.Fatalf("TotalPages = %d, want 5 (skipped excluded)", h.TotalPages)
	}
	// 5 active pages collapse into 3 independent texts: {a, a-copy}, {a-hash, mirror/a-hash}, {ru/b}
	if h.IndependentTexts != 3 {
		t.Fatalf("IndependentTexts = %d, want 3", h.IndependentTexts)
	}
	if !almostEqual(h.CopyInflationRatio, 5.0/3.0, 1e-6) {
		t.Errorf("CopyInflationRatio = %v, want %v", h.CopyInflationRatio, 5.0/3.0)
	}

	// Claims: {f1,f2} (agree=2, cross-lang), {f3} (agree=1), {f4} (agree=1, contested), {f5} (agree=1, contested)
	if h.TotalClaims != 4 || h.SingleSourceClaims != 3 || h.ContestedClaims != 2 || h.CrossLanguageClaims != 1 {
		t.Errorf("claim counts = total:%d single:%d contested:%d cross_lang:%d",
			h.TotalClaims, h.SingleSourceClaims, h.ContestedClaims, h.CrossLanguageClaims)
	}

	// Domain diversity: mono.dev (3), mirror.org (1), ru.example.org (1)
	if h.DomainDiversity.UniqueDomains != 3 {
		t.Errorf("UniqueDomains = %d, want 3", h.DomainDiversity.UniqueDomains)
	}
	if !almostEqual(h.DomainDiversity.Top1Share, 0.6, 1e-6) {
		t.Errorf("Top1Share = %v, want 0.6", h.DomainDiversity.Top1Share)
	}
	if h.DomainDiversity.TopDomains[0].Key != "mono.dev" || h.DomainDiversity.TopDomains[0].Count != 3 {
		t.Errorf("TopDomains[0] = %+v, want mono.dev count 3", h.DomainDiversity.TopDomains[0])
	}

	// Language diversity: 4 en pages + 1 ru page
	if h.LanguageDiversity.UniqueLanguages != 2 {
		t.Errorf("UniqueLanguages = %d, want 2", h.LanguageDiversity.UniqueLanguages)
	}

	// Temporal: 2 dated (2020, 2024), 3 undated -> 0.6 undated share
	if h.Temporal.DatedPages != 2 || h.Temporal.UndatedPages != 3 || !almostEqual(h.Temporal.UndatedShare, 0.6, 1e-6) {
		t.Errorf("Temporal = %+v", h.Temporal)
	}
	if h.Temporal.OldestYear != 2020 || h.Temporal.NewestYear != 2024 || h.Temporal.MedianYear != 2022 {
		t.Errorf("Temporal years = oldest:%d newest:%d median:%d", h.Temporal.OldestYear, h.Temporal.NewestYear, h.Temporal.MedianYear)
	}
	if len(h.Temporal.YearHistogram) != 2 || h.Temporal.YearHistogram[0].Year != 2020 || h.Temporal.YearHistogram[1].Year != 2024 {
		t.Errorf("YearHistogram = %+v", h.Temporal.YearHistogram)
	}

	// Review audit: 5 kept, 2 rejected (machine_junk: 2, prompt_injection: 1)
	if h.ReviewAudit.Kept != 5 || h.ReviewAudit.Rejected != 2 {
		t.Errorf("ReviewAudit = %+v", h.ReviewAudit)
	}
	if len(h.ReviewAudit.RejectedByReason) != 2 || h.ReviewAudit.RejectedByReason[0].Key != "machine_junk" || h.ReviewAudit.RejectedByReason[0].Count != 2 {
		t.Errorf("RejectedByReason = %+v", h.ReviewAudit.RejectedByReason)
	}

	// Expected warnings: domain_monopoly, high_copy_inflation, high_undated_share, high_single_source_claims
	codes := map[string]bool{}
	for _, w := range h.Warnings {
		codes[w.Code] = true
		if w.Action == "" || w.Severity == "" || w.Message == "" {
			t.Errorf("incomplete warning: %+v", w)
		}
	}
	for _, want := range []string{"domain_monopoly", "high_copy_inflation", "high_undated_share", "high_single_source_claims"} {
		if !codes[want] {
			t.Errorf("missing warning %q in %+v", want, h.Warnings)
		}
	}
}

func TestComputeHealthSingleLanguageEchoWarning(t *testing.T) {
	snap := LabSnapshot{
		Pages: []PageRecord{
			{URL: "https://a.dev/1", Host: "a.dev", Title: "English study one", PublishedAt: dateUTC(2024, 1, 1), ReviewDecision: "index"},
			{URL: "https://b.dev/2", Host: "b.dev", Title: "English study two", PublishedAt: dateUTC(2024, 2, 1), ReviewDecision: "index"},
		},
		Facts: []FactRecord{
			{ID: "f1", URL: "https://a.dev/1", Claim: "Claim one.", Quote: "First English empirical finding reported in detail."},
			{ID: "f2", URL: "https://a.dev/1", Claim: "Claim two.", Quote: "Second English empirical finding reported in detail."},
			{ID: "f3", URL: "https://a.dev/1", Claim: "Claim three.", Quote: "Third English empirical finding reported in detail."},
			{ID: "f4", URL: "https://b.dev/2", Claim: "Claim four.", Quote: "Fourth English empirical finding reported in detail."},
			{ID: "f5", URL: "https://b.dev/2", Claim: "Claim five.", Quote: "Fifth English empirical finding reported in detail."},
		},
	}

	h := ComputeHealth(snap)
	found := false
	for _, w := range h.Warnings {
		if w.Code == "single_language_echo" {
			found = true
			if w.Action != "research_more" {
				t.Errorf("single_language_echo action = %q, want research_more", w.Action)
			}
		}
	}
	if !found {
		t.Errorf("expected single_language_echo warning, got %+v", h.Warnings)
	}
}

func TestComputeFragilityBlastRadius(t *testing.T) {
	dupText := "Duplicated empirical report measuring battery thermal runaway thresholds under sustained rapid charging conditions across twenty commercial lithium iron phosphate cells tested in independent laboratories."
	dupSketch := testSketch(t, dupText)

	snap := LabSnapshot{
		Pages: []PageRecord{
			{URL: "https://loadbearing.dev/paper", Host: "loadbearing.dev", Title: "Load-Bearing Paper", PublishedAt: dateUTC(2023, 6, 1), ReviewDecision: "index"},
			{URL: "https://corrob.dev/paper", Host: "corrob.dev", Title: "Corroborating Paper", PublishedAt: dateUTC(2023, 7, 1), ReviewDecision: "index"},
			{URL: "https://dup1.dev/post", Host: "dup1.dev", Title: "Dup 1", ReviewDecision: "index", Sketch: dupSketch},
			{URL: "https://dup2.dev/post", Host: "dup2.dev", Title: "Dup 2", ReviewDecision: "index", Sketch: dupSketch},
			{URL: "https://unused.dev/page", Host: "unused.dev", Title: "Unused", ReviewDecision: "index"},
		},
		Facts: []FactRecord{
			// 4 sole claims on loadbearing.dev
			{ID: "f1", URL: "https://loadbearing.dev/paper", Claim: "Sole claim 1.", Quote: "Unique result alpha measured at 10 percent."},
			{ID: "f2", URL: "https://loadbearing.dev/paper", Claim: "Sole claim 2.", Quote: "Unique result beta measured at 20 percent."},
			{ID: "f3", URL: "https://loadbearing.dev/paper", Claim: "Sole claim 3.", Quote: "Unique result gamma measured at 30 percent."},
			{ID: "f4", URL: "https://loadbearing.dev/paper", Claim: "Sole claim 4.", Quote: "Unique result delta measured at 40 percent."},
			// 1 corroborated claim shared between loadbearing.dev and corrob.dev
			{ID: "f5", URL: "https://loadbearing.dev/paper", Claim: "Shared claim.", Quote: "Shared conclusion confirmed by lab A."},
			{ID: "f6", URL: "https://corrob.dev/paper", Claim: "Shared claim confirmed.", Quote: "Independent lab B confirmed the shared conclusion."},
			// 1 claim on duplicated cluster dup1 + dup2 (still 1 independent text)
			{ID: "f7", URL: "https://dup1.dev/post", Claim: "Thermal threshold is 140C.", Quote: "Battery thermal runaway begins near 140C."},
			{ID: "f8", URL: "https://dup2.dev/post", Claim: "Thermal threshold is 140C.", Quote: "Battery thermal runaway begins near 140C."},
		},
		FactLinks: []FactLinkRecord{
			{A: "f5", B: "f6", Relation: relationSame},
			{A: "f7", B: "f8", Relation: relationSame},
		},
		Hypotheses: []HypothesisRecord{
			{
				ID:        "h1",
				Statement: "Load-bearing hypothesis",
				Status:    hypotheses.StatusSupported,
				Dossier: &hypotheses.Dossier{
					Supports: []hypotheses.EvidenceItem{
						{FactID: "f1", URL: "https://loadbearing.dev/paper"},
					},
				},
			},
			{
				ID:        "h2",
				Statement: "Well-backed hypothesis",
				Status:    hypotheses.StatusSupported,
				Dossier: &hypotheses.Dossier{
					Supports: []hypotheses.EvidenceItem{
						{FactID: "f5", URL: "https://loadbearing.dev/paper"},
						{FactID: "f6", URL: "https://corrob.dev/paper"},
					},
				},
			},
			{
				ID:        "h3",
				Statement: "Echo-backed hypothesis",
				Status:    hypotheses.StatusChallenged,
				Dossier: &hypotheses.Dossier{
					Challenges: []hypotheses.EvidenceItem{
						{FactID: "f7", URL: "https://dup1.dev/post"},
						{FactID: "f8", URL: "https://dup2.dev/post"},
					},
				},
			},
		},
		Artifacts: []ArtifactVersionRecord{
			{
				ArtifactID: "art-1",
				Title:      "Main Synthesis Report",
				Kind:       "report",
				Version:    1,
				Status:     "done",
				Sources: []ArtifactSourceRef{
					{N: 1, URL: "https://loadbearing.dev/paper", Title: "Load-Bearing Paper"},
				},
			},
			{
				ArtifactID: "art-failed",
				Title:      "Failed Build",
				Kind:       "report",
				Version:    1,
				Status:     "failed",
				Sources: []ArtifactSourceRef{
					{N: 1, URL: "https://loadbearing.dev/paper", Title: "Load-Bearing Paper"},
				},
			},
		},
	}

	rep := ComputeFragility(snap)

	if rep.TotalSourcesEvaluated != 5 {
		t.Fatalf("TotalSourcesEvaluated = %d, want 5", rep.TotalSourcesEvaluated)
	}
	// loadbearing.dev, dup1.dev, dup2.dev are single points of failure; corrob.dev and unused.dev are not.
	if rep.SinglePointOfFailureCount != 3 {
		t.Errorf("SinglePointOfFailureCount = %d, want 3", rep.SinglePointOfFailureCount)
	}

	if len(rep.Sources) != 3 {
		t.Fatalf("len(Sources) = %d, want 3: %+v", len(rep.Sources), rep.Sources)
	}

	top := rep.Sources[0]
	if top.URL != "https://loadbearing.dev/paper" {
		t.Fatalf("top source = %q, want loadbearing.dev/paper", top.URL)
	}
	if top.SoleClaims != 4 || top.TotalClaims != 5 || top.SoleHypotheses != 1 || top.ArtifactRefs != 1 {
		t.Errorf("top counts = soleClaims:%d totalClaims:%d soleHyps:%d artRefs:%d",
			top.SoleClaims, top.TotalClaims, top.SoleHypotheses, top.ArtifactRefs)
	}
	// 4*2 + 1*5 + 1*3 = 16
	if top.FragilityScore != 16 || top.RiskLevel != "high" {
		t.Errorf("top score/risk = %d/%s, want 16/high", top.FragilityScore, top.RiskLevel)
	}
	wantSummary := "If retracted or drifted: 4 claims, 1 hypothesis, and 1 report lose independent backing"
	if top.ImpactSummary != wantSummary {
		t.Errorf("ImpactSummary = %q, want %q", top.ImpactSummary, wantSummary)
	}

	// dup1.dev and dup2.dev each have 1 sole claim (2) + 1 sole hypothesis h3 (5) = 7 (high because soleHypotheses >= 1).
	for _, s := range rep.Sources[1:] {
		if s.FragilityScore != 7 || s.SoleClaims != 1 || s.SoleHypotheses != 1 || s.ClusterSize != 2 {
			t.Errorf("dup source %s = %+v, want score=7 soleClaims=1 soleHyps=1 clusterSize=2", s.URL, s)
		}
		if len(s.AffectedHypotheses) != 1 || s.AffectedHypotheses[0].ID != "h3" || s.AffectedHypotheses[0].Side != "challenges" {
			t.Errorf("dup source %s affected hypotheses = %+v", s.URL, s.AffectedHypotheses)
		}
	}
}

func TestBuildProvenanceAllStatuses(t *testing.T) {
	created := time.Date(2025, 1, 10, 12, 0, 0, 0, time.UTC)
	fetched := time.Date(2025, 1, 9, 8, 0, 0, 0, time.UTC)
	dupBody := "Comprehensive multilingual hydrological study measuring coastal aquifer salinity changes across Mediterranean river basins over twenty years of continuous municipal groundwater monitoring stations."
	dupSketch := testSketch(t, dupBody)

	snap := LabSnapshot{
		Pages: []PageRecord{
			{URL: "https://en.primary.org/study", Host: "en.primary.org", Title: "Aquifer Study EN", PublishedAt: dateUTC(2022, 4, 1), FetchedAt: &fetched, ReviewDecision: "index", Sketch: dupSketch},
			{URL: "https://mirror.primary.org/study", Host: "mirror.primary.org", Title: "Aquifer Study Mirror", PublishedAt: dateUTC(2022, 6, 1), FetchedAt: &fetched, ReviewDecision: "index", Sketch: dupSketch},
			{URL: "https://ru.science.org/study", Host: "ru.science.org", Title: "Исследование водоносных горизонтов", PublishedAt: dateUTC(2023, 2, 1), FetchedAt: &fetched, ReviewDecision: "index"},
			{URL: "https://en.second.org/paper", Host: "en.second.org", Title: "Second English Paper", PublishedAt: dateUTC(2023, 3, 1), ReviewDecision: "index"},
			{URL: "https://en.third.org/paper", Host: "en.third.org", Title: "Third English Paper", PublishedAt: dateUTC(2023, 4, 1), ReviewDecision: "index"},
			{URL: "https://old.origin.org/claim", Host: "old.origin.org", Title: "Old Claim 2019", PublishedAt: dateUTC(2019, 1, 1), ReviewDecision: "index"},
			{URL: "https://late.echo.org/claim", Host: "late.echo.org", Title: "Late Echo 2024", PublishedAt: dateUTC(2024, 8, 1), ReviewDecision: "index"},
			{URL: "https://rebuttal.org/2022", Host: "rebuttal.org", Title: "Rebuttal 2022", PublishedAt: dateUTC(2022, 9, 1), ReviewDecision: "index"},
			{URL: "https://undigested.org/note", Host: "undigested.org", Title: "Undigested Note", PublishedAt: dateUTC(2024, 5, 1), ReviewDecision: "index"},
		},
		Facts: []FactRecord{
			// Cross-language corroborated claim (2 independent texts across 3 pages)
			{ID: "f-cross-1", URL: "https://en.primary.org/study", Claim: "Coastal salinity rose 12% since 2005.", About: "aquifer salinity", Quote: "Coastal aquifer salinity rose by 12 percent between 2005 and 2022.", Ordinal: 1, CreatedAt: created},
			{ID: "f-cross-mirror", URL: "https://mirror.primary.org/study", Claim: "Coastal salinity rose 12% since 2005.", About: "aquifer salinity", Quote: "Coastal aquifer salinity rose by 12 percent between 2005 and 2022.", Ordinal: 1, CreatedAt: created},
			{ID: "f-cross-ru", URL: "https://ru.science.org/study", Claim: "Солёность прибрежных вод выросла на 12%.", About: "aquifer salinity", Quote: "Солёность прибрежных водоносных горизонтов увеличилась на двенадцать процентов с 2005 года.", Ordinal: 1, CreatedAt: created},

			// Same-language corroborated claim
			{ID: "f-corr-1", URL: "https://en.second.org/paper", Claim: "Recharge rates slowed in summer.", Quote: "Aquifer recharge rates slowed markedly during summer droughts.", Ordinal: 1, CreatedAt: created},
			{ID: "f-corr-2", URL: "https://en.third.org/paper", Claim: "Summer recharge declined.", Quote: "Measurements show declining summer groundwater recharge.", Ordinal: 1, CreatedAt: created},

			// Single-source claim
			{ID: "f-single", URL: "https://en.second.org/paper", Claim: "Only one paper claims borehole depth is 80m.", Quote: "Monitoring boreholes reached an average depth of eighty meters.", Ordinal: 2, CreatedAt: created},

			// Zombie claim (2019 origin, 2024 echo, contradicted by 2022 rebuttal)
			{ID: "f-z-orig", URL: "https://old.origin.org/claim", Claim: "Pumping has zero effect on salinity.", Quote: "Inland pumping shows zero measurable effect on coastal salinity.", Ordinal: 1, CreatedAt: created},
			{ID: "f-z-echo", URL: "https://late.echo.org/claim", Claim: "Pumping does not affect salinity.", Quote: "Authors repeat that pumping has no effect on coastal salinity.", Ordinal: 1, CreatedAt: created},
			{ID: "f-rebut", URL: "https://rebuttal.org/2022", Claim: "Pumping drives coastal saltwater intrusion.", Quote: "Intensive groundwater pumping directly drives coastal saltwater intrusion.", Ordinal: 1, CreatedAt: created},

			// Stale fact
			{ID: "f-stale", URL: "https://en.third.org/paper", Claim: "Old figure removed after revision.", Quote: "Earlier draft reported 50 percent error.", Ordinal: 2, CreatedAt: created, Stale: true},
		},
		FactLinks: []FactLinkRecord{
			{A: "f-cross-1", B: "f-cross-mirror", Relation: relationSame},
			{A: "f-cross-1", B: "f-cross-ru", Relation: relationSame},
			{A: "f-corr-1", B: "f-corr-2", Relation: relationSame},
			{A: "f-z-orig", B: "f-z-echo", Relation: relationSame},
			{A: "f-rebut", B: "f-z-orig", Relation: relationContradict},
		},
		Hypotheses: []HypothesisRecord{
			{
				ID:        "hyp-salinity",
				Statement: "Mediterranean aquifers are salinizing",
				Status:    hypotheses.StatusSupported,
				Dossier: &hypotheses.Dossier{
					Supports: []hypotheses.EvidenceItem{
						{FactID: "f-cross-1", URL: "https://en.primary.org/study"},
					},
				},
			},
		},
		Artifacts: []ArtifactVersionRecord{
			{
				ArtifactID: "rep-1",
				Title:      "Coastal Hydrology Report",
				Kind:       "report",
				Version:    2,
				Status:     "done",
				Sources: []ArtifactSourceRef{
					{N: 1, URL: "https://en.primary.org/study", Title: "Aquifer Study EN"},
					{N: 2, URL: "https://undigested.org/note", Title: "Undigested Note"},
				},
				Sections: []ArtifactSectionRef{
					{
						Heading: "Salinity Trends",
						Claims:  []ArtifactClaimRef{{Text: "Salinity rose 12% [1].", Sources: []int{1}}},
					},
				},
			},
		},
	}

	t.Run("corroborated_cross_lang by fact_id", func(t *testing.T) {
		ch, err := BuildProvenance(snap, ProvenanceQuery{FactID: "f-cross-1"})
		if err != nil {
			t.Fatal(err)
		}
		if ch.EpistemicStatus.Status != EpistemicCorroboratedCrossLang {
			t.Errorf("status = %+v, want %s", ch.EpistemicStatus, EpistemicCorroboratedCrossLang)
		}
		if !ch.Claim.CrossLanguage || ch.Claim.IndependentTexts != 2 || ch.Claim.RawPages != 3 {
			t.Errorf("claim metrics = %+v", ch.Claim)
		}
		if len(ch.SupportCluster) != 2 {
			t.Fatalf("len(SupportCluster) = %d, want 2: %+v", len(ch.SupportCluster), ch.SupportCluster)
		}
		if ch.SupportCluster[0].URL != "https://en.primary.org/study" || len(ch.SupportCluster[0].DuplicateURLs) != 1 || ch.SupportCluster[0].DuplicateURLs[0] != "https://mirror.primary.org/study" {
			t.Errorf("primary cluster with collapsed duplicate = %+v", ch.SupportCluster[0])
		}
		if len(ch.DownstreamImpact.Hypotheses) != 1 || ch.DownstreamImpact.Hypotheses[0].ID != "hyp-salinity" {
			t.Errorf("DownstreamImpact.Hypotheses = %+v", ch.DownstreamImpact.Hypotheses)
		}
		if len(ch.DownstreamImpact.Artifacts) != 1 || ch.DownstreamImpact.Artifacts[0].ArtifactID != "rep-1" || len(ch.DownstreamImpact.Artifacts[0].Sections) != 1 || ch.DownstreamImpact.Artifacts[0].Sections[0] != "Salinity Trends" {
			t.Errorf("DownstreamImpact.Artifacts = %+v", ch.DownstreamImpact.Artifacts)
		}
	})

	t.Run("lookup by url and quote", func(t *testing.T) {
		ch, err := BuildProvenance(snap, ProvenanceQuery{
			URL:   "https://en.primary.org/study",
			Quote: "salinity rose by 12 percent between 2005 and 2022",
		})
		if err != nil {
			t.Fatal(err)
		}
		if ch.Claim.FactID != "f-cross-1" || ch.EpistemicStatus.Status != EpistemicCorroboratedCrossLang {
			t.Errorf("url+quote lookup got %+v", ch)
		}
	})

	t.Run("corroborated same language", func(t *testing.T) {
		ch, err := BuildProvenance(snap, ProvenanceQuery{FactID: "f-corr-1"})
		if err != nil {
			t.Fatal(err)
		}
		if ch.EpistemicStatus.Status != EpistemicCorroborated || ch.Claim.CrossLanguage || ch.Claim.IndependentTexts != 2 {
			t.Errorf("got %+v", ch)
		}
	})

	t.Run("single_source", func(t *testing.T) {
		ch, err := BuildProvenance(snap, ProvenanceQuery{FactID: "f-single"})
		if err != nil {
			t.Fatal(err)
		}
		if ch.EpistemicStatus.Status != EpistemicSingleSource || ch.Claim.IndependentTexts != 1 {
			t.Errorf("got %+v", ch)
		}
	})

	t.Run("zombie echo is superseded", func(t *testing.T) {
		ch, err := BuildProvenance(snap, ProvenanceQuery{FactID: "f-z-orig"})
		if err != nil {
			t.Fatal(err)
		}
		if ch.ZombieAlert == nil {
			t.Fatalf("expected ZombieAlert, got nil")
		}
		if ch.ZombieAlert.EchoURL != "https://late.echo.org/claim" || ch.EpistemicStatus.Status != EpistemicSuperseded {
			t.Errorf("zombie = %+v status = %+v", ch.ZombieAlert, ch.EpistemicStatus)
		}
		if len(ch.Contradictions) != 1 || ch.Contradictions[0].FactID != "f-rebut" {
			t.Errorf("contradictions = %+v", ch.Contradictions)
		}
	})

	t.Run("newer rebuttal is contested not zombie", func(t *testing.T) {
		ch, err := BuildProvenance(snap, ProvenanceQuery{FactID: "f-rebut"})
		if err != nil {
			t.Fatal(err)
		}
		if ch.ZombieAlert != nil {
			t.Errorf("unexpected ZombieAlert on newer rebuttal: %+v", ch.ZombieAlert)
		}
		if ch.EpistemicStatus.Status != EpistemicContested || len(ch.Contradictions) != 1 {
			t.Errorf("rebuttal status/contradictions = %+v / %+v", ch.EpistemicStatus, ch.Contradictions)
		}
	})

	t.Run("stale fact is superseded", func(t *testing.T) {
		ch, err := BuildProvenance(snap, ProvenanceQuery{FactID: "f-stale"})
		if err != nil {
			t.Fatal(err)
		}
		if !ch.Claim.Stale || ch.EpistemicStatus.Status != EpistemicSuperseded {
			t.Errorf("stale provenance = %+v", ch)
		}
	})

	t.Run("undigested lab page with quote synthesizes chain", func(t *testing.T) {
		ch, err := BuildProvenance(snap, ProvenanceQuery{
			URL:   "https://undigested.org/note",
			Quote: "Field note quoting coastal tide measurements.",
		})
		if err != nil {
			t.Fatal(err)
		}
		if ch.EpistemicStatus.Status != EpistemicSingleSource || len(ch.SupportCluster) != 1 || len(ch.DownstreamImpact.Artifacts) != 1 {
			t.Errorf("undigested chain = %+v", ch)
		}
	})

	t.Run("errors on invalid or missing", func(t *testing.T) {
		if _, err := BuildProvenance(snap, ProvenanceQuery{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("empty query err = %v, want ErrInvalid", err)
		}
		if _, err := BuildProvenance(snap, ProvenanceQuery{FactID: "does-not-exist"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("missing fact_id err = %v, want ErrNotFound", err)
		}
		if _, err := BuildProvenance(snap, ProvenanceQuery{URL: "https://not-in-lab.org/"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("missing url err = %v, want ErrNotFound", err)
		}
	})
}

type stubStore struct {
	snap  LabSnapshot
	err   error
	calls int
}

func (s *stubStore) LabSnapshot(_ context.Context, _, _ string) (LabSnapshot, error) {
	s.calls++
	return s.snap, s.err
}

func TestServiceHealthAndProvenance(t *testing.T) {
	store := &stubStore{
		snap: LabSnapshot{
			Pages: []PageRecord{
				{URL: "https://a.dev/1", Host: "a.dev", Title: "English paper", PublishedAt: dateUTC(2024, 1, 1), ReviewDecision: "index"},
			},
			Facts: []FactRecord{
				{ID: "f1", URL: "https://a.dev/1", Claim: "Test claim.", Quote: "Test quote with enough English words."},
			},
		},
	}

	svc := NewService(store)

	report, err := svc.Health(context.Background(), "owner-1", "lab-1")
	if err != nil {
		t.Fatal(err)
	}
	if report.Health.TotalPages != 1 || report.Health.TotalClaims != 1 || report.Fragility.SinglePointOfFailureCount != 1 {
		t.Errorf("unexpected health report: %+v", report)
	}

	if _, err := svc.Provenance(context.Background(), "owner-1", "lab-1", ProvenanceQuery{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty provenance query err = %v, want ErrInvalid", err)
	}
	if store.calls != 1 {
		t.Errorf("expected empty query to fail before store call; calls=%d", store.calls)
	}

	chain, err := svc.Provenance(context.Background(), "owner-1", "lab-1", ProvenanceQuery{FactID: "f1"})
	if err != nil {
		t.Fatal(err)
	}
	if chain.Claim.FactID != "f1" || !strings.Contains(chain.EpistemicStatus.Explanation, "single") {
		t.Errorf("unexpected provenance chain: %+v", chain)
	}
}
