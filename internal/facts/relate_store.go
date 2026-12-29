package facts

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// labFactIDs is each lab's live facts embedded by the model given, by id, with
// when their page was first added to the lab among the ways it is held now:
// cheap to count, never reading an embedding. A claim an agent submitted is a
// fact of its submitter's labs alone.
const labFactIDs = `
	SELECT h.lab_id, f.id, min(h.added_at) AS added_at FROM facts f
	JOIN (` + heldPages + `) h ON h.url = f.url
	JOIN labs l ON l.id = h.lab_id
	WHERE f.stale_at IS NULL AND f.embed_model = $1 AND f.embedding IS NOT NULL
	  AND (f.submitted_by IS NULL OR f.submitted_by = l.owner_id)
	GROUP BY h.lab_id, f.id`

// labSignatures is how each lab's facts stand: it changes when they do.
const labSignatures = `SELECT lab_id, count(*) || ':' || max(id::text) AS signature FROM (` + labFactIDs + `) lf GROUP BY lab_id`

func (s *PostgresStore) Unembedded(ctx context.Context, model string, limit int) ([]Claim, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, url, claim FROM facts WHERE stale_at IS NULL AND (embedding IS NULL OR embed_model <> $1)
		ORDER BY id LIMIT $2`, model, limit)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Claim, error) {
		var c Claim
		err := row.Scan(&c.ID, &c.URL, &c.Text)

		return c, err
	})
}

func (s *PostgresStore) SaveEmbeddings(ctx context.Context, model string, claims []Claim) error {
	batch := &pgx.Batch{}
	for _, c := range claims {
		batch.Queue(`UPDATE facts SET embedding = $2, embed_model = $3 WHERE id = $1`, c.ID, c.Vector, model)
	}

	return s.pool.SendBatch(ctx, batch).Close()
}

func (s *PostgresStore) LabsToRelate(ctx context.Context, model, state string) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `
		WITH now AS (`+labSignatures+`)
		SELECT now.lab_id, now.signature FROM now
		LEFT JOIN fact_lab_state st ON st.lab_id = now.lab_id
		WHERE st.signature IS DISTINCT FROM now.signature OR st.embed_model IS DISTINCT FROM $2`, model, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]string{}

	for rows.Next() {
		var lab, signature string
		if err := rows.Scan(&lab, &signature); err != nil {
			return nil, err
		}

		out[lab] = signature
	}

	return out, rows.Err()
}

// TopicPairs is every two topics of one owner that have facts, the nearest
// first: one holding the other, at any depth, then those under one parent or
// marked related, then the rest.
func (s *PostgresStore) TopicPairs(ctx context.Context, model string) ([]TopicPair, error) {
	rows, err := s.pool.Query(ctx, `
		WITH RECURSIVE now AS (`+labSignatures+`),
		holds AS (
			SELECT owner_id, parent_id, child_id FROM theme_relations WHERE relation = 'contains'
			UNION
			SELECT h.owner_id, h.parent_id, t.child_id FROM holds h
			JOIN theme_relations t ON t.parent_id = h.child_id AND t.owner_id = h.owner_id AND t.relation = 'contains'
		),
		near AS (
			SELECT owner_id, parent_id AS x, child_id AS y, 0 AS distance FROM holds
			UNION ALL
			SELECT owner_id, parent_id, child_id, 1 FROM theme_relations WHERE relation = 'related'
			UNION ALL
			SELECT a.owner_id, a.child_id, b.child_id, 1 FROM theme_relations a
			JOIN theme_relations b ON b.parent_id = a.parent_id AND b.owner_id = a.owner_id AND b.relation = 'contains'
			WHERE a.relation = 'contains'
		),
		nearest AS (SELECT owner_id, least(x, y) AS a, greatest(x, y) AS b, min(distance) AS distance FROM near GROUP BY 1, 2, 3)
		SELECT a.lab_id::text, b.lab_id::text, a.signature || '|' || b.signature, coalesce(n.distance, 2) FROM now a
		JOIN labs la ON la.id = a.lab_id
		JOIN labs lb ON lb.owner_id = la.owner_id AND lb.id > la.id
		JOIN now b ON b.lab_id = lb.id
		LEFT JOIN nearest n ON n.owner_id = la.owner_id AND n.a = la.id AND n.b = lb.id
		ORDER BY 4, 1, 2`, model)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TopicPair, error) {
		var p TopicPair
		err := row.Scan(&p.A, &p.B, &p.Signature, &p.Distance)

		return p, err
	})
}

func (s *PostgresStore) LabClaims(ctx context.Context, labID, model string) ([]Claim, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT f.id, f.url, f.claim, f.about, coalesce(p.title, ''), f.quote, f.embedding, lf.added_at FROM facts f
		JOIN (`+labFactIDs+`) lf ON lf.id = f.id
		JOIN pages p ON p.url = f.url
		WHERE lf.lab_id = $2
		ORDER BY f.id`, model, labID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Claim, error) {
		var c Claim
		err := row.Scan(&c.ID, &c.URL, &c.Text, &c.About, &c.Title, &c.Quote, &c.Vector, &c.Added)

		return c, err
	})
}

// LabState is how far relating the lab's facts got, and how (embed_model
// keeps the embedder and the way pairs were picked): every pair with a fact up
// to upto, or of a page added to the lab by added, has been asked about. related_at keeps the latest page added that relating
// saw, not the clock when it ended: a page added while pairs were asked
// would fall behind that.
func (s *PostgresStore) LabState(ctx context.Context, labID string) (upto string, added time.Time, state string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT related_upto, related_at, embed_model FROM fact_lab_state WHERE lab_id = $1`, labID).Scan(&upto, &added, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, "", nil
	}

	return upto, added, state, err
}

func (s *PostgresStore) Compared(ctx context.Context, ids []string) (map[[2]string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT a, b FROM fact_links WHERE a = ANY($1) AND b = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[[2]string]bool{}

	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}

		out[[2]string{a, b}] = true
	}

	return out, rows.Err()
}

func (s *PostgresStore) SaveLink(ctx context.Context, a, b, relation string, similarity float64, model string) error {
	k := key(a, b)

	_, err := s.pool.Exec(ctx, `
		INSERT INTO fact_links (a, b, relation, similarity, model) VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
		k[0], k[1], relation, similarity, model)

	return err
}

func (s *PostgresStore) SetLabState(ctx context.Context, labID, model, signature, upto string, added time.Time, state string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// A merge holds the lab until it commits: only then is it seen below.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM labs WHERE id = $1 FOR KEY SHARE`, labID); err != nil {
			return err
		}

		_, err := tx.Exec(ctx, `
		WITH now AS (`+labSignatures+`)
		INSERT INTO fact_lab_state (lab_id, signature, related_upto, related_at, embed_model)
		SELECT lab_id, signature, $4::text, $5::timestamptz, $6::text FROM now WHERE lab_id = $2 AND signature = $3
		ON CONFLICT (lab_id) DO UPDATE SET signature = EXCLUDED.signature, related_upto = EXCLUDED.related_upto,
			related_at = EXCLUDED.related_at, embed_model = EXCLUDED.embed_model`,
			model, labID, signature, upto, added, state)

		return err
	})
}
