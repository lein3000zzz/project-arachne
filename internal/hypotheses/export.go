package hypotheses

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/artifacts"
	"web-crawler/internal/uploads"

	"golang.org/x/net/publicsuffix"
)

// ExportMarkdown renders a hypothesis and its evaluation dossier as Markdown
// with quote-anchored source links.
func ExportMarkdown(h Hypothesis) string {
	return RenderMarkdown(h)
}

func RenderMarkdown(h Hypothesis) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# Hypothesis: %s\n\n", oneLine(h.Statement))
	fmt.Fprintf(&b, "- **Status:** %s\n", h.Status)
	if h.EvaluatedAt != nil {
		fmt.Fprintf(&b, "- **Evaluated:** %s\n", h.EvaluatedAt.UTC().Format("2006-01-02 15:04 UTC"))
	} else {
		b.WriteString("- **Evaluated:** Not yet evaluated\n")
	}
	b.WriteByte('\n')

	if notes := strings.TrimSpace(h.Notes); notes != "" {
		b.WriteString("## Notes\n\n")
		b.WriteString(notes)
		b.WriteString("\n\n")
	}

	if h.Dossier == nil {
		b.WriteString("> Not yet evaluated against the lab's fact ledger.\n")
		return b.String()
	}

	d := h.Dossier
	if summary := strings.TrimSpace(d.Summary); summary != "" {
		b.WriteString("## Summary\n\n")
		b.WriteString(summary)
		b.WriteString("\n\n")
	}

	b.WriteString("## Evidence Health\n\n")
	fmt.Fprintf(&b, "- **Supporting independent texts:** %d%s\n", d.Health.SupportingTexts, crossLangSuffix(d.Health.CrossLanguageSupport))
	fmt.Fprintf(&b, "- **Challenging independent texts:** %d%s\n", d.Health.ChallengingTexts, crossLangSuffix(d.Health.CrossLanguageChallenge))
	fmt.Fprintf(&b, "- **Nuancing independent texts:** %d\n", d.Health.NuancingTexts)
	fmt.Fprintf(&b, "- **Facts checked:** %d\n", d.Health.FactsChecked)
	if d.Health.EarliestDate != nil && d.Health.LatestDate != nil {
		early := d.Health.EarliestDate.UTC().Format(time.DateOnly)
		late := d.Health.LatestDate.UTC().Format(time.DateOnly)
		if early == late {
			fmt.Fprintf(&b, "- **Source dates:** %s\n", early)
		} else {
			fmt.Fprintf(&b, "- **Source dates:** %s to %s\n", early, late)
		}
	}
	if d.Model != "" {
		fmt.Fprintf(&b, "- **Model:** %s\n", oneLine(d.Model))
	}
	b.WriteByte('\n')

	writeEvidenceSection(&b, "Supporting Evidence", d.Supports)
	writeEvidenceSection(&b, "Challenging Evidence", d.Challenges)
	writeEvidenceSection(&b, "Nuances & Context", d.Nuances)

	if len(d.Gaps) > 0 {
		b.WriteString("## Next Gaps\n\n")
		for _, gap := range d.Gaps {
			fmt.Fprintf(&b, "- %s\n", oneLine(gap))
		}
		b.WriteByte('\n')
	}

	return strings.TrimRight(b.String(), "\n") + "\n"
}

func writeEvidenceSection(b *strings.Builder, heading string, items []EvidenceItem) {
	if len(items) == 0 {
		return
	}

	fmt.Fprintf(b, "## %s\n\n", heading)

	for _, item := range items {
		fmt.Fprintf(b, "- **%s**", oneLine(item.Claim))
		if item.Reason != "" {
			fmt.Fprintf(b, " — %s", oneLine(item.Reason))
		}
		b.WriteByte('\n')

		if quote := oneLine(item.Quote); quote != "" {
			fmt.Fprintf(b, "  > %q\n", quote)
		}

		if src := formatSource(item); src != "" {
			fmt.Fprintf(b, "  - Source: %s\n", src)
		}
	}

	b.WriteByte('\n')
}

func formatSource(item EvidenceItem) string {
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = item.URL
	}

	href := item.URL
	if href != "" && item.Quote != "" && !uploads.Is(href) {
		if frag := artifacts.TextFragment(href, item.Quote); frag != "" {
			href = frag
		}
	}

	var parts []string
	if href != "" {
		parts = append(parts, fmt.Sprintf("[%s](<%s>)", escapeLinkText(title), href))
	} else if title != "" {
		parts = append(parts, oneLine(title))
	}

	if item.Published != nil {
		parts = append(parts, item.Published.UTC().Format(time.DateOnly))
	}

	if item.Agree > 1 {
		parts = append(parts, fmt.Sprintf("%d independent texts", item.Agree))
	}

	if len(item.Languages) > 0 {
		parts = append(parts, strings.Join(item.Languages, ", "))
	}

	return strings.Join(parts, " · ")
}

func crossLangSuffix(ok bool) string {
	if !ok {
		return ""
	}

	return " (cross-language)"
}

var linkTextEscaper = strings.NewReplacer(`[`, `\[`, `]`, `\]`)

func escapeLinkText(s string) string {
	return linkTextEscaper.Replace(oneLine(s))
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type bibSource struct {
	key       string
	url       string
	title     string
	published *time.Time
}

// collectBibSources deduplicates evidence sources across supports, challenges,
// and nuances in deterministic order and assigns stable BibTeX cite keys.
func collectBibSources(d *Dossier) ([]bibSource, map[string]string) {
	if d == nil {
		return nil, nil
	}

	var (
		sources []bibSource
		byID    = map[string]int{}
		used    = map[string]bool{}
	)

	add := func(items []EvidenceItem) {
		for _, item := range items {
			dedup := item.URL
			if dedup == "" {
				dedup = oneLine(item.Title)
			}
			if dedup == "" {
				continue
			}

			if idx, ok := byID[dedup]; ok {
				if sources[idx].title == "" && strings.TrimSpace(item.Title) != "" {
					sources[idx].title = oneLine(item.Title)
				}
				if sources[idx].published == nil && item.Published != nil {
					t := item.Published.UTC()
					sources[idx].published = &t
				}
				continue
			}

			var pub *time.Time
			if item.Published != nil {
				t := item.Published.UTC()
				pub = &t
			}

			byID[dedup] = len(sources)
			sources = append(sources, bibSource{
				url:       item.URL,
				title:     oneLine(item.Title),
				published: pub,
			})
		}
	}

	add(d.Supports)
	add(d.Challenges)
	add(d.Nuances)

	keyFor := make(map[string]string, len(sources))
	for i := range sources {
		k := uniqueBibKey(bibCiteKey(sources[i]), used)
		sources[i].key = k

		dedup := sources[i].url
		if dedup == "" {
			dedup = sources[i].title
		}
		keyFor[dedup] = k
	}

	return sources, keyFor
}

// ExportBibTeX renders deduplicated @online BibTeX entries for all supporting,
// challenging, and nuancing sources in a hypothesis dossier.
func ExportBibTeX(h Hypothesis) string {
	sources, _ := collectBibSources(h.Dossier)
	if len(sources) == 0 {
		return ""
	}

	var b strings.Builder

	for i, src := range sources {
		if i > 0 {
			b.WriteByte('\n')
		}

		title := src.title
		upload := uploads.Is(src.url)

		switch {
		case title != "":
		case upload:
			title = "Uploaded file"
		default:
			title = src.url
		}

		fmt.Fprintf(&b, "@online{%s,\n", src.key)
		fmt.Fprintf(&b, "  title = {%s},\n", texEscaper.Replace(title))

		if upload {
			b.WriteString("  note = {uploaded file},\n")
		} else if src.url != "" {
			fmt.Fprintf(&b, "  url = {%s},\n", bibURLEscaper.Replace(src.url))
		}

		if src.published != nil {
			fmt.Fprintf(&b, "  year = {%s},\n", strconv.Itoa(src.published.Year()))
			fmt.Fprintf(&b, "  date = {%s},\n", src.published.Format(time.DateOnly))
		}

		b.WriteString("}\n")
	}

	return b.String()
}

// ExportLaTeX renders a hypothesis and its evaluation dossier as a LaTeX section
// with escaped text, status summary, and evidence subsections.
func ExportLaTeX(h Hypothesis) string {
	var b strings.Builder

	fmt.Fprintf(&b, "\\section{Hypothesis: %s}\n\n", escapeLaTeX(h.Statement))
	b.WriteString("\\begin{itemize}\n")
	fmt.Fprintf(&b, "  \\item \\textbf{Status:} %s\n", escapeLaTeX(h.Status))
	if h.EvaluatedAt != nil {
		fmt.Fprintf(&b, "  \\item \\textbf{Evaluated:} %s\n", h.EvaluatedAt.UTC().Format("2006-01-02 15:04 UTC"))
	} else {
		b.WriteString("  \\item \\textbf{Evaluated:} Not yet evaluated\n")
	}
	b.WriteString("\\end{itemize}\n\n")

	if notes := strings.TrimSpace(h.Notes); notes != "" {
		b.WriteString("\\subsection{Notes}\n\n")
		b.WriteString(escapeLaTeX(notes))
		b.WriteString("\n\n")
	}

	if h.Dossier == nil {
		b.WriteString("\\emph{Not yet evaluated against the lab's fact ledger.}\n")
		return b.String()
	}

	d := h.Dossier
	_, citeKeys := collectBibSources(d)

	if summary := strings.TrimSpace(d.Summary); summary != "" {
		b.WriteString("\\subsection{Summary}\n\n")
		b.WriteString(escapeLaTeX(summary))
		b.WriteString("\n\n")
	}

	b.WriteString("\\subsection{Evidence Health}\n\n")
	b.WriteString("\\begin{itemize}\n")
	fmt.Fprintf(&b, "  \\item \\textbf{Supporting independent texts:} %d%s\n", d.Health.SupportingTexts, crossLangSuffix(d.Health.CrossLanguageSupport))
	fmt.Fprintf(&b, "  \\item \\textbf{Challenging independent texts:} %d%s\n", d.Health.ChallengingTexts, crossLangSuffix(d.Health.CrossLanguageChallenge))
	fmt.Fprintf(&b, "  \\item \\textbf{Nuancing independent texts:} %d\n", d.Health.NuancingTexts)
	fmt.Fprintf(&b, "  \\item \\textbf{Facts checked:} %d\n", d.Health.FactsChecked)
	if d.Health.EarliestDate != nil && d.Health.LatestDate != nil {
		early := d.Health.EarliestDate.UTC().Format(time.DateOnly)
		late := d.Health.LatestDate.UTC().Format(time.DateOnly)
		if early == late {
			fmt.Fprintf(&b, "  \\item \\textbf{Source dates:} %s\n", early)
		} else {
			fmt.Fprintf(&b, "  \\item \\textbf{Source dates:} %s to %s\n", early, late)
		}
	}
	if d.Model != "" {
		fmt.Fprintf(&b, "  \\item \\textbf{Model:} %s\n", escapeLaTeX(d.Model))
	}
	b.WriteString("\\end{itemize}\n\n")

	writeLaTeXEvidenceSection(&b, "Supporting Evidence", d.Supports, citeKeys)
	writeLaTeXEvidenceSection(&b, "Challenging Evidence", d.Challenges, citeKeys)
	writeLaTeXEvidenceSection(&b, `Nuances \& Context`, d.Nuances, citeKeys)

	if len(d.Gaps) > 0 {
		b.WriteString("\\subsection{Next Gaps}\n\n")
		b.WriteString("\\begin{itemize}\n")
		for _, gap := range d.Gaps {
			fmt.Fprintf(&b, "  \\item %s\n", escapeLaTeX(gap))
		}
		b.WriteString("\\end{itemize}\n\n")
	}

	return strings.TrimRight(b.String(), "\n") + "\n"
}

func writeLaTeXEvidenceSection(b *strings.Builder, heading string, items []EvidenceItem, citeKeys map[string]string) {
	if len(items) == 0 {
		return
	}

	fmt.Fprintf(b, "\\subsection{%s}\n\n", heading)
	b.WriteString("\\begin{itemize}\n")

	for _, item := range items {
		fmt.Fprintf(b, "  \\item \\textbf{%s}", escapeLaTeX(item.Claim))
		if item.Reason != "" {
			fmt.Fprintf(b, " --- %s", escapeLaTeX(item.Reason))
		}
		b.WriteByte('\n')

		if quote := oneLine(item.Quote); quote != "" {
			b.WriteString("  \\begin{quote}\n")
			fmt.Fprintf(b, "  ``%s''\n", escapeLaTeX(quote))
			b.WriteString("  \\end{quote}\n")
		}

		if src := formatLaTeXSource(item, citeKeys); src != "" {
			fmt.Fprintf(b, "  Source: %s\n", src)
		}
	}

	b.WriteString("\\end{itemize}\n\n")
}

func formatLaTeXSource(item EvidenceItem, citeKeys map[string]string) string {
	title := oneLine(item.Title)
	if title == "" {
		title = item.URL
	}

	dedup := item.URL
	if dedup == "" {
		dedup = title
	}
	key := citeKeys[dedup]

	var parts []string

	switch {
	case item.URL != "" && !uploads.Is(item.URL):
		entry := fmt.Sprintf(`\href{%s}{%s}`, latexURLEscaper.Replace(item.URL), escapeLaTeX(title))
		if key != "" {
			entry += fmt.Sprintf(`~\cite{%s}`, key)
		}
		parts = append(parts, entry)
	case title != "":
		entry := escapeLaTeX(title)
		if key != "" {
			entry += fmt.Sprintf(`~\cite{%s}`, key)
		}
		parts = append(parts, entry)
	}

	if item.Published != nil {
		parts = append(parts, item.Published.UTC().Format(time.DateOnly))
	}

	if item.Agree > 1 {
		parts = append(parts, fmt.Sprintf("%d independent texts", item.Agree))
	}

	if len(item.Languages) > 0 {
		parts = append(parts, escapeLaTeX(strings.Join(item.Languages, ", ")))
	}

	return strings.Join(parts, " --- ")
}

var (
	texEscaper = strings.NewReplacer(
		`\`, `\textbackslash{}`,
		`{`, `\{`,
		`}`, `\}`,
		`$`, `\$`,
		`&`, `\&`,
		`%`, `\%`,
		`#`, `\#`,
		`_`, `\_`,
		`~`, `\textasciitilde{}`,
		`^`, `\textasciicircum{}`,
	)
	bibURLEscaper   = strings.NewReplacer(`{`, `%7B`, `}`, `%7D`, ` `, `%20`)
	latexURLEscaper = strings.NewReplacer(`{`, `%7B`, `}`, `%7D`, ` `, `%20`, `%`, `\%`, `#`, `\#`)
	bibKeySkips     = map[string]bool{"a": true, "an": true, "the": true, "on": true, "of": true}
)

func escapeLaTeX(s string) string {
	return texEscaper.Replace(oneLine(s))
}

func bibCiteKey(src bibSource) string {
	key := "upload"

	if !uploads.Is(src.url) {
		key = "source"

		if u, err := url.Parse(src.url); err == nil && u.Hostname() != "" {
			host := u.Hostname()
			if site, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
				host = site
			}

			name, _, _ := strings.Cut(host, ".")
			if name = bibKeyWord(name); name != "" {
				key = name
			}
		}
	}

	if src.published != nil {
		key += strconv.Itoa(src.published.Year())
	}

	for _, w := range strings.Fields(src.title) {
		if w = bibKeyWord(w); w != "" && !bibKeySkips[w] {
			return key + w
		}
	}

	return key
}

func bibKeyWord(s string) string {
	var b strings.Builder

	for _, r := range strings.ToLower(s) {
		if 'a' <= r && r <= 'z' || '0' <= r && r <= '9' {
			b.WriteRune(r)
		}
	}

	return b.String()
}

func uniqueBibKey(key string, used map[string]bool) string {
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
