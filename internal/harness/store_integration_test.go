//go:build integration

package harness

import (
	"context"
	"strings"
	"testing"
	"web-crawler/internal/database/dbtest"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
)

func seeded(t *testing.T) (*pgxpool.Pool, string, string) {
	t.Helper()
	pool := dbtest.NewPool(t)
	ctx := context.Background()

	var owner, lab string
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO labs (owner_id, name) VALUES ($1, 'L') RETURNING id::text`, owner).Scan(&lab); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO pages (url, host, status, title, fetched_at) VALUES
			('https://a.example/1', 'a.example', 200, 'A', now()), ('https://b.example/2', 'b.example', 200, 'B', now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, 'https://a.example/1')`, lab); err != nil {
		t.Fatal(err)
	}
	return pool, owner, lab
}

func TestWriteClaimRecordsWhoAndKeepsDistinctClaims(t *testing.T) {
	pool, owner, _ := seeded(t)
	ctx := context.Background()
	store := NewPostgresWritebackStore(pool, nil)

	write := func(claim string) string {
		t.Helper()
		id, err := store.WriteClaim(ctx, owner, VerifiedClaim{URL: "https://a.example/1", Claim: claim, Quote: "the same words", Model: "agent/m"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	poor := write("Effect at p > 0.05.")
	better := write("Effect at p < 0.05.")
	if poor == better {
		t.Error("a claim on the same quote shadowed another")
	}
	if again := write("effect  at p < 0.05"); again != better {
		t.Error("the same claim was stored twice")
	}

	var bob string
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, password_hash) VALUES ('bob', 'x') RETURNING id::text`).Scan(&bob); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO page_tags (owner_id, page_url, tag) VALUES ($1, 'https://a.example/1', 't')`, bob); err != nil {
		t.Fatal(err)
	}
	if theirs, err := store.WriteClaim(ctx, bob, VerifiedClaim{URL: "https://a.example/1", Claim: "Effect at p < 0.05.", Quote: "the same words", Model: "m"}); err != nil || theirs == better {
		t.Errorf("another user was handed a claim only its submitter sees: %v", err)
	}

	var count, submitted int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE submitted_by = $1) FROM facts`, owner).Scan(&count, &submitted); err != nil || count != 3 || submitted != 2 {
		t.Errorf("%d facts, %d with their submitter, %v", count, submitted, err)
	}
}

func TestOneClaimHandedInAtOnceIsStoredOnce(t *testing.T) {
	pool, owner, _ := seeded(t)
	store := NewPostgresWritebackStore(pool, nil)

	var group errgroup.Group
	for range 8 {
		group.Go(func() error {
			_, err := store.WriteClaim(context.Background(), owner, VerifiedClaim{URL: "https://a.example/1", Claim: "One.", Quote: "the same words", Model: "m"})
			return err
		})
	}
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}

	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM facts`).Scan(&count); err != nil || count != 1 {
		t.Errorf("stored %d times, %v", count, err)
	}
}

func TestEncyclopediaWriteBackListsWhatItCites(t *testing.T) {
	pool, owner, lab := seeded(t)
	ctx := context.Background()
	store := NewPostgresWritebackStore(pool, nil)

	res, err := NewGate(store, store, store, store).SubmitSynthesis(ctx, owner, SynthesisSubmission{
		Kind: SynthesisKindEncyclopedia, TargetID: lab, AgentName: "deterministic",
		Body:      "One [1], again [2], two [3].\n\n## Sources\n\n1. https://a.example/1\n2. https://a.example/1\n3. https://b.example/2\n",
		CitedURLs: []string{"https://a.example/1", "https://a.example/1", "https://b.example/2"},
	})
	if err != nil || !res.Accepted {
		t.Fatalf("%+v, %v", res, err)
	}

	var body, by string
	if err := pool.QueryRow(ctx, `SELECT body_markdown, updated_by FROM topic_entries WHERE lab_id = $1`, lab).Scan(&body, &by); err != nil {
		t.Fatal(err)
	}
	if want := "One [1], again [1], two [2].\n\n## Sources\n\n1. [A](<https://a.example/1>)\n2. [B](<https://b.example/2>)\n"; body != want {
		t.Errorf("body:\n%s\nwant:\n%s", body, want)
	}
	if !strings.HasPrefix(by, "external:") {
		t.Errorf("signed %q: the next refresh would take it for the server's own and replace it", by)
	}
}
