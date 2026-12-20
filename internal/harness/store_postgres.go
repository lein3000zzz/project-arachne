package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/retrieval"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	invalidTextRepresentation = "22P02"
	defaultIndexHash          = "harness"
	maxSummaryRunes           = 280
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
)

func NewPostgresWritebackStore(pool *pgxpool.Pool, chunkLoader ChunkLoaderFunc) *PostgresWritebackStore {
	return &PostgresWritebackStore{
		pool:        pool,
		chunkLoader: chunkLoader,
	}
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == invalidTextRepresentation
}

// ReadChunks confirms the page is indexed (and not rejected by review), then
// loads chunks via chunkLoader when available, falling back to reviewed page
// summary text from page_reviews.
func (s *PostgresWritebackStore) ReadChunks(ctx context.Context, _ string, pageURL string) ([]IndexedChunk, error) {
	if s.pool == nil {
		return nil, ErrUnavailable
	}

	var (
		indexHash string
		summary   string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT
			coalesce(fp.index_hash, coalesce(pr.content_hash, '')),
			coalesce(pr.summary, '')
		FROM pages p
		LEFT JOIN fact_pages fp ON fp.url = p.url
		LEFT JOIN page_reviews pr ON pr.url = p.url
		WHERE p.url = $1
		  AND (p.fetched_at IS NOT NULL OR pr.decision = 'index' OR fp.url IS NOT NULL)
		  AND coalesce(pr.decision, 'index') <> 'skip'`,
		pageURL,
	).Scan(&indexHash, &summary)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if indexHash == "" {
		indexHash = defaultIndexHash
	}

	if s.chunkLoader != nil {
		chunks, loadErr := s.chunkLoader(ctx, pageURL)
		if loadErr != nil {
			return nil, loadErr
		}
		if len(chunks) > 0 {
			for i := range chunks {
				if chunks[i].IndexHash == "" {
					chunks[i].IndexHash = indexHash
				}
			}
			return chunks, nil
		}
	}

	summary = strings.TrimSpace(summary)
	if summary != "" {
		return []IndexedChunk{{
			Ordinal:   0,
			IndexHash: indexHash,
			Text:      summary,
		}}, nil
	}

	return nil, nil
}

// WriteClaim stores a verified claim in facts, deduplicating against any live
// (non-stale) fact with the same URL and verbatim quote.
func (s *PostgresWritebackStore) WriteClaim(ctx context.Context, _ string, claim VerifiedClaim) (string, error) {
	if s.pool == nil {
		return "", ErrUnavailable
	}

	indexHash := strings.TrimSpace(claim.IndexHash)
	if indexHash == "" {
		indexHash = defaultIndexHash
	}

	var existingID string
	err := s.pool.QueryRow(ctx, `
		SELECT id::text
		FROM facts
		WHERE url = $1 AND quote = $2 AND stale_at IS NULL
		ORDER BY created_at ASC
		LIMIT 1`,
		claim.URL, claim.Quote,
	).Scan(&existingID)
	if err == nil && existingID != "" {
		return existingID, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}

	var id string
	err = s.pool.QueryRow(ctx, `
		INSERT INTO facts (url, index_hash, ordinal, claim, about, quote, model)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id::text`,
		claim.URL, indexHash, claim.Ordinal, claim.Claim, claim.About, claim.Quote, claim.Model,
	).Scan(&id)
	if err != nil {
		return "", err
	}

	return id, nil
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
			counter_json, compare_json, scope_summary, model, duration_ms
		) VALUES (
			$1, $2, $3, 'answer', $4, $4, 'answer',
			$5, false, false, false, '{}',
			$6::jsonb, $7::jsonb, '[]'::jsonb, '[]'::jsonb,
			'[]'::jsonb, '{}'::jsonb, $8, $9, 0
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
		labUUID.String(), title, summary, syn.Body, updatedBy,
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
