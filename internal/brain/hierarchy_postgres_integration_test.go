//go:build integration

package brain

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"web-crawler/internal/database/dbtest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type mergeFixture struct {
	t      *testing.T
	pool   *pgxpool.Pool
	owner  string
	target uuid.UUID
	source uuid.UUID
	other  uuid.UUID
}

func newMergeFixture(t *testing.T) *mergeFixture {
	t.Helper()

	f := &mergeFixture{t: t, pool: dbtest.NewPool(t)}
	f.owner = f.id(`INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`)
	f.target = f.lab("Target Topic", []string{"alpha"})
	f.source = f.lab("Source Topic", []string{"beta"})
	f.other = f.lab("Other Topic", nil)

	return f
}

func (f *mergeFixture) id(sql string, args ...any) string {
	f.t.Helper()

	var id string
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}

	return id
}

func (f *mergeFixture) lab(name string, tags []string) uuid.UUID {
	f.t.Helper()

	if tags == nil {
		tags = []string{}
	}

	return uuid.MustParse(f.id(`INSERT INTO labs (owner_id, name, tags) VALUES ($1, $2, $3) RETURNING id::text`, f.owner, name, tags))
}

func (f *mergeFixture) exec(sql string, args ...any) {
	f.t.Helper()

	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *mergeFixture) strings(sql string, args ...any) []string {
	f.t.Helper()

	rows, err := f.pool.Query(context.Background(), sql, args...)
	if err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	defer rows.Close()

	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}

	return out
}

func (f *mergeFixture) want(what string, want []string, sql string, args ...any) {
	f.t.Helper()

	if got := f.strings(sql, args...); !slices.Equal(got, want) {
		f.t.Errorf("%s = %q, want %q", what, got, want)
	}
}

// Every table that hangs off a lab has a row that moves cleanly and, where the
// schema has a unique constraint, one that collides with the target's.
func TestMergeThemesMovesAFullyPopulatedTopic(t *testing.T) {
	f := newMergeFixture(t)
	ctx := context.Background()
	target, source, other := f.target.String(), f.source.String(), f.other.String()

	subtopic := func(lab, name string, position int) string {
		return f.id(`INSERT INTO lab_subtopics (lab_id, name, position) VALUES ($1, $2, $3) RETURNING id::text`, lab, name, position)
	}
	sharedSubDst := subtopic(target, "Consensus", 0)
	sharedSubSrc := subtopic(source, "consensus", 0)
	subtopic(source, "Storage", 1)

	gathering := func(lab, status string) string {
		return f.id(`INSERT INTO gatherings (lab_id, status) VALUES ($1, $2) RETURNING id::text`, lab, status)
	}
	gathering(target, "running")
	gathering(source, "running")
	gathering(source, "done")

	addSource := func(lab, url string) string {
		return f.id(`INSERT INTO sources (lab_id, kind, url, max_depth, max_links) VALUES ($1, 'link', $2, 1, 1) RETURNING id::text`, lab, url)
	}
	sharedSourceDst := addSource(target, "https://shared.dev/")
	sharedSourceSrc := addSource(source, "https://shared.dev/")
	ownSource := addSource(source, "https://only-source.dev/")

	page := func(url string) string {
		return f.id(`INSERT INTO pages (url, host, status) VALUES ($1, 'x.dev', 200) RETURNING id::text`, url)
	}
	sharedPage, ownPage, extraPage := page("https://shared.dev/"), page("https://only-source.dev/"), page("https://shared.dev/extra")
	for _, sp := range [][2]string{{sharedSourceDst, sharedPage}, {sharedSourceSrc, sharedPage}, {sharedSourceSrc, extraPage}, {ownSource, ownPage}} {
		f.exec(`INSERT INTO source_pages (source_id, page_id) VALUES ($1, $2)`, sp[0], sp[1])
	}
	f.exec(`INSERT INTO runs (id, start_url, max_depth, max_links, source_id) VALUES
		('run-shared', 'https://shared.dev/', 1, 1, $1), ('run-own', 'https://only-source.dev/', 1, 1, $2)`, sharedSourceSrc, ownSource)

	research := func(lab, status string) string {
		return f.id(`INSERT INTO research_runs (lab_id, found_budget, read_budget, status) VALUES ($1, 1, 1, $2) RETURNING id::text`, lab, status)
	}
	research(target, "running")
	runningSrc := research(source, "running")
	focused := research(source, "done")

	work := func(lab, url, doi, openalex string) string {
		return f.id(`INSERT INTO works (lab_id, url, kind, doi, openalex_id) VALUES ($1, $2, 'paper', $3, $4) RETURNING id::text`, lab, url, doi, openalex)
	}
	urlDst, urlSrc := work(target, "https://w/url", "", ""), work(source, "https://w/url", "", "")
	doiDst, doiSrc := work(target, "https://w/doi-a", "10.1/x", ""), work(source, "https://w/doi-b", "10.1/x", "")
	oaDst, oaSrc := work(target, "https://w/oa-a", "", "W1"), work(source, "https://w/oa-b", "", "W1")
	soloA, soloB := work(source, "https://w/solo-a", "10.1/solo", "W2"), work(source, "https://w/solo-b", "", "")

	f.exec(`UPDATE works SET subtopic_id = $1, source_id = $2, first_run = $3 WHERE id = $4`, sharedSubSrc, sharedSourceSrc, focused, soloA)
	f.exec(`UPDATE research_runs SET focus_work = $1, focus_subtopic = $2 WHERE id = $3`, doiSrc, sharedSubSrc, focused)

	f.exec(`INSERT INTO work_finds (work_id, channel, query, via_work, run_id) VALUES
		($1, 'search', 'same query', NULL, NULL), ($2, 'search', 'same query', NULL, NULL),
		($2, 'search', 'source query', NULL, $3), ($4, 'reference', '', $5, $3)`, urlDst, urlSrc, focused, soloA, oaSrc)
	f.exec(`INSERT INTO work_links (lab_id, from_work, to_work) VALUES
		($1, $2, $3), ($4, $5, $6), ($4, $7, $8), ($4, $7, $5)`, target, urlDst, doiDst, source, urlSrc, doiSrc, soloA, soloB)

	f.exec(`INSERT INTO lab_hypotheses (lab_id, owner_id, statement) VALUES ($1, $2, 'h')`, source, f.owner)
	f.exec(`INSERT INTO lab_matrices (lab_id, owner_id, title) VALUES ($1, $2, 'm')`, source, f.owner)
	f.exec(`INSERT INTO lab_questions (lab_id, question, gap) VALUES ($1, 'both?', 'target gap'), ($2, 'both?', 'source gap'), ($2, 'source?', '')`, target, source)
	f.exec(`INSERT INTO question_resolutions (owner_id, question_key, question, status, hidden_in) VALUES
		($1, 'both', 'both?', 'resolved', ARRAY[$2, $3, $4]::uuid[]), ($1, 'source', 'source?', 'dismissed', ARRAY[$3]::uuid[]),
		($1, 'other', 'other?', 'resolved', ARRAY[$4]::uuid[]), ($1, 'open', 'open?', 'open', '{}')`, f.owner, target, source, other)
	f.exec(`INSERT INTO fact_lab_state (lab_id, signature) VALUES ($1, 's1'), ($2, 's2')`, target, source)
	f.exec(`INSERT INTO topic_entries (lab_id, title, summary) VALUES ($1, 'Source Topic', 'kept')`, source)
	f.exec(`INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, 'https://t/both'), ($2, 'https://t/both'), ($2, 'https://t/source')`, target, source)

	concept := func(slug string) string {
		return f.id(`INSERT INTO knowledge_concepts (owner_id, slug, title) VALUES ($1, $2, $2) RETURNING id::text`, f.owner, slug)
	}
	both, only := concept("both"), concept("only-source")
	f.exec(`INSERT INTO knowledge_concept_topics (concept_id, topic_id) VALUES ($1, $2), ($1, $3), ($4, $3)`, both, target, source, only)

	thread := uuid.NewString()
	f.exec(`INSERT INTO research_threads (id, owner_id, topic_id) VALUES ($1, $2, $3)`, thread, f.owner, source)
	f.exec(`INSERT INTO research_thread_topics (thread_id, topic_id) VALUES ($1, $2), ($1, $3)`, thread, source, other)
	bridged := uuid.NewString()
	f.exec(`INSERT INTO research_threads (id, owner_id) VALUES ($1, $2)`, bridged, f.owner)
	f.exec(`INSERT INTO research_thread_topics (thread_id, topic_id) VALUES ($1, $2), ($1, $3)`, bridged, source, target)
	f.exec(`INSERT INTO agent_missions (owner_id, lab_id) VALUES ($1, $2)`, f.owner, source)
	f.exec(`INSERT INTO artifacts (lab_id, kind, title) VALUES ($1, 'report', 'r')`, source)
	f.exec(`INSERT INTO bookmarks (id, owner_id, kind, target_id) VALUES ($1, $2, 'topic', $3)`, uuid.NewString(), f.owner, source)

	briefing := func(lab, kind, title, dedupe string) {
		f.exec(`INSERT INTO agent_briefings (owner_id, lab_id, kind, title, body, action_prompt, dedupe_key)
			VALUES ($1, $2, $3, $4, 'about Source Topic', 'open Source Topic', $5)`, f.owner, lab, kind, title, dedupe)
	}
	briefing(source, "coverage_gap", "Source Topic gap", "coverage_gap:"+source)
	briefing(source, "conflict", "loses to the target's", "conflict:"+source)
	briefing(target, "conflict", "target's own", "conflict:"+target)
	briefing(source, "note", "no key one", "")
	briefing(source, "note", "no key two", "")
	briefing(source, "cross_topic_bridge", "between the two", "cross_topic_bridge:"+source+":"+target)
	briefing(source, "cross_topic_bridge", "to another", "cross_topic_bridge:"+source+":"+other)

	f.exec(`INSERT INTO theme_relations (parent_id, child_id, owner_id) VALUES ($1, $2, $4), ($2, $3, $4)`, target, source, other, f.owner)

	res, err := NewPostgresStore(f.pool).MergeThemes(ctx, f.owner, f.target, f.source)
	if err != nil {
		t.Fatalf("MergeThemes: %v", err)
	}

	if res.TargetID != f.target || res.MergedSourceID != f.source || res.TargetName != "Target Topic" ||
		res.MovedSources != 1 || res.MovedPages != 1 || res.MovedThreads != 1 || res.MovedConcepts != 1 ||
		!slices.Equal(res.Tags, []string{"alpha", "beta"}) {
		t.Errorf("result = %+v", res)
	}

	f.want("labs", []string{"Other Topic", "Target Topic"}, `SELECT name FROM labs ORDER BY name`)
	f.want("subtopics", []string{"Consensus", "Storage"}, `SELECT name FROM lab_subtopics WHERE lab_id = $1 ORDER BY position`, target)
	f.want("gatherings", []string{"done", "failed", "running"}, `SELECT status FROM gatherings WHERE lab_id = $1 ORDER BY status`, target)
	f.want("sources", []string{"https://only-source.dev/", "https://shared.dev/"}, `SELECT url FROM sources WHERE lab_id = $1 ORDER BY url`, target)
	f.want("pages of the shared source", []string{"https://shared.dev/", "https://shared.dev/extra"},
		`SELECT p.url FROM source_pages sp JOIN pages p ON p.id = sp.page_id WHERE sp.source_id = $1 ORDER BY p.url`, sharedSourceDst)
	f.want("runs", []string{ownSource, sharedSourceDst}, `SELECT source_id::text FROM runs ORDER BY id`)

	f.want("works", []string{"https://w/doi-a", "https://w/oa-a", "https://w/solo-a", "https://w/solo-b", "https://w/url"},
		`SELECT url FROM works WHERE lab_id = $1 ORDER BY url`, target)
	f.want("remapped work", []string{sharedSubDst + " " + sharedSourceDst + " " + focused},
		`SELECT subtopic_id || ' ' || source_id || ' ' || first_run FROM works WHERE id = $1`, soloA)
	f.want("work finds", []string{"reference  " + oaDst, "search same query ", "search source query "},
		`SELECT channel || ' ' || query || ' ' || coalesce(via_work::text, '') FROM work_finds ORDER BY channel, query`)

	links := []string{urlDst + doiDst, soloA + soloB, soloA + urlDst}
	slices.Sort(links)
	f.want("work links", links, `SELECT from_work::text || to_work::text FROM work_links WHERE lab_id = $1 ORDER BY (from_work::text || to_work::text) COLLATE "C"`, target)

	f.want("research runs", []string{"done", "failed", "running"}, `SELECT status FROM research_runs WHERE lab_id = $1 ORDER BY status`, target)
	f.want("superseded run", []string{"interrupted superseded by theme merge"}, `SELECT stopped || ' ' || error FROM research_runs WHERE id = $1`, runningSrc)
	f.want("focused run", []string{doiDst + " " + sharedSubDst}, `SELECT focus_work || ' ' || focus_subtopic FROM research_runs WHERE id = $1`, focused)

	f.want("questions", []string{"both? target gap", "source? "}, `SELECT question || ' ' || gap FROM lab_questions WHERE lab_id = $1 ORDER BY question`, target)
	hidden := []string{target, other}
	slices.Sort(hidden)
	f.want("labs whose gaps a resolution hid", []string{"both " + strings.Join(hidden, ","), "open ", "other " + other, "source " + target}, `
		SELECT question_key || ' ' || coalesce((SELECT string_agg(l::text, ',' ORDER BY l::text COLLATE "C") FROM unnest(hidden_in) l), '')
		FROM question_resolutions ORDER BY question_key`)
	f.want("relation watermark", []string{}, `SELECT signature FROM fact_lab_state`)
	f.want("topic entry", []string{"Target Topic kept"}, `SELECT title || ' ' || summary FROM topic_entries WHERE lab_id = $1`, target)
	f.want("topic pages", []string{"https://t/both", "https://t/source"}, `SELECT page_url FROM topic_pages WHERE lab_id = $1 ORDER BY page_url`, target)
	f.want("concepts", []string{"both", "only-source"},
		`SELECT c.slug FROM knowledge_concept_topics t JOIN knowledge_concepts c ON c.id = t.concept_id WHERE t.topic_id = $1 ORDER BY c.slug`, target)
	f.want("bookmark", []string{target}, `SELECT target_id FROM bookmarks`)

	for _, table := range []string{"lab_hypotheses", "lab_matrices", "agent_missions", "artifacts"} {
		f.want(table, []string{target}, `SELECT lab_id::text FROM `+table)
	}
	f.want("thread", []string{target}, `SELECT topic_id::text FROM research_threads WHERE topic_id IS NOT NULL`)
	f.want("scope of a thread on the source and another", []string{"Other Topic", "Target Topic"},
		`SELECT l.name FROM research_thread_topics tt JOIN labs l ON l.id = tt.topic_id WHERE tt.thread_id = $1 ORDER BY l.name`, thread)
	f.want("scope of a thread on both", []string{"Target Topic"},
		`SELECT l.name FROM research_thread_topics tt JOIN labs l ON l.id = tt.topic_id WHERE tt.thread_id = $1`, bridged)

	f.want("briefing keys", []string{"", "", "conflict:" + target, "coverage_gap:" + target, "cross_topic_bridge:" + target + ":" + other},
		`SELECT dedupe_key FROM agent_briefings WHERE lab_id = $1 ORDER BY dedupe_key COLLATE "C"`, target)
	f.want("surviving conflict", []string{"target's own"}, `SELECT title FROM agent_briefings WHERE kind = 'conflict'`)
	f.want("rewritten briefing", []string{"Target Topic gap|about Target Topic|open Target Topic"},
		`SELECT title || '|' || body || '|' || action_prompt FROM agent_briefings WHERE kind = 'coverage_gap'`)

	f.want("theme relations", []string{target + other}, `SELECT parent_id::text || child_id::text FROM theme_relations`)
}

func TestMergeThemesKeepsOneOfTwoBriefingsThatEndUpWithOneKey(t *testing.T) {
	f := newMergeFixture(t)

	for i, about := range []uuid.UUID{f.source, f.target} {
		f.exec(`INSERT INTO agent_briefings (id, owner_id, lab_id, kind, title, body, dedupe_key) VALUES ($1, $2, $3, 'conflict', 't', 'b', $4)`,
			testUUID(byte(i+1)).String(), f.owner, f.source.String(), "conflict:"+about.String())
	}

	if _, err := NewPostgresStore(f.pool).MergeThemes(context.Background(), f.owner, f.target, f.source); err != nil {
		t.Fatalf("MergeThemes: %v", err)
	}

	f.want("briefings", []string{"conflict:" + f.target.String()}, `SELECT dedupe_key FROM agent_briefings`)
}

func TestMergeThemesLeavesWhatCounterEvidenceQuotes(t *testing.T) {
	f := newMergeFixture(t)
	f.exec(`INSERT INTO agent_briefings (owner_id, lab_id, kind, title, body, action_prompt) VALUES
		($1, $2, 'counter_evidence', 'On “Source Topic is slow”', 'https://a.dev/Source Topic', 'Research whether "Source Topic is slow" holds in Source Topic. Start from: https://a.dev/Source Topic')`, f.owner, f.source.String())

	if _, err := NewPostgresStore(f.pool).MergeThemes(context.Background(), f.owner, f.target, f.source); err != nil {
		t.Fatalf("MergeThemes: %v", err)
	}

	f.want("briefing", []string{`On “Source Topic is slow”|https://a.dev/Source Topic|Research whether "Source Topic is slow" holds in Target Topic. Start from: https://a.dev/Source Topic`},
		`SELECT title || '|' || body || '|' || action_prompt FROM agent_briefings WHERE lab_id = $1`, f.target.String())
}

func TestMergeThemesOfAnotherOwnerChangesNothing(t *testing.T) {
	f := newMergeFixture(t)
	stranger := f.id(`INSERT INTO users (username, password_hash) VALUES ('other', 'x') RETURNING id::text`)

	if _, err := NewPostgresStore(f.pool).MergeThemes(context.Background(), stranger, f.target, f.source); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}

	f.want("labs", []string{"Other Topic", "Source Topic", "Target Topic"}, `SELECT name FROM labs ORDER BY name`)
}
