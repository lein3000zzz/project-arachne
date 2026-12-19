package answer

import (
	"context"
	"fmt"
	"strings"
	"time"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
)

const (
	CompareModeBaseline = "raw_rag"
	CompareModeHarness  = "arachne_harness"

	scopeCompareBaseline = "compare_baseline"
	scopeCompareHarness  = "compare_harness"
)

// AbstentionAssessment aliases Abstain so compare and decomposition outputs
// reuse the existing abstention schema directly.
type AbstentionAssessment = Abstain

// CompareArm records the output, verification telemetry, and resource usage of
// one side of a baseline-vs-harness comparison.
type CompareArm struct {
	Mode              string                `json:"mode"`
	Answer            string                `json:"answer"`
	Sources           []Source              `json:"sources"`
	Cited             []int                 `json:"cited,omitempty"`
	Weak              bool                  `json:"weak,omitempty"`
	Model             string                `json:"model,omitempty"`
	Read              *Read                 `json:"read,omitempty"`
	Claims            []Claim               `json:"claims,omitempty"`
	VerifiedClaims    int                   `json:"verified_claims"`
	SupportedClaims   int                   `json:"supported_claims"`
	PartlyClaims      int                   `json:"partly_claims"`
	UnsupportedClaims int                   `json:"unsupported_claims"`
	Conflicts         []Conflict            `json:"conflicts,omitempty"`
	Abstention        *AbstentionAssessment `json:"abstention,omitempty"`
	DurationMs        int64                 `json:"duration_ms"`
	InputTokens       int                   `json:"input_tokens"`
	OutputTokens      int                   `json:"output_tokens"`
}

// CompareDiff summarizes deterministic deltas between the raw RAG baseline and
// the full Arachne harness.
type CompareDiff struct {
	HarnessAbstained    bool    `json:"harness_abstained"`
	VerifiedSupportRate float64 `json:"verified_support_rate"`
	ConflictCount       int     `json:"conflict_count"`
	BaselineSourceCount int     `json:"baseline_source_count"`
	HarnessSourceCount  int     `json:"harness_source_count"`
	LatencyDeltaMs      int64   `json:"latency_delta_ms"`
	TokenDelta          int     `json:"token_delta"`
	Summary             string  `json:"summary"`
}

// CompareResult holds a side-by-side comparison of Raw RAG vs Arachne Harness
// on the same question and lab scope.
type CompareResult struct {
	Question string      `json:"question"`
	Baseline CompareArm  `json:"baseline"`
	Harness  CompareArm  `json:"harness"`
	Diff     CompareDiff `json:"diff"`
}

// Compare runs the same question sequentially under two conditions:
//  1. Baseline (Raw RAG): plain passages only, no Fact Ledger / coverage note,
//     no verification or abstention gate.
//  2. Harness (Full Arachne): Fact Ledger + coverage note + claim verification,
//     conflict detection, and abstention assessment.
func (s *Service) Compare(ctx context.Context, req Request) (CompareResult, error) {
	question := strings.TrimSpace(req.Query)
	if question == "" {
		return CompareResult{}, retrieval.ErrEmptyQuery
	}

	req.Query = question

	baseReq := req
	baseReq.Passages = true
	baseReq.FactsOnly = false
	baseReq.Note = ""

	baseCtx := llm.WithUsageScope(ctx, scopeCompareBaseline, "")
	baseStart := time.Now()
	baseRes, err := s.Answer(baseCtx, baseReq, Events{})
	baseDur := time.Since(baseStart).Milliseconds()
	if err != nil {
		return CompareResult{}, err
	}

	baseline := CompareArm{
		Mode:         CompareModeBaseline,
		Answer:       baseRes.Answer,
		Sources:      nonNilSources(baseRes.Sources),
		Cited:        baseRes.Cited,
		Weak:         baseRes.Weak,
		Model:        baseRes.Model,
		DurationMs:   baseDur,
		InputTokens:  baseRes.Usage.InputTokens,
		OutputTokens: baseRes.Usage.OutputTokens,
	}

	harnessReq := req
	harnessReq.Passages = false

	harnessCtx := llm.WithUsageScope(ctx, scopeCompareHarness, "")
	harnessStart := time.Now()
	harnessRes, err := s.Answer(harnessCtx, harnessReq, Events{})
	if err != nil {
		return CompareResult{}, err
	}

	v, err := s.verifyOrAssess(harnessCtx, harnessRes)
	if err != nil {
		return CompareResult{}, err
	}

	harnessDur := time.Since(harnessStart).Milliseconds()
	verified, supported, partly, unsupported := countClaimVerdicts(v.Claims)

	harness := CompareArm{
		Mode:              CompareModeHarness,
		Answer:            harnessRes.Answer,
		Sources:           nonNilSources(harnessRes.Sources),
		Cited:             harnessRes.Cited,
		Weak:              harnessRes.Weak,
		Model:             harnessRes.Model,
		Read:              harnessRes.Read,
		Claims:            v.Claims,
		VerifiedClaims:    verified,
		SupportedClaims:   supported,
		PartlyClaims:      partly,
		UnsupportedClaims: unsupported,
		Conflicts:         v.Conflicts,
		Abstention:        v.Abstain,
		DurationMs:        harnessDur,
		InputTokens:       harnessRes.Usage.InputTokens,
		OutputTokens:      harnessRes.Usage.OutputTokens,
	}

	return CompareResult{
		Question: question,
		Baseline: baseline,
		Harness:  harness,
		Diff:     buildCompareDiff(baseline, harness),
	}, nil
}

// verifyOrAssess runs full claim verification when a verifier model is wired,
// and falls back to deterministic ledger conflict + abstention assessment
// without panicking when no verifier is configured.
func (s *Service) verifyOrAssess(ctx context.Context, res Result) (Verification, error) {
	if s.Verifying() {
		return s.Verify(ctx, res, VerifyEvents{})
	}

	parts, claims := Split(res.Answer, len(res.Sources))
	conflicts := knownConflicts(res)
	v := Verification{
		Parts:     parts,
		Claims:    claims,
		Conflicts: conflicts,
	}
	v.Abstain = Assess(res, v)

	return v, nil
}

func countClaimVerdicts(claims []Claim) (verified, supported, partly, unsupported int) {
	for _, c := range claims {
		switch c.Verdict {
		case Supported:
			supported++
			verified++
		case Partly:
			partly++
			verified++
		case Unsupported:
			unsupported++
			verified++
		}
	}

	return verified, supported, partly, unsupported
}

func buildCompareDiff(baseline, harness CompareArm) CompareDiff {
	supportRate := 0.0
	if harness.VerifiedClaims > 0 {
		supportRate = float64(harness.SupportedClaims) / float64(harness.VerifiedClaims)
	}

	abstained := harness.Abstention != nil && harness.Abstention.Recommend
	conflictCount := len(harness.Conflicts)
	latencyDelta := harness.DurationMs - baseline.DurationMs
	tokenDelta := (harness.InputTokens + harness.OutputTokens) - (baseline.InputTokens + baseline.OutputTokens)

	var summary string
	switch {
	case abstained:
		reasonText := "insufficient evidence"
		if len(harness.Abstention.Reasons) > 0 {
			reasonText = strings.Join(harness.Abstention.Reasons, ", ")
		}
		summary = fmt.Sprintf("Harness flagged abstention (%s); %d/%d claims supported, %d conflicts, latency %+dms",
			reasonText, harness.SupportedClaims, harness.VerifiedClaims, conflictCount, latencyDelta)
	case harness.VerifiedClaims > 0:
		summary = fmt.Sprintf("Harness verified %d/%d claims supported (%.0f%%), %d conflicts, latency %+dms",
			harness.SupportedClaims, harness.VerifiedClaims, supportRate*100, conflictCount, latencyDelta)
	default:
		summary = fmt.Sprintf("Harness read %d sources (baseline %d), %d conflicts, latency %+dms",
			len(harness.Sources), len(baseline.Sources), conflictCount, latencyDelta)
	}

	return CompareDiff{
		HarnessAbstained:    abstained,
		VerifiedSupportRate: supportRate,
		ConflictCount:       conflictCount,
		BaselineSourceCount: len(baseline.Sources),
		HarnessSourceCount:  len(harness.Sources),
		LatencyDeltaMs:      latencyDelta,
		TokenDelta:          tokenDelta,
		Summary:             summary,
	}
}

func nonNilSources(sources []Source) []Source {
	if sources == nil {
		return []Source{}
	}

	return sources
}
