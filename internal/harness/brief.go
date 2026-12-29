// Package harness provides zero-LLM evidence briefing and deterministic
// write-back verification gates for external research agents.
package harness

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/brain"
	"web-crawler/internal/facts"
	"web-crawler/internal/knowledge"
	"web-crawler/internal/retrieval"

	"github.com/google/uuid"
)

var (
	ErrInvalid     = errors.New("invalid harness request")
	ErrNotFound    = errors.New("target not found")
	ErrUnavailable = errors.New("harness service unavailable")
)

const (
	defaultBriefLimit = 10
	maxBriefLimit     = 50

	// Below these a reranked page is unrelated. Rerankers score in logits (say,
	// relevant 1 to 3, unrelated under -3) or in probabilities.
	weakLogit       = 0
	weakProbability = 0.15

	// Fused: a rank says nothing of relevance, as something is always first. What
	// tells is both searches finding one page. The best page of a single list
	// scores 1/61; this asks for both lists, around their first twenty.
	rrfK           = 60
	weakFusedScore = 2.0 / (rrfK + 20)
)

// BriefRequest scopes and limits an evidence brief over indexed knowledge.
type BriefRequest struct {
	Query       string   `json:"query"`
	IncludeTags []string `json:"include_tags,omitempty"`
	ExcludeTags []string `json:"exclude_tags,omitempty"`
	MatchMode   string   `json:"match_mode,omitempty"`
	LabID       string   `json:"lab_id,omitempty"`
	Limit       int      `json:"limit,omitempty"`
}

// BriefSnippet is one ranked excerpt from an indexed page.
type BriefSnippet struct {
	URL         string     `json:"url"`
	Title       string     `json:"title"`
	Domain      string     `json:"domain"`
	Text        string     `json:"text"`
	Score       float64    `json:"score"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
}

// BriefFact is a verified claim from the fact ledger resting on a verbatim quote.
type BriefFact struct {
	ID               string `json:"id"`
	URL              string `json:"url"`
	Claim            string `json:"claim"`
	About            string `json:"about,omitempty"`
	Quote            string `json:"quote"`
	IndependentCount int    `json:"independent_count"`
	Contradicted     bool   `json:"contradicted,omitempty"`
}

// BriefConflict pairs two contradicting facts across distinct indexed sources.
type BriefConflict struct {
	ClaimA     string  `json:"claim_a"`
	QuoteA     string  `json:"quote_a"`
	URLA       string  `json:"url_a"`
	ClaimB     string  `json:"claim_b"`
	QuoteB     string  `json:"quote_b"`
	URLB       string  `json:"url_b"`
	Similarity float64 `json:"similarity,omitempty"`
}

// Brief is a structured, zero-LLM evidence package for an external agent.
// Leads stand apart from the evidence: they may shape a query, never be cited.
type Brief struct {
	Query           string          `json:"query"`
	ScopeSummary    string          `json:"scope_summary"`
	ResolvedSources int             `json:"resolved_sources"`
	Snippets        []BriefSnippet  `json:"snippets"`
	Facts           []BriefFact     `json:"facts"`
	Conflicts       []BriefConflict `json:"conflicts"`
	WeakMatch       bool            `json:"weak_match"`
	NeedsWebLookup  bool            `json:"needs_web_lookup"`
	SuggestedTags   []string        `json:"suggested_tags,omitempty"`
	GeneratedAt     time.Time       `json:"generated_at"`

	Leads *knowledge.Leads `json:"leads,omitempty"`
}

// BrainResolver resolves tri-state topic and tag scopes for a user.
// *brain.Service satisfies this interface directly.
type BrainResolver interface {
	Resolve(ctx context.Context, ownerID string, filter brain.ScopeFilter) (brain.ScopeResolution, error)
}

// Searcher executes hybrid retrieval over indexed pages.
// *retrieval.Retriever satisfies this interface directly.
type Searcher interface {
	Search(ctx context.Context, req retrieval.Request) ([]retrieval.Result, error)
}

// FactReader loads live verified facts and contradiction links for page URLs.
// *facts.PostgresStore and *facts.AnswerLedger satisfy this interface directly.
type FactReader interface {
	PageFacts(ctx context.Context, ownerID string, urls, among []string) ([]facts.LabFact, error)
}

// FactContradiction pairs a retrieved fact ID with an opposing live fact.
type FactContradiction struct {
	FactID   string
	Opposing facts.LabFact
}

// ConflictLookup resolves live opposing facts linked by contradiction edges,
// including claims whose pages were not in the top-N retrieved snippets.
type ConflictLookup interface {
	ContradictionsForFacts(ctx context.Context, userID string, factIDs, scopeURLs []string) ([]FactContradiction, error)
}

// DateReader looks up publication timestamps for page URLs.
// *pages.Dates satisfies this interface directly.
type DateReader interface {
	Published(ctx context.Context, urls []string) (map[string]time.Time, error)
}

// LeadSource finds what the knowledge graph holds near a question.
// *knowledge.Service satisfies this interface directly.
type LeadSource interface {
	Leads(ctx context.Context, ownerID string, req knowledge.LeadsRequest) (knowledge.Leads, error)
}

// BriefOption configures optional dependencies on BriefService.
type BriefOption func(*BriefService)

func WithBrain(b BrainResolver) BriefOption {
	return func(s *BriefService) { s.brain = b }
}

func WithFacts(f FactReader) BriefOption {
	return func(s *BriefService) { s.facts = f }
}

func WithConflictLookup(c ConflictLookup) BriefOption {
	return func(s *BriefService) { s.conflicts = c }
}

func WithDates(d DateReader) BriefOption {
	return func(s *BriefService) { s.dates = d }
}

func WithLeads(l LeadSource) BriefOption {
	return func(s *BriefService) { s.leads = l }
}

// WithWeakScoreFloor replaces the calibrated floors, for a searcher whose scores
// are on a scale of their own.
func WithWeakScoreFloor(floor float64) BriefOption {
	return func(s *BriefService) {
		if floor >= 0 {
			s.weakScoreFloor = &floor
		}
	}
}

func WithBriefClock(now func() time.Time) BriefOption {
	return func(s *BriefService) {
		if now != nil {
			s.now = now
		}
	}
}

// BriefService builds deterministic evidence briefs by composing scope
// resolution, hybrid retrieval, and verified fact ledger reads.
type BriefService struct {
	brain          BrainResolver
	searcher       Searcher
	facts          FactReader
	conflicts      ConflictLookup
	dates          DateReader
	leads          LeadSource
	weakScoreFloor *float64
	now            func() time.Time
}

func NewBriefService(searcher Searcher, opts ...BriefOption) *BriefService {
	svc := &BriefService{
		searcher: searcher,
		now:      time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	return svc
}

// BuildBrief composes scope resolution, hybrid retrieval, verified facts,
// contradiction extraction, and deterministic gap detection. It never triggers
// web fetches.
func (s *BriefService) BuildBrief(ctx context.Context, userID string, req BriefRequest) (Brief, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return Brief{}, fmt.Errorf("%w: user_id is required", ErrInvalid)
	}

	query := strings.TrimSpace(req.Query)
	if query == "" {
		return Brief{}, fmt.Errorf("%w: query is required", ErrInvalid)
	}

	limit := req.Limit
	if limit == 0 {
		limit = defaultBriefLimit
	}
	if limit < 1 || limit > maxBriefLimit {
		return Brief{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalid, maxBriefLimit)
	}

	if err := brain.ValidateMatch(req.MatchMode); err != nil {
		return Brief{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	var includeLabs []uuid.UUID
	if rawLab := strings.TrimSpace(req.LabID); rawLab != "" {
		id, err := uuid.Parse(rawLab)
		if err != nil || id == uuid.Nil {
			return Brief{}, fmt.Errorf("%w: invalid lab_id", ErrInvalid)
		}
		includeLabs = []uuid.UUID{id}
	}

	generatedAt := s.now().UTC()
	brief := Brief{
		Query:        query,
		ScopeSummary: "All indexed sources",
		Snippets:     []BriefSnippet{},
		Facts:        []BriefFact{},
		Conflicts:    []BriefConflict{},
		GeneratedAt:  generatedAt,
	}

	var (
		scopedURLs []string
		amongURLs  []string
		scoped     bool
	)

	if s.brain != nil {
		filter := brain.ScopeFilter{
			Include:     includeLabs,
			IncludeTags: req.IncludeTags,
			ExcludeTags: req.ExcludeTags,
			Match:       req.MatchMode,
		}

		res, err := s.brain.Resolve(ctx, userID, filter)
		if err != nil {
			if errors.Is(err, brain.ErrNotFound) {
				return Brief{}, ErrNotFound
			}
			if errors.Is(err, brain.ErrInvalid) {
				return Brief{}, fmt.Errorf("%w: %v", ErrInvalid, err)
			}
			return Brief{}, err
		}

		brief.ScopeSummary = res.Summary
		brief.ResolvedSources = res.MatchingPages
		scoped = res.Scoped
		amongURLs = res.PageURLs

		if brief.Leads, err = s.briefLeads(ctx, userID, query, req, res); err != nil {
			return Brief{}, err
		}

		if scoped {
			scopedURLs = res.PageURLs
			if len(scopedURLs) == 0 {
				brief.WeakMatch = true
				brief.NeedsWebLookup = true
				brief.SuggestedTags = suggestQueryTags(query, req.IncludeTags)
				return brief, nil
			}
		}
	} else if len(includeLabs) > 0 || len(req.IncludeTags) > 0 || len(req.ExcludeTags) > 0 {
		return Brief{}, fmt.Errorf("%w: scope filtering requires brain service", ErrUnavailable)
	}

	if s.searcher == nil {
		return Brief{}, fmt.Errorf("%w: searcher is not configured", ErrUnavailable)
	}

	if s.brain == nil {
		var err error
		if brief.Leads, err = s.briefLeads(ctx, userID, query, req, brain.ScopeResolution{}); err != nil {
			return Brief{}, err
		}
	}

	results, err := s.searcher.Search(ctx, retrieval.Request{
		Query: query,
		Limit: limit,
		URLs:  scopedURLs,
		Mode:  retrieval.ModeHybrid,
	})
	if err != nil {
		return Brief{}, err
	}

	snippetURLs := make([]string, 0, len(results))
	seenURL := make(map[string]struct{}, len(results))
	brief.Snippets = make([]BriefSnippet, 0, len(results))

	for _, r := range results {
		brief.Snippets = append(brief.Snippets, BriefSnippet{
			URL:    r.URL,
			Title:  r.Title,
			Domain: domainOf(r.Host, r.URL),
			Text:   r.Snippet,
			Score:  effectiveScore(r),
		})

		if r.URL != "" {
			if _, ok := seenURL[r.URL]; !ok {
				seenURL[r.URL] = struct{}{}
				snippetURLs = append(snippetURLs, r.URL)
			}
		}
	}

	if !scoped && brief.ResolvedSources == 0 {
		brief.ResolvedSources = len(snippetURLs)
	}

	if s.dates != nil && len(snippetURLs) > 0 {
		if pubDates, err := s.dates.Published(ctx, snippetURLs); err == nil {
			for i := range brief.Snippets {
				if t, ok := pubDates[brief.Snippets[i].URL]; ok && !t.IsZero() {
					ts := t.UTC()
					brief.Snippets[i].PublishedAt = &ts
				}
			}
		}
	}

	if s.facts != nil && len(snippetURLs) > 0 {
		compareAmong := snippetURLs
		if len(amongURLs) > len(compareAmong) {
			compareAmong = amongURLs
		}

		pageFacts, err := s.facts.PageFacts(ctx, userID, snippetURLs, compareAmong)
		if err != nil {
			return Brief{}, err
		}

		opposing := make(map[string]facts.LabFact)
		liveIDs := make([]string, 0, len(pageFacts))
		inPageFacts := make(map[string]struct{}, len(pageFacts))
		for _, f := range pageFacts {
			if f.Stale {
				continue
			}
			liveIDs = append(liveIDs, f.ID)
			inPageFacts[f.ID] = struct{}{}
		}

		if s.conflicts != nil && len(liveIDs) > 0 {
			pairs, err := s.conflicts.ContradictionsForFacts(ctx, userID, liveIDs, scopedURLs)
			if err != nil {
				return Brief{}, err
			}
			byIdx := make(map[string]int, len(pageFacts))
			for i, f := range pageFacts {
				if !f.Stale {
					byIdx[f.ID] = i
				}
			}
			for _, p := range pairs {
				if p.Opposing.Stale || p.Opposing.ID == "" || p.Opposing.ID == p.FactID {
					continue
				}
				opposing[p.Opposing.ID] = p.Opposing
				if idx, ok := byIdx[p.FactID]; ok && !slices.Contains(pageFacts[idx].Contested, p.Opposing.ID) {
					pageFacts[idx].Contested = append(pageFacts[idx].Contested, p.Opposing.ID)
				}
			}
		}

		// Resolve any contested IDs whose opposing page was outside top-N snippets.
		hasMissing := false
		for _, f := range pageFacts {
			if f.Stale {
				continue
			}
			for _, otherID := range f.Contested {
				if otherID == f.ID {
					continue
				}
				if _, ok := inPageFacts[otherID]; !ok {
					if _, ok2 := opposing[otherID]; !ok2 {
						hasMissing = true
						break
					}
				}
			}
			if hasMissing {
				break
			}
		}

		if hasMissing && len(compareAmong) > len(snippetURLs) {
			offSnippetURLs := make([]string, 0, len(compareAmong)-len(snippetURLs))
			for _, u := range compareAmong {
				if _, ok := seenURL[u]; !ok {
					offSnippetURLs = append(offSnippetURLs, u)
				}
			}
			if len(offSnippetURLs) > 0 {
				extraFacts, err := s.facts.PageFacts(ctx, userID, offSnippetURLs, compareAmong)
				if err != nil {
					return Brief{}, err
				}
				for _, ef := range extraFacts {
					if !ef.Stale {
						opposing[ef.ID] = ef
					}
				}
			}
		}

		brief.Facts, brief.Conflicts = mapBriefFactsAndConflicts(pageFacts, opposing)
	}

	if s.weakMatch(query, results) {
		brief.WeakMatch = true
		brief.NeedsWebLookup = true
		brief.SuggestedTags = suggestQueryTags(query, req.IncludeTags)
	}

	return brief, nil
}

// briefLeads is nil without a knowledge graph, or when it cannot be read: the
// evidence stands without them.
func (s *BriefService) briefLeads(ctx context.Context, userID, query string, req BriefRequest, scope brain.ScopeResolution) (*knowledge.Leads, error) {
	if s.leads == nil {
		return nil, nil
	}

	leadsReq := knowledge.LeadsRequest{
		Query: query, IncludeTags: req.IncludeTags, ExcludeTags: req.ExcludeTags,
		MatchAll: brain.NormalizeMatch(req.MatchMode) == brain.MatchAll, PageURLs: scope.PageURLs, ExcludedURLs: scope.ExcludedURLs,
	}
	if id, err := uuid.Parse(strings.TrimSpace(req.LabID)); err == nil {
		leadsReq.TopicIDs = []string{id.String()}
	}

	leads, err := s.leads.Leads(ctx, userID, leadsReq)
	if err != nil {
		return nil, ctx.Err()
	}
	return &leads, nil
}

// weakMatch says whether nothing found looks relevant. Only the top results are
// reranked and the two scales do not compare, so once any is, those decide.
func (s *BriefService) weakMatch(query string, results []retrieval.Result) bool {
	if s.weakScoreFloor != nil {
		return !slices.ContainsFunc(results, func(r retrieval.Result) bool { return effectiveScore(r) >= *s.weakScoreFloor })
	}

	reranked, floor := false, weakProbability
	for _, r := range results {
		if r.Rerank != nil {
			reranked = true
			if r.Rerank.Score < 0 || r.Rerank.Score > 1 {
				floor = weakLogit
			}
		}
	}

	return !slices.ContainsFunc(results, func(r retrieval.Result) bool {
		if reranked {
			return r.Rerank != nil && r.Rerank.Score >= floor
		}
		return fusedScore(r) >= weakFusedScore || foundAcrossScripts(query, r)
	})
}

// fusedScore is worked out anew from the ranks of a page both searches found:
// the retriever's own may use another k, or add the link graph.
func fusedScore(r retrieval.Result) float64 {
	if r.Dense == nil || r.BM25 == nil {
		return r.Score
	}
	return 1/float64(rrfK+r.Dense.Rank) + 1/float64(rrfK+r.BM25.Rank)
}

// foundAcrossScripts spares the page nearest in meaning when it is in another
// script than the query, where the word search has nothing to match.
func foundAcrossScripts(query string, r retrieval.Result) bool {
	return r.Dense != nil && r.Dense.Rank == 1 && answer.CrossScript(query, r.Title+" "+r.Snippet)
}

func effectiveScore(r retrieval.Result) float64 {
	if r.Rerank != nil {
		return r.Rerank.Score
	}
	return r.Score
}

func domainOf(host, rawURL string) string {
	host = strings.TrimSpace(host)
	if host != "" {
		return strings.ToLower(host)
	}
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.Hostname() != "" {
		return strings.ToLower(u.Hostname())
	}
	return ""
}

func mapBriefFactsAndConflicts(list []facts.LabFact, opposing map[string]facts.LabFact) ([]BriefFact, []BriefConflict) {
	if len(list) == 0 {
		return []BriefFact{}, []BriefConflict{}
	}

	byID := make(map[string]facts.LabFact, len(list))
	outFacts := make([]BriefFact, 0, len(list))
	for _, f := range list {
		if f.Stale {
			continue
		}
		byID[f.ID] = f
		agree := f.Agree
		if agree < 1 {
			agree = 1
		}
		outFacts = append(outFacts, BriefFact{
			ID:               f.ID,
			URL:              f.URL,
			Claim:            f.Claim,
			About:            f.About,
			Quote:            f.Quote,
			IndependentCount: agree,
			Contradicted:     len(f.Contested) > 0,
		})
	}

	seenPairs := make(map[[2]string]struct{})
	conflicts := []BriefConflict{}
	for _, f := range list {
		if f.Stale || len(f.Contested) == 0 {
			continue
		}
		for _, otherID := range f.Contested {
			other, ok := byID[otherID]
			if !ok {
				other, ok = opposing[otherID]
			}
			if !ok || other.ID == f.ID || other.Stale {
				continue
			}
			key := [2]string{f.ID, other.ID}
			if key[0] > key[1] {
				key[0], key[1] = key[1], key[0]
			}
			if _, dup := seenPairs[key]; dup {
				continue
			}
			seenPairs[key] = struct{}{}

			conflicts = append(conflicts, BriefConflict{
				ClaimA: f.Claim,
				QuoteA: f.Quote,
				URLA:   f.URL,
				ClaimB: other.Claim,
				QuoteB: other.Quote,
				URLB:   other.URL,
			})
		}
	}

	return outFacts, conflicts
}

func suggestQueryTags(query string, existing []string) []string {
	raw := brain.ComputePageTags("", query, nil)
	if len(raw) == 0 {
		return nil
	}
	exclude := brain.NormalizeTags(existing)
	out := make([]string, 0, len(raw))
	for _, tag := range raw {
		if !slices.Contains(exclude, tag) {
			out = append(out, tag)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
