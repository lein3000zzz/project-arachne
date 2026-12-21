package interop

import (
	"archive/zip"
	"bytes"
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/atlas"
	"web-crawler/internal/knowledge"
)

var zipEpoch = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// VaultInput carries the topics, sources, atomic claims, and optional concepts
// exported into an Obsidian Vault.
type VaultInput struct {
	Title       string
	GeneratedAt time.Time
	Topics      []VaultTopic
	Sources     []VaultSource
	Claims      []VaultClaim
	Concepts    []VaultConcept
}

// ObsidianConcept is an alias for VaultConcept for external callers.
type ObsidianConcept = VaultConcept

// VaultConcept represents a distilled knowledge concept or personal note
// exported to Concepts/<slug>.md.
type VaultConcept struct {
	ID               string
	Slug             string
	Title            string
	Kind             string
	Summary          string
	BodyMarkdown     string
	Authorship       string // verified | agent_verified | user_note
	EpistemicStatus  string
	IndependentTexts int
	Contested        bool
	Tags             []string
	TopicIDs         []string
	Themes           []string
	SourceURLs       []string
	OpenQuestions    []string
	Relations        []VaultConceptRelation
}

// VaultConceptRelation is a typed outgoing link between two exported concepts.
type VaultConceptRelation struct {
	Relation    string
	TargetID    string
	TargetSlug  string
	TargetTitle string
	Rationale   string
}

// VaultConceptsFromKnowledge converts knowledge graph concepts and edges into
// VaultConcept entries ready for BuildObsidianVault.
func VaultConceptsFromKnowledge(concepts []knowledge.Concept, edges []knowledge.Edge) []VaultConcept {
	if len(concepts) == 0 {
		return nil
	}

	byID := make(map[string]knowledge.Concept, len(concepts))
	for _, c := range concepts {
		byID[c.ID] = c
	}

	relsByFrom := make(map[string][]VaultConceptRelation, len(concepts))
	for _, e := range edges {
		peer, ok := byID[e.ToConceptID]
		if !ok {
			continue
		}
		relsByFrom[e.FromConceptID] = append(relsByFrom[e.FromConceptID], VaultConceptRelation{
			Relation:    e.Relation,
			TargetID:    peer.ID,
			TargetSlug:  peer.Slug,
			TargetTitle: peer.Title,
			Rationale:   e.Rationale,
		})
	}

	out := make([]VaultConcept, 0, len(concepts))
	for _, c := range concepts {
		out = append(out, VaultConcept{
			ID:               c.ID,
			Slug:             c.Slug,
			Title:            c.Title,
			Kind:             c.Kind,
			Summary:          c.Summary,
			BodyMarkdown:     c.BodyMarkdown,
			Authorship:       c.Authorship,
			EpistemicStatus:  c.EpistemicStatus,
			IndependentTexts: c.IndependentTexts,
			Contested:        c.Contested,
			Tags:             slices.Clone(c.Tags),
			TopicIDs:         slices.Clone(c.TopicIDs),
			SourceURLs:       slices.Clone(c.SourceURLs),
			OpenQuestions:    slices.Clone(c.OpenQuestions),
			Relations:        relsByFrom[c.ID],
		})
	}
	return out
}

type VaultTopic struct {
	ID           string
	Name         string
	Slug         string
	Intent       string
	Tags         []string
	Encyclopedia string
	UpdatedAt    time.Time
}

type VaultSource struct {
	URL            string
	Title          string
	Domain         string
	DOI            string
	Author         string
	ContainerTitle string
	Year           int
	PublishedAt    *time.Time
	Abstract       string
	TopicIDs       []string
	Tags           []string
	CiteKey        string
}

type VaultClaim struct {
	ID               string
	Text             string
	Subject          string
	Quote            string
	Languages        []string
	IndependentTexts int
	Contested        bool
	CrossLanguage    bool
	EpistemicStatus  string
	SourceURLs       []string
	TopicIDs         []string
	ContradictsIDs   []string
}

// VaultInputFromAtlas converts a persisted AtlasSnapshot and filtered AtlasGraph into a VaultInput.
func VaultInputFromAtlas(snap atlas.AtlasSnapshot, graph atlas.AtlasGraph, generatedAt time.Time) VaultInput {
	topicMeta := make(map[string]atlas.TopicRecord, len(snap.Topics))
	for _, t := range snap.Topics {
		topicMeta[strings.ToLower(strings.TrimSpace(t.ID))] = t
	}

	sourceMeta := make(map[string]atlas.SourceRecord, len(snap.Sources))
	for _, s := range snap.Sources {
		u := strings.TrimSpace(s.URL)
		if u == "" {
			continue
		}
		existing, ok := sourceMeta[u]
		if !ok {
			sourceMeta[u] = s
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
		if existing.PublishedAt == nil && s.PublishedAt != nil {
			existing.PublishedAt = s.PublishedAt
		}
		sourceMeta[u] = existing
	}

	supportsByClaim := map[string][]string{}
	contraByClaim := map[string][]string{}
	for _, e := range graph.Edges {
		switch e.Kind {
		case atlas.EdgeSupports:
			srcURL := strings.TrimPrefix(e.From, "source:")
			cid := strings.TrimPrefix(e.To, "claim:")
			if !slices.Contains(supportsByClaim[cid], srcURL) {
				supportsByClaim[cid] = append(supportsByClaim[cid], srcURL)
			}
		case atlas.EdgeContradicts:
			a := strings.TrimPrefix(e.From, "claim:")
			b := strings.TrimPrefix(e.To, "claim:")
			if !slices.Contains(contraByClaim[a], b) {
				contraByClaim[a] = append(contraByClaim[a], b)
			}
			if !slices.Contains(contraByClaim[b], a) {
				contraByClaim[b] = append(contraByClaim[b], a)
			}
		}
	}

	in := VaultInput{
		Title:       "Arachne Knowledge Atlas",
		GeneratedAt: generatedAt,
	}

	for _, n := range graph.Nodes {
		switch n.Kind {
		case atlas.NodeTopic:
			tm := topicMeta[n.TopicID]
			slug := cmp.Or(n.Slug, tm.Slug, atlas.Slug(n.Label))
			in.Topics = append(in.Topics, VaultTopic{
				ID:           n.TopicID,
				Name:         cmp.Or(n.Label, tm.Name),
				Slug:         slug,
				Intent:       cmp.Or(n.Intent, tm.Intent),
				Tags:         []string{"topic/" + slug},
				Encyclopedia: tm.Encyclopedia,
				UpdatedAt:    tm.UpdatedAt,
			})
		case atlas.NodeSource:
			sm := sourceMeta[n.URL]
			var pub *time.Time
			if sm.PublishedAt != nil {
				cp := sm.PublishedAt.UTC()
				pub = &cp
			}
			in.Sources = append(in.Sources, VaultSource{
				URL:            n.URL,
				Title:          cmp.Or(n.Title, sm.Title, n.URL),
				Domain:         cmp.Or(n.Domain, sm.Domain, atlas.URLDomain(n.URL)),
				DOI:            normalizeDOI(cmp.Or(n.DOI, sm.DOI)),
				Author:         sm.Author,
				ContainerTitle: sm.ContainerTitle,
				Year:           cmp.Or(n.Year, sm.Year),
				PublishedAt:    pub,
				Abstract:       sm.Abstract,
				TopicIDs:       slices.Clone(n.TopicIDs),
			})
		case atlas.NodeClaim:
			cid := cmp.Or(n.FactID, strings.TrimPrefix(n.ID, "claim:"))
			in.Claims = append(in.Claims, VaultClaim{
				ID:               cid,
				Text:             cmp.Or(n.Text, n.Label),
				Subject:          n.Subject,
				Quote:            n.Quote,
				Languages:        slices.Clone(n.Languages),
				IndependentTexts: n.IndependentTexts,
				Contested:        n.Contested,
				CrossLanguage:    n.CrossLanguage,
				SourceURLs:       slices.Clone(supportsByClaim[cid]),
				TopicIDs:         slices.Clone(n.TopicIDs),
				ContradictsIDs:   slices.Clone(contraByClaim[cid]),
			})
		}
	}

	return in
}

type vaultZipEntry struct {
	name string
	data []byte
}

// BuildObsidianVault builds a deterministic, ready-to-open Obsidian Vault ZIP archive.
func BuildObsidianVault(input VaultInput) ([]byte, error) {
	generatedAt := input.GeneratedAt.UTC()
	if generatedAt.IsZero() {
		generatedAt = zipEpoch
	}
	zipTime := generatedAt.Truncate(time.Second)
	if zipTime.Before(zipEpoch) {
		zipTime = zipEpoch
	}

	vaultTitle := collapseSpaces(input.Title)
	if vaultTitle == "" {
		vaultTitle = "Arachne Knowledge Atlas"
	}

	// Copy and sort topics, sources, and claims deterministically so filenames and citekeys are stable.
	topics := make([]VaultTopic, len(input.Topics))
	copy(topics, input.Topics)
	slices.SortFunc(topics, func(a, b VaultTopic) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})

	sources := make([]VaultSource, len(input.Sources))
	copy(sources, input.Sources)
	slices.SortFunc(sources, func(a, b VaultSource) int {
		return cmp.Or(cmp.Compare(a.URL, b.URL), cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)))
	})

	claims := make([]VaultClaim, len(input.Claims))
	copy(claims, input.Claims)
	slices.SortFunc(claims, func(a, b VaultClaim) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(strings.ToLower(a.Text), strings.ToLower(b.Text)))
	})

	concepts := make([]VaultConcept, len(input.Concepts))
	copy(concepts, input.Concepts)
	slices.SortFunc(concepts, func(a, b VaultConcept) int {
		return cmp.Or(
			cmp.Compare(strings.ToLower(cmp.Or(a.Slug, a.Title)), strings.ToLower(cmp.Or(b.Slug, b.Title))),
			cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)),
			cmp.Compare(a.ID, b.ID),
		)
	})

	// Allocate deduplicated safe note titles per folder.
	topicUsed := map[string]bool{}
	topicNote := make(map[string]string, len(topics))
	topicByID := make(map[string]VaultTopic, len(topics))
	for i := range topics {
		t := &topics[i]
		t.ID = strings.ToLower(strings.TrimSpace(t.ID))
		if t.Slug == "" {
			t.Slug = atlas.Slug(t.Name)
		}
		note := uniqueVaultFilename(SanitizeFilename(cmp.Or(t.Name, t.Slug, t.ID)), topicUsed)
		topicNote[t.ID] = note
		topicByID[t.ID] = *t
	}

	// Assign consistent BibTeX citekeys across every source and References/library.bib.
	zoteroInputs := make([]ZoteroItem, 0, len(sources))
	for i := range sources {
		s := &sources[i]
		s.URL = strings.TrimSpace(s.URL)
		s.DOI = normalizeDOI(s.DOI)
		if s.Domain == "" && s.URL != "" {
			s.Domain = atlas.URLDomain(s.URL)
		}
		if s.Year == 0 && s.PublishedAt != nil {
			s.Year = s.PublishedAt.UTC().Year()
		}

		tags := slices.Clone(s.Tags)
		for _, tid := range s.TopicIDs {
			if t, ok := topicByID[strings.ToLower(strings.TrimSpace(tid))]; ok && t.Name != "" {
				tags = append(tags, t.Name)
			}
		}

		itemType := "webpage"
		if s.DOI != "" || s.ContainerTitle != "" {
			itemType = "article-journal"
		}

		zoteroInputs = append(zoteroInputs, ZoteroItem{
			ID:             cmp.Or(s.CiteKey, s.URL, s.Title),
			Type:           itemType,
			Title:          cmp.Or(s.Title, s.URL),
			URL:            s.URL,
			DOI:            s.DOI,
			Author:         s.Author,
			ContainerTitle: s.ContainerTitle,
			Year:           s.Year,
			Abstract:       s.Abstract,
			Tags:           cleanTags(tags),
			CiteKey:        s.CiteKey,
		})
	}

	keyedBib := AssignCiteKeys(zoteroInputs)
	citeKeyByURL := make(map[string]string, len(keyedBib))
	citeKeyByDOI := make(map[string]string, len(keyedBib))
	for _, z := range keyedBib {
		if z.URL != "" {
			citeKeyByURL[z.URL] = z.CiteKey
		}
		if z.DOI != "" {
			citeKeyByDOI[strings.ToLower(z.DOI)] = z.CiteKey
		}
	}

	sourceUsed := map[string]bool{}
	sourceNote := make(map[string]string, len(sources))
	sourceByURL := make(map[string]VaultSource, len(sources))
	sourcesByTopic := map[string][]VaultSource{}
	var bridgeSources []VaultSource

	for i := range sources {
		s := &sources[i]
		if key := citeKeyByURL[s.URL]; key != "" {
			s.CiteKey = key
		} else if key := citeKeyByDOI[strings.ToLower(s.DOI)]; key != "" {
			s.CiteKey = key
		} else if s.CiteKey == "" {
			s.CiteKey = generateCiteKey(ZoteroItem{Title: s.Title, URL: s.URL, Year: s.Year, Author: s.Author})
		}

		baseName := cmp.Or(s.Title, s.Domain, s.URL)
		note := uniqueVaultFilename(SanitizeFilename(baseName), sourceUsed)
		sourceNote[s.URL] = note
		sourceByURL[s.URL] = *s

		seenT := map[string]bool{}
		var normTopics []string
		for _, tid := range s.TopicIDs {
			nt := strings.ToLower(strings.TrimSpace(tid))
			if nt != "" && !seenT[nt] {
				seenT[nt] = true
				normTopics = append(normTopics, nt)
				sourcesByTopic[nt] = append(sourcesByTopic[nt], *s)
			}
		}
		slices.Sort(normTopics)
		s.TopicIDs = normTopics
		sourceByURL[s.URL] = *s

		if len(normTopics) >= 2 {
			bridgeSources = append(bridgeSources, *s)
		}
	}

	claimUsed := map[string]bool{}
	claimNote := make(map[string]string, len(claims))
	claimByID := make(map[string]VaultClaim, len(claims))
	claimsByTopic := map[string][]VaultClaim{}
	claimsBySource := map[string][]VaultClaim{}

	for i := range claims {
		c := &claims[i]
		c.ID = strings.ToLower(strings.TrimSpace(c.ID))
		if c.EpistemicStatus == "" {
			c.EpistemicStatus = deriveEpistemicStatus(*c)
		}
		baseName := cmp.Or(c.Text, c.Subject, c.ID)
		note := uniqueVaultFilename(SanitizeFilename(baseName), claimUsed)
		claimNote[c.ID] = note

		// Ensure topic membership includes supporting sources' topics.
		seenT := map[string]bool{}
		var normTopics []string
		for _, tid := range c.TopicIDs {
			nt := strings.ToLower(strings.TrimSpace(tid))
			if nt != "" && !seenT[nt] {
				seenT[nt] = true
				normTopics = append(normTopics, nt)
			}
		}
		for _, u := range c.SourceURLs {
			if src, ok := sourceByURL[u]; ok {
				for _, nt := range src.TopicIDs {
					if !seenT[nt] {
						seenT[nt] = true
						normTopics = append(normTopics, nt)
					}
				}
			}
			claimsBySource[u] = append(claimsBySource[u], *c)
		}
		slices.Sort(normTopics)
		c.TopicIDs = normTopics
		claimByID[c.ID] = *c

		for _, nt := range normTopics {
			claimsByTopic[nt] = append(claimsByTopic[nt], *c)
		}
	}

	// Collect unique contradiction pairs for index & topic callouts.
	type contraPair struct {
		a, b VaultClaim
	}
	seenContra := map[[2]string]bool{}
	var contradictions []contraPair
	for _, c := range claims {
		for _, oid := range c.ContradictsIDs {
			other, ok := claimByID[strings.ToLower(strings.TrimSpace(oid))]
			if !ok || other.ID == c.ID {
				continue
			}
			lo, hi := c, other
			if lo.ID > hi.ID {
				lo, hi = hi, lo
			}
			key := [2]string{lo.ID, hi.ID}
			if seenContra[key] {
				continue
			}
			seenContra[key] = true
			contradictions = append(contradictions, contraPair{a: lo, b: hi})
		}
	}

	conceptUsed := map[string]bool{}
	conceptNote := make(map[string]string, len(concepts))
	conceptNoteBySlug := make(map[string]string, len(concepts))
	conceptTitleByID := make(map[string]string, len(concepts))
	for i := range concepts {
		c := &concepts[i]
		c.ID = strings.TrimSpace(c.ID)
		c.Title = collapseSpaces(c.Title)
		slug := strings.TrimSpace(c.Slug)
		if slug == "" {
			slug = knowledge.Slugify(c.Title)
		}
		if slug == "" {
			slug = atlas.Slug(cmp.Or(c.Title, c.ID))
		}
		note := uniqueVaultFilename(SanitizeFilename(cmp.Or(slug, c.Title, c.ID)), conceptUsed)
		c.Slug = note
		if c.ID != "" {
			conceptNote[strings.ToLower(c.ID)] = note
			conceptTitleByID[strings.ToLower(c.ID)] = cmp.Or(c.Title, note)
		}
		if slug != "" {
			conceptNoteBySlug[strings.ToLower(slug)] = note
		}
		conceptNoteBySlug[strings.ToLower(note)] = note
	}

	var entries []vaultZipEntry

	// 1. Root Map of Content: 00 - Atlas Index.md
	var idx strings.Builder
	idx.WriteString("---\n")
	idx.WriteString("type: atlas-index\n")
	fmt.Fprintf(&idx, "title: %s\n", yamlString(vaultTitle))
	fmt.Fprintf(&idx, "generated_at: %s\n", yamlString(generatedAt.Format(time.RFC3339)))
	fmt.Fprintf(&idx, "topics: %d\n", len(topics))
	fmt.Fprintf(&idx, "sources: %d\n", len(sources))
	fmt.Fprintf(&idx, "claims: %d\n", len(claims))
	if len(concepts) > 0 {
		fmt.Fprintf(&idx, "concepts: %d\n", len(concepts))
	}
	fmt.Fprintf(&idx, "bridge_sources: %d\n", len(bridgeSources))
	fmt.Fprintf(&idx, "contradictions: %d\n", len(contradictions))
	idx.WriteString("---\n\n")
	fmt.Fprintf(&idx, "# %s\n\n", vaultTitle)
	idx.WriteString("## Topics\n\n")
	if len(topics) == 0 {
		idx.WriteString("_No topics in this export._\n\n")
	} else {
		for _, t := range topics {
			note := topicNote[t.ID]
			fmt.Fprintf(&idx, "- [[Topics/%s|%s]] — %d sources, %d claims",
				note, collapseSpaces(cmp.Or(t.Name, note)), len(sourcesByTopic[t.ID]), len(claimsByTopic[t.ID]))
			if intent := collapseSpaces(t.Intent); intent != "" {
				fmt.Fprintf(&idx, " — %s", intent)
			}
			idx.WriteByte('\n')
		}
		idx.WriteByte('\n')
	}

	idx.WriteString("## Bridge Sources\n\n")
	if len(bridgeSources) == 0 {
		idx.WriteString("_No cross-topic bridge sources._\n\n")
	} else {
		for _, s := range bridgeSources {
			var topicLinks []string
			for _, tid := range s.TopicIDs {
				if tn, ok := topicNote[tid]; ok {
					topicLinks = append(topicLinks, fmt.Sprintf("[[Topics/%s|%s]]", tn, topicByID[tid].Name))
				}
			}
			fmt.Fprintf(&idx, "- [[Sources/%s|%s]] (%s)\n", sourceNote[s.URL], collapseSpaces(cmp.Or(s.Title, s.URL)), strings.Join(topicLinks, ", "))
		}
		idx.WriteByte('\n')
	}

	idx.WriteString("## Active Contradictions\n\n")
	if len(contradictions) == 0 {
		idx.WriteString("_No active contradictions._\n\n")
	} else {
		idx.WriteString("> [!warning] Contested Claims\n")
		for _, cp := range contradictions {
			fmt.Fprintf(&idx, "> - [[Claims/%s|%s]] vs [[Claims/%s|%s]]\n",
				claimNote[cp.a.ID], collapseSpaces(cp.a.Text),
				claimNote[cp.b.ID], collapseSpaces(cp.b.Text))
		}
		idx.WriteByte('\n')
	}

	if len(concepts) > 0 {
		idx.WriteString("## Concepts\n\n")
		for _, c := range concepts {
			authorship := cmp.Or(strings.TrimSpace(c.Authorship), knowledge.AuthorshipVerified)
			kind := cmp.Or(strings.TrimSpace(c.Kind), knowledge.KindConcept)
			fmt.Fprintf(&idx, "- [[Concepts/%s|%s]] (`%s`, `%s`)\n",
				c.Slug, cmp.Or(c.Title, c.Slug), kind, authorship)
		}
		idx.WriteByte('\n')
	}

	idx.WriteString("## Bibliography\n\n")
	idx.WriteString("- `References/library.bib`\n")

	entries = append(entries, vaultZipEntry{
		name: "00 - Atlas Index.md",
		data: []byte(idx.String()),
	})

	// 2. Topics/<SafeTitle>.md
	for _, t := range topics {
		tSources := slices.Clone(sourcesByTopic[t.ID])
		tClaims := slices.Clone(claimsByTopic[t.ID])

		updated := t.UpdatedAt.UTC()
		if updated.IsZero() {
			updated = generatedAt
		}

		tags := cleanTags(append([]string{"topic/" + t.Slug}, t.Tags...))

		var b strings.Builder
		b.WriteString("---\n")
		b.WriteString("type: topic\n")
		writeYAMLStringList(&b, "tags", tags)
		fmt.Fprintf(&b, "intent: %s\n", yamlString(collapseSpaces(t.Intent)))
		fmt.Fprintf(&b, "sources: %d\n", len(tSources))
		fmt.Fprintf(&b, "claims: %d\n", len(tClaims))
		fmt.Fprintf(&b, "updated: %s\n", yamlString(updated.Format(time.RFC3339)))
		b.WriteString("---\n\n")
		fmt.Fprintf(&b, "# %s\n\n", collapseSpaces(cmp.Or(t.Name, topicNote[t.ID])))
		if intent := collapseSpaces(t.Intent); intent != "" {
			fmt.Fprintf(&b, "> %s\n\n", intent)
		}

		b.WriteString("## Living Encyclopedia\n\n")
		if prose := strings.TrimSpace(t.Encyclopedia); prose != "" {
			b.WriteString(prose)
			b.WriteString("\n\n")
		} else if len(tClaims) > 0 {
			for _, c := range tClaims {
				fmt.Fprintf(&b, "- [[Claims/%s|%s]] (`%s`, %d independent text(s))\n",
					claimNote[c.ID], collapseSpaces(c.Text), c.EpistemicStatus, max(1, c.IndependentTexts))
			}
			b.WriteByte('\n')
		} else {
			b.WriteString("_No encyclopedia synthesis or claims recorded yet._\n\n")
		}

		// Newest articles sorted by Year DESC, PublishedAt DESC, Title ASC.
		newest := slices.Clone(tSources)
		slices.SortFunc(newest, func(a, b VaultSource) int {
			return cmp.Or(
				cmp.Compare(b.Year, a.Year),
				compareTimePtrDesc(a.PublishedAt, b.PublishedAt),
				cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)),
				cmp.Compare(a.URL, b.URL),
			)
		})
		b.WriteString("## Newest Articles\n\n")
		if len(newest) == 0 {
			b.WriteString("_No sources linked yet._\n\n")
		} else {
			limit := min(len(newest), 10)
			for _, s := range newest[:limit] {
				yr := ""
				if s.Year > 0 {
					yr = fmt.Sprintf(" (%d)", s.Year)
				}
				fmt.Fprintf(&b, "- [[Sources/%s|%s]]%s — `%s`\n",
					sourceNote[s.URL], collapseSpaces(cmp.Or(s.Title, s.URL)), yr, s.Domain)
			}
			b.WriteByte('\n')
		}

		// Contradictions callout for this topic.
		var topicContras []contraPair
		for _, cp := range contradictions {
			if slices.Contains(cp.a.TopicIDs, t.ID) || slices.Contains(cp.b.TopicIDs, t.ID) {
				topicContras = append(topicContras, cp)
			}
		}
		if len(topicContras) > 0 {
			b.WriteString("> [!warning] Contradictions\n")
			for _, cp := range topicContras {
				fmt.Fprintf(&b, "> - [[Claims/%s|%s]] contradicts [[Claims/%s|%s]]\n",
					claimNote[cp.a.ID], collapseSpaces(cp.a.Text),
					claimNote[cp.b.ID], collapseSpaces(cp.b.Text))
			}
			b.WriteByte('\n')
		}

		b.WriteString("## Sources\n\n")
		if len(tSources) == 0 {
			b.WriteString("_None._\n\n")
		} else {
			for _, s := range tSources {
				fmt.Fprintf(&b, "- [[Sources/%s|%s]]\n", sourceNote[s.URL], collapseSpaces(cmp.Or(s.Title, s.URL)))
			}
			b.WriteByte('\n')
		}

		b.WriteString("## Claims\n\n")
		if len(tClaims) == 0 {
			b.WriteString("_None._\n")
		} else {
			for _, c := range tClaims {
				fmt.Fprintf(&b, "- [[Claims/%s|%s]]\n", claimNote[c.ID], collapseSpaces(c.Text))
			}
		}

		entries = append(entries, vaultZipEntry{
			name: "Topics/" + topicNote[t.ID] + ".md",
			data: []byte(b.String()),
		})
	}

	// 3. Sources/<SafeTitle>.md
	for _, s := range sources {
		var topicNames []string
		for _, tid := range s.TopicIDs {
			if t, ok := topicByID[tid]; ok {
				topicNames = append(topicNames, t.Name)
			}
		}

		var b strings.Builder
		b.WriteString("---\n")
		b.WriteString("type: source\n")
		fmt.Fprintf(&b, "url: %s\n", yamlString(s.URL))
		fmt.Fprintf(&b, "doi: %s\n", yamlString(s.DOI))
		if s.Year > 0 {
			fmt.Fprintf(&b, "year: %d\n", s.Year)
		} else {
			b.WriteString("year: null\n")
		}
		fmt.Fprintf(&b, "domain: %s\n", yamlString(s.Domain))
		fmt.Fprintf(&b, "citekey: %s\n", yamlString(s.CiteKey))
		writeYAMLStringList(&b, "topics", topicNames)
		b.WriteString("---\n\n")

		fmt.Fprintf(&b, "# %s\n\n", collapseSpaces(cmp.Or(s.Title, s.URL)))
		if s.URL != "" {
			fmt.Fprintf(&b, "- **URL:** %s\n", s.URL)
		}
		if s.DOI != "" {
			fmt.Fprintf(&b, "- **DOI:** https://doi.org/%s\n", s.DOI)
		}
		if s.CiteKey != "" {
			fmt.Fprintf(&b, "- **BibTeX:** `@%s`\n", s.CiteKey)
		}
		if len(s.TopicIDs) > 0 {
			var links []string
			for _, tid := range s.TopicIDs {
				if tn, ok := topicNote[tid]; ok {
					links = append(links, fmt.Sprintf("[[Topics/%s|%s]]", tn, topicByID[tid].Name))
				}
			}
			if len(links) > 0 {
				fmt.Fprintf(&b, "- **Topics:** %s\n", strings.Join(links, ", "))
			}
		}
		b.WriteByte('\n')

		b.WriteString("## Abstract / Snippet\n\n")
		if abs := strings.TrimSpace(s.Abstract); abs != "" {
			b.WriteString(abs)
			b.WriteString("\n\n")
		} else {
			b.WriteString("_No abstract captured._\n\n")
		}

		b.WriteString("## Linked Atomic Claims\n\n")
		linked := claimsBySource[s.URL]
		if len(linked) == 0 {
			b.WriteString("_No claims extracted from this source._\n")
		} else {
			for _, c := range linked {
				fmt.Fprintf(&b, "- [[Claims/%s|%s]]\n", claimNote[c.ID], collapseSpaces(c.Text))
			}
		}

		entries = append(entries, vaultZipEntry{
			name: "Sources/" + sourceNote[s.URL] + ".md",
			data: []byte(b.String()),
		})
	}

	// 4. Claims/<SafeTitle>.md
	for _, c := range claims {
		var b strings.Builder
		b.WriteString("---\n")
		b.WriteString("type: claim\n")
		fmt.Fprintf(&b, "epistemic_status: %s\n", yamlString(c.EpistemicStatus))
		fmt.Fprintf(&b, "independent_texts: %d\n", max(1, c.IndependentTexts))
		writeYAMLStringList(&b, "languages", c.Languages)
		fmt.Fprintf(&b, "contested: %t\n", c.Contested)
		b.WriteString("---\n\n")

		fmt.Fprintf(&b, "# %s\n\n", collapseSpaces(cmp.Or(c.Text, claimNote[c.ID])))
		if subj := collapseSpaces(c.Subject); subj != "" {
			fmt.Fprintf(&b, "**Subject:** %s\n\n", subj)
		}

		b.WriteString("## Verbatim Quote\n\n")
		if q := strings.TrimSpace(c.Quote); q != "" {
			fmt.Fprintf(&b, "> %s\n\n", strings.ReplaceAll(q, "\n", "\n> "))
			if len(c.SourceURLs) > 0 {
				fragURL := TextFragmentURL(c.SourceURLs[0], q)
				fmt.Fprintf(&b, "[Verify in source](%s)\n\n", fragURL)
			}
		} else {
			b.WriteString("_No verbatim quote recorded._\n\n")
		}

		b.WriteString("## Supporting Sources\n\n")
		if len(c.SourceURLs) == 0 {
			b.WriteString("_None._\n\n")
		} else {
			for _, u := range c.SourceURLs {
				if sn, ok := sourceNote[u]; ok {
					src := sourceByURL[u]
					fmt.Fprintf(&b, "- [[Sources/%s|%s]]", sn, collapseSpaces(cmp.Or(src.Title, u)))
					if q := strings.TrimSpace(c.Quote); q != "" {
						fmt.Fprintf(&b, " ([quote](%s))", TextFragmentURL(u, q))
					}
					b.WriteByte('\n')
				} else {
					fmt.Fprintf(&b, "- %s\n", u)
				}
			}
			b.WriteByte('\n')
		}

		b.WriteString("## Contradicting Claims\n\n")
		var opps []VaultClaim
		for _, oid := range c.ContradictsIDs {
			if other, ok := claimByID[strings.ToLower(strings.TrimSpace(oid))]; ok && other.ID != c.ID {
				opps = append(opps, other)
			}
		}
		slices.SortFunc(opps, func(a, b VaultClaim) int { return cmp.Compare(a.ID, b.ID) })
		if len(opps) == 0 {
			b.WriteString("_None._\n")
		} else {
			for _, opp := range opps {
				fmt.Fprintf(&b, "- [[Claims/%s|%s]]\n", claimNote[opp.ID], collapseSpaces(opp.Text))
			}
		}

		entries = append(entries, vaultZipEntry{
			name: "Claims/" + claimNote[c.ID] + ".md",
			data: []byte(b.String()),
		})
	}

	// 5. Concepts/<slug>.md
	for _, c := range concepts {
		kind := strings.TrimSpace(c.Kind)
		if kind == "" {
			kind = knowledge.KindConcept
		}
		authorship := strings.TrimSpace(c.Authorship)
		if authorship == "" {
			if kind == knowledge.KindUserNote {
				authorship = knowledge.AuthorshipUserNote
			} else {
				authorship = knowledge.AuthorshipVerified
			}
		}
		status := strings.TrimSpace(c.EpistemicStatus)
		if status == "" {
			switch {
			case authorship == knowledge.AuthorshipUserNote:
				status = knowledge.StatusPersonal
			case c.Contested:
				status = knowledge.StatusContested
			case c.IndependentTexts >= 2:
				status = knowledge.StatusConsensus
			default:
				status = knowledge.StatusThin
			}
		}

		themeSet := map[string]struct{}{}
		themeNames := make([]string, 0, len(c.Themes)+len(c.TopicIDs))
		addTheme := func(name string) {
			name = collapseSpaces(name)
			if name == "" {
				return
			}
			key := strings.ToLower(name)
			if _, ok := themeSet[key]; ok {
				return
			}
			themeSet[key] = struct{}{}
			themeNames = append(themeNames, name)
		}
		for _, name := range c.Themes {
			addTheme(name)
		}
		var topicLinks []string
		seenTopicLink := map[string]bool{}
		for _, tid := range c.TopicIDs {
			nt := strings.ToLower(strings.TrimSpace(tid))
			if t, ok := topicByID[nt]; ok {
				addTheme(t.Name)
				if !seenTopicLink[nt] {
					seenTopicLink[nt] = true
					topicLinks = append(topicLinks, fmt.Sprintf("[[Topics/%s|%s]]", topicNote[nt], collapseSpaces(cmp.Or(t.Name, topicNote[nt]))))
				}
			}
		}
		slices.Sort(themeNames)
		slices.Sort(topicLinks)

		tags := cleanTags(c.Tags)
		title := cmp.Or(c.Title, c.Slug)

		var b strings.Builder
		b.WriteString("---\n")
		b.WriteString("type: concept\n")
		fmt.Fprintf(&b, "title: %s\n", yamlString(title))
		fmt.Fprintf(&b, "kind: %s\n", yamlString(kind))
		fmt.Fprintf(&b, "authorship: %s\n", yamlString(authorship))
		fmt.Fprintf(&b, "epistemic_status: %s\n", yamlString(status))
		fmt.Fprintf(&b, "independent_texts: %d\n", max(0, c.IndependentTexts))
		fmt.Fprintf(&b, "contested: %t\n", c.Contested)
		writeYAMLStringList(&b, "tags", tags)
		writeYAMLStringList(&b, "themes", themeNames)
		b.WriteString("---\n\n")

		fmt.Fprintf(&b, "# %s\n\n", title)
		if summary := strings.TrimSpace(c.Summary); summary != "" {
			b.WriteString(summary)
			b.WriteString("\n\n")
		}
		if body := strings.TrimSpace(c.BodyMarkdown); body != "" {
			b.WriteString(body)
			b.WriteString("\n\n")
		}

		if len(c.Relations) > 0 {
			rels := slices.Clone(c.Relations)
			slices.SortFunc(rels, func(a, b VaultConceptRelation) int {
				return cmp.Or(
					cmp.Compare(a.Relation, b.Relation),
					cmp.Compare(strings.ToLower(a.TargetTitle), strings.ToLower(b.TargetTitle)),
					cmp.Compare(strings.ToLower(a.TargetSlug), strings.ToLower(b.TargetSlug)),
					cmp.Compare(a.TargetID, b.TargetID),
				)
			})
			b.WriteString("## Relations\n\n")
			for _, rel := range rels {
				relName := cmp.Or(strings.TrimSpace(rel.Relation), knowledge.RelRelatesTo)
				targetNote := ""
				if id := strings.ToLower(strings.TrimSpace(rel.TargetID)); id != "" {
					targetNote = conceptNote[id]
				}
				if targetNote == "" && strings.TrimSpace(rel.TargetSlug) != "" {
					targetNote = conceptNoteBySlug[strings.ToLower(strings.TrimSpace(rel.TargetSlug))]
					if targetNote == "" {
						targetNote = SanitizeFilename(rel.TargetSlug)
					}
				}
				if targetNote == "" {
					targetNote = SanitizeFilename(cmp.Or(rel.TargetTitle, rel.TargetID))
				}
				targetTitle := collapseSpaces(rel.TargetTitle)
				if targetTitle == "" && rel.TargetID != "" {
					targetTitle = conceptTitleByID[strings.ToLower(strings.TrimSpace(rel.TargetID))]
				}
				if targetTitle == "" {
					targetTitle = targetNote
				}
				fmt.Fprintf(&b, "- %s:: [[Concepts/%s|%s]]", relName, targetNote, targetTitle)
				if rationale := collapseSpaces(rel.Rationale); rationale != "" {
					fmt.Fprintf(&b, " — %s", rationale)
				}
				b.WriteByte('\n')
			}
			b.WriteByte('\n')
		}

		if len(c.OpenQuestions) > 0 {
			b.WriteString("## Open Questions\n\n")
			for _, q := range c.OpenQuestions {
				if trimmed := collapseSpaces(q); trimmed != "" {
					fmt.Fprintf(&b, "- %s\n", trimmed)
				}
			}
			b.WriteByte('\n')
		}

		if len(topicLinks) > 0 {
			b.WriteString("## Themes\n\n")
			for _, link := range topicLinks {
				fmt.Fprintf(&b, "- %s\n", link)
			}
			b.WriteByte('\n')
		}

		if len(c.SourceURLs) > 0 {
			b.WriteString("## Sources\n\n")
			var footnotes []string
			for idx, rawURL := range c.SourceURLs {
				u := strings.TrimSpace(rawURL)
				if u == "" {
					continue
				}
				n := idx + 1
				if sn, ok := sourceNote[u]; ok {
					src := sourceByURL[u]
					srcTitle := collapseSpaces(cmp.Or(src.Title, u))
					fmt.Fprintf(&b, "- [[Sources/%s|%s]][^%d]\n", sn, srcTitle, n)
					footnotes = append(footnotes, fmt.Sprintf("[^%d]: %s — %s", n, srcTitle, u))
				} else {
					fmt.Fprintf(&b, "- %s[^%d]\n", u, n)
					footnotes = append(footnotes, fmt.Sprintf("[^%d]: %s", n, u))
				}
			}
			if len(footnotes) > 0 {
				b.WriteByte('\n')
				for _, fn := range footnotes {
					b.WriteString(fn)
					b.WriteByte('\n')
				}
			}
		}

		entries = append(entries, vaultZipEntry{
			name: "Concepts/" + c.Slug + ".md",
			data: []byte(b.String()),
		})
	}

	// 6. References/library.bib
	entries = append(entries, vaultZipEntry{
		name: "References/library.bib",
		data: []byte(ExportBibTeX(keyedBib)),
	})

	slices.SortFunc(entries, func(a, b vaultZipEntry) int {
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
			return nil, fmt.Errorf("obsidian vault entry %s: %w", e.name, err)
		}
		if _, err := w.Write(e.data); err != nil {
			return nil, fmt.Errorf("obsidian vault write %s: %w", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("obsidian vault close: %w", err)
	}

	return buf.Bytes(), nil
}

// SanitizeFilename produces a safe, cross-platform, Obsidian-compatible filename stem
// preserving Unicode letters (including Cyrillic/CJK) while eliminating path traversal
// and forbidden characters.
func SanitizeFilename(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "Untitled"
	}

	// Neutralize any path traversal tokens before character filtering.
	s = strings.ReplaceAll(s, "..", " ")

	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true

	for _, r := range s {
		switch {
		case unicode.IsControl(r):
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		case strings.ContainsRune(`/\:*?"<>|#^[].`, r):
			// Preserve internal dots that aren't traversal by replacing with space;
			// slashes and Obsidian wikilink metacharacters are always stripped.
			if r == '.' {
				if !lastSpace {
					b.WriteByte(' ')
					lastSpace = true
				}
			} else if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		case unicode.IsSpace(r):
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		default:
			b.WriteRune(r)
			lastSpace = false
		}
	}

	cleaned := strings.Trim(b.String(), " .-")
	if cleaned == "" {
		return "Untitled"
	}

	runes := []rune(cleaned)
	const maxRunes = 80
	if len(runes) > maxRunes {
		cleaned = strings.TrimSpace(string(runes[:maxRunes]))
	}
	if cleaned == "" {
		return "Untitled"
	}
	return cleaned
}

// TextFragmentURL appends a browser Scroll-to-Text Fragment (#:~:text=...) to rawURL.
func TextFragmentURL(rawURL, quote string) string {
	base := strings.TrimSpace(rawURL)
	if idx := strings.IndexByte(base, '#'); idx >= 0 {
		base = base[:idx]
	}

	words := strings.Fields(quote)
	if len(words) == 0 {
		return base
	}

	var frag string
	if len(words) <= 12 {
		frag = encodeTextFragment(strings.Join(words, " "))
	} else {
		start := encodeTextFragment(strings.Join(words[:5], " "))
		end := encodeTextFragment(strings.Join(words[len(words)-5:], " "))
		frag = start + "," + end
	}

	return base + "#:~:text=" + frag
}

func encodeTextFragment(s string) string {
	// Per WICG Text Fragments spec, '-' and ',' carry syntax meaning and must be percent-encoded.
	esc := url.PathEscape(s)
	esc = strings.ReplaceAll(esc, "-", "%2D")
	esc = strings.ReplaceAll(esc, ",", "%2C")
	return esc
}

func uniqueVaultFilename(base string, used map[string]bool) string {
	if base == "" {
		base = "Untitled"
	}
	candidate := base
	for i := 2; used[strings.ToLower(candidate)]; i++ {
		candidate = base + " (" + strconv.Itoa(i) + ")"
	}
	used[strings.ToLower(candidate)] = true
	return candidate
}

func deriveEpistemicStatus(c VaultClaim) string {
	switch {
	case c.Contested:
		return "contested"
	case c.CrossLanguage:
		return "corroborated-cross-language"
	case c.IndependentTexts >= 2:
		return "corroborated"
	default:
		return "single-source"
	}
}

func yamlString(s string) string {
	return strconv.Quote(s)
}

func writeYAMLStringList(b *strings.Builder, key string, values []string) {
	if len(values) == 0 {
		fmt.Fprintf(b, "%s: []\n", key)
		return
	}
	fmt.Fprintf(b, "%s:\n", key)
	for _, v := range values {
		fmt.Fprintf(b, "  - %s\n", yamlString(v))
	}
}

func compareTimePtrDesc(a, b *time.Time) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	case a.After(*b):
		return -1
	case a.Before(*b):
		return 1
	default:
		return 0
	}
}
