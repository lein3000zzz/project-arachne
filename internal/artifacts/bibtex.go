package artifacts

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/uploads"

	"golang.org/x/net/publicsuffix"
)

// BibTeX is the sources of a version as a bibliography, one @online entry
// each, in the order the version numbers them.
func BibTeX(v Version) string {
	var b strings.Builder

	used := map[string]bool{}

	for i, src := range v.Sources {
		if i > 0 {
			b.WriteString("\n")
		}

		title := oneLine(src.Title)
		upload := uploads.Is(src.URL)

		switch {
		case title != "":
		case upload:
			title = "Uploaded file"
		default:
			title = src.URL
		}

		fmt.Fprintf(&b, "@online{%s,\n", uniqueKey(citeKey(src), used))
		bibField(&b, "title", bibEscaper.Replace(title))

		// An upload's address is on a host no one else can reach.
		if upload {
			bibField(&b, "note", "uploaded file")
		} else {
			bibField(&b, "url", bibURL.Replace(src.URL))

			if src.Fetched != nil {
				bibField(&b, "urldate", src.Fetched.Format(time.DateOnly))
			}
		}

		// Both: BibTeX styles read the year, biblatex the date.
		if src.Published != nil {
			bibField(&b, "year", strconv.Itoa(src.Published.Year()))
			bibField(&b, "date", src.Published.Format(time.DateOnly))
		}

		b.WriteString("}\n")
	}

	return b.String()
}

func bibField(b *strings.Builder, name, value string) {
	fmt.Fprintf(b, "  %s = {%s},\n", name, value)
}

// The single pass of a Replacer never escapes an escape's own braces again.
var bibEscaper = strings.NewReplacer(
	`\`, `\textbackslash{}`, `{`, `\{`, `}`, `\}`, `$`, `\$`, `&`, `\&`, `%`, `\%`, `#`, `\#`, `_`, `\_`,
	`~`, `\textasciitilde{}`, `^`, `\textasciicircum{}`,
)

// A url field is read verbatim: escaping its "%" or "_" would break it, and
// only a brace or a space could end it early.
var bibURL = strings.NewReplacer(`{`, `%7B`, `}`, `%7D`, ` `, `%20`)

// Words a key skips, as reference managers do: "arxiv2015deep", not
// "arxiv2015the".
var keySkips = map[string]bool{"a": true, "an": true, "the": true, "on": true, "of": true}

// citeKey is the site's name, the year of publication and the title's first
// word: "arxiv2015deep".
func citeKey(src Source) string {
	key := "upload"

	if !uploads.Is(src.URL) {
		key = "source"

		if u, err := url.Parse(src.URL); err == nil && u.Hostname() != "" {
			host := u.Hostname()
			if site, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
				host = site
			}

			name, _, _ := strings.Cut(host, ".")
			if name = keyWord(name); name != "" {
				key = name
			}
		}
	}

	if src.Published != nil {
		key += strconv.Itoa(src.Published.Year())
	}

	for _, w := range strings.Fields(src.Title) {
		if w = keyWord(w); w != "" && !keySkips[w] {
			return key + w
		}
	}

	return key
}

// keyWord is a word's ASCII letters and digits, lowercased: BibTeX reads
// nothing else in a key reliably, so a title in another script gives none.
func keyWord(s string) string {
	var b strings.Builder

	for _, r := range strings.ToLower(s) {
		if 'a' <= r && r <= 'z' || '0' <= r && r <= '9' {
			b.WriteRune(r)
		}
	}

	return b.String()
}

// uniqueKey is key, or key with the first free suffix: "b", "c", and so on.
func uniqueKey(key string, used map[string]bool) string {
	unique := key

	for i := 1; used[unique]; i++ {
		if i < 26 {
			unique = key + string(rune('a'+i))
		} else {
			unique = key + strconv.Itoa(i+1)
		}
	}

	used[unique] = true

	return unique
}
