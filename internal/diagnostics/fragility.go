package diagnostics

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/hypotheses"
)

const (
	weightSoleClaim      = 2
	weightSoleHypothesis = 5
	weightArtifactRef    = 3
	maxFragilitySources  = 25
)

// HypothesisRef identifies a hypothesis that loses all independent evidence on a side if a source fails.
type HypothesisRef struct {
	ID        string `json:"id"`
	Statement string `json:"statement"`
	Status    string `json:"status"`
	Side      string `json:"side"`
}

// ArtifactRef identifies an artifact version citing a source URL.
type ArtifactRef struct {
	ArtifactID string `json:"artifact_id"`
	Title      string `json:"title"`
	Kind       string `json:"kind"`
	Version    int    `json:"version"`
}

// SourceFragility quantifies the blast radius if a single source page is retracted or drifts.
type SourceFragility struct {
	URL                string          `json:"url"`
	Title              string          `json:"title"`
	Domain             string          `json:"domain"`
	PublishedAt        *time.Time      `json:"published_at,omitempty"`
	ClusterSize        int             `json:"cluster_size"`
	SoleClaims         int             `json:"sole_claims"`
	TotalClaims        int             `json:"total_claims"`
	SoleHypotheses     int             `json:"sole_hypotheses"`
	AffectedHypotheses []HypothesisRef `json:"affected_hypotheses,omitempty"`
	ArtifactRefs       int             `json:"artifact_refs"`
	AffectedArtifacts  []ArtifactRef   `json:"affected_artifacts,omitempty"`
	FragilityScore     int             `json:"fragility_score"`
	RiskLevel          string          `json:"risk_level"`
	ImpactSummary      string          `json:"impact_summary"`
}

// FragilityReport lists the lab's most load-bearing sources and single-point-of-failure count.
type FragilityReport struct {
	Sources                   []SourceFragility `json:"sources"`
	SinglePointOfFailureCount int               `json:"single_point_of_failure_count"`
	TotalSourcesEvaluated     int               `json:"total_sources_evaluated"`
}

// ComputeFragility computes load-bearing source fragility across a lab snapshot.
func ComputeFragility(snap LabSnapshot) FragilityReport {
	return computeFragilityFrom(analyzeLab(snap))
}

func computeFragilityFrom(a *labAnalysis) FragilityReport {
	report := FragilityReport{
		Sources: []SourceFragility{},
	}

	// Collect candidate source URLs from active pages and any live facts/artifacts.
	candidateURLs := map[string]bool{}
	for _, p := range a.activePages {
		candidateURLs[p.URL] = true
	}
	for _, g := range a.claims {
		for _, u := range g.URLs {
			candidateURLs[u] = true
		}
	}

	if len(candidateURLs) == 0 {
		return report
	}

	report.TotalSourcesEvaluated = len(candidateURLs)

	// Map each sole-backed fact ID to the cluster of its sole independent text.
	factSoleCluster := map[string]int{}
	totalClaimsByURL := map[string]int{}
	soleClaimsByURL := map[string]int{}

	for _, g := range a.claims {
		for _, u := range g.URLs {
			totalClaimsByURL[u]++
			if g.IndependentTexts == 1 {
				soleClaimsByURL[u]++
			}
		}
		if g.IndependentTexts == 1 && len(g.URLs) > 0 {
			cid := a.urlCluster[g.URLs[0]]
			for fid := range g.FactIDSet {
				factSoleCluster[fid] = cid
			}
		}
	}

	// Index artifact versions citing each URL.
	artifactsByURL := map[string][]ArtifactRef{}
	for _, av := range a.snap.Artifacts {
		if av.Status == "failed" {
			continue
		}
		seenInVersion := map[string]bool{}
		for _, src := range av.Sources {
			if src.URL == "" || seenInVersion[src.URL] {
				continue
			}
			seenInVersion[src.URL] = true
			artifactsByURL[src.URL] = append(artifactsByURL[src.URL], ArtifactRef{
				ArtifactID: av.ArtifactID,
				Title:      av.Title,
				Kind:       av.Kind,
				Version:    av.Version,
			})
		}
	}

	// Evaluate per-cluster hypothesis blast radius.
	hypsByCluster := map[int][]HypothesisRef{}
	evaluatedClusters := map[int]bool{}
	for u := range candidateURLs {
		cid := a.urlCluster[u]
		if evaluatedClusters[cid] {
			continue
		}
		evaluatedClusters[cid] = true

		for _, h := range a.snap.Hypotheses {
			if h.Dossier == nil {
				continue
			}
			supportsLost := sideDropsToZero(a, h.Dossier.Supports, cid, factSoleCluster)
			challengesLost := sideDropsToZero(a, h.Dossier.Challenges, cid, factSoleCluster)
			if !supportsLost && !challengesLost {
				continue
			}
			side := "supports"
			switch {
			case supportsLost && challengesLost:
				side = "supports,challenges"
			case challengesLost:
				side = "challenges"
			}
			hypsByCluster[cid] = append(hypsByCluster[cid], HypothesisRef{
				ID:        h.ID,
				Statement: h.Statement,
				Status:    h.Status,
				Side:      side,
			})
		}
	}

	// Count active pages per cluster for cluster_size reporting.
	activeClusterSize := map[int]int{}
	for u := range candidateURLs {
		activeClusterSize[a.urlCluster[u]]++
	}

	var scored []SourceFragility
	for u := range candidateURLs {
		p := a.pageByURL[u]
		cid := a.urlCluster[u]

		soleClaims := soleClaimsByURL[u]
		totalClaims := totalClaimsByURL[u]
		affectedHyps := hypsByCluster[cid]
		soleHyps := len(affectedHyps)
		affectedArts := artifactsByURL[u]
		artRefs := len(affectedArts)

		if soleClaims > 0 || soleHyps > 0 {
			report.SinglePointOfFailureCount++
		}

		score := soleClaims*weightSoleClaim + soleHyps*weightSoleHypothesis + artRefs*weightArtifactRef
		if score == 0 {
			continue
		}

		var pubCopy *time.Time
		if p.PublishedAt != nil && !p.PublishedAt.IsZero() {
			cp := p.PublishedAt.UTC()
			pubCopy = &cp
		}

		var hypsCopy []HypothesisRef
		if len(affectedHyps) > 0 {
			hypsCopy = slices.Clone(affectedHyps)
			slices.SortFunc(hypsCopy, func(x, y HypothesisRef) int {
				return cmp.Or(cmp.Compare(x.Statement, y.Statement), cmp.Compare(x.ID, y.ID))
			})
		}

		var artsCopy []ArtifactRef
		if len(affectedArts) > 0 {
			artsCopy = slices.Clone(affectedArts)
			slices.SortFunc(artsCopy, func(x, y ArtifactRef) int {
				return cmp.Or(cmp.Compare(x.Title, y.Title), cmp.Compare(x.ArtifactID, y.ArtifactID), cmp.Compare(y.Version, x.Version))
			})
		}

		scored = append(scored, SourceFragility{
			URL:                u,
			Title:              p.Title,
			Domain:             normalizeDomain(p.Host, u),
			PublishedAt:        pubCopy,
			ClusterSize:        max(1, activeClusterSize[cid]),
			SoleClaims:         soleClaims,
			TotalClaims:        totalClaims,
			SoleHypotheses:     soleHyps,
			AffectedHypotheses: hypsCopy,
			ArtifactRefs:       artRefs,
			AffectedArtifacts:  artsCopy,
			FragilityScore:     score,
			RiskLevel:          fragilityRiskLevel(score, soleClaims, soleHyps, artRefs),
			ImpactSummary:      formatImpactSummary(soleClaims, soleHyps, artRefs),
		})
	}

	slices.SortFunc(scored, func(x, y SourceFragility) int {
		return cmp.Or(
			cmp.Compare(y.FragilityScore, x.FragilityScore),
			cmp.Compare(y.SoleHypotheses, x.SoleHypotheses),
			cmp.Compare(y.SoleClaims, x.SoleClaims),
			cmp.Compare(y.ArtifactRefs, x.ArtifactRefs),
			cmp.Compare(x.URL, y.URL),
		)
	})

	if len(scored) > maxFragilitySources {
		scored = scored[:maxFragilitySources]
	}

	if scored != nil {
		report.Sources = scored
	}

	return report
}

func sideDropsToZero(a *labAnalysis, items []hypotheses.EvidenceItem, clusterID int, factSoleCluster map[string]int) bool {
	if len(items) == 0 {
		return false
	}

	for _, item := range items {
		inCluster := false
		if item.URL != "" {
			if cid, ok := a.urlCluster[item.URL]; ok && cid == clusterID {
				inCluster = true
			}
		}
		if !inCluster && item.FactID != "" {
			if cid, ok := factSoleCluster[item.FactID]; ok && cid == clusterID {
				inCluster = true
			}
		}
		if !inCluster {
			return false
		}
	}

	return true
}

func fragilityRiskLevel(score, soleClaims, soleHyps, artRefs int) string {
	switch {
	case score >= 10 || soleHyps >= 1 || (soleClaims >= 3 && artRefs >= 1):
		return "high"
	case score >= 4:
		return "medium"
	default:
		return "low"
	}
}

func formatImpactSummary(soleClaims, soleHyps, artRefs int) string {
	var parts []string
	totalItems := 0

	if soleClaims > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", soleClaims, pluralWord(soleClaims, "claim", "claims")))
		totalItems += soleClaims
	}
	if soleHyps > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", soleHyps, pluralWord(soleHyps, "hypothesis", "hypotheses")))
		totalItems += soleHyps
	}
	if artRefs > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", artRefs, pluralWord(artRefs, "report", "reports")))
		totalItems += artRefs
	}

	if len(parts) == 0 {
		return "No sole-backed claims, hypotheses, or reports depend exclusively on this source"
	}

	verb := "lose independent backing"
	if len(parts) == 1 && totalItems == 1 {
		verb = "loses independent backing"
	}

	return fmt.Sprintf("If retracted or drifted: %s %s", joinOxford(parts), verb)
}

func joinOxford(parts []string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	case 2:
		return parts[0] + " and " + parts[1]
	default:
		return strings.Join(parts[:len(parts)-1], ", ") + ", and " + parts[len(parts)-1]
	}
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}

	return plural
}
