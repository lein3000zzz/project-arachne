package hypotheses

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"web-crawler/internal/labs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	invalidTextRepresentation = "22P02"
	foreignKeyViolation       = "23503"
)

type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

const hypothesisColumns = `id, lab_id, owner_id, statement, notes, status, dossier_json, evaluated_at, created_at, updated_at`

func scanHypothesis(row pgx.CollectableRow) (Hypothesis, error) {
	var (
		h   Hypothesis
		raw []byte
	)

	err := row.Scan(
		&h.ID, &h.LabID, &h.OwnerID, &h.Statement, &h.Notes,
		&h.Status, &raw, &h.EvaluatedAt, &h.CreatedAt, &h.UpdatedAt,
	)
	if err != nil {
		return Hypothesis{}, err
	}

	if len(raw) > 0 {
		var d Dossier
		if err := json.Unmarshal(raw, &d); err != nil {
			return Hypothesis{}, err
		}

		normalizeDossier(&d)
		h.Dossier = &d
	}

	return h, nil
}

func scanHypothesisRow(row pgx.Row) (Hypothesis, error) {
	var (
		h   Hypothesis
		raw []byte
	)

	err := row.Scan(
		&h.ID, &h.LabID, &h.OwnerID, &h.Statement, &h.Notes,
		&h.Status, &raw, &h.EvaluatedAt, &h.CreatedAt, &h.UpdatedAt,
	)
	if err != nil {
		return Hypothesis{}, err
	}

	if len(raw) > 0 {
		var d Dossier
		if err := json.Unmarshal(raw, &d); err != nil {
			return Hypothesis{}, err
		}

		normalizeDossier(&d)
		h.Dossier = &d
	}

	return h, nil
}

func normalizeDossier(d *Dossier) {
	if d.Supports == nil {
		d.Supports = []EvidenceItem{}
	}
	if d.Challenges == nil {
		d.Challenges = []EvidenceItem{}
	}
	if d.Nuances == nil {
		d.Nuances = []EvidenceItem{}
	}
}

func (s *PostgresStore) Create(ctx context.Context, ownerID, labID, statement, notes string) (Hypothesis, error) {
	h, err := scanHypothesisRow(s.pool.QueryRow(ctx, `
		INSERT INTO lab_hypotheses (lab_id, owner_id, statement, notes)
		VALUES ($1, $2, $3, $4)
		RETURNING `+hypothesisColumns,
		labID, ownerID, statement, notes,
	))
	if isInvalidUUID(err) || isForeignKeyViolation(err) {
		return Hypothesis{}, labs.ErrNotFound
	}

	return h, err
}

func (s *PostgresStore) List(ctx context.Context, ownerID, labID string) ([]Hypothesis, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+hypothesisColumns+`
		FROM lab_hypotheses
		WHERE owner_id = $1 AND lab_id = $2
		ORDER BY created_at DESC, id DESC`,
		ownerID, labID,
	)
	if isInvalidUUID(err) {
		return []Hypothesis{}, nil
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, scanHypothesis)
}

func (s *PostgresStore) Get(ctx context.Context, ownerID, labID, id string) (Hypothesis, error) {
	h, err := scanHypothesisRow(s.pool.QueryRow(ctx, `
		SELECT `+hypothesisColumns+`
		FROM lab_hypotheses
		WHERE id = $1 AND lab_id = $2 AND owner_id = $3`,
		id, labID, ownerID,
	))
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Hypothesis{}, ErrNotFound
	}

	return h, err
}

func (s *PostgresStore) Update(ctx context.Context, ownerID, labID, id, statement, notes, status string) (Hypothesis, error) {
	h, err := scanHypothesisRow(s.pool.QueryRow(ctx, `
		UPDATE lab_hypotheses
		SET statement = $4, notes = $5, status = $6, updated_at = now()
		WHERE id = $1 AND lab_id = $2 AND owner_id = $3
		RETURNING `+hypothesisColumns,
		id, labID, ownerID, statement, notes, status,
	))
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Hypothesis{}, ErrNotFound
	}

	return h, err
}

func (s *PostgresStore) SaveEvaluation(ctx context.Context, ownerID, labID, id, status string, dossier Dossier, evaluatedAt time.Time) (Hypothesis, error) {
	normalizeDossier(&dossier)

	raw, err := json.Marshal(dossier)
	if err != nil {
		return Hypothesis{}, err
	}

	h, err := scanHypothesisRow(s.pool.QueryRow(ctx, `
		UPDATE lab_hypotheses
		SET status = $4, dossier_json = $5, evaluated_at = $6, updated_at = now()
		WHERE id = $1 AND lab_id = $2 AND owner_id = $3
		RETURNING `+hypothesisColumns,
		id, labID, ownerID, status, raw, evaluatedAt.UTC(),
	))
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Hypothesis{}, ErrNotFound
	}

	return h, err
}

func (s *PostgresStore) Delete(ctx context.Context, ownerID, labID, id string) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM lab_hypotheses
		WHERE id = $1 AND lab_id = $2 AND owner_id = $3`,
		id, labID, ownerID,
	)
	if isInvalidUUID(err) {
		return ErrNotFound
	}

	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	return err
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == invalidTextRepresentation
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation
}
