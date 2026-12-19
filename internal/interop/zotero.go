// Package interop provides deterministic Obsidian Vault and Zotero (CSL-JSON
// and BibTeX) import/export interoperability using only the Go standard library.
package interop

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"web-crawler/internal/atlas"
)

const (
	FormatCSLJSON = "csljson"
	FormatBibTeX  = "bibtex"
)

var (
	ErrEmptyImport = errors.New("empty import payload")
	ErrMalformed   = errors.New("malformed zotero payload")
)

// ZoteroItem is the normalized bibliographic record used for CSL-JSON and BibTeX interop.
type ZoteroItem struct {
	ID             string   `json:"id"`
	Type           string   `json:"type"`
	Title          string   `json:"title"`
	URL            string   `json:"url,omitempty"`
	DOI            string   `json:"doi,omitempty"`
	Author         string   `json:"author,omitempty"`
	ContainerTitle string   `json:"container_title,omitempty"`
	Year           int      `json:"year,omitempty"`
	Abstract       string   `json:"abstract,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	CiteKey        string   `json:"citekey,omitempty"`
}

// ZoteroItemsFromAtlas converts surviving AtlasGraph sources into ZoteroItems,
// enriching each with metadata from snap and topic names as tags.
func ZoteroItemsFromAtlas(snap atlas.AtlasSnapshot, graph atlas.AtlasGraph) []ZoteroItem {
	topicNames := make(map[string]string, len(snap.Topics))
	for _, t := range snap.Topics {
		topicNames[strings.ToLower(strings.TrimSpace(t.ID))] = strings.TrimSpace(t.Name)
	}

	snapByURL := make(map[string]atlas.SourceRecord, len(snap.Sources))
	for _, s := range snap.Sources {
		u := strings.TrimSpace(s.URL)
		if u == "" {
			continue
		}
		existing, ok := snapByURL[u]
		if !ok {
			snapByURL[u] = s
			continue
		}
		if existing.Title == "" && s.Title != "" {
			existing.Title = s.Title
		}
		if existing.DOI == "" && s.DOI != "" {
			existing.DOI = s.DOI
		}
		if existing.Author == "" && s.Author != "" {
			existing.Author = s.Author
		}
		if existing.ContainerTitle == "" && s.ContainerTitle != "" {
			existing.ContainerTitle = s.ContainerTitle
		}
		if existing.Abstract == "" && s.Abstract != "" {
			existing.Abstract = s.Abstract
		}
		if existing.Year == 0 && s.Year > 0 {
			existing.Year = s.Year
		}
		snapByURL[u] = existing
	}

	items := make([]ZoteroItem, 0)
	for _, n := range graph.Nodes {
		if n.Kind != atlas.NodeSource {
			continue
		}
		meta := snapByURL[n.URL]
		itemType := "webpage"
		if strings.TrimSpace(n.DOI) != "" || strings.TrimSpace(meta.ContainerTitle) != "" {
			itemType = "article-journal"
		}
		title := strings.TrimSpace(n.Title)
		if title == "" {
			title = strings.TrimSpace(meta.Title)
		}
		if title == "" {
			title = n.URL
		}

		tags := make([]string, 0, len(n.TopicIDs))
		for _, tid := range n.TopicIDs {
			if name := topicNames[tid]; name != "" && !slices.Contains(tags, name) {
				tags = append(tags, name)
			}
		}
		slices.Sort(tags)

		items = append(items, ZoteroItem{
			ID:             n.ID,
			Type:           itemType,
			Title:          title,
			URL:            n.URL,
			DOI:            normalizeDOI(cmp.Or(n.DOI, meta.DOI)),
			Author:         strings.TrimSpace(meta.Author),
			ContainerTitle: strings.TrimSpace(meta.ContainerTitle),
			Year:           cmp.Or(n.Year, meta.Year),
			Abstract:       strings.TrimSpace(meta.Abstract),
			Tags:           tags,
		})
	}

	return AssignCiteKeys(items)
}

// AssignCiteKeys deduplicates items and assigns deterministic, BibTeX-safe citekeys.
func AssignCiteKeys(items []ZoteroItem) []ZoteroItem {
	deduped := deduplicateZoteroItems(items)
	used := make(map[string]bool, len(deduped))
	out := make([]ZoteroItem, len(deduped))

	for i, item := range deduped {
		base := sanitizeCiteKey(item.CiteKey)
		if base == "" {
			base = generateCiteKey(item)
		}
		key := uniqueCiteKey(base, used)
		item.CiteKey = key
		if strings.TrimSpace(item.ID) == "" {
			item.ID = key
		}
		out[i] = item
	}

	return out
}

type cslItem struct {
	ID             string      `json:"id"`
	Type           string      `json:"type"`
	Title          string      `json:"title,omitempty"`
	URL            string      `json:"URL,omitempty"`
	DOI            string      `json:"DOI,omitempty"`
	Author         []cslAuthor `json:"author,omitempty"`
	ContainerTitle string      `json:"container-title,omitempty"`
	Issued         *cslIssued  `json:"issued,omitempty"`
	Abstract       string      `json:"abstract,omitempty"`
	Keyword        string      `json:"keyword,omitempty"`
}

type cslAuthor struct {
	Family  string `json:"family,omitempty"`
	Given   string `json:"given,omitempty"`
	Literal string `json:"literal,omitempty"`
}

type cslIssued struct {
	DateParts [][]int `json:"date-parts,omitempty"`
}

// ExportCSLJSON encodes items as a valid CSL-JSON 1.0 array suitable for Zotero File -> Import.
func ExportCSLJSON(items []ZoteroItem) ([]byte, error) {
	keyed := AssignCiteKeys(items)
	out := make([]cslItem, 0, len(keyed))

	for _, item := range keyed {
		typ := normalizeCSLType(item.Type, item.DOI, item.ContainerTitle)
		id := item.CiteKey
		if id == "" {
			id = item.ID
		}

		c := cslItem{
			ID:             id,
			Type:           typ,
			Title:          collapseSpaces(item.Title),
			URL:            strings.TrimSpace(item.URL),
			DOI:            normalizeDOI(item.DOI),
			Author:         parseAuthorListToCSL(item.Author),
			ContainerTitle: collapseSpaces(item.ContainerTitle),
			Abstract:       collapseSpaces(item.Abstract),
			Keyword:        strings.Join(cleanTags(item.Tags), ", "),
		}
		if item.Year > 0 {
			c.Issued = &cslIssued{DateParts: [][]int{{item.Year}}}
		}

		out = append(out, c)
	}

	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// ExportBibTeX formats items as deduplicated BibTeX entries with safe keys and escaping.
func ExportBibTeX(items []ZoteroItem) string {
	keyed := AssignCiteKeys(items)
	if len(keyed) == 0 {
		return "% No references.\n"
	}

	var b strings.Builder
	for i, item := range keyed {
		if i > 0 {
			b.WriteByte('\n')
		}

		entryType := bibEntryTypeFor(item)
		title := collapseSpaces(item.Title)
		if title == "" {
			title = strings.TrimSpace(item.URL)
		}
		if title == "" {
			title = item.CiteKey
		}

		fmt.Fprintf(&b, "@%s{%s,\n", entryType, item.CiteKey)
		fmt.Fprintf(&b, "  title = {%s},\n", escapeBibTeXValue(title))

		if author := collapseSpaces(item.Author); author != "" {
			fmt.Fprintf(&b, "  author = {%s},\n", escapeBibTeXValue(author))
		}
		if container := collapseSpaces(item.ContainerTitle); container != "" {
			field := "journal"
			if entryType == "inproceedings" {
				field = "booktitle"
			} else if entryType == "book" {
				field = "publisher"
			}
			fmt.Fprintf(&b, "  %s = {%s},\n", field, escapeBibTeXValue(container))
		}
		if item.Year > 0 {
			fmt.Fprintf(&b, "  year = {%d},\n", item.Year)
		}
		if doi := normalizeDOI(item.DOI); doi != "" {
			fmt.Fprintf(&b, "  doi = {%s},\n", bibURLEscaper.Replace(doi))
		}
		if rawURL := strings.TrimSpace(item.URL); rawURL != "" {
			fmt.Fprintf(&b, "  url = {%s},\n", bibURLEscaper.Replace(rawURL))
		}
		if abs := collapseSpaces(item.Abstract); abs != "" {
			fmt.Fprintf(&b, "  abstract = {%s},\n", escapeBibTeXValue(abs))
		}
		if tags := cleanTags(item.Tags); len(tags) > 0 {
			fmt.Fprintf(&b, "  keywords = {%s},\n", escapeBibTeXValue(strings.Join(tags, ", ")))
		}
		b.WriteString("}\n")
	}

	return b.String()
}

// ParseZoteroAuto auto-detects CSL-JSON vs BibTeX and returns normalized items and the detected format.
func ParseZoteroAuto(data []byte) ([]ZoteroItem, string, error) {
	trimmed := bytes.TrimSpace(stripUTF8BOM(data))
	if len(trimmed) == 0 {
		return nil, "", ErrEmptyImport
	}

	switch trimmed[0] {
	case '[', '{':
		items, err := ParseCSLJSON(trimmed)
		return items, FormatCSLJSON, err
	default:
		if looksLikeBibTeX(trimmed) {
			items, err := ParseBibTeX(string(trimmed))
			return items, FormatBibTeX, err
		}
		return nil, "", fmt.Errorf("%w: unrecognized format (expected CSL-JSON or BibTeX)", ErrMalformed)
	}
}

// ParseCSLJSON parses Zotero CSL-JSON exports (both top-level array and {"items": [...]} wrapper).
func ParseCSLJSON(data []byte) ([]ZoteroItem, error) {
	trimmed := bytes.TrimSpace(stripUTF8BOM(data))
	if len(trimmed) == 0 {
		return nil, ErrEmptyImport
	}

	var rawItems []json.RawMessage
	switch trimmed[0] {
	case '[':
		if err := json.Unmarshal(trimmed, &rawItems); err != nil {
			return nil, fmt.Errorf("%w: invalid CSL-JSON array: %v", ErrMalformed, err)
		}
	case '{':
		var wrapper struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(trimmed, &wrapper); err != nil {
			return nil, fmt.Errorf("%w: invalid CSL-JSON object: %v", ErrMalformed, err)
		}
		if wrapper.Items == nil {
			return nil, fmt.Errorf("%w: CSL-JSON object must contain an \"items\" array", ErrMalformed)
		}
		rawItems = wrapper.Items
	default:
		return nil, fmt.Errorf("%w: expected JSON array or object", ErrMalformed)
	}

	out := make([]ZoteroItem, 0, len(rawItems))
	for i, raw := range rawItems {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("%w: item %d is not a JSON object: %v", ErrMalformed, i, err)
		}

		item := ZoteroItem{
			ID:             jsonStringField(obj, "id"),
			Type:           jsonStringField(obj, "type"),
			Title:          collapseSpaces(jsonStringField(obj, "title")),
			URL:            strings.TrimSpace(cmp.Or(jsonStringField(obj, "URL"), jsonStringField(obj, "url"))),
			DOI:            normalizeDOI(cmp.Or(jsonStringField(obj, "DOI"), jsonStringField(obj, "doi"))),
			ContainerTitle: collapseSpaces(cmp.Or(jsonStringField(obj, "container-title"), jsonStringField(obj, "container_title"))),
			Abstract:       collapseSpaces(jsonStringField(obj, "abstract")),
			CiteKey:        strings.TrimSpace(cmp.Or(jsonStringField(obj, "citation-key"), jsonStringField(obj, "citekey"))),
		}

		if item.Type == "" {
			item.Type = normalizeCSLType("", item.DOI, item.ContainerTitle)
		}

		if authorsRaw, ok := obj["author"]; ok {
			item.Author = parseCSLAuthors(authorsRaw)
		}

		if issuedRaw, ok := obj["issued"]; ok {
			item.Year = parseCSLYear(issuedRaw)
		}

		if kw := jsonStringField(obj, "keyword"); kw != "" {
			item.Tags = append(item.Tags, splitKeywords(kw)...)
		}
		if kwsRaw, ok := obj["keywords"]; ok {
			var list []string
			if json.Unmarshal(kwsRaw, &list) == nil {
				item.Tags = append(item.Tags, list...)
			} else if s := jsonStringField(obj, "keywords"); s != "" {
				item.Tags = append(item.Tags, splitKeywords(s)...)
			}
		}
		item.Tags = cleanTags(item.Tags)

		// Fall back to DOI URL when URL is empty.
		if item.URL == "" && item.DOI != "" {
			item.URL = "https://doi.org/" + item.DOI
		}
		if item.CiteKey == "" {
			item.CiteKey = sanitizeCiteKey(item.ID)
		}

		out = append(out, item)
	}

	return out, nil
}

// ParseBibTeX parses BibTeX entries using a stdlib-only lexer supporting nested
// braces, quoted strings, @string macros, DOI URLs, and arXiv eprint fallbacks.
func ParseBibTeX(raw string) ([]ZoteroItem, error) {
	src := string(stripUTF8BOM([]byte(raw)))
	p := &bibParser{
		src:    src,
		macros: defaultBibMacros(),
	}

	items, err := p.parseAll()
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("%w: no BibTeX entries found", ErrMalformed)
	}
	return items, nil
}

// ResolveItemURL returns a valid HTTP(S) URL for a ZoteroItem, applying DOI fallback when needed.
func ResolveItemURL(item ZoteroItem) string {
	candidates := []string{strings.TrimSpace(item.URL)}
	if doi := normalizeDOI(item.DOI); doi != "" {
		candidates = append(candidates, "https://doi.org/"+doi)
	}

	for _, raw := range candidates {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		scheme := strings.ToLower(u.Scheme)
		if (scheme == "http" || scheme == "https") && u.Host != "" {
			return u.String()
		}
	}

	return ""
}

type bibParser struct {
	src    string
	pos    int
	macros map[string]string
}

func defaultBibMacros() map[string]string {
	return map[string]string{
		"jan": "January", "feb": "February", "mar": "March", "apr": "April",
		"may": "May", "jun": "June", "jul": "July", "aug": "August",
		"sep": "September", "oct": "October", "nov": "November", "dec": "December",
	}
}

func (p *bibParser) parseAll() ([]ZoteroItem, error) {
	var items []ZoteroItem

	for p.pos < len(p.src) {
		at := strings.IndexByte(p.src[p.pos:], '@')
		if at < 0 {
			break
		}
		p.pos += at + 1
		p.skipWS()

		entryType := strings.ToLower(p.readIdent())
		if entryType == "" {
			continue
		}
		p.skipWS()
		if p.pos >= len(p.src) {
			return nil, fmt.Errorf("%w: unexpected end of BibTeX after @%s", ErrMalformed, entryType)
		}

		open := p.src[p.pos]
		var closeDelim byte
		switch open {
		case '{':
			closeDelim = '}'
		case '(':
			closeDelim = ')'
		default:
			continue
		}
		p.pos++

		switch entryType {
		case "comment", "preamble":
			if err := p.skipBalanced(open, closeDelim); err != nil {
				return nil, err
			}
			continue
		case "string":
			if err := p.parseStringMacro(closeDelim); err != nil {
				return nil, err
			}
			continue
		}

		item, err := p.parseEntry(entryType, closeDelim)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}

	return items, nil
}

func (p *bibParser) skipBalanced(open, closeDelim byte) error {
	depth := 1
	inQuote := false
	for p.pos < len(p.src) && depth > 0 {
		ch := p.src[p.pos]
		p.pos++
		if ch == '\\' && p.pos < len(p.src) {
			p.pos++
			continue
		}
		if ch == '"' && depth == 1 {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		if ch == open {
			depth++
		} else if ch == closeDelim {
			depth--
		}
	}
	if depth != 0 {
		return fmt.Errorf("%w: unclosed BibTeX block", ErrMalformed)
	}
	return nil
}

func (p *bibParser) parseStringMacro(closeDelim byte) error {
	p.skipWS()
	name := strings.ToLower(p.readIdent())
	p.skipWS()
	if p.pos >= len(p.src) || p.src[p.pos] != '=' {
		return fmt.Errorf("%w: expected '=' in @string", ErrMalformed)
	}
	p.pos++
	val, err := p.readValue(closeDelim)
	if err != nil {
		return err
	}
	p.skipWS()
	if p.pos >= len(p.src) || p.src[p.pos] != closeDelim {
		return fmt.Errorf("%w: unclosed @string entry", ErrMalformed)
	}
	p.pos++
	if name != "" {
		p.macros[name] = val
	}
	return nil
}

func (p *bibParser) parseEntry(entryType string, closeDelim byte) (ZoteroItem, error) {
	p.skipWS()
	startKey := p.pos
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == ',' || ch == closeDelim || ch == '\n' || ch == '\r' {
			break
		}
		p.pos++
	}
	citeKey := strings.TrimSpace(p.src[startKey:p.pos])
	if citeKey == "" {
		return ZoteroItem{}, fmt.Errorf("%w: missing citekey in @%s entry", ErrMalformed, entryType)
	}

	p.skipWS()
	if p.pos >= len(p.src) {
		return ZoteroItem{}, fmt.Errorf("%w: unclosed @%s{%s}", ErrMalformed, entryType, citeKey)
	}

	fields := make(map[string]string)

	if p.src[p.pos] == ',' {
		p.pos++
		for {
			p.skipWS()
			if p.pos >= len(p.src) {
				return ZoteroItem{}, fmt.Errorf("%w: unclosed @%s{%s}", ErrMalformed, entryType, citeKey)
			}
			if p.src[p.pos] == closeDelim {
				p.pos++
				break
			}
			if p.src[p.pos] == ',' {
				p.pos++
				continue
			}

			key := strings.ToLower(p.readFieldName())
			if key == "" {
				return ZoteroItem{}, fmt.Errorf("%w: expected field name in @%s{%s}", ErrMalformed, entryType, citeKey)
			}

			p.skipWS()
			if p.pos >= len(p.src) || p.src[p.pos] != '=' {
				return ZoteroItem{}, fmt.Errorf("%w: expected '=' after field %q in @%s{%s}", ErrMalformed, key, entryType, citeKey)
			}
			p.pos++

			val, err := p.readValue(closeDelim)
			if err != nil {
				return ZoteroItem{}, fmt.Errorf("%w: field %q in @%s{%s}: %v", ErrMalformed, key, entryType, citeKey, err)
			}
			fields[key] = val

			p.skipWS()
			if p.pos < len(p.src) && p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.pos < len(p.src) && p.src[p.pos] == closeDelim {
				p.pos++
				break
			}
			return ZoteroItem{}, fmt.Errorf("%w: expected ',' or %q after field %q in @%s{%s}", ErrMalformed, closeDelim, key, entryType, citeKey)
		}
	} else if p.src[p.pos] == closeDelim {
		p.pos++
	} else {
		return ZoteroItem{}, fmt.Errorf("%w: unexpected token in @%s{%s}", ErrMalformed, entryType, citeKey)
	}

	return buildItemFromBibFields(entryType, citeKey, fields), nil
}

func (p *bibParser) readValue(entryClose byte) (string, error) {
	var parts []string
	for {
		p.skipWS()
		if p.pos >= len(p.src) {
			return "", errors.New("unexpected EOF while reading field value")
		}

		var part string
		var err error
		switch p.src[p.pos] {
		case '{':
			part, err = p.readBraced()
		case '"':
			part, err = p.readQuoted()
		default:
			raw := p.readBare(entryClose)
			if raw == "" {
				return "", errors.New("empty field value")
			}
			if expanded, ok := p.macros[strings.ToLower(raw)]; ok {
				part = expanded
			} else {
				part = raw
			}
		}
		if err != nil {
			return "", err
		}
		parts = append(parts, part)

		p.skipWS()
		if p.pos < len(p.src) && p.src[p.pos] == '#' {
			p.pos++
			continue
		}
		break
	}

	return strings.Join(parts, ""), nil
}

func (p *bibParser) readBraced() (string, error) {
	if p.src[p.pos] != '{' {
		return "", errors.New("expected '{'")
	}
	p.pos++
	start := p.pos
	depth := 1

	for p.pos < len(p.src) && depth > 0 {
		ch := p.src[p.pos]
		if ch == '\\' && p.pos+1 < len(p.src) {
			p.pos += 2
			continue
		}
		if ch == '{' {
			depth++
		} else if ch == '}' {
			depth--
			if depth == 0 {
				val := p.src[start:p.pos]
				p.pos++
				return val, nil
			}
		}
		p.pos++
	}

	return "", errors.New("unclosed '{' in field value")
}

func (p *bibParser) readQuoted() (string, error) {
	if p.src[p.pos] != '"' {
		return "", errors.New("expected '\"'")
	}
	p.pos++
	start := p.pos
	braceDepth := 0

	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == '\\' && p.pos+1 < len(p.src) {
			p.pos += 2
			continue
		}
		if ch == '{' {
			braceDepth++
		} else if ch == '}' && braceDepth > 0 {
			braceDepth--
		} else if ch == '"' && braceDepth == 0 {
			val := p.src[start:p.pos]
			p.pos++
			return val, nil
		}
		p.pos++
	}

	return "", errors.New("unclosed '\"' in field value")
}

func (p *bibParser) readBare(entryClose byte) string {
	start := p.pos
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == ',' || ch == '#' || ch == entryClose || unicode.IsSpace(rune(ch)) {
			break
		}
		p.pos++
	}
	return p.src[start:p.pos]
}

func (p *bibParser) readIdent() string {
	start := p.pos
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ('a' <= ch && ch <= 'z') || ('A' <= ch && ch <= 'Z') || ('0' <= ch && ch <= '9') || ch == '_' || ch == '-' {
			p.pos++
		} else {
			break
		}
	}
	return p.src[start:p.pos]
}

func (p *bibParser) readFieldName() string {
	start := p.pos
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ('a' <= ch && ch <= 'z') || ('A' <= ch && ch <= 'Z') || ('0' <= ch && ch <= '9') || ch == '_' || ch == '-' || ch == ':' {
			p.pos++
		} else {
			break
		}
	}
	return p.src[start:p.pos]
}

func (p *bibParser) skipWS() {
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			p.pos++
			continue
		}
		// Skip BibTeX % line comments between fields/entries.
		if ch == '%' {
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
			continue
		}
		break
	}
}

func buildItemFromBibFields(entryType, citeKey string, fields map[string]string) ZoteroItem {
	title := cleanBibText(fields["title"])
	author := cleanBibText(fields["author"])
	container := cleanBibText(cmp.Or(fields["journal"], fields["journaltitle"], fields["booktitle"], fields["publisher"]))
	abstract := cleanBibText(fields["abstract"])
	rawURL := strings.TrimSpace(unescapeBibURL(cmp.Or(fields["url"], fields["howpublished"])))
	if strings.HasPrefix(rawURL, `\url{`) && strings.HasSuffix(rawURL, "}") {
		rawURL = strings.TrimSuffix(strings.TrimPrefix(rawURL, `\url{`), "}")
	}
	doi := normalizeDOI(unescapeBibURL(fields["doi"]))
	year := parseYearString(cmp.Or(fields["year"], fields["date"]))
	tags := cleanTags(splitKeywords(cleanBibText(cmp.Or(fields["keywords"], fields["keyword"]))))

	eprint := strings.TrimSpace(fields["eprint"])
	archivePrefix := strings.ToLower(strings.TrimSpace(cmp.Or(fields["archiveprefix"], fields["eprinttype"])))

	if rawURL == "" {
		switch {
		case doi != "":
			rawURL = "https://doi.org/" + doi
		case eprint != "" && (archivePrefix == "arxiv" || looksLikeArxivID(eprint)):
			rawURL = "https://arxiv.org/abs/" + strings.TrimPrefix(strings.ToLower(eprint), "arxiv:")
		}
	}

	return ZoteroItem{
		ID:             citeKey,
		Type:           bibTypeToCSL(entryType),
		Title:          title,
		URL:            rawURL,
		DOI:            doi,
		Author:         author,
		ContainerTitle: container,
		Year:           year,
		Abstract:       abstract,
		Tags:           tags,
		CiteKey:        citeKey,
	}
}

var (
	bibTeXEntryRe = regexp.MustCompile(`(?i)@[a-z]+\s*[\{\(]`)
	yearRe        = regexp.MustCompile(`\b(1[5-9]\d{2}|20\d{2}|21\d{2})\b`)
	arxivNewRe    = regexp.MustCompile(`^(?:arxiv:)?\d{4}\.\d{4,5}(?:v\d+)?$`)
	arxivOldRe    = regexp.MustCompile(`^[a-z\-]+(?:\.[a-z\-]+)?/\d{7}(?:v\d+)?$`)
	bibURLEscaper = strings.NewReplacer(`{`, `%7B`, `}`, `%7D`, ` `, `%20`)
	bibTeXEscaper = strings.NewReplacer(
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
	bibKeyStopWords = map[string]bool{
		"a": true, "an": true, "the": true, "on": true, "of": true, "in": true, "for": true, "and": true, "to": true,
	}
)

func looksLikeBibTeX(data []byte) bool {
	return bibTeXEntryRe.Find(data) != nil
}

func looksLikeArxivID(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return arxivNewRe.MatchString(s) || arxivOldRe.MatchString(s)
}

func escapeBibTeXValue(s string) string {
	return bibTeXEscaper.Replace(s)
}

func unescapeBibURL(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, `\_`, `_`)
	s = strings.ReplaceAll(s, `\%`, `%`)
	s = strings.ReplaceAll(s, `\&`, `&`)
	s = strings.ReplaceAll(s, `\#`, `#`)
	return s
}

// cleanBibText strips BibTeX case-protection braces and unescapes common LaTeX
// commands while preserving escaped literal braces and Unicode characters.
func cleanBibText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))

	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) {
			if strings.HasPrefix(s[i:], `\textbackslash{}`) {
				b.WriteByte('\\')
				i += len(`\textbackslash{}`)
				continue
			}
			if strings.HasPrefix(s[i:], `\textasciitilde{}`) {
				b.WriteByte('~')
				i += len(`\textasciitilde{}`)
				continue
			}
			if strings.HasPrefix(s[i:], `\textasciicircum{}`) {
				b.WriteByte('^')
				i += len(`\textasciicircum{}`)
				continue
			}
			switch s[i+1] {
			case '{', '}', '&', '%', '#', '_', '$', '"':
				b.WriteByte(s[i+1])
				i += 2
				continue
			}
		}
		if s[i] == '{' || s[i] == '}' {
			i++
			continue
		}
		b.WriteByte(s[i])
		i++
	}

	return collapseSpaces(b.String())
}

func bibTypeToCSL(entryType string) string {
	switch strings.ToLower(strings.TrimSpace(entryType)) {
	case "article":
		return "article-journal"
	case "inproceedings", "conference":
		return "paper-conference"
	case "book":
		return "book"
	case "incollection", "inbook":
		return "chapter"
	case "phdthesis", "mastersthesis":
		return "thesis"
	case "techreport":
		return "report"
	case "online", "electronic", "webpage", "misc":
		return "webpage"
	default:
		return "article"
	}
}

func bibEntryTypeFor(item ZoteroItem) string {
	switch strings.ToLower(strings.TrimSpace(item.Type)) {
	case "article-journal", "article", "article-magazine", "article-newspaper":
		return "article"
	case "paper-conference":
		return "inproceedings"
	case "book":
		return "book"
	case "webpage", "post-weblog", "post":
		if item.DOI != "" || item.ContainerTitle != "" {
			return "article"
		}
		return "online"
	default:
		if item.DOI != "" || item.ContainerTitle != "" {
			return "article"
		}
		return "online"
	}
}

func normalizeCSLType(typ, doi, container string) string {
	t := strings.ToLower(strings.TrimSpace(typ))
	if t != "" {
		return t
	}
	if strings.TrimSpace(doi) != "" || strings.TrimSpace(container) != "" {
		return "article-journal"
	}
	return "webpage"
}

func deduplicateZoteroItems(items []ZoteroItem) []ZoteroItem {
	seen := make(map[string]bool, len(items))
	out := make([]ZoteroItem, 0, len(items))

	for _, item := range items {
		doi := normalizeDOI(item.DOI)
		u := strings.TrimSpace(item.URL)
		key := ""
		switch {
		case doi != "":
			key = "doi:" + strings.ToLower(doi)
		case u != "":
			key = "url:" + u
		case strings.TrimSpace(item.ID) != "":
			key = "id:" + strings.TrimSpace(item.ID)
		case strings.TrimSpace(item.Title) != "":
			key = "title:" + strings.ToLower(collapseSpaces(item.Title))
		}
		if key != "" && seen[key] {
			continue
		}
		if key != "" {
			seen[key] = true
		}
		item.DOI = doi
		item.URL = u
		out = append(out, item)
	}

	return out
}

func generateCiteKey(item ZoteroItem) string {
	prefix := ""
	if author := strings.TrimSpace(item.Author); author != "" {
		first := strings.Split(author, " and ")[0]
		first = strings.Split(first, ";")[0]
		if comma := strings.IndexByte(first, ','); comma > 0 {
			prefix = asciiKeyToken(first[:comma])
		} else {
			fields := strings.Fields(first)
			if len(fields) > 0 {
				prefix = asciiKeyToken(fields[len(fields)-1])
			}
		}
	}

	if prefix == "" && item.URL != "" {
		if u, err := url.Parse(item.URL); err == nil && u.Hostname() != "" {
			host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
			labels := strings.Split(host, ".")
			pick := labels[0]
			if len(labels) >= 2 {
				pick = labels[len(labels)-2]
			}
			prefix = asciiKeyToken(pick)
		}
	}
	if prefix == "" {
		prefix = "ref"
	}

	if item.Year > 0 {
		prefix += strconv.Itoa(item.Year)
	}

	for _, w := range strings.Fields(item.Title) {
		tok := asciiKeyToken(w)
		if tok != "" && !bibKeyStopWords[tok] {
			return prefix + tok
		}
	}

	return prefix
}

func sanitizeCiteKey(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9') || r == '-' || r == '_' || r == ':' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func asciiKeyToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func uniqueCiteKey(base string, used map[string]bool) string {
	if base == "" {
		base = "ref"
	}
	key := base
	for i := 1; used[strings.ToLower(key)]; i++ {
		if i < 26 {
			key = base + string(rune('a'+i))
		} else {
			key = base + strconv.Itoa(i+1)
		}
	}
	used[strings.ToLower(key)] = true
	return key
}

func parseAuthorListToCSL(raw string) []cslAuthor {
	raw = collapseSpaces(raw)
	if raw == "" {
		return nil
	}

	var parts []string
	if strings.Contains(raw, " and ") {
		parts = strings.Split(raw, " and ")
	} else if strings.Contains(raw, ";") {
		parts = strings.Split(raw, ";")
	} else {
		parts = []string{raw}
	}

	out := make([]cslAuthor, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if comma := strings.IndexByte(part, ','); comma > 0 {
			family := strings.TrimSpace(part[:comma])
			given := strings.TrimSpace(part[comma+1:])
			if family != "" {
				out = append(out, cslAuthor{Family: family, Given: given})
				continue
			}
		}
		fields := strings.Fields(part)
		if len(fields) >= 2 {
			out = append(out, cslAuthor{
				Given:  strings.Join(fields[:len(fields)-1], " "),
				Family: fields[len(fields)-1],
			})
		} else {
			out = append(out, cslAuthor{Literal: part})
		}
	}
	return out
}

func parseCSLAuthors(raw json.RawMessage) string {
	var list []cslAuthor
	if err := json.Unmarshal(raw, &list); err != nil || len(list) == 0 {
		return ""
	}
	names := make([]string, 0, len(list))
	for _, a := range list {
		switch {
		case a.Family != "" && a.Given != "":
			names = append(names, strings.TrimSpace(a.Family)+", "+strings.TrimSpace(a.Given))
		case a.Family != "":
			names = append(names, strings.TrimSpace(a.Family))
		case a.Literal != "":
			names = append(names, strings.TrimSpace(a.Literal))
		}
	}
	return strings.Join(names, " and ")
}

func parseCSLYear(raw json.RawMessage) int {
	var issued struct {
		DateParts [][]any `json:"date-parts"`
		Raw       string  `json:"raw"`
		Literal   string  `json:"literal"`
	}
	if err := json.Unmarshal(raw, &issued); err != nil {
		return 0
	}
	if len(issued.DateParts) > 0 && len(issued.DateParts[0]) > 0 {
		switch v := issued.DateParts[0][0].(type) {
		case float64:
			if y := int(v); y > 0 {
				return y
			}
		case string:
			if y := parseYearString(v); y > 0 {
				return y
			}
		}
	}
	return parseYearString(cmp.Or(issued.Raw, issued.Literal))
}

func parseYearString(raw string) int {
	m := yearRe.FindString(strings.TrimSpace(raw))
	if m == "" {
		return 0
	}
	y, _ := strconv.Atoi(m)
	return y
}

func normalizeDOI(raw string) string {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{
		"https://doi.org/",
		"http://doi.org/",
		"https://dx.doi.org/",
		"http://dx.doi.org/",
		"doi:",
		"DOI:",
	} {
		if strings.HasPrefix(strings.ToLower(s), strings.ToLower(prefix)) {
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	return s
}

func jsonStringField(obj map[string]json.RawMessage, key string) string {
	raw, ok := obj[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return ""
}

func splitKeywords(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, chunk := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' }) {
		if t := collapseSpaces(chunk); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func cleanTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(tags))
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		t = collapseSpaces(t)
		key := strings.ToLower(t)
		if t == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
	}
	return out
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func stripUTF8BOM(b []byte) []byte {
	return bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
}
