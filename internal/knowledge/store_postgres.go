package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"web-crawler/internal/cite"
	"web-crawler/internal/copies"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	pgInvalidTextRep = "22P02"
	pgUniqueViol     = "23505"
	pgForeignKeyViol = "23503"
)

var (
	_ KnowledgeStore = (*PostgresStore)(nil)
	_ FactSource     = (*PostgresStore)(nil)
	_ TurnSource     = (*PostgresStore)(nil)
	_ PageVerifier   = (*PostgresStore)(nil)
	_ SketchSource   = (*PostgresStore)(nil)
	_ EvidenceSource = (*PostgresStore)(nil)
	_ ThemeLabeler   = (*PostgresStore)(nil)
	_ QuestionStore  = (*PostgresStore)(nil)
)

// Claims from before submitters were recorded show by their model, which never
// digested their page.
const submittedFact = `(f.submitted_by IS NOT NULL
	OR NOT EXISTS (SELECT 1 FROM fact_chunks c WHERE c.url = f.url AND c.model = f.model))`

// The fetched pages of $2's labs, and those they tagged. A topic_pages or
// page_tags row alone is no page: tagging takes any URL, whether or not the
// index has ever seen it.
const ownerPagesCTE = `
	owner_urls AS (
		SELECT p.url, l.id AS lab_id
		FROM labs l
		JOIN sources s ON s.lab_id = l.id
		JOIN source_pages sp ON sp.source_id = s.id
		JOIN pages p ON p.id = sp.page_id
		WHERE l.owner_id = $2::uuid AND p.status BETWEEN 200 AND 299
		UNION
		SELECT p.url, l.id AS lab_id
		FROM labs l
		JOIN topic_pages tp ON tp.lab_id = l.id
		JOIN pages p ON p.url = tp.page_url
		WHERE l.owner_id = $2::uuid AND p.status BETWEEN 200 AND 299
		UNION
		SELECT p.url, NULL::uuid
		FROM page_tags pt
		JOIN pages p ON p.url = pt.page_url
		WHERE pt.owner_id = $2::uuid AND p.status BETWEEN 200 AND 299
	)`

type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgInvalidTextRep
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViol
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgForeignKeyViol
}

const selectConceptCols = `
	c.id::text,
	c.owner_id::text,
	c.slug,
	c.title,
	c.kind,
	c.summary,
	c.body_markdown,
	c.authorship,
	c.epistemic_status,
	coalesce(c.open_questions, '[]'::jsonb),
	coalesce(c.tags, '{}'),
	coalesce(c.source_urls, '{}'),
	coalesce(c.fact_ids::text[], '{}'),
	coalesce((
		SELECT array_agg(kct.topic_id::text ORDER BY kct.topic_id)
		FROM knowledge_concept_topics kct
		WHERE kct.concept_id = c.id
	), '{}'),
	c.independent_texts,
	c.contested,
	c.driver_name,
	c.model,
	c.created_at,
	c.updated_at`

func scanConcept(row interface{ Scan(dest ...any) error }) (Concept, error) {
	var (
		c          Concept
		openQRaw   []byte
		tags       []string
		sourceURLs []string
		factIDs    []string
		topicIDs   []string
	)

	err := row.Scan(
		&c.ID,
		&c.OwnerID,
		&c.Slug,
		&c.Title,
		&c.Kind,
		&c.Summary,
		&c.BodyMarkdown,
		&c.Authorship,
		&c.EpistemicStatus,
		&openQRaw,
		&tags,
		&sourceURLs,
		&factIDs,
		&topicIDs,
		&c.IndependentTexts,
		&c.Contested,
		&c.DriverName,
		&c.Model,
		&c.CreatedAt,
		&c.UpdatedAt,
	)
	if err != nil {
		return Concept{}, err
	}

	if len(openQRaw) > 0 {
		_ = json.Unmarshal(openQRaw, &c.OpenQuestions)
	}
	c.OpenQuestions = nonNilStrings(c.OpenQuestions)
	c.Tags = normalizeTags(tags)
	c.SourceURLs = nonNilStrings(sourceURLs)
	c.FactIDs = nonNilStrings(factIDs)
	c.TopicIDs = nonNilStrings(topicIDs)

	return c, nil
}

func (s *PostgresStore) CreateConcept(ctx context.Context, c Concept) (Concept, error) {
	if c.ID == "" {
		c.ID = uuid.NewString()
	}

	openQJSON, err := marshalStringSlice(c.OpenQuestions)
	if err != nil {
		return Concept{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Concept{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, `
		INSERT INTO knowledge_concepts (
			id, owner_id, slug, title, kind, summary, body_markdown,
			authorship, epistemic_status, open_questions, tags, source_urls,
			fact_ids, independent_texts, contested, driver_name, model,
			created_at, updated_at
		) VALUES (
			$1::uuid, $2::uuid, $3, $4, $5, $6, $7,
			$8, $9, $10::jsonb, $11::text[], $12::text[],
			$13::uuid[], $14, $15, $16, $17,
			$18, $19
		)`,
		c.ID,
		c.OwnerID,
		c.Slug,
		c.Title,
		c.Kind,
		c.Summary,
		c.BodyMarkdown,
		c.Authorship,
		c.EpistemicStatus,
		openQJSON,
		nonNilStrings(c.Tags),
		nonNilStrings(c.SourceURLs),
		validUUIDStrings(c.FactIDs),
		c.IndependentTexts,
		c.Contested,
		c.DriverName,
		c.Model,
		c.CreatedAt,
		c.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return Concept{}, ErrConflict
		}
		if isInvalidUUID(err) {
			return Concept{}, fmt.Errorf("%w: invalid identifier", ErrInvalid)
		}
		return Concept{}, err
	}

	if err := syncConceptTopics(ctx, tx, c.ID, c.OwnerID, c.TopicIDs); err != nil {
		return Concept{}, err
	}

	saved, err := getConceptTx(ctx, tx, c.OwnerID, c.ID)
	if err != nil {
		return Concept{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Concept{}, err
	}

	return saved, nil
}

func (s *PostgresStore) UpsertConceptBySlug(ctx context.Context, c Concept) (Concept, bool, error) {
	openQJSON, err := marshalStringSlice(c.OpenQuestions)
	if err != nil {
		return Concept{}, false, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Concept{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existingID, authorship string
	err = tx.QueryRow(ctx, `
		SELECT id::text, authorship
		FROM knowledge_concepts
		WHERE owner_id = $1::uuid AND slug = $2
		FOR UPDATE`,
		c.OwnerID, c.Slug,
	).Scan(&existingID, &authorship)

	created := false
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		created = true
		if c.ID == "" {
			c.ID = uuid.NewString()
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO knowledge_concepts (
				id, owner_id, slug, title, kind, summary, body_markdown,
				authorship, epistemic_status, open_questions, tags, source_urls,
				fact_ids, independent_texts, contested, driver_name, model,
				created_at, updated_at
			) VALUES (
				$1::uuid, $2::uuid, $3, $4, $5, $6, $7,
				$8, $9, $10::jsonb, $11::text[], $12::text[],
				$13::uuid[], $14, $15, $16, $17,
				$18, $19
			)`,
			c.ID,
			c.OwnerID,
			c.Slug,
			c.Title,
			c.Kind,
			c.Summary,
			c.BodyMarkdown,
			c.Authorship,
			c.EpistemicStatus,
			openQJSON,
			nonNilStrings(c.Tags),
			nonNilStrings(c.SourceURLs),
			validUUIDStrings(c.FactIDs),
			c.IndependentTexts,
			c.Contested,
			c.DriverName,
			c.Model,
			c.CreatedAt,
			c.UpdatedAt,
		)
	case err != nil:
		if isInvalidUUID(err) {
			return Concept{}, false, fmt.Errorf("%w: invalid owner_id", ErrInvalid)
		}
		return Concept{}, false, err
	case authorship != c.Authorship:
		return Concept{}, false, ErrConflict
	default:
		c.ID = existingID
		_, err = tx.Exec(ctx, `
			UPDATE knowledge_concepts
			SET title = $3,
			    kind = $4,
			    summary = $5,
			    body_markdown = $6,
			    authorship = $7,
			    epistemic_status = $8,
			    open_questions = $9::jsonb,
			    tags = $10::text[],
			    source_urls = $11::text[],
			    fact_ids = $12::uuid[],
			    independent_texts = $13,
			    contested = $14,
			    driver_name = $15,
			    model = $16,
			    updated_at = $17
			WHERE id = $1::uuid AND owner_id = $2::uuid`,
			c.ID,
			c.OwnerID,
			c.Title,
			c.Kind,
			c.Summary,
			c.BodyMarkdown,
			c.Authorship,
			c.EpistemicStatus,
			openQJSON,
			nonNilStrings(c.Tags),
			nonNilStrings(c.SourceURLs),
			validUUIDStrings(c.FactIDs),
			c.IndependentTexts,
			c.Contested,
			c.DriverName,
			c.Model,
			c.UpdatedAt,
		)
	}
	if err != nil {
		if isInvalidUUID(err) {
			return Concept{}, false, fmt.Errorf("%w: invalid identifier", ErrInvalid)
		}
		return Concept{}, false, err
	}

	if err := syncConceptTopics(ctx, tx, c.ID, c.OwnerID, c.TopicIDs); err != nil {
		return Concept{}, false, err
	}

	saved, err := getConceptTx(ctx, tx, c.OwnerID, c.ID)
	if err != nil {
		return Concept{}, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Concept{}, false, err
	}

	return saved, created, nil
}

func (s *PostgresStore) GetConcept(ctx context.Context, ownerID, conceptID string) (Concept, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+selectConceptCols+`
		FROM knowledge_concepts c
		WHERE c.owner_id = $1::uuid AND c.id = $2::uuid`,
		ownerID, conceptID)

	c, err := scanConcept(row)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Concept{}, ErrNotFound
	}
	if err != nil {
		return Concept{}, err
	}
	return c, nil
}

func (s *PostgresStore) GetConceptBySlug(ctx context.Context, ownerID, slug string) (Concept, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+selectConceptCols+`
		FROM knowledge_concepts c
		WHERE c.owner_id = $1::uuid AND c.slug = $2`,
		ownerID, slug)

	c, err := scanConcept(row)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Concept{}, ErrNotFound
	}
	if err != nil {
		return Concept{}, err
	}
	return c, nil
}

func (s *PostgresStore) ListConcepts(ctx context.Context, ownerID string, filter ListFilter) ([]Concept, error) {
	var (
		conds = []string{"c.owner_id = $1::uuid"}
		args  = []any{ownerID}
	)

	if tid := strings.TrimSpace(filter.TopicID); tid != "" {
		args = append(args, tid)
		conds = append(conds, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM knowledge_concept_topics kct WHERE kct.concept_id = c.id AND kct.topic_id = $%d::uuid)",
			len(args),
		))
	}
	if filter.Kind != "" {
		args = append(args, filter.Kind)
		conds = append(conds, fmt.Sprintf("c.kind = $%d", len(args)))
	}
	if filter.Authorship != "" {
		args = append(args, filter.Authorship)
		conds = append(conds, fmt.Sprintf("c.authorship = $%d", len(args)))
	}
	if filter.Status != "" {
		args = append(args, filter.Status)
		conds = append(conds, fmt.Sprintf("c.epistemic_status = $%d", len(args)))
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		args = append(args, "%"+q+"%")
		n := len(args)
		conds = append(conds, fmt.Sprintf(
			"(c.title ILIKE $%d OR c.summary ILIKE $%d OR c.body_markdown ILIKE $%d OR c.slug ILIKE $%d)",
			n, n, n, n,
		))
	}

	query := `
		SELECT ` + selectConceptCols + `
		FROM knowledge_concepts c
		WHERE ` + strings.Join(conds, " AND ") + `
		ORDER BY c.updated_at DESC, c.id DESC`

	if filter.Limit > 0 {
		args = append(args, filter.Limit)
		query += fmt.Sprintf(" LIMIT $%d", len(args))
	}

	rows, err := s.pool.Query(ctx, query, args...)
	if isInvalidUUID(err) {
		return []Concept{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Concept{}
	for rows.Next() {
		c, err := scanConcept(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateConcept(ctx context.Context, c Concept, readAt time.Time) (Concept, error) {
	openQJSON, err := marshalStringSlice(c.OpenQuestions)
	if err != nil {
		return Concept{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Concept{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE knowledge_concepts
		SET title = $3,
		    kind = $4,
		    summary = $5,
		    body_markdown = $6,
		    authorship = $7,
		    epistemic_status = $8,
		    open_questions = $9::jsonb,
		    tags = $10::text[],
		    source_urls = $11::text[],
		    fact_ids = $12::uuid[],
		    independent_texts = $13,
		    contested = $14,
		    updated_at = $15,
		    driver_name = $17,
		    model = $18
		WHERE id = $1::uuid AND owner_id = $2::uuid AND updated_at = $16`,
		c.ID,
		c.OwnerID,
		c.Title,
		c.Kind,
		c.Summary,
		c.BodyMarkdown,
		c.Authorship,
		c.EpistemicStatus,
		openQJSON,
		nonNilStrings(c.Tags),
		nonNilStrings(c.SourceURLs),
		validUUIDStrings(c.FactIDs),
		c.IndependentTexts,
		c.Contested,
		c.UpdatedAt,
		readAt,
		c.DriverName,
		c.Model,
	)
	if isInvalidUUID(err) {
		return Concept{}, ErrNotFound
	}
	if err != nil {
		return Concept{}, err
	}
	if tag.RowsAffected() == 0 {
		if _, err := getConceptTx(ctx, tx, c.OwnerID, c.ID); errors.Is(err, pgx.ErrNoRows) {
			return Concept{}, ErrNotFound
		}
		return Concept{}, ErrConflict
	}

	if c.Authorship != AuthorshipVerified {
		if _, err := tx.Exec(ctx, `
			UPDATE knowledge_edges
			SET authorship = $3
			WHERE owner_id = $2::uuid AND authorship = 'verified'
			  AND (from_concept_id = $1::uuid OR to_concept_id = $1::uuid)`,
			c.ID, c.OwnerID, c.Authorship); err != nil {
			return Concept{}, err
		}
	}

	if err := syncConceptTopics(ctx, tx, c.ID, c.OwnerID, c.TopicIDs); err != nil {
		return Concept{}, err
	}

	saved, err := getConceptTx(ctx, tx, c.OwnerID, c.ID)
	if err != nil {
		return Concept{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Concept{}, err
	}

	return saved, nil
}

func (s *PostgresStore) DeleteConcept(ctx context.Context, ownerID, conceptID string) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM knowledge_concepts
		WHERE id = $1::uuid AND owner_id = $2::uuid`,
		conceptID, ownerID)
	if isInvalidUUID(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) UpsertEdge(ctx context.Context, e Edge) (Edge, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Edge{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existingID string
	err = tx.QueryRow(ctx, `
		SELECT id::text
		FROM knowledge_edges
		WHERE owner_id = $1::uuid
		  AND from_concept_id = $2::uuid
		  AND to_concept_id = $3::uuid
		  AND relation = $4
		FOR UPDATE`,
		e.OwnerID, e.FromConceptID, e.ToConceptID, e.Relation,
	).Scan(&existingID)

	created := false
	var row pgx.Row
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		created = true
		if e.ID == "" {
			e.ID = uuid.NewString()
		}
		row = tx.QueryRow(ctx, `
			INSERT INTO knowledge_edges (
				id, owner_id, from_concept_id, to_concept_id,
				relation, rationale, authorship, confidence, created_at
			) VALUES (
				$1::uuid, $2::uuid, $3::uuid, $4::uuid,
				$5, $6, $7, $8, $9
			)
			RETURNING id::text, owner_id::text, from_concept_id::text, to_concept_id::text,
			          relation, rationale, authorship, confidence, created_at`,
			e.ID, e.OwnerID, e.FromConceptID, e.ToConceptID,
			e.Relation, e.Rationale, e.Authorship, e.Confidence, e.CreatedAt,
		)
	case err != nil:
		if isInvalidUUID(err) {
			return Edge{}, false, fmt.Errorf("%w: invalid identifier", ErrInvalid)
		}
		return Edge{}, false, err
	default:
		row = tx.QueryRow(ctx, `
			UPDATE knowledge_edges
			SET rationale = $3,
			    authorship = $4,
			    confidence = $5
			WHERE id = $1::uuid AND owner_id = $2::uuid
			RETURNING id::text, owner_id::text, from_concept_id::text, to_concept_id::text,
			          relation, rationale, authorship, confidence, created_at`,
			existingID, e.OwnerID, e.Rationale, e.Authorship, e.Confidence,
		)
	}

	saved, err := scanEdge(row)
	if err != nil {
		if isInvalidUUID(err) || isForeignKeyViolation(err) {
			return Edge{}, false, ErrNotFound
		}
		return Edge{}, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Edge{}, false, err
	}

	return saved, created, nil
}

func (s *PostgresStore) ListEdges(ctx context.Context, ownerID string) ([]Edge, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, owner_id::text, from_concept_id::text, to_concept_id::text,
		       relation, rationale, authorship, confidence, created_at
		FROM knowledge_edges
		WHERE owner_id = $1::uuid
		ORDER BY created_at DESC, id DESC`, ownerID)
	if isInvalidUUID(err) {
		return []Edge{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Edge{}
	for rows.Next() {
		e, err := scanEdge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListConceptEdges(ctx context.Context, ownerID, conceptID string) ([]Edge, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, owner_id::text, from_concept_id::text, to_concept_id::text,
		       relation, rationale, authorship, confidence, created_at
		FROM knowledge_edges
		WHERE owner_id = $1::uuid
		  AND (from_concept_id = $2::uuid OR to_concept_id = $2::uuid)
		ORDER BY created_at DESC, id DESC`,
		ownerID, conceptID)
	if isInvalidUUID(err) {
		return []Edge{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Edge{}
	for rows.Next() {
		e, err := scanEdge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteEdge(ctx context.Context, ownerID, edgeID string) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM knowledge_edges
		WHERE id = $1::uuid AND owner_id = $2::uuid`,
		edgeID, ownerID)
	if isInvalidUUID(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ListThemes(ctx context.Context, ownerID string) ([]ThemeRecord, error) {
	rows, err := s.pool.Query(ctx, `
		WITH user_labs AS (
			SELECT id, name, slug, topic, coalesce(tags, '{}') AS tags
			FROM labs
			WHERE owner_id = $1::uuid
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
					  AND (f2.submitted_by IS NULL OR f2.submitted_by = $1::uuid)
				))::int AS contested_count
			FROM facts f
			WHERE f.stale_at IS NULL
			  AND (f.submitted_by IS NULL OR f.submitted_by = $1::uuid)
			  AND f.url IN (SELECT DISTINCT url FROM lab_urls)
			GROUP BY f.url
		),
		lab_stats AS (
			SELECT
				lu.lab_id,
				count(DISTINCT lu.url)::int AS source_count,
				coalesce(sum(uc.claim_count), 0)::int AS claim_count,
				coalesce(sum(uc.contested_count), 0)::int AS contested_count,
				coalesce(array_agg(DISTINCT lu.url ORDER BY lu.url), '{}') AS source_urls
			FROM lab_urls lu
			LEFT JOIN url_claims uc ON uc.url = lu.url
			GROUP BY lu.lab_id
		)
		SELECT
			ul.id::text,
			ul.name,
			ul.slug,
			ul.topic,
			ul.tags,
			coalesce(ls.source_count, 0)::int,
			coalesce(ls.claim_count, 0)::int,
			coalesce(ls.contested_count, 0)::int,
			coalesce(ls.source_urls, '{}')
		FROM user_labs ul
		LEFT JOIN lab_stats ls ON ls.lab_id = ul.id
		ORDER BY ul.name ASC, ul.id ASC`, ownerID)
	if isInvalidUUID(err) {
		return []ThemeRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ThemeRecord{}
	for rows.Next() {
		var (
			rec  ThemeRecord
			tags []string
			urls []string
		)
		if err := rows.Scan(
			&rec.ID,
			&rec.Name,
			&rec.Slug,
			&rec.Description,
			&tags,
			&rec.SourceCount,
			&rec.ClaimCount,
			&rec.ContestedCount,
			&urls,
		); err != nil {
			return nil, err
		}
		rec.Tags = normalizeTags(tags)
		rec.SourceURLs = nonNilStrings(urls)
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ThemeLabels(ctx context.Context, ownerID string) ([]ThemeRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, name, slug, coalesce(tags, '{}')
		FROM labs
		WHERE owner_id = $1::uuid
		ORDER BY name, id`, ownerID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ThemeRecord, error) {
		var rec ThemeRecord
		err := row.Scan(&rec.ID, &rec.Name, &rec.Slug, &rec.Tags)
		rec.Tags = normalizeTags(rec.Tags)
		return rec, err
	})
}

func (s *PostgresStore) ListThemeRelations(ctx context.Context, ownerID string) ([]ThemeRelation, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT parent_id::text, child_id::text, relation
		FROM theme_relations
		WHERE owner_id = $1::uuid
		ORDER BY parent_id, child_id, relation`, ownerID)
	if isInvalidUUID(err) {
		return []ThemeRelation{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ThemeRelation{}
	for rows.Next() {
		var rel ThemeRelation
		if err := rows.Scan(&rel.ParentID, &rel.ChildID, &rel.Relation); err != nil {
			return nil, err
		}
		out = append(out, rel)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CorpusStats(ctx context.Context, ownerID string) (CorpusStats, error) {
	var stats CorpusStats
	err := s.pool.QueryRow(ctx, `
		WITH user_labs AS (
			SELECT id FROM labs WHERE owner_id = $1::uuid
		),
		lab_urls AS (
			SELECT DISTINCT p.url
			FROM user_labs ul
			JOIN sources s ON s.lab_id = ul.id
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE p.status BETWEEN 200 AND 299
			UNION
			SELECT DISTINCT tp.page_url AS url
			FROM user_labs ul
			JOIN topic_pages tp ON tp.lab_id = ul.id
		),
		frontier_urls AS (
			SELECT DISTINCT w.url
			FROM works w
			JOIN user_labs ul ON ul.id = w.lab_id
			WHERE (w.verdict IN ('keep', 'maybe') OR w.source_id IS NOT NULL)
			  AND btrim(w.url) <> ''
			  AND w.url NOT IN (SELECT url FROM lab_urls)
		)
		SELECT
			(SELECT count(*)::int FROM user_labs),
			(SELECT count(*)::int FROM lab_urls),
			(SELECT count(*)::int FROM frontier_urls),
			(SELECT count(*)::int FROM facts f WHERE f.stale_at IS NULL AND f.url IN (SELECT url FROM lab_urls)
				AND (f.submitted_by IS NULL OR f.submitted_by = $1::uuid))`,
		ownerID,
	).Scan(&stats.Topics, &stats.IndexedPages, &stats.FrontierWorks, &stats.Claims)
	if isInvalidUUID(err) {
		return CorpusStats{}, nil
	}
	stats.Sources = stats.IndexedPages
	return stats, err
}

func (s *PostgresStore) FactsByIDs(ctx context.Context, ownerID string, factIDs []string) ([]FactEvidence, error) {
	ids := validUUIDStrings(factIDs)
	if len(ids) == 0 {
		return []FactEvidence{}, nil
	}

	rows, err := s.pool.Query(ctx, `
		WITH user_urls AS (
			SELECT DISTINCT p.url
			FROM labs l
			JOIN sources s ON s.lab_id = l.id
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE l.owner_id = $1::uuid AND p.status BETWEEN 200 AND 299
			UNION
			SELECT DISTINCT tp.page_url AS url
			FROM labs l
			JOIN topic_pages tp ON tp.lab_id = l.id
			WHERE l.owner_id = $1::uuid
			UNION
			SELECT page_url FROM page_tags WHERE owner_id = $1::uuid
		)
		SELECT f.id::text, f.url, coalesce(p.title, ''), f.claim, f.about, f.quote, f.model
		FROM facts f
		LEFT JOIN pages p ON p.url = f.url
		WHERE f.stale_at IS NULL
		  AND f.id = ANY($2::uuid[])
		  AND f.url IN (SELECT url FROM user_urls)
		  AND (f.submitted_by IS NULL OR f.submitted_by = $1::uuid)
		ORDER BY f.url, f.ordinal, f.id`,
		ownerID, ids)
	if isInvalidUUID(err) {
		return []FactEvidence{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []FactEvidence{}
	for rows.Next() {
		var fe FactEvidence
		if err := rows.Scan(&fe.ID, &fe.URL, &fe.Title, &fe.Claim, &fe.About, &fe.Quote, &fe.Model); err != nil {
			return nil, err
		}
		out = append(out, fe)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListActiveFacts(ctx context.Context, ownerID, topicID string) ([]FactRecord, int, error) {
	var (
		topicsScanned int
		err           error
	)

	if topicID != "" {
		err = s.pool.QueryRow(ctx, `
			SELECT count(*)::int FROM labs WHERE owner_id = $1::uuid AND id = $2::uuid`,
			ownerID, topicID).Scan(&topicsScanned)
	} else {
		err = s.pool.QueryRow(ctx, `
			SELECT count(*)::int FROM labs WHERE owner_id = $1::uuid`,
			ownerID).Scan(&topicsScanned)
	}
	if isInvalidUUID(err) {
		return []FactRecord{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if topicsScanned == 0 {
		return []FactRecord{}, 0, nil
	}

	var rows pgx.Rows
	if topicID != "" {
		rows, err = s.pool.Query(ctx, `
			WITH target_labs AS (
				SELECT id, name FROM labs WHERE owner_id = $1::uuid AND id = $2::uuid
			),
			lab_urls AS (
				SELECT tl.id AS lab_id, tl.name AS lab_name, p.url
				FROM target_labs tl
				JOIN sources s ON s.lab_id = tl.id
				JOIN source_pages sp ON sp.source_id = s.id
				JOIN pages p ON p.id = sp.page_id
				WHERE p.status BETWEEN 200 AND 299
				UNION
				SELECT tl.id AS lab_id, tl.name AS lab_name, tp.page_url AS url
				FROM target_labs tl
				JOIN topic_pages tp ON tp.lab_id = tl.id
			)
			SELECT f.id::text, lu.lab_id::text, lu.lab_name, f.url, coalesce(p.title, ''),
			       f.claim, f.about, f.quote, f.model, f.embedding, r.sketch,
			       coalesce((
			           SELECT array_agg(DISTINCT CASE WHEN fl.a = f.id THEN fl.b::text ELSE fl.a::text END)
			           FROM fact_links fl
			           JOIN facts f2 ON f2.id = CASE WHEN fl.a = f.id THEN fl.b ELSE fl.a END
			           WHERE (fl.a = f.id OR fl.b = f.id)
			             AND fl.relation = 'same'
			             AND f2.stale_at IS NULL
			             AND (f2.submitted_by IS NULL OR f2.submitted_by = $1::uuid)
			       ), '{}'),
			       `+submittedFact+`, f.created_at
			FROM lab_urls lu
			JOIN facts f ON f.url = lu.url AND f.stale_at IS NULL
			  AND (f.submitted_by IS NULL OR f.submitted_by = $1::uuid)
			LEFT JOIN pages p ON p.url = f.url
			LEFT JOIN page_reviews r ON r.url = f.url
			ORDER BY lu.lab_id, f.url, f.ordinal, f.id`,
			ownerID, topicID)
	} else {
		rows, err = s.pool.Query(ctx, `
			WITH target_labs AS (
				SELECT id, name FROM labs WHERE owner_id = $1::uuid
			),
			lab_urls AS (
				SELECT tl.id AS lab_id, tl.name AS lab_name, p.url
				FROM target_labs tl
				JOIN sources s ON s.lab_id = tl.id
				JOIN source_pages sp ON sp.source_id = s.id
				JOIN pages p ON p.id = sp.page_id
				WHERE p.status BETWEEN 200 AND 299
				UNION
				SELECT tl.id AS lab_id, tl.name AS lab_name, tp.page_url AS url
				FROM target_labs tl
				JOIN topic_pages tp ON tp.lab_id = tl.id
			)
			SELECT f.id::text, lu.lab_id::text, lu.lab_name, f.url, coalesce(p.title, ''),
			       f.claim, f.about, f.quote, f.model, f.embedding, r.sketch,
			       coalesce((
			           SELECT array_agg(DISTINCT CASE WHEN fl.a = f.id THEN fl.b::text ELSE fl.a::text END)
			           FROM fact_links fl
			           JOIN facts f2 ON f2.id = CASE WHEN fl.a = f.id THEN fl.b ELSE fl.a END
			           WHERE (fl.a = f.id OR fl.b = f.id)
			             AND fl.relation = 'same'
			             AND f2.stale_at IS NULL
			             AND (f2.submitted_by IS NULL OR f2.submitted_by = $1::uuid)
			       ), '{}'),
			       `+submittedFact+`, f.created_at
			FROM lab_urls lu
			JOIN facts f ON f.url = lu.url AND f.stale_at IS NULL
			  AND (f.submitted_by IS NULL OR f.submitted_by = $1::uuid)
			LEFT JOIN pages p ON p.url = f.url
			LEFT JOIN page_reviews r ON r.url = f.url
			ORDER BY lu.lab_id, f.url, f.ordinal, f.id`,
			ownerID)
	}
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := []FactRecord{}
	for rows.Next() {
		var (
			r         FactRecord
			sketchRaw []byte
		)
		if err := rows.Scan(
			&r.ID, &r.TopicID, &r.TopicName, &r.URL, &r.PageTitle,
			&r.Claim, &r.About, &r.Quote, &r.Model, &r.Embedding, &sketchRaw,
			&r.SameFactIDs, &r.Submitted, &r.CreatedAt,
		); err != nil {
			return nil, 0, err
		}
		r.Sketch = copies.SketchFrom(sketchRaw)
		out = append(out, r)
	}
	return out, topicsScanned, rows.Err()
}

func (s *PostgresStore) ListContradictions(ctx context.Context, factIDs []string) ([]FactContradiction, error) {
	ids := validUUIDStrings(factIDs)
	if len(ids) < 2 {
		return []FactContradiction{}, nil
	}

	rows, err := s.pool.Query(ctx, `
		SELECT a::text, b::text
		FROM fact_links
		WHERE relation = 'contradict'
		  AND a = ANY($1::uuid[])
		  AND b = ANY($1::uuid[])
		ORDER BY a, b`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []FactContradiction{}
	for rows.Next() {
		var c FactContradiction
		if err := rows.Scan(&c.FactA, &c.FactB); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetTurn(ctx context.Context, ownerID, threadID, turnID string) (TurnRecord, error) {
	var (
		rec           TurnRecord
		rawTopicID    *string
		sourcesRaw    []byte
		conflictsRaw  []byte
		verifyRaw     []byte
		hopsRaw       []byte
		stampRaw      []byte
		ownModel      bool
		suggestedTags []string
		includeTags   []string
	)

	err := s.pool.QueryRow(ctx, `
		SELECT
			rt.id::text,
			rt.thread_id::text,
			th.title,
			th.topic_id::text,
			coalesce((SELECT array_agg(tt.topic_id::text ORDER BY tt.topic_id) FROM research_thread_topics tt WHERE tt.thread_id = th.id), '{}'),
			coalesce(nullif(btrim(rt.resolved_query), ''), rt.question),
			rt.answer_text,
			rt.driver_name,
			rt.model,
			rt.sources_json,
			rt.conflicts_json,
			rt.weak,
			rt.abstained,
			rt.verification_json,
			rt.hops_json,
			rt.epistemic_stamp,
			EXISTS (SELECT 1 FROM user_endpoints ue WHERE ue.user_id = th.owner_id AND ue.model = rt.model),
			coalesce(rt.suggested_tags, '{}'),
			coalesce(th.include_tags, '{}'),
			rt.created_at
		FROM research_turns rt
		JOIN research_threads th ON th.id = rt.thread_id
		WHERE th.owner_id = $1::uuid
		  AND th.id = $2::uuid
		  AND rt.id = $3::uuid`,
		ownerID, threadID, turnID,
	).Scan(
		&rec.ID,
		&rec.ThreadID,
		&rec.ThreadTitle,
		&rawTopicID,
		&rec.ScopeTopicIDs,
		&rec.Question,
		&rec.AnswerText,
		&rec.DriverName,
		&rec.Model,
		&sourcesRaw,
		&conflictsRaw,
		&rec.Weak,
		&rec.Abstained,
		&verifyRaw,
		&hopsRaw,
		&stampRaw,
		&ownModel,
		&suggestedTags,
		&includeTags,
		&rec.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return TurnRecord{}, ErrNotFound
	}
	if err != nil {
		return TurnRecord{}, err
	}

	if rawTopicID != nil {
		rec.TopicID = *rawTopicID
	}

	var sources []struct {
		N   int    `json:"n"`
		URL string `json:"url"`
	}
	if len(sourcesRaw) > 0 {
		_ = json.Unmarshal(sourcesRaw, &sources)
	}
	// A turn keeps every source it read; the answer rests on those it cites.
	cited := cite.In(rec.AnswerText)
	for i, src := range sources {
		if src.N <= 0 {
			src.N = i + 1
		}
		if u := strings.TrimSpace(src.URL); u != "" && slices.Contains(cited, src.N) {
			rec.SourceURLs = append(rec.SourceURLs, u)
		}
	}
	rec.SourceURLs = normalizeStrings(rec.SourceURLs)

	var conflicts []json.RawMessage
	if len(conflictsRaw) > 0 {
		_ = json.Unmarshal(conflictsRaw, &conflicts)
	}
	rec.HasConflicts = len(conflicts) > 0

	rec.Verified, rec.ByServer = turnTrust(verifyRaw, hopsRaw, stampRaw)
	// Requests to a model of the user's own are stamped as the server's default.
	rec.ByServer = rec.ByServer && !ownModel
	rec.Tags = normalizeTags(append(suggestedTags, includeTags...))
	return rec, nil
}

// turnTrust reads from a stored turn whether anything in it was verified and
// whether the server's own model wrote it. The driver's name says neither: a
// write-back, or a user's own driver, may be called anything.
func turnTrust(verifyRaw, hopsRaw, stampRaw []byte) (verified, byServer bool) {
	var stamp struct {
		DriverID     string  `json:"driver_id"`
		CitedSources int     `json:"cited_sources"`
		GroundedRate float64 `json:"grounded_rate"`
	}
	_ = json.Unmarshal(stampRaw, &stamp)

	var check struct {
		Claims []struct {
			Verdict string `json:"verdict"`
		} `json:"claims"`
		// Only the harness gate leaves its stamp here.
		WriteBack json.RawMessage `json:"epistemic_stamp"`
	}
	_ = json.Unmarshal(verifyRaw, &check)

	if check.WriteBack != nil {
		return stamp.CitedSources > 0 && stamp.GroundedRate >= 1, false
	}

	for _, c := range check.Claims {
		verified = verified || c.Verdict == "supported"
	}

	var hops []struct {
		Supported int `json:"supported_count"`
	}
	_ = json.Unmarshal(hopsRaw, &hops)
	for _, h := range hops {
		verified = verified || h.Supported > 0
	}

	return verified, stamp.DriverID == serverDriverID
}

func (s *PostgresStore) IndexedPages(ctx context.Context, urls []string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT url FROM pages WHERE url = ANY($1) AND status BETWEEN 200 AND 299`, normalizeStrings(urls))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *PostgresStore) RecentAsks(ctx context.Context, ownerID string, limit int) ([]AskedTurn, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT
			rt.id::text,
			rt.thread_id::text,
			coalesce(nullif(btrim(rt.resolved_query), ''), rt.question),
			rt.question,
			rt.weak,
			rt.abstained,
			coalesce(th.topic_id::text, ''),
			array(SELECT tt.topic_id::text FROM research_thread_topics tt WHERE tt.thread_id = th.id ORDER BY tt.topic_id),
			th.include_tags,
			th.exclude_tags,
			th.match_mode,
			rt.verification_json ? 'epistemic_stamp',
			rt.created_at
		FROM research_turns rt
		JOIN research_threads th ON th.id = rt.thread_id
		WHERE th.owner_id = $1::uuid AND rt.kind IN ('answer', 'web_fetch')
		ORDER BY rt.created_at DESC, rt.seq DESC
		LIMIT $2`, ownerID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AskedTurn, error) {
		var (
			t   AskedTurn
			raw string
		)
		err := row.Scan(&t.TurnID, &t.ThreadID, &t.Question, &raw, &t.Weak, &t.Abstained, &t.SavedAs, &t.TopicIDs,
			&t.IncludeTags, &t.ExcludeTags, &t.MatchMode, &t.WriteBack, &t.AskedAt)
		include, exclude := inlineTags(raw)
		t.IncludeTags, t.ExcludeTags = append(t.IncludeTags, include...), append(t.ExcludeTags, exclude...)
		return t, err
	})
}

func (s *PostgresStore) ListResolutions(ctx context.Context, ownerID string) ([]QuestionResolution, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT owner_id::text, question_key, question, status,
		       coalesce(edge_id::text, ''), coalesce(concept_id::text, ''), coalesce(turn_id::text, ''), hidden_in::text[], resolved_at
		FROM question_resolutions
		WHERE owner_id = $1::uuid`, ownerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[QuestionResolution])
}

func (s *PostgresStore) SaveResolution(ctx context.Context, r QuestionResolution) error {
	var resolvedAt *time.Time
	if !r.ResolvedAt.IsZero() {
		resolvedAt = &r.ResolvedAt
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO question_resolutions (owner_id, question_key, question, status, edge_id, concept_id, turn_id, hidden_in, resolved_at)
		VALUES ($1::uuid, $2, $3, $4, nullif($5, '')::uuid, nullif($6, '')::uuid, nullif($7, '')::uuid, $8::uuid[], coalesce($9, now()))
		ON CONFLICT (owner_id, question_key) DO UPDATE SET
			question = EXCLUDED.question,
			status = EXCLUDED.status,
			edge_id = EXCLUDED.edge_id,
			concept_id = EXCLUDED.concept_id,
			turn_id = EXCLUDED.turn_id,
			hidden_in = EXCLUDED.hidden_in,
			resolved_at = EXCLUDED.resolved_at`,
		r.OwnerID, r.Key, r.Question, r.Status, r.EdgeID, r.ConceptID, r.TurnID, validUUIDStrings(r.HiddenIn), resolvedAt)
	if isForeignKeyViolation(err) {
		return fmt.Errorf("%w: the answer was removed meanwhile", ErrConflict)
	}
	return err
}

func (s *PostgresStore) DeleteResolutions(ctx context.Context, ownerID string, keys []string) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM question_resolutions
		WHERE owner_id = $1::uuid AND question_key = ANY($2::text[])`, ownerID, keys)
	return err
}

func (s *PostgresStore) VerifySources(ctx context.Context, ownerID string, sourceURLs, factIDs []string) (int, int, error) {
	urls, facts, err := s.LiveEvidence(ctx, ownerID, sourceURLs, factIDs)
	return len(urls), len(facts), err
}

// LiveEvidence leaves out what another user submitted: only they see it.
func (s *PostgresStore) LiveEvidence(ctx context.Context, ownerID string, sourceURLs, factIDs []string) ([]string, []LiveFact, error) {
	liveURLs, liveFacts := []string{}, []LiveFact{}

	if urls := normalizeStrings(sourceURLs); len(urls) > 0 {
		rows, err := s.pool.Query(ctx, `
			WITH `+ownerPagesCTE+`
			SELECT DISTINCT url FROM owner_urls WHERE url = ANY($1::text[]) ORDER BY url`,
			urls, ownerID)
		if err == nil {
			liveURLs, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if isInvalidUUID(err) {
			return []string{}, []LiveFact{}, nil
		}
		if err != nil {
			return nil, nil, err
		}
	}

	if ids := validUUIDStrings(factIDs); len(ids) > 0 {
		rows, err := s.pool.Query(ctx, `
			WITH `+ownerPagesCTE+`
			SELECT f.id::text, f.url, coalesce(array_agg(DISTINCT o.lab_id::text) FILTER (WHERE o.lab_id IS NOT NULL), '{}')
			FROM facts f
			JOIN owner_urls o ON o.url = f.url
			WHERE f.stale_at IS NULL
			  AND f.id = ANY($1::uuid[])
			  AND (f.submitted_by IS NULL OR f.submitted_by = $2::uuid)
			GROUP BY f.id, f.url
			ORDER BY f.url, f.id`,
			ids, ownerID)
		if err == nil {
			liveFacts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LiveFact])
		}
		if isInvalidUUID(err) {
			return []string{}, []LiveFact{}, nil
		}
		if err != nil {
			return nil, nil, err
		}
	}

	return liveURLs, liveFacts, nil
}

func (s *PostgresStore) Sketches(ctx context.Context, urls []string) (map[string]copies.Sketch, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT url, sketch FROM page_reviews
		WHERE url = ANY($1) AND length(sketch) > 0`, urls)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]copies.Sketch, len(urls))
	for rows.Next() {
		var (
			u   string
			raw []byte
		)
		if err := rows.Scan(&u, &raw); err != nil {
			return nil, err
		}
		if sketch := copies.SketchFrom(raw); sketch != nil {
			out[u] = sketch
		}
	}
	return out, rows.Err()
}

func getConceptTx(ctx context.Context, tx pgx.Tx, ownerID, conceptID string) (Concept, error) {
	row := tx.QueryRow(ctx, `
		SELECT `+selectConceptCols+`
		FROM knowledge_concepts c
		WHERE c.owner_id = $1::uuid AND c.id = $2::uuid`,
		ownerID, conceptID)
	return scanConcept(row)
}

func syncConceptTopics(ctx context.Context, tx pgx.Tx, conceptID, ownerID string, topicIDs []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM knowledge_concept_topics WHERE concept_id = $1::uuid`, conceptID); err != nil {
		return err
	}

	valid := validUUIDStrings(topicIDs)
	if len(valid) == 0 {
		return nil
	}

	_, err := tx.Exec(ctx, `
		INSERT INTO knowledge_concept_topics (concept_id, topic_id)
		SELECT $1::uuid, l.id
		FROM labs l
		WHERE l.owner_id = $2::uuid AND l.id = ANY($3::uuid[])`,
		conceptID, ownerID, valid)
	return err
}

func scanEdge(row interface{ Scan(dest ...any) error }) (Edge, error) {
	var e Edge
	err := row.Scan(
		&e.ID,
		&e.OwnerID,
		&e.FromConceptID,
		&e.ToConceptID,
		&e.Relation,
		&e.Rationale,
		&e.Authorship,
		&e.Confidence,
		&e.CreatedAt,
	)
	if err != nil {
		return Edge{}, err
	}
	return e, nil
}

func validUUIDStrings(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		parsed, err := uuid.Parse(strings.TrimSpace(s))
		if err != nil || parsed == uuid.Nil {
			continue
		}
		canon := parsed.String()
		if _, ok := seen[canon]; ok {
			continue
		}
		seen[canon] = struct{}{}
		out = append(out, canon)
	}
	return out
}

func marshalStringSlice(items []string) (string, error) {
	if items == nil {
		return "[]", nil
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
