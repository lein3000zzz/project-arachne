package history

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const invalidTextRepresentation = "22P02"

type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

const entryColumns = `id, owner_id, kind, query, lab_ids::text[], mode, host, scope, answer_preview,
	sources_count, cited_count, weak, abstain, created_at`

func scanEntry(row pgx.CollectableRow) (Entry, error) {
	var e Entry
	err := row.Scan(
		&e.ID, &e.OwnerID, &e.Kind, &e.Query, &e.LabIDs, &e.Mode, &e.Host, &e.Scope,
		&e.AnswerPreview, &e.SourcesCount, &e.CitedCount, &e.Weak, &e.Abstain, &e.CreatedAt,
	)
	if e.LabIDs == nil {
		e.LabIDs = []string{}
	}

	return e, err
}

func (s *PostgresStore) Add(ctx context.Context, d Detail) (Entry, error) {
	labIDs := d.LabIDs
	if labIDs == nil {
		labIDs = []string{}
	}

	var e Entry
	err := s.pool.QueryRow(ctx, `
		INSERT INTO search_history (
			owner_id, kind, query, lab_ids, mode, host, scope, answer_preview,
			sources_count, cited_count, weak, abstain, result_json
		)
		VALUES ($1, $2, $3, $4::uuid[], $5, $6, $7, $8, $9, $10, $11, $12, $13)
		RETURNING `+entryColumns,
		d.OwnerID, string(d.Kind), d.Query, labIDs, d.Mode, d.Host, d.Scope, d.AnswerPreview,
		d.SourcesCount, d.CitedCount, d.Weak, d.Abstain, jsonArg(d.Result),
	).Scan(
		&e.ID, &e.OwnerID, &e.Kind, &e.Query, &e.LabIDs, &e.Mode, &e.Host, &e.Scope,
		&e.AnswerPreview, &e.SourcesCount, &e.CitedCount, &e.Weak, &e.Abstain, &e.CreatedAt,
	)
	if err != nil {
		return Entry{}, err
	}

	if e.LabIDs == nil {
		e.LabIDs = []string{}
	}

	return e, nil
}

func (s *PostgresStore) UpdateResult(ctx context.Context, ownerID, id string, result json.RawMessage, abstain bool) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE search_history
		SET result_json = $3, abstain = $4
		WHERE id = $1 AND owner_id = $2`,
		id, ownerID, jsonArg(result), abstain,
	)
	if isInvalidUUID(err) {
		return ErrNotFound
	}

	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	return err
}

func (s *PostgresStore) List(ctx context.Context, ownerID string, filter Filter) ([]Entry, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+entryColumns+`
		FROM search_history
		WHERE owner_id = $1
		  AND ($2 = '' OR kind = $2)
		  AND ($3 = '' OR nullif($3, '')::uuid = ANY(lab_ids))
		  AND ($4 = '' OR query ILIKE '%' || $4 || '%' ESCAPE '\' OR answer_preview ILIKE '%' || $4 || '%' ESCAPE '\')
		ORDER BY created_at DESC, id DESC
		LIMIT $5`,
		ownerID, string(filter.Kind), filter.LabID, escapeLike(filter.Query), filter.Limit,
	)
	if isInvalidUUID(err) {
		return []Entry{}, nil
	}

	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, scanEntry)
}

func (s *PostgresStore) Get(ctx context.Context, ownerID, id string) (Detail, error) {
	var (
		d   Detail
		raw []byte
	)

	err := s.pool.QueryRow(ctx, `
		SELECT `+entryColumns+`, result_json
		FROM search_history
		WHERE id = $1 AND owner_id = $2`,
		id, ownerID,
	).Scan(
		&d.ID, &d.OwnerID, &d.Kind, &d.Query, &d.LabIDs, &d.Mode, &d.Host, &d.Scope,
		&d.AnswerPreview, &d.SourcesCount, &d.CitedCount, &d.Weak, &d.Abstain, &d.CreatedAt, &raw,
	)
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Detail{}, ErrNotFound
	}

	if err != nil {
		return Detail{}, err
	}

	if d.LabIDs == nil {
		d.LabIDs = []string{}
	}

	if len(raw) > 0 {
		d.Result = json.RawMessage(raw)
	}

	return d, nil
}

func (s *PostgresStore) Delete(ctx context.Context, ownerID, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM search_history WHERE id = $1 AND owner_id = $2`, id, ownerID)
	if isInvalidUUID(err) {
		return ErrNotFound
	}

	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	return err
}

func (s *PostgresStore) Clear(ctx context.Context, ownerID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM search_history WHERE owner_id = $1`, ownerID)
	return err
}

func (s *PostgresStore) Prune(ctx context.Context, ownerID string, keep int) error {
	if keep <= 0 {
		return nil
	}

	_, err := s.pool.Exec(ctx, `
		DELETE FROM search_history
		WHERE id IN (
			SELECT id FROM search_history
			WHERE owner_id = $1
			ORDER BY created_at DESC, id DESC
			OFFSET $2
		)`, ownerID, keep)

	return err
}

func jsonArg(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return nil
	}

	return []byte(raw)
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == invalidTextRepresentation
}
