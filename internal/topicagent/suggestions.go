package topicagent

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

const (
	minSuggestions = 4
	maxSuggestions = 6
)

// PromptSuggestion is a deterministic, state-aware next step surfaced in the topic UI.
type PromptSuggestion struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Prompt string `json:"prompt"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// TopicState summarizes live topic metrics consumed by BuildSuggestions.
type TopicState struct {
	LabID             string
	Title             string
	Topic             string
	Intent            Intent
	TotalClaims       int
	ContestedCount    int
	TopContestedClaim string
	TopClaim          string
	SingleSourceCount int
	SingleSourceClaim string
	SingleSourceRatio float64
	UnreadFrontier    int
	TopFrontierTitle  string
	TopFrontierYear   int
	EntryMissing      bool
	EntryStale        bool
	RelatedTopics     []string
	PagesCount        int
}

// StateFromSnapshot derives TopicState from a TopicSnapshot without extra I/O.
func StateFromSnapshot(snap TopicSnapshot) TopicState {
	title := topicTitle(snap)
	state := TopicState{
		LabID:      snap.LabID,
		Title:      title,
		Topic:      snap.Topic,
		Intent:     snap.Intent,
		PagesCount: len(snap.PageURLs),
	}

	for _, f := range snap.Facts {
		if f.Stale {
			continue
		}
		state.TotalClaims++
		if state.TopClaim == "" {
			state.TopClaim = strings.TrimSpace(f.Claim)
		}
		if len(f.Contested) > 0 {
			state.ContestedCount++
			if state.TopContestedClaim == "" {
				state.TopContestedClaim = strings.TrimSpace(f.Claim)
			}
		}
		if f.Agree <= 1 {
			state.SingleSourceCount++
			if state.SingleSourceClaim == "" {
				state.SingleSourceClaim = strings.TrimSpace(f.Claim)
			}
		}
	}

	if state.TotalClaims > 0 {
		state.SingleSourceRatio = float64(state.SingleSourceCount) / float64(state.TotalClaims)
	}

	frontier := selectFrontier(snap.Works, 12)
	for _, w := range frontier {
		if !w.Read {
			state.UnreadFrontier++
			if state.TopFrontierTitle == "" {
				state.TopFrontierTitle = w.Title
				state.TopFrontierYear = w.Year
			}
		}
	}

	if snap.Entry == nil || strings.TrimSpace(snap.Entry.BodyMarkdown) == "" {
		state.EntryMissing = true
	} else if !snap.LatestData.IsZero() && snap.LatestData.After(snap.Entry.UpdatedAt) {
		state.EntryStale = true
	}

	state.RelatedTopics = siblingNames(snap.LabID, snap.Siblings)

	return state
}

// BuildSuggestions produces 4-6 deterministic, contextual prompt suggestions
// based on live claims, conflicts, unread frontier works, and encyclopedia state.
func BuildSuggestions(state TopicState) []PromptSuggestion {
	subject := strings.TrimSpace(state.Title)
	if subject == "" {
		subject = strings.TrimSpace(state.Topic)
	}
	if subject == "" {
		subject = "this topic"
	}

	out := make([]PromptSuggestion, 0, maxSuggestions)
	seen := make(map[string]struct{}, maxSuggestions)
	add := func(s PromptSuggestion) {
		if len(out) >= maxSuggestions {
			return
		}
		if _, exists := seen[s.ID]; exists {
			return
		}
		seen[s.ID] = struct{}{}
		out = append(out, s)
	}

	// Intent-boosted priority when contrarian or frontier is explicitly selected.
	if state.Intent.Preset == IntentContrarian && state.ContestedCount == 0 && state.TotalClaims > 0 {
		add(counterEvidenceSuggestion(subject, state.SingleSourceClaim))
	}
	if state.Intent.Preset == IntentFrontier && state.UnreadFrontier > 0 {
		add(frontierSuggestion(subject, state))
	}

	if state.ContestedCount > 0 {
		claimSnippet := truncateText(state.TopContestedClaim, 110)
		prompt := fmt.Sprintf("Investigate the contested claims in %s, compare the conflicting quotes and source independence, and clarify which side has stronger evidence.", subject)
		if claimSnippet != "" {
			prompt = fmt.Sprintf("Resolve the conflict around %q in %s by comparing the supporting and contradicting sources side by side.", claimSnippet, subject)
		}
		add(PromptSuggestion{
			ID:     "resolve_conflict",
			Label:  "Resolve contested claim",
			Prompt: prompt,
			Kind:   "conflict",
			Reason: fmt.Sprintf("%d contested %s detected in the Fact Ledger", state.ContestedCount, plural(state.ContestedCount, "claim", "claims")),
		})
	}

	if state.SingleSourceCount > 0 {
		claimSnippet := truncateText(state.SingleSourceClaim, 110)
		prompt := fmt.Sprintf("Find independent sources to corroborate or challenge the single-source claims in %s.", subject)
		if claimSnippet != "" {
			prompt = fmt.Sprintf("Find independent corroboration or counter-evidence for the single-source claim: %q.", claimSnippet)
		}
		add(PromptSuggestion{
			ID:     "corroborate_fragile",
			Label:  "Corroborate fragile claim",
			Prompt: prompt,
			Kind:   "corroborate",
			Reason: fmt.Sprintf("%d %s currently rely on a single source", state.SingleSourceCount, plural(state.SingleSourceCount, "claim", "claims")),
		})
	}

	if state.UnreadFrontier > 0 {
		add(frontierSuggestion(subject, state))
	}

	if state.EntryMissing {
		add(PromptSuggestion{
			ID:     "compile_encyclopedia",
			Label:  "Compile Living Encyclopedia",
			Prompt: fmt.Sprintf("Compile a Living Encyclopedia entry for %s covering verified findings, open conflicts, and newest frontier works.", subject),
			Kind:   "encyclopedia",
			Reason: "No saved encyclopedia entry exists yet for this topic",
		})
	} else if state.EntryStale {
		add(PromptSuggestion{
			ID:     "refresh_encyclopedia",
			Label:  "Refresh Living Encyclopedia",
			Prompt: fmt.Sprintf("Refresh the Living Encyclopedia entry for %s to incorporate the latest extracted claims and frontier sources.", subject),
			Kind:   "encyclopedia",
			Reason: "New claims or works arrived after the last encyclopedia update",
		})
	}

	if len(state.RelatedTopics) > 0 {
		other := state.RelatedTopics[0]
		add(PromptSuggestion{
			ID:     "bridge_related",
			Label:  "Connect with " + truncateText(other, 32),
			Prompt: fmt.Sprintf("Compare overlapping sources and claims between %s and [[%s]], highlighting shared conclusions and tensions.", subject, other),
			Kind:   "bridge",
			Reason: fmt.Sprintf("Shares sources or claim subjects with %s", other),
		})
	}

	if state.Intent.Preset == IntentPractical {
		add(PromptSuggestion{
			ID:     "practical_benchmarks",
			Label:  "Extract benchmarks & trade-offs",
			Prompt: fmt.Sprintf("Summarize concrete implementations, benchmark numbers, and operational trade-offs in %s with source citations.", subject),
			Kind:   "research",
			Reason: "Tailored to the Practical & Benchmarks topic intent",
		})
	}

	if state.Intent.Preset == IntentSurvey {
		add(PromptSuggestion{
			ID:     "survey_lineage",
			Label:  "Trace foundational lineage",
			Prompt: fmt.Sprintf("Map how foundational works in %s evolved into current consensus, noting key inflection points.", subject),
			Kind:   "research",
			Reason: "Tailored to the Foundational Survey topic intent",
		})
	}

	// Deterministic fallbacks to guarantee 4-6 actionable suggestions.
	add(counterEvidenceSuggestion(subject, cmp.Or(state.TopContestedClaim, state.SingleSourceClaim, state.TopClaim)))

	add(PromptSuggestion{
		ID:     "compare_raw_vs_harness",
		Label:  "Compare raw vs harness",
		Prompt: fmt.Sprintf("Run a side-by-side raw model vs evidence-grounded harness comparison on the core question of %s.", subject),
		Kind:   "compare",
		Reason: "Check how grounded evidence changes the model's answer",
	})

	if state.PagesCount < 3 || state.TotalClaims == 0 {
		add(PromptSuggestion{
			ID:     "expand_research",
			Label:  "Expand research sources",
			Prompt: fmt.Sprintf("Discover and read authoritative primary sources on %s matching the current research intent.", subject),
			Kind:   "research",
			Reason: "Corpus is still small; additional independent sources will strengthen verification",
		})
	}

	if len(out) < minSuggestions {
		add(PromptSuggestion{
			ID:     "refresh_encyclopedia",
			Label:  "Synthesize Living Encyclopedia",
			Prompt: fmt.Sprintf("Synthesize an updated Living Encyclopedia overview for %s with quote-anchored citations.", subject),
			Kind:   "encyclopedia",
			Reason: "Keep the topic encyclopedia current and readable",
		})
	}

	if len(out) < minSuggestions {
		add(PromptSuggestion{
			ID:     "expand_research",
			Label:  "Discover newer frontier articles",
			Prompt: fmt.Sprintf("Search for the newest primary articles and papers on %s to expand the Research Map.", subject),
			Kind:   "research",
			Reason: "Broaden source diversity and recency coverage",
		})
	}

	return out
}

func frontierSuggestion(subject string, state TopicState) PromptSuggestion {
	prompt := fmt.Sprintf("Read and digest the newest unread frontier articles in %s and update the encyclopedia entry.", subject)
	if state.TopFrontierTitle != "" {
		title := truncateText(state.TopFrontierTitle, 90)
		if state.TopFrontierYear > 0 {
			prompt = fmt.Sprintf("Read the unread frontier work %q (%d) and extract its key claims into %s.", title, state.TopFrontierYear, subject)
		} else {
			prompt = fmt.Sprintf("Read the unread frontier work %q and extract its key claims into %s.", title, subject)
		}
	}

	return PromptSuggestion{
		ID:     "read_frontier",
		Label:  "Read newest frontier works",
		Prompt: prompt,
		Kind:   "frontier",
		Reason: fmt.Sprintf("%d unread frontier %s waiting in the Research Map", state.UnreadFrontier, plural(state.UnreadFrontier, "work", "works")),
	}
}

func counterEvidenceSuggestion(subject, focusClaim string) PromptSuggestion {
	prompt := fmt.Sprintf("Run an adversarial counter-evidence search on %s to surface contradicting studies, edge cases, and failure modes.", subject)
	if trimmed := truncateText(focusClaim, 100); trimmed != "" {
		prompt = fmt.Sprintf("Search for counter-evidence and edge cases challenging %q in %s.", trimmed, subject)
	}
	return PromptSuggestion{
		ID:     "counter_evidence",
		Label:  "Run counter-evidence check",
		Prompt: prompt,
		Kind:   "counter_evidence",
		Reason: "Stress-test core claims against external counter-evidence",
	}
}

func siblingNames(selfLabID string, siblings []SiblingTopic) []string {
	var names []string
	for _, s := range siblings {
		if s.LabID == selfLabID {
			continue
		}
		if len(s.SharedURLs) == 0 && len(s.SharedSubjects) == 0 {
			continue
		}
		name := strings.TrimSpace(s.Name)
		if name == "" || slices.Contains(names, name) {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func truncateText(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(r[:maxRunes])
	}
	return strings.TrimSpace(string(r[:maxRunes-3])) + "..."
}

func plural(n int, singular, many string) string {
	if n == 1 {
		return singular
	}
	return many
}
