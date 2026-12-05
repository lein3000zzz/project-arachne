//go:build integration

package turns

import (
	"context"
	"errors"
	"testing"
	"time"
	"web-crawler/internal/database/dbtest"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

// processes gives search and the crawler a pool each on one database, and a
// waiter that polls quickly.
func processes(t *testing.T, quiet, limit time.Duration) (*Announcer, *Waiter, *pgxpool.Pool) {
	t.Helper()

	search := dbtest.NewPool(t)

	crawler, err := pgxpool.NewWithConfig(context.Background(), search.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(crawler.Close)

	logger := zap.NewNop().Sugar()
	announcer := NewAnnouncer(logger, search)
	t.Cleanup(announcer.Close)

	waiter := NewWaiter(logger, crawler)
	waiter.quiet, waiter.poll, waiter.limit = quiet, 20*time.Millisecond, limit

	return announcer, waiter, crawler
}

func waitIn(ctx context.Context, w *Waiter) <-chan error {
	done := make(chan error, 1)
	go func() { done <- w.Wait(ctx) }()

	return done
}

func TestNobodyAnsweringMeansNoWait(t *testing.T) {
	_, waiter, _ := processes(t, time.Second, time.Minute)

	started := time.Now()
	if err := waiter.Wait(context.Background()); err != nil || time.Since(started) > 500*time.Millisecond {
		t.Errorf("%v after %v: a review waited with search idle", err, time.Since(started))
	}
}

func TestAReviewWaitsForAnAnswerAndAQuietSpellAfter(t *testing.T) {
	quiet := 700 * time.Millisecond
	announcer, waiter, _ := processes(t, quiet, time.Minute)

	announcer.Busy()
	done := waitIn(context.Background(), waiter)

	select {
	case err := <-done:
		t.Fatalf("%v: a review went ahead while search was answering", err)
	case <-time.After(time.Second):
	}

	announcer.Idle()
	idle := time.Now()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the review never went ahead once search was idle")
	}

	// It last saw the lock held a poll and a round trip or so before search
	// let go.
	if after := time.Since(idle); after < quiet/2 {
		t.Errorf("went ahead %v after search was idle, before the %v quiet", after, quiet)
	}

	// A review that starts in a gap between two of an answer's calls knows
	// from another one that search was busy a moment ago.
	announcer.Busy()
	other := waitIn(context.Background(), waiter)
	time.Sleep(200 * time.Millisecond)
	announcer.Idle()
	idle = time.Now()

	if err := waiter.Wait(context.Background()); err != nil || time.Since(idle) < quiet/2 {
		t.Errorf("%v after %v: went ahead in a gap between an answer's calls", err, time.Since(idle))
	}

	if err := <-other; err != nil {
		t.Fatal(err)
	}
}

func TestAReviewGoesAheadOnceItHasWaitedLongEnough(t *testing.T) {
	announcer, waiter, _ := processes(t, time.Second, 500*time.Millisecond)

	announcer.Busy()

	started := time.Now()

	select {
	case err := <-waitIn(context.Background(), waiter):
		if err != nil || time.Since(started) < 500*time.Millisecond {
			t.Errorf("%v after %v", err, time.Since(started))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("steady answering held the review back for good")
	}
}

func TestWaitingEndsWithItsContext(t *testing.T) {
	announcer, waiter, _ := processes(t, time.Second, time.Minute)

	announcer.Busy()

	ctx, cancel := context.WithCancel(context.Background())
	done := waitIn(ctx, waiter)

	time.Sleep(200 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%v, want the context's error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting outlived its context")
	}
}

func TestASearchProcessThatDiesLeavesNothingHeld(t *testing.T) {
	announcer, waiter, crawler := processes(t, 300*time.Millisecond, time.Minute)

	announcer.Busy()

	if _, err := crawler.Exec(context.Background(), `
		SELECT pg_terminate_backend(pid) FROM pg_locks
		WHERE locktype = 'advisory' AND ((classid::bigint << 32) | objid::bigint) = $1
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, int64(key)); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-waitIn(context.Background(), waiter):
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the lock outlived the connection that held it")
	}

	// Search finds its connection gone and carries on.
	announcer.Idle()
	announcer.Busy()

	if held, err := waiter.held(context.Background()); err != nil || !held {
		t.Errorf("held %v, %v: busy again after losing its connection", held, err)
	}
}
