package diagnostics

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/copies"
	"web-crawler/internal/hypotheses"
)

var (
	ErrNotFound = errors.New("claim or source not found in lab")
	ErrInvalid  = errors.New("invalid diagnostics request")
)

const (
	minLangLetters     = 4
	reprintSentences   = 3
	maxTopDomains      = 8
	relationSame       = "same"
	relationContradict = "contradict"
)

// PageRecord is a lab page joined with its review-gate metadata and MinHash sketch.
type PageRecord struct {
	ID               string
	URL              string
	Host             string
	Title            string
	Status           int
	PublishedAt      *time.Time
	FetchedAt        *time.Time
	ReviewDecision   string
	ReviewReasons    []string
	ReviewHash       string
	ReviewUnreviewed bool
	Sketch           copies.Sketch
}

// FactRecord is a single fact extracted from a lab page.
type FactRecord struct {
	ID        string
	URL       string
	Claim     string
	About     string
	Quote     string
	Ordinal   int
	CreatedAt time.Time
	Stale     bool
}

// FactLinkRecord is a pairwise comparison edge between two facts.
type FactLinkRecord struct {
	A        string
	B        string
	Relation string
}

// HypothesisRecord is a lab hypothesis and its evaluated evidence dossier, if any.
type HypothesisRecord struct {
	ID        string
	Statement string
	Status    string
	Dossier   *hypotheses.Dossier
}

// ArtifactSourceRef is a numbered source entry recorded in an artifact version.
type ArtifactSourceRef struct {
	N     int    `json:"n"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

// ArtifactClaimRef is a cited sentence inside an artifact section.
type ArtifactClaimRef struct {
	Text    string `json:"text"`
	Sources []int  `json:"sources"`
}

// ArtifactSectionRef is a section inside an artifact version.
type ArtifactSectionRef struct {
	Heading string             `json:"heading"`
	Claims  []ArtifactClaimRef `json:"claims"`
}

// ArtifactVersionRecord is a non-failed version of an artifact in the lab.
type ArtifactVersionRecord struct {
	ArtifactID string
	Title      string
	Kind       string
	Version    int
	Status     string
	Sources    []ArtifactSourceRef
	Sections   []ArtifactSectionRef
}

// LabSnapshot holds all persisted lab records needed for health, fragility, and provenance.
type LabSnapshot struct {
	Pages      []PageRecord
	Facts      []FactRecord
	FactLinks  []FactLinkRecord
	Hypotheses []HypothesisRecord
	Artifacts  []ArtifactVersionRecord
}

// DomainDiversity summarizes domain concentration and information-theoretic spread.
type DomainDiversity struct {
	UniqueDomains    int           `json:"unique_domains"`
	ShannonEntropy   float64       `json:"shannon_entropy"`
	Evenness         float64       `json:"evenness"`
	EffectiveDomains float64       `json:"effective_domains"`
	Gini             float64       `json:"gini"`
	Top1Share        float64       `json:"top1_share"`
	Top3Share        float64       `json:"top3_share"`
	TopDomains       []BucketCount `json:"top_domains"`
}

// LanguageDiversity summarizes script/language distribution across the lab corpus.
type LanguageDiversity struct {
	UniqueLanguages int           `json:"unique_languages"`
	ShannonEntropy  float64       `json:"shannon_entropy"`
	Evenness        float64       `json:"evenness"`
	Breakdown       []BucketCount `json:"breakdown"`
}

// YearCount is the number of active pages published in a calendar year.
type YearCount struct {
	Year  int `json:"year"`
	Count int `json:"count"`
}

// TemporalHealth summarizes publication date coverage and age distribution.
type TemporalHealth struct {
	DatedPages    int         `json:"dated_pages"`
	UndatedPages  int         `json:"undated_pages"`
	UndatedShare  float64     `json:"undated_share"`
	OldestYear    int         `json:"oldest_year,omitempty"`
	NewestYear    int         `json:"newest_year,omitempty"`
	MedianYear    int         `json:"median_year,omitempty"`
	YearHistogram []YearCount `json:"year_histogram"`
}

// ReviewAudit summarizes page review-gate outcomes.
type ReviewAudit struct {
	Kept             int           `json:"kept"`
	Rejected         int           `json:"rejected"`
	Unreviewed       int           `json:"unreviewed,omitempty"`
	RejectedByReason []BucketCount `json:"rejected_by_reason"`
}

// HealthWarning is an actionable corpus health finding.
type HealthWarning struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Action   string `json:"action"`
}

// CorpusHealth is the complete corpus health scorecard for a lab.
type CorpusHealth struct {
	TotalPages          int               `json:"total_pages"`
	IndependentTexts    int               `json:"independent_texts"`
	CopyInflationRatio  float64           `json:"copy_inflation_ratio"`
	TotalClaims         int               `json:"total_claims"`
	SingleSourceClaims  int               `json:"single_source_claims"`
	ContestedClaims     int               `json:"contested_claims"`
	CrossLanguageClaims int               `json:"cross_language_claims"`
	DomainDiversity     DomainDiversity   `json:"domain_diversity"`
	LanguageDiversity   LanguageDiversity `json:"language_diversity"`
	Temporal            TemporalHealth    `json:"temporal"`
	ReviewAudit         ReviewAudit       `json:"review_audit"`
	Warnings            []HealthWarning   `json:"warnings"`
}

// HealthReport bundles corpus health and source fragility for the HTTP API.
type HealthReport struct {
	Health    CorpusHealth    `json:"health"`
	Fragility FragilityReport `json:"fragility"`
}

// DetectLanguage classifies text into "en", "ru", "other", or "" if too short.
func DetectLanguage(text string) string {
	var letters, cyrillic, latin int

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
		}
	}

	if letters < minLangLetters {
		return ""
	}

	// Technical Russian prose often mixes in Latin identifiers.
	if cyrillic*10 >= letters*3 {
		return "ru"
	}

	if latin*2 >= letters {
		return "en"
	}

	return "other"
}

// ComputeHealth computes the CorpusHealth scorecard from a lab snapshot.
func ComputeHealth(snap LabSnapshot) CorpusHealth {
	return computeHealthFrom(analyzeLab(snap))
}

func computeHealthFrom(a *labAnalysis) CorpusHealth {
	h := CorpusHealth{
		DomainDiversity:   DomainDiversity{TopDomains: []BucketCount{}},
		LanguageDiversity: LanguageDiversity{Breakdown: []BucketCount{}},
		Temporal:          TemporalHealth{YearHistogram: []YearCount{}},
		ReviewAudit:       ReviewAudit{RejectedByReason: []BucketCount{}},
		Warnings:          []HealthWarning{},
	}

	rejectedReasons := map[string]int{}
	for _, p := range a.snap.Pages {
		switch p.ReviewDecision {
		case "skip":
			h.ReviewAudit.Rejected++
			if len(p.ReviewReasons) == 0 {
				rejectedReasons["unspecified"]++
			} else {
				for _, r := range p.ReviewReasons {
					reason := strings.TrimSpace(r)
					if reason == "" {
						reason = "unspecified"
					}
					rejectedReasons[reason]++
				}
			}
		case "index":
			h.ReviewAudit.Kept++
		default:
			h.ReviewAudit.Unreviewed++
		}
	}
	h.ReviewAudit.RejectedByReason = topBuckets(rejectedReasons, 0)

	h.TotalPages = len(a.activePages)

	activeClusters := map[int]bool{}
	domainCounts := map[string]int{}
	langCounts := map[string]int{}
	yearCounts := map[int]int{}
	var years []int

	for _, p := range a.activePages {
		activeClusters[a.urlCluster[p.URL]] = true

		domain := normalizeDomain(p.Host, p.URL)
		if domain != "" {
			domainCounts[domain]++
		}

		if p.PublishedAt != nil && !p.PublishedAt.IsZero() {
			h.Temporal.DatedPages++
			y := p.PublishedAt.UTC().Year()
			years = append(years, y)
			yearCounts[y]++
		} else {
			h.Temporal.UndatedPages++
		}

		if lang := pageLanguage(p, a.factsByURL[p.URL]); lang != "" {
			langCounts[lang]++
		}
	}

	// Fallback when a snapshot contains facts without corresponding page rows.
	if len(langCounts) == 0 {
		for _, f := range a.snap.Facts {
			if f.Stale {
				continue
			}
			if lang := factLanguage(f); lang != "" {
				langCounts[lang]++
			}
		}
	}

	h.IndependentTexts = len(activeClusters)
	if h.IndependentTexts > 0 {
		h.CopyInflationRatio = float64(h.TotalPages) / float64(h.IndependentTexts)
	}

	h.DomainDiversity = DomainDiversity{
		UniqueDomains:    len(domainCounts),
		ShannonEntropy:   ShannonEntropy(domainCounts),
		Evenness:         NormalizedEvenness(domainCounts),
		EffectiveDomains: EffectiveCount(domainCounts),
		Gini:             GiniCoefficient(domainCounts),
		Top1Share:        TopShare(domainCounts, 1),
		Top3Share:        TopShare(domainCounts, 3),
		TopDomains:       topBuckets(domainCounts, maxTopDomains),
	}

	h.LanguageDiversity = LanguageDiversity{
		UniqueLanguages: len(langCounts),
		ShannonEntropy:  ShannonEntropy(langCounts),
		Evenness:        NormalizedEvenness(langCounts),
		Breakdown:       topBuckets(langCounts, 0),
	}

	if h.TotalPages > 0 {
		h.Temporal.UndatedShare = float64(h.Temporal.UndatedPages) / float64(h.TotalPages)
	}
	if len(years) > 0 {
		slices.Sort(years)
		h.Temporal.OldestYear = years[0]
		h.Temporal.NewestYear = years[len(years)-1]
		h.Temporal.MedianYear = medianInt(years)

		hist := make([]YearCount, 0, len(yearCounts))
		for y, c := range yearCounts {
			hist = append(hist, YearCount{Year: y, Count: c})
		}
		slices.SortFunc(hist, func(x, y YearCount) int { return cmp.Compare(x.Year, y.Year) })
		h.Temporal.YearHistogram = hist
	}

	h.TotalClaims = len(a.claims)
	for _, g := range a.claims {
		if g.IndependentTexts == 1 {
			h.SingleSourceClaims++
		}
		if g.Contested {
			h.ContestedClaims++
		}
		if g.CrossLanguage {
			h.CrossLanguageClaims++
		}
	}

	h.Warnings = buildHealthWarnings(h)
	return h
}

func buildHealthWarnings(h CorpusHealth) []HealthWarning {
	warnings := []HealthWarning{}

	if h.TotalPages >= 3 && h.DomainDiversity.Top1Share >= 0.5 {
		top := ""
		if len(h.DomainDiversity.TopDomains) > 0 {
			top = h.DomainDiversity.TopDomains[0].Key
		}
		sev := "medium"
		if h.DomainDiversity.Top1Share >= 0.65 {
			sev = "high"
		}
		msg := fmt.Sprintf("Top domain (%s) accounts for %.0f%% of active pages.", top, h.DomainDiversity.Top1Share*100)
		if top == "" {
			msg = fmt.Sprintf("Top domain accounts for %.0f%% of active pages.", h.DomainDiversity.Top1Share*100)
		}
		warnings = append(warnings, HealthWarning{
			Code:     "domain_monopoly",
			Severity: sev,
			Message:  msg,
			Action:   "add_sources",
		})
	}

	if h.TotalPages >= 2 && h.CopyInflationRatio >= 1.5 {
		sev := "medium"
		if h.CopyInflationRatio >= 2.0 {
			sev = "high"
		}
		warnings = append(warnings, HealthWarning{
			Code:     "high_copy_inflation",
			Severity: sev,
			Message:  fmt.Sprintf("Copy inflation ratio is %.2fx (%d pages collapse to %d independent texts).", h.CopyInflationRatio, h.TotalPages, h.IndependentTexts),
			Action:   "add_sources",
		})
	}

	if h.TotalPages >= 2 && h.Temporal.UndatedShare >= 0.5 {
		warnings = append(warnings, HealthWarning{
			Code:     "high_undated_share",
			Severity: "medium",
			Message:  fmt.Sprintf("%.0f%% of active pages (%d/%d) lack a publication date.", h.Temporal.UndatedShare*100, h.Temporal.UndatedPages, h.TotalPages),
			Action:   "research_more",
		})
	}

	if h.LanguageDiversity.UniqueLanguages == 1 && h.TotalClaims >= 5 {
		lang := h.LanguageDiversity.Breakdown[0].Key
		warnings = append(warnings, HealthWarning{
			Code:     "single_language_echo",
			Severity: "low",
			Message:  fmt.Sprintf("All %d claims come from a single language (%s); cross-language corroboration is absent.", h.TotalClaims, lang),
			Action:   "research_more",
		})
	}

	if h.TotalClaims >= 3 {
		ratio := float64(h.SingleSourceClaims) / float64(h.TotalClaims)
		if ratio >= 0.6 {
			sev := "medium"
			if ratio >= 0.8 {
				sev = "high"
			}
			warnings = append(warnings, HealthWarning{
				Code:     "high_single_source_claims",
				Severity: sev,
				Message:  fmt.Sprintf("%.0f%% of claims (%d/%d) rest on a single independent text.", ratio*100, h.SingleSourceClaims, h.TotalClaims),
				Action:   "counter_evidence",
			})
		}
	}

	slices.SortFunc(warnings, func(x, y HealthWarning) int {
		return cmp.Or(cmp.Compare(severityRank(x.Severity), severityRank(y.Severity)), cmp.Compare(x.Code, y.Code))
	})

	return warnings
}

func severityRank(s string) int {
	switch s {
	case "high":
		return 0
	case "medium":
		return 1
	default:
		return 2
	}
}

func medianInt(sorted []int) int {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	mid := n / 2
	if n%2 == 1 {
		return sorted[mid]
	}

	return (sorted[mid-1] + sorted[mid]) / 2
}

func pageLanguage(p PageRecord, pageFacts []FactRecord) string {
	var b strings.Builder
	for _, f := range pageFacts {
		if f.Stale {
			continue
		}
		if q := strings.TrimSpace(f.Quote); q != "" {
			b.WriteString(q)
			b.WriteByte(' ')
		} else if c := strings.TrimSpace(f.Claim); c != "" {
			b.WriteString(c)
			b.WriteByte(' ')
		}
		if b.Len() >= 512 {
			break
		}
	}
	if b.Len() > 0 {
		if lang := DetectLanguage(b.String()); lang != "" {
			return lang
		}
	}

	return DetectLanguage(p.Title)
}

func factLanguage(f FactRecord) string {
	if q := strings.TrimSpace(f.Quote); q != "" {
		if lang := DetectLanguage(q); lang != "" {
			return lang
		}
	}

	return DetectLanguage(f.Claim)
}

func normalizeDomain(host, rawURL string) string {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "" && rawURL != "" {
		if u, err := url.Parse(rawURL); err == nil {
			h = strings.ToLower(u.Hostname())
		}
	}

	return strings.TrimPrefix(h, "www.")
}

// claimGroup is an analyzed live claim group shared across health, fragility, and provenance.
type claimGroup struct {
	ID               string
	Claim            string
	About            string
	Facts            []FactRecord
	URLs             []string
	URLSet           map[string]bool
	FactIDSet        map[string]bool
	IndependentTexts int
	Languages        []string
	CrossLanguage    bool
	EarliestDate     *time.Time
	LatestDate       *time.Time
	Opposed          []string
	Contested        bool
	Zombie           *ZombieAlert
}

type labAnalysis struct {
	snap        LabSnapshot
	activePages []PageRecord
	pageByURL   map[string]PageRecord
	factsByURL  map[string][]FactRecord
	factByID    map[string]FactRecord
	urlCluster  map[string]int
	clusterURLs map[int][]string
	claims      []claimGroup
	claimByID   map[string]int
	factToClaim map[string]int
}

func analyzeLab(snap LabSnapshot) *labAnalysis {
	a := &labAnalysis{
		snap:        snap,
		pageByURL:   make(map[string]PageRecord, len(snap.Pages)),
		factsByURL:  map[string][]FactRecord{},
		factByID:    make(map[string]FactRecord, len(snap.Facts)),
		urlCluster:  map[string]int{},
		clusterURLs: map[int][]string{},
		claimByID:   map[string]int{},
		factToClaim: map[string]int{},
	}

	seenURL := map[string]bool{}
	var allURLs []string
	addURL := func(u string) {
		if u == "" || seenURL[u] {
			return
		}
		seenURL[u] = true
		allURLs = append(allURLs, u)
	}

	for _, p := range snap.Pages {
		a.pageByURL[p.URL] = p
		addURL(p.URL)
		if p.ReviewDecision != "skip" {
			a.activePages = append(a.activePages, p)
		}
	}

	var liveFacts []FactRecord
	liveIdxByID := map[string]int{}
	for _, f := range snap.Facts {
		a.factByID[f.ID] = f
		a.factsByURL[f.URL] = append(a.factsByURL[f.URL], f)
		addURL(f.URL)
		if !f.Stale {
			liveIdxByID[f.ID] = len(liveFacts)
			liveFacts = append(liveFacts, f)
		}
	}

	slices.Sort(allURLs)
	urlIdx := make(map[string]int, len(allURLs))
	for i, u := range allURLs {
		urlIdx[u] = i
	}

	// Cluster pages by exact content hash, MinHash sketch resemblance, and multi-sentence reprints.
	pageUF := newUnionFind(len(allURLs))
	byHash := map[string]int{}
	sketches := make([]copies.Sketch, len(allURLs))

	for i, u := range allURLs {
		p, ok := a.pageByURL[u]
		if !ok {
			continue
		}
		sketches[i] = p.Sketch
		if p.ReviewHash != "" {
			if first, exists := byHash[p.ReviewHash]; exists {
				pageUF.join(first, i)
			} else {
				byHash[p.ReviewHash] = i
			}
		}
	}

	for _, pair := range copies.Candidates(sketches) {
		if copies.Same(sketches[pair[0]], sketches[pair[1]]) {
			pageUF.join(pair[0], pair[1])
		}
	}

	for pair := range detectReprints(liveFacts, liveIdxByID, snap.FactLinks) {
		ia, okA := urlIdx[pair[0]]
		ib, okB := urlIdx[pair[1]]
		if okA && okB {
			pageUF.join(ia, ib)
		}
	}

	rootToCluster := map[int]int{}
	nextCluster := 0
	for i, u := range allURLs {
		r := pageUF.find(i)
		cid, ok := rootToCluster[r]
		if !ok {
			cid = nextCluster
			rootToCluster[r] = cid
			nextCluster++
		}
		a.urlCluster[u] = cid
		a.clusterURLs[cid] = append(a.clusterURLs[cid], u)
	}

	// Group live facts linked by "same" and collect "contradict" edges.
	factUF := newUnionFind(len(liveFacts))
	var contradicts [][2]int

	for _, lk := range snap.FactLinks {
		ia, okA := liveIdxByID[lk.A]
		ib, okB := liveIdxByID[lk.B]
		if !okA || !okB {
			continue
		}
		switch lk.Relation {
		case relationSame:
			factUF.join(ia, ib)
		case relationContradict:
			contradicts = append(contradicts, [2]int{ia, ib})
		}
	}

	rootOrder := []int{}
	rootMembers := map[int][]int{}
	for i := range liveFacts {
		r := factUF.find(i)
		if _, exists := rootMembers[r]; !exists {
			rootOrder = append(rootOrder, r)
		}
		rootMembers[r] = append(rootMembers[r], i)
	}

	rootToGroupIdx := map[int]int{}
	a.claims = make([]claimGroup, 0, len(rootOrder))

	for _, r := range rootOrder {
		members := rootMembers[r]
		first := liveFacts[members[0]]

		g := claimGroup{
			ID:        first.ID,
			Claim:     first.Claim,
			About:     first.About,
			Facts:     make([]FactRecord, 0, len(members)),
			URLSet:    map[string]bool{},
			FactIDSet: map[string]bool{},
		}

		langSet := map[string]bool{}
		for _, idx := range members {
			f := liveFacts[idx]
			g.Facts = append(g.Facts, f)
			g.FactIDSet[f.ID] = true
			if g.About == "" && f.About != "" {
				g.About = f.About
			}
			if !g.URLSet[f.URL] {
				g.URLSet[f.URL] = true
				g.URLs = append(g.URLs, f.URL)
			}
			if lang := factLanguage(f); lang != "" {
				langSet[lang] = true
			}
			if p, ok := a.pageByURL[f.URL]; ok && p.PublishedAt != nil && !p.PublishedAt.IsZero() {
				pub := p.PublishedAt.UTC()
				if g.EarliestDate == nil || pub.Before(*g.EarliestDate) {
					cp := pub
					g.EarliestDate = &cp
				}
				if g.LatestDate == nil || pub.After(*g.LatestDate) {
					cp := pub
					g.LatestDate = &cp
				}
			}
		}

		slices.Sort(g.URLs)
		for lang := range langSet {
			g.Languages = append(g.Languages, lang)
		}
		slices.Sort(g.Languages)

		g.IndependentTexts = a.independentFactCount(g.Facts)
		g.CrossLanguage = g.IndependentTexts > 1 && len(g.Languages) >= 2

		gi := len(a.claims)
		rootToGroupIdx[r] = gi
		a.claimByID[g.ID] = gi
		for _, idx := range members {
			a.factToClaim[liveFacts[idx].ID] = gi
		}
		a.claims = append(a.claims, g)
	}

	seenContra := map[[2]int]bool{}
	for _, edge := range contradicts {
		fa, fb := liveFacts[edge[0]], liveFacts[edge[1]]
		if fa.URL == fb.URL {
			continue
		}
		ga := rootToGroupIdx[factUF.find(edge[0])]
		gb := rootToGroupIdx[factUF.find(edge[1])]
		if ga == gb {
			continue
		}
		p := [2]int{min(ga, gb), max(ga, gb)}
		if seenContra[p] {
			continue
		}
		seenContra[p] = true
		a.claims[ga].Contested = true
		a.claims[gb].Contested = true
		a.claims[ga].Opposed = append(a.claims[ga].Opposed, a.claims[gb].ID)
		a.claims[gb].Opposed = append(a.claims[gb].Opposed, a.claims[ga].ID)
	}

	for i := range a.claims {
		slices.Sort(a.claims[i].Opposed)
	}

	for i := range a.claims {
		if z := a.detectZombie(&a.claims[i]); z != nil {
			a.claims[i].Zombie = z
		}
	}

	return a
}

func (a *labAnalysis) sameText(urlA, urlB string) bool {
	if urlA == urlB {
		return true
	}
	ca, okA := a.urlCluster[urlA]
	cb, okB := a.urlCluster[urlB]
	return okA && okB && ca == cb
}

func (a *labAnalysis) independentFactCount(facts []FactRecord) int {
	if len(facts) <= 1 {
		return len(facts)
	}
	uf := newUnionFind(len(facts))
	for i := range facts {
		for j := i + 1; j < len(facts); j++ {
			if a.sameText(facts[i].URL, facts[j].URL) || copies.SameWords(facts[i].Quote, facts[j].Quote) {
				uf.join(i, j)
			}
		}
	}

	return uf.count()
}

func detectReprints(liveFacts []FactRecord, liveIdxByID map[string]int, links []FactLinkRecord) map[[2]string]bool {
	shared := map[[2]string]*[2][]string{}
	for _, lk := range links {
		ia, okA := liveIdxByID[lk.A]
		ib, okB := liveIdxByID[lk.B]
		if !okA || !okB {
			continue
		}
		fa, fb := liveFacts[ia], liveFacts[ib]
		if fa.URL == fb.URL || !copies.SameWords(fa.Quote, fb.Quote) {
			continue
		}
		if fa.URL > fb.URL {
			fa, fb = fb, fa
		}
		k := [2]string{fa.URL, fb.URL}
		sides := shared[k]
		if sides == nil {
			sides = &[2][]string{}
			shared[k] = sides
		}
		if !slices.Contains(sides[0], fa.Quote) {
			sides[0] = append(sides[0], fa.Quote)
		}
		if !slices.Contains(sides[1], fb.Quote) {
			sides[1] = append(sides[1], fb.Quote)
		}
	}

	out := map[[2]string]bool{}
	for k, sides := range shared {
		if min(distinctQuoteSentences(sides[0]), distinctQuoteSentences(sides[1])) >= reprintSentences {
			out[k] = true
		}
	}

	return out
}

func distinctQuoteSentences(quotes []string) int {
	uf := newUnionFind(len(quotes))
	for i := range quotes {
		for j := i + 1; j < len(quotes); j++ {
			if copies.SameWords(quotes[i], quotes[j]) {
				uf.join(i, j)
			}
		}
	}

	return uf.count()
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

func (u unionFind) join(i, j int) {
	a, b := u.find(i), u.find(j)
	if a > b {
		a, b = b, a
	}
	u[b] = a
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
