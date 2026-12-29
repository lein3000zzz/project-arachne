package answer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
)

// HopStatus classifies the deterministic verification outcome of a sub-question.
type HopStatus string

const (
	HopSupported    HopStatus = "supported"
	HopContested    HopStatus = "contested"
	HopInsufficient HopStatus = "insufficient"

	scopeDecompose   = "decompose"
	decomposeMaxToks = 300
	maxSubQuestions  = 4
	minSubQuestions  = 2
)

const decomposeSystemPrompt = `You decide whether a research question should be split into atomic sub-questions.
Reply with JSON only: {"atomic": true|false, "subquestions": ["..."]}.

- Set "atomic": true and "subquestions": [] if the question asks a single focused thing.
- Set "atomic": false and list 2 to 4 short, self-contained sub-questions if the question compares entities, asks multiple parts, or requires combining separate facts.
- Each sub-question must stand on its own without pronouns referring to other sub-questions.
- Keep sub-questions in the language of the original question.`

const synthesizeSystemPrompt = `You synthesize a final answer from verified sub-question results.

- Use ONLY facts from hops marked "supported" or "contested". Never invent or infer answers for hops marked "insufficient".
- Preserve inline source citations like [1], [2] from the verified hop answers.
- For any hop marked "contested", note that the sources disagree.
- For any hop marked "insufficient", explicitly state that the available evidence was insufficient to answer that sub-question.
- Answer concisely in the language of the original question using Markdown.`

// SubHop holds the answer, verification counts, and deterministic status of one
// decomposed sub-question.
type SubHop struct {
	Index          int                   `json:"index"`
	Question       string                `json:"question"`
	Status         HopStatus             `json:"status"`
	Answer         string                `json:"answer"`
	Sources        []Source              `json:"sources"`
	Cited          []int                 `json:"cited,omitempty"`
	VerifiedCount  int                   `json:"verified_count"`
	SupportedCount int                   `json:"supported_count"`
	ConflictCount  int                   `json:"conflict_count"`
	Abstention     *AbstentionAssessment `json:"abstention,omitempty"`
	DurationMs     int64                 `json:"duration_ms"`
}

// DecomposeResult holds the decomposed hops, merged deduplicated sources, and
// grounded final synthesis for a multi-hop question.
type DecomposeResult struct {
	Question          string    `json:"question"`
	Decomposed        bool      `json:"decomposed"`
	Answer            string    `json:"answer"`
	Hops              []SubHop  `json:"hops"`
	Sources           []Source  `json:"sources"`
	Cited             []int     `json:"cited"`
	PartialAbstention bool      `json:"partial_abstention"`
	AllInsufficient   bool      `json:"all_insufficient"`
	Model             string    `json:"model,omitempty"`
	Usage             llm.Usage `json:"usage"`
	DurationMs        int64     `json:"duration_ms"`
}

type decomposePlanReply struct {
	Atomic       bool     `json:"atomic"`
	Subquestions []string `json:"subquestions"`
}

// Decompose breaks complex questions into 2–4 atomic sub-questions, answers and
// verifies each hop sequentially against the Fact Ledger, and synthesizes a
// final answer grounded strictly in verified hops.
func (s *Service) Decompose(ctx context.Context, req Request) (DecomposeResult, error) {
	question := strings.TrimSpace(req.Query)
	if question == "" {
		return DecomposeResult{}, retrieval.ErrEmptyQuery
	}

	started := time.Now()
	req.Query = question
	decomposeCtx := llm.WithUsageScope(ctx, scopeDecompose, "")

	var totalUsage llm.Usage

	subquestions, decomposed, planUsage, err := s.planSubquestions(decomposeCtx, question)
	if err != nil {
		return DecomposeResult{}, err
	}

	addUsage(&totalUsage, planUsage)

	hops := make([]SubHop, 0, len(subquestions))
	for i, subq := range subquestions {
		if err := ctx.Err(); err != nil {
			return DecomposeResult{}, err
		}

		hop, hopUsage, err := s.runHop(decomposeCtx, req, i+1, subq)
		if err != nil {
			return DecomposeResult{}, err
		}

		addUsage(&totalUsage, hopUsage)
		hops = append(hops, hop)
	}

	mergedSources, hopCiteMaps := mergeHopSources(hops)

	anyUsable := false
	anyInsufficient := false
	for _, h := range hops {
		if h.Status == HopInsufficient {
			anyInsufficient = true
		} else {
			anyUsable = true
		}
	}

	allInsufficient := !anyUsable
	res := DecomposeResult{
		Question:          question,
		Decomposed:        decomposed,
		Hops:              hops,
		Sources:           mergedSources,
		Cited:             []int{},
		PartialAbstention: anyInsufficient,
		AllInsufficient:   allInsufficient,
		Model:             llm.ModelOf(decomposeCtx, s.chat),
		Usage:             totalUsage,
	}

	if allInsufficient {
		res.Answer = insufficientSummary(hops)
		res.DurationMs = time.Since(started).Milliseconds()
		return res, nil
	}

	if !decomposed && len(hops) == 1 {
		res.Answer = hops[0].Answer
		res.Cited = cited(res.Answer, len(mergedSources))
		res.DurationMs = time.Since(started).Milliseconds()
		return res, nil
	}

	synthPrompt := buildSynthesisPrompt(question, hops, hopCiteMaps, mergedSources)
	synthResp, err := s.chat.Stream(decomposeCtx, llm.Request{
		System:      synthesizeSystemPrompt,
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: synthPrompt}},
		MaxTokens:   s.cfg.MaxTokens,
		Temperature: cmp.Or(req.Temperature, s.cfg.Temperature),
	}, nil)
	if err != nil {
		return DecomposeResult{}, fmt.Errorf("synthesizing decomposed answer: %w", err)
	}

	addUsage(&res.Usage, synthResp.Usage)
	res.Answer = synthResp.Text
	res.Cited = cited(res.Answer, len(mergedSources))
	res.DurationMs = time.Since(started).Milliseconds()

	return res, nil
}

func (s *Service) planSubquestions(ctx context.Context, question string) ([]string, bool, llm.Usage, error) {
	resp, err := s.chat.Stream(ctx, llm.Request{
		System:      decomposeSystemPrompt,
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: "Question: " + question}},
		MaxTokens:   decomposeMaxToks,
		Temperature: new(float64),
		JSON:        true,
	}, nil)
	if err != nil {
		if ctx.Err() != nil || isProviderError(err) {
			return nil, false, resp.Usage, err
		}

		// Non-fatal transport/formatting hiccup: degrade to single-hop execution.
		return []string{question}, false, resp.Usage, nil
	}

	var reply decomposePlanReply
	if err := json.Unmarshal([]byte(jsonObject(resp.Text)), &reply); err != nil {
		return []string{question}, false, resp.Usage, nil
	}

	if reply.Atomic {
		return []string{question}, false, resp.Usage, nil
	}

	cleaned := normalizeSubquestions(reply.Subquestions)
	if len(cleaned) < minSubQuestions {
		return []string{question}, false, resp.Usage, nil
	}

	return cleaned, true, resp.Usage, nil
}

func (s *Service) runHop(ctx context.Context, baseReq Request, index int, subq string) (SubHop, llm.Usage, error) {
	hopStart := time.Now()

	hopReq := baseReq
	hopReq.Query = subq
	hopReq.Passages = false

	res, err := s.Answer(ctx, hopReq, Events{})
	if errors.Is(err, ErrNoSources) {
		return SubHop{
			Index:      index,
			Question:   subq,
			Status:     HopInsufficient,
			Sources:    []Source{},
			Abstention: &AbstentionAssessment{Recommend: true, Reasons: []string{"no_sources"}},
			DurationMs: time.Since(hopStart).Milliseconds(),
		}, llm.Usage{}, nil
	}
	if err != nil {
		return SubHop{}, llm.Usage{}, err
	}

	v, err := s.verifyOrAssess(ctx, res)
	if err != nil {
		return SubHop{}, res.Usage, err
	}

	verifiedCount, supportedCount, _, _ := countClaimVerdicts(v.Claims)
	status := classifyHop(res, v, s.Verifying(), verifiedCount, supportedCount)

	return SubHop{
		Index:          index,
		Question:       subq,
		Status:         status,
		Answer:         res.Answer,
		Sources:        nonNilSources(res.Sources),
		Cited:          res.Cited,
		VerifiedCount:  verifiedCount,
		SupportedCount: supportedCount,
		ConflictCount:  len(v.Conflicts),
		Abstention:     v.Abstain,
		DurationMs:     time.Since(hopStart).Milliseconds(),
	}, res.Usage, nil
}

// classifyHop maps retrieval, verification, conflict, and abstention signals to
// a deterministic hop status. Unresolved conflict alone marks a hop contested;
// missing, weak, or unverified evidence marks it insufficient.
func classifyHop(res Result, v Verification, verifying bool, verifiedCount, supportedCount int) HopStatus {
	// The reranker's doubt gives way to a claim borne out, as far as Assess
	// lets it.
	if len(res.Sources) == 0 || res.Weak && supportedCount == 0 {
		return HopInsufficient
	}

	if verifiedCount > 0 && supportedCount == 0 {
		return HopInsufficient
	}

	if verifying && len(v.Claims) > 0 && supportedCount == 0 {
		return HopInsufficient
	}

	contested := len(v.Conflicts) > 0
	insufficientAbstain := false

	if v.Abstain != nil {
		contested = v.Abstain.UnresolvedConflict

		if v.Abstain.Recommend {
			if len(v.Abstain.Reasons) == 0 {
				insufficientAbstain = true
			} else {
				for _, reason := range v.Abstain.Reasons {
					if isContestedReason(reason) {
						contested = true
					} else {
						insufficientAbstain = true
					}
				}
			}
		}
	}

	if insufficientAbstain {
		return HopInsufficient
	}

	if contested {
		return HopContested
	}

	return HopSupported
}

func isContestedReason(reason string) bool {
	lower := strings.ToLower(strings.TrimSpace(reason))
	return strings.Contains(lower, "conflict") || strings.Contains(lower, "contest")
}

func normalizeSubquestions(raw []string) []string {
	out := make([]string, 0, min(len(raw), maxSubQuestions))
	seen := make(map[string]bool, len(raw))

	for _, item := range raw {
		q := strings.Join(strings.Fields(strings.TrimSpace(item)), " ")
		if q == "" {
			continue
		}

		key := strings.ToLower(q)
		if seen[key] {
			continue
		}

		seen[key] = true
		out = append(out, q)

		if len(out) == maxSubQuestions {
			break
		}
	}

	return out
}

func mergeHopSources(hops []SubHop) ([]Source, []map[int]int) {
	merged := []Source{}
	byURL := map[string]int{}
	maps := make([]map[int]int, len(hops))

	for i, hop := range hops {
		citeMap := make(map[int]int, len(hop.Sources))
		for _, src := range hop.Sources {
			n, ok := byURL[src.URL]
			if !ok {
				n = len(merged) + 1
				byURL[src.URL] = n

				copied := src
				copied.N = n
				merged = append(merged, copied)
			}

			citeMap[src.N] = n
		}

		maps[i] = citeMap
	}

	return merged, maps
}

func remapCitations(text string, mapping map[int]int) string {
	if len(mapping) == 0 {
		return text
	}

	known := func(n int) bool { _, ok := mapping[n]; return ok }

	return citation.ReplaceAllStringFunc(ungrouped(text, known), func(m string) string {
		sub := citation.FindStringSubmatch(m)
		if len(sub) != 2 {
			return m
		}

		n, err := strconv.Atoi(sub[1])
		if err != nil {
			return m
		}

		if mapped, ok := mapping[n]; ok {
			return fmt.Sprintf("[%d]", mapped)
		}

		return m
	})
}

func buildSynthesisPrompt(question string, hops []SubHop, citeMaps []map[int]int, sources []Source) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Original question: %s\n\nSub-question results:\n\n", question)

	for i, h := range hops {
		fmt.Fprintf(&b, "Hop %d [status: %s]\nSub-question: %s\n", h.Index, h.Status, h.Question)

		if h.Status == HopInsufficient {
			b.WriteString("Evidence: Insufficient verified evidence; do not answer this sub-question.\n\n")
			continue
		}

		if h.Status == HopContested && h.ConflictCount > 0 {
			fmt.Fprintf(&b, "Note: %d source conflict(s) detected on this sub-question.\n", h.ConflictCount)
		}

		remapped := remapCitations(strings.TrimSpace(h.Answer), citeMaps[i])
		fmt.Fprintf(&b, "Verified answer: %s\n\n", remapped)
	}

	if len(sources) > 0 {
		b.WriteString("Sources:\n")
		for _, src := range sources {
			fmt.Fprintf(&b, "[%d] %s (%s)\n", src.N, src.Title, src.URL)
		}
		b.WriteByte('\n')
	}

	b.WriteString("Synthesize the final answer from the verified hops above.")

	return b.String()
}

func insufficientSummary(hops []SubHop) string {
	var b strings.Builder
	b.WriteString("Insufficient verified evidence to answer this question.")

	if len(hops) == 1 {
		fmt.Fprintf(&b, "\n\nThe available sources did not provide enough verified support for: %s", hops[0].Question)
		if hops[0].Abstention != nil && len(hops[0].Abstention.Reasons) > 0 {
			fmt.Fprintf(&b, " (%s).", strings.Join(hops[0].Abstention.Reasons, ", "))
		}

		return b.String()
	}

	b.WriteString("\n\nNone of the sub-questions had sufficient verified evidence:\n")
	for _, h := range hops {
		fmt.Fprintf(&b, "- %s", h.Question)
		if h.Abstention != nil && len(h.Abstention.Reasons) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(h.Abstention.Reasons, ", "))
		}
		b.WriteByte('\n')
	}

	return strings.TrimRight(b.String(), "\n")
}

func addUsage(dst *llm.Usage, src llm.Usage) {
	dst.InputTokens += src.InputTokens
	dst.OutputTokens += src.OutputTokens
	dst.CachedTokens += src.CachedTokens
}

func isProviderError(err error) bool {
	return errors.Is(err, llm.ErrNoModel) ||
		errors.Is(err, llm.ErrQuota) ||
		errors.Is(err, llm.ErrRateLimit) ||
		errors.Is(err, llm.ErrAuth) ||
		errors.Is(err, llm.ErrBudgetExceeded)
}
