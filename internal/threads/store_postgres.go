package threads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"web-crawler/internal/answer"
	"web-crawler/internal/brain"
	"web-crawler/internal/harness"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const invalidTextRepresentation = "22P02"

// Store persists research threads and their turns.
type Store interface {
	ListThreads(ctx context.Context, ownerID string, limit int) ([]Thread, error)
	CreateThread(ctx context.Context, t Thread) (Thread, error)
	GetThread(ctx context.Context, ownerID string, threadID uuid.UUID) (Thread, error)
	DeleteThread(ctx context.Context, ownerID string, threadID uuid.UUID) error
	UpdateThreadScope(ctx context.Context, ownerID string, threadID uuid.UUID, scope ScopeUpdate) (Thread, error)
	UpdateThreadTitle(ctx context.Context, ownerID string, threadID uuid.UUID, title string) error
	SetThreadTopic(ctx context.Context, ownerID string, threadID uuid.UUID, topicID uuid.UUID) error
	ListTurns(ctx context.Context, threadID uuid.UUID) ([]Turn, error)
	GetTurn(ctx context.Context, threadID, turnID uuid.UUID) (Turn, error)
	AppendTurn(ctx context.Context, turn Turn) (Turn, error)
	UpdateTurnCompare(ctx context.Context, threadID, turnID uuid.UUID, cmp answer.CompareResult) error
	UpdateTurnEpistemicStamp(ctx context.Context, turnID uuid.UUID, stamp TurnEpistemicStamp) error
}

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

func scanThread(row interface{ Scan(dest ...any) error }) (Thread, error) {
	var (
		t          Thread
		rawID      string
		rawTopicID *string
		incTags    []string
		excTags    []string
		rawTopics  []string
		rawMissing []string
	)

	err := row.Scan(
		&rawID,
		&t.OwnerID,
		&t.Title,
		&incTags,
		&excTags,
		&t.MatchMode,
		&rawTopics,
		&rawMissing,
		&rawTopicID,
		&t.TurnCount,
		&t.SourceCount,
		&t.CreatedAt,
		&t.UpdatedAt,
	)
	if err != nil {
		return Thread{}, err
	}

	t.ID, err = uuid.Parse(rawID)
	if err != nil {
		return Thread{}, err
	}

	if rawTopicID != nil && *rawTopicID != "" {
		tid, err := uuid.Parse(*rawTopicID)
		if err != nil {
			return Thread{}, err
		}
		t.TopicID = &tid
	}

	if t.IncludeTopicIDs, err = parseUUIDs(rawTopics); err != nil {
		return Thread{}, err
	}
	if t.MissingTopicIDs, err = parseUUIDs(rawMissing); err != nil {
		return Thread{}, err
	}

	t.IncludeTags = nonNilStrings(brain.NormalizeTags(incTags))
	t.ExcludeTags = nonNilStrings(brain.NormalizeTags(excTags))
	t.MatchMode = brain.NormalizeMatch(t.MatchMode)
	t.Evidence = emptyEvidenceRail()

	return t, nil
}

func parseUUIDs(raw []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, len(raw))
	for i, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, err
		}
		out[i] = id
	}
	return out, nil
}

// scopeTopics is two columns: the topics thread t is scoped to, and those of
// them that are gone.
const scopeTopics = `
	array(SELECT tt.topic_id::text FROM research_thread_topics tt WHERE tt.thread_id = t.id ORDER BY tt.topic_id),
	array(SELECT tt.topic_id::text FROM research_thread_topics tt
		WHERE tt.thread_id = t.id AND NOT EXISTS (SELECT 1 FROM labs l WHERE l.id = tt.topic_id) ORDER BY tt.topic_id)`

func (s *PostgresStore) ListThreads(ctx context.Context, ownerID string, limit int) ([]Thread, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT
			t.id::text,
			t.owner_id::text,
			t.title,
			coalesce(t.include_tags, '{}'),
			coalesce(t.exclude_tags, '{}'),
			t.match_mode,
			`+scopeTopics+`,
			t.topic_id::text,
			coalesce(ts.turn_count, 0)::int,
			coalesce(ts.source_count, 0)::int,
			t.created_at,
			t.updated_at
		FROM research_threads t
		LEFT JOIN LATERAL (
			SELECT
				count(*)::int AS turn_count,
				(
					SELECT count(DISTINCT src->>'url')::int
					FROM research_turns rt2,
					     jsonb_array_elements(rt2.sources_json) AS src
					WHERE rt2.thread_id = t.id
					  AND NOT rt2.weak
					  AND src->>'url' IS NOT NULL
					  AND src->>'url' <> ''
				) AS source_count
			FROM research_turns rt
			WHERE rt.thread_id = t.id
		) ts ON true
		WHERE t.owner_id = $1
		ORDER BY t.updated_at DESC, t.id DESC
		LIMIT $2`, ownerID, limit)
	if isInvalidUUID(err) {
		return []Thread{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Thread{}
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}

	return out, rows.Err()
}

func (s *PostgresStore) CreateThread(ctx context.Context, t Thread) (Thread, error) {
	var topicArg any
	if t.TopicID != nil && *t.TopicID != uuid.Nil {
		topicArg = t.TopicID.String()
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Thread{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, `
		INSERT INTO research_threads (id, owner_id, title, include_tags, exclude_tags, match_mode, topic_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		t.ID.String(),
		t.OwnerID,
		t.Title,
		nonNilStrings(t.IncludeTags),
		nonNilStrings(t.ExcludeTags),
		brain.NormalizeMatch(t.MatchMode),
		topicArg,
	)
	if isInvalidUUID(err) {
		return Thread{}, fmt.Errorf("%w: invalid identifier", ErrInvalid)
	}
	if err != nil {
		return Thread{}, err
	}
	if err := setScopeTopics(ctx, tx, t.OwnerID, t.ID, t.IncludeTopicIDs); err != nil {
		return Thread{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Thread{}, err
	}

	created, err := s.GetThread(ctx, t.OwnerID, t.ID)
	if err != nil {
		return Thread{}, err
	}
	created.Turns = []Turn{}
	return created, nil
}

// setScopeTopics replaces the topics a thread is scoped to. Each must be its
// owner's, or one it is scoped to already and that was deleted since: dropping
// any silently would widen or empty the scope.
func setScopeTopics(ctx context.Context, tx pgx.Tx, ownerID string, threadID uuid.UUID, topicIDs []uuid.UUID) error {
	ids := make([]string, len(topicIDs))
	for i, id := range topicIDs {
		ids[i] = id.String()
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM research_thread_topics WHERE thread_id = $1::uuid AND topic_id <> ALL($2::uuid[])`,
		threadID.String(), ids); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO research_thread_topics (thread_id, topic_id)
		SELECT $1::uuid, l.id FROM labs l WHERE l.owner_id = $2::uuid AND l.id = ANY($3::uuid[])
		ON CONFLICT (thread_id, topic_id) DO NOTHING`,
		threadID.String(), ownerID, ids); err != nil {
		return err
	}

	var kept int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM research_thread_topics WHERE thread_id = $1::uuid`, threadID.String()).Scan(&kept); err != nil {
		return err
	}
	if kept != len(ids) {
		return ErrTopicNotFound
	}
	return nil
}

func (s *PostgresStore) GetThread(ctx context.Context, ownerID string, threadID uuid.UUID) (Thread, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT
			t.id::text,
			t.owner_id::text,
			t.title,
			coalesce(t.include_tags, '{}'),
			coalesce(t.exclude_tags, '{}'),
			t.match_mode,
			`+scopeTopics+`,
			t.topic_id::text,
			0::int,
			0::int,
			t.created_at,
			t.updated_at
		FROM research_threads t
		WHERE t.id = $1 AND t.owner_id = $2`,
		threadID.String(), ownerID)

	t, err := scanThread(row)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Thread{}, ErrNotFound
	}
	if err != nil {
		return Thread{}, err
	}

	return t, nil
}

func (s *PostgresStore) DeleteThread(ctx context.Context, ownerID string, threadID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM research_threads WHERE id = $1 AND owner_id = $2`, threadID.String(), ownerID)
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

func (s *PostgresStore) UpdateThreadScope(ctx context.Context, ownerID string, threadID uuid.UUID, scope ScopeUpdate) (Thread, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Thread{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE research_threads
		SET include_tags = $3,
		    exclude_tags = $4,
		    match_mode = $5,
		    updated_at = now()
		WHERE id = $1 AND owner_id = $2`,
		threadID.String(),
		ownerID,
		nonNilStrings(scope.IncludeTags),
		nonNilStrings(scope.ExcludeTags),
		brain.NormalizeMatch(scope.MatchMode),
	)
	if isInvalidUUID(err) {
		return Thread{}, ErrNotFound
	}
	if err != nil {
		return Thread{}, err
	}
	if tag.RowsAffected() == 0 {
		return Thread{}, ErrNotFound
	}

	if scope.IncludeTopicIDs != nil {
		if err := setScopeTopics(ctx, tx, ownerID, threadID, *scope.IncludeTopicIDs); err != nil {
			return Thread{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Thread{}, err
	}

	return s.GetThread(ctx, ownerID, threadID)
}

func (s *PostgresStore) UpdateThreadTitle(ctx context.Context, ownerID string, threadID uuid.UUID, title string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE research_threads
		SET title = $3, updated_at = now()
		WHERE id = $1 AND owner_id = $2`,
		threadID.String(), ownerID, title)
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

func (s *PostgresStore) SetThreadTopic(ctx context.Context, ownerID string, threadID uuid.UUID, topicID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE research_threads
		SET topic_id = $3, updated_at = now()
		WHERE id = $1 AND owner_id = $2`,
		threadID.String(), ownerID, topicID.String())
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

const selectTurnCols = `
	id::text,
	thread_id::text,
	seq,
	kind,
	question,
	resolved_query,
	routed_mode,
	answer_text,
	weak,
	abstained,
	needs_web_lookup,
	coalesce(suggested_tags, '{}'),
	sources_json,
	verification_json,
	conflicts_json,
	hops_json,
	counter_json,
	compare_json,
	scope_summary,
	model,
	duration_ms,
	created_at,
	driver_id::text,
	driver_name,
	epistemic_stamp`

func scanTurn(row interface{ Scan(dest ...any) error }) (Turn, error) {
	var (
		t             Turn
		rawID         string
		rawThreadID   string
		suggestedTags []string
		sourcesRaw    []byte
		verifyRaw     []byte
		conflictsRaw  []byte
		hopsRaw       []byte
		counterRaw    []byte
		compareRaw    []byte
		rawDriverID   *string
		epistemicRaw  []byte
	)

	err := row.Scan(
		&rawID,
		&rawThreadID,
		&t.Seq,
		&t.Kind,
		&t.Question,
		&t.ResolvedQuery,
		&t.RoutedMode,
		&t.AnswerText,
		&t.Weak,
		&t.Abstained,
		&t.NeedsWebLookup,
		&suggestedTags,
		&sourcesRaw,
		&verifyRaw,
		&conflictsRaw,
		&hopsRaw,
		&counterRaw,
		&compareRaw,
		&t.ScopeSummary,
		&t.Model,
		&t.DurationMs,
		&t.CreatedAt,
		&rawDriverID,
		&t.DriverName,
		&epistemicRaw,
	)
	if err != nil {
		return Turn{}, err
	}

	t.ID, err = uuid.Parse(rawID)
	if err != nil {
		return Turn{}, err
	}
	t.ThreadID, err = uuid.Parse(rawThreadID)
	if err != nil {
		return Turn{}, err
	}

	t.SuggestedTags = nonNilStrings(suggestedTags)

	if len(sourcesRaw) > 0 {
		_ = json.Unmarshal(sourcesRaw, &t.Sources)
	}
	t.Sources = nonNilSources(t.Sources)

	if len(verifyRaw) > 0 && !isEmptyJSONObject(verifyRaw) {
		var v answer.Verification
		if err := json.Unmarshal(verifyRaw, &v); err == nil {
			t.Verification = &v
		}
		// Only the harness gate leaves its stamp here.
		var gate struct {
			Stamp json.RawMessage `json:"epistemic_stamp"`
		}
		t.WriteBack = json.Unmarshal(verifyRaw, &gate) == nil && gate.Stamp != nil
	}

	if len(conflictsRaw) > 0 {
		_ = json.Unmarshal(conflictsRaw, &t.Conflicts)
	}
	t.Conflicts = nonNilConflicts(t.Conflicts)

	if len(hopsRaw) > 0 {
		_ = json.Unmarshal(hopsRaw, &t.Hops)
	}
	t.Hops = nonNilHops(t.Hops)

	if len(counterRaw) > 0 {
		_ = json.Unmarshal(counterRaw, &t.Counter)
	}
	t.Counter = nonNilCounters(t.Counter)

	if len(compareRaw) > 0 && !isEmptyJSONObject(compareRaw) {
		var c answer.CompareResult
		if err := json.Unmarshal(compareRaw, &c); err == nil {
			t.Compare = &c
		}
	}

	if rawDriverID != nil {
		t.DriverID = *rawDriverID
	}

	if len(epistemicRaw) > 0 && !isEmptyJSONObject(epistemicRaw) {
		var stamp TurnEpistemicStamp
		if err := json.Unmarshal(epistemicRaw, &stamp); err == nil {
			t.EpistemicStamp = &stamp
			if t.DriverID == "" && stamp.DriverID != "" {
				t.DriverID = stamp.DriverID
			}
		}
	}

	return t, nil
}

func (s *PostgresStore) ListTurns(ctx context.Context, threadID uuid.UUID) ([]Turn, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+selectTurnCols+`
		FROM research_turns
		WHERE thread_id = $1
		ORDER BY seq ASC`, threadID.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Turn{}
	for rows.Next() {
		turn, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, turn)
	}

	return out, rows.Err()
}

func (s *PostgresStore) GetTurn(ctx context.Context, threadID, turnID uuid.UUID) (Turn, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+selectTurnCols+`
		FROM research_turns
		WHERE thread_id = $1 AND id = $2`,
		threadID.String(), turnID.String())

	turn, err := scanTurn(row)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Turn{}, ErrTurnNotFound
	}
	if err != nil {
		return Turn{}, err
	}

	return turn, nil
}

func (s *PostgresStore) AppendTurn(ctx context.Context, turn Turn) (Turn, error) {
	if turn.ID == uuid.Nil {
		turn.ID = uuid.New()
	}

	sourcesJSON, err := marshalJSONSlice(nonNilSources(turn.Sources))
	if err != nil {
		return Turn{}, err
	}
	verifyJSON, err := marshalJSONObject(turn.Verification)
	if err != nil {
		return Turn{}, err
	}
	conflictsJSON, err := marshalJSONSlice(nonNilConflicts(turn.Conflicts))
	if err != nil {
		return Turn{}, err
	}
	hopsJSON, err := marshalJSONSlice(nonNilHops(turn.Hops))
	if err != nil {
		return Turn{}, err
	}
	counterJSON, err := marshalJSONSlice(nonNilCounters(turn.Counter))
	if err != nil {
		return Turn{}, err
	}
	compareJSON, err := marshalJSONObject(turn.Compare)
	if err != nil {
		return Turn{}, err
	}
	epistemicJSON, err := marshalJSONObject(turn.EpistemicStamp)
	if err != nil {
		return Turn{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Turn{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock parent thread row to serialize seq allocation under concurrent turns.
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT true FROM research_threads WHERE id = $1 FOR UPDATE`, turn.ThreadID.String()).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
			return Turn{}, ErrNotFound
		}
		return Turn{}, err
	}

	var nextSeq int
	if err := tx.QueryRow(ctx, `SELECT coalesce(max(seq), 0) + 1 FROM research_turns WHERE thread_id = $1`, turn.ThreadID.String()).Scan(&nextSeq); err != nil {
		return Turn{}, err
	}

	row := tx.QueryRow(ctx, `
		INSERT INTO research_turns (
			id, thread_id, seq, kind, question, resolved_query, routed_mode,
			answer_text, weak, abstained, needs_web_lookup, suggested_tags,
			sources_json, verification_json, conflicts_json, hops_json,
			counter_json, compare_json, scope_summary, model, duration_ms,
			driver_id, driver_name, epistemic_stamp
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11, $12,
			$13::jsonb, $14::jsonb, $15::jsonb, $16::jsonb,
			$17::jsonb, $18::jsonb, $19, $20, $21,
			$22, $23, $24::jsonb
		)
		RETURNING `+selectTurnCols,
		turn.ID.String(),
		turn.ThreadID.String(),
		nextSeq,
		turn.Kind,
		turn.Question,
		turn.ResolvedQuery,
		turn.RoutedMode,
		turn.AnswerText,
		turn.Weak,
		turn.Abstained,
		turn.NeedsWebLookup,
		nonNilStrings(turn.SuggestedTags),
		sourcesJSON,
		verifyJSON,
		conflictsJSON,
		hopsJSON,
		counterJSON,
		compareJSON,
		turn.ScopeSummary,
		turn.Model,
		turn.DurationMs,
		nullableDriverUUID(turn.DriverID),
		turn.DriverName,
		epistemicJSON,
	)

	saved, err := scanTurn(row)
	if err != nil {
		return Turn{}, err
	}

	if _, err := tx.Exec(ctx, `UPDATE research_threads SET updated_at = now() WHERE id = $1`, turn.ThreadID.String()); err != nil {
		return Turn{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Turn{}, err
	}

	return saved, nil
}

func (s *PostgresStore) UpdateTurnCompare(ctx context.Context, threadID, turnID uuid.UUID, cmp answer.CompareResult) error {
	raw, err := json.Marshal(cmp)
	if err != nil {
		return err
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE research_turns
		SET compare_json = $3::jsonb
		WHERE thread_id = $1 AND id = $2`,
		threadID.String(), turnID.String(), string(raw))
	if isInvalidUUID(err) {
		return ErrTurnNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrTurnNotFound
	}

	return nil
}

func (s *PostgresStore) UpdateTurnEpistemicStamp(ctx context.Context, turnID uuid.UUID, stamp TurnEpistemicStamp) error {
	raw, err := json.Marshal(stamp)
	if err != nil {
		return err
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE research_turns
		SET epistemic_stamp = $2::jsonb
		WHERE id = $1`,
		turnID.String(), string(raw))
	if isInvalidUUID(err) {
		return ErrTurnNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrTurnNotFound
	}

	return nil
}

// nullableDriverUUID passes nil for empty or synthetic driver IDs because
// research_turns.driver_id is a nullable uuid FK to agent_drivers(id).
func nullableDriverUUID(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "default" || trimmed == harness.ServerDefaultDriverID {
		return nil
	}
	parsed, err := uuid.Parse(trimmed)
	if err != nil || parsed == uuid.Nil {
		return nil
	}
	return parsed.String()
}

func marshalJSONSlice[T any](v []T) (string, error) {
	if v == nil {
		return "[]", nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func marshalJSONObject(v any) (string, error) {
	if v == nil {
		return "{}", nil
	}
	switch x := v.(type) {
	case *answer.Verification:
		if x == nil {
			return "{}", nil
		}
	case *answer.CompareResult:
		if x == nil {
			return "{}", nil
		}
	case *TurnEpistemicStamp:
		if x == nil {
			return "{}", nil
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if string(b) == "null" {
		return "{}", nil
	}
	return string(b), nil
}

func isEmptyJSONObject(raw []byte) bool {
	s := string(raw)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n', '{', '}':
			continue
		default:
			return false
		}
	}
	return true
}

// Keep weblookup import pinned for CounterFinding deserialization.
var _ []weblookup.CounterFinding
