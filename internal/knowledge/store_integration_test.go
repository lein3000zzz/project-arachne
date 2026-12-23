//go:build integration

package knowledge

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
	"web-crawler/internal/database/dbtest"

	"github.com/jackc/pgx/v5/pgxpool"
)

func exec(t *testing.T, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func id(t *testing.T, pool *pgxpool.Pool, query string, args ...any) string {
	t.Helper()
	var out string
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func TestVerifySourcesWantsFetchedPages(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	lab := id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, 'L') RETURNING id::text`, owner)

	exec(t, pool, `INSERT INTO pages (url, host, status) VALUES
		('https://a.example/ok', 'a.example', 200), ('https://a.example/gone', 'a.example', 404), ('https://a.example/seen', 'a.example', NULL)`)
	urls := []string{"https://a.example/ok", "https://a.example/gone", "https://a.example/seen", "https://a.example/unknown"}
	var factIDs []string
	for _, u := range urls {
		exec(t, pool, `INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, $2)`, lab, u)
		factIDs = append(factIDs, id(t, pool, `INSERT INTO facts (url, index_hash, ordinal, claim, quote, model) VALUES ($1, 'h', 0, 'c', 'q', 'm') RETURNING id::text`, u))
	}

	store := NewPostgresStore(pool)
	if gotURLs, gotFacts, err := store.VerifySources(ctx, owner, urls, factIDs); err != nil || gotURLs != 1 || gotFacts != 1 {
		t.Errorf("tagged pages verified: %d urls, %d facts, %v; want 1 and 1", gotURLs, gotFacts, err)
	}
}

func TestSketchesAreReadAsStored(t *testing.T) {
	pool := dbtest.NewPool(t)
	for url, sketch := range map[string][]byte{"https://a.example/1": sketchOf("alpha").Bytes(), "https://m.example/1": sketchOf("alpha").Bytes(), "https://short.example/": {}} {
		exec(t, pool, `INSERT INTO page_reviews (url, content_hash, decision, model, tool_calls, seconds, sketch) VALUES ($1, 'h', 'index', 'm', 0, 0, $2)`, url, sketch)
	}

	urls := []string{"https://a.example/1", "https://m.example/1", "https://short.example/", "https://unreviewed.example/"}
	sketches, err := NewPostgresStore(pool).Sketches(context.Background(), urls)
	if err != nil || len(sketches) != 2 || CountIndependentTexts(urls, sketches) != 3 {
		t.Errorf("%d sketches, %d texts, %v", len(sketches), CountIndependentTexts(urls, sketches), err)
	}
}

func TestGetTurnReadsTrustFromTheStamp(t *testing.T) {
	pool := dbtest.NewPool(t)
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	thread := id(t, pool, `INSERT INTO research_threads (id, owner_id) VALUES (gen_random_uuid(), $1) RETURNING id::text`, owner)

	const supported = `{"claims": [{"verdict": "unsupported"}, {"verdict": "supported"}]}`
	for i, tc := range []struct {
		name                string
		verify, hops, stamp string
		verified, byServer  bool
	}{
		{"server's own", supported, `[]`, `{"driver_id": "server-default", "driver_name": "Server Default"}`, true, true},
		{"server's own, by hops", `{}`, `[{"supported_count": 0}, {"supported_count": 2}]`, `{"driver_id": "server-default"}`, true, true},
		{"server's own, nothing borne out", `{"claims": [{"verdict": "unchecked"}]}`, `[]`, `{"driver_id": "server-default", "cited_sources": 2, "grounded_rate": 1}`, false, true},
		{"a user's driver by that name", supported, `[]`, `{"driver_id": "0197a0de-0000-7000-8000-000000000000", "driver_name": "Server Default"}`, true, false},
		{"write-back by that name", `{"epistemic_stamp": {"driver_name": "Server Default"}}`, `[]`, `{"driver_name": "Server Default", "cited_sources": 2, "grounded_rate": 1}`, true, false},
		{"from before stamps", supported, `[]`, `{}`, true, false},
	} {
		turn := id(t, pool, `
			INSERT INTO research_turns (id, thread_id, seq, question, answer_text, driver_name, weak, abstained, verification_json, hops_json, epistemic_stamp)
			VALUES (gen_random_uuid(), $1, $2, 'q', 'a', 'Server Default', true, true, $3, $4, $5) RETURNING id::text`,
			thread, i+1, tc.verify, tc.hops, tc.stamp)

		got, err := NewPostgresStore(pool).GetTurn(context.Background(), owner, thread, turn)
		if err != nil || got.Verified != tc.verified || got.ByServer != tc.byServer || !got.Weak || !got.Abstained {
			t.Errorf("%s: verified %v, by server %v, %v", tc.name, got.Verified, got.ByServer, err)
		}
	}
}

func TestGetTurnKeepsWhatTheAnswerCites(t *testing.T) {
	pool := dbtest.NewPool(t)
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	thread := id(t, pool, `INSERT INTO research_threads (id, owner_id) VALUES (gen_random_uuid(), $1) RETURNING id::text`, owner)
	exec(t, pool, `INSERT INTO user_endpoints (user_id, provider, base_url, model) VALUES ($1, 'openai-compatible', 'https://llm.example', 'mine')`, owner)

	for i, model := range []string{"server-model", "mine"} {
		turn := id(t, pool, `
			INSERT INTO research_turns (id, thread_id, seq, question, answer_text, model, sources_json, epistemic_stamp)
			VALUES (gen_random_uuid(), $1, $2, 'q', 'Only this [2].', $3,
				'[{"n": 1, "url": "https://a.example/"}, {"n": 2, "url": "https://b.example/"}]', '{"driver_id": "server-default"}') RETURNING id::text`,
			thread, i+1, model)
		got, err := NewPostgresStore(pool).GetTurn(context.Background(), owner, thread, turn)
		if err != nil || !slices.Equal(got.SourceURLs, []string{"https://b.example/"}) || got.ByServer != (model == "server-model") {
			t.Errorf("%s: cites %v, by server %v, %v", model, got.SourceURLs, got.ByServer, err)
		}
	}
}

func TestBootstrapSeesOnlyTheOwnersSubmissions(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewPostgresStore(pool)
	users := map[string]string{}
	for _, name := range []string{"lein", "bob"} {
		users[name] = id(t, pool, `INSERT INTO users (username, password_hash) VALUES ($1, 'x') RETURNING id::text`, name)
		lab := id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, 'L') RETURNING id::text`, users[name])
		exec(t, pool, `INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, 'https://a.example/')`, lab)
	}
	exec(t, pool, `INSERT INTO fact_chunks (url, index_hash, ordinal, text_hash, facts, rejected, seconds, model) VALUES ('https://a.example/', 'h', 0, 't', 2, 0, 0, 'm')`)
	exec(t, pool, `INSERT INTO facts (url, index_hash, ordinal, claim, quote, model, submitted_by) VALUES
		('https://a.example/', 'h', 0, 'drawn', 'q', 'm', NULL), ('https://a.example/', 'h', 0, 'submitted', 'q', 'm', $1),
		('https://a.example/', 'h', 0, 'submitted', 'q', 'agent/of-old', NULL)`, users["lein"])

	for name, want := range map[string]int{"lein": 3, "bob": 2} {
		got, _, err := store.ListActiveFacts(context.Background(), users[name], "")
		if err != nil || len(got) != want || slices.ContainsFunc(got, func(f FactRecord) bool { return f.Submitted != (f.Claim == "submitted") }) {
			t.Errorf("%s sees %+v, %v", name, got, err)
		}
	}
}

// overtaken has the user save the concept right after someone else read it.
type overtaken struct {
	*PostgresStore
	save func()
}

func (o *overtaken) GetConcept(ctx context.Context, ownerID, conceptID string) (Concept, error) {
	c, err := o.PostgresStore.GetConcept(ctx, ownerID, conceptID)
	if save := o.save; save != nil {
		o.save = nil
		save()
	}
	return c, err
}

func (o *overtaken) GetConceptBySlug(ctx context.Context, ownerID, slug string) (Concept, error) {
	c, err := o.PostgresStore.GetConceptBySlug(ctx, ownerID, slug)
	if save := o.save; save != nil && err == nil {
		o.save = nil
		save()
	}
	return c, err
}

func TestNobodyOverwritesANoteJustSaved(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	store := NewPostgresStore(pool)
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	lab := id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, 'L') RETURNING id::text`, owner)
	exec(t, pool, `INSERT INTO pages (url, host, status) VALUES ('https://a.example/', 'a.example', 200)`)
	exec(t, pool, `INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, 'https://a.example/')`, lab)
	exec(t, pool, `INSERT INTO fact_chunks (url, index_hash, ordinal, text_hash, facts, rejected, seconds, model) VALUES ('https://a.example/', 'h', 0, 't', 2, 0, 0, 'm')`)
	exec(t, pool, `INSERT INTO facts (url, index_hash, ordinal, claim, about, quote, model) VALUES
		('https://a.example/', 'h', 0, 'Ordered.', 'Raft log', 'q', 'm'), ('https://a.example/', 'h', 0, 'Three.', 'Paxos roles', 'q', 'm')`)

	user := NewService(store)
	for name, other := range map[string]func(*Service, string) error{
		"a tag edit": func(s *Service, concept string) error {
			_, err := s.UpdateConcept(ctx, owner, concept, ConceptUpdate{Tags: &[]string{"x"}, ByAgent: true})
			return err
		},
		"a bootstrap": func(s *Service, _ string) error {
			_, err := s.BootstrapFromFacts(ctx, owner, "")
			return err
		},
	} {
		exec(t, pool, `DELETE FROM knowledge_concepts`)
		if _, err := user.BootstrapFromFacts(ctx, owner, ""); err != nil {
			t.Fatal(err)
		}
		c, err := store.GetConceptBySlug(ctx, owner, "paxos-roles")
		if err != nil {
			t.Fatal(err)
		}

		body := "an hour of work"
		racing := &overtaken{PostgresStore: store, save: func() {
			time.Sleep(time.Millisecond)
			if _, err := user.UpdateConcept(ctx, owner, c.ID, ConceptUpdate{BodyMarkdown: &body}); err != nil {
				t.Errorf("%s: the user's save: %v", name, err)
			}
		}}
		if err := other(NewService(racing), c.ID); err != nil {
			t.Errorf("%s: %v", name, err)
		}

		got, err := store.GetConcept(ctx, owner, c.ID)
		if err != nil || got.BodyMarkdown != body || got.Authorship != AuthorshipUserNote {
			t.Errorf("%s left %s: %q, %v", name, got.Authorship, got.BodyMarkdown, err)
		}
		edges, _ := store.ListEdges(ctx, owner)
		if slices.ContainsFunc(edges, func(e Edge) bool {
			return e.Authorship == AuthorshipVerified && (e.FromConceptID == c.ID || e.ToConceptID == c.ID)
		}) {
			t.Errorf("%s left a verified edge on a note: %+v", name, edges)
		}
	}

	gone := Concept{ID: "0197a0de-0000-7000-8000-000000000000", OwnerID: owner, Authorship: AuthorshipUserNote}
	if _, err := store.UpdateConcept(ctx, gone, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("updating what is not there: %v", err)
	}
}
