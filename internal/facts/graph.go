package facts

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	EdgeSupports    = "supports"
	EdgeContradicts = "contradicts"
	EdgeCopy        = "copy"
)

type GraphClaim struct {
	ID            string     `json:"id"`
	Claim         string     `json:"claim"`
	About         string     `json:"about"`
	Agree         int        `json:"agree"`
	Pages         int        `json:"pages"`
	Contested     bool       `json:"contested"`
	CrossLanguage bool       `json:"cross_language,omitempty"`
	Languages     []string   `json:"languages,omitempty"`
	SingleSource  bool       `json:"single_source"`
	EchoChamber   bool       `json:"echo_chamber"`
	Stale         bool       `json:"stale"`
	EarliestDate  *time.Time `json:"earliest_date,omitempty"`
	LatestDate    *time.Time `json:"latest_date,omitempty"`
	Statements    []LabFact  `json:"statements"`
}

type GraphSource struct {
	URL         string     `json:"url"`
	Title       string     `json:"title"`
	Host        string     `json:"host"`
	Published   *time.Time `json:"published,omitempty"`
	Cluster     int        `json:"cluster"`
	ClusterSize int        `json:"cluster_size"`
	FactCount   int        `json:"fact_count"`
}

type GraphEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind"`
}

type ZombieClaim struct {
	ClaimID       string     `json:"claim_id"`
	Claim         string     `json:"claim"`
	EchoURL       string     `json:"echo_url"`
	EchoTitle     string     `json:"echo_title"`
	EchoDate      *time.Time `json:"echo_date,omitempty"`
	OriginDate    *time.Time `json:"origin_date,omitempty"`
	ContestedBy   string     `json:"contested_by"`
	ContestedDate *time.Time `json:"contested_date,omitempty"`
}

type GraphStats struct {
	Claims          int `json:"claims"`
	Sources         int `json:"sources"`
	SupportEdges    int `json:"support_edges"`
	ContradictEdges int `json:"contradict_edges"`
	CopyClusters    int `json:"copy_clusters"`
	EchoChambers    int `json:"echo_chambers"`
	SingleSource    int `json:"single_source"`
	CrossLanguage   int `json:"cross_language"`
	ZombieClaims    int `json:"zombie_claims"`
}

type EvidenceGraph struct {
	Claims   []GraphClaim  `json:"claims"`
	Sources  []GraphSource `json:"sources"`
	Edges    []GraphEdge   `json:"edges"`
	Zombies  []ZombieClaim `json:"zombies,omitempty"`
	Stats    GraphStats    `json:"stats"`
	Pages    int           `json:"pages"`
	Digested int           `json:"digested"`
	Waiting  int           `json:"waiting"`
}

// BuildEvidenceGraph derives the claim-source graph, copy clusters, and
// zombie-claim diagnostics from a related ledger and its text-copy table.
func BuildEvidenceGraph(l Ledger, t texts) EvidenceGraph {
	out := EvidenceGraph{
		Claims:   []GraphClaim{},
		Sources:  []GraphSource{},
		Edges:    []GraphEdge{},
		Pages:    l.Pages,
		Digested: l.Digested,
		Waiting:  l.Waiting,
	}

	if len(l.Facts) == 0 {
		return out
	}

	var (
		claimOrder []string
		claimMap   = map[string]*GraphClaim{}
		factGroup  = map[string]string{}
		sourceIdx  = map[string]int{}
	)

	for _, f := range l.Facts {
		gid := f.Group
		if gid == "" {
			gid = f.ID
		}

		factGroup[f.ID] = gid

		gc := claimMap[gid]
		if gc == nil {
			gc = &GraphClaim{
				ID:    gid,
				Claim: f.Claim,
				About: f.About,
				Agree: f.Agree,
				Stale: f.Stale,
			}
			claimMap[gid] = gc
			claimOrder = append(claimOrder, gid)
		}

		if gc.About == "" && f.About != "" {
			gc.About = f.About
		}

		if !f.Stale {
			gc.Stale = false
		}

		if f.CrossLanguage {
			gc.CrossLanguage = true
		}

		if len(f.Languages) > 0 {
			for _, lang := range f.Languages {
				if lang != "" && !slices.Contains(gc.Languages, lang) {
					gc.Languages = append(gc.Languages, lang)
				}
			}
		} else if lang := factLang(f); lang != "" && !slices.Contains(gc.Languages, lang) {
			gc.Languages = append(gc.Languages, lang)
		}

		if f.Published != nil {
			pub := *f.Published
			if gc.EarliestDate == nil || pub.Before(*gc.EarliestDate) {
				cp := pub
				gc.EarliestDate = &cp
			}

			if gc.LatestDate == nil || pub.After(*gc.LatestDate) {
				cp := pub
				gc.LatestDate = &cp
			}
		}

		gc.Statements = append(gc.Statements, f)

		si, ok := sourceIdx[f.URL]
		if !ok {
			si = len(out.Sources)
			sourceIdx[f.URL] = si
			var pubCopy *time.Time
			if f.Published != nil {
				cp := *f.Published
				pubCopy = &cp
			}
			out.Sources = append(out.Sources, GraphSource{
				URL:       f.URL,
				Title:     f.Title,
				Host:      urlHost(f.URL),
				Published: pubCopy,
			})
		}

		src := &out.Sources[si]
		if src.Title == "" && f.Title != "" {
			src.Title = f.Title
		}

		if src.Published == nil && f.Published != nil {
			cp := *f.Published
			src.Published = &cp
		}

		src.FactCount++
	}

	// Copy clusters over distinct sources via sketch/reprint equivalence.
	uf := newSets(len(out.Sources))
	for i := range out.Sources {
		for j := i + 1; j < len(out.Sources); j++ {
			if t.one(out.Sources[i].URL, out.Sources[j].URL) {
				uf.join(i, j)
			}
		}
	}

	rootToCluster := map[int]int{}
	var clusterMembers [][]int

	for i := range out.Sources {
		root := uf.find(i)
		cid, ok := rootToCluster[root]
		if !ok {
			cid = len(clusterMembers)
			rootToCluster[root] = cid
			clusterMembers = append(clusterMembers, nil)
		}
		clusterMembers[cid] = append(clusterMembers[cid], i)
	}

	for cid, members := range clusterMembers {
		for _, idx := range members {
			out.Sources[idx].Cluster = cid
			out.Sources[idx].ClusterSize = len(members)
		}

		if len(members) > 1 {
			out.Stats.CopyClusters++
			anchor := out.Sources[members[0]].URL
			for _, idx := range members[1:] {
				out.Edges = append(out.Edges, GraphEdge{
					From: anchor,
					To:   out.Sources[idx].URL,
					Kind: EdgeCopy,
				})
			}
		}
	}

	out.Claims = make([]GraphClaim, 0, len(claimOrder))
	claimIdx := map[string]int{}

	for _, gid := range claimOrder {
		gc := claimMap[gid]
		slices.Sort(gc.Languages)

		seenURLs := map[string]bool{}
		stated := make([]statement, 0, len(gc.Statements))

		for _, s := range gc.Statements {
			stated = append(stated, statement{url: s.URL, quote: s.Quote})
			if !seenURLs[s.URL] {
				seenURLs[s.URL] = true
				out.Edges = append(out.Edges, GraphEdge{
					From: s.URL,
					To:   gc.ID,
					Kind: EdgeSupports,
				})
				out.Stats.SupportEdges++
			}
		}

		gc.Pages = len(seenURLs)
		if gc.Agree <= 0 {
			gc.Agree = max(1, t.independent(stated))
		}

		if !gc.Stale && gc.Agree > 1 && len(gc.Languages) >= 2 {
			gc.CrossLanguage = true
		}

		gc.SingleSource = gc.Agree == 1 && !gc.Stale
		gc.EchoChamber = !gc.Stale && gc.Pages > gc.Agree

		claimIdx[gc.ID] = len(out.Claims)
		out.Claims = append(out.Claims, *gc)
	}

	opposed := map[string][]string{}
	seenContra := map[[2]string]bool{}

	for i := range out.Claims {
		c := &out.Claims[i]
		if c.Stale {
			continue
		}

		for _, s := range c.Statements {
			for _, otherFactID := range s.Contested {
				otherGID, ok := factGroup[otherFactID]
				if !ok || otherGID == c.ID {
					continue
				}

				otherIdx, ok := claimIdx[otherGID]
				if !ok || out.Claims[otherIdx].Stale {
					continue
				}

				pair := [2]string{min(c.ID, otherGID), max(c.ID, otherGID)}
				if seenContra[pair] {
					continue
				}

				seenContra[pair] = true
				c.Contested = true
				out.Claims[otherIdx].Contested = true
				opposed[c.ID] = append(opposed[c.ID], otherGID)
				opposed[otherGID] = append(opposed[otherGID], c.ID)
				out.Edges = append(out.Edges, GraphEdge{
					From: pair[0],
					To:   pair[1],
					Kind: EdgeContradicts,
				})
				out.Stats.ContradictEdges++
			}
		}
	}

	for i := range out.Claims {
		c := &out.Claims[i]
		if c.EchoChamber {
			out.Stats.EchoChambers++
		}
		if c.SingleSource {
			out.Stats.SingleSource++
		}
		if c.CrossLanguage {
			out.Stats.CrossLanguage++
		}

		if c.Stale || c.EarliestDate == nil || len(opposed[c.ID]) == 0 {
			continue
		}

		if z, ok := detectZombie(*c, opposed[c.ID], out.Claims, claimIdx); ok {
			out.Zombies = append(out.Zombies, z)
		}
	}

	slices.SortFunc(out.Zombies, func(a, b ZombieClaim) int {
		return cmp.Or(compareTimesDesc(a.ContestedDate, b.ContestedDate), cmp.Compare(a.ClaimID, b.ClaimID))
	})

	out.Stats.Claims = len(out.Claims)
	out.Stats.Sources = len(out.Sources)
	out.Stats.ZombieClaims = len(out.Zombies)

	return out
}

func detectZombie(c GraphClaim, oppIDs []string, claims []GraphClaim, claimIdx map[string]int) (ZombieClaim, bool) {
	origin := *c.EarliestDate

	var newerOpp []*GraphClaim
	for _, oid := range oppIDs {
		o := &claims[claimIdx[oid]]
		if !o.Stale && o.LatestDate != nil && o.LatestDate.After(origin) {
			newerOpp = append(newerOpp, o)
		}
	}

	if len(newerOpp) == 0 {
		return ZombieClaim{}, false
	}

	slices.SortFunc(newerOpp, func(a, b *GraphClaim) int {
		return cmp.Or(compareTimesDesc(a.LatestDate, b.LatestDate), cmp.Compare(a.ID, b.ID))
	})

	// Case 1: a page published after the newer contradicting source still echoes the older claim.
	var (
		bestEcho *LabFact
		bestOpp  *GraphClaim
	)

	for i := range c.Statements {
		s := &c.Statements[i]
		if s.Published == nil {
			continue
		}

		for _, o := range newerOpp {
			if !s.Published.After(*o.LatestDate) {
				continue
			}

			if bestEcho == nil || s.Published.After(*bestEcho.Published) ||
				(s.Published.Equal(*bestEcho.Published) && (o.LatestDate.After(*bestOpp.LatestDate) ||
					(o.LatestDate.Equal(*bestOpp.LatestDate) && cmp.Or(cmp.Compare(s.URL, bestEcho.URL), cmp.Compare(o.ID, bestOpp.ID)) < 0))) {
				bestEcho = s
				bestOpp = o
			}
			break
		}
	}

	if bestEcho != nil {
		echoDate := *bestEcho.Published
		originCopy := origin
		contestedDate := *bestOpp.LatestDate
		return ZombieClaim{
			ClaimID:       c.ID,
			Claim:         c.Claim,
			EchoURL:       bestEcho.URL,
			EchoTitle:     bestEcho.Title,
			EchoDate:      &echoDate,
			OriginDate:    &originCopy,
			ContestedBy:   bestOpp.Claim,
			ContestedDate: &contestedDate,
		}, true
	}

	// Case 2: echo-chamber claim contradicted by a newer source.
	if !c.EchoChamber {
		return ZombieClaim{}, false
	}

	topOpp := newerOpp[0]
	echo := pickEchoStatement(c)
	originCopy := origin
	contestedDate := *topOpp.LatestDate
	var echoDate *time.Time
	if echo.Published != nil {
		cp := *echo.Published
		echoDate = &cp
	}

	return ZombieClaim{
		ClaimID:       c.ID,
		Claim:         c.Claim,
		EchoURL:       echo.URL,
		EchoTitle:     echo.Title,
		EchoDate:      echoDate,
		OriginDate:    &originCopy,
		ContestedBy:   topOpp.Claim,
		ContestedDate: &contestedDate,
	}, true
}

func pickEchoStatement(c GraphClaim) LabFact {
	best := c.Statements[0]
	for _, s := range c.Statements[1:] {
		if s.Published != nil && (best.Published == nil || s.Published.After(*best.Published)) {
			best = s
		}
	}

	if c.EarliestDate != nil && best.Published != nil && best.Published.Equal(*c.EarliestDate) {
		for _, s := range c.Statements {
			if s.URL != best.URL {
				return s
			}
		}
	}

	return best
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

func urlHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return raw
	}

	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func (s *PostgresStore) EvidenceGraph(ctx context.Context, ownerID, labID string) (EvidenceGraph, error) {
	l, t, err := s.ledgerWithTexts(ctx, ownerID, labID, maxLabFacts)
	if err != nil {
		return EvidenceGraph{}, err
	}

	return BuildEvidenceGraph(l, t), nil
}

func (s *LedgerService) EvidenceGraph(ctx context.Context, ownerID, labID string) (EvidenceGraph, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	return s.store.EvidenceGraph(ctx, ownerID, labID)
}
