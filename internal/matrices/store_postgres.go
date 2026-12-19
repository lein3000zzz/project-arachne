package matrices

import (
	"context"
	"encoding/json"
	"errors"
	"web-crawler/internal/labs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

const matrixColumns = `id, lab_id, owner_id, title, prompt, columns, rows, status, model, error, created_at, updated_at`

func (s *PostgresStore) Create(ctx context.Context, m Matrix) (Matrix, error) {
	cols, rows, err := encodeMatrix(m)
	if err != nil {
		return Matrix{}, err
	}

	qrows, err := s.pool.Query(ctx, `
		INSERT INTO lab_matrices (lab_id, owner_id, title, prompt, columns, rows, status, model, error)
		SELECT id, $2, $3, $4, $5, $6, $7, $8, $9 FROM labs WHERE id = $1 AND owner_id = $2
		RETURNING `+matrixColumns,
		m.LabID, m.OwnerID, m.Title, m.Prompt, cols, rows, m.Status, m.Model, m.Error)
	if err != nil {
		return Matrix{}, err
	}

	created, err := pgx.CollectExactlyOneRow(qrows, scanMatrix)
	if errors.Is(err, pgx.ErrNoRows) {
		return Matrix{}, labs.ErrNotFound
	}

	return created, err
}

func (s *PostgresStore) Save(ctx context.Context, m Matrix) error {
	cols, rows, err := encodeMatrix(m)
	if err != nil {
		return err
	}

	_, err = s.pool.Exec(ctx, `
		UPDATE lab_matrices
		SET title = $2, columns = $3, rows = $4, status = $5, model = $6, error = $7, updated_at = now()
		WHERE id = $1`,
		m.ID, m.Title, cols, rows, m.Status, m.Model, m.Error)

	return err
}

func (s *PostgresStore) List(ctx context.Context, ownerID, labID string) ([]Matrix, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+matrixColumns+`
		FROM lab_matrices
		WHERE lab_id = $1 AND owner_id = $2
		ORDER BY created_at DESC, id DESC`, labID, ownerID)
	if err != nil {
		return nil, err
	}

	list, err := pgx.CollectRows(rows, scanMatrix)
	if err != nil {
		return nil, err
	}

	return nonNil(list), nil
}

func (s *PostgresStore) Get(ctx context.Context, ownerID, id string) (Matrix, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+matrixColumns+`
		FROM lab_matrices
		WHERE id = $1 AND owner_id = $2`, id, ownerID)
	if err != nil {
		return Matrix{}, err
	}

	m, err := pgx.CollectExactlyOneRow(rows, scanMatrix)
	if errors.Is(err, pgx.ErrNoRows) {
		return Matrix{}, ErrNotFound
	}

	return m, err
}

func (s *PostgresStore) Delete(ctx context.Context, ownerID, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM lab_matrices WHERE id = $1 AND owner_id = $2`, id, ownerID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	return err
}

func (s *PostgresStore) Interrupt(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE lab_matrices
		SET status = 'failed', error = 'interrupted by a restart', updated_at = now()
		WHERE status = 'running'`)

	return tag.RowsAffected(), err
}

func encodeMatrix(m Matrix) (cols, rows []byte, err error) {
	if cols, err = json.Marshal(nonNil(m.Columns)); err != nil {
		return nil, nil, err
	}

	rows, err = json.Marshal(nonNil(m.Rows))

	return cols, rows, err
}

func scanMatrix(row pgx.CollectableRow) (Matrix, error) {
	var m Matrix

	err := row.Scan(&m.ID, &m.LabID, &m.OwnerID, &m.Title, &m.Prompt, &m.Columns, &m.Rows,
		&m.Status, &m.Model, &m.Error, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return Matrix{}, err
	}

	m.Columns = nonNil(m.Columns)
	m.Rows = nonNil(m.Rows)

	return m, nil
}
