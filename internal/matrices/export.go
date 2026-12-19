package matrices

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"strings"
	"time"
	"web-crawler/internal/artifacts"
	"web-crawler/internal/uploads"
)

func ExportMarkdown(m Matrix) string {
	var b strings.Builder

	title := oneLine(m.Title)
	if title == "" {
		title = "Evidence Matrix"
	}

	fmt.Fprintf(&b, "# %s\n\n", title)

	if prompt := oneLine(m.Prompt); prompt != "" {
		fmt.Fprintf(&b, "> %s\n\n", prompt)
	}

	b.WriteString("| Source |")
	for _, col := range m.Columns {
		fmt.Fprintf(&b, " %s |", escapeMDCell(col.Name))
	}

	b.WriteString("\n| --- |")
	for range m.Columns {
		b.WriteString(" --- |")
	}

	b.WriteString("\n")

	type quoteNote struct {
		n      int
		source string
		column string
		quote  string
		href   string
	}

	var notes []quoteNote

	for _, row := range m.Rows {
		srcTitle := oneLine(row.Title)
		if srcTitle == "" {
			srcTitle = row.URL
		}

		srcCell := fmt.Sprintf("[%s](<%s>)", escapeMDLinkText(srcTitle), row.URL)
		if row.Published != nil {
			srcCell += " (" + row.Published.Format(time.DateOnly) + ")"
		}

		fmt.Fprintf(&b, "| %s |", srcCell)

		for _, col := range m.Columns {
			cell, ok := row.Cells[col.Key]
			if !ok || cell.Status != CellFound {
				b.WriteString(" — |")
				continue
			}

			text := escapeMDCell(cell.Value)
			if cell.Conflict {
				text += " ⚠"
			}

			if q := oneLine(cell.Quote); q != "" {
				n := len(notes) + 1
				href := ""
				if !uploads.Is(row.URL) {
					href = artifacts.TextFragment(row.URL, q)
				}

				notes = append(notes, quoteNote{
					n:      n,
					source: srcTitle,
					column: col.Name,
					quote:  q,
					href:   href,
				})

				if href != "" {
					text += fmt.Sprintf(" [↗][q%d]", n)
				} else {
					text += fmt.Sprintf(" [q%d]", n)
				}
			}

			fmt.Fprintf(&b, " %s |", text)
		}

		b.WriteString("\n")
	}

	if len(notes) > 0 {
		b.WriteString("\n## Quotes\n\n")

		var defs []string

		for _, note := range notes {
			if note.href != "" {
				fmt.Fprintf(&b, "- [q%d] **%s — %s**: \"%s\" ([source](<%s>))\n",
					note.n, escapeMDLinkText(note.source), escapeMDLinkText(note.column), note.quote, note.href)
				defs = append(defs, fmt.Sprintf("[q%d]: <%s>", note.n, note.href))
			} else {
				fmt.Fprintf(&b, "- [q%d] **%s — %s**: \"%s\"\n",
					note.n, escapeMDLinkText(note.source), escapeMDLinkText(note.column), note.quote)
			}
		}

		if len(defs) > 0 {
			b.WriteString("\n" + strings.Join(defs, "\n") + "\n")
		}
	}

	return strings.TrimRight(b.String(), "\n") + "\n"
}

func ExportCSV(m Matrix) string {
	var buf bytes.Buffer

	w := csv.NewWriter(&buf)

	header := make([]string, 0, 3+len(m.Columns)*2)
	header = append(header, "Source", "URL", "Date")

	for _, col := range m.Columns {
		header = append(header, col.Name, col.Name+" (Quote)")
	}

	_ = w.Write(header)

	for _, row := range m.Rows {
		srcTitle := oneLine(row.Title)
		if srcTitle == "" {
			srcTitle = row.URL
		}

		date := ""
		if row.Published != nil {
			date = row.Published.Format(time.DateOnly)
		}

		record := make([]string, 0, 3+len(m.Columns)*2)
		record = append(record, srcTitle, row.URL, date)

		for _, col := range m.Columns {
			cell, ok := row.Cells[col.Key]
			if !ok || cell.Status != CellFound {
				record = append(record, CellNotStated, "")
				continue
			}

			record = append(record, cell.Value, cell.Quote)
		}

		_ = w.Write(record)
	}

	w.Flush()

	return buf.String()
}

func ExportLaTeX(m Matrix) string {
	var b strings.Builder

	if title := oneLine(m.Title); title != "" {
		fmt.Fprintf(&b, "%% %s\n", title)
	}

	colSpec := strings.Repeat("l", len(m.Columns)+1)
	fmt.Fprintf(&b, "\\begin{tabular}{%s}\n\\hline\n", colSpec)

	headers := make([]string, 0, len(m.Columns)+1)
	headers = append(headers, `\textbf{Source}`)

	for _, col := range m.Columns {
		headers = append(headers, `\textbf{`+escapeLaTeX(col.Name)+`}`)
	}

	b.WriteString(strings.Join(headers, " & ") + " \\\\\n\\hline\n")

	for _, row := range m.Rows {
		srcTitle := oneLine(row.Title)
		if srcTitle == "" {
			srcTitle = row.URL
		}

		if row.Published != nil {
			srcTitle += " (" + row.Published.Format(time.DateOnly) + ")"
		}

		cells := make([]string, 0, len(m.Columns)+1)
		cells = append(cells, escapeLaTeX(srcTitle))

		for _, col := range m.Columns {
			cell, ok := row.Cells[col.Key]
			if !ok || cell.Status != CellFound {
				cells = append(cells, "---")
				continue
			}

			val := escapeLaTeX(cell.Value)
			if cell.Conflict {
				val += `\textsuperscript{!}`
			}

			cells = append(cells, val)
		}

		b.WriteString(strings.Join(cells, " & ") + " \\\\\n")
	}

	b.WriteString("\\hline\n\\end{tabular}\n")

	return b.String()
}

var (
	mdCellEscaper = strings.NewReplacer(`|`, `\|`)
	mdLinkEscaper = strings.NewReplacer(`[`, `\[`, `]`, `\]`, `|`, `\|`)
	latexEscaper  = strings.NewReplacer(
		`\`, `\textbackslash{}`,
		`{`, `\{`,
		`}`, `\}`,
		`%`, `\%`,
		`&`, `\&`,
		`_`, `\_`,
		`#`, `\#`,
		`$`, `\$`,
		`^`, `\textasciicircum{}`,
		`~`, `\textasciitilde{}`,
	)
)

func escapeMDCell(s string) string {
	return mdCellEscaper.Replace(oneLine(s))
}

func escapeMDLinkText(s string) string {
	return mdLinkEscaper.Replace(oneLine(s))
}

func escapeLaTeX(s string) string {
	return latexEscaper.Replace(oneLine(s))
}
