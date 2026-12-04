package facts

import (
	"context"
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
	parent := make([]int, len(stated))
	for i := range parent {
		parent[i] = i
	}

	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}

		return i
	}

	for i := range stated {
		for j := i + 1; j < len(stated); j++ {
			a, b := stated[i], stated[j]
			if t.one(a.url, b.url) || copies.SameWords(a.quote, b.quote) {
				parent[find(i)] = find(j)
			}
		}
	}

	n := 0

	for i := range stated {
		if find(i) == i {
			n++
		}
	}

	return n
}

// textsOf reads what tells the pages given apart: their stored sketches, and
// the sentences their facts share with each other's.
func (s *PostgresStore) textsOf(ctx context.Context, urls []string) (texts, error) {
	sketches, err := s.sketches(ctx, urls)
	if err != nil {
		return texts{}, err
	}

	reprints, err := s.reprints(ctx, urls)
	if err != nil {
		return texts{}, err
	}

	return texts{sketches: sketches, reprints: reprints}, nil
}

// reprints finds the pairs of pages that share reprintSentences sentences or
// more. Only pairs of facts that were compared are looked at: a sentence in
// two places is a claim in two places, close enough to have been asked about.
func (s *PostgresStore) reprints(ctx context.Context, urls []string) (map[[2]string]bool, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT fa.url, fa.quote, fb.url, fb.quote FROM fact_links l
		JOIN facts fa ON fa.id = l.a JOIN facts fb ON fb.id = l.b
		WHERE fa.url = ANY($1) AND fb.url = ANY($1) AND fa.url <> fb.url AND fa.stale_at IS NULL AND fb.stale_at IS NULL`, urls)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	shared := map[[2]string]map[string]bool{}

	for rows.Next() {
		var a, b statement
		if err := rows.Scan(&a.url, &a.quote, &b.url, &b.quote); err != nil {
			return nil, err
		}

		if !copies.SameWords(a.quote, b.quote) {
			continue
		}

		k := key(a.url, b.url)
		if shared[k] == nil {
			shared[k] = map[string]bool{}
		}

		// Two facts may rest on one sentence of a page: it is shared once.
		if a.url > b.url {
			a = b
		}

		shared[k][a.quote] = true
	}

	out := map[[2]string]bool{}

	for k, sentences := range shared {
		if len(sentences) >= reprintSentences {
			out[k] = true
		}
	}

	return out, rows.Err()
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
