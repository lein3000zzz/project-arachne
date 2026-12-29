package knowledge

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
)

// LeadsNotice goes with every block of leads, wherever it is read.
const LeadsNotice = "Leads are background from the user's own knowledge graph, not evidence. They are NOT citable: " +
	"let them shape queries and scope, then state and cite only what retrieved snippets and facts say. " +
	"Concepts by user_note are unverified personal notes."

const (
	caveatNote  = "unverified personal note: may shape queries and scope, never evidence"
	caveatStale = "none of its evidence is still indexed"

	defaultLeadConcepts  = 8
	defaultLeadBridges   = 5
	defaultLeadQuestions = 5
	leadSummaryRunes     = 280
	// Pointers listed for one concept; the concept itself has them all.
	maxLeadPointers = 20
	// Bridges are looked for from the nearest concepts alone.
	maxBridgeEnds = 40
)

// LeadsRequest scopes leads the way a brief or a thread is scoped.
type LeadsRequest struct {
	Query       string
	TopicIDs    []string
	IncludeTags []string
	ExcludeTags []string
	MatchAll    bool
	// The pages the scope resolved to, and those it leaves out.
	PageURLs     []string
	ExcludedURLs []string
	// Leave out what is in scope but has nothing to do with the query.
	MatchedOnly bool
	// Zero takes the default.
	MaxConcepts  int
	MaxBridges   int
	MaxQuestions int
}

// Leads is what the knowledge graph holds near a question. Citable is always
// false, and spelled out for agents to read.
type Leads struct {
	Citable       bool           `json:"citable"`
	Notice        string         `json:"notice"`
	Concepts      []LeadConcept  `json:"concepts"`
	HiddenBridges []LeadBridge   `json:"hidden_bridges"`
	OpenQuestions []LeadQuestion `json:"open_questions"`
}

// LeadConcept points to the evidence behind a concept: the facts and pages may
// be read and cited, the concept may not.
type LeadConcept struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	Kind             string   `json:"kind"`
	Summary          string   `json:"summary,omitempty"`
	Authorship       string   `json:"authorship"`
	Caveat           string   `json:"caveat,omitempty"`
	EpistemicStatus  string   `json:"epistemic_status"`
	Contested        bool     `json:"contested,omitempty"`
	IndependentTexts int      `json:"independent_texts"`
	TopicIDs         []string `json:"topic_ids"`
	FactIDs          []string `json:"fact_ids"`
	SourceURLs       []string `json:"source_urls"`
}

type LeadRef struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Authorship string   `json:"authorship"`
	TopicIDs   []string `json:"topic_ids"`
}

type LeadBridge struct {
	ConceptA LeadRef `json:"concept_a"`
	ConceptB LeadRef `json:"concept_b"`
	Via      string  `json:"via"`
	ViaKind  string  `json:"via_kind"`
	// Whose the concept in between is, when that is what links the two.
	ViaAuthorship string  `json:"via_authorship,omitempty"`
	ThemeA        string  `json:"theme_a"`
	ThemeB        string  `json:"theme_b"`
	Score         float64 `json:"score"`
	Rationale     string  `json:"rationale"`
}

type LeadQuestion struct {
	ID       string   `json:"id"`
	Question string   `json:"question"`
	Source   string   `json:"source"`
	TopicIDs []string `json:"topic_ids"`
}

func (l Leads) Empty() bool {
	return len(l.Concepts)+len(l.HiddenBridges)+len(l.OpenQuestions) == 0
}

// Leads finds the concepts, hidden bridges and open questions near a question,
// without a model. What lies in an explicit scope is near even when it shares
// no word with the query, unless MatchedOnly.
func (s *Service) Leads(ctx context.Context, ownerID string, req LeadsRequest) (Leads, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return Leads{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	leads := Leads{Notice: LeadsNotice, Concepts: []LeadConcept{}, HiddenBridges: []LeadBridge{}, OpenQuestions: []LeadQuestion{}}

	concepts, err := s.store.ListConcepts(ctx, ownerID, ListFilter{})
	if err != nil {
		return Leads{}, err
	}
	edges, err := s.store.ListEdges(ctx, ownerID)
	if err != nil {
		return Leads{}, err
	}
	themes, err := s.themeLabels(ctx, ownerID)
	if err != nil {
		return Leads{}, err
	}
	scope, err := s.leadScope(ctx, ownerID, req, themes)
	if err != nil {
		return Leads{}, err
	}
	topics := topicRefs(themes)
	input, err := s.readLedger(ctx, ownerID, concepts, edges, topics)
	if err != nil {
		return Leads{}, err
	}

	degree := make(map[string]int, len(concepts))
	for _, e := range edges {
		degree[e.FromConceptID]++
		degree[e.ToConceptID]++
	}

	pages, err := s.pagesOf(ctx, ownerID, concepts, req)
	if err != nil {
		return Leads{}, err
	}

	match := newMatcher(req.Query, concepts)
	near := make(map[string]float64)
	excluded := make(map[string]bool)
	var picked []Concept
	for _, c := range concepts {
		if scope.excludes(c.TopicIDs, c.Tags, pages(c)) {
			excluded[c.ID] = true
			continue
		}
		score := match.score(c.Title, strings.Join(c.Tags, " "), c.Summary)
		inScope := scope.includes(c.TopicIDs, c.Tags, groundedURLs(c))
		if !inScope || score == 0 && (!scope.explicit || req.MatchedOnly) {
			continue
		}
		near[c.ID] = score
		if c.Kind != KindQuestion {
			picked = append(picked, c)
		}
	}
	slices.SortFunc(picked, func(a, b Concept) int {
		return cmp.Or(
			cmp.Compare(near[b.ID], near[a.ID]),
			cmp.Compare(boolRank(restsOnEvidence(a)), boolRank(restsOnEvidence(b))),
			cmp.Compare(degree[b.ID], degree[a.ID]),
			cmp.Compare(b.IndependentTexts, a.IndependentTexts),
			cmp.Compare(a.Title, b.Title),
			cmp.Compare(a.ID, b.ID),
		)
	})
	ends := make(map[string]float64)
	for _, c := range picked[:min(len(picked), maxBridgeEnds)] {
		ends[c.ID] = near[c.ID]
	}
	picked = picked[:min(len(picked), cmp.Or(req.MaxConcepts, defaultLeadConcepts))]
	if leads.Concepts, err = s.leadConcepts(ctx, ownerID, picked); err != nil {
		return Leads{}, err
	}

	leads.HiddenBridges = leadBridges(concepts, edges, topics, ends, excluded, cmp.Or(req.MaxBridges, defaultLeadBridges))

	type scored struct {
		LeadQuestion
		score float64
	}
	var open []scored
	asked := QuestionKey(req.Query)
	for _, q := range buildLedger(input) {
		if q.Status != QuestionOpen || q.key == asked || scope.excludes(q.topicIDs, q.tags, nil) || !scope.includes(q.topicIDs, q.tags, nil) {
			continue
		}
		if slices.ContainsFunc(q.Origins, func(o QuestionOrigin) bool { return excluded[o.ConceptID] }) {
			continue
		}
		score := match.score(q.Question, "", "")
		if score == 0 && (!scope.explicit || req.MatchedOnly) {
			continue
		}
		open = append(open, scored{LeadQuestion{ID: q.ID, Question: truncateRunes(q.Question, leadSummaryRunes), Source: q.Source, TopicIDs: q.topicIDs}, score})
	}
	slices.SortStableFunc(open, func(a, b scored) int { return cmp.Compare(b.score, a.score) })
	for _, q := range open[:min(len(open), cmp.Or(req.MaxQuestions, defaultLeadQuestions))] {
		leads.OpenQuestions = append(leads.OpenQuestions, q.LeadQuestion)
	}

	return leads, nil
}

// pagesOf gives the pages a concept rests on, by itself and through its facts.
// The facts are looked up only when some page is excluded.
func (s *Service) pagesOf(ctx context.Context, ownerID string, concepts []Concept, req LeadsRequest) (func(Concept) []string, error) {
	urlOf := make(map[string]string)
	if len(req.ExcludedURLs) > 0 {
		var factIDs []string
		for _, c := range concepts {
			factIDs = append(factIDs, c.FactIDs...)
		}
		_, facts, err := s.liveEvidence(ctx, ownerID, nil, factIDs)
		if err != nil {
			return nil, err
		}
		for _, f := range facts {
			urlOf[f.ID] = f.URL
		}
	}

	return func(c Concept) []string {
		pages := slices.Clone(c.SourceURLs)
		for _, id := range c.FactIDs {
			if u, ok := urlOf[id]; ok {
				pages = append(pages, u)
			}
		}
		return pages
	}, nil
}

// leadConcepts drops pointers that went stale. A note gets none: nobody checked
// the sources it names.
func (s *Service) leadConcepts(ctx context.Context, ownerID string, picked []Concept) ([]LeadConcept, error) {
	var urls, factIDs []string
	for _, c := range picked {
		if c.Authorship != AuthorshipUserNote {
			urls, factIDs = append(urls, c.SourceURLs...), append(factIDs, c.FactIDs...)
		}
	}
	_, liveFacts, err := s.liveEvidence(ctx, ownerID, nil, factIDs)
	if err != nil {
		return nil, err
	}
	liveURLs := urls
	if s.evidence != nil && len(urls) > 0 {
		if liveURLs, err = s.evidence.IndexedPages(ctx, urls); err != nil {
			return nil, err
		}
	}
	liveIDs := make([]string, len(liveFacts))
	for i, f := range liveFacts {
		liveIDs[i] = f.ID
	}

	out := make([]LeadConcept, 0, len(picked))
	for _, c := range picked {
		lead := LeadConcept{
			ID: c.ID, Title: c.Title, Kind: c.Kind, Summary: truncateRunes(strings.Join(strings.Fields(c.Summary), " "), leadSummaryRunes),
			Authorship: c.Authorship, EpistemicStatus: c.EpistemicStatus, Contested: c.Contested || c.EpistemicStatus == StatusContested,
			IndependentTexts: c.IndependentTexts, TopicIDs: nonNilStrings(c.TopicIDs), FactIDs: []string{}, SourceURLs: []string{},
		}
		if c.Authorship == AuthorshipUserNote {
			lead.Caveat = caveatNote
		} else {
			lead.FactIDs = within(c.FactIDs, liveIDs, maxLeadPointers)
			lead.SourceURLs = within(c.SourceURLs, liveURLs, maxLeadPointers)
			if len(lead.FactIDs)+len(lead.SourceURLs) == 0 {
				lead.Caveat = caveatStale
			}
		}
		out = append(out, lead)
	}
	return out, nil
}

func leadBridges(concepts []Concept, edges []Edge, topics map[string]TopicRef, near map[string]float64, excluded map[string]bool, limit int) []LeadBridge {
	out := []LeadBridge{}
	if len(near) == 0 {
		return out
	}

	concepts = slices.DeleteFunc(slices.Clone(concepts), func(c Concept) bool { return excluded[c.ID] })
	names := make(map[string]string, len(topics))
	for id, t := range topics {
		names[id] = t.Name
	}

	bridges := discoverBridges(concepts, edges, names, 10*limit, func(id string) bool {
		_, ok := near[id]
		return ok
	})
	slices.SortStableFunc(bridges, func(a, b HiddenBridge) int {
		return cmp.Compare(near[b.ConceptA.ID]+near[b.ConceptB.ID], near[a.ConceptA.ID]+near[a.ConceptB.ID])
	})

	for _, b := range bridges[:min(len(bridges), limit)] {
		via, viaAuthorship := b.ViaSource, ""
		switch {
		case b.ViaConcept != nil:
			via, viaAuthorship = b.ViaConcept.Title, b.ViaConcept.Authorship
		case len(b.SharedTags) > 0:
			via = strings.Join(b.SharedTags, ", ")
		}
		out = append(out, LeadBridge{
			ConceptA: leadRef(b.ConceptA), ConceptB: leadRef(b.ConceptB), Via: via, ViaKind: b.ViaKind, ViaAuthorship: viaAuthorship,
			ThemeA: b.ThemeA, ThemeB: b.ThemeB, Score: b.Score, Rationale: b.Rationale,
		})
	}
	return out
}

func leadRef(c ConceptSummary) LeadRef {
	return LeadRef{ID: c.ID, Title: c.Title, Authorship: c.Authorship, TopicIDs: c.TopicIDs}
}

// liveEvidence says which pages and facts still hold. Without an evidence
// source, pages are taken on trust.
func (s *Service) liveEvidence(ctx context.Context, ownerID string, urls, factIDs []string) ([]string, []LiveFact, error) {
	if len(urls)+len(factIDs) == 0 {
		return nil, nil, nil
	}
	if s.evidence != nil {
		return s.evidence.LiveEvidence(ctx, ownerID, urls, factIDs)
	}
	found, err := s.store.FactsByIDs(ctx, ownerID, factIDs)
	if err != nil {
		return nil, nil, err
	}
	facts := make([]LiveFact, len(found))
	for i, f := range found {
		facts[i] = LiveFact{ID: f.ID, URL: f.URL}
	}
	return urls, facts, nil
}

func groundedURLs(c Concept) []string {
	if c.Authorship == AuthorshipUserNote {
		return nil
	}
	return c.SourceURLs
}

// within lists the items of a that b has, up to limit.
func within(a, b []string, limit int) []string {
	out := []string{}
	for _, item := range a {
		if len(out) < limit && slices.Contains(b, item) {
			out = append(out, item)
		}
	}
	return out
}

// leadScope decides what is in scope by the rules of brain.ResolveScopeWithTags:
// a topic covers the themes nested in it, a topic's tags are its concepts' too,
// and exclusions win.
type leadScope struct {
	explicit bool
	matchAll bool
	// One set of topics for each topic included, nested themes with it.
	topics  []map[string]struct{}
	include []string
	exclude []string
	tagsOf  map[string][]string
	pages   map[string]struct{}
	without map[string]struct{}
}

func (s *Service) leadScope(ctx context.Context, ownerID string, req LeadsRequest, themes []ThemeRecord) (leadScope, error) {
	scope := leadScope{
		matchAll: req.MatchAll, include: normalizeTags(req.IncludeTags), exclude: normalizeTags(req.ExcludeTags),
		tagsOf: make(map[string][]string, len(themes)), pages: make(map[string]struct{}, len(req.PageURLs)),
		without: make(map[string]struct{}, len(req.ExcludedURLs)),
	}
	for _, u := range req.ExcludedURLs {
		scope.without[u] = struct{}{}
	}
	for _, t := range themes {
		scope.tagsOf[t.ID] = normalizeTags(t.Tags)
	}
	for _, id := range normalizeStrings(req.TopicIDs) {
		nested, err := s.withNested(ctx, ownerID, []string{id})
		if err != nil {
			return leadScope{}, err
		}
		scope.topics = append(scope.topics, nested)
	}
	scope.explicit = len(scope.topics)+len(scope.include) > 0
	if scope.explicit {
		for _, u := range req.PageURLs {
			scope.pages[u] = struct{}{}
		}
	}
	return scope, nil
}

func (sc leadScope) includes(topicIDs, tags, pages []string) bool {
	if !sc.explicit || holdsAny(sc.pages, pages) {
		return true
	}

	hits := 0
	for _, set := range sc.topics {
		if holdsAny(set, topicIDs) {
			hits++
		}
	}
	for _, tag := range sc.include {
		if sc.tagged(tag, topicIDs, tags) {
			hits++
		}
	}
	if sc.matchAll {
		return hits == len(sc.topics)+len(sc.include)
	}
	return hits > 0
}

func (sc leadScope) excludes(topicIDs, tags, pages []string) bool {
	return holdsAny(sc.without, pages) || slices.ContainsFunc(sc.exclude, func(tag string) bool { return sc.tagged(tag, topicIDs, tags) })
}

func (sc leadScope) tagged(tag string, topicIDs, tags []string) bool {
	return slices.Contains(tags, tag) || slices.ContainsFunc(topicIDs, func(id string) bool { return slices.Contains(sc.tagsOf[id], tag) })
}

// matcher scores text by the words it shares with a query, rare words first.
type matcher struct {
	weight map[string]float64
}

func newMatcher(query string, concepts []Concept) matcher {
	m := matcher{weight: make(map[string]float64)}
	terms := leadTerms(query)
	if len(terms) == 0 {
		return m
	}

	seenIn := make(map[string]int, len(terms))
	for _, c := range concepts {
		for term := range leadTerms(c.Title + " " + strings.Join(c.Tags, " ") + " " + c.Summary) {
			seenIn[term]++
		}
	}
	for term := range terms {
		m.weight[term] = math.Log(1 + float64(len(concepts)+1)/float64(seenIn[term]+1))
	}
	return m
}

// score is zero when only the body matches, and by a single word: that much any
// two texts in one field share.
func (m matcher) score(title, tags, body string) float64 {
	if len(m.weight) == 0 {
		return 0
	}

	inTitle, inTags, inBody := leadTerms(title), leadTerms(tags), leadTerms(body)
	var total float64
	named, mentioned := 0, 0
	for term, weight := range m.weight {
		if _, ok := inTitle[term]; ok {
			total += 3 * weight
			named++
		} else if _, ok := inTags[term]; ok {
			total += 2 * weight
			named++
		} else if _, ok := inBody[term]; ok {
			total += weight
			mentioned++
		}
	}
	if named == 0 && mentioned < 2 {
		return 0
	}
	return round2(total)
}

// Short function words; the longer ones are among genericBridgeTokens.
var shortStopWords = map[string]struct{}{
	"all": {}, "and": {}, "any": {}, "are": {}, "but": {}, "can": {}, "did": {}, "for": {}, "get": {}, "had": {}, "has": {},
	"how": {}, "its": {}, "may": {}, "not": {}, "one": {}, "our": {}, "out": {}, "per": {}, "the": {}, "two": {}, "use": {},
	"was": {}, "way": {}, "who": {}, "why": {}, "you": {},
	"где": {}, "кто": {}, "нет": {}, "она": {}, "они": {}, "оно": {}, "про": {}, "чья": {}, "чей": {}, "был": {}, "его": {}, "них": {},
}

// leadTerms cuts words to their first letters: crude, but it meets both English
// suffixes and Russian endings.
func leadTerms(text string) map[string]struct{} {
	out := make(map[string]struct{})
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for _, w := range words {
		_, short := shortStopWords[w]
		_, generic := genericBridgeTokens[w]
		r := []rune(w)
		if short || generic || len(r) < 3 {
			continue
		}
		out[string(r[:min(len(r), 5)])] = struct{}{}
	}
	return out
}
