package artifacts

import (
	"fmt"
	"strings"
)

// Words a long quote's link keeps at each end: the browser highlights from
// the first to the last, and the link stays short enough to read and paste.
const fragmentWords = 5

// TextFragment is the address of a page opened at words quoted from it: a
// text fragment, which browsers that support it scroll to and highlight, and
// others ignore. Empty for a quote with no words.
func TextFragment(rawURL, quote string) string {
	words := strings.Fields(longestPiece(quote))
	if len(words) == 0 {
		return ""
	}

	directive := fragmentEscape(strings.Join(words, " "))
	if len(words) > 2*fragmentWords {
		directive = fragmentEscape(strings.Join(words[:fragmentWords], " ")) + "," +
			fragmentEscape(strings.Join(words[len(words)-fragmentWords:], " "))
	}

	base, fragment, _ := strings.Cut(rawURL, "#")
	if strings.Contains(fragment, ":~:") {
		return rawURL + "&text=" + directive
	}

	return base + "#" + fragment + ":~:text=" + directive
}

// longestPiece: a quote is checked piece by piece around its ellipses, and
// the pieces may lie apart on the page, or on different pages - one piece is
// what a link can be sure to find.
func longestPiece(quote string) string {
	var (
		best  string
		words int
	)

	for _, piece := range strings.Split(strings.ReplaceAll(quote, "...", "…"), "…") {
		if n := len(strings.Fields(piece)); n > words {
			best, words = piece, n
		}
	}

	return best
}

// fragmentEscape leaves only unreserved characters as they are: a text
// directive splits on "," and "&" and reads a "-" at either end as context,
// so those must be escaped beyond what a URL needs.
func fragmentEscape(s string) string {
	var b strings.Builder

	for i := range len(s) {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}

		fmt.Fprintf(&b, "%%%02X", c)
	}

	return b.String()
}
