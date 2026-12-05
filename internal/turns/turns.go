// Package turns lets the search service and the crawler share one model across
// processes: search holds a shared advisory lock while someone waits on an
// answer, and the crawler does not start a page review while anyone holds it.
// A process that dies drops its connection, and the lock with it.
package turns

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

// Any constant nothing else locks on.
const key = 0x7475726e

// A hung database must not hold up the search service's announcements or a
// review for long; past this the review goes ahead.
const queryTimeout = 5 * time.Second

// Announcer holds the lock while search is busy answering. Busy and Idle wait
// on the database: llm.Gate calls them off its hot path.
type Announcer struct {
	logger *zap.SugaredLogger
	pool   *pgxpool.Pool

	mu     sync.Mutex
	conn   *pgxpool.Conn
	closed bool
}

func NewAnnouncer(logger *zap.SugaredLogger, pool *pgxpool.Pool) *Announcer {
	return &Announcer{logger: logger, pool: pool}
}

func (a *Announcer) Busy() {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.closed || a.conn != nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()

	conn, err := a.pool.Acquire(ctx)
	if err != nil {
		a.logger.Warnw("Could not tell the crawler the model is busy", "error", err)
		return
	}

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock_shared($1)`, key); err != nil {
		conn.Release()
		a.logger.Warnw("Could not tell the crawler the model is busy", "error", err)

		return
	}

	a.conn = conn
}

func (a *Announcer) Idle() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.release()
}

// Close lets go of the lock for good, so closing the pool does not wait on
// the connection that holds it.
func (a *Announcer) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.closed = true
	a.release()
}

func (a *Announcer) release() {
	if a.conn == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()

	// A connection still holding the lock must not go back to the pool, where
	// it would keep the crawler waiting: closed, it is dropped on release.
	if _, err := a.conn.Exec(ctx, `SELECT pg_advisory_unlock_shared($1)`, key); err != nil {
		a.logger.Warnw("Could not tell the crawler the model is free; dropping the connection instead", "error", err)
		_ = a.conn.Conn().Close(ctx)
	}

	a.conn.Release()
	a.conn = nil
}

// Waiter holds a page review back while search is answering, and for a
// quiet spell after: an answer makes several model calls with short gaps
// between them.
type Waiter struct {
	logger *zap.SugaredLogger
	pool   *pgxpool.Pool

	quiet time.Duration
	poll  time.Duration
	// Past this a review goes ahead anyway, so steady questions cannot stop
	// indexing.
	limit time.Duration

	mu sync.Mutex
	// Shared by every review: one that starts in a gap between two of an
	// answer's calls knows the lock was held a moment ago.
	lastHeld time.Time
}

func NewWaiter(logger *zap.SugaredLogger, pool *pgxpool.Pool) *Waiter {
	return &Waiter{logger: logger, pool: pool, quiet: 3 * time.Second, poll: 500 * time.Millisecond, limit: 2 * time.Minute}
}

// Wait returns once a review may start, or with ctx's error. It never fails
// otherwise: when the database cannot say, the review goes ahead.
func (w *Waiter) Wait(ctx context.Context) error {
	started := time.Now()
	waited := false

	for {
		held, err := w.held(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			w.logger.Warnw("Could not see whether search is answering; reviewing anyway", "error", err)

			return nil
		}

		now := time.Now()

		w.mu.Lock()
		if held {
			w.lastHeld = now
		}
		rest := w.quiet - now.Sub(w.lastHeld)
		w.mu.Unlock()

		if !held && rest <= 0 {
			if waited {
				w.logger.Infow("A page review waited for search to answer", "waited", time.Since(started))
			}

			return nil
		}

		if now.Sub(started) >= w.limit {
			w.logger.Infow("A page review went ahead while search is still answering", "waited", time.Since(started))
			return nil
		}

		waited = true

		pause := w.poll
		if !held {
			pause = min(pause, rest)
		}

		if err := sleep(ctx, pause); err != nil {
			return err
		}
	}
}

func (w *Waiter) held(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	// Advisory locks are per database, and pg_locks shows every database's.
	// A bigint key shows as its high and low halves.
	var held bool
	err := w.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_locks
			WHERE locktype = 'advisory' AND granted AND objsubid = 1
				AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
				AND ((classid::bigint << 32) | objid::bigint) = $1)`, int64(key)).Scan(&held)

	return held, err
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
