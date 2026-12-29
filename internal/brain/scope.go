// Package brain implements the unified knowledge brain and tri-state topic
// scope algebra across user topics (labs).
package brain

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
)

const (
	MatchAny = "any"
	MatchAll = "all"
)

// ScopeFilter expresses tri-state topic and tag selection: topics and tags can
// be included (combined by Match: "any" union or "all" intersection), excluded
// (always overriding include on overlapping pages), or left unselected.
type ScopeFilter struct {
	Include     []uuid.UUID `json:"include,omitempty"`
	Exclude     []uuid.UUID `json:"exclude,omitempty"`
	IncludeTags []string    `json:"include_tags,omitempty"`
	ExcludeTags []string    `json:"exclude_tags,omitempty"`
	Match       string      `json:"match,omitempty"` // "any" (default, union) | "all" (intersection)
}

// ScopeResolution is the deterministic result of evaluating a ScopeFilter
// against a user's topic memberships and claim counts.
type ScopeResolution struct {
	PageURLs []string `json:"page_urls"`
	// Every page of what is excluded, in scope otherwise or not.
	ExcludedURLs         []string `json:"-"`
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
	return ResolveScopeWithTags(filter, allUserTopics, topicToPages, nil, pageClaimCounts)
}

// ResolveScopeWithTags evaluates tri-state topic and tag scope algebra
// deterministically. Included topic sets and included tag sets are combined
// via Match ("any" union or "all" intersection). Excluded topics and excluded
// tags form exclusion set E; final pages are C \ E so exclusions always win.
func ResolveScopeWithTags(
	filter ScopeFilter,
	allUserTopics []uuid.UUID,
	topicToPages map[uuid.UUID][]string,
	tagToPages map[string][]string,
	pageClaimCounts map[string]int,
) ScopeResolution {
	incTopics := dedupeUUIDs(filter.Include)
	excTopics := dedupeUUIDs(filter.Exclude)
	incTags := NormalizeTags(filter.IncludeTags)
	excTags := NormalizeTags(filter.ExcludeTags)
	allTopics := dedupeUUIDs(allUserTopics)
	match := NormalizeMatch(filter.Match)

	incCount := len(incTopics) + len(incTags)
	excCount := len(excTopics) + len(excTags)
	scoped := incCount > 0 || excCount > 0

	incSets := make([][]string, 0, incCount)
	for _, id := range incTopics {
		incSets = append(incSets, topicToPages[id])
	}
	for _, tag := range incTags {
		incSets = append(incSets, tagToPages[tag])
	}

	candidates := make(map[string]struct{})

	switch {
	case len(incSets) == 0:
		for _, id := range allTopics {
			addTopicPages(candidates, topicToPages[id])
		}
		for _, pages := range tagToPages {
			addTopicPages(candidates, pages)
		}
	case match == MatchAny:
		for _, pages := range incSets {
			addTopicPages(candidates, pages)
		}
	default:
		// Intersection across all included topic and tag sets.
		addTopicPages(candidates, incSets[0])
		for _, pages := range incSets[1:] {
			if len(candidates) == 0 {
				break
			}

			next := make(map[string]struct{}, len(pages))
			addTopicPages(next, pages)

			for u := range candidates {
				if _, ok := next[u]; !ok {
					delete(candidates, u)
				}
			}
		}
	}

	excluded := make(map[string]struct{})
	for _, id := range excTopics {
		addTopicPages(excluded, topicToPages[id])
	}
	for _, tag := range excTags {
		addTopicPages(excluded, tagToPages[tag])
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
		ExcludedURLs:         slices.Sorted(maps.Keys(excluded)),
		Scoped:               scoped,
		IncludeCount:         incCount,
		ExcludeCount:         excCount,
		Match:                match,
		MatchingPages:        len(urls),
		ExcludedOverlapPages: overlap,
		MatchingClaims:       claims,
	}
	res.Summary = formatScopeSummary(res, len(incTopics), len(excTopics), incTags, excTags)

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

func formatScopeSummary(res ScopeResolution, incTopics, excTopics int, incTags, excTags []string) string {
	if !res.Scoped {
		return fmt.Sprintf("All knowledge (%d %s, %d %s)",
			res.MatchingPages, plural(res.MatchingPages, "source", "sources"),
			res.MatchingClaims, plural(res.MatchingClaims, "claim", "claims"))
	}

	var b strings.Builder

	if len(incTags) == 0 && len(excTags) == 0 {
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
	} else {
		pos := make([]string, 0, 1+len(incTags))
		if incTopics == 1 {
			pos = append(pos, "1 topic")
		} else if incTopics > 1 {
			pos = append(pos, fmt.Sprintf("%d topics", incTopics))
		}
		for _, tag := range incTags {
			pos = append(pos, "#"+tag)
		}

		if len(pos) == 0 {
			b.WriteString("All knowledge")
		} else {
			b.WriteString(strings.Join(pos, ", "))
			if res.IncludeCount > 1 && res.Match == MatchAll {
				b.WriteString(" (all)")
			}
		}

		neg := make([]string, 0, 1+len(excTags))
		if excTopics == 1 {
			neg = append(neg, "excluding 1 topic")
		} else if excTopics > 1 {
			neg = append(neg, fmt.Sprintf("excluding %d topics", excTopics))
		}
		for _, tag := range excTags {
			neg = append(neg, "-#"+tag)
		}

		if len(neg) > 0 {
			b.WriteString(", ")
			b.WriteString(strings.Join(neg, ", "))
			if res.ExcludedOverlapPages > 0 {
				fmt.Fprintf(&b, " (%d overlapping removed)", res.ExcludedOverlapPages)
			}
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
