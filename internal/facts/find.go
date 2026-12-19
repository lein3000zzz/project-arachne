package facts

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/embedding"
)

const (
	DefaultFound = 15
	MaxFound     = 50
)

// Facts are embedded plain, as documents; what is asked is put as a query.
const findInstruction = "Instruct: Given a question or a statement, retrieve statements that answer it or bear on it\nQuery: "

// Which groups a find keeps.
const (
	OnlyAgreed    = "agreed"
	OnlyContested = "contested"
	OnlyCopied    = "copied"
	OnlyCrossLang = "cross_language"
)

// FactQuery picks a lab's facts for an agent to read: by meaning when the
// embedder is there, by the words asked otherwise.
type FactQuery struct {
	Text  string
	Only  string
	Limit int
}

// Group is the facts of a lab that say one thing, each on its own page, the
// one closest to what was asked first; with the facts that say otherwise.
type Group struct {
	Facts []LabFact
	// Independent texts stating it: copies and quotations of one text once.
	Agree         int
	Languages     []string
	CrossLanguage bool
	Against       []LabFact
	Score         float64
}

// Pages is how many pages state the group, copies included.
func (g Group) Pages() int {
	var urls []string
	for _, f := range g.Facts {
		if !slices.Contains(urls, f.URL) {
			urls = append(urls, f.URL)
		}
	}

	return len(urls)
}

// Found is what a find kept, and the ledger it was kept from.
type Found struct {
	Ledger
	Groups []Group
	// Groups that passed the filter, before the limit.
	Matched   int
	ByMeaning bool
	// Groups kept by their words: by meaning, those not embedded yet.
	ByWords int
	// The lab has more facts than a find looks through.
	Truncated bool
}

// FindsBy lets finds go by meaning; facts are embedded for relating, by the
// same embedder.
func (s *LedgerService) FindsBy(embedder embedding.Embedder) *LedgerService {
	s.embedder = embedder
	return s
}

// Find is the lab's live facts that answer q, grouped as the ledger groups
// them, its owner's alone.
func (s *LedgerService) Find(ctx context.Context, ownerID, labID string, q FactQuery) (Found, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	l, err := s.store.ledger(ctx, ownerID, labID, maxFoundFacts)
	if err != nil {
		return Found{}, err
	}

	groups := groupsOf(l.Facts)
	found := Found{Ledger: l, Truncated: len(l.Facts) == maxFoundFacts}
	found.Facts = nil

	kept := groups[:0]
	for _, g := range groups {
		if keeps(g, q.Only) {
			kept = append(kept, g)
		}
	}

	if text := strings.TrimSpace(q.Text); text != "" {
		unscored, err := s.score(ctx, labID, text, kept)
		if err != nil {
			return Found{}, err
		}

		found.ByMeaning = len(unscored) < len(kept)

		// Facts digested since the last embedding are found by their words
		// rather than not at all.
		for _, i := range unscored {
			if scoreWords(text, &kept[i]) && found.ByMeaning {
				found.ByWords++
			}
		}

		kept = slices.DeleteFunc(kept, func(g Group) bool { return g.Score <= 0 })
	}

	slices.SortStableFunc(kept, func(a, b Group) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(b.Agree, a.Agree), cmp.Compare(len(b.Against), len(a.Against)))
	})

	limit := q.Limit
	if limit <= 0 {
		limit = DefaultFound
	}

	found.Matched = len(kept)
	found.Groups = kept[:min(len(kept), limit, MaxFound)]

	return found, nil
}

func groupsOf(facts []LabFact) []Group {
	byID := map[string]LabFact{}
	for _, f := range facts {
		byID[f.ID] = f
	}

	var (
		order []string
		byKey = map[string]*Group{}
	)

	for _, f := range facts {
		if f.Stale {
			continue
		}

		g := byKey[f.Group]
		if g == nil {
			g = &Group{Agree: f.Agree}
			byKey[f.Group] = g
			order = append(order, f.Group)
		}

		if f.CrossLanguage {
			g.CrossLanguage = true
		}

		for _, lang := range f.Languages {
			if lang != "" && !slices.Contains(g.Languages, lang) {
				g.Languages = append(g.Languages, lang)
			}
		}

		g.Facts = append(g.Facts, f)
	}

	out := make([]Group, 0, len(order))

	for _, k := range order {
		g := byKey[k]
		slices.Sort(g.Languages)
		mine := map[string]bool{}

		for _, f := range g.Facts {
			mine[f.ID] = true
		}

		for _, f := range g.Facts {
			for _, id := range f.Contested {
				if o, ok := byID[id]; ok && !mine[id] && !o.Stale && !slices.ContainsFunc(g.Against, func(a LabFact) bool { return a.ID == id }) {
					g.Against = append(g.Against, o)
				}
			}
		}

		out = append(out, *g)
	}

	return out
}

func keeps(g Group, only string) bool {
	switch only {
	case OnlyAgreed:
		return g.Agree > 1
	case OnlyContested:
		return len(g.Against) > 0
	case OnlyCopied:
		return g.Pages() > g.Agree
	case OnlyCrossLang:
		return g.CrossLanguage
	}

	return true
}

// score ranks the groups by their fact closest in meaning to text, that fact
// first, and says which groups it could not score: none of their facts is
// embedded by the embedder yet, or there is no embedder.
func (s *LedgerService) score(ctx context.Context, labID, text string, groups []Group) (unscored []int, err error) {
	all := func() []int {
		out := make([]int, len(groups))
		for i := range out {
			out[i] = i
		}

		return out
	}

	if s.embedder == nil || len(groups) == 0 {
		return all(), nil
	}

	claims, err := s.store.LabClaims(ctx, labID, embedKey(s.embedder))
	if err != nil {
		return nil, err
	}

	vectors := map[string][]float32{}
	for _, c := range claims {
		if len(c.Vector) > 0 {
			vectors[c.ID] = c.Vector
		}
	}

	if len(vectors) == 0 {
		return all(), nil
	}

	got, err := s.embedder.Embed(ctx, []string{findInstruction + text})
	if err != nil {
		return nil, fmt.Errorf("embedding the query: %w", err)
	}

	if len(got) != 1 {
		return nil, fmt.Errorf("embedding the query: %d vectors", len(got))
	}

	query := unit(got[0])

	for i := range groups {
		g := &groups[i]
		best := -1

		for j, f := range g.Facts {
			if v, ok := vectors[f.ID]; ok {
				if sim := dot(query, v); best < 0 || sim > g.Score {
					g.Score, best = sim, j
				}
			}
		}

		switch {
		case best < 0:
			unscored = append(unscored, i)
		case best > 0:
			g.Facts[0], g.Facts[best] = g.Facts[best], g.Facts[0]
		}
	}

	return unscored, nil
}

// scoreWords scores a group by the share of the words asked that its best
// fact holds, that fact first; false when none of them is there.
func scoreWords(text string, g *Group) bool {
	asked := wordSet(text)
	if len(asked) == 0 {
		return false
	}

	for j, f := range g.Facts {
		has := wordSet(f.Claim + " " + f.Quote + " " + f.About)
		n := 0

		for w := range asked {
			if has[w] {
				n++
			}
		}

		if s := float64(n) / float64(len(asked)); s > g.Score {
			g.Score = s
			g.Facts[0], g.Facts[j] = g.Facts[j], g.Facts[0]
		}
	}

	return g.Score > 0
}

// Words shorter than this are mostly the ones every sentence has.
const minFindWord = 3

func wordSet(text string) map[string]bool {
	out := map[string]bool{}

	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(w)) >= minFindWord {
			out[w] = true
		}
	}

	return out
}
