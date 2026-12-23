package harness

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"web-crawler/internal/cite"
)

var (
	sourcesTitle = regexp.MustCompile(`(?i)^\s{0,3}(?:>\s*)?(#{1,6}\s*)?(\*\*|__)?\s*(?:\d{1,2}(?:\.\d+)*[.)]?\s+)?(?:` +
		`(?:cited |used )?(?:sources|references|citations|bibliography|works cited|links)(?: (?:used|cited)| and (?:sources|references|links|further reading|citations))?` +
		`|(?:список )?(?:использованн\S+ )?(?:источник(?:и|ов)|литератур[аы]|ссылки)(?: и (?:источники|литература|ссылки))?` +
		`)\s*:?\s*(?:\*\*|__)?\s*:?\s*#*\s*$`)
	underline = regexp.MustCompile(`^\s{0,3}(?:=+|-{2,})\s*$`)
	heading   = regexp.MustCompile(`^\s{0,3}(#{1,6})\s`)

	// "1. …", "[1] …", a numbered row of a table, or a line that is an address
	// or ends in one.
	entryMark = regexp.MustCompile(`^\s*(?:>\s*)?(?:\d{1,3}[.)]\s|(?:[-*+]\s+)?\[\^?\d{1,3}\]:?|\|\s*\[?\d{1,3}\]?\s*\|)`)
	address   = regexp.MustCompile(`^\s*(?:>\s*)?(?:[-*+]\s+)?(?:<|\[[^\]]*\]\(<?)?https?://|https?://\S+\s*$|^\s*\|.*https?://`)
	tableRow  = regexp.MustCompile(`^\s*(?:>\s*)?\|`)

	numbered = regexp.MustCompile(`^(\s*(?:>\s*)?(?:\|\s*)?)(\d{1,3})([.)]\s|\s*\|)`)
)

// isEntry says whether a line under a title names a source. One that cites
// [n] itself is a statement: "- Rivers supply 60% [2]".
func isEntry(line string) bool {
	mark := entryMark.FindString(line)
	return (mark != "" || address.MatchString(line)) && len(cite.In(line[len(mark):])) == 0
}

// stripSourceLists takes the lists of sources a caller wrote out of body,
// leaving any prose that stands under the same title.
func stripSourceLists(body string) string {
	var out strings.Builder

	segments := cite.Segments(body)
	for s, seg := range segments {
		if seg.Code {
			out.WriteString(seg.Text)
			continue
		}

		lines := strings.SplitAfter(seg.Text, "\n")
		for i := 0; i < len(lines); i++ {
			from, level := sourcesSection(lines, i)
			if from == 0 {
				out.WriteString(lines[i])
				continue
			}

			end := from
			for end < len(lines) && headingLevel(lines[end]) > level {
				end++
			}

			section := lines[from:end]
			first := slices.IndexFunc(section, notBlank)
			rest, listed := withoutEntries(section)

			// Unmarked, "Sources" is a title only right above a list: it may as
			// well be a line of prose.
			marked := level < bareTitle
			empty := first < 0 && (end < len(lines) || s == len(segments)-1)
			if empty && marked || listed && (marked || isEntry(section[first])) {
				out.WriteString(rest)
				i = end - 1
				continue
			}
			out.WriteString(lines[i])
		}
	}

	return strings.TrimSpace(out.String())
}

func notBlank(line string) bool { return strings.TrimSpace(line) != "" }

// Below the six levels of headings: titles in bold, titles unmarked, text.
const (
	boldTitle = 7 + iota
	bareTitle
	plainText
)

func headingLevel(line string) int {
	if m := heading.FindStringSubmatch(line); m != nil {
		return len(m[1])
	}
	return plainText
}

// sourcesSection says where the section titled by line i begins, 0 when the
// line is no title of sources, and at what level it stands.
func sourcesSection(lines []string, i int) (from, level int) {
	m := sourcesTitle.FindStringSubmatch(strings.TrimRight(lines[i], "\r\n"))
	switch {
	case m == nil:
		return 0, 0
	case i+1 < len(lines) && underline.MatchString(strings.TrimRight(lines[i+1], "\r\n")):
		return i + 2, 2
	case m[1] != "":
		return i + 1, len(strings.TrimSpace(m[1]))
	case m[2] != "":
		return i + 1, boldTitle
	default:
		return i + 1, bareTitle
	}
}

// withoutEntries drops the entries of a source list with what continues them -
// the lines up to a blank one, and indented paragraphs - and the headings that
// group them. The first prose after the list ends it: the rest is the author's.
// When any of what would go cites [n], it is no list of sources but text.
func withoutEntries(lines []string) (rest string, listed bool) {
	var b strings.Builder

	inEntry := false
	for i, line := range lines {
		indented := strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t")
		switch {
		case isEntry(line):
			inEntry, listed = true, true
		case !notBlank(line):
			inEntry = false
			b.WriteString(line)
		case inEntry, listed && indented:
			if len(cite.In(line)) > 0 {
				return "", false
			}
		case groupsEntries(lines, i):
		case listed:
			b.WriteString(strings.Join(lines[i:], ""))
			return b.String(), true
		default:
			b.WriteString(line)
		}
	}

	return b.String(), listed
}

// groupsEntries says whether line i only heads entries: a subheading over them,
// or the top of their table.
func groupsEntries(lines []string, i int) bool {
	rest := lines[i+1:]
	if tableRow.MatchString(lines[i]) {
		rows := slices.IndexFunc(rest, func(l string) bool { return !tableRow.MatchString(l) })
		if rows < 0 {
			rows = len(rest)
		}
		return slices.ContainsFunc(rest[:rows], isEntry)
	}
	next := slices.IndexFunc(rest, notBlank)
	return heading.MatchString(lines[i]) && next >= 0 && isEntry(rest[next])
}

// renumberLists gives the entries of a list that still counts the sources as
// they were handed in - under whatever title - the numbers citations now have.
// An entry that thereby repeats another word for word goes.
func renumberLists(body string, urls []string, indexMap map[int]int) string {
	var out strings.Builder

	for _, seg := range cite.Segments(body) {
		if seg.Code {
			out.WriteString(seg.Text)
			continue
		}

		listed := map[string]bool{}
		for line := range strings.Lines(seg.Text) {
			m := numbered.FindStringSubmatch(line)
			n := 0
			if m != nil {
				n, _ = strconv.Atoi(m[2])
			}
			if n < 1 || n > len(urls) || urls[n-1] == "" || !strings.Contains(line, urls[n-1]) {
				if notBlank(line) {
					clear(listed)
				}
				out.WriteString(line)
				continue
			}

			entry := m[1] + strconv.Itoa(indexMap[n]) + m[3] + line[len(m[0]):]
			if key := strings.TrimSpace(entry); !listed[key] {
				listed[key] = true
				out.WriteString(entry)
			}
		}
	}

	return out.String()
}
