package pages

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Dates reads when pages were fetched, and when they say they were published.
type Dates struct {
	pool *pgxpool.Pool
}

func NewDates(pool *pgxpool.Pool) *Dates {
	return &Dates{pool: pool}
}

// Published is the publication date of those of the pages that give one.
func (d *Dates) Published(ctx context.Context, urls []string) (map[string]time.Time, error) {
	return d.read(ctx, `SELECT url, published_at FROM pages WHERE url = ANY($1) AND published_at IS NOT NULL`, urls)
}

// Fetched is when those of the pages that were fetched were fetched last.
func (d *Dates) Fetched(ctx context.Context, urls []string) (map[string]time.Time, error) {
	return d.read(ctx, `SELECT url, fetched_at FROM pages WHERE url = ANY($1) AND fetched_at IS NOT NULL`, urls)
}

func (d *Dates) read(ctx context.Context, query string, urls []string) (map[string]time.Time, error) {
	rows, err := d.pool.Query(ctx, query, urls)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]time.Time{}

	for rows.Next() {
		var (
			url string
			t   time.Time
		)

		if err := rows.Scan(&url, &t); err != nil {
			return nil, err
		}

		out[url] = t
	}

	return out, rows.Err()
}
