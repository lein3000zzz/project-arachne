//go:build integration

package questions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"web-crawler/internal/database/dbtest"
	"web-crawler/internal/labs"
)

func TestALabsGapsAreTheQuestionsItLastFailed(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	var owner, a, b string
	if err := pool.QueryRow(ctx, `
		WITH u AS (INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id),
		l AS (INSERT INTO labs (owner_id, name) SELECT id, n FROM u, unnest(ARRAY['a', 'b']) n RETURNING owner_id, id, name)
		SELECT (SELECT owner_id FROM l LIMIT 1), (SELECT id FROM l WHERE name = 'a'), (SELECT id FROM l WHERE name = 'b')`).Scan(&owner, &a, &b); err != nil {
		t.Fatal(err)
	}

	if err := store.Asked(ctx, []string{a, b, a}, "  who coined   the term? ", GapWidened); err != nil {
		t.Fatalf("a lab named twice: %v", err)
	}
	_ = store.Asked(ctx, []string{a}, "when was it built?", GapWeak)
	_ = store.Asked(ctx, []string{a}, "what is it?", "")
	_ = store.Asked(ctx, []string{a}, strings.Repeat("long ", 200), GapNothing)

	gaps, err := store.Gaps(ctx, owner, a)
	if err != nil || len(gaps) != 3 || gaps[2].Question != "who coined the term?" || gaps[2].Gap != GapWidened || len([]rune(gaps[0].Question)) != maxQuestionRunes-1 {
		t.Fatalf("gaps %+v, %v", gaps, err)
	}

	// Answered when asked again: no longer a gap.
	_ = store.Asked(ctx, []string{a}, "who coined the term?", "")
	_ = store.Dismiss(ctx, owner, a, "when was it built?")

	if gaps, _ := store.Gaps(ctx, owner, a); len(gaps) != 1 {
		t.Errorf("after answering one and dismissing another: %+v", gaps)
	}

	if gaps, _ := store.Gaps(ctx, owner, b); len(gaps) != 1 || gaps[0].Question != "who coined the term?" {
		t.Errorf("lab b: %+v", gaps)
	}

	// Dismissed, then asked and failed again: it shows again.
	_ = store.Asked(ctx, []string{a}, "when was it built?", GapUncited)
	if gaps, _ := store.Gaps(ctx, owner, a); len(gaps) != 2 || gaps[0].Gap != GapUncited {
		t.Errorf("asked again: %+v", gaps)
	}

	// Across labs, what was dismissed is told apart rather than left out.
	_ = store.Dismiss(ctx, owner, a, "when was it built?")
	all, err := store.OwnerGaps(ctx, owner)
	dismissed := 0
	for _, g := range all {
		if g.Dismissed {
			dismissed++
		}
	}
	if err != nil || len(all) != 3 || dismissed != 1 {
		t.Errorf("across labs: %+v, %v", all, err)
	}
	if others, err := store.OwnerGaps(ctx, "01890000-0000-7000-8000-000000000000"); err != nil || len(others) != 0 {
		t.Errorf("another's gaps: %+v, %v", others, err)
	}
	if err := store.Restore(ctx, owner, a, "when was it built?"); err != nil {
		t.Error(err)
	}
	if gaps, _ := store.Gaps(ctx, owner, a); len(gaps) != 2 {
		t.Errorf("restored: %+v", gaps)
	}

	if _, err := store.Gaps(ctx, "01890000-0000-7000-8000-000000000000", a); !errors.Is(err, labs.ErrNotFound) {
		t.Errorf("another's lab: %v", err)
	}

	if err := store.Dismiss(ctx, "01890000-0000-7000-8000-000000000000", a, "what is it?"); !errors.Is(err, labs.ErrNotFound) {
		t.Errorf("dismissed in another's lab: %v", err)
	}
}
