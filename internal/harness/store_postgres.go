package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/knowledge"
	"web-crawler/internal/retrieval"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultIndexHash = "harness"
	maxSummaryRunes  = 280
)

// ChunkLoaderFunc retrieves indexed chunks for a page URL from an external
// chunk store such as Milvus.
type ChunkLoaderFunc func(ctx context.Context, pageURL string) ([]IndexedChunk, error)

// PostgresWritebackStore persists verified claims and syntheses in Postgres
// while enforcing page index presence and per-user target ownership.
type PostgresWritebackStore struct {
	pool        *pgxpool.Pool
	chunkLoader ChunkLoaderFunc
}

var (
	_ ChunkReader     = (*PostgresWritebackStore)(nil)
	_ ClaimWriter     = (*PostgresWritebackStore)(nil)
	_ PageChecker     = (*PostgresWritebackStore)(nil)
	_ SynthesisWriter = (*PostgresWritebackStore)(nil)
	_ ConflictLookup  = (*PostgresWritebackStore)(nil)

	_ IndependenceCounter = (*PostgresWritebackStore)(nil)
)

func NewPostgresWritebackStore(pool *pgxpool.Pool, chunkLoader ChunkLoaderFunc) *PostgresWritebackStore {
	return &PostgresWritebackStore{
		pool:        pool,
		chunkLoader: chunkLoader,
	}
}

// ReadChunks confirms the page is indexed, not rejected by review, and
// accessible to userID, then loads chunks via chunkLoader. It never falls back
// to LLM-generated page_reviews.summary text.
func (s *PostgresWritebackStore) ReadChunks(ctx context.Context, userID, pageURL string) ([]IndexedChunk, error) {
	if s.pool == nil {
		return nil, ErrUnavailable
	}

	var indexHash string
	err := s.pool.QueryRow(ctx, `
		SELECT coalesce(fp.index_hash, coalesce(pr.content_hash, ''))
		FROM pages p
		LEFT JOIN fact_pages fp ON fp.url = p.url
		LEFT JOIN page_reviews pr ON pr.url = p.url
		WHERE p.url = $1
		  AND (p.fetched_at IS NOT NULL OR pr.decision = 'index' OR fp.url IS NOT NULL)
		  AND coalesce(pr.decision, 'index') <> 'skip'
		  AND (
			EXISTS (
				SELECT 1
				FROM source_pages sp
				JOIN sources src ON src.id = sp.source_id
				JOIN labs l ON l.id = src.lab_id
				WHERE sp.page_id = p.id AND l.owner_id = $2
			)
			OR EXISTS (
				SELECT 1
				FROM topic_pages tp
				JOIN labs l ON l.id = tp.lab_id
				WHERE tp.page_url = p.url AND l.owner_id = $2
			)
			OR EXISTS (
				SELECT 1
				FROM page_tags pt
				WHERE pt.page_url = p.url AND pt.owner_id = $2
			)
		  )`,
		pageURL, userID,
	).Scan(&indexHash)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if indexHash == "" {
		indexHash = defaultIndexHash
	}

	if s.chunkLoader == nil {
		return nil, nil
	}

	chunks, loadErr := s.chunkLoader(ctx, pageURL)
	if loadErr != nil {
		return nil, loadErr
	}
	if len(chunks) == 0 {
		return nil, nil
	}

	for i := range chunks {
		if chunks[i].IndexHash == "" {
			chunks[i].IndexHash = indexHash
		}
	}
	return chunks, nil
}

func (s *PostgresWritebackStore) userHasPageAccess(ctx context.Context, userID, pageURL string) (bool, error) {
	var allowed bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pages p
			WHERE p.url = $1
			  AND (
				EXISTS (
					SELECT 1
					FROM source_pages sp
					JOIN sources src ON src.id = sp.source_id
					JOIN labs l ON l.id = src.lab_id
					WHERE sp.page_id = p.id AND l.owner_id = $2
				)
				OR EXISTS (
					SELECT 1
					FROM topic_pages tp
					JOIN labs l ON l.id = tp.lab_id
					WHERE tp.page_url = p.url AND l.owner_id = $2
				)
				OR EXISTS (
					SELECT 1
					FROM page_tags pt
					WHERE pt.page_url = p.url AND pt.owner_id = $2
				)
			  )
		)`,
		pageURL, userID,
	).Scan(&allowed)
	if isInvalidUUID(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return allowed, nil
}

// WriteClaim stores a verified claim in facts, with who submitted it, after
// verifying userID has access to the source page. A live fact making the same
// claim from the same quote is returned instead, unless it is another user's
// submission, which only they see. One that merely quotes the same words is not:
// a poor claim would keep every better one out.
func (s *PostgresWritebackStore) WriteClaim(ctx context.Context, userID string, claim VerifiedClaim) (string, error) {
	if s.pool == nil {
		return "", ErrUnavailable
	}

	allowed, err := s.userHasPageAccess(ctx, userID, claim.URL)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", ErrNotFound
	}

	indexHash := strings.TrimSpace(claim.IndexHash)
	if indexHash == "" {
		indexHash = defaultIndexHash
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Two agents, or a client's retry, may hand in one claim at once.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, claim.URL+"\n"+claim.Quote); err != nil {
		return "", err
	}

	rows, err := tx.Query(ctx, `
		SELECT id::text, claim
		FROM facts
		WHERE url = $1 AND quote = $2 AND stale_at IS NULL
		  AND (submitted_by IS NULL OR submitted_by = $3::uuid)
		ORDER BY created_at ASC, id ASC`,
		claim.URL, claim.Quote, userID,
	)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return "", err
		}
		if normalizeClaim(text) == normalizeClaim(claim.Claim) {
			return id, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO facts (url, index_hash, ordinal, claim, about, quote, model, submitted_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::uuid)
		RETURNING id::text`,
		claim.URL, indexHash, claim.Ordinal, claim.Claim, claim.About, claim.Quote, claim.Model, userID,
	).Scan(&id)
	if err != nil {
		return "", err
	}

	return id, tx.Commit(ctx)
}

// normalizeClaim sets aside case, spacing and closing punctuation. Signs inside
// stay: "p < 0.05" and "p > 0.05" are different claims.
func normalizeClaim(claim string) string {
	return strings.TrimRight(strings.ToLower(strings.Join(strings.Fields(claim), " ")), " .!?…")
}

// IndependentTexts counts the distinct texts behind urls by their sketches.
func (s *PostgresWritebackStore) IndependentTexts(ctx context.Context, urls []string) (int, error) {
	if s.pool == nil {
		return 0, ErrUnavailable
	}

	sketches, err := knowledge.NewPostgresStore(s.pool).Sketches(ctx, urls)
	if err != nil {
		return 0, err
	}
	return knowledge.CountIndependentTexts(urls, sketches), nil
}

// ContradictionsForFacts loads live opposing facts linked via 'contradict'
// edges for factIDs, constrained to scopeURLs when scoped or to userID's
// accessible pages when unscoped. What another user submitted stays theirs.
func (s *PostgresWritebackStore) ContradictionsForFacts(ctx context.Context, userID string, factIDs, scopeURLs []string) ([]FactContradiction, error) {
	if s.pool == nil {
		return nil, ErrUnavailable
	}
	if len(factIDs) == 0 {
		return nil, nil
	}

	validIDs := make([]string, 0, len(factIDs))
	for _, raw := range factIDs {
		if id, err := uuid.Parse(strings.TrimSpace(raw)); err == nil && id != uuid.Nil {
			validIDs = append(validIDs, id.String())
		}
	}
	if len(validIDs) == 0 {
		return nil, nil
	}

	var (
		rows pgx.Rows
		err  error
	)
	if len(scopeURLs) > 0 {
		rows, err = s.pool.Query(ctx, `
			SELECT
				CASE WHEN l.a = ANY($1::uuid[]) THEN l.a::text ELSE l.b::text END AS src_id,
				o.id::text, o.claim, o.about, o.quote, o.url, o.ordinal
			FROM fact_links l
			JOIN facts o ON o.id = CASE WHEN l.a = ANY($1::uuid[]) THEN l.b ELSE l.a END
			WHERE l.relation = 'contradict'
			  AND (l.a = ANY($1::uuid[]) OR l.b = ANY($1::uuid[]))
			  AND o.stale_at IS NULL
			  AND (o.submitted_by IS NULL OR o.submitted_by = $3::uuid)
			  AND o.url = ANY($2)`,
			validIDs, scopeURLs, userID,
		)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT
				CASE WHEN l.a = ANY($1::uuid[]) THEN l.a::text ELSE l.b::text END AS src_id,
				o.id::text, o.claim, o.about, o.quote, o.url, o.ordinal
			FROM fact_links l
			JOIN facts o ON o.id = CASE WHEN l.a = ANY($1::uuid[]) THEN l.b ELSE l.a END
			JOIN pages p ON p.url = o.url
			WHERE l.relation = 'contradict'
			  AND (l.a = ANY($1::uuid[]) OR l.b = ANY($1::uuid[]))
			  AND o.stale_at IS NULL
			  AND (o.submitted_by IS NULL OR o.submitted_by = $2::uuid)
			  AND (
				EXISTS (
					SELECT 1
					FROM source_pages sp
					JOIN sources src ON src.id = sp.source_id
					JOIN labs lb ON lb.id = src.lab_id
					WHERE sp.page_id = p.id AND lb.owner_id = $2
				)
				OR EXISTS (
					SELECT 1
					FROM topic_pages tp
					JOIN labs lb ON lb.id = tp.lab_id
					WHERE tp.page_url = p.url AND lb.owner_id = $2
				)
				OR EXISTS (
					SELECT 1
					FROM page_tags pt
					WHERE pt.page_url = p.url AND pt.owner_id = $2
				)
			  )`,
			validIDs, userID,
		)
	}
	if isInvalidUUID(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []FactContradiction
	for rows.Next() {
		var item FactContradiction
		if err := rows.Scan(
			&item.FactID,
			&item.Opposing.ID,
			&item.Opposing.Claim,
			&item.Opposing.About,
			&item.Opposing.Quote,
			&item.Opposing.URL,
			&item.Opposing.Ordinal,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// CheckPages reports which candidate URLs exist in indexed pages accessible to
// userID or in the shared fetched/reviewed index.
func (s *PostgresWritebackStore) CheckPages(ctx context.Context, userID string, urls []string) (map[string]bool, error) {
	if s.pool == nil {
		return nil, ErrUnavailable
	}

	out := make(map[string]bool, len(urls))
	if len(urls) == 0 {
		return out, nil
	}

	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT p.url
		FROM pages p
		LEFT JOIN page_reviews pr ON pr.url = p.url
		WHERE p.url = ANY($1)
		  AND (
			p.fetched_at IS NOT NULL
			OR pr.decision = 'index'
			OR EXISTS (
				SELECT 1
				FROM source_pages sp
				JOIN sources src ON src.id = sp.source_id
				JOIN labs l ON l.id = src.lab_id
				WHERE sp.page_id = p.id AND l.owner_id = $2
			)
			OR EXISTS (
				SELECT 1
				FROM topic_pages tp
				JOIN labs l ON l.id = tp.lab_id
				WHERE tp.page_url = p.url AND l.owner_id = $2
			)
			OR EXISTS (
				SELECT 1
				FROM page_tags pt
				WHERE pt.page_url = p.url AND pt.owner_id = $2
			)
		  )
		  AND coalesce(pr.decision, 'index') <> 'skip'`,
		urls, userID,
	)
	if isInvalidUUID(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[u] = true
	}

	return out, rows.Err()
}

// WriteSynthesis persists a verified synthesis into research_turns (for
// thread_turn) or topic_entries (for encyclopedia), rejecting targets not owned
// by userID with ErrNotFound.
func (s *PostgresWritebackStore) WriteSynthesis(ctx context.Context, userID string, syn VerifiedSynthesis) (string, error) {
	if s.pool == nil {
		return "", ErrUnavailable
	}

	switch syn.Kind {
	case SynthesisKindThreadTurn:
		return s.writeThreadTurn(ctx, userID, syn)
	case SynthesisKindEncyclopedia:
		return "", s.writeEncyclopediaEntry(ctx, userID, syn)
	default:
		return "", fmt.Errorf("%w: unsupported synthesis kind %q", ErrInvalid, syn.Kind)
	}
}

func (s *PostgresWritebackStore) writeThreadTurn(ctx context.Context, userID string, syn VerifiedSynthesis) (string, error) {
	threadUUID, err := uuid.Parse(syn.TargetID)
	if err != nil || threadUUID == uuid.Nil {
		return "", ErrNotFound
	}

	sources, err := s.buildTurnSources(ctx, syn.GroundedURLs)
	if err != nil {
		return "", err
	}

	sourcesJSON, err := json.Marshal(sources)
	if err != nil {
		return "", err
	}

	verifyPayload := struct {
		Model string         `json:"model"`
		Stamp EpistemicStamp `json:"epistemic_stamp"`
	}{
		Model: syn.Model,
		Stamp: syn.Stamp,
	}
	verifyJSON, err := json.Marshal(verifyPayload)
	if err != nil {
		return "", err
	}
	stampJSON, err := json.Marshal(syn.Stamp)
	if err != nil {
		return "", err
	}
	driverName := strings.TrimSpace(syn.DriverName)
	if driverName == "" {
		driverName = strings.TrimSpace(syn.Stamp.DriverName)
	}
	if driverName == "" {
		driverName = defaultExternalModel
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var exists bool
	err = tx.QueryRow(ctx, `
		SELECT true
		FROM research_threads
		WHERE id = $1 AND owner_id = $2
		FOR UPDATE`,
		threadUUID.String(), userID,
	).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}

	var nextSeq int
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(max(seq), 0) + 1
		FROM research_turns
		WHERE thread_id = $1`,
		threadUUID.String(),
	).Scan(&nextSeq); err != nil {
		return "", err
	}

	turnID := uuid.New()
	question := strings.TrimSpace(syn.Question)
	if question == "" {
		question = "Agent synthesis"
	}
	scopeSummary := fmt.Sprintf("Harness write-back (%s)", syn.UpdatedBy)

	if _, err := tx.Exec(ctx, `
		INSERT INTO research_turns (
			id, thread_id, seq, kind, question, resolved_query, routed_mode,
			answer_text, weak, abstained, needs_web_lookup, suggested_tags,
			sources_json, verification_json, conflicts_json, hops_json,
			counter_json, compare_json, scope_summary, model, duration_ms,
			driver_name, epistemic_stamp
		) VALUES (
			$1, $2, $3, 'answer', $4, $4, 'answer',
			$5, false, false, false, '{}',
			$6::jsonb, $7::jsonb, '[]'::jsonb, '[]'::jsonb,
			'[]'::jsonb, '{}'::jsonb, $8, $9, 0,
			$10, $11::jsonb
		)`,
		turnID.String(),
		threadUUID.String(),
		nextSeq,
		question,
		syn.Body,
		string(sourcesJSON),
		string(verifyJSON),
		scopeSummary,
		syn.Model,
		driverName,
		string(stampJSON),
	); err != nil {
		return "", err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE research_threads
		SET updated_at = now()
		WHERE id = $1`,
		threadUUID.String(),
	); err != nil {
		return "", err
	}

	if err := tx.Commit(ctx); err != nil {
		return "", err
	}

	return turnID.String(), nil
}

func (s *PostgresWritebackStore) writeEncyclopediaEntry(ctx context.Context, userID string, syn VerifiedSynthesis) error {
	labUUID, err := uuid.Parse(syn.TargetID)
	if err != nil || labUUID == uuid.Nil {
		return ErrNotFound
	}

	var labName string
	err = s.pool.QueryRow(ctx, `
		SELECT name
		FROM labs
		WHERE id = $1 AND owner_id = $2`,
		labUUID.String(), userID,
	).Scan(&labName)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	title := strings.TrimSpace(syn.Question)
	if title == "" {
		title = strings.TrimSpace(labName)
	}
	sources, err := s.buildTurnSources(ctx, syn.GroundedURLs)
	if err != nil {
		return err
	}
	bodyMarkdown := formatEncyclopediaBody(syn.Body, sources)
	summary := summarizeMarkdown(syn.Body, maxSummaryRunes)
	updatedBy := strings.TrimSpace(syn.UpdatedBy)
	if updatedBy == "" {
		updatedBy = defaultExternalModel
	}

	_, err = s.pool.Exec(ctx, `
		INSERT INTO topic_entries (lab_id, title, summary, body_markdown, version, updated_at, updated_by)
		VALUES ($1, $2, $3, $4, 1, now(), $5)
		ON CONFLICT (lab_id) DO UPDATE SET
			title = CASE WHEN EXCLUDED.title <> '' THEN EXCLUDED.title ELSE topic_entries.title END,
			summary = EXCLUDED.summary,
			body_markdown = EXCLUDED.body_markdown,
			version = topic_entries.version + 1,
			updated_at = now(),
			updated_by = EXCLUDED.updated_by`,
		labUUID.String(), title, summary, bodyMarkdown, updatedBy,
	)
	return err
}

func (s *PostgresWritebackStore) buildTurnSources(ctx context.Context, urls []string) ([]answer.Source, error) {
	if len(urls) == 0 {
		return []answer.Source{}, nil
	}

	type pageMeta struct {
		title       string
		host        string
		publishedAt *time.Time
	}

	metaByURL := make(map[string]pageMeta, len(urls))
	rows, err := s.pool.Query(ctx, `
		SELECT url, coalesce(title, ''), coalesce(host, ''), published_at
		FROM pages
		WHERE url = ANY($1)`, urls)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			u   string
			m   pageMeta
			pub *time.Time
		)
		if err := rows.Scan(&u, &m.title, &m.host, &pub); err != nil {
			return nil, err
		}
		m.publishedAt = pub
		metaByURL[u] = m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]answer.Source, 0, len(urls))
	for i, u := range urls {
		m := metaByURL[u]
		out = append(out, answer.Source{
			N:         i + 1,
			Published: m.publishedAt,
			Result: retrieval.Result{
				URL:   u,
				Host:  domainOf(m.host, u),
				Title: m.title,
			},
		})
	}
	return out, nil
}

func summarizeMarkdown(body string, maxRunes int) string {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		runes := []rune(trimmed)
		if len(runes) > maxRunes {
			return strings.TrimSpace(string(runes[:maxRunes])) + "..."
		}
		return trimmed
	}
	trimmed := strings.TrimSpace(body)
	runes := []rune(trimmed)
	if len(runes) > maxRunes {
		return strings.TrimSpace(string(runes[:maxRunes])) + "..."
	}
	return trimmed
}

// formatEncyclopediaBody ends the body with the sources its citations point to,
// in place of any list it came with.
func formatEncyclopediaBody(body string, sources []answer.Source) string {
	trimmed := stripSourceLists(body)
	if len(sources) == 0 {
		if trimmed == "" {
			return ""
		}
		return trimmed + "\n"
	}

	var b strings.Builder
	b.WriteString(trimmed)
	b.WriteString("\n\n## Sources\n\n")
	for _, src := range sources {
		label := strings.TrimSpace(src.Title)
		if label == "" {
			label = src.URL
		}
		label = strings.NewReplacer("[", "(", "]", ")").Replace(label)
		fmt.Fprintf(&b, "%d. [%s](<%s>)\n", src.N, label, src.URL)
	}
	return b.String()
}
