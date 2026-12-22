package pageparser

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	minCleanTitleRunes  = 4
	minBodyHeadingRunes = 10
	maxBodyHeadingRunes = 140
)

var (
	strictRomanRe = regexp.MustCompile(`^m{0,3}(cm|cd|d?c{0,3})(xc|xl|l?x{0,3})(ix|iv|v?i{0,3})$`)
	pageNumberRe  = regexp.MustCompile(`^(page\s*\d+(\s*(of|/)\s*\d+)?|\d+\s*/\s*\d+|-\s*\d+\s*-|p\.\s*\d+)$`)
	urlLineRe     = regexp.MustCompile(`^(https?://|ftp://|www\.|mailto:)`)
	untitledRe    = regexp.MustCompile(`^untitled([\s._-]*(\d+|doc(ument)?|page|presentation|spreadsheet|file))?$`)
)

var genericTitles = map[string]bool{
	"untitled":                true,
	"untitled document":       true,
	"document":                true,
	"index":                   true,
	"home":                    true,
	"homepage":                true,
	"home page":               true,
	"welcome":                 true,
	"page":                    true,
	"default":                 true,
	"new tab":                 true,
	"loading":                 true,
	"loading...":              true,
	"none":                    true,
	"null":                    true,
	"n/a":                     true,
	"error":                   true,
	"not found":               true,
	"404 not found":           true,
	"403 forbidden":           true,
	"access denied":           true,
	"slide 1":                 true,
	"powerpoint presentation": true,
	"pdf":                     true,
	"no title":                true,
}

var genericTitlePrefixes = []string{
	"microsoft word -",
	"microsoft word:",
	"microsoft powerpoint -",
	"microsoft excel -",
	"index of /",
}

var docTitleExtensions = []string{
	".pdf", ".docx", ".doc", ".pptx", ".ppt", ".xlsx", ".xls", ".rtf", ".txt",
}

var interstitialTitlePrefixes = []string{
	"just a moment",
	"attention required",
	"checking your browser",
	"ddos-guard",
	"verifying you are human",
	"verify you are human",
	"are you a robot",
	"enable javascript and cookies to continue",
	"pardon our interruption",
	"one more step",
	"security check",
	"please wait",
}

var boilerplateBodyTerms = []string{
	"skip to content",
	"skip to main content",
	"accept all cookies",
	"cookie policy",
	"privacy policy",
	"terms of service",
	"terms of use",
	"all rights reserved",
	"table of contents",
	"back to top",
	"subscribe to",
	"sign in to",
	"log in to",
	"create an account",
	"enable javascript",
	"javascript is disabled",
	"share this article",
	"follow us on",
	"copyright ©",
}

var genericURLSegments = map[string]bool{
	"index":    true,
	"default":  true,
	"home":     true,
	"main":     true,
	"view":     true,
	"download": true,
	"pdf":      true,
	"html":     true,
	"abs":      true,
	"article":  true,
	"articles": true,
	"paper":    true,
	"papers":   true,
	"doc":      true,
	"docs":     true,
	"page":     true,
	"pages":    true,
	"en":       true,
	"us":       true,
}

var stripURLExtensions = []string{
	".html", ".htm", ".pdf", ".php", ".aspx", ".asp", ".jsp", ".md", ".txt", ".xml", ".json", ".xhtml",
}

// CleanTitle normalizes rawTitle and replaces garbage, generic, or interstitial
// titles using bodyText headings and rawURL fallbacks.
func CleanTitle(rawTitle, bodyText, rawURL string) string {
	cleaned := collapseTitleSpace(rawTitle)
	if !isGarbageTitle(cleaned) {
		return cleaned
	}

	if heading := extractBodyHeading(bodyText); heading != "" {
		return heading
	}

	if seg := titleFromURLPath(rawURL); seg != "" {
		return seg
	}

	if host := hostFromURL(rawURL); host != "" {
		return host
	}

	return ""
}

func collapseTitleSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func isGarbageTitle(s string) bool {
	if s == "" {
		return true
	}

	if utf8.RuneCountInString(s) < minCleanTitleRunes {
		return true
	}

	lower := strings.ToLower(s)
	baseLower := stripDocTitleExtension(lower)
	trimmedPunct := strings.TrimFunc(baseLower, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if trimmedPunct == "" {
		return true
	}

	// Reject titles without any letters (purely digits, punctuation, dates).
	hasLetter := false
	for _, r := range trimmedPunct {
		if unicode.IsLetter(r) {
			hasLetter = true
			break
		}
	}
	if !hasLetter {
		return true
	}

	if strictRomanRe.MatchString(trimmedPunct) {
		return true
	}

	if untitledRe.MatchString(trimmedPunct) {
		return true
	}

	if genericTitles[lower] || genericTitles[baseLower] || genericTitles[trimmedPunct] {
		return true
	}

	for _, prefix := range genericTitlePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}

	for _, prefix := range interstitialTitlePrefixes {
		if strings.HasPrefix(lower, prefix) || strings.HasPrefix(trimmedPunct, prefix) {
			return true
		}
	}

	return false
}

func extractBodyHeading(bodyText string) string {
	if strings.TrimSpace(bodyText) == "" {
		return ""
	}

	for _, rawLine := range strings.Split(bodyText, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		// Strip markdown ATX heading markers (e.g. "## Section Title ##").
		line = strings.TrimLeft(line, "#")
		line = strings.TrimRight(line, "#")
		line = collapseTitleSpace(line)

		n := utf8.RuneCountInString(line)
		if n < minBodyHeadingRunes || n > maxBodyHeadingRunes {
			continue
		}

		lower := strings.ToLower(line)
		if urlLineRe.MatchString(lower) || pageNumberRe.MatchString(lower) {
			continue
		}

		if isBoilerplateLine(lower) || isGarbageTitle(line) {
			continue
		}

		letters := 0
		for _, r := range line {
			if unicode.IsLetter(r) {
				letters++
			}
		}
		if letters < 3 {
			continue
		}

		return line
	}

	return ""
}

func isBoilerplateLine(lower string) bool {
	for _, term := range boilerplateBodyTerms {
		if strings.Contains(lower, term) {
			return true
		}
	}
	return false
}

func titleFromURLPath(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Path == "" {
		return ""
	}

	segments := strings.Split(u.Path, "/")
	for i := len(segments) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(segments[i])
		if seg == "" {
			continue
		}
		if decoded, err := url.PathUnescape(seg); err == nil {
			seg = decoded
		}
		seg = stripKnownExtension(seg)
		seg = strings.NewReplacer("-", " ", "_", " ", "+", " ").Replace(seg)
		seg = collapseTitleSpace(seg)
		if seg == "" {
			continue
		}

		lower := strings.ToLower(seg)
		if genericURLSegments[lower] {
			continue
		}
		if utf8.RuneCountInString(seg) < minCleanTitleRunes {
			continue
		}
		if isGarbageTitle(seg) {
			continue
		}

		letters := 0
		for _, r := range seg {
			if unicode.IsLetter(r) {
				letters++
			}
		}
		if letters < 2 {
			continue
		}

		return seg
	}

	return ""
}

func stripDocTitleExtension(lower string) string {
	for _, ext := range docTitleExtensions {
		if strings.HasSuffix(lower, ext) {
			return strings.TrimSpace(lower[:len(lower)-len(ext)])
		}
	}
	return lower
}

func stripKnownExtension(seg string) string {
	lower := strings.ToLower(seg)
	for _, ext := range stripURLExtensions {
		if strings.HasSuffix(lower, ext) {
			return seg[:len(seg)-len(ext)]
		}
	}
	return seg
}

func hostFromURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return strings.TrimPrefix(host, "www.")
}
