// Package atlas builds the global whole-brain knowledge graph across topics,
// subtopics, sources, works, citations, and fact-ledger claim groups.
package atlas

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/brain"
	"web-crawler/internal/copies"
	"web-crawler/internal/pageparser"
)

const (
	MatchAny = "any"
	MatchAll = "all"

	NodeTopic    = "topic"
	NodeSubtopic = "subtopic"
	NodeSource   = "source"
	NodeClaim    = "claim"

	EdgeBelongsTo      = "belongs_to"
	EdgeCites          = "cites"
	EdgeSupports       = "supports"
	EdgeContradicts    = "contradicts"
	EdgeBridge         = "bridge"
	EdgeSemanticBridge = "semantic_bridge"

	RelationSame       = "same"
	RelationContradict = "contradict"
)

var ErrInvalid = errors.New("invalid atlas filter")

// AtlasFilter applies tri-state topic and tag scope filtering.
// Exclude / ExcludeTags always win on overlapping sources or topics.
type AtlasFilter struct {
	Include     []string `json:"include,omitempty"`
	Exclude     []string `json:"exclude,omitempty"`
	IncludeTags []string `json:"include_tags,omitempty"`
	ExcludeTags []string `json:"exclude_tags,omitempty"`
	Match       string   `json:"match,omitempty"`
}

// Normalize validates and canonicalizes filter values.
func (f AtlasFilter) Normalize() (AtlasFilter, error) {
	match := strings.ToLower(strings.TrimSpace(f.Match))
	if match == "" {
		match = MatchAny
	}
	if match != MatchAny && match != MatchAll {
		return AtlasFilter{}, fmt.Errorf("%w: match must be %q or %q", ErrInvalid, MatchAny, MatchAll)
	}

	return AtlasFilter{
		Include:     normalizeIDs(f.Include),
		Exclude:     normalizeIDs(f.Exclude),
		IncludeTags: brain.NormalizeTags(f.IncludeTags),
		ExcludeTags: brain.NormalizeTags(f.ExcludeTags),
		Match:       match,
	}, nil
}

// AtlasGraph is the unified graph payload powering force, tree, and timeline views.
type AtlasGraph struct {
	Filter   AtlasFilter    `json:"filter"`
	Nodes    []AtlasNode    `json:"nodes"`
	Edges    []AtlasEdge    `json:"edges"`
	Timeline []TimelineItem `json:"timeline"`
	Stats    AtlasStats     `json:"stats"`
}

// AtlasNode represents a topic, subtopic, source/work, or fact-ledger claim group.
type AtlasNode struct {
	ID               string   `json:"id"`
	Kind             string   `json:"kind"`
	Label            string   `json:"label"`
	TopicID          string   `json:"topic_id,omitempty"`
	SubtopicID       string   `json:"subtopic_id,omitempty"`
	ParentID         string   `json:"parent_id,omitempty"`
	Slug             string   `json:"slug,omitempty"`
	Intent           string   `json:"intent,omitempty"`
	Focus            string   `json:"focus,omitempty"`
	Position         int      `json:"position,omitempty"`
	PageCount        int      `json:"page_count,omitempty"`
	ClaimCount       int      `json:"claim_count,omitempty"`
	ContestedCount   int      `json:"contested_count,omitempty"`
	URL              string   `json:"url,omitempty"`
	Title            string   `json:"title,omitempty"`
	Domain           string   `json:"domain,omitempty"`
	DOI              string   `json:"doi,omitempty"`
	Year             int      `json:"year,omitempty"`
	CitationCount    int      `json:"citation_count,omitempty"`
	ReadStatus       string   `json:"read_status,omitempty"`
	IsBridge         bool     `json:"is_bridge,omitempty"`
	SubtopicIDs      []string `json:"subtopic_ids,omitempty"`
	FactID           string   `json:"fact_id,omitempty"`
	Text             string   `json:"text,omitempty"`
	Subject          string   `json:"subject,omitempty"`
	Language         string   `json:"language,omitempty"`
	Languages        []string `json:"languages,omitempty"`
	IndependentTexts int      `json:"independent_texts,omitempty"`
	Contested        bool     `json:"contested,omitempty"`
	CrossLanguage    bool     `json:"cross_language,omitempty"`
	Quote            string   `json:"quote,omitempty"`
	TopicIDs         []string `json:"topic_ids,omitempty"`
	Tags             []string `json:"tags,omitempty"`
}

// AtlasEdge connects nodes across membership, citation, support, contradiction, and topic bridges.
type AtlasEdge struct {
	ID              string   `json:"id"`
	From            string   `json:"from"`
	To              string   `json:"to"`
	Kind            string   `json:"kind"`
	Weight          int      `json:"weight,omitempty"`
	CrossTopic      bool     `json:"cross_topic,omitempty"`
	SharedSources   int      `json:"shared_sources,omitempty"`
	SharedCitations int      `json:"shared_citations,omitempty"`
	SharedClaims    int      `json:"shared_claims,omitempty"`
	SharedTags      []string `json:"shared_tags,omitempty"`
	SharedDomains   []string `json:"shared_domains,omitempty"`
	SharedSubjects  []string `json:"shared_subjects,omitempty"`
}

// TimelineItem is a dated source/work projected onto a topic lane.
type TimelineItem struct {
	NodeID        string     `json:"node_id"`
	URL           string     `json:"url"`
	Title         string     `json:"title"`
	Domain        string     `json:"domain"`
	Year          int        `json:"year"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	TopicID       string     `json:"topic_id,omitempty"`
	TopicIDs      []string   `json:"topic_ids,omitempty"`
	TopicName     string     `json:"topic_name,omitempty"`
	CitationCount int        `json:"citation_count"`
	IsFrontier    bool       `json:"is_frontier"`
}

// AtlasStats summarizes whole-brain structure, bridges, contradictions, and exclusions.
type AtlasStats struct {
	TotalTopics              int `json:"total_topics"`
	TotalSources             int `json:"total_sources"`
	IndexedPages             int `json:"indexed_pages"`
	FrontierWorks            int `json:"frontier_works"`
	TotalClaims              int `json:"total_claims"`
	BridgeSources            int `json:"bridge_sources"`
	CrossTopicEdges          int `json:"cross_topic_edges"`
	Contradictions           int `json:"contradictions"`
	CrossTopicContradictions int `json:"cross_topic_contradictions"`
	ExcludedOverlapSources   int `json:"excluded_overlap_sources"`
}

// AtlasSnapshot is the raw persisted data fed into BuildAtlas.
type AtlasSnapshot struct {
	Topics    []TopicRecord
	Subtopics []SubtopicRecord
	Sources   []SourceRecord
	Citations []CitationRecord
	Facts     []FactRecord
	FactLinks []FactLinkRecord
}

type TopicRecord struct {
	ID           string
	Name         string
	Slug         string
	Intent       string
	Encyclopedia string
	Tags         []string `json:"tags,omitempty"`
	UpdatedAt    time.Time
}

type SubtopicRecord struct {
	ID       string
	TopicID  string
	Name     string
	Focus    string
	Position int
}

type SourceRecord struct {
	URL            string
	Title          string
	Domain         string
	DOI            string
	Author         string
	ContainerTitle string
	Abstract       string
	Year           int
	PublishedAt    *time.Time
	CitationCount  int
	ReadStatus     string
	IsIndexedPage  bool
	IsFrontierWork bool
	TopicIDs       []string
	SubtopicIDs    []string
	Tags           []string `json:"tags,omitempty"`
	Sketch         copies.Sketch
}

type CitationRecord struct {
	FromURL string
	ToURL   string
}

type FactRecord struct {
	ID          string
	URL         string
	Claim       string
	About       string
	Quote       string
	Ordinal     int
	Stale       bool
	PublishedAt *time.Time
	TopicIDs    []string
}

type FactLinkRecord struct {
	A        string
	B        string
	Relation string
}

// Store loads an owner's whole-brain snapshot from persistence.
type Store interface {
	Snapshot(ctx context.Context, ownerID string) (AtlasSnapshot, error)
}

// Service validates requests and computes AtlasGraph views from a Store.
type Service struct {
	store Store
}

func NewService(store Store) *Service {
	return &Service{store: store}
}

func (s *Service) Snapshot(ctx context.Context, ownerID string) (AtlasSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	return s.store.Snapshot(ctx, ownerID)
}

func (s *Service) Graph(ctx context.Context, ownerID string, filter AtlasFilter) (AtlasGraph, error) {
	norm, err := filter.Normalize()
	if err != nil {
		return AtlasGraph{}, err
	}

	snap, err := s.Snapshot(ctx, ownerID)
	if err != nil {
		return AtlasGraph{}, err
	}

	return BuildAtlas(snap, norm), nil
}

// BuildAtlas deterministically constructs an AtlasGraph from snapshot and tri-state filter.
func BuildAtlas(snapshot AtlasSnapshot, filter AtlasFilter) AtlasGraph {
	norm, err := filter.Normalize()
	if err != nil {
		norm = AtlasFilter{
			Include:     normalizeIDs(filter.Include),
			Exclude:     normalizeIDs(filter.Exclude),
			IncludeTags: brain.NormalizeTags(filter.IncludeTags),
			ExcludeTags: brain.NormalizeTags(filter.ExcludeTags),
			Match:       MatchAny,
		}
	}

	out := AtlasGraph{
		Filter:   norm,
		Nodes:    []AtlasNode{},
		Edges:    []AtlasEdge{},
		Timeline: []TimelineItem{},
	}

	includeSet := toSet(norm.Include)
	excludeSet := toSet(norm.Exclude)
	includeTagSet := toSet(norm.IncludeTags)
	excludeTagSet := toSet(norm.ExcludeTags)
	hasIncludeTopics := len(includeSet) > 0
	hasIncludeTags := len(includeTagSet) > 0
	hasInclude := hasIncludeTopics || hasIncludeTags

	// 1. Index all topics and normalize their tags before source inheritance.
	allTopics := make(map[string]TopicRecord, len(snapshot.Topics))
	allTopicOrder := make([]TopicRecord, 0, len(snapshot.Topics))

	for _, t := range snapshot.Topics {
		id := strings.ToLower(strings.TrimSpace(t.ID))
		if id == "" {
			continue
		}
		t.ID = id
		if t.Slug == "" {
			t.Slug = Slug(t.Name)
		}
		t.Tags = brain.NormalizeTags(t.Tags)
		if _, exists := allTopics[id]; exists {
			continue
		}
		allTopics[id] = t
		allTopicOrder = append(allTopicOrder, t)
	}

	// 2. Merge duplicate source records by URL before applying scope rules.
	mergedSources, sourceOrder := mergeSources(snapshot.Sources)

	// 3. Apply tri-state topic + tag scope filtering to sources (Exclude / ExcludeTags always win).
	survivingSources := make(map[string]*SourceRecord, len(mergedSources))
	survivingSourceOrder := make([]string, 0, len(sourceOrder))
	topicsWithSurvivingSources := make(map[string]bool, len(allTopics))

	for _, u := range sourceOrder {
		src := mergedSources[u]
		rawTopics := normalizeIDs(src.TopicIDs)
		effectiveTags := effectiveSourceTags(src.Tags, rawTopics, allTopics)
		hitsExclude := anyInSet(rawTopics, excludeSet) || anyInSet(effectiveTags, excludeTagSet)
		matchesPositive := matchesScopePositive(rawTopics, effectiveTags, includeSet, excludeSet, includeTagSet, excludeTagSet, norm.Match)

		if hitsExclude {
			if matchesPositive {
				out.Stats.ExcludedOverlapSources++
			}
			continue
		}

		if hasInclude && !matchesPositive {
			continue
		}

		if len(allTopics) > 0 && hasIncludeTopics && !hasIncludeTags {
			hasValidIncluded := false
			for _, tid := range rawTopics {
				if _, ok := allTopics[tid]; ok && includeSet[tid] {
					hasValidIncluded = true
					break
				}
			}
			if !hasValidIncluded {
				continue
			}
		}

		cp := *src
		cp.TopicIDs = rawTopics
		cp.SubtopicIDs = normalizeIDs(src.SubtopicIDs)
		cp.Tags = effectiveTags
		if cp.Domain == "" {
			cp.Domain = URLDomain(cp.URL)
		}
		if cp.Year == 0 && cp.PublishedAt != nil {
			cp.Year = cp.PublishedAt.UTC().Year()
		}

		survivingSources[u] = &cp
		survivingSourceOrder = append(survivingSourceOrder, u)
		for _, tid := range rawTopics {
			if t, ok := allTopics[tid]; ok && !excludeSet[tid] && !anyInSet(t.Tags, excludeTagSet) {
				topicsWithSurvivingSources[tid] = true
			}
		}
	}

	// 4. Determine active topics (Exclude / ExcludeTags always win; topics owning surviving tagged sources stay active).
	activeTopics := make(map[string]TopicRecord, len(allTopics))
	activeTopicOrder := make([]TopicRecord, 0, len(allTopics))

	for _, t := range allTopicOrder {
		if excludeSet[t.ID] || anyInSet(t.Tags, excludeTagSet) {
			continue
		}

		keep := false
		switch {
		case !hasInclude:
			keep = true
		case !hasIncludeTags:
			keep = includeSet[t.ID]
		case hasIncludeTopics && norm.Match == MatchAll:
			keep = includeSet[t.ID] && (allInSet(includeTagSet, t.Tags) || topicsWithSurvivingSources[t.ID])
		case hasIncludeTopics:
			keep = includeSet[t.ID] || anyInSet(t.Tags, includeTagSet) || topicsWithSurvivingSources[t.ID]
		case norm.Match == MatchAll:
			keep = allInSet(includeTagSet, t.Tags) || topicsWithSurvivingSources[t.ID]
		default:
			keep = anyInSet(t.Tags, includeTagSet) || topicsWithSurvivingSources[t.ID]
		}
		if !keep {
			continue
		}

		activeTopics[t.ID] = t
		activeTopicOrder = append(activeTopicOrder, t)
	}

	slices.SortFunc(activeTopicOrder, func(a, b TopicRecord) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})

	if len(allTopics) > 0 {
		for _, u := range survivingSourceOrder {
			src := survivingSources[u]
			keptTopics := make([]string, 0, len(src.TopicIDs))
			for _, tid := range src.TopicIDs {
				if _, ok := activeTopics[tid]; ok {
					keptTopics = append(keptTopics, tid)
				}
			}
			src.TopicIDs = keptTopics
		}
	}

	// 4. Filter subtopics belonging to active topics.
	activeSubtopics := make(map[string]SubtopicRecord, len(snapshot.Subtopics))
	var subtopicOrder []SubtopicRecord
	for _, st := range snapshot.Subtopics {
		id := strings.ToLower(strings.TrimSpace(st.ID))
		tid := strings.ToLower(strings.TrimSpace(st.TopicID))
		if id == "" || tid == "" {
			continue
		}
		if _, ok := activeTopics[tid]; !ok {
			continue
		}
		if _, seen := activeSubtopics[id]; seen {
			continue
		}
		st.ID = id
		st.TopicID = tid
		activeSubtopics[id] = st
		subtopicOrder = append(subtopicOrder, st)
	}

	slices.SortFunc(subtopicOrder, func(a, b SubtopicRecord) int {
		return cmp.Or(cmp.Compare(a.TopicID, b.TopicID), cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
	})

	// Drop source subtopic refs that did not survive filtering.
	for _, u := range survivingSourceOrder {
		src := survivingSources[u]
		if len(src.SubtopicIDs) == 0 {
			continue
		}
		filtered := src.SubtopicIDs[:0]
		for _, sid := range src.SubtopicIDs {
			if _, ok := activeSubtopics[sid]; ok {
				filtered = append(filtered, sid)
			}
		}
		src.SubtopicIDs = filtered
	}

	// 5. Filter citations between surviving sources and compute in-graph citation counts.
	type citePair struct {
		from string
		to   string
	}
	seenCites := make(map[citePair]bool, len(snapshot.Citations))
	var validCites []citePair
	inCites := make(map[string]int, len(survivingSources))

	for _, c := range snapshot.Citations {
		from := strings.TrimSpace(c.FromURL)
		to := strings.TrimSpace(c.ToURL)
		if from == "" || to == "" || from == to {
			continue
		}
		if _, ok := survivingSources[from]; !ok {
			continue
		}
		if _, ok := survivingSources[to]; !ok {
			continue
		}
		p := citePair{from: from, to: to}
		if seenCites[p] {
			continue
		}
		seenCites[p] = true
		validCites = append(validCites, p)
		inCites[to]++
	}

	for u, count := range inCites {
		if src := survivingSources[u]; count > src.CitationCount {
			src.CitationCount = count
		}
	}

	// 6. Group surviving live facts into Claim Groups using same-relation links.
	var liveFacts []FactRecord
	factIndex := make(map[string]int, len(snapshot.Facts))
	for _, f := range snapshot.Facts {
		if f.Stale {
			continue
		}
		id := strings.ToLower(strings.TrimSpace(f.ID))
		if id == "" {
			continue
		}
		if _, dup := factIndex[id]; dup {
			continue
		}
		f.ID = id
		f.URL = strings.TrimSpace(f.URL)

		if f.URL != "" {
			if _, ok := survivingSources[f.URL]; !ok {
				continue
			}
		} else {
			// Synthetic claim without a source URL: apply tri-state scope directly.
			rawTopics := normalizeIDs(f.TopicIDs)
			effectiveTags := effectiveSourceTags(nil, rawTopics, allTopics)
			if anyInSet(rawTopics, excludeSet) || anyInSet(effectiveTags, excludeTagSet) {
				continue
			}
			if hasInclude && !matchesScopePositive(rawTopics, effectiveTags, includeSet, excludeSet, includeTagSet, excludeTagSet, norm.Match) {
				continue
			}
			var kept []string
			if len(allTopics) > 0 {
				for _, tid := range rawTopics {
					if _, ok := activeTopics[tid]; ok {
						kept = append(kept, tid)
					}
				}
				if hasInclude && len(kept) == 0 {
					continue
				}
			} else {
				kept = rawTopics
			}
			f.TopicIDs = kept
		}

		factIndex[id] = len(liveFacts)
		liveFacts = append(liveFacts, f)
	}

	uf := newUnionFind(len(liveFacts))
	var contradictPairs [][2]int
	for _, lk := range snapshot.FactLinks {
		ia, okA := factIndex[strings.ToLower(strings.TrimSpace(lk.A))]
		ib, okB := factIndex[strings.ToLower(strings.TrimSpace(lk.B))]
		if !okA || !okB || ia == ib {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(lk.Relation)) {
		case RelationSame:
			uf.union(ia, ib)
		case RelationContradict:
			contradictPairs = append(contradictPairs, [2]int{ia, ib})
		}
	}

	rootMembers := make(map[int][]int, len(liveFacts))
	for i := range liveFacts {
		root := uf.find(i)
		rootMembers[root] = append(rootMembers[root], i)
	}

	type claimGroup struct {
		id               string
		text             string
		subject          string
		quote            string
		languages        []string
		language         string
		independentTexts int
		contested        bool
		crossLanguage    bool
		sourceURLs       []string
		topicIDs         []string
	}

	rootToGroup := make(map[int]*claimGroup, len(rootMembers))
	groups := make([]*claimGroup, 0, len(rootMembers))

	for root, idxs := range rootMembers {
		slices.SortFunc(idxs, func(a, b int) int {
			return cmp.Compare(liveFacts[a].ID, liveFacts[b].ID)
		})

		rep := liveFacts[idxs[0]]
		cg := &claimGroup{
			id:      rep.ID,
			text:    strings.TrimSpace(rep.Claim),
			subject: strings.TrimSpace(rep.About),
			quote:   strings.TrimSpace(rep.Quote),
		}

		seenURLs := map[string]bool{}
		seenTopics := map[string]bool{}
		seenLangs := map[string]bool{}
		statements := make([]factStatement, 0, len(idxs))

		for _, idx := range idxs {
			f := liveFacts[idx]
			if cg.text == "" && strings.TrimSpace(f.Claim) != "" {
				cg.text = strings.TrimSpace(f.Claim)
			}
			if cg.subject == "" && strings.TrimSpace(f.About) != "" {
				cg.subject = strings.TrimSpace(f.About)
			}
			if cg.quote == "" && strings.TrimSpace(f.Quote) != "" {
				cg.quote = strings.TrimSpace(f.Quote)
			}

			if lang := detectFactLang(f.Quote, f.Claim); lang != "" && !seenLangs[lang] {
				seenLangs[lang] = true
				cg.languages = append(cg.languages, lang)
			}

			statements = append(statements, factStatement{url: f.URL, quote: f.Quote})

			if f.URL != "" && !seenURLs[f.URL] {
				seenURLs[f.URL] = true
				cg.sourceURLs = append(cg.sourceURLs, f.URL)
				if src, ok := survivingSources[f.URL]; ok {
					for _, tid := range src.TopicIDs {
						if !seenTopics[tid] {
							seenTopics[tid] = true
							cg.topicIDs = append(cg.topicIDs, tid)
						}
					}
				}
			} else if f.URL == "" {
				for _, tid := range f.TopicIDs {
					if !seenTopics[tid] {
						seenTopics[tid] = true
						cg.topicIDs = append(cg.topicIDs, tid)
					}
				}
			}
		}

		slices.Sort(cg.sourceURLs)
		slices.Sort(cg.topicIDs)
		slices.Sort(cg.languages)
		if len(cg.languages) > 0 {
			cg.language = cg.languages[0]
		}

		cg.independentTexts = countIndependentTexts(statements, survivingSources)
		if cg.independentTexts > 1 && len(cg.languages) >= 2 {
			cg.crossLanguage = true
		}

		rootToGroup[root] = cg
		groups = append(groups, cg)
	}

	slices.SortFunc(groups, func(a, b *claimGroup) int {
		return cmp.Compare(a.id, b.id)
	})

	// 7. Resolve contradiction edges between distinct claim groups.
	seenContra := make(map[[2]string]bool)
	for _, pair := range contradictPairs {
		ga := rootToGroup[uf.find(pair[0])]
		gb := rootToGroup[uf.find(pair[1])]
		if ga == nil || gb == nil || ga.id == gb.id {
			continue
		}
		lo, hi := ga, gb
		if lo.id > hi.id {
			lo, hi = hi, lo
		}
		key := [2]string{lo.id, hi.id}
		if seenContra[key] {
			continue
		}
		seenContra[key] = true

		lo.contested = true
		hi.contested = true

		crossTopic := len(lo.topicIDs) > 0 && len(hi.topicIDs) > 0 && !sharesTopic(lo.topicIDs, hi.topicIDs)
		out.Edges = append(out.Edges, AtlasEdge{
			ID:         fmt.Sprintf("contradicts:%s:%s", lo.id, hi.id),
			From:       claimNodeID(lo.id),
			To:         claimNodeID(hi.id),
			Kind:       EdgeContradicts,
			Weight:     1,
			CrossTopic: crossTopic,
		})
		out.Stats.Contradictions++
		if crossTopic {
			out.Stats.CrossTopicContradictions++
			out.Stats.CrossTopicEdges++
		}
	}

	// 8. Build topic counts and topic-pair bridge accumulators.
	topicPages := make(map[string]int, len(activeTopics))
	topicClaims := make(map[string]int, len(activeTopics))
	topicContested := make(map[string]int, len(activeTopics))

	type bridgeAcc struct {
		sources   int
		citations int
		claims    int
	}
	bridges := make(map[[2]string]*bridgeAcc)
	getBridge := func(a, b string) *bridgeAcc {
		if a > b {
			a, b = b, a
		}
		k := [2]string{a, b}
		acc := bridges[k]
		if acc == nil {
			acc = &bridgeAcc{}
			bridges[k] = acc
		}
		return acc
	}

	// Emit subtopic nodes and belongs_to edges.
	for _, st := range subtopicOrder {
		sid := subtopicNodeID(st.ID)
		tid := topicNodeID(st.TopicID)
		out.Nodes = append(out.Nodes, AtlasNode{
			ID:         sid,
			Kind:       NodeSubtopic,
			Label:      st.Name,
			TopicID:    st.TopicID,
			SubtopicID: st.ID,
			ParentID:   tid,
			Focus:      st.Focus,
			Position:   st.Position,
			TopicIDs:   []string{st.TopicID},
		})
		out.Edges = append(out.Edges, AtlasEdge{
			ID:     fmt.Sprintf("belongs_to:%s:%s", sid, tid),
			From:   sid,
			To:     tid,
			Kind:   EdgeBelongsTo,
			Weight: 1,
		})
	}

	// Emit source nodes, belongs_to edges, and accumulate shared-source bridges.
	for _, u := range survivingSourceOrder {
		src := survivingSources[u]
		nodeID := sourceNodeID(src.URL)
		isBridge := len(src.TopicIDs) >= 2
		if isBridge {
			out.Stats.BridgeSources++
		}

		cleanTitle := pageparser.CleanTitle(src.Title, src.Abstract, src.URL)
		label := cleanTitle
		if label == "" {
			label = src.URL
		}

		out.Nodes = append(out.Nodes, AtlasNode{
			ID:            nodeID,
			Kind:          NodeSource,
			Label:         label,
			URL:           src.URL,
			Title:         cleanTitle,
			Domain:        src.Domain,
			DOI:           src.DOI,
			Year:          src.Year,
			CitationCount: src.CitationCount,
			ReadStatus:    src.ReadStatus,
			IsBridge:      isBridge,
			SubtopicIDs:   slices.Clone(src.SubtopicIDs),
			TopicIDs:      slices.Clone(src.TopicIDs),
			Tags:          slices.Clone(src.Tags),
		})

		for _, tid := range src.TopicIDs {
			topicPages[tid]++
			if _, ok := activeTopics[tid]; ok {
				out.Edges = append(out.Edges, AtlasEdge{
					ID:     fmt.Sprintf("belongs_to:%s:%s", nodeID, topicNodeID(tid)),
					From:   nodeID,
					To:     topicNodeID(tid),
					Kind:   EdgeBelongsTo,
					Weight: 1,
				})
			}
		}

		for i := range src.TopicIDs {
			for j := i + 1; j < len(src.TopicIDs); j++ {
				getBridge(src.TopicIDs[i], src.TopicIDs[j]).sources++
			}
		}
	}

	// Emit cites edges and accumulate cross-topic citation bridges.
	for _, c := range validCites {
		fromSrc := survivingSources[c.from]
		toSrc := survivingSources[c.to]
		crossTopic := len(fromSrc.TopicIDs) > 0 && len(toSrc.TopicIDs) > 0 && !sharesTopic(fromSrc.TopicIDs, toSrc.TopicIDs)

		out.Edges = append(out.Edges, AtlasEdge{
			ID:         fmt.Sprintf("cites:%s:%s", sourceNodeID(c.from), sourceNodeID(c.to)),
			From:       sourceNodeID(c.from),
			To:         sourceNodeID(c.to),
			Kind:       EdgeCites,
			Weight:     1,
			CrossTopic: crossTopic,
		})
		if crossTopic {
			out.Stats.CrossTopicEdges++
		}

		countedPairs := map[[2]string]bool{}
		for _, ta := range fromSrc.TopicIDs {
			for _, tb := range toSrc.TopicIDs {
				if ta == tb {
					continue
				}
				pair := [2]string{min(ta, tb), max(ta, tb)}
				if countedPairs[pair] {
					continue
				}
				countedPairs[pair] = true
				getBridge(pair[0], pair[1]).citations++
			}
		}
	}

	// Emit claim nodes, supports edges, and accumulate shared-claim bridges.
	for _, cg := range groups {
		cid := claimNodeID(cg.id)
		out.Nodes = append(out.Nodes, AtlasNode{
			ID:               cid,
			Kind:             NodeClaim,
			Label:            cg.text,
			FactID:           cg.id,
			Text:             cg.text,
			Subject:          cg.subject,
			Language:         cg.language,
			Languages:        slices.Clone(cg.languages),
			IndependentTexts: cg.independentTexts,
			Contested:        cg.contested,
			CrossLanguage:    cg.crossLanguage,
			Quote:            cg.quote,
			TopicIDs:         slices.Clone(cg.topicIDs),
		})

		for _, u := range cg.sourceURLs {
			out.Edges = append(out.Edges, AtlasEdge{
				ID:     fmt.Sprintf("supports:%s:%s", sourceNodeID(u), cid),
				From:   sourceNodeID(u),
				To:     cid,
				Kind:   EdgeSupports,
				Weight: 1,
			})
		}

		for _, tid := range cg.topicIDs {
			topicClaims[tid]++
			if cg.contested {
				topicContested[tid]++
			}
		}

		for i := range cg.topicIDs {
			for j := i + 1; j < len(cg.topicIDs); j++ {
				getBridge(cg.topicIDs[i], cg.topicIDs[j]).claims++
			}
		}
	}

	// Emit topic hub nodes with computed counts.
	for _, t := range activeTopicOrder {
		out.Nodes = append(out.Nodes, AtlasNode{
			ID:             topicNodeID(t.ID),
			Kind:           NodeTopic,
			Label:          t.Name,
			TopicID:        t.ID,
			Slug:           t.Slug,
			Intent:         t.Intent,
			PageCount:      topicPages[t.ID],
			ClaimCount:     topicClaims[t.ID],
			ContestedCount: topicContested[t.ID],
			TopicIDs:       []string{t.ID},
			Tags:           slices.Clone(t.Tags),
		})
	}

	// Emit topic <-> topic bridge edges.
	for pair, acc := range bridges {
		if _, ok := activeTopics[pair[0]]; !ok {
			continue
		}
		if _, ok := activeTopics[pair[1]]; !ok {
			continue
		}
		weight := acc.sources + acc.citations + acc.claims
		if weight <= 0 {
			continue
		}
		out.Edges = append(out.Edges, AtlasEdge{
			ID:              fmt.Sprintf("bridge:%s:%s", pair[0], pair[1]),
			From:            topicNodeID(pair[0]),
			To:              topicNodeID(pair[1]),
			Kind:            EdgeBridge,
			Weight:          weight,
			CrossTopic:      true,
			SharedSources:   acc.sources,
			SharedCitations: acc.citations,
			SharedClaims:    acc.claims,
		})
		out.Stats.CrossTopicEdges++
	}

	// Emit deterministic 0-LLM semantic bridges across active topics.
	semCites := make([]semanticCite, len(validCites))
	for i, c := range validCites {
		semCites[i] = semanticCite{from: c.from, to: c.to}
	}
	semClaims := make([]semanticClaim, len(groups))
	for i, cg := range groups {
		semClaims[i] = semanticClaim{id: cg.id, subject: cg.subject, topicIDs: cg.topicIDs}
	}
	for _, se := range computeSemanticBridges(
		activeTopicOrder,
		activeTopics,
		survivingSourceOrder,
		survivingSources,
		mergedSources,
		semCites,
		semClaims,
	) {
		out.Edges = append(out.Edges, se)
		out.Stats.CrossTopicEdges++
	}

	// 9. Build deterministic timeline of dated sources with frontier flags.
	maxYear := 0
	for _, u := range survivingSourceOrder {
		if y := survivingSources[u].Year; y > maxYear {
			maxYear = y
		}
	}

	for _, u := range survivingSourceOrder {
		src := survivingSources[u]
		if src.Year <= 0 {
			continue
		}
		primaryTopic := ""
		primaryName := ""
		if len(src.TopicIDs) > 0 {
			primaryTopic = src.TopicIDs[0]
			if t, ok := activeTopics[primaryTopic]; ok {
				primaryName = t.Name
			}
		}
		title := pageparser.CleanTitle(src.Title, src.Abstract, src.URL)
		if title == "" {
			title = src.URL
		}
		var pubCopy *time.Time
		if src.PublishedAt != nil {
			cp := src.PublishedAt.UTC()
			pubCopy = &cp
		}

		out.Timeline = append(out.Timeline, TimelineItem{
			NodeID:        sourceNodeID(src.URL),
			URL:           src.URL,
			Title:         title,
			Domain:        src.Domain,
			Year:          src.Year,
			PublishedAt:   pubCopy,
			TopicID:       primaryTopic,
			TopicIDs:      slices.Clone(src.TopicIDs),
			TopicName:     primaryName,
			CitationCount: src.CitationCount,
			IsFrontier:    inCites[src.URL] == 0 && src.Year >= maxYear-1,
		})
	}

	slices.SortFunc(out.Timeline, func(a, b TimelineItem) int {
		return cmp.Or(
			cmp.Compare(a.Year, b.Year),
			compareTimePtrAsc(a.PublishedAt, b.PublishedAt),
			cmp.Compare(b.CitationCount, a.CitationCount),
			cmp.Compare(a.URL, b.URL),
		)
	})

	// 10. Canonicalize node and edge ordering.
	slices.SortFunc(out.Nodes, func(a, b AtlasNode) int {
		return cmp.Or(cmp.Compare(nodeKindRank(a.Kind), nodeKindRank(b.Kind)), cmp.Compare(a.ID, b.ID))
	})
	slices.SortFunc(out.Edges, func(a, b AtlasEdge) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
	})

	out.Stats.TotalTopics = len(activeTopicOrder)
	out.Stats.TotalSources = len(survivingSourceOrder)
	for _, u := range survivingSourceOrder {
		if isIndexedSource(survivingSources[u]) {
			out.Stats.IndexedPages++
		} else {
			out.Stats.FrontierWorks++
		}
	}
	out.Stats.TotalClaims = len(groups)

	return out
}

func mergeSources(records []SourceRecord) (map[string]*SourceRecord, []string) {
	merged := make(map[string]*SourceRecord, len(records))
	order := make([]string, 0, len(records))

	for _, r := range records {
		u := strings.TrimSpace(r.URL)
		if u == "" {
			continue
		}
		r.URL = u

		existing, ok := merged[u]
		if !ok {
			cp := r
			cp.TopicIDs = normalizeIDs(r.TopicIDs)
			cp.SubtopicIDs = normalizeIDs(r.SubtopicIDs)
			cp.Tags = brain.NormalizeTags(r.Tags)
			if r.PublishedAt != nil {
				t := r.PublishedAt.UTC()
				cp.PublishedAt = &t
			}
			merged[u] = &cp
			order = append(order, u)
			continue
		}

		if r.Title != "" {
			if existing.Title == "" {
				existing.Title = r.Title
			} else if pageparser.CleanTitle(existing.Title, "", "") == "" && pageparser.CleanTitle(r.Title, "", "") != "" {
				existing.Title = r.Title
			}
		}
		existing.IsIndexedPage = existing.IsIndexedPage || r.IsIndexedPage
		existing.IsFrontierWork = existing.IsFrontierWork || r.IsFrontierWork
		if existing.Domain == "" && r.Domain != "" {
			existing.Domain = r.Domain
		}
		if existing.DOI == "" && r.DOI != "" {
			existing.DOI = r.DOI
		}
		if existing.Author == "" && r.Author != "" {
			existing.Author = r.Author
		}
		if existing.ContainerTitle == "" && r.ContainerTitle != "" {
			existing.ContainerTitle = r.ContainerTitle
		}
		if existing.Abstract == "" && r.Abstract != "" {
			existing.Abstract = r.Abstract
		}
		if existing.Year == 0 && r.Year > 0 {
			existing.Year = r.Year
		}
		if existing.PublishedAt == nil && r.PublishedAt != nil {
			t := r.PublishedAt.UTC()
			existing.PublishedAt = &t
		}
		if r.CitationCount > existing.CitationCount {
			existing.CitationCount = r.CitationCount
		}
		if readStatusRank(r.ReadStatus) > readStatusRank(existing.ReadStatus) {
			existing.ReadStatus = r.ReadStatus
		}
		if len(existing.Sketch) == 0 && len(r.Sketch) > 0 {
			existing.Sketch = r.Sketch
		}

		existing.TopicIDs = normalizeIDs(append(existing.TopicIDs, r.TopicIDs...))
		existing.SubtopicIDs = normalizeIDs(append(existing.SubtopicIDs, r.SubtopicIDs...))
		existing.Tags = brain.NormalizeTags(append(existing.Tags, r.Tags...))
	}

	slices.Sort(order)
	return merged, order
}

func isIndexedSource(src *SourceRecord) bool {
	if src == nil {
		return false
	}
	if src.IsIndexedPage {
		return true
	}
	if src.IsFrontierWork {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(src.ReadStatus)) {
	case "keep", "maybe":
		return false
	default:
		return true
	}
}

func readStatusRank(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "digested":
		return 5
	case "indexed", "index":
		return 4
	case "keep":
		return 3
	case "maybe", "pending":
		return 2
	case "skip", "skipped", "drop":
		return 1
	default:
		return 0
	}
}

func effectiveSourceTags(ownTags, topicIDs []string, allTopics map[string]TopicRecord) []string {
	var combined []string
	if len(ownTags) > 0 {
		combined = append(combined, ownTags...)
	}
	for _, tid := range topicIDs {
		if t, ok := allTopics[tid]; ok && len(t.Tags) > 0 {
			combined = append(combined, t.Tags...)
		}
	}
	return brain.NormalizeTags(combined)
}

func matchesScopePositive(
	itemTopics, itemTags []string,
	includeTopics, excludeTopics map[string]bool,
	includeTags, excludeTags map[string]bool,
	match string,
) bool {
	hasIncTopics := len(includeTopics) > 0
	hasIncTags := len(includeTags) > 0
	if !hasIncTopics && !hasIncTags {
		if len(excludeTopics) > 0 {
			// Without an Include filter, positive membership for topic exclusions means
			// the item belongs to at least one non-excluded topic (or is untopiced when excluded by tag).
			for _, tid := range itemTopics {
				if !excludeTopics[tid] {
					return true
				}
			}
			return len(itemTopics) == 0 && len(excludeTags) > 0
		}
		return len(excludeTags) > 0
	}

	if match == MatchAll {
		return allInSet(includeTopics, itemTopics) && allInSet(includeTags, itemTags)
	}

	return anyInSet(itemTopics, includeTopics) || anyInSet(itemTags, includeTags)
}

func allInSet(required map[string]bool, items []string) bool {
	if len(required) == 0 {
		return true
	}
	itemSet := toSet(items)
	for k := range required {
		if !itemSet[k] {
			return false
		}
	}
	return true
}

type factStatement struct {
	url   string
	quote string
}

func countIndependentTexts(statements []factStatement, sources map[string]*SourceRecord) int {
	if len(statements) == 0 {
		return 0
	}

	uf := newUnionFind(len(statements))
	for i := range statements {
		for j := i + 1; j < len(statements); j++ {
			a, b := statements[i], statements[j]
			sameSource := a.url != "" && a.url == b.url
			if !sameSource && a.url != "" && b.url != "" {
				sa, okA := sources[a.url]
				sb, okB := sources[b.url]
				if okA && okB && len(sa.Sketch) > 0 && len(sb.Sketch) > 0 && copies.Same(sa.Sketch, sb.Sketch) {
					sameSource = true
				}
			}
			if sameSource || (a.quote != "" && b.quote != "" && copies.SameWords(a.quote, b.quote)) {
				uf.union(i, j)
			}
		}
	}

	return uf.count()
}

func detectFactLang(quote, claim string) string {
	text := strings.TrimSpace(quote)
	if text == "" {
		text = strings.TrimSpace(claim)
	}

	var letters, cyrillic, latin, cjk int
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		switch {
		case unicode.In(r, unicode.Cyrillic):
			cyrillic++
		case unicode.In(r, unicode.Latin):
			latin++
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
			cjk++
		}
	}

	if letters < 4 {
		return ""
	}
	if cyrillic*10 >= letters*3 && cyrillic >= cjk {
		return "ru"
	}
	if cjk*10 >= letters*3 {
		return "cjk"
	}
	if latin*2 >= letters {
		return "en"
	}
	return ""
}

// URLDomain returns the lowercase hostname without a leading www. prefix.
func URLDomain(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return strings.TrimSpace(raw)
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// Slug builds a URL-friendly lowercase slug from a topic name.
func Slug(name string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "topic"
	}
	return out
}

func topicNodeID(id string) string    { return "topic:" + id }
func subtopicNodeID(id string) string { return "subtopic:" + id }
func sourceNodeID(u string) string    { return "source:" + u }
func claimNodeID(id string) string    { return "claim:" + id }

func nodeKindRank(kind string) int {
	switch kind {
	case NodeTopic:
		return 0
	case NodeSubtopic:
		return 1
	case NodeSource:
		return 2
	case NodeClaim:
		return 3
	default:
		return 4
	}
}

func normalizeIDs(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		id := strings.ToLower(strings.TrimSpace(raw))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func toSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, s := range items {
		out[s] = true
	}
	return out
}

func anyInSet(items []string, set map[string]bool) bool {
	for _, s := range items {
		if set[s] {
			return true
		}
	}
	return false
}

func sharesTopic(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	set := toSet(a)
	return anyInSet(b, set)
}

func compareTimePtrAsc(a, b *time.Time) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	case a.Before(*b):
		return -1
	case a.After(*b):
		return 1
	default:
		return 0
	}
}

type unionFind []int

func newUnionFind(n int) unionFind {
	u := make(unionFind, n)
	for i := range u {
		u[i] = i
	}
	return u
}

func (u unionFind) find(i int) int {
	for u[i] != i {
		u[i] = u[u[i]]
		i = u[i]
	}
	return i
}

func (u unionFind) union(i, j int) {
	u[u.find(i)] = u.find(j)
}

func (u unionFind) count() int {
	n := 0
	for i := range u {
		if u.find(i) == i {
			n++
		}
	}
	return n
}
