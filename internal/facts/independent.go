package facts

import (
	"context"
	"web-crawler/internal/copies"
)

// independent counts the texts among pages: pages whose stored sketches say
// they are one text - a mirror, a re-post, an old URL - count once. Agreement
// is between texts; a copy saying the same thing is not a second source.
func independent(urls []string, sketches map[string]copies.Sketch) int {
	parent := make([]int, len(urls))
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

	for i := range urls {
		for j := i + 1; j < len(urls); j++ {
			a, b := sketches[urls[i]], sketches[urls[j]]
			if len(a) > 0 && len(b) > 0 && copies.Same(a, b) {
				parent[find(i)] = find(j)
			}
		}
	}

	n := 0

	for i := range urls {
		if find(i) == i {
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
