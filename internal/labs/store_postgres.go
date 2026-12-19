package labs

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"web-crawler/internal/copies"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Every call names the owner, and every query checks it: a lab ID alone gets
// nobody into another user's lab.
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

const uniqueViolation = "23505"

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolation
}

const (
	labColumns = `
		l.id, l.name, l.topic, l.created_at, l.updated_at,
		(SELECT count(*) FROM sources s WHERE s.lab_id = l.id),
		(SELECT count(DISTINCT sp.page_id) FROM sources s
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE s.lab_id = l.id AND p.status BETWEEN 200 AND 299),
		(SELECT count(DISTINCT sp.page_id) FROM sources s
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			JOIN page_reviews r ON r.url = p.url
			WHERE s.lab_id = l.id AND p.status BETWEEN 200 AND 299 AND r.decision = 'skip'),
		l.engines, l.watch_hours, l.watch_last_at, l.watch_next_at, l.protocol`

	sourceColumns = `
		s.id, s.lab_id, s.kind, s.url, s.scope, s.max_depth, s.max_links, s.created_at, s.query, s.engines, s.reason,
		coalesce(s.gathering_id::text, ''), s.cited_by, s.citation, s.filename,
		(SELECT count(*) FROM source_pages sp JOIN pages p ON p.id = sp.page_id
			WHERE sp.source_id = s.id AND p.status BETWEEN 200 AND 299),
		coalesce((SELECT r.id FROM runs r WHERE r.source_id = s.id ORDER BY r.submitted_at DESC LIMIT 1), '')`
)

func scanLab(row pgx.CollectableRow) (Lab, error) {
	var (
		l           Lab
		rawProtocol []byte
	)

	err := row.Scan(&l.ID, &l.Name, &l.Topic, &l.CreatedAt, &l.UpdatedAt, &l.Sources, &l.Pages, &l.SetAside, &l.Engines,
		&l.WatchHours, &l.WatchLastAt, &l.WatchNextAt, &rawProtocol)
	if err != nil {
		return Lab{}, err
	}

	if len(rawProtocol) > 0 {
		if err := json.Unmarshal(rawProtocol, &l.Protocol); err != nil {
			return Lab{}, err
		}
	}

	return l, nil
}

func scanSource(row pgx.CollectableRow) (Source, error) {
	var s Source
	err := row.Scan(&s.ID, &s.LabID, &s.Kind, &s.URL, &s.Scope, &s.MaxDepth, &s.MaxLinks, &s.CreatedAt, &s.Query, &s.Engines, &s.Reason,
		&s.GatheringID, &s.CitedBy, &s.Citation, &s.Filename, &s.Pages, &s.LastRunID)

	return s, err
}

func one[T any](rows pgx.Rows, err error, scan pgx.RowToFunc[T], missing error) (T, error) {
	if err != nil {
		var zero T
		return zero, err
	}

	v, err := pgx.CollectExactlyOneRow(rows, scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, missing
	}

	return v, err
}

func (s *PostgresStore) Create(ctx context.Context, ownerID string, name, topic string, engines []string) (Lab, error) {
	var id string

	err := s.pool.QueryRow(ctx, `INSERT INTO labs (owner_id, name, topic, engines) VALUES ($1, $2, $3, $4) RETURNING id`,
		ownerID, name, topic, engineList(engines)).Scan(&id)
	if isUniqueViolation(err) {
		return Lab{}, ErrNameTaken
	}

	if err != nil {
		return Lab{}, err
	}

	return s.Get(ctx, ownerID, id)
}

func (s *PostgresStore) Get(ctx context.Context, ownerID, labID string) (Lab, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+labColumns+` FROM labs l WHERE l.id = $1 AND l.owner_id = $2`, labID, ownerID)
	return one(rows, err, scanLab, ErrNotFound)
}

func (s *PostgresStore) List(ctx context.Context, ownerID string) ([]Lab, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+labColumns+` FROM labs l WHERE l.owner_id = $1 ORDER BY l.updated_at DESC, l.id DESC`,
		ownerID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, scanLab)
}

func (s *PostgresStore) Delete(ctx context.Context, ownerID, labID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM labs WHERE id = $1 AND owner_id = $2`, labID, ownerID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	return err
}

func (s *PostgresStore) SetEngines(ctx context.Context, ownerID, labID string, engines []string) (Lab, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE labs SET engines = $3 WHERE id = $1 AND owner_id = $2`, labID, ownerID, engineList(engines))
	if err == nil && tag.RowsAffected() == 0 {
		return Lab{}, ErrNotFound
	}

	if err != nil {
		return Lab{}, err
	}

	return s.Get(ctx, ownerID, labID)
}

func (s *PostgresStore) SetWatch(ctx context.Context, ownerID, labID string, hours int) (Lab, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE labs
		SET watch_hours = $3,
		    watch_next_at = CASE WHEN $3 > 0 THEN now() + make_interval(hours => $3) ELSE NULL END
		WHERE id = $1 AND owner_id = $2`, labID, ownerID, hours)
	if err == nil && tag.RowsAffected() == 0 {
		return Lab{}, ErrNotFound
	}

	if err != nil {
		return Lab{}, err
	}

	return s.Get(ctx, ownerID, labID)
}

func (s *PostgresStore) GetProtocol(ctx context.Context, ownerID, labID string) (Protocol, error) {
	var raw []byte

	err := s.pool.QueryRow(ctx, `SELECT protocol FROM labs WHERE id = $1 AND owner_id = $2`, labID, ownerID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return Protocol{}, ErrNotFound
	}

	if err != nil {
		return Protocol{}, err
	}

	var p Protocol
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return Protocol{}, err
		}
	}

	return p, nil
}

func (s *PostgresStore) SetProtocol(ctx context.Context, ownerID, labID string, protocol Protocol) (Protocol, error) {
	raw, err := json.Marshal(protocol)
	if err != nil {
		return Protocol{}, err
	}

	tag, err := s.pool.Exec(ctx, `UPDATE labs SET protocol = $3, updated_at = now() WHERE id = $1 AND owner_id = $2`, labID, ownerID, raw)
	if err == nil && tag.RowsAffected() == 0 {
		return Protocol{}, ErrNotFound
	}

	if err != nil {
		return Protocol{}, err
	}

	return protocol, nil
}

func (s *PostgresStore) DueWatches(ctx context.Context, now time.Time, limit int) ([]DueWatch, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, owner_id, watch_hours
		FROM labs
		WHERE watch_hours > 0 AND watch_next_at <= $1
		ORDER BY watch_next_at ASC, id ASC
		LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (DueWatch, error) {
		var d DueWatch
		err := row.Scan(&d.ID, &d.OwnerID, &d.WatchHours)
		return d, err
	})
}

func (s *PostgresStore) MarkWatched(ctx context.Context, labID string, at, nextAt time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE labs
		SET watch_last_at = $2,
		    watch_next_at = CASE WHEN watch_hours > 0 THEN $3 ELSE NULL END
		WHERE id = $1`, labID, at, nextAt)

	return err
}

const watchLockKey = 0x6c61627761746368

// TryWatchLock holds the lab watch advisory lock across search processes until release.
func (s *PostgresStore) TryWatchLock(ctx context.Context) (release func(), ok bool, err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}

	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, watchLockKey).Scan(&ok); err != nil || !ok {
		conn.Release()
		return nil, false, err
	}

	return func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, watchLockKey)
		conn.Release()
	}, true, nil
}

func (s *PostgresStore) Rename(ctx context.Context, ownerID, labID, name, topic string) (Lab, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE labs SET name = $3, topic = $4, updated_at = now() WHERE id = $1 AND owner_id = $2`,
		labID, ownerID, name, topic)
	if isUniqueViolation(err) {
		return Lab{}, ErrNameTaken
	}

	if err == nil && tag.RowsAffected() == 0 {
		return Lab{}, ErrNotFound
	}

	if err != nil {
		return Lab{}, err
	}

	return s.Get(ctx, ownerID, labID)
}

// AddSource takes src's URL, scope and limits, and for a search source its
// provenance; the URL must be canonical.
func (s *PostgresStore) AddSource(ctx context.Context, ownerID, labID string, src Source) (Source, error) {
	var id string

	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			INSERT INTO sources (lab_id, kind, url, scope, max_depth, max_links, query, engines, reason, gathering_id, cited_by, citation, filename)
			SELECT id, $3, $4, $5, $6, $7, $8, $9, $10, nullif($11, '')::uuid, $12, $13, $14 FROM labs WHERE id = $1 AND owner_id = $2
			RETURNING id`,
			labID, ownerID, kindOf(src), src.URL, src.Scope, src.MaxDepth, src.MaxLinks, src.Query, engineList(src.Engines), src.Reason,
			src.GatheringID, src.CitedBy, src.Citation, src.Filename).Scan(&id)

		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case isUniqueViolation(err):
			return ErrSourceExists
		case err != nil:
			return err
		}

		_, err = tx.Exec(ctx, `UPDATE labs SET updated_at = now() WHERE id = $1`, labID)

		return err
	})
	if err != nil {
		return Source{}, err
	}

	return s.Source(ctx, ownerID, labID, id)
}

func (s *PostgresStore) Source(ctx context.Context, ownerID, labID, sourceID string) (Source, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+sourceColumns+` FROM sources s JOIN labs l ON l.id = s.lab_id
		WHERE s.id = $1 AND s.lab_id = $2 AND l.owner_id = $3`, sourceID, labID, ownerID)

	return one(rows, err, scanSource, ErrNotFound)
}

func (s *PostgresStore) Sources(ctx context.Context, ownerID, labID string) ([]Source, error) {
	if _, err := s.Get(ctx, ownerID, labID); err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `SELECT `+sourceColumns+` FROM sources s WHERE s.lab_id = $1 ORDER BY s.created_at, s.id`, labID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, scanSource)
}

func (s *PostgresStore) RemoveSource(ctx context.Context, ownerID, labID, sourceID string) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM sources s USING labs l
		WHERE s.id = $1 AND s.lab_id = $2 AND l.id = s.lab_id AND l.owner_id = $3`, sourceID, labID, ownerID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	return err
}

// PageURLs lists the successfully fetched pages of the given labs, each once;
// the labs must all be the owner's.
func (s *PostgresStore) PageURLs(ctx context.Context, ownerID string, labIDs []string) ([]string, error) {
	var owned int

	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM labs WHERE id = ANY($1) AND owner_id = $2`, labIDs, ownerID).
		Scan(&owned); err != nil {
		return nil, err
	}

	if owned != len(labIDs) {
		return nil, ErrNotFound
	}

	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT p.url FROM sources s
		JOIN source_pages sp ON sp.source_id = s.id
		JOIN pages p ON p.id = sp.page_id
		WHERE s.lab_id = ANY($1) AND p.status BETWEEN 200 AND 299
		ORDER BY p.url`, labIDs)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Pages lists a lab's pages, the most recently fetched first, failed fetches
// included so a lab can show what did not work.
func (s *PostgresStore) Pages(ctx context.Context, ownerID, labID string, limit int) ([]Page, error) {
	if _, err := s.Get(ctx, ownerID, labID); err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT p.url, coalesce(p.title, ''), coalesce(p.status, 0), p.fetched_at,
		       r.decision, coalesce(r.reasons, '{}'), coalesce(r.summary, ''), coalesce(r.unreviewed, false)
		FROM pages p LEFT JOIN page_reviews r ON r.url = p.url
		WHERE p.id IN (SELECT sp.page_id FROM sources s JOIN source_pages sp ON sp.source_id = s.id WHERE s.lab_id = $1)
		ORDER BY p.fetched_at DESC NULLS LAST, p.url
		LIMIT $2`, labID, limit)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Page, error) {
		var (
			p        Page
			decision *string
			review   PageReview
		)

		err := row.Scan(&p.URL, &p.Title, &p.Status, &p.FetchedAt, &decision, &review.Reasons, &review.Summary, &review.Unreviewed)
		if decision != nil {
			review.Decision = *decision
			p.Review = &review
		}

		return p, err
	})
}

// QualityPages is every page of the lab with what the quality report reads.
func (s *PostgresStore) QualityPages(ctx context.Context, ownerID, labID string) ([]QualityPage, error) {
	if _, err := s.Get(ctx, ownerID, labID); err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT p.url, p.host, coalesce(p.title, ''), coalesce(p.status, 0), coalesce(r.decision, ''), coalesce(r.reasons, '{}'),
		       coalesce(r.unreviewed, false), coalesce(r.content_hash, ''), r.sketch,
		       CASE WHEN q.dead THEN 'dead' WHEN q.id IS NOT NULL THEN 'waiting' ELSE '' END, coalesce(q.error, '')
		FROM pages p LEFT JOIN page_reviews r ON r.url = p.url
		LEFT JOIN LATERAL (SELECT iq.id, iq.dead, iq.error FROM index_queue iq WHERE iq.url = p.url ORDER BY iq.id DESC LIMIT 1) q ON true
		WHERE p.id IN (SELECT sp.page_id FROM sources s JOIN source_pages sp ON sp.source_id = s.id WHERE s.lab_id = $1)
		ORDER BY p.url`, labID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (QualityPage, error) {
		var (
			p      QualityPage
			sketch []byte
		)

		err := row.Scan(&p.URL, &p.Host, &p.Title, &p.Status, &p.Decision, &p.Reasons, &p.Unreviewed, &p.Hash, &sketch, &p.Queue, &p.QueueError)
		p.Sketch = copies.SketchFrom(sketch)

		return p, err
	})
}

// RetryFailed gives the lab's dead pages in the indexing queue a fresh round
// of tries, and says how many there were. A dead version with a newer one
// queued behind it is dropped instead: the newer one is the page now.
func (s *PostgresStore) RetryFailed(ctx context.Context, ownerID, labID string) (int64, error) {
	if _, err := s.Get(ctx, ownerID, labID); err != nil {
		return 0, err
	}

	var n int64

	err := s.pool.QueryRow(ctx, `
		WITH lab AS (
			SELECT p.url FROM sources s JOIN source_pages sp ON sp.source_id = s.id JOIN pages p ON p.id = sp.page_id WHERE s.lab_id = $1),
		dead AS (
			SELECT d.id, EXISTS (SELECT 1 FROM index_queue n WHERE n.url = d.url AND n.id > d.id) AS superseded
			FROM index_queue d WHERE d.dead AND d.url IN (SELECT url FROM lab)),
		dropped AS (
			DELETE FROM index_queue WHERE id IN (SELECT id FROM dead WHERE superseded)),
		revived AS (
			UPDATE index_queue SET dead = false, attempts = 0, ready_at = now(), error = ''
			WHERE id IN (SELECT id FROM dead WHERE NOT superseded) RETURNING id)
		SELECT count(*) FROM revived`, labID).Scan(&n)

	return n, err
}

// References lists the lab's documents that link to or cite anything, with
// what they do, in order. A document set aside on review offers nothing.
func (s *PostgresStore) References(ctx context.Context, ownerID, labID string) ([]Document, error) {
	if _, err := s.Get(ctx, ownerID, labID); err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		WITH lab_pages AS (
			SELECT DISTINCT sp.page_id FROM sources s JOIN source_pages sp ON sp.source_id = s.id WHERE s.lab_id = $1)
		SELECT p.url, coalesce(p.title, ''), r.url, r.label,
		       EXISTS (SELECT 1 FROM sources s WHERE s.lab_id = $1 AND s.url = r.url)
		       OR EXISTS (SELECT 1 FROM pages q JOIN lab_pages lp ON lp.page_id = q.id WHERE q.url = r.url)
		FROM page_references r
		JOIN lab_pages lp ON lp.page_id = r.page_id
		JOIN pages p ON p.id = r.page_id
		LEFT JOIN page_reviews v ON v.url = p.url
		WHERE v.decision IS DISTINCT FROM 'skip'
		ORDER BY p.url, r.position`, labID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	docs := []Document{}

	for rows.Next() {
		var (
			doc Document
			ref Reference
		)

		if err := rows.Scan(&doc.URL, &doc.Title, &ref.URL, &ref.Label, &ref.InLab); err != nil {
			return nil, err
		}

		if n := len(docs); n == 0 || docs[n-1].URL != doc.URL {
			docs = append(docs, doc)
		}

		last := &docs[len(docs)-1]
		last.References = append(last.References, ref)
	}

	return docs, rows.Err()
}

func kindOf(src Source) string {
	if src.Kind == "" {
		return KindLink
	}

	return src.Kind
}

// engineList keeps NULL out of a NOT NULL array column.
func engineList(engines []string) []string {
	if engines == nil {
		return []string{}
	}

	return engines
}
