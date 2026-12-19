package diagnostics

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/copies"
	"web-crawler/internal/hypotheses"
)

const (
	EpistemicCorroboratedCrossLang = "corroborated_cross_lang"
	EpistemicCorroborated          = "corroborated"
	EpistemicContested             = "contested"
	EpistemicSingleSource          = "single_source"
	EpistemicSuperseded            = "superseded"
)

// ProvenanceQuery identifies a claim inside a lab by fact ID or by source URL and quote.
type ProvenanceQuery struct {
	FactID string
	URL    string
	Quote  string
}

// ProvenanceClaim summarizes the resolved claim and its corroboration metrics.
type ProvenanceClaim struct {
	FactID           string     `json:"fact_id,omitempty"`
	GroupID          string     `json:"group_id,omitempty"`
	Claim            string     `json:"claim"`
	About            string     `json:"about,omitempty"`
	Language         string     `json:"language,omitempty"`
	Languages        []string   `json:"languages,omitempty"`
	ExtractedAt      *time.Time `json:"extracted_at,omitempty"`
	IndependentTexts int        `json:"independent_texts"`
	RawPages         int        `json:"raw_pages"`
	CrossLanguage    bool       `json:"cross_language"`
	Stale            bool       `json:"stale,omitempty"`
}

// SupportClusterItem represents one independent text supporting the claim,
// with duplicate or reprinted URLs collapsed into DuplicateURLs.
type SupportClusterItem struct {
	URL           string     `json:"url"`
	Title         string     `json:"title"`
	Domain        string     `json:"domain"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	FetchedAt     *time.Time `json:"fetched_at,omitempty"`
	ReviewVerdict string     `json:"review_verdict,omitempty"`
	Quote         string     `json:"quote"`
	Language      string     `json:"language,omitempty"`
	DuplicateURLs []string   `json:"duplicate_urls"`
}

// ContradictionSource is one source backing an opposing claim.
type ContradictionSource struct {
	URL         string     `json:"url"`
	Title       string     `json:"title"`
	Domain      string     `json:"domain"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	Quote       string     `json:"quote"`
}

// ContradictionItem is an opposing claim group linked via a contradict edge.
type ContradictionItem struct {
	FactID           string                `json:"fact_id"`
	GroupID          string                `json:"group_id"`
	Claim            string                `json:"claim"`
	About            string                `json:"about,omitempty"`
	IndependentTexts int                   `json:"independent_texts"`
	LatestDate       *time.Time            `json:"latest_date,omitempty"`
	Sources          []ContradictionSource `json:"sources"`
}

// ZombieAlert flags an outdated claim echoed after newer contradicting evidence appeared.
type ZombieAlert struct {
	EchoURL       string     `json:"echo_url"`
	EchoTitle     string     `json:"echo_title"`
	EchoDate      *time.Time `json:"echo_date,omitempty"`
	OriginDate    *time.Time `json:"origin_date,omitempty"`
	ContestedBy   string     `json:"contested_by"`
	ContestedDate *time.Time `json:"contested_date,omitempty"`
	Message       string     `json:"message"`
}

// HypothesisImpact records a hypothesis whose dossier references this claim or its sources.
type HypothesisImpact struct {
	ID        string `json:"id"`
	Statement string `json:"statement"`
	Status    string `json:"status"`
	Stance    string `json:"stance"`
}

// ArtifactImpact records an artifact version citing this claim's primary sources.
type ArtifactImpact struct {
	ArtifactID string   `json:"artifact_id"`
	Title      string   `json:"title"`
	Kind       string   `json:"kind"`
	Version    int      `json:"version"`
	Sections   []string `json:"sections,omitempty"`
}

// DownstreamImpact lists hypotheses and report/artifact versions relying on the claim.
type DownstreamImpact struct {
	Hypotheses []HypothesisImpact `json:"hypotheses"`
	Artifacts  []ArtifactImpact   `json:"artifacts"`
}

// EpistemicVerdict is the deterministic provenance status and explanation.
type EpistemicVerdict struct {
	Status      string `json:"status"`
	Explanation string `json:"explanation"`
}

// ProvenanceChain is the unified provenance record for a claim inside a lab.
type ProvenanceChain struct {
	Claim            ProvenanceClaim      `json:"claim"`
	SupportCluster   []SupportClusterItem `json:"support_cluster"`
	Contradictions   []ContradictionItem  `json:"contradictions"`
	ZombieAlert      *ZombieAlert         `json:"zombie_alert,omitempty"`
	DownstreamImpact DownstreamImpact     `json:"downstream_impact"`
	EpistemicStatus  EpistemicVerdict     `json:"epistemic_status"`
}

// BuildProvenance resolves a claim inside a lab snapshot and assembles its full provenance chain.
func BuildProvenance(snap LabSnapshot, q ProvenanceQuery) (ProvenanceChain, error) {
	return buildProvenanceFrom(analyzeLab(snap), q)
}

func buildProvenanceFrom(a *labAnalysis, q ProvenanceQuery) (ProvenanceChain, error) {
	factID := strings.TrimSpace(q.FactID)
	rawURL := strings.TrimSpace(q.URL)
	quote := strings.TrimSpace(q.Quote)

	if factID == "" && rawURL == "" {
		return ProvenanceChain{}, fmt.Errorf("%w: fact_id or url is required", ErrInvalid)
	}

	if factID != "" {
		f, ok := a.factByID[factID]
		if !ok {
			return ProvenanceChain{}, ErrNotFound
		}
		if gi, ok := a.factToClaim[f.ID]; ok {
			return a.chainForClaimGroup(&a.claims[gi], f), nil
		}
		return a.chainForStaleFact(f), nil
	}

	if f, ok := a.matchFactByURLQuote(rawURL, quote); ok {
		if gi, ok := a.factToClaim[f.ID]; ok {
			return a.chainForClaimGroup(&a.claims[gi], f), nil
		}
		return a.chainForStaleFact(f), nil
	}

	// If the URL belongs to the lab and a quote was supplied, synthesize a single-source chain
	// so inline citations on undigested pages still expose page metadata and downstream impact.
	if p, ok := a.pageByURL[rawURL]; ok && quote != "" {
		return a.chainForUndigestedQuote(p, quote), nil
	}

	return ProvenanceChain{}, ErrNotFound
}

func (a *labAnalysis) matchFactByURLQuote(rawURL, quote string) (FactRecord, bool) {
	facts := a.factsByURL[rawURL]
	if len(facts) == 0 {
		return FactRecord{}, false
	}

	var live, stale []FactRecord
	for _, f := range facts {
		if f.Stale {
			stale = append(stale, f)
		} else {
			live = append(live, f)
		}
	}

	if quote == "" {
		if len(live) > 0 {
			return live[0], true
		}
		return stale[0], true
	}

	for _, pool := range [][]FactRecord{live, stale} {
		if f, ok := bestQuoteMatch(pool, quote); ok {
			return f, true
		}
	}

	return FactRecord{}, false
}

func bestQuoteMatch(pool []FactRecord, quote string) (FactRecord, bool) {
	if len(pool) == 0 {
		return FactRecord{}, false
	}

	nq := normalizeSpaceLower(quote)

	// Pass 1: exact or substring match on quote.
	for _, f := range pool {
		nf := normalizeSpaceLower(f.Quote)
		if nf == "" {
			continue
		}
		if nf == nq || (len(nq) >= 8 && strings.Contains(nf, nq)) || (len(nf) >= 8 && strings.Contains(nq, nf)) {
			return f, true
		}
	}

	// Pass 2: sentence bigram equivalence.
	for _, f := range pool {
		if copies.SameWords(f.Quote, quote) {
			return f, true
		}
	}

	// Pass 3: highest lexical Jaccard overlap across quote or claim.
	qWords := wordSet(quote)
	if len(qWords) == 0 {
		return FactRecord{}, false
	}

	var (
		best      FactRecord
		bestScore float64
	)
	for _, f := range pool {
		s := max(wordJaccard(qWords, wordSet(f.Quote)), wordJaccard(qWords, wordSet(f.Claim)))
		if s > bestScore {
			bestScore = s
			best = f
		}
	}

	if bestScore >= 0.25 {
		return best, true
	}

	return FactRecord{}, false
}

func (a *labAnalysis) chainForClaimGroup(g *claimGroup, anchor FactRecord) ProvenanceChain {
	support := a.buildSupportClusters(g.Facts)
	contradictions := a.buildContradictions(g)
	impact := a.buildDownstreamImpact(g.FactIDSet, g.URLSet)

	var extracted *time.Time
	if !anchor.CreatedAt.IsZero() {
		cp := anchor.CreatedAt.UTC()
		extracted = &cp
	}

	lang := factLanguage(anchor)
	if lang == "" && len(g.Languages) > 0 {
		lang = g.Languages[0]
	}

	claim := ProvenanceClaim{
		FactID:           anchor.ID,
		GroupID:          g.ID,
		Claim:            anchor.Claim,
		About:            cmp.Or(anchor.About, g.About),
		Language:         lang,
		Languages:        slices.Clone(g.Languages),
		ExtractedAt:      extracted,
		IndependentTexts: g.IndependentTexts,
		RawPages:         len(g.URLs),
		CrossLanguage:    g.CrossLanguage,
		Stale:            false,
	}

	verdict := computeEpistemicVerdict(claim, contradictions, g.Zombie)

	return ProvenanceChain{
		Claim:            claim,
		SupportCluster:   support,
		Contradictions:   contradictions,
		ZombieAlert:      g.Zombie,
		DownstreamImpact: impact,
		EpistemicStatus:  verdict,
	}
}

func (a *labAnalysis) chainForStaleFact(f FactRecord) ProvenanceChain {
	support := a.buildSupportClusters([]FactRecord{f})
	factSet := map[string]bool{f.ID: true}
	urlSet := map[string]bool{f.URL: true}
	impact := a.buildDownstreamImpact(factSet, urlSet)

	var extracted *time.Time
	if !f.CreatedAt.IsZero() {
		cp := f.CreatedAt.UTC()
		extracted = &cp
	}

	lang := factLanguage(f)
	var langs []string
	if lang != "" {
		langs = []string{lang}
	}

	claim := ProvenanceClaim{
		FactID:           f.ID,
		GroupID:          f.ID,
		Claim:            f.Claim,
		About:            f.About,
		Language:         lang,
		Languages:        langs,
		ExtractedAt:      extracted,
		IndependentTexts: 1,
		RawPages:         1,
		CrossLanguage:    false,
		Stale:            true,
	}

	verdict := computeEpistemicVerdict(claim, nil, nil)

	return ProvenanceChain{
		Claim:            claim,
		SupportCluster:   support,
		Contradictions:   []ContradictionItem{},
		DownstreamImpact: impact,
		EpistemicStatus:  verdict,
	}
}

func (a *labAnalysis) chainForUndigestedQuote(p PageRecord, quote string) ProvenanceChain {
	cid := a.urlCluster[p.URL]
	var dupes []string
	urlSet := map[string]bool{p.URL: true}
	for _, u := range a.clusterURLs[cid] {
		if u != p.URL {
			dupes = append(dupes, u)
			urlSet[u] = true
		}
	}
	slices.Sort(dupes)
	if dupes == nil {
		dupes = []string{}
	}

	lang := DetectLanguage(quote)
	if lang == "" {
		lang = DetectLanguage(p.Title)
	}
	var langs []string
	if lang != "" {
		langs = []string{lang}
	}

	claim := ProvenanceClaim{
		Claim:            quote,
		Language:         lang,
		Languages:        langs,
		IndependentTexts: 1,
		RawPages:         1 + len(dupes),
		CrossLanguage:    false,
	}

	item := SupportClusterItem{
		URL:           p.URL,
		Title:         p.Title,
		Domain:        normalizeDomain(p.Host, p.URL),
		PublishedAt:   copyTimePtr(p.PublishedAt),
		FetchedAt:     copyTimePtr(p.FetchedAt),
		ReviewVerdict: reviewVerdictOf(p),
		Quote:         quote,
		Language:      lang,
		DuplicateURLs: dupes,
	}

	impact := a.buildDownstreamImpact(nil, urlSet)
	verdict := computeEpistemicVerdict(claim, nil, nil)

	return ProvenanceChain{
		Claim:            claim,
		SupportCluster:   []SupportClusterItem{item},
		Contradictions:   []ContradictionItem{},
		DownstreamImpact: impact,
		EpistemicStatus:  verdict,
	}
}

func (a *labAnalysis) buildSupportClusters(facts []FactRecord) []SupportClusterItem {
	if len(facts) == 0 {
		return []SupportClusterItem{}
	}

	uf := newUnionFind(len(facts))
	for i := range facts {
		for j := i + 1; j < len(facts); j++ {
			if a.sameText(facts[i].URL, facts[j].URL) || copies.SameWords(facts[i].Quote, facts[j].Quote) {
				uf.join(i, j)
			}
		}
	}

	grouped := map[int][]FactRecord{}
	for i, f := range facts {
		r := uf.find(i)
		grouped[r] = append(grouped[r], f)
	}

	out := make([]SupportClusterItem, 0, len(grouped))
	for _, members := range grouped {
		primary := pickPrimaryFact(members, a.pageByURL)
		p := a.pageByURL[primary.URL]

		seenDupes := map[string]bool{primary.URL: true}
		dupes := []string{}
		for _, m := range members {
			if !seenDupes[m.URL] {
				seenDupes[m.URL] = true
				dupes = append(dupes, m.URL)
			}
		}
		slices.Sort(dupes)

		out = append(out, SupportClusterItem{
			URL:           primary.URL,
			Title:         p.Title,
			Domain:        normalizeDomain(p.Host, primary.URL),
			PublishedAt:   copyTimePtr(p.PublishedAt),
			FetchedAt:     copyTimePtr(p.FetchedAt),
			ReviewVerdict: reviewVerdictOf(p),
			Quote:         primary.Quote,
			Language:      factLanguage(primary),
			DuplicateURLs: dupes,
		})
	}

	slices.SortFunc(out, func(x, y SupportClusterItem) int {
		return cmp.Or(compareTimesAsc(x.PublishedAt, y.PublishedAt), cmp.Compare(x.URL, y.URL))
	})

	return out
}

func pickPrimaryFact(members []FactRecord, pages map[string]PageRecord) FactRecord {
	best := members[0]
	for _, m := range members[1:] {
		pm, pb := pages[m.URL], pages[best.URL]
		if c := compareTimesAsc(pm.PublishedAt, pb.PublishedAt); c != 0 {
			if c < 0 {
				best = m
			}
			continue
		}
		if c := compareTimesAsc(pm.FetchedAt, pb.FetchedAt); c != 0 {
			if c < 0 {
				best = m
			}
			continue
		}
		if m.URL < best.URL || (m.URL == best.URL && m.Ordinal < best.Ordinal) {
			best = m
		}
	}

	return best
}

func (a *labAnalysis) buildContradictions(g *claimGroup) []ContradictionItem {
	if len(g.Opposed) == 0 {
		return []ContradictionItem{}
	}

	out := make([]ContradictionItem, 0, len(g.Opposed))
	for _, oppID := range g.Opposed {
		idx, ok := a.claimByID[oppID]
		if !ok {
			continue
		}
		opp := &a.claims[idx]

		seenURL := map[string]bool{}
		sources := make([]ContradictionSource, 0, len(opp.Facts))
		for _, f := range opp.Facts {
			if seenURL[f.URL] {
				continue
			}
			seenURL[f.URL] = true
			p := a.pageByURL[f.URL]
			sources = append(sources, ContradictionSource{
				URL:         f.URL,
				Title:       p.Title,
				Domain:      normalizeDomain(p.Host, f.URL),
				PublishedAt: copyTimePtr(p.PublishedAt),
				Quote:       f.Quote,
			})
		}

		slices.SortFunc(sources, func(x, y ContradictionSource) int {
			return cmp.Or(compareTimesDesc(x.PublishedAt, y.PublishedAt), cmp.Compare(x.URL, y.URL))
		})

		out = append(out, ContradictionItem{
			FactID:           opp.ID,
			GroupID:          opp.ID,
			Claim:            opp.Claim,
			About:            opp.About,
			IndependentTexts: opp.IndependentTexts,
			LatestDate:       copyTimePtr(opp.LatestDate),
			Sources:          sources,
		})
	}

	slices.SortFunc(out, func(x, y ContradictionItem) int {
		return cmp.Or(
			cmp.Compare(y.IndependentTexts, x.IndependentTexts),
			compareTimesDesc(x.LatestDate, y.LatestDate),
			cmp.Compare(x.GroupID, y.GroupID),
		)
	})

	return out
}

func (a *labAnalysis) buildDownstreamImpact(factIDs, urls map[string]bool) DownstreamImpact {
	impact := DownstreamImpact{
		Hypotheses: []HypothesisImpact{},
		Artifacts:  []ArtifactImpact{},
	}

	for _, h := range a.snap.Hypotheses {
		if h.Dossier == nil {
			continue
		}
		checkSide := func(items []hypotheses.EvidenceItem, stance string) {
			for _, item := range items {
				if (item.FactID != "" && factIDs[item.FactID]) || (item.URL != "" && urls[item.URL]) {
					impact.Hypotheses = append(impact.Hypotheses, HypothesisImpact{
						ID:        h.ID,
						Statement: h.Statement,
						Status:    h.Status,
						Stance:    stance,
					})
					return
				}
			}
		}
		checkSide(h.Dossier.Supports, hypotheses.StanceSupports)
		checkSide(h.Dossier.Challenges, hypotheses.StanceChallenges)
		checkSide(h.Dossier.Nuances, hypotheses.StanceNuances)
	}

	slices.SortFunc(impact.Hypotheses, func(x, y HypothesisImpact) int {
		return cmp.Or(cmp.Compare(x.Statement, y.Statement), cmp.Compare(x.ID, y.ID), cmp.Compare(x.Stance, y.Stance))
	})

	for _, av := range a.snap.Artifacts {
		if av.Status == "failed" {
			continue
		}

		matchedNums := map[int]bool{}
		matched := false
		for _, src := range av.Sources {
			if urls[src.URL] {
				matched = true
				if src.N > 0 {
					matchedNums[src.N] = true
				}
			}
		}
		if !matched {
			continue
		}

		var sections []string
		for _, sec := range av.Sections {
			for _, cl := range sec.Claims {
				hit := false
				for _, n := range cl.Sources {
					if matchedNums[n] {
						hit = true
						break
					}
				}
				if hit && sec.Heading != "" && !slices.Contains(sections, sec.Heading) {
					sections = append(sections, sec.Heading)
					break
				}
			}
		}

		impact.Artifacts = append(impact.Artifacts, ArtifactImpact{
			ArtifactID: av.ArtifactID,
			Title:      av.Title,
			Kind:       av.Kind,
			Version:    av.Version,
			Sections:   sections,
		})
	}

	slices.SortFunc(impact.Artifacts, func(x, y ArtifactImpact) int {
		return cmp.Or(cmp.Compare(x.Title, y.Title), cmp.Compare(x.ArtifactID, y.ArtifactID), cmp.Compare(y.Version, x.Version))
	})

	return impact
}

func (a *labAnalysis) detectZombie(c *claimGroup) *ZombieAlert {
	if c.EarliestDate == nil || len(c.Opposed) == 0 {
		return nil
	}

	origin := *c.EarliestDate
	var newerOpp []*claimGroup
	for _, oid := range c.Opposed {
		idx, ok := a.claimByID[oid]
		if !ok {
			continue
		}
		o := &a.claims[idx]
		if o.LatestDate != nil && o.LatestDate.After(origin) {
			newerOpp = append(newerOpp, o)
		}
	}
	if len(newerOpp) == 0 {
		return nil
	}

	slices.SortFunc(newerOpp, func(x, y *claimGroup) int {
		return cmp.Or(compareTimesDesc(x.LatestDate, y.LatestDate), cmp.Compare(x.ID, y.ID))
	})

	// Case 1: a page published after the newer contradicting evidence still echoes the older claim.
	var (
		bestEcho     *FactRecord
		bestEchoDate *time.Time
		bestOpp      *claimGroup
	)
	for i := range c.Facts {
		f := &c.Facts[i]
		p := a.pageByURL[f.URL]
		if p.PublishedAt == nil || p.PublishedAt.IsZero() {
			continue
		}
		pub := p.PublishedAt.UTC()
		for _, o := range newerOpp {
			if !pub.After(*o.LatestDate) {
				continue
			}
			if bestEcho == nil || pub.After(*bestEchoDate) ||
				(pub.Equal(*bestEchoDate) && (o.LatestDate.After(*bestOpp.LatestDate) ||
					(o.LatestDate.Equal(*bestOpp.LatestDate) && cmp.Or(cmp.Compare(f.URL, bestEcho.URL), cmp.Compare(o.ID, bestOpp.ID)) < 0))) {
				bestEcho = f
				cp := pub
				bestEchoDate = &cp
				bestOpp = o
			}
			break
		}
	}

	if bestEcho != nil {
		p := a.pageByURL[bestEcho.URL]
		originCopy := origin
		contestedCopy := *bestOpp.LatestDate
		return &ZombieAlert{
			EchoURL:       bestEcho.URL,
			EchoTitle:     p.Title,
			EchoDate:      bestEchoDate,
			OriginDate:    &originCopy,
			ContestedBy:   bestOpp.Claim,
			ContestedDate: &contestedCopy,
			Message: fmt.Sprintf("Outdated echo: repeated on %s despite contradicting evidence published on %s.",
				bestEchoDate.Format("2006-01-02"), contestedCopy.Format("2006-01-02")),
		}
	}

	// Case 2: duplicate echo chamber contradicted by a newer source.
	if len(c.URLs) <= c.IndependentTexts {
		return nil
	}

	topOpp := newerOpp[0]
	echo := a.pickEchoFact(c)
	p := a.pageByURL[echo.URL]
	originCopy := origin
	contestedCopy := *topOpp.LatestDate
	echoDate := copyTimePtr(p.PublishedAt)

	return &ZombieAlert{
		EchoURL:       echo.URL,
		EchoTitle:     p.Title,
		EchoDate:      echoDate,
		OriginDate:    &originCopy,
		ContestedBy:   topOpp.Claim,
		ContestedDate: &contestedCopy,
		Message: fmt.Sprintf("Echo chamber alert: repeated across %d pages (%d independent text) despite newer contradicting evidence from %s.",
			len(c.URLs), c.IndependentTexts, contestedCopy.Format("2006-01-02")),
	}
}

func (a *labAnalysis) pickEchoFact(c *claimGroup) FactRecord {
	best := c.Facts[0]
	bestPub := a.pageByURL[best.URL].PublishedAt
	for _, f := range c.Facts[1:] {
		pub := a.pageByURL[f.URL].PublishedAt
		if pub != nil && (bestPub == nil || pub.After(*bestPub)) {
			best = f
			bestPub = pub
		}
	}

	if c.EarliestDate != nil && bestPub != nil && bestPub.UTC().Equal(*c.EarliestDate) {
		for _, f := range c.Facts {
			if f.URL != best.URL {
				return f
			}
		}
	}

	return best
}

func computeEpistemicVerdict(claim ProvenanceClaim, contradictions []ContradictionItem, zombie *ZombieAlert) EpistemicVerdict {
	switch {
	case claim.Stale:
		return EpistemicVerdict{
			Status:      EpistemicSuperseded,
			Explanation: "The source page changed and no longer contains the supporting quote.",
		}
	case zombie != nil:
		return EpistemicVerdict{
			Status:      EpistemicSuperseded,
			Explanation: zombie.Message,
		}
	case len(contradictions) > 0:
		return EpistemicVerdict{
			Status: EpistemicContested,
			Explanation: fmt.Sprintf("Contested by %d opposing %s while backed by %d independent %s.",
				len(contradictions), pluralWord(len(contradictions), "claim", "claims"),
				claim.IndependentTexts, pluralWord(claim.IndependentTexts, "text", "texts")),
		}
	case claim.CrossLanguage:
		return EpistemicVerdict{
			Status: EpistemicCorroboratedCrossLang,
			Explanation: fmt.Sprintf("Corroborated across %d independent texts in %d languages (%s).",
				claim.IndependentTexts, len(claim.Languages), strings.Join(claim.Languages, ", ")),
		}
	case claim.IndependentTexts >= 2:
		return EpistemicVerdict{
			Status: EpistemicCorroborated,
			Explanation: fmt.Sprintf("Corroborated by %d independent texts across %d %s.",
				claim.IndependentTexts, claim.RawPages, pluralWord(claim.RawPages, "page", "pages")),
		}
	default:
		if claim.RawPages > 1 {
			return EpistemicVerdict{
				Status:      EpistemicSingleSource,
				Explanation: fmt.Sprintf("Backed by 1 independent text (%d duplicate or mirrored pages).", claim.RawPages),
			}
		}
		return EpistemicVerdict{
			Status:      EpistemicSingleSource,
			Explanation: "Backed by a single independent source with no corroboration yet.",
		}
	}
}

func reviewVerdictOf(p PageRecord) string {
	switch p.ReviewDecision {
	case "index":
		if p.ReviewUnreviewed {
			return "unreviewed"
		}
		return "index"
	case "skip":
		return "skip"
	default:
		return "unreviewed"
	}
}

func copyTimePtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	cp := t.UTC()
	return &cp
}

func compareTimesAsc(a, b *time.Time) int {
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

func compareTimesDesc(a, b *time.Time) int {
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

func normalizeSpaceLower(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func wordSet(s string) map[string]bool {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(words) == 0 {
		return nil
	}
	out := make(map[string]bool, len(words))
	for _, w := range words {
		out[w] = true
	}
	return out
}

func wordJaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	shared := 0
	for w := range a {
		if b[w] {
			shared++
		}
	}
	union := len(a) + len(b) - shared
	if union == 0 {
		return 0
	}

	return float64(shared) / float64(union)
}
