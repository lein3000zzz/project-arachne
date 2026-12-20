package interop

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	CaptureKindURL      = "url"
	CaptureKindDOI      = "doi"
	CaptureKindArXiv    = "arxiv"
	CaptureKindBibTeX   = "bibtex"
	CaptureKindCSLJSON  = "csljson"
	CaptureKindQuestion = "question"
)

// SniffResult classifies pasted capture input into a deterministic action kind.
type SniffResult struct {
	Kind       string   `json:"kind"`
	Normalized string   `json:"normalized"`
	URLs       []string `json:"urls"`
	ItemCount  int      `json:"item_count"`
	Label      string   `json:"label"`
}

var (
	bareDOIRe     = regexp.MustCompile(`(?i)^(?:doi:\s*|https?://(?:dx\.)?doi\.org/)?(10\.\d{4,9}/[^\s]+)$`)
	modernArXivRe = regexp.MustCompile(`(?i)^(?:arxiv:\s*)?(\d{4}\.\d{4,5})(?:v\d+)?$`)
	legacyArXivRe = regexp.MustCompile(`(?i)^arxiv:\s*([a-z-]+(?:\.[a-z-]+)?/\d{7})(?:v\d+)?$`)
	arxivURLRe    = regexp.MustCompile(`(?i)^https?://(?:www\.)?arxiv\.org/(?:abs|pdf|html)/((?:\d{4}\.\d{4,5}|[a-z-]+(?:\.[a-z-]+)?/\d{7}))(?:v\d+)?(?:\.pdf)?/?$`)
)

// SniffCapture deterministically classifies pasted text as CSL-JSON, BibTeX,
// DOI, arXiv ID, single/multi-line URLs, or a plain research question.
func SniffCapture(input string) SniffResult {
	trimmed := strings.TrimSpace(string(stripUTF8BOM([]byte(input))))
	if trimmed == "" {
		return SniffResult{
			Kind:  CaptureKindQuestion,
			URLs:  []string{},
			Label: "Empty input",
		}
	}

	// 1. CSL-JSON (array or {"items": [...]} wrapper).
	if trimmed[0] == '[' || trimmed[0] == '{' {
		if items, err := ParseCSLJSON([]byte(trimmed)); err == nil && len(items) > 0 {
			urls := collectResolvedURLs(items)
			norm := ""
			if len(urls) > 0 {
				norm = urls[0]
			} else if items[0].Title != "" {
				norm = items[0].Title
			}
			label := fmt.Sprintf("%d CSL-JSON references", len(items))
			if len(items) == 1 {
				label = "1 CSL-JSON reference"
			}
			return SniffResult{
				Kind:       CaptureKindCSLJSON,
				Normalized: norm,
				URLs:       urls,
				ItemCount:  len(items),
				Label:      label,
			}
		}
	}

	// 2. BibTeX entries.
	if looksLikeBibTeX([]byte(trimmed)) {
		if items, err := ParseBibTeX(trimmed); err == nil && len(items) > 0 {
			urls := collectResolvedURLs(items)
			norm := ""
			if len(urls) > 0 {
				norm = urls[0]
			} else if items[0].Title != "" {
				norm = items[0].Title
			}
			label := fmt.Sprintf("%d BibTeX entries", len(items))
			if len(items) == 1 {
				label = "1 BibTeX entry"
			}
			return SniffResult{
				Kind:       CaptureKindBibTeX,
				Normalized: norm,
				URLs:       urls,
				ItemCount:  len(items),
				Label:      label,
			}
		}
	}

	// 3. Single-line or multi-line DOI / arXiv / HTTP(S) URLs.
	lines := nonEmptyLines(trimmed)
	if len(lines) == 1 {
		line := cleanListBullet(lines[0])
		if doi, normalized, ok := parseDOIToken(line); ok {
			return SniffResult{
				Kind:       CaptureKindDOI,
				Normalized: normalized,
				URLs:       []string{normalized},
				ItemCount:  1,
				Label:      "DOI " + doi,
			}
		}
		if arxivID, normalized, ok := parseArXivToken(line); ok {
			return SniffResult{
				Kind:       CaptureKindArXiv,
				Normalized: normalized,
				URLs:       []string{normalized},
				ItemCount:  1,
				Label:      "arXiv:" + arxivID,
			}
		}
		if u, host, ok := parseHTTPURL(line); ok {
			return SniffResult{
				Kind:       CaptureKindURL,
				Normalized: u,
				URLs:       []string{u},
				ItemCount:  1,
				Label:      "URL (" + host + ")",
			}
		}
	} else if len(lines) > 1 {
		var (
			urls     []string
			seen     = make(map[string]bool, len(lines))
			allValid = true
			allDOI   = true
			allArXiv = true
		)
		for _, rawLine := range lines {
			line := cleanListBullet(rawLine)
			switch {
			case isDOIToken(line):
				_, norm, _ := parseDOIToken(line)
				allArXiv = false
				if !seen[norm] {
					seen[norm] = true
					urls = append(urls, norm)
				}
			case isArXivToken(line):
				_, norm, _ := parseArXivToken(line)
				allDOI = false
				if !seen[norm] {
					seen[norm] = true
					urls = append(urls, norm)
				}
			default:
				u, _, ok := parseHTTPURL(line)
				if !ok {
					allValid = false
					break
				}
				allDOI = false
				allArXiv = false
				if !seen[u] {
					seen[u] = true
					urls = append(urls, u)
				}
			}
			if !allValid {
				break
			}
		}

		if allValid && len(urls) > 0 {
			kind := CaptureKindURL
			label := fmt.Sprintf("%d URLs", len(urls))
			if allDOI {
				kind = CaptureKindDOI
				label = fmt.Sprintf("%d DOIs", len(urls))
			} else if allArXiv {
				kind = CaptureKindArXiv
				label = fmt.Sprintf("%d arXiv papers", len(urls))
			}
			return SniffResult{
				Kind:       kind,
				Normalized: strings.Join(urls, "\n"),
				URLs:       urls,
				ItemCount:  len(urls),
				Label:      label,
			}
		}
	}

	// 4. Plain research question.
	return SniffResult{
		Kind:       CaptureKindQuestion,
		Normalized: collapseSpaces(trimmed),
		URLs:       []string{},
		ItemCount:  0,
		Label:      "Research question",
	}
}

func collectResolvedURLs(items []ZoteroItem) []string {
	urls := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if u := ResolveItemURL(item); u != "" && !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	return urls
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func cleanListBullet(line string) string {
	line = strings.TrimSpace(line)
	for _, prefix := range []string{"- ", "* ", "• "} {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(line[len(prefix):])
		}
	}
	return line
}

func isDOIToken(s string) bool {
	_, _, ok := parseDOIToken(s)
	return ok
}

func parseDOIToken(s string) (string, string, bool) {
	s = strings.TrimSpace(s)
	m := bareDOIRe.FindStringSubmatch(s)
	if len(m) != 2 {
		return "", "", false
	}
	doi := strings.TrimRight(m[1], ".,;)]}>")
	if doi == "" || !strings.Contains(doi, "/") {
		return "", "", false
	}
	return doi, "https://doi.org/" + doi, true
}

func isArXivToken(s string) bool {
	_, _, ok := parseArXivToken(s)
	return ok
}

func parseArXivToken(s string) (string, string, bool) {
	s = strings.TrimSpace(strings.TrimRight(s, ".,;)]}>"))
	if m := arxivURLRe.FindStringSubmatch(s); len(m) == 2 {
		id := strings.ToLower(m[1])
		return id, "https://arxiv.org/abs/" + id, true
	}
	if m := modernArXivRe.FindStringSubmatch(s); len(m) == 2 {
		return m[1], "https://arxiv.org/abs/" + m[1], true
	}
	if m := legacyArXivRe.FindStringSubmatch(s); len(m) == 2 {
		id := strings.ToLower(m[1])
		return id, "https://arxiv.org/abs/" + id, true
	}
	return "", "", false
}

func parseHTTPURL(s string) (string, string, bool) {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, " \t\r\n") {
		return "", "", false
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	host := strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
	if host == "" || (!strings.Contains(host, ".") && host != "localhost") {
		return "", "", false
	}
	return u.String(), host, true
}
