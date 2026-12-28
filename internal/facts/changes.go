package facts

import (
	"context"
	"time"
	"web-crawler/internal/labs"
)

// Changes is what a lab came to know, and stopped knowing, since a time: a
// lab that is kept is read again, and what it says moves.
type Changes struct {
	Since time.Time `json:"since"`
	// Lab pages indexed since, or added to the lab since: a page the shared
	// base held already is new to the lab all the same.
	Pages int `json:"pages"`
	Facts int `json:"facts"`
	// Facts whose page no longer has their sentences.
	Gone int `json:"gone"`
	// Pairs of live facts found to contradict each other.
	Contested int `json:"contested"`
}

// Changes is the lab's changes since a time, its owner's alone.
func (s *LedgerService) Changes(ctx context.Context, ownerID, labID string, since time.Time) (Changes, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	c := Changes{Since: since}

	var exists bool
	if err := s.store.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM labs WHERE id = $1 AND owner_id = $2)`, labID, ownerID).Scan(&exists); err != nil {
		return c, err
	}

	if !exists {
		return c, labs.ErrNotFound
	}

	err := s.store.pool.QueryRow(ctx, `
		WITH lp AS (
			SELECT p.url, min(sp.added_at) AS added_at FROM pages p
			JOIN source_pages sp ON sp.page_id = p.id
			JOIN sources s ON s.id = sp.source_id
			WHERE s.lab_id = $1 GROUP BY p.url),
		lf AS (SELECT f.id, f.created_at, f.stale_at, lp.added_at FROM facts f JOIN lp USING (url)
			WHERE f.submitted_by IS NULL OR f.submitted_by = $3)
		SELECT
			(SELECT count(*) FROM page_reviews r JOIN lp USING (url) WHERE r.decision = 'index' AND (r.reviewed_at > $2 OR lp.added_at > $2)),
			(SELECT count(*) FROM lf WHERE (created_at > $2 OR added_at > $2) AND stale_at IS NULL),
			(SELECT count(*) FROM lf WHERE stale_at > $2),
			(SELECT count(*) FROM fact_links l JOIN lf a ON a.id = l.a JOIN lf b ON b.id = l.b
				WHERE l.relation = 'contradict' AND l.checked_at > $2 AND a.stale_at IS NULL AND b.stale_at IS NULL)`,
		labID, since, ownerID).Scan(&c.Pages, &c.Facts, &c.Gone, &c.Contested)

	return c, err
}
