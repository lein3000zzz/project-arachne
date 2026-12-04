package artifacts

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/markdown"
	"web-crawler/internal/uploads"
)

// Markdown is the artifact as a document of its own: sections under their
// headings, the sources it cites, and what its check could not bear out - a
// reader of the file alone still sees which claims stand on what.
func Markdown(a Artifact, v Version) string {
	return document(a, v, false)
}

// ExportMarkdown is Markdown for a reader with a browser at hand: after each
// claim the check bore out, a link per page it cites that opens the page at
// the words bearing it out. The links are reference-style, defined under the
// section, so the text still reads as text.
func ExportMarkdown(a Artifact, v Version) string {
	return document(a, v, true)
}

func document(a Artifact, v Version, quoteLinks bool) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# %s\n\n", a.Title)

	var (
		doubtful []answer.Claim
		links    int
	)

	for _, sec := range v.Sections {
		if sec.Heading != "" && a.Kind == KindReport {
			fmt.Fprintf(&b, "## %s\n\n", sec.Heading)
		}

		var defs []string

		switch sec.State {
		case StateDone:
			text := strings.TrimSpace(sec.Text)
			if quoteLinks {
				text, defs = linkQuotes(text, sec.Claims, v.Sources, &links)
			}

			b.WriteString(text)
			b.WriteString("\n\n")
		case StateThin:
			fmt.Fprintf(&b, "> Not written: %s It was to cover: %s\n\n", sec.Note, sec.Focus)
		default:
			fmt.Fprintf(&b, "> Not written: %s\n\n", sec.Note)
		}

		if len(sec.Conflicts) > 0 {
			lines := make([]string, len(sec.Conflicts))
			for i, c := range sec.Conflicts {
				lines[i] = fmt.Sprintf("> Sources disagree on %s: [%d] %q, but [%d] %q",
					oneLine(c.About), c.A, oneLine(c.QuoteA), c.B, oneLine(c.QuoteB))
			}

			b.WriteString(strings.Join(lines, "\n>\n") + "\n\n")
		}

		if len(defs) > 0 {
			b.WriteString(strings.Join(defs, "\n") + "\n\n")
		}

		for _, c := range sec.Claims {
			if c.Verdict == answer.Unsupported || c.Verdict == answer.Partly {
				doubtful = append(doubtful, c)
			}
		}
	}

	if len(v.Sources) > 0 {
		b.WriteString("## Sources\n\n")

		for _, src := range v.Sources {
			title := src.Title
			if title == "" {
				title = src.URL
			}

			fmt.Fprintf(&b, "%d. [%s](<%s>)", src.N, escapeLinkText(title), src.URL)

			if src.Published != nil {
				b.WriteString(", published " + src.Published.Format(time.DateOnly))
			}

			b.WriteString("\n")
		}

		b.WriteString("\n")
	}

	if len(doubtful) > 0 {
		b.WriteString("## Not borne out by the cited sources\n\n")

		for _, c := range doubtful {
			fmt.Fprintf(&b, "- %s (%s)\n", c.Text, c.Verdict)
		}

		b.WriteString("\n")
	}

	return strings.TrimRight(b.String(), "\n") + "\n"
}

// linkQuotes puts after each claim with a quote the check found a link to
// each page the claim cites, as "[2↗]": the quote is on one of them, and
// which one the version does not keep. Numbered across the document from
// *links, it returns the links' definitions. Claims that are not the ones the
// text holds get no links, as they get no marks on the page.
func linkQuotes(text string, claims []answer.Claim, sources []Source, links *int) (string, []string) {
	parts, found := answer.Split(text, len(sources))
	if len(claims) == 0 || len(claims) != len(found) {
		return text, nil
	}

	urls := make(map[int]string, len(sources))
	for _, src := range sources {
		urls[src.N] = src.URL
	}

	var (
		b    strings.Builder
		defs []string
	)

	for _, p := range parts {
		var marks []string

		if p.Claim >= 0 {
			c := claims[p.Claim]

			for i, n := range c.Cites {
				url, ok := urls[n]
				if c.Quote == "" || (c.Verdict != answer.Supported && c.Verdict != answer.Partly) ||
					!ok || uploads.Is(url) || slices.Contains(c.Cites[:i], n) {
					continue
				}

				href := TextFragment(url, c.Quote)
				if href == "" {
					continue
				}

				*links++
				marks = append(marks, fmt.Sprintf("[%d↗][q%d]", n, *links))
				defs = append(defs, fmt.Sprintf("[q%d]: <%s>", *links, href))
			}
		}

		if len(marks) == 0 {
			b.WriteString(p.Text)
			continue
		}

		at := markdown.MarkAt(p.Text)
		b.WriteString(p.Text[:at] + " " + strings.Join(marks, " ") + p.Text[at:])
	}

	return b.String(), defs
}

var linkTextEscaper = strings.NewReplacer(`[`, `\[`, `]`, `\]`)

func escapeLinkText(s string) string {
	return linkTextEscaper.Replace(oneLine(s))
}
