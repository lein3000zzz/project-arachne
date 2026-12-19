// Package brain implements the unified knowledge brain and tri-state topic
// scope algebra across user topics (labs).
package brain

import (
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
)

const (
	MatchAny = "any"
	MatchAll = "all"
)

// ScopeFilter expresses tri-state topic selection: topics can be included
// (combined by Match: "any" union or "all" intersection), excluded (always
// overriding include on overlapping pages), or left unselected.
type ScopeFilter struct {
	Include []uuid.UUID `json:"include,omitempty"`
	Exclude []uuid.UUID `json:"exclude,omitempty"`
	Match   string      `json:"match,omitempty"` // "any" (default, union) | "all" (intersection)
}

// ScopeResolution is the deterministic result of evaluating a ScopeFilter
// against a user's topic memberships and claim counts.
type ScopeResolution struct {
	PageURLs             []string `json:"page_urls"`
	Scoped               bool     `json:"scoped"`
	IncludeCount         int      `json:"include_count"`
	ExcludeCount         int      `json:"exclude_count"`
	Match                string   `json:"match"`
	MatchingPages        int      `json:"matching_pages"`
	ExcludedOverlapPages int      `json:"excluded_overlap_pages"`
	MatchingClaims       int      `json:"matching_claims"`
	Summary              string   `json:"summary"`
}

// NormalizeMatch returns MatchAll when match is "all" (case-insensitive) and
// MatchAny otherwise.
func NormalizeMatch(match string) string {
	if strings.EqualFold(strings.TrimSpace(match), MatchAll) {
		return MatchAll
	}

	return MatchAny
}

// ValidateMatch rejects non-empty match values other than "any" or "all".
func ValidateMatch(match string) error {
	trimmed := strings.TrimSpace(match)
	if trimmed == "" || strings.EqualFold(trimmed, MatchAny) || strings.EqualFold(trimmed, MatchAll) {
		return nil
	}

	return fmt.Errorf("%w: match must be %q or %q", ErrInvalid, MatchAny, MatchAll)
}

// ResolveScope evaluates the tri-state topic scope algebra deterministically.
// Candidate set C is all pages of allUserTopics when Include is empty, the
// union of included topics when Match is "any", or their intersection when
// Match is "all". Exclusion set E is the union of excluded topics. The final
// page set is C \ E so exclusions always win on overlapping pages.
func ResolveScope(
	filter ScopeFilter,
	allUserTopics []uuid.UUID,
	topicToPages map[uuid.UUID][]string,
	pageClaimCounts map[string]int,
) ScopeResolution {
	inc := dedupeUUIDs(filter.Include)
	exc := dedupeUUIDs(filter.Exclude)
	allTopics := dedupeUUIDs(allUserTopics)
	match := NormalizeMatch(filter.Match)
	scoped := len(inc) > 0 || len(exc) > 0

	candidates := make(map[string]struct{})

	switch {
	case len(inc) == 0:
		for _, id := range allTopics {
			addTopicPages(candidates, topicToPages[id])
		}
	case match == MatchAny:
		for _, id := range inc {
			addTopicPages(candidates, topicToPages[id])
		}
	default:
		// Intersection across all included topics.
		addTopicPages(candidates, topicToPages[inc[0]])
		for _, id := range inc[1:] {
			if len(candidates) == 0 {
				break
			}

			next := make(map[string]struct{}, len(topicToPages[id]))
			addTopicPages(next, topicToPages[id])

			for u := range candidates {
				if _, ok := next[u]; !ok {
					delete(candidates, u)
				}
			}
		}
	}

	excluded := make(map[string]struct{})
	for _, id := range exc {
		addTopicPages(excluded, topicToPages[id])
	}

	urls := make([]string, 0, len(candidates))
	overlap := 0

	for u := range candidates {
		if _, cut := excluded[u]; cut {
			overlap++
			continue
		}

		urls = append(urls, u)
	}

	slices.Sort(urls)

	claims := 0
	for _, u := range urls {
		if n := pageClaimCounts[u]; n > 0 {
			claims += n
		}
	}

	res := ScopeResolution{
		PageURLs:             urls,
		Scoped:               scoped,
		IncludeCount:         len(inc),
		ExcludeCount:         len(exc),
		Match:                match,
		MatchingPages:        len(urls),
		ExcludedOverlapPages: overlap,
		MatchingClaims:       claims,
	}
	res.Summary = formatScopeSummary(res)

	return res
}

func dedupeUUIDs(ids []uuid.UUID) []uuid.UUID {
	if len(ids) == 0 {
		return nil
	}

	seen := make(map[uuid.UUID]struct{}, len(ids))
	out := make([]uuid.UUID, 0, len(ids))

	for _, id := range ids {
		if id == uuid.Nil {
			continue
		}

		if _, ok := seen[id]; ok {
			continue
		}

		seen[id] = struct{}{}
		out = append(out, id)
	}

	return out
}

func addTopicPages(dst map[string]struct{}, pages []string) {
	for _, u := range pages {
		if u != "" {
			dst[u] = struct{}{}
		}
	}
}

func formatScopeSummary(res ScopeResolution) string {
	if !res.Scoped {
		return fmt.Sprintf("All knowledge (%d %s, %d %s)",
			res.MatchingPages, plural(res.MatchingPages, "source", "sources"),
			res.MatchingClaims, plural(res.MatchingClaims, "claim", "claims"))
	}

	var b strings.Builder

	switch {
	case res.IncludeCount == 0:
		b.WriteString("All topics")
	case res.IncludeCount == 1:
		b.WriteString("1 topic")
	default:
		fmt.Fprintf(&b, "%d topics (%s)", res.IncludeCount, res.Match)
	}

	if res.ExcludeCount > 0 {
		fmt.Fprintf(&b, ", excluding %d", res.ExcludeCount)
		if res.ExcludedOverlapPages > 0 {
			fmt.Fprintf(&b, " (%d overlapping removed)", res.ExcludedOverlapPages)
		}
	}

	fmt.Fprintf(&b, " · %d %s", res.MatchingPages, plural(res.MatchingPages, "source", "sources"))
	if res.MatchingClaims > 0 {
		fmt.Fprintf(&b, ", %d %s", res.MatchingClaims, plural(res.MatchingClaims, "claim", "claims"))
	}

	return b.String()
}

func plural(n int, singular, pluralForm string) string {
	if n == 1 {
		return singular
	}

	return pluralForm
}
