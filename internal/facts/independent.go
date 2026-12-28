package facts

import (
	"context"
	"slices"
	"web-crawler/internal/copies"
)

// Pages sharing this many sentences word for word are one text printed
// twice - a journal's PDF and the same article cut from another issue - even
// where the files around it differ too much for their sketches to tell.
const reprintSentences = 3

// statement is a fact as one page states it.
type statement struct{ url, quote string }

// texts says which pages are one text: a mirror, a re-post, an old URL by
// their sketches, a reprint by the sentences they share.
type texts struct {
	sketches map[string]copies.Sketch
	reprints map[[2]string]bool
}

func (t texts) one(a, b string) bool {
	if a == b || t.reprints[key(a, b)] {
		return true
	}

	sa, sb := t.sketches[a], t.sketches[b]

	return len(sa) > 0 && len(sb) > 0 && copies.Same(sa, sb)
}

// independent counts the texts among the statements of one fact. Agreement
// is between texts: a copy saying the same thing is not a second source, nor
// is a page that quotes another's sentence, or two that quote a third's.
func (t texts) independent(stated []statement) int {
	one := newSets(len(stated))

	for i := range stated {
		for j := i + 1; j < len(stated); j++ {
			a, b := stated[i], stated[j]
			if t.one(a.url, b.url) || copies.SameWords(a.quote, b.quote) {
				one.join(i, j)
			}
		}
	}

	return one.count()
}

// textsOf reads what tells the pages given apart: their stored sketches, and
// the sentences their facts, as ownerID sees them, share with each other's.
func (s *PostgresStore) textsOf(ctx context.Context, ownerID string, urls []string) (texts, error) {
	sketches, err := s.sketches(ctx, urls)
	if err != nil {
		return texts{}, err
	}

	reprints, err := s.reprints(ctx, ownerID, urls)
	if err != nil {
		return texts{}, err
	}

	return texts{sketches: sketches, reprints: reprints}, nil
}

// reprints finds the pairs of pages that share reprintSentences sentences or
// more. Only pairs of facts that were compared are looked at: a sentence in
// two places is a claim in two places, close enough to have been asked about.
func (s *PostgresStore) reprints(ctx context.Context, ownerID string, urls []string) (map[[2]string]bool, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT fa.url, fa.quote, fb.url, fb.quote FROM fact_links l
		JOIN facts fa ON fa.id = l.a JOIN facts fb ON fb.id = l.b
		WHERE fa.url = ANY($1) AND fb.url = ANY($1) AND fa.url <> fb.url AND fa.stale_at IS NULL AND fb.stale_at IS NULL
			AND (fa.submitted_by IS NULL OR fa.submitted_by = nullif($2, '')::uuid)
			AND (fb.submitted_by IS NULL OR fb.submitted_by = nullif($2, '')::uuid)`, urls, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// Each page's side of what the two share, kept apart: one page's facts
	// may quote one sentence several ways, cut with a neighbour or without.
	shared := map[[2]string]*[2][]string{}

	for rows.Next() {
		var a, b statement
		if err := rows.Scan(&a.url, &a.quote, &b.url, &b.quote); err != nil {
			return nil, err
		}

		if !copies.SameWords(a.quote, b.quote) {
			continue
		}

		if a.url > b.url {
			a, b = b, a
		}

		k := key(a.url, b.url)
		if shared[k] == nil {
			shared[k] = &[2][]string{}
		}

		sides := shared[k]
		if !slices.Contains(sides[0], a.quote) {
			sides[0] = append(sides[0], a.quote)
		}

		if !slices.Contains(sides[1], b.quote) {
			sides[1] = append(sides[1], b.quote)
		}
	}

	out := map[[2]string]bool{}

	for k, sides := range shared {
		if min(sentencesAmong(sides[0]), sentencesAmong(sides[1])) >= reprintSentences {
			out[k] = true
		}
	}

	return out, rows.Err()
}

// sentencesAmong counts the sentences a page's quotes stand for: quotes with
// the same words, a sentence cut alone and with its neighbour, are one.
func sentencesAmong(quotes []string) int {
	one := newSets(len(quotes))

	for i := range quotes {
		for j := i + 1; j < len(quotes); j++ {
			if copies.SameWords(quotes[i], quotes[j]) {
				one.join(i, j)
			}
		}
	}

	return one.count()
}

// sets is a union-find over items 0..n-1.
type sets []int

func newSets(n int) sets {
	s := make(sets, n)
	for i := range s {
		s[i] = i
	}

	return s
}

func (s sets) find(i int) int {
	for s[i] != i {
		s[i] = s[s[i]]
		i = s[i]
	}

	return i
}

func (s sets) join(i, j int) { s[s.find(i)] = s.find(j) }

// count is how many sets there are.
func (s sets) count() int {
	n := 0

	for i := range s {
		if s.find(i) == i {
			n++
		}
	}

	return n
}

// sketches reads the stored sketches of the pages that have one.
func (s *PostgresStore) sketches(ctx context.Context, urls []string) (map[string]copies.Sketch, error) {
	rows, err := s.pool.Query(ctx, `SELECT url, sketch FROM page_reviews WHERE url = ANY($1) AND length(sketch) > 0`, urls)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]copies.Sketch{}

	for rows.Next() {
		var (
			url    string
			sketch []byte
		)

		if err := rows.Scan(&url, &sketch); err != nil {
			return nil, err
		}

		if sk := copies.SketchFrom(sketch); sk != nil {
			out[url] = sk
		}
	}

	return out, rows.Err()
}
