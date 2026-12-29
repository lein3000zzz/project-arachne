package facts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Due is a lab page whose reviewed version has not been digested in full.
type Due struct {
	URL        string
	ReviewHash string
	ReviewedAt time.Time
}

// ChunkText is one chunk of a page's indexed version.
type ChunkText struct {
	Ordinal int
	Text    string
}

// Digested is what one chunk gave.
type Digested struct {
	Ordinal  int
	TextHash string
	Facts    []Fact
	Rejected int
	Seconds  float64
	Model    string
	Error    string
}

type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// TextHash names a chunk's text, white space aside.
func TextHash(text string) string {
	sum := sha256.Sum256([]byte(Normalize(text)))
	return hex.EncodeToString(sum[:16])
}

// skipHold is how long a page the digester could not digest waits before it
// is tried again; a new review of it ends the wait at once.
const skipHold = time.Hour

// heldPages is the pages each lab holds, brought in by a source or assigned to
// it, with when; a page held both ways is there twice.
const heldPages = `
	SELECT s.lab_id, p.url, sp.added_at FROM source_pages sp
	JOIN sources s ON s.id = sp.source_id
	JOIN pages p ON p.id = sp.page_id
	UNION ALL
	SELECT tp.lab_id, p.url, tp.created_at FROM topic_pages tp
	JOIN pages p ON p.url = tp.page_url`

// duePages is every page Due may list; $1 is skipHold in seconds.
const duePages = `
	SELECT r.url, r.content_hash, r.reviewed_at, k.skipped_at FROM page_reviews r
	JOIN pages p ON p.url = r.url
	LEFT JOIN fact_pages f ON f.url = r.url
	LEFT JOIN fact_skips k ON k.url = r.url AND k.review_hash = r.content_hash
	WHERE r.decision = 'index'
	  AND (EXISTS (SELECT 1 FROM source_pages sp WHERE sp.page_id = p.id)
	       OR (p.status BETWEEN 200 AND 299
	           AND EXISTS (SELECT 1 FROM topic_pages tp WHERE tp.page_url = p.url)))
	  AND (k.url IS NULL OR k.skipped_at < now() - $1 * interval '1 second')
	  AND (f.url IS NULL OR f.review_hash <> r.content_hash
	       OR NOT f.planned <@ coalesce((SELECT array_agg(c.ordinal) FROM fact_chunks c
	                                     WHERE c.url = f.url AND c.index_hash = f.index_hash), '{}'))`

// Due lists lab pages - brought in by a source, or assigned to the lab and
// fetched - kept on review, whose reviewed version is not the one
// digested or whose planned chunks are not all done; oldest review first. A
// page skipped for this version waits out its hold, so pages that cannot be
// digested never fill a sweep.
func (s *PostgresStore) Due(ctx context.Context, limit int) ([]Due, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT url, content_hash, reviewed_at FROM (`+duePages+`) due
		ORDER BY skipped_at NULLS FIRST, reviewed_at
		LIMIT $2`, skipHold.Seconds(), limit)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Due, error) {
		var d Due
		err := row.Scan(&d.URL, &d.ReviewHash, &d.ReviewedAt)

		return d, err
	})
}

// LabDigest is how far digesting a lab's pages has come.
type LabDigest struct {
	OwnerID string
	LabID   string
	// Its pages still to digest.
	Due []Due
}

// LabsDigesting is the labs that hold any of the pages, and those named.
func (s *PostgresStore) LabsDigesting(ctx context.Context, urls, labIDs []string) ([]LabDigest, error) {
	rows, err := s.pool.Query(ctx, `
		WITH held AS (`+heldPages+`), due AS (`+duePages+`)
		SELECT DISTINCT l.owner_id::text, l.id::text, d.url, d.content_hash, d.reviewed_at FROM labs l
		LEFT JOIN (held h JOIN due d ON d.url = h.url) ON h.lab_id = l.id
		WHERE l.id IN (SELECT lab_id FROM held WHERE url = ANY($2)) OR l.id = ANY($3::uuid[])
		ORDER BY 2, 3`, skipHold.Seconds(), urls, labIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LabDigest

	for rows.Next() {
		var (
			owner, lab string
			url, hash  *string
			reviewed   *time.Time
		)

		if err := rows.Scan(&owner, &lab, &url, &hash, &reviewed); err != nil {
			return nil, err
		}

		if len(out) == 0 || out[len(out)-1].LabID != lab {
			out = append(out, LabDigest{OwnerID: owner, LabID: lab})
		}

		if url != nil {
			last := &out[len(out)-1]
			last.Due = append(last.Due, Due{URL: *url, ReviewHash: *hash, ReviewedAt: *reviewed})
		}
	}

	return out, rows.Err()
}

// Skip holds a page back: its reviewed version cannot be digested yet.
func (s *PostgresStore) Skip(ctx context.Context, url, reviewHash, reason string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO fact_skips (url, review_hash, reason) VALUES ($1, $2, $3)
		ON CONFLICT (url) DO UPDATE SET review_hash = $2, reason = $3, skipped_at = now()`, url, reviewHash, reason)

	return err
}

// Version records the indexed version of a page about to be digested.
// Facts of an earlier version whose quote the page still holds carry over,
// to the chunk that holds it; the rest go stale. A chunk with the same text
// as one digested before is not digested again: its record carries over.
func (s *PostgresStore) Version(ctx context.Context, url, reviewHash, indexHash string, planned []int, chunks []ChunkText) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM fact_pages WHERE url = $1 FOR UPDATE`, url); err != nil {
			return err
		}

		rows, err := tx.Query(ctx, `SELECT id, quote FROM facts WHERE url = $1 AND stale_at IS NULL AND index_hash <> $2`, url, indexHash)
		if err != nil {
			return err
		}

		type old struct{ id, quote string }

		olds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (old, error) {
			var o old
			err := row.Scan(&o.id, &o.quote)

			return o, err
		})
		if err != nil {
			return err
		}

		texts := make([]string, len(chunks))
		for i, c := range chunks {
			texts[i] = Normalize(c.Text)
		}

		for _, o := range olds {
			at := -1

			// Submitted claims were once kept with the page's own line breaks.
			normal := Normalize(o.quote)

			for i := range chunks {
				if strings.Contains(texts[i], o.quote) || strings.Contains(texts[i], normal) {
					at = chunks[i].Ordinal
					break
				}
			}

			if at < 0 {
				_, err = tx.Exec(ctx, `UPDATE facts SET stale_at = now() WHERE id = $1`, o.id)
			} else {
				_, err = tx.Exec(ctx, `UPDATE facts SET index_hash = $2, ordinal = $3 WHERE id = $1`, o.id, indexHash, at)
			}

			if err != nil {
				return err
			}
		}

		for _, c := range chunks {
			if _, err := tx.Exec(ctx, `
				INSERT INTO fact_chunks (url, index_hash, ordinal, text_hash, facts, rejected, seconds, model, error)
				SELECT url, $2, $3, text_hash, facts, rejected, 0, 'carried over', error FROM fact_chunks
				WHERE url = $1 AND text_hash = $4 AND index_hash <> $2
				ORDER BY digested_at DESC LIMIT 1
				ON CONFLICT DO NOTHING`, url, indexHash, c.Ordinal, TextHash(c.Text)); err != nil {
				return err
			}
		}

		_, err = tx.Exec(ctx, `
			INSERT INTO fact_pages (url, review_hash, index_hash, planned) VALUES ($1, $2, $3, $4)
			ON CONFLICT (url) DO UPDATE SET review_hash = $2, index_hash = $3, planned = $4, updated_at = now()`,
			url, reviewHash, indexHash, planned)
		if err != nil {
			return err
		}

		_, err = tx.Exec(ctx, `DELETE FROM fact_skips WHERE url = $1`, url)

		return err
	})
}

// Undigested is those of the ordinals the version has no record of.
func (s *PostgresStore) Undigested(ctx context.Context, url, indexHash string, ordinals []int) ([]int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT o FROM unnest($3::integer[]) o
		WHERE NOT EXISTS (SELECT 1 FROM fact_chunks c WHERE c.url = $1 AND c.index_hash = $2 AND c.ordinal = o)
		ORDER BY o`, url, indexHash, ordinals)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, pgx.RowTo[int])
}

// SaveChunk records a digested chunk and its facts; a fact whose quote the
// page has a live fact for already - carried over from an earlier version -
// is not added twice. A claim an agent submitted on the quote does not count:
// its submitter alone sees it. Saving the same chunk again changes nothing.
func (s *PostgresStore) SaveChunk(ctx context.Context, url, indexHash string, d Digested) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO fact_chunks (url, index_hash, ordinal, text_hash, facts, rejected, seconds, model, error)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT DO NOTHING`,
			url, indexHash, d.Ordinal, d.TextHash, len(d.Facts), d.Rejected, d.Seconds, d.Model, d.Error)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}

		for _, f := range d.Facts {
			if _, err := tx.Exec(ctx, `
				INSERT INTO facts (url, index_hash, ordinal, claim, about, quote, model)
				SELECT $1, $2, $3, $4, $5, $6, $7
				WHERE NOT EXISTS (SELECT 1 FROM facts WHERE url = $1 AND quote = $6 AND stale_at IS NULL AND submitted_by IS NULL)`,
				url, indexHash, d.Ordinal, f.Claim, f.About, f.Quote, d.Model); err != nil {
				return err
			}
		}

		return nil
	})
}

// Any constant nothing else locks on: one digester at a time per database,
// however many search servers run.
const digestLockKey = 0x66616374

// Lead holds the digesting lock until release; ok is false when another
// process holds it.
func (s *PostgresStore) Lead(ctx context.Context) (release func(), ok bool, err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}

	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, digestLockKey).Scan(&ok); err != nil || !ok {
		conn.Release()
		return nil, false, err
	}

	return func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, digestLockKey)
		conn.Release()
	}, true, nil
}
