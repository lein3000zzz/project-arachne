package brain

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const invalidTextRepresentation = "22P02"

var _ Store = (*PostgresStore)(nil)

type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == invalidTextRepresentation
}

const topicSummaryCTE = `
	WITH user_labs AS (
		SELECT id, name, slug, topic, intent_preset, custom_intent, coalesce(tags, '{}') AS tags, updated_at
		FROM labs
		WHERE owner_id = $1
	),
	lab_urls AS (
		SELECT s.lab_id, p.url
		FROM user_labs ul
		JOIN sources s ON s.lab_id = ul.id
		JOIN source_pages sp ON sp.source_id = s.id
		JOIN pages p ON p.id = sp.page_id
		WHERE p.status BETWEEN 200 AND 299
		UNION
		SELECT tp.lab_id, tp.page_url AS url
		FROM user_labs ul
		JOIN topic_pages tp ON tp.lab_id = ul.id
	),
	url_claims AS (
		SELECT
			f.url,
			count(*)::int AS claim_count,
			count(*) FILTER (WHERE EXISTS (
				SELECT 1
				FROM fact_links fl
				JOIN facts f2 ON f2.id = CASE WHEN fl.a = f.id THEN fl.b ELSE fl.a END
				WHERE (fl.a = f.id OR fl.b = f.id)
				  AND fl.relation = 'contradict'
				  AND f2.stale_at IS NULL
				  AND (f2.submitted_by IS NULL OR f2.submitted_by = $1)
			))::int AS contested_count
		FROM facts f
		WHERE f.stale_at IS NULL
		  AND (f.submitted_by IS NULL OR f.submitted_by = $1)
		  AND f.url IN (SELECT DISTINCT url FROM lab_urls)
		GROUP BY f.url
	),
	lab_stats AS (
		SELECT
			lu.lab_id,
			count(DISTINCT lu.url)::int AS page_count,
			coalesce(sum(uc.claim_count), 0)::int AS claim_count,
			coalesce(sum(uc.contested_count), 0)::int AS contested_count,
			max(EXTRACT(YEAR FROM p.published_at)::int) AS page_newest_year
		FROM lab_urls lu
		LEFT JOIN url_claims uc ON uc.url = lu.url
		LEFT JOIN pages p ON p.url = lu.url AND p.published_at IS NOT NULL
		GROUP BY lu.lab_id
	),
	work_years AS (
		SELECT w.lab_id, max(w.year) AS work_newest_year
		FROM user_labs ul
		JOIN works w ON w.lab_id = ul.id
		WHERE w.year IS NOT NULL AND w.year > 0
		GROUP BY w.lab_id
	)
	SELECT
		ul.id::text,
		ul.name,
		ul.slug,
		ul.topic,
		ul.intent_preset,
		ul.custom_intent,
		ul.tags,
		coalesce(ls.page_count, 0)::int,
		coalesce(ls.claim_count, 0)::int,
		coalesce(ls.contested_count, 0)::int,
		coalesce(GREATEST(coalesce(ls.page_newest_year, 0), coalesce(wy.work_newest_year, 0)), 0)::int,
		ul.updated_at
	FROM user_labs ul
	LEFT JOIN lab_stats ls ON ls.lab_id = ul.id
	LEFT JOIN work_years wy ON wy.lab_id = ul.id`

func scanTopicSummary(row pgx.CollectableRow) (TopicSummary, error) {
	var (
		t       TopicSummary
		rawID   string
		rawTags []string
	)

	err := row.Scan(
		&rawID,
		&t.Name,
		&t.Slug,
		&t.Description,
		&t.IntentPreset,
		&t.CustomIntent,
		&rawTags,
		&t.PageCount,
		&t.ClaimCount,
		&t.ContestedCount,
		&t.NewestYear,
		&t.UpdatedAt,
	)
	if err != nil {
		return TopicSummary{}, err
	}

	t.ID, err = uuid.Parse(rawID)
	if err != nil {
		return TopicSummary{}, err
	}
	t.Tags = NormalizeTags(rawTags)

	return t, nil
}

func (s *PostgresStore) ListTopics(ctx context.Context, ownerID string) ([]TopicSummary, error) {
	rows, err := s.pool.Query(ctx, topicSummaryCTE+` ORDER BY ul.updated_at DESC, ul.id DESC`, ownerID)
	if isInvalidUUID(err) {
		return []TopicSummary{}, nil
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, scanTopicSummary)
}

func (s *PostgresStore) UserTopicIDs(ctx context.Context, ownerID string) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text FROM labs WHERE owner_id = $1 ORDER BY id`, ownerID)
	if isInvalidUUID(err) {
		return []uuid.UUID{}, nil
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (uuid.UUID, error) {
		var raw string
		if err := row.Scan(&raw); err != nil {
			return uuid.Nil, err
		}

		return uuid.Parse(raw)
	})
}

func (s *PostgresStore) TopicPageURLs(ctx context.Context, topicIDs []uuid.UUID) (map[uuid.UUID][]string, error) {
	out := make(map[uuid.UUID][]string, len(topicIDs))
	if len(topicIDs) == 0 {
		return out, nil
	}

	rawIDs := make([]string, len(topicIDs))
	for i, id := range topicIDs {
		rawIDs[i] = id.String()
	}

	rows, err := s.pool.Query(ctx, `
		SELECT s.lab_id::text, p.url
		FROM sources s
		JOIN source_pages sp ON sp.source_id = s.id
		JOIN pages p ON p.id = sp.page_id
		WHERE s.lab_id = ANY($1::uuid[]) AND p.status BETWEEN 200 AND 299
		UNION
		SELECT tp.lab_id::text, tp.page_url AS url
		FROM topic_pages tp
		WHERE tp.lab_id = ANY($1::uuid[])
		ORDER BY 1, 2`, rawIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var rawID, pageURL string
		if err := rows.Scan(&rawID, &pageURL); err != nil {
			return nil, err
		}

		id, err := uuid.Parse(rawID)
		if err != nil {
			return nil, err
		}

		out[id] = append(out[id], pageURL)
	}

	return out, rows.Err()
}

func (s *PostgresStore) PageClaimCounts(ctx context.Context, ownerID string, pageURLs []string) (map[string]int, error) {
	out := make(map[string]int, len(pageURLs))
	if len(pageURLs) == 0 {
		return out, nil
	}

	rows, err := s.pool.Query(ctx, `
		SELECT url, count(*)::int
		FROM facts
		WHERE stale_at IS NULL AND url = ANY($1::text[])
		  AND (submitted_by IS NULL OR submitted_by = $2)
		GROUP BY url`, pageURLs, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			u string
			n int
		)
		if err := rows.Scan(&u, &n); err != nil {
			return nil, err
		}

		out[u] = n
	}

	return out, rows.Err()
}

func (s *PostgresStore) TagPage(ctx context.Context, ownerID string, topicID uuid.UUID, pageURL, assignedBy string) error {
	var id string

	err := s.pool.QueryRow(ctx, `
		INSERT INTO topic_pages (lab_id, page_url, assigned_by)
		SELECT id, $3, $4 FROM labs WHERE id = $1 AND owner_id = $2
		ON CONFLICT (lab_id, page_url) DO UPDATE SET assigned_by = EXCLUDED.assigned_by
		RETURNING lab_id::text`,
		topicID.String(), ownerID, pageURL, assignedBy).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return ErrNotFound
	}

	return err
}

func (s *PostgresStore) UntagPage(ctx context.Context, ownerID string, topicID uuid.UUID, pageURL string) error {
	var owned bool

	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM labs WHERE id = $1 AND owner_id = $2)`,
		topicID.String(), ownerID).Scan(&owned)
	if isInvalidUUID(err) || (err == nil && !owned) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	_, err = s.pool.Exec(ctx, `DELETE FROM topic_pages WHERE lab_id = $1 AND page_url = $2`,
		topicID.String(), pageURL)

	return err
}

func (s *PostgresStore) TopicsForPage(ctx context.Context, ownerID string, pageURL string) ([]TopicSummary, error) {
	rows, err := s.pool.Query(ctx, topicSummaryCTE+`
		WHERE EXISTS (SELECT 1 FROM lab_urls lu WHERE lu.lab_id = ul.id AND lu.url = $2)
		ORDER BY ul.updated_at DESC, ul.id DESC`, ownerID, pageURL)
	if isInvalidUUID(err) {
		return []TopicSummary{}, nil
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, scanTopicSummary)
}

func (s *PostgresStore) TopicTags(ctx context.Context, ownerID string) (map[uuid.UUID][]string, error) {
	out := make(map[uuid.UUID][]string)
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, coalesce(tags, '{}')
		FROM labs
		WHERE owner_id = $1 AND cardinality(tags) > 0
		ORDER BY id`, ownerID)
	if isInvalidUUID(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			rawID   string
			rawTags []string
		)
		if err := rows.Scan(&rawID, &rawTags); err != nil {
			return nil, err
		}

		id, err := uuid.Parse(rawID)
		if err != nil {
			return nil, err
		}

		if norm := NormalizeTags(rawTags); len(norm) > 0 {
			out[id] = norm
		}
	}

	return out, rows.Err()
}

func (s *PostgresStore) PageTags(ctx context.Context, ownerID string) (map[string][]string, error) {
	out := make(map[string][]string)
	rows, err := s.pool.Query(ctx, `
		SELECT page_url, tag
		FROM page_tags
		WHERE owner_id = $1
		ORDER BY page_url, tag`, ownerID)
	if isInvalidUUID(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var pageURL, tag string
		if err := rows.Scan(&pageURL, &tag); err != nil {
			return nil, err
		}
		if norm := NormalizeTag(tag); norm != "" {
			out[pageURL] = append(out[pageURL], norm)
		}
	}

	return out, rows.Err()
}

func (s *PostgresStore) SetTopicTags(ctx context.Context, ownerID string, topicID uuid.UUID, tags []string) error {
	norm := NormalizeTags(tags)
	if norm == nil {
		norm = []string{}
	}

	var id string
	err := s.pool.QueryRow(ctx, `
		UPDATE labs
		SET tags = $3, updated_at = now()
		WHERE id = $1 AND owner_id = $2
		RETURNING id::text`,
		topicID.String(), ownerID, norm).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return ErrNotFound
	}

	return err
}

func (s *PostgresStore) SetPageTags(ctx context.Context, ownerID string, pageURL string, tags []string) error {
	norm := NormalizeTags(tags)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM page_tags WHERE owner_id = $1 AND page_url = $2`, ownerID, pageURL); err != nil {
		if isInvalidUUID(err) {
			return fmt.Errorf("%w: invalid owner_id", ErrInvalid)
		}
		return err
	}

	if len(norm) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO page_tags (owner_id, page_url, tag)
			SELECT $1::uuid, $2::text, unnest($3::text[])
			ON CONFLICT (owner_id, page_url, tag) DO NOTHING`,
			ownerID, pageURL, norm); err != nil {
			if isInvalidUUID(err) {
				return fmt.Errorf("%w: invalid owner_id", ErrInvalid)
			}
			return err
		}
	}

	return tx.Commit(ctx)
}

func (s *PostgresStore) TopicTagEvidence(ctx context.Context, ownerID string, topicID uuid.UUID) (TopicTagEvidence, error) {
	var (
		ev          TopicTagEvidence
		rawRejected []string
	)

	err := s.pool.QueryRow(ctx, `
		SELECT name, topic, coalesce(rejected_tags, '{}')
		FROM labs
		WHERE id = $1 AND owner_id = $2`,
		topicID.String(), ownerID).Scan(&ev.Name, &ev.Description, &rawRejected)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return TopicTagEvidence{}, ErrNotFound
	}
	if err != nil {
		return TopicTagEvidence{}, err
	}
	ev.RejectedTags = NormalizeTags(rawRejected)

	subRows, err := s.pool.Query(ctx, `
		SELECT name
		FROM lab_subtopics
		WHERE lab_id = $1 AND name <> ''
		ORDER BY position, id
		LIMIT 200`, topicID.String())
	if err != nil {
		return TopicTagEvidence{}, err
	}
	ev.Subtopics, err = pgx.CollectRows(subRows, pgx.RowTo[string])
	if err != nil {
		return TopicTagEvidence{}, err
	}

	titleRows, err := s.pool.Query(ctx, `
		WITH lab_urls AS (
			SELECT p.url
			FROM sources s
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE s.lab_id = $1 AND p.status BETWEEN 200 AND 299
			UNION
			SELECT tp.page_url AS url
			FROM topic_pages tp
			WHERE tp.lab_id = $1
		)
		SELECT DISTINCT title FROM (
			SELECT coalesce(p.title, '') AS title
			FROM pages p
			JOIN lab_urls lu ON lu.url = p.url
			WHERE coalesce(p.title, '') <> ''
			UNION ALL
			SELECT w.title
			FROM works w
			WHERE w.lab_id = $1 AND w.verdict <> 'drop' AND w.title <> ''
		) t
		ORDER BY title
		LIMIT 200`, topicID.String())
	if err != nil {
		return TopicTagEvidence{}, err
	}
	ev.SourceTitles, err = pgx.CollectRows(titleRows, pgx.RowTo[string])
	if err != nil {
		return TopicTagEvidence{}, err
	}

	subjectRows, err := s.pool.Query(ctx, `
		WITH lab_urls AS (
			SELECT p.url
			FROM sources s
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE s.lab_id = $1 AND p.status BETWEEN 200 AND 299
			UNION
			SELECT tp.page_url AS url
			FROM topic_pages tp
			WHERE tp.lab_id = $1
		)
		SELECT f.about
		FROM facts f
		WHERE f.stale_at IS NULL
		  AND f.about <> ''
		  AND f.url IN (SELECT url FROM lab_urls)
		  AND (f.submitted_by IS NULL OR f.submitted_by = $2)
		ORDER BY f.created_at DESC
		LIMIT 200`, topicID.String(), ownerID)
	if err != nil {
		return TopicTagEvidence{}, err
	}
	ev.Subjects, err = pgx.CollectRows(subjectRows, pgx.RowTo[string])
	if err != nil {
		return TopicTagEvidence{}, err
	}

	return ev, nil
}

func (s *PostgresStore) RejectTopicTag(ctx context.Context, ownerID string, topicID uuid.UUID, tag string) ([]string, error) {
	norm := NormalizeTag(tag)
	if norm == "" {
		return nil, fmt.Errorf("%w: tag is required", ErrInvalid)
	}

	var remaining []string
	err := s.pool.QueryRow(ctx, `
		UPDATE labs
		SET tags = array_remove(coalesce(tags, '{}'), $3),
		    rejected_tags = CASE
		        WHEN $3 = ANY(coalesce(rejected_tags, '{}')) THEN coalesce(rejected_tags, '{}')
		        ELSE array_append(coalesce(rejected_tags, '{}'), $3)
		    END,
		    updated_at = now()
		WHERE id = $1 AND owner_id = $2
		RETURNING coalesce(tags, '{}')`,
		topicID.String(), ownerID, norm).Scan(&remaining)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	out := NormalizeTags(remaining)
	if out == nil {
		return []string{}, nil
	}

	return out, nil
}
