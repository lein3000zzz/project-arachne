// Package bundle builds deterministic, self-contained ZIP audit archives for a lab.
package bundle

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"web-crawler/internal/facts"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"
	"web-crawler/internal/matrices"
	"web-crawler/internal/research"
	"web-crawler/internal/uploads"
)

var zipEpoch = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

type ManifestEntry struct {
	URL         string     `json:"url"`
	Title       string     `json:"title,omitempty"`
	Kind        string     `json:"kind,omitempty"`
	Year        int        `json:"year,omitempty"`
	DOI         string     `json:"doi,omitempty"`
	OpenAlexID  string     `json:"openalex_id,omitempty"`
	Verdict     string     `json:"verdict,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	Read        string     `json:"read,omitempty"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	FetchedAt   *time.Time `json:"fetched_at,omitempty"`
	ContentHash string     `json:"content_hash,omitempty"`
	Revision    string     `json:"revision,omitempty"`
	SourceID    string     `json:"source_id,omitempty"`
	WorkID      string     `json:"work_id,omitempty"`
}

type Input struct {
	Lab           labs.Lab
	GeneratedAt   time.Time
	Protocol      labs.Protocol
	PRISMA        research.PRISMAFlow
	Works         []research.Work
	Sources       []labs.Source
	Pages         []labs.Page
	QualityPages  []labs.QualityPage
	Manifest      []ManifestEntry
	EvidenceGraph *facts.EvidenceGraph
	Hypotheses    []hypotheses.Hypothesis
	Matrices      []matrices.Matrix
}

type archiveEntry struct {
	name string
	data []byte
}

// Build creates a deterministic ZIP audit archive from input.
func Build(input Input) ([]byte, error) {
	generatedAt := input.GeneratedAt.UTC()
	if generatedAt.IsZero() {
		generatedAt = time.Now().UTC()
	}

	zipTime := generatedAt.Truncate(time.Second)
	if zipTime.Before(zipEpoch) {
		zipTime = zipEpoch
	}

	protocol := input.Protocol
	if protocol.IsEmpty() && !input.Lab.Protocol.IsEmpty() {
		protocol = input.Lab.Protocol
	}

	prisma := input.PRISMA
	if prisma.IdentifiedByChannel == nil {
		prisma = research.BuildPRISMA(input.Works, prisma.DigestedPages, prisma.DigestedClaims, prisma.ReviewRejects)
	}

	manifest := buildManifest(input)
	bib := renderBibTeX(manifest)

	var entries []archiveEntry

	addJSON := func(name string, v any) error {
		raw, err := marshalJSON(v)
		if err != nil {
			return fmt.Errorf("bundle %s: %w", name, err)
		}

		entries = append(entries, archiveEntry{name: name, data: raw})
		return nil
	}

	if err := addJSON("protocol.json", protocol); err != nil {
		return nil, err
	}

	if err := addJSON("prisma.json", prisma); err != nil {
		return nil, err
	}

	if err := addJSON("manifest.json", manifest); err != nil {
		return nil, err
	}

	if input.EvidenceGraph != nil {
		if err := addJSON("evidence-graph.json", input.EvidenceGraph); err != nil {
			return nil, err
		}
	}

	if len(input.Hypotheses) > 0 {
		if err := addJSON("hypotheses.json", input.Hypotheses); err != nil {
			return nil, err
		}

		entries = append(entries, archiveEntry{
			name: "hypotheses.md",
			data: []byte(renderHypothesesMarkdown(input.Hypotheses)),
		})
	}

	if len(input.Matrices) > 0 {
		if err := addJSON("matrices.json", input.Matrices); err != nil {
			return nil, err
		}
	}

	entries = append(entries, archiveEntry{
		name: "bibliography.bib",
		data: []byte(bib),
	})

	fileNames := make([]string, 0, len(entries)+1)
	fileNames = append(fileNames, "README.md")
	for _, e := range entries {
		fileNames = append(fileNames, e.name)
	}
	slices.Sort(fileNames)

	readme := renderREADME(input, generatedAt, protocol, prisma, manifest, fileNames)
	entries = append(entries, archiveEntry{
		name: "README.md",
		data: []byte(readme),
	})

	slices.SortFunc(entries, func(a, b archiveEntry) int {
		return cmp.Compare(a.name, b.name)
	})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:     e.name,
			Method:   zip.Deflate,
			Modified: zipTime,
		}

		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return nil, fmt.Errorf("bundle create %s: %w", e.name, err)
		}

		if _, err := w.Write(e.data); err != nil {
			return nil, fmt.Errorf("bundle write %s: %w", e.name, err)
		}
	}

	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("bundle close: %w", err)
	}

	return buf.Bytes(), nil
}

// Slug produces a safe lowercase ASCII filename slug for a lab name.
func Slug(name string) string {
	const maxSlugLen = 48

	var (
		b       strings.Builder
		lastHyp bool
	)

	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case 'a' <= r && r <= 'z', '0' <= r && r <= '9':
			b.WriteRune(r)
			lastHyp = false
		default:
			if b.Len() > 0 && !lastHyp {
				b.WriteByte('-')
				lastHyp = true
			}
		}

		if b.Len() >= maxSlugLen {
			break
		}
	}

	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "lab"
	}

	return out
}

func marshalJSON(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(raw, '\n'), nil
}

func buildManifest(input Input) []ManifestEntry {
	if len(input.Manifest) > 0 {
		out := slices.Clone(input.Manifest)
		sortManifest(out)
		return out
	}

	byURL := map[string]*ManifestEntry{}
	var order []string

	get := func(u string) *ManifestEntry {
		u = strings.TrimSpace(u)
		if u == "" {
			return nil
		}

		e, ok := byURL[u]
		if !ok {
			e = &ManifestEntry{URL: u}
			byURL[u] = e
			order = append(order, u)
		}

		return e
	}

	for _, w := range input.Works {
		e := get(w.URL)
		if e == nil {
			continue
		}

		e.WorkID = w.ID
		if e.Title == "" {
			e.Title = w.Title
		}
		if e.Kind == "" {
			e.Kind = w.Kind
		}
		if e.Year == 0 {
			e.Year = w.Year
		}
		if e.DOI == "" {
			e.DOI = w.DOI
		}
		if e.OpenAlexID == "" {
			e.OpenAlexID = w.OpenAlexID
		}
		e.Verdict = w.Verdict
		if e.Reason == "" {
			e.Reason = w.Reason
		}
		if w.Read != "" {
			e.Read = w.Read
		}
		if e.SourceID == "" {
			e.SourceID = w.SourceID
		}
	}

	for _, src := range input.Sources {
		e := get(src.URL)
		if e == nil {
			continue
		}

		if e.SourceID == "" {
			e.SourceID = src.ID
		}
		if e.Kind == "" {
			e.Kind = src.Kind
		}
		if e.Title == "" && src.Filename != "" {
			e.Title = src.Filename
		}
		if e.Reason == "" {
			e.Reason = src.Reason
		}
	}

	for _, p := range input.Pages {
		e := get(p.URL)
		if e == nil {
			continue
		}

		if e.Title == "" && p.Title != "" {
			e.Title = p.Title
		}
		if p.FetchedAt != nil {
			t := p.FetchedAt.UTC()
			e.FetchedAt = &t
		}
		if e.Read == "" {
			switch {
			case p.Review != nil && p.Review.Decision == "index":
				e.Read = research.ReadIn
			case p.Review != nil && p.Review.Decision == "skip":
				e.Read = research.ReadSetAside
			case p.Status >= 200 && p.Status <= 299:
				e.Read = research.ReadIn
			case p.Status == 401 || p.Status == 403 || p.Status == 429 || p.Status == 451:
				e.Read = research.ReadBlocked
			case p.Status == 404 || p.Status == 410:
				e.Read = research.ReadGone
			case p.Status > 0:
				e.Read = research.ReadFailed
			}
		}
	}

	for _, qp := range input.QualityPages {
		e := get(qp.URL)
		if e == nil {
			continue
		}

		if e.Title == "" && qp.Title != "" {
			e.Title = qp.Title
		}
		if qp.Hash != "" {
			e.ContentHash = qp.Hash
			if e.Revision == "" {
				e.Revision = qp.Hash
			}
		}
		if e.Read == "" {
			switch qp.Decision {
			case "index":
				e.Read = research.ReadIn
			case "skip":
				e.Read = research.ReadSetAside
			}
		}
	}

	if input.EvidenceGraph != nil {
		for _, gs := range input.EvidenceGraph.Sources {
			e := get(gs.URL)
			if e == nil {
				continue
			}

			if e.Title == "" && gs.Title != "" {
				e.Title = gs.Title
			}
			if gs.Published != nil && e.PublishedAt == nil {
				t := gs.Published.UTC()
				e.PublishedAt = &t
				if e.Year == 0 {
					e.Year = t.Year()
				}
			}
		}
	}

	out := make([]ManifestEntry, 0, len(order))
	for _, u := range order {
		out = append(out, *byURL[u])
	}

	sortManifest(out)

	return out
}

func sortManifest(entries []ManifestEntry) {
	slices.SortFunc(entries, func(a, b ManifestEntry) int {
		return cmp.Or(cmp.Compare(a.URL, b.URL), cmp.Compare(a.WorkID, b.WorkID), cmp.Compare(a.SourceID, b.SourceID))
	})
}

func isIncludedForBibliography(e ManifestEntry) bool {
	if e.URL == "" && e.Title == "" {
		return false
	}

	if e.Verdict == research.VerdictDrop {
		return false
	}

	switch e.Read {
	case research.ReadIn:
		return true
	case research.ReadBlocked, research.ReadEmpty, research.ReadFailed, research.ReadGone, research.ReadSetAside, research.ReadCopy, research.ReadReading:
		return false
	default:
		// Manual sources added directly without a research run.
		return e.Verdict == "" && e.SourceID != ""
	}
}

func renderREADME(input Input, generatedAt time.Time, protocol labs.Protocol, prisma research.PRISMAFlow, manifest []ManifestEntry, files []string) string {
	var b strings.Builder

	title := oneLine(input.Lab.Name)
	if title == "" {
		title = "Untitled Lab"
	}

	fmt.Fprintf(&b, "# Audit Bundle: %s\n\n", title)
	if input.Lab.ID != "" {
		fmt.Fprintf(&b, "- **Lab ID:** `%s`\n", input.Lab.ID)
	}
	if topic := oneLine(input.Lab.Topic); topic != "" {
		fmt.Fprintf(&b, "- **Topic:** %s\n", topic)
	}
	fmt.Fprintf(&b, "- **Generated:** %s\n\n", generatedAt.UTC().Format(time.RFC3339))

	b.WriteString("## Research Protocol\n\n")
	if protocol.IsEmpty() {
		b.WriteString("No structured research protocol configured.\n\n")
	} else {
		if q := strings.TrimSpace(protocol.ResearchQuestion); q != "" {
			fmt.Fprintf(&b, "- **Research question:** %s\n", oneLine(q))
		}
		switch {
		case protocol.MinYear > 0 && protocol.MaxYear > 0:
			fmt.Fprintf(&b, "- **Year range:** %d–%d\n", protocol.MinYear, protocol.MaxYear)
		case protocol.MinYear > 0:
			fmt.Fprintf(&b, "- **Year range:** >= %d\n", protocol.MinYear)
		case protocol.MaxYear > 0:
			fmt.Fprintf(&b, "- **Year range:** <= %d\n", protocol.MaxYear)
		}
		if len(protocol.Languages) > 0 {
			fmt.Fprintf(&b, "- **Languages:** %s\n", strings.Join(protocol.Languages, ", "))
		}
		if len(protocol.SourceTypes) > 0 {
			fmt.Fprintf(&b, "- **Source types:** %s\n", strings.Join(protocol.SourceTypes, ", "))
		}
		if len(protocol.InclusionCriteria) > 0 {
			b.WriteString("- **Inclusion criteria:**\n")
			for _, c := range protocol.InclusionCriteria {
				fmt.Fprintf(&b, "  - %s\n", oneLine(c))
			}
		}
		if len(protocol.ExclusionCriteria) > 0 {
			b.WriteString("- **Exclusion criteria:**\n")
			for _, c := range protocol.ExclusionCriteria {
				fmt.Fprintf(&b, "  - %s\n", oneLine(c))
			}
		}
		if notes := strings.TrimSpace(protocol.Notes); notes != "" {
			fmt.Fprintf(&b, "- **Notes:** %s\n", oneLine(notes))
		}
		b.WriteByte('\n')
	}

	b.WriteString("## PRISMA Screening Funnel\n\n")
	b.WriteString("| Stage | Count |\n")
	b.WriteString("| --- | ---: |\n")
	fmt.Fprintf(&b, "| Identified (total finds) | %d |\n", prisma.IdentifiedTotal)
	for _, ch := range []string{research.ChannelSearch, research.ChannelReference, research.ChannelCiting, research.ChannelSeed} {
		fmt.Fprintf(&b, "| — via %s | %d |\n", ch, prisma.IdentifiedByChannel[ch])
	}
	fmt.Fprintf(&b, "| Duplicates removed | %d |\n", prisma.DuplicatesRemoved)
	fmt.Fprintf(&b, "| Unique works | %d |\n", prisma.UniqueWorks)
	fmt.Fprintf(&b, "| Pending screening | %d |\n", prisma.PendingScreening)
	fmt.Fprintf(&b, "| Screened | %d |\n", prisma.Screened)
	fmt.Fprintf(&b, "| — Kept | %d |\n", prisma.Kept)
	fmt.Fprintf(&b, "| — Maybe | %d |\n", prisma.Maybe)
	fmt.Fprintf(&b, "| — Excluded at screening | %d |\n", prisma.ExcludedScreening)
	fmt.Fprintf(&b, "| Sought for retrieval | %d |\n", prisma.SoughtForRetrieval)
	fmt.Fprintf(&b, "| Not retrieved | %d |\n", prisma.NotRetrieved)
	if prisma.CopiesRemoved > 0 {
		fmt.Fprintf(&b, "| Copies removed after fetch | %d |\n", prisma.CopiesRemoved)
	}
	fmt.Fprintf(&b, "| Included (indexed) | %d |\n", prisma.Included)
	fmt.Fprintf(&b, "| Digested pages (Fact Ledger) | %d |\n", prisma.DigestedPages)
	fmt.Fprintf(&b, "| Active claims (Fact Ledger) | %d |\n\n", prisma.DigestedClaims)

	if len(prisma.ExcludedReasons) > 0 {
		b.WriteString("### Top Screening Exclusion Reasons\n\n")
		for _, rc := range prisma.ExcludedReasons {
			fmt.Fprintf(&b, "- %s (%d)\n", oneLine(rc.Reason), rc.Count)
		}
		b.WriteByte('\n')
	}

	if len(prisma.StageNotes) > 0 {
		b.WriteString("### Stage Notes\n\n")
		for _, note := range prisma.StageNotes {
			fmt.Fprintf(&b, "- %s\n", oneLine(note))
		}
		b.WriteByte('\n')
	}

	includedCount := 0
	for _, m := range manifest {
		if isIncludedForBibliography(m) {
			includedCount++
		}
	}

	b.WriteString("## Corpus & Artifacts\n\n")
	fmt.Fprintf(&b, "- **Manifest entries:** %d (%d included in bibliography)\n", len(manifest), includedCount)
	fmt.Fprintf(&b, "- **Lab sources:** %d\n", max(input.Lab.Sources, len(input.Sources)))
	fmt.Fprintf(&b, "- **Lab pages:** %d\n", max(input.Lab.Pages, len(input.Pages)))
	if input.EvidenceGraph != nil {
		st := input.EvidenceGraph.Stats
		fmt.Fprintf(&b, "- **Evidence graph:** %d claims, %d sources, %d support edges, %d contradict edges, %d zombie claims\n",
			st.Claims, st.Sources, st.SupportEdges, st.ContradictEdges, st.ZombieClaims)
	}
	fmt.Fprintf(&b, "- **Hypotheses:** %d\n", len(input.Hypotheses))
	fmt.Fprintf(&b, "- **Evidence matrices:** %d\n\n", len(input.Matrices))

	b.WriteString("## Bundle Contents\n\n")
	for _, name := range files {
		fmt.Fprintf(&b, "- `%s`\n", name)
	}

	return b.String()
}

func renderHypothesesMarkdown(list []hypotheses.Hypothesis) string {
	parts := make([]string, 0, len(list))
	for _, h := range list {
		parts = append(parts, strings.TrimSpace(hypotheses.RenderMarkdown(h)))
	}

	return strings.Join(parts, "\n\n---\n\n") + "\n"
}

func renderBibTeX(manifest []ManifestEntry) string {
	var (
		b    strings.Builder
		seen = map[string]bool{}
		used = map[string]bool{}
		n    int
	)

	for _, e := range manifest {
		if !isIncludedForBibliography(e) {
			continue
		}

		dedup := e.URL
		if dedup == "" {
			dedup = oneLine(e.Title)
		}
		if dedup == "" || seen[dedup] {
			continue
		}
		seen[dedup] = true

		if n > 0 {
			b.WriteByte('\n')
		}
		n++

		key := uniqueBibKey(bibCiteKey(e), used)
		title := oneLine(e.Title)
		isUpload := uploads.Is(e.URL)

		switch {
		case title != "":
		case isUpload:
			title = "Uploaded file"
		default:
			title = e.URL
		}

		fmt.Fprintf(&b, "@online{%s,\n", key)
		fmt.Fprintf(&b, "  title = {%s},\n", texEscaper.Replace(title))

		if isUpload {
			b.WriteString("  note = {uploaded file},\n")
		} else if e.URL != "" {
			fmt.Fprintf(&b, "  url = {%s},\n", bibURLEscaper.Replace(e.URL))
		}

		year := e.Year
		if year == 0 && e.PublishedAt != nil {
			year = e.PublishedAt.UTC().Year()
		}
		if year > 0 {
			fmt.Fprintf(&b, "  year = {%d},\n", year)
		}
		if e.PublishedAt != nil {
			fmt.Fprintf(&b, "  date = {%s},\n", e.PublishedAt.UTC().Format(time.DateOnly))
		}
		if e.DOI != "" {
			fmt.Fprintf(&b, "  doi = {%s},\n", bibURLEscaper.Replace(e.DOI))
		}

		b.WriteString("}\n")
	}

	if n == 0 {
		return "% No included sources in this audit bundle.\n"
	}

	return b.String()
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
	bibURLEscaper = strings.NewReplacer(`{`, `%7B`, `}`, `%7D`, ` `, `%20`)
	bibKeySkips   = map[string]bool{"a": true, "an": true, "the": true, "on": true, "of": true, "in": true, "for": true}
)

func bibCiteKey(e ManifestEntry) string {
	key := "upload"

	if !uploads.Is(e.URL) {
		key = "source"

		if u, err := url.Parse(e.URL); err == nil && u.Hostname() != "" {
			host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
			labels := strings.Split(host, ".")
			pick := labels[0]
			if len(labels) >= 2 {
				pick = labels[len(labels)-2]
			}
			if name := bibKeyWord(pick); name != "" {
				key = name
			}
		}
	}

	year := e.Year
	if year == 0 && e.PublishedAt != nil {
		year = e.PublishedAt.UTC().Year()
	}
	if year > 0 {
		key += strconv.Itoa(year)
	}

	for _, w := range strings.Fields(e.Title) {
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

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
