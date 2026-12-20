package bookmarks

import (
	"context"
	"errors"
	"fmt"
	"time"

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

func scanBookmark(row interface{ Scan(dest ...any) error }) (Bookmark, error) {
	var (
		b     Bookmark
		rawID string
	)

	err := row.Scan(
		&rawID,
		&b.OwnerID,
		&b.Kind,
		&b.TargetID,
		&b.Title,
		&b.URL,
		&b.Note,
		&b.Collection,
		&b.CreatedAt,
	)
	if err != nil {
		return Bookmark{}, err
	}

	b.ID, err = uuid.Parse(rawID)
	if err != nil {
		return Bookmark{}, err
	}

	return b, nil
}

func (s *PostgresStore) List(ctx context.Context, ownerID, kind, collection string) ([]Bookmark, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, owner_id::text, kind, target_id, title, url, note, collection, created_at
		FROM bookmarks
		WHERE owner_id = $1
		  AND ($2 = '' OR kind = $2)
		  AND ($3 = '' OR collection = $3)
		ORDER BY created_at DESC, id DESC`,
		ownerID, kind, collection)
	if isInvalidUUID(err) {
		return []Bookmark{}, nil
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Bookmark, error) {
		return scanBookmark(row)
	})
}

func (s *PostgresStore) Save(ctx context.Context, b Bookmark) (Bookmark, error) {
	if b.ID == uuid.Nil {
		b.ID = uuid.New()
	}
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now().UTC()
	}

	row := s.pool.QueryRow(ctx, `
		INSERT INTO bookmarks (id, owner_id, kind, target_id, title, url, note, collection, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (owner_id, kind, target_id) DO UPDATE
		SET title = EXCLUDED.title,
		    url = EXCLUDED.url,
		    note = EXCLUDED.note,
		    collection = EXCLUDED.collection
		RETURNING id::text, owner_id::text, kind, target_id, title, url, note, collection, created_at`,
		b.ID.String(),
		b.OwnerID,
		b.Kind,
		b.TargetID,
		b.Title,
		b.URL,
		b.Note,
		b.Collection,
		b.CreatedAt,
	)

	saved, err := scanBookmark(row)
	if isInvalidUUID(err) {
		return Bookmark{}, fmt.Errorf("%w: invalid owner_id", ErrInvalid)
	}
	if err != nil {
		return Bookmark{}, err
	}

	return saved, nil
}

func (s *PostgresStore) Delete(ctx context.Context, ownerID string, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM bookmarks
		WHERE id = $1 AND owner_id = $2`,
		id.String(), ownerID)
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

func (s *PostgresStore) Collections(ctx context.Context, ownerID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT collection
		FROM bookmarks
		WHERE owner_id = $1 AND collection <> ''
		ORDER BY collection ASC`,
		ownerID)
	if isInvalidUUID(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}

	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if list == nil {
		return []string{}, nil
	}

	return list, nil
}
