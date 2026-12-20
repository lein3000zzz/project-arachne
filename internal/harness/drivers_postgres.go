package harness

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const pgInvalidTextRepresentation = "22P02"

var _ DriverStore = (*PostgresDriverStore)(nil)

type PostgresDriverStore struct {
	pool *pgxpool.Pool
}

func NewPostgresDriverStore(pool *pgxpool.Pool) *PostgresDriverStore {
	return &PostgresDriverStore{pool: pool}
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgInvalidTextRepresentation
}

const driverSelectColumns = `
	id::text, owner_id::text, name, kind, provider, base_url, model,
	sealed_key, key_hint, shared, is_default, max_concurrency, status,
	last_seen_at, capabilities, metadata, created_at, updated_at
`

func scanDriverRecord(row interface{ Scan(dest ...any) error }) (DriverRecord, error) {
	var (
		rec         DriverRecord
		kind        string
		capsRaw     []byte
		metadataRaw []byte
	)

	err := row.Scan(
		&rec.Driver.ID,
		&rec.Driver.OwnerID,
		&rec.Driver.Name,
		&kind,
		&rec.Driver.Provider,
		&rec.Driver.BaseURL,
		&rec.Driver.Model,
		&rec.SealedKey,
		&rec.Driver.KeyHint,
		&rec.Driver.Shared,
		&rec.Driver.IsDefault,
		&rec.Driver.MaxConcurrency,
		&rec.Driver.Status,
		&rec.Driver.LastSeenAt,
		&capsRaw,
		&metadataRaw,
		&rec.Driver.CreatedAt,
		&rec.Driver.UpdatedAt,
	)
	if err != nil {
		return DriverRecord{}, err
	}

	rec.Driver.Kind = DriverKind(kind)
	rec.Driver.KeySet = len(rec.SealedKey) > 0

	if len(capsRaw) > 0 {
		_ = json.Unmarshal(capsRaw, &rec.Driver.Capabilities)
	}
	if len(metadataRaw) > 0 {
		_ = json.Unmarshal(metadataRaw, &rec.Driver.Metadata)
	}

	return rec, nil
}

func marshalJSONObject(m map[string]any) ([]byte, error) {
	if len(m) == 0 {
		return []byte("{}"), nil
	}
	return json.Marshal(m)
}

func (s *PostgresDriverStore) List(ctx context.Context, userID string) ([]DriverRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+driverSelectColumns+`
		FROM agent_drivers
		WHERE owner_id = $1 OR shared = true
		ORDER BY is_default DESC, (owner_id = $1) DESC, updated_at DESC`, userID)
	if isInvalidUUID(err) {
		return []DriverRecord{}, nil
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (DriverRecord, error) {
		return scanDriverRecord(row)
	})
}

func (s *PostgresDriverStore) Get(ctx context.Context, id string) (DriverRecord, error) {
	rec, err := scanDriverRecord(s.pool.QueryRow(ctx, `
		SELECT `+driverSelectColumns+`
		FROM agent_drivers
		WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return DriverRecord{}, ErrDriverNotFound
	}
	if err != nil {
		return DriverRecord{}, err
	}

	return rec, nil
}

func (s *PostgresDriverStore) GetDefault(ctx context.Context, userID string) (DriverRecord, error) {
	rec, err := scanDriverRecord(s.pool.QueryRow(ctx, `
		SELECT `+driverSelectColumns+`
		FROM agent_drivers
		WHERE (owner_id = $1 OR shared = true) AND is_default = true
		ORDER BY (owner_id = $1) DESC, updated_at DESC
		LIMIT 1`, userID))
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return DriverRecord{}, ErrDriverNotFound
	}
	if err != nil {
		return DriverRecord{}, err
	}

	return rec, nil
}

func (s *PostgresDriverStore) Create(ctx context.Context, d Driver, sealedKey []byte) (DriverRecord, error) {
	capsJSON, err := marshalJSONObject(d.Capabilities)
	if err != nil {
		return DriverRecord{}, err
	}
	metaJSON, err := marshalJSONObject(d.Metadata)
	if err != nil {
		return DriverRecord{}, err
	}

	rec, err := scanDriverRecord(s.pool.QueryRow(ctx, `
		INSERT INTO agent_drivers (
			owner_id, name, kind, provider, base_url, model,
			sealed_key, key_hint, shared, is_default, max_concurrency,
			status, capabilities, metadata
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11,
			$12, $13, $14
		)
		RETURNING `+driverSelectColumns,
		d.OwnerID, d.Name, string(d.Kind), d.Provider, d.BaseURL, d.Model,
		sealedKey, d.KeyHint, d.Shared, d.IsDefault, d.MaxConcurrency,
		d.Status, capsJSON, metaJSON,
	))
	if err != nil {
		return DriverRecord{}, err
	}

	return rec, nil
}

func (s *PostgresDriverStore) Update(ctx context.Context, d Driver, sealedKey []byte) (DriverRecord, error) {
	capsJSON, err := marshalJSONObject(d.Capabilities)
	if err != nil {
		return DriverRecord{}, err
	}
	metaJSON, err := marshalJSONObject(d.Metadata)
	if err != nil {
		return DriverRecord{}, err
	}

	rec, err := scanDriverRecord(s.pool.QueryRow(ctx, `
		UPDATE agent_drivers
		SET name = $2,
			kind = $3,
			provider = $4,
			base_url = $5,
			model = $6,
			sealed_key = $7,
			key_hint = $8,
			shared = $9,
			is_default = $10,
			max_concurrency = $11,
			status = $12,
			capabilities = $13,
			metadata = $14,
			updated_at = now()
		WHERE id = $1
		RETURNING `+driverSelectColumns,
		d.ID, d.Name, string(d.Kind), d.Provider, d.BaseURL, d.Model,
		sealedKey, d.KeyHint, d.Shared, d.IsDefault, d.MaxConcurrency,
		d.Status, capsJSON, metaJSON,
	))
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return DriverRecord{}, ErrDriverNotFound
	}
	if err != nil {
		return DriverRecord{}, err
	}

	return rec, nil
}

func (s *PostgresDriverStore) Delete(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM agent_drivers WHERE id = $1`, id)
	if isInvalidUUID(err) {
		return ErrDriverNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDriverNotFound
	}
	return nil
}

func (s *PostgresDriverStore) SetDefault(ctx context.Context, ownerID, driverID string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE agent_drivers
			SET is_default = false, updated_at = now()
			WHERE owner_id = $1 AND is_default = true`, ownerID); err != nil {
			return err
		}

		tag, err := tx.Exec(ctx, `
			UPDATE agent_drivers
			SET is_default = true, updated_at = now()
			WHERE id = $1`, driverID)
		if isInvalidUUID(err) {
			return ErrDriverNotFound
		}
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrDriverNotFound
		}

		return nil
	})
}

func (s *PostgresDriverStore) TouchLastSeen(ctx context.Context, id, status string, at time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE agent_drivers
		SET last_seen_at = $2,
			status = CASE WHEN $3 <> '' THEN $3 ELSE status END,
			updated_at = now()
		WHERE id = $1`, id, at, status)
	if isInvalidUUID(err) {
		return ErrDriverNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDriverNotFound
	}
	return nil
}
