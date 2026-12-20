package brain

import (
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

const (
	maxTagRunes    = 40
	maxTagsPerItem = 30
)

// TagSummary summarizes a user-written tag across topics and pages (including
// topic-inherited tags on each topic's pages).
type TagSummary struct {
	Tag        string `json:"tag"`
	TopicCount int    `json:"topic_count"`
	PageCount  int    `json:"page_count"`
}

// NormalizeTag canonicalizes a single user-written tag: trims spaces, strips
// leading '#' characters, lowercases, maps whitespace to '-', retains only
// Unicode letters, digits, '-', '_', and '/', collapses repeated '-', trims
// leading/trailing '-' and '/', and caps length at 40 runes.
func NormalizeTag(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, "#")
	s = strings.ToLower(s)

	var b strings.Builder
	b.Grow(len(s))

	lastDash := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		case r == '-':
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '/':
			b.WriteRune(r)
			lastDash = false
		}
	}

	out := strings.Trim(b.String(), "-/")
	if out == "" {
		return ""
	}

	runes := []rune(out)
	if len(runes) > maxTagRunes {
		out = strings.Trim(string(runes[:maxTagRunes]), "-/")
	}

	return out
}

// NormalizeTags normalizes, drops empties, deduplicates in sorted order, and
// caps the result at 30 tags.
func NormalizeTags(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))

	for _, item := range raw {
		tag := NormalizeTag(item)
		if tag == "" {
			continue
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}

	if len(out) == 0 {
		return nil
	}

	slices.Sort(out)
	if len(out) > maxTagsPerItem {
		out = out[:maxTagsPerItem]
	}

	return out
}

// BuildTagToPages maps each normalized tag to the sorted, deduplicated list of
// page URLs carrying that tag either directly (via pageTags) or by inheritance
// from any topic (via topicTags and topicToPages).
func BuildTagToPages(
	topicTags map[uuid.UUID][]string,
	topicToPages map[uuid.UUID][]string,
	pageTags map[string][]string,
) map[string][]string {
	sets := make(map[string]map[string]struct{})
	add := func(tag, pageURL string) {
		if tag == "" || pageURL == "" {
			return
		}
		pages := sets[tag]
		if pages == nil {
			pages = make(map[string]struct{})
			sets[tag] = pages
		}
		pages[pageURL] = struct{}{}
	}

	for topicID, rawTags := range topicTags {
		pages := topicToPages[topicID]
		if len(pages) == 0 {
			continue
		}
		for _, tag := range NormalizeTags(rawTags) {
			for _, u := range pages {
				add(tag, u)
			}
		}
	}

	for pageURL, rawTags := range pageTags {
		pageURL = strings.TrimSpace(pageURL)
		if pageURL == "" {
			continue
		}
		for _, tag := range NormalizeTags(rawTags) {
			add(tag, pageURL)
		}
	}

	out := make(map[string][]string, len(sets))
	for tag, pages := range sets {
		urls := make([]string, 0, len(pages))
		for u := range pages {
			urls = append(urls, u)
		}
		slices.Sort(urls)
		out[tag] = urls
	}

	return out
}
