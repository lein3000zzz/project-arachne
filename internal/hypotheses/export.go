package hypotheses

import (
	"fmt"
	"strings"
	"time"
	"web-crawler/internal/artifacts"
	"web-crawler/internal/uploads"
)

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
