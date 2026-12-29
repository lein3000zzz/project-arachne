//go:build integration

package topicagent

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"web-crawler/internal/database/dbtest"
	"web-crawler/internal/labs"
	"web-crawler/internal/weblookup"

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

func TestEntriesFollowTheirEvidence(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	lab := id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, 'Raft') RETURNING id::text`, owner)
	exec(t, pool, `INSERT INTO pages (url, host, status, title) VALUES ('https://a.example/', 'a.example', 200, 'A'), ('https://b.example/', 'b.example', 200, 'B')`)
	fact := func(url, claim string) string {
		return id(t, pool, `
			INSERT INTO facts (url, index_hash, ordinal, claim, about, quote, model, created_at)
			VALUES ($1, 'h', 0, $2, 'Log', $2, 'm', now() - interval '1 year') RETURNING id::text`, url, claim)
	}
	factA, factB := fact("https://a.example/", "Entries are ordered."), fact("https://b.example/", "Entries are not ordered.")
	exec(t, pool, `INSERT INTO topic_pages (lab_id, page_url, created_at) VALUES ($1, 'https://a.example/', now() - interval '1 year')`, lab)

	svc := NewService(NewPostgresStore(pool))
	if _, err := svc.RefreshEntry(ctx, owner, lab, false); err != nil {
		t.Fatal(err)
	}

	version := 1
	step := func(what string, changes bool, check func(string) bool) {
		t.Helper()
		if changes {
			version++
		}
		got, err := svc.GetEntry(ctx, owner, lab)
		if err != nil || got.Version != version || !check(got.BodyMarkdown) {
			t.Fatalf("%s: v%d, want v%d, %v:\n%s", what, got.Version, version, err, got.BodyMarkdown)
		}
		if again, err := svc.GetEntry(ctx, owner, lab); err != nil || again.Version != version {
			t.Fatalf("%s: read again, v%d, %v", what, again.Version, err)
		}
	}

	step("nothing happened", false, func(b string) bool { return !strings.Contains(b, "not ordered") })

	exec(t, pool, `INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, 'https://b.example/')`, lab)
	step("a page with old facts joined", true, func(b string) bool { return strings.Contains(b, "not ordered") && !strings.Contains(b, "Disagree") })

	lo, hi := min(factA, factB), max(factA, factB)
	exec(t, pool, `INSERT INTO fact_links (a, b, relation, similarity, model) VALUES ($1, $2, 'contradict', 0.9, 'm')`, lo, hi)
	step("a contradiction was found", true, func(b string) bool { return strings.Contains(b, "Where Sources Disagree") })

	exec(t, pool, `INSERT INTO pages (url, host, status) VALUES ('https://c.example/', 'c.example', 200)`)
	exec(t, pool, `INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, 'https://c.example/')`, lab)
	step("a page without facts joined", false, func(b string) bool { return true })

	exec(t, pool, `INSERT INTO works (lab_id, url, kind, title, created_at) VALUES ($1, 'https://w.example/', 'paper', 'W', now() - interval '1 year')`, lab)
	step("a work with an old date", true, func(b string) bool { return strings.Contains(b, "https://w.example/") })
	exec(t, pool, `UPDATE works SET verdict = 'keep', snippet = 'judged'`)
	step("the work was judged", true, func(b string) bool { return true })

	exec(t, pool, `UPDATE facts SET stale_at = now() WHERE id = $1`, factB)
	step("a fact went stale", true, func(b string) bool { return !strings.Contains(b, "not ordered") && !strings.Contains(b, "Disagree") })

	exec(t, pool, `DELETE FROM works`)
	exec(t, pool, `DELETE FROM topic_pages WHERE lab_id = $1`, lab)
	step("the pages left", true, func(b string) bool { return strings.Contains(b, emptyClaimsNotice) })
}

func TestRefreshEntryYieldsToWhoeverWroteFirst(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	lab := id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, 'Raft') RETURNING id::text`, owner)
	store := NewPostgresStore(pool)

	save := func(body, by string, version int) TopicEntry {
		t.Helper()
		got, err := store.RefreshEntry(ctx, owner, TopicEntry{LabID: lab, Title: "T", BodyMarkdown: body, UpdatedBy: by}, version)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	refresh := func(body string, version int) TopicEntry {
		t.Helper()
		return save(body, "", version)
	}

	if got := refresh("old", 0); got.Version != 1 || got.BodyMarkdown != "old" || got.UpdatedBy != updatedByCompiler {
		t.Errorf("the first: %+v", got)
	}
	if got := refresh("late", 0); got.Version != 1 || got.BodyMarkdown != "old" {
		t.Errorf("overtaken by the first: %+v", got)
	}
	if got := refresh("fresh", 1); got.Version != 2 || got.BodyMarkdown != "fresh" {
		t.Errorf("unopposed: %+v", got)
	}
	if got := refresh("late", 1); got.Version != 2 || got.BodyMarkdown != "fresh" {
		t.Errorf("overtaken by another refresh: %+v", got)
	}

	exec(t, pool, `UPDATE topic_entries SET body_markdown = 'agent''s', updated_by = 'driver/m', version = version + 1`)
	for _, version := range []int{0, 2, 3} {
		if got := refresh("late", version); got.Version != 3 || got.UpdatedBy != "driver/m" {
			t.Errorf("an agent's entry was replaced from v%d: %+v", version, got)
		}
	}

	if got := save("polished", "llm:m", 2); got.Version != 3 || got.UpdatedBy != "driver/m" {
		t.Errorf("polished from an older one: %+v", got)
	}
	if got := save("polished", "llm:m", 3); got.Version != 4 || got.BodyMarkdown != "polished" || got.UpdatedBy != "llm:m" {
		t.Errorf("polished: %+v", got)
	}
	if got := refresh("rebuilt", 4); got.Version != 5 || got.BodyMarkdown != "rebuilt" || got.UpdatedBy != updatedByCompiler {
		t.Errorf("rebuilt over the server's own polish: %+v", got)
	}
}

func TestARefreshedBriefingDismissesTheUnreadOnesOfItsTopicAndKind(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	other := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('bob', 'x') RETURNING id::text`)
	lab := id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, 'Raft') RETURNING id::text`, owner)
	second := id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, 'Paxos') RETURNING id::text`, owner)
	store := NewPostgresStore(pool)

	save := func(owner, lab, kind, key string) string {
		t.Helper()
		saved, err := store.SaveBriefings(ctx, []Briefing{{OwnerID: owner, LabID: lab, Kind: kind, Title: key, Body: "B", DedupeKey: key}})
		if err != nil {
			t.Fatal(err)
		}
		if len(saved) == 0 {
			return ""
		}
		return saved[0].ID
	}

	read := save(owner, lab, BriefingConflictFound, "c0")
	if _, err := store.SetBriefingStatus(ctx, owner, read, BriefingRead); err != nil {
		t.Fatal(err)
	}
	save(owner, lab, BriefingConflictFound, "c1")
	save(owner, lab, BriefingFrontierUpdate, "f1")
	save(owner, lab, BriefingCounterEvidence, "e1")
	save(owner, second, BriefingConflictFound, "s1")
	save(other, "", BriefingConflictFound, "b1")
	save(owner, lab, BriefingConflictFound, "c2")
	save(owner, lab, BriefingFrontierUpdate, "f2")
	save(owner, lab, BriefingCounterEvidence, "e2")
	unread := func(when, want string) {
		t.Helper()
		if got := id(t, pool, `SELECT string_agg(title, ' ' ORDER BY title) FROM agent_briefings WHERE status = 'unread'`); got != want {
			t.Errorf("%s: unread %q, want %q", when, got, want)
		}
	}
	unread("each topic's last", "b1 c2 e1 e2 f2 s1")

	if again := save(owner, lab, BriefingConflictFound, "c2"); again != "" {
		t.Errorf("saved twice: %s", again)
	}
	unread("nothing new", "b1 c2 e1 e2 f2 s1")

	back := save(owner, lab, BriefingConflictFound, "c1")
	unread("the topic as it stood before", "b1 c1 e1 e2 f2 s1")

	// What the user has seen is not told again, and what is out of date goes.
	if _, err := store.SetBriefingStatus(ctx, owner, back, BriefingDismissed); err != nil {
		t.Fatal(err)
	}
	save(owner, lab, BriefingConflictFound, "c2")
	save(owner, lab, BriefingConflictFound, "c1")
	unread("dismissed by the user", "b1 e1 e2 f2 s1")
	save(owner, lab, BriefingConflictFound, "c2")
	save(owner, lab, BriefingConflictFound, "c0")
	unread("read by the user", "b1 e1 e2 f2 s1")
}

func TestNestedThemesAreNoBridge(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	exec(t, pool, `INSERT INTO pages (url, host, status) VALUES ('https://a.example/', 'a.example', 200)`)
	labs := map[string]string{}
	for _, name := range []string{"root", "child", "leaf", "other"} {
		labs[name] = id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, $2) RETURNING id::text`, owner, name)
		exec(t, pool, `INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, 'https://a.example/')`, labs[name])
	}
	for parent, child := range map[string]string{"root": "child", "child": "leaf"} {
		exec(t, pool, `INSERT INTO theme_relations (parent_id, child_id, owner_id, relation) VALUES ($1, $2, $3, 'contains')`, labs[parent], labs[child], owner)
	}

	saved, err := NewService(NewPostgresStore(pool)).ScanAndSaveBriefings(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range saved {
		if b.Kind == BriefingCrossTopicBridge && !strings.Contains(b.Title, "[[other]]") {
			t.Errorf("bridges a topic to its own: %s", b.Title)
		}
	}
	if len(saved) != 3 {
		t.Errorf("%d briefings, want other's three bridges: %+v", len(saved), saved)
	}
}

func TestABriefingsActionComesBackAsSaved(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	lab := id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, 'Raft') RETURNING id::text`, owner)
	store := NewPostgresStore(pool)

	action := &BriefingAction{Kind: BriefingActionAddSources, Claim: "Raft is slow.",
		Sources:  []labs.SourceRequest{{URL: "https://a.example/", Scope: labs.ScopePage}},
		Findings: []weblookup.CounterFinding{{URL: "https://a.example/", Title: "A", Stance: weblookup.StanceChallenges, Reason: "it is not"}}}
	saved, err := store.SaveBriefings(ctx, []Briefing{
		{OwnerID: owner, LabID: lab, Kind: BriefingCounterEvidence, Title: "T", Body: "B", Action: action},
		{OwnerID: owner, LabID: lab, Kind: BriefingFragileClaim, Title: "none", Body: "B"},
	})
	if err != nil || len(saved) != 2 {
		t.Fatalf("saved %+v, %v", saved, err)
	}

	listed, err := store.ListBriefings(ctx, owner, BriefingFilter{Limit: 10})
	if err != nil || len(listed) != 2 {
		t.Fatalf("listed %+v, %v", listed, err)
	}
	read, err := store.SetBriefingStatus(ctx, owner, saved[0].ID, BriefingRead)
	if err != nil || read.Status != BriefingRead {
		t.Fatalf("read %+v, %v", read, err)
	}

	for _, b := range append(listed, read, saved[0], saved[1]) {
		if want := map[string]*BriefingAction{BriefingCounterEvidence: action}[b.Kind]; !reflect.DeepEqual(b.Action, want) || b.LabID != lab {
			t.Errorf("%s: action %+v, want %+v", b.Kind, b.Action, want)
		}
	}
}

func TestFindingsSurviveWhatADatabaseWouldRefuse(t *testing.T) {
	pool := dbtest.NewPool(t)
	owner := id(t, pool, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	lab := id(t, pool, `INSERT INTO labs (owner_id, name) VALUES ($1, 'Raft') RETURNING id::text`, owner)
	exec(t, pool, `INSERT INTO sources (lab_id, kind, url, max_depth, max_links) VALUES ($1, 'research', 'https://queued.example/', 1, 1)`, lab)

	svc := NewService(NewPostgresStore(pool), WithCounter(&fakeCounter{findings: []weblookup.CounterFinding{
		{URL: "https://queued.example/", Title: "Queued", Stance: weblookup.StanceChallenges},
		{URL: "https://a.example/", Title: "A\x00B", Snippet: "bad\x00byte", Reason: "\x00so", Stance: weblookup.StanceChallenges},
	}}))
	if _, err := svc.Dispatch(context.Background(), owner, lab, DispatchRequest{Action: ActionCounterEvidence, Instruction: "Raft is slow"}); err != nil {
		t.Fatal(err)
	}
	svc.Wait()

	missions, err := svc.ListMissions(context.Background(), owner, lab, 1)
	if err != nil || len(missions) != 1 || missions[0].Status != MissionDone {
		t.Fatalf("missions %+v, %v", missions, err)
	}
	kept, err := svc.ListBriefings(context.Background(), owner, BriefingFilter{Kind: BriefingCounterEvidence})
	if err != nil || len(kept) != 1 || kept[0].Action.Findings[1].Title != "AB" {
		t.Fatalf("kept %+v, %v", kept, err)
	}
	if want := []labs.SourceRequest{{URL: "https://a.example/", Scope: labs.ScopePage}}; !reflect.DeepEqual(kept[0].Action.Sources, want) {
		t.Errorf("offers %+v, want %+v", kept[0].Action.Sources, want)
	}
}
