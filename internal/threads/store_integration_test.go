//go:build integration

package threads

import (
	"context"
	"errors"
	"slices"
	"testing"
	"web-crawler/internal/database/dbtest"

	"github.com/google/uuid"
)

func TestAThreadKeepsTheTopicsItIsScopedTo(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	insert := func(sql string, args ...any) uuid.UUID {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return uuid.MustParse(id)
	}
	owner := insert(`INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`).String()
	bob := insert(`INSERT INTO users (username, password_hash) VALUES ('bob', 'x') RETURNING id::text`)
	a := insert(`INSERT INTO labs (owner_id, name) VALUES ($1, 'A') RETURNING id::text`, owner)
	b := insert(`INSERT INTO labs (owner_id, name) VALUES ($1, 'B') RETURNING id::text`, owner)
	bobs := insert(`INSERT INTO labs (owner_id, name) VALUES ($1, 'C') RETURNING id::text`, bob)

	svc := NewService(Deps{Store: NewPostgresStore(pool)})
	both := []uuid.UUID{a, b}
	slices.SortFunc(both, func(x, y uuid.UUID) int { return slices.Compare(x[:], y[:]) })

	created, err := svc.Create(ctx, owner, CreateRequest{IncludeTags: []string{"x"}, IncludeTopicIDs: both, TopicID: &a})
	if err != nil || !slices.Equal(created.IncludeTopicIDs, both) || created.TopicID == nil || *created.TopicID != a || !slices.Equal(created.IncludeTags, []string{"x"}) {
		t.Fatalf("created %+v, %v", created, err)
	}
	if list, err := svc.List(ctx, owner, 0); err != nil || len(list) != 1 || !slices.Equal(list[0].IncludeTopicIDs, both) {
		t.Errorf("listed %+v, %v", list, err)
	}

	if _, err := svc.Create(ctx, owner, CreateRequest{IncludeTopicIDs: []uuid.UUID{a, bobs}}); !errors.Is(err, ErrTopicNotFound) {
		t.Errorf("another's topic: %v", err)
	}
	if _, err := svc.UpdateScope(ctx, owner, created.ID, ScopeUpdate{IncludeTopicIDs: &[]uuid.UUID{bobs}}); !errors.Is(err, ErrTopicNotFound) {
		t.Errorf("rescoped to another's topic: %v", err)
	}
	if list, _ := svc.List(ctx, owner, 0); len(list) != 1 || !slices.Equal(list[0].IncludeTopicIDs, both) {
		t.Errorf("a refusal left its mark: %+v", list)
	}

	updated, err := svc.UpdateScope(ctx, owner, created.ID, ScopeUpdate{IncludeTopicIDs: &[]uuid.UUID{b}})
	if err != nil || !slices.Equal(updated.IncludeTopicIDs, []uuid.UUID{b}) || len(updated.IncludeTags) != 0 {
		t.Errorf("rescoped %+v, %v", updated, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM labs WHERE id = $1`, b.String()); err != nil {
		t.Fatal(err)
	}
	// Deleted, the topic stays in the scope until the user takes it out.
	got, err := svc.UpdateScope(ctx, owner, created.ID, ScopeUpdate{IncludeTags: []string{"y"}, IncludeTopicIDs: &[]uuid.UUID{a, b}})
	if err != nil || !slices.Equal(got.IncludeTopicIDs, both) || !slices.Equal(got.MissingTopicIDs, []uuid.UUID{b}) {
		t.Errorf("after the topic is deleted: %+v, missing %v, %v", got.IncludeTopicIDs, got.MissingTopicIDs, err)
	}
	if _, err := svc.Create(ctx, owner, CreateRequest{IncludeTopicIDs: []uuid.UUID{b}}); !errors.Is(err, ErrTopicNotFound) {
		t.Errorf("a new thread on a deleted topic: %v", err)
	}
	if got, err := svc.UpdateScope(ctx, owner, created.ID, ScopeUpdate{IncludeTopicIDs: &[]uuid.UUID{}}); err != nil || len(got.IncludeTopicIDs) != 0 {
		t.Errorf("cleared: %+v, %v", got.IncludeTopicIDs, err)
	}
	if _, err := svc.UpdateScope(ctx, bob.String(), created.ID, ScopeUpdate{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob rescopes lein's thread: %v", err)
	}
}

func TestATurnHandedInIsTold(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	owner := uuid.NewString()
	svc := NewService(Deps{Store: NewPostgresStore(pool)})
	thread, err := svc.Create(ctx, owner, CreateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO research_turns (id, thread_id, seq, question, verification_json) VALUES
			(gen_random_uuid(), $1, 1, 'q', '{"claims": [{"verdict": "supported"}]}'),
			(gen_random_uuid(), $1, 2, 'q', '{"model": "m", "epistemic_stamp": {"driver_name": "ann"}}')`, thread.ID.String()); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, owner, thread.ID)
	if err != nil || got.Turns[0].WriteBack || !got.Turns[1].WriteBack {
		t.Errorf("turns = %+v, %v", got.Turns, err)
	}
}
