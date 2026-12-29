//go:build integration

package facts

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/copies"
	"web-crawler/internal/database/dbtest"
	"web-crawler/internal/labs"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

func TestTheLedgerFollowsAPageThroughItsVersions(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()

	exec := func(sql string, args ...any) {
		t.Helper()

		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	exec(`WITH u AS (INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id),
		l AS (INSERT INTO labs (owner_id, name) SELECT id, 'chiefs' FROM u RETURNING id),
		s AS (INSERT INTO sources (lab_id, kind, url, max_depth, max_links) SELECT id, 'research', 'https://a.dev/', 1, 1 FROM l RETURNING id),
		p AS (INSERT INTO pages (url, host, status) VALUES ('https://a.dev/', 'a.dev', 200), ('https://shared.dev/', 'shared.dev', 200) RETURNING id, url)
		INSERT INTO source_pages (source_id, page_id) SELECT s.id, p.id FROM s, p WHERE p.url = 'https://a.dev/'`)
	exec(`INSERT INTO page_reviews (url, content_hash, decision, model, tool_calls, seconds) VALUES
		('https://a.dev/', 'r1', 'index', 'm', 0, 1), ('https://shared.dev/', 'r1', 'index', 'm', 0, 1)`)

	due, err := store.Due(ctx, 10)
	if err != nil || len(due) != 1 || due[0].URL != "https://a.dev/" || due[0].ReviewHash != "r1" {
		t.Fatalf("due: %+v, %v; the shared base alone is not digested", due, err)
	}

	v1 := []ChunkText{{0, "Henn measures state capacity by distance. Chiefs compete with the state."}, {1, "Unchanged closing text of the page."}}
	if err := store.Version(ctx, "https://a.dev/", "r1", "i1", []int{0, 1}, v1); err != nil {
		t.Fatal(err)
	}

	if todo, _ := store.Undigested(ctx, "https://a.dev/", "i1", []int{0, 1}); !slices.Equal(todo, []int{0, 1}) {
		t.Errorf("undigested %v", todo)
	}

	save := func(index string, n int, text string, facts ...Fact) {
		t.Helper()

		if err := store.SaveChunk(ctx, "https://a.dev/", index, Digested{Ordinal: n, TextHash: TextHash(text), Facts: facts, Model: "small"}); err != nil {
			t.Fatal(err)
		}
	}

	save("i1", 0, v1[0].Text, Fact{Claim: "Henn measures state capacity by distance.", Quote: "Henn measures state capacity by distance."},
		Fact{Claim: "Chiefs compete with the state.", Quote: "Chiefs compete with the state."})
	save("i1", 0, v1[0].Text, Fact{Claim: "twice", Quote: "twice"})
	save("i1", 1, v1[1].Text)

	if due, _ := store.Due(ctx, 10); len(due) != 0 {
		t.Errorf("digested in full, still due: %+v", due)
	}

	if texts, err := store.DigestedTexts(ctx, []string{"https://a.dev/"}); err != nil || !texts[DigestedKey("https://a.dev/", TextHash(v1[0].Text))] || len(texts) != 2 {
		t.Errorf("digested texts %v, %v", texts, err)
	}

	// A new version: one sentence gone, one kept but moved to another chunk,
	// the closing chunk the same.
	exec(`UPDATE page_reviews SET content_hash = 'r2', reviewed_at = now() WHERE url = 'https://a.dev/'`)

	if due, _ := store.Due(ctx, 10); len(due) != 1 || due[0].ReviewHash != "r2" {
		t.Fatalf("a new version is due: %+v", due)
	}

	v2 := []ChunkText{{0, "A new opening."}, {1, "Since then, much changed. Chiefs compete with the state."}, {2, "Unchanged closing text of the page."}}
	if err := store.Version(ctx, "https://a.dev/", "r2", "i2", []int{0, 1, 2}, v2); err != nil {
		t.Fatal(err)
	}

	type row struct {
		claim, index string
		ordinal      int
		stale        bool
	}

	rows, _ := pool.Query(ctx, `SELECT claim, index_hash, ordinal, stale_at IS NOT NULL FROM facts ORDER BY claim`)
	var got []row
	for rows.Next() {
		var r row
		_ = rows.Scan(&r.claim, &r.index, &r.ordinal, &r.stale)
		got = append(got, r)
	}

	want := []row{{"Chiefs compete with the state.", "i2", 1, false}, {"Henn measures state capacity by distance.", "i1", 0, true}}
	if !slices.Equal(got, want) {
		t.Errorf("after the new version:\n got %+v\nwant %+v", got, want)
	}

	if todo, _ := store.Undigested(ctx, "https://a.dev/", "i2", []int{0, 1, 2}); !slices.Equal(todo, []int{0, 1}) {
		t.Errorf("the unchanged chunk carried over, the rest to do: %v", todo)
	}

	// Digesting the moved sentence again finds the fact carried over already.
	save("i2", 1, v2[1].Text, Fact{Claim: "Chiefs still compete.", Quote: "Chiefs compete with the state."})

	var live int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM facts WHERE stale_at IS NULL`).Scan(&live)
	if live != 1 {
		t.Errorf("%d live facts, want the carried one alone", live)
	}

	var owner, lab string
	_ = pool.QueryRow(ctx, `SELECT owner_id, id FROM labs`).Scan(&owner, &lab)

	ledger, err := store.Ledger(ctx, owner, lab)
	if err != nil || len(ledger.Facts) != 2 || ledger.Facts[0].Stale || !ledger.Facts[1].Stale || ledger.Pages != 1 || ledger.Digested != 0 || ledger.Chunks != 2 {
		t.Errorf("ledger %+v, %v", ledger, err)
	}

	if _, err := store.Ledger(ctx, lab, lab); !errors.Is(err, labs.ErrNotFound) {
		t.Errorf("someone else's lab: %v", err)
	}

	release, ok, err := store.Lead(ctx)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}

	if _, again, _ := store.Lead(ctx); again {
		t.Error("two digesters at once")
	}

	release()

	if r, ok, _ := store.Lead(ctx); !ok {
		t.Error("the lock was not given back")
	} else {
		r()
	}
}

func TestAgreementAndContestAreReadFromThePairsCompared(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()

	var owner, lab string
	if err := pool.QueryRow(ctx, `
		WITH u AS (INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id)
		INSERT INTO labs (owner_id, name) SELECT id, 'chiefs' FROM u RETURNING owner_id, id`).Scan(&owner, &lab); err != nil {
		t.Fatal(err)
	}

	for _, u := range []string{"https://a.dev/", "https://b.dev/", "https://c.dev/"} {
		if _, err := pool.Exec(ctx, `
			WITH s AS (INSERT INTO sources (lab_id, kind, url, max_depth, max_links) VALUES ($1, 'research', $2, 1, 1) RETURNING id),
			p AS (INSERT INTO pages (url, host, status) VALUES ($2, 'h', 200) RETURNING id)
			INSERT INTO source_pages (source_id, page_id) SELECT s.id, p.id FROM s, p`, lab, u); err != nil {
			t.Fatal(err)
		}

		_ = store.SaveChunk(ctx, u, "i1", Digested{Ordinal: 0, TextHash: "t", Model: "m", Facts: []Fact{{Claim: "Chiefs compete on " + u, Quote: "q " + u}}})
	}

	claims, err := store.Unembedded(ctx, "e", 10)
	if err != nil || len(claims) != 3 {
		t.Fatalf("unembedded %+v, %v", claims, err)
	}

	for i := range claims {
		claims[i].Vector = []float32{1, float32(i), 0}
	}

	if err := store.SaveEmbeddings(ctx, "e", claims); err != nil {
		t.Fatal(err)
	}

	if more, _ := store.Unembedded(ctx, "e", 10); len(more) != 0 {
		t.Errorf("still unembedded: %+v", more)
	}

	if again, _ := store.Unembedded(ctx, "a new embedder", 10); len(again) != 3 {
		t.Errorf("a new embedder embeds again: %d", len(again))
	}

	labs, err := store.LabsToRelate(ctx, "e", "e+x")
	if err != nil || len(labs) != 1 || labs[lab] == "" {
		t.Fatalf("labs to relate %v, %v", labs, err)
	}

	got, err := store.LabClaims(ctx, lab, "e")
	if err != nil || len(got) != 3 || len(got[0].Vector) != 3 || got[0].Added.IsZero() {
		t.Fatalf("lab claims %+v, %v", got, err)
	}

	a, b, c := got[0].ID, got[1].ID, got[2].ID
	_ = store.SaveLink(ctx, b, a, Same, 0.9, "m")
	_ = store.SaveLink(ctx, a, b, Different, 0.9, "m")
	_ = store.SaveLink(ctx, a, c, Contradict, 0.8, "m")

	if compared, _ := store.Compared(ctx, []string{a, b, c}); len(compared) != 2 || !compared[key(a, b)] {
		t.Errorf("compared %v: the first verdict on a pair stands", compared)
	}

	if upto, added, model, err := store.LabState(ctx, lab); err != nil || upto != "" || !added.IsZero() || model != "" {
		t.Errorf("before any relating: %q %v %q %v", upto, added, model, err)
	}

	if err := store.SetLabState(ctx, lab, "e", labs[lab], c, got[2].Added, "e+x"); err != nil {
		t.Fatal(err)
	}

	if upto, added, state, _ := store.LabState(ctx, lab); upto != c || !added.Equal(got[2].Added) || state != "e+x" {
		t.Errorf("state %q %v %q", upto, added, state)
	}

	if again, _ := store.LabsToRelate(ctx, "e", "e+x"); len(again) != 0 {
		t.Errorf("related already, due again: %v", again)
	}

	// Pairs picked another way, the same facts are related again.
	if due, _ := store.LabsToRelate(ctx, "e", "e+y"); len(due) != 1 || due[lab] != labs[lab] {
		t.Errorf("another way of picking pairs did not make the lab due: %v", due)
	}

	// Embedded anew, by another embedder or another way, the same facts are
	// related again: their signature alone would not say so.
	if err := store.SaveEmbeddings(ctx, "e/plain", claims); err != nil {
		t.Fatal(err)
	}

	if due, _ := store.LabsToRelate(ctx, "e/plain", "e/plain+x"); len(due) != 1 || due[lab] != labs[lab] {
		t.Errorf("a new embedding key did not make the lab due: %v", due)
	}

	_ = store.SaveEmbeddings(ctx, "e", claims)

	ledger, err := store.Ledger(ctx, owner, lab)
	if err != nil {
		t.Fatal(err)
	}

	byID := map[string]LabFact{}
	for _, f := range ledger.Facts {
		byID[f.ID] = f
	}

	if byID[a].Agree != 2 || byID[b].Agree != 2 || byID[a].Group != byID[b].Group || byID[c].Agree != 1 ||
		!slices.Equal(byID[a].Contested, []string{c}) || !slices.Equal(byID[b].Contested, []string{c}) ||
		len(byID[c].Contested) != 2 || !slices.Contains(byID[c].Contested, a) || !slices.Contains(byID[c].Contested, b) ||
		ledger.Agreed != 1 || ledger.Contested != 3 {
		t.Errorf("ledger %+v", ledger)
	}

	read, err := store.PageFacts(ctx, "", []string{"https://a.dev/"}, []string{"https://a.dev/", "https://b.dev/", "https://c.dev/"})
	if err != nil || len(read) != 1 || read[0].Agree != 2 || !slices.Equal(read[0].Same, []string{b}) || !slices.Equal(read[0].Contested, []string{c}) {
		t.Errorf("read for an answer: %+v, %v", read, err)
	}

	// Counted among the pages asked about alone.
	if read, _ := store.PageFacts(ctx, "", []string{"https://a.dev/"}, []string{"https://a.dev/"}); len(read) != 1 || read[0].Agree != 1 || len(read[0].Contested) != 0 {
		t.Errorf("among a.dev alone: %+v", read)
	}

	// b.dev turns out to be a copy of a.dev: their agreement is one text's.
	sketch := copies.SketchOf(copies.SetOf("the same text on two sites, word for word, long enough to sketch it well and a little more besides that"))
	for _, u := range []string{"https://a.dev/", "https://b.dev/"} {
		if _, err := pool.Exec(ctx, `INSERT INTO page_reviews (url, content_hash, decision, model, tool_calls, seconds, sketch)
			VALUES ($1, 'r', 'index', 'm', 0, 1, $2)`, u, sketch.Bytes()); err != nil {
			t.Fatal(err)
		}
	}

	if l, _ := store.Ledger(ctx, owner, lab); l.Agreed != 0 {
		t.Errorf("a page and its copy counted as agreeing: %+v", l)
	}

	if read, _ := store.PageFacts(ctx, "", []string{"https://a.dev/"}, []string{"https://a.dev/", "https://b.dev/"}); len(read) != 1 || read[0].Agree != 1 {
		t.Errorf("copies agree in an answer: %+v", read)
	}

	_, _ = pool.Exec(ctx, `DELETE FROM page_reviews`)

	// A fact going stale leaves its group and stops contesting.
	_, _ = pool.Exec(ctx, `UPDATE facts SET stale_at = now() WHERE id = $1`, b)

	if l, _ := store.Ledger(ctx, owner, lab); l.Agreed != 0 {
		t.Errorf("a stale fact still agrees: %+v", l)
	}
}

func TestAPageThatCannotBeDigestedWaitsAtTheBack(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		WITH u AS (INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id),
		l AS (INSERT INTO labs (owner_id, name) SELECT id, 'chiefs' FROM u RETURNING id),
		s AS (INSERT INTO sources (lab_id, kind, url, max_depth, max_links) SELECT id, 'research', 'https://a.dev/', 1, 1 FROM l RETURNING id),
		p AS (INSERT INTO pages (url, host, status) VALUES ('https://old.dev/', 'old.dev', 200), ('https://new.dev/', 'new.dev', 200) RETURNING id)
		INSERT INTO source_pages (source_id, page_id) SELECT s.id, p.id FROM s, p`); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO page_reviews (url, content_hash, decision, model, tool_calls, seconds, reviewed_at) VALUES
		('https://old.dev/', 'r1', 'index', 'm', 0, 1, now() - interval '1 day'), ('https://new.dev/', 'r1', 'index', 'm', 0, 1, now())`); err != nil {
		t.Fatal(err)
	}

	if err := store.Skip(ctx, "https://old.dev/", "r1", "no chunks in the index"); err != nil {
		t.Fatal(err)
	}

	due, _ := store.Due(ctx, 10)
	if len(due) != 1 || due[0].URL != "https://new.dev/" {
		t.Errorf("due %+v: the skipped page waits out its hold", due)
	}

	// Its hold over, it comes after the pages never skipped.
	_, _ = pool.Exec(ctx, `UPDATE fact_skips SET skipped_at = now() - interval '2 hours'`)
	if due, _ := store.Due(ctx, 10); len(due) != 2 || due[0].URL != "https://new.dev/" {
		t.Errorf("due %+v", due)
	}

	// A new review ends the hold at once.
	_, _ = pool.Exec(ctx, `UPDATE fact_skips SET skipped_at = now()`)
	_, _ = pool.Exec(ctx, `UPDATE page_reviews SET content_hash = 'r2' WHERE url = 'https://old.dev/'`)
	if due, _ := store.Due(ctx, 10); len(due) != 2 {
		t.Errorf("reviewed anew, still held: %+v", due)
	}

	// Digesting it clears the skip.
	if err := store.Version(ctx, "https://old.dev/", "r2", "i1", []int{0}, []ChunkText{{0, "text"}}); err != nil {
		t.Fatal(err)
	}

	var owner, lab string
	_ = pool.QueryRow(ctx, `SELECT owner_id, id FROM labs`).Scan(&owner, &lab)
	_ = store.Skip(ctx, "https://new.dev/", "r1", "no chunks in the index")

	if l, err := store.Ledger(ctx, owner, lab); err != nil || l.Waiting != 1 {
		t.Errorf("ledger %+v, %v: a held-back page is counted as waiting", l, err)
	}

	_, _ = pool.Exec(ctx, `DELETE FROM fact_skips WHERE url = 'https://new.dev/'`)

	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM fact_skips`).Scan(&n)
	if n != 0 {
		t.Errorf("%d skips left after the page was digested", n)
	}
}

func TestAReprintAgreesWithNothingItPrints(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()

	var owner, lab string
	if err := pool.QueryRow(ctx, `
		WITH u AS (INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id)
		INSERT INTO labs (owner_id, name) SELECT id, 'theory' FROM u RETURNING owner_id, id`).Scan(&owner, &lab); err != nil {
		t.Fatal(err)
	}

	shared := []string{
		"Постколониальные подходы проникли в теорию международных отношений позже, чем в другие дисциплины.",
		"Исследование постсоветской Центральной Азии основывается на старых образцах знания и чужих понятиях.",
		"Интеллектуальный поиск развивался как отдельно, так и противостоя друг другу в разных школах.",
	}
	quotes := map[string][]string{
		// The journal's PDF, and the same article in another journal's issue.
		"https://journal.dev/": append(slices.Clone(shared), "Морозов рассматривает Россию как субальтернативную империю, зависимую от Запада."),
		"https://issue.dev/":   append(slices.Clone(shared), "В. Морозов называет Россию «субальтернативной империей» в своей книге о ней."),
		"https://other.dev/":   {"Россия у Морозова - империя, которая сама зависит от западного знания и его норм."},
	}

	for u, qs := range quotes {
		if _, err := pool.Exec(ctx, `
			WITH s AS (INSERT INTO sources (lab_id, kind, url, max_depth, max_links) VALUES ($1, 'research', $2, 1, 1) RETURNING id),
			p AS (INSERT INTO pages (url, host, status) VALUES ($2, 'h', 200) RETURNING id)
			INSERT INTO source_pages (source_id, page_id) SELECT s.id, p.id FROM s, p`, lab, u); err != nil {
			t.Fatal(err)
		}

		var fs []Fact
		for _, q := range qs {
			fs = append(fs, Fact{Claim: q, Quote: q})
		}

		if err := store.SaveChunk(ctx, u, "i1", Digested{Ordinal: 0, TextHash: "t", Model: "m", Facts: fs}); err != nil {
			t.Fatal(err)
		}
	}

	id := func(url, quote string) string {
		var out string
		if err := pool.QueryRow(ctx, `SELECT id FROM facts WHERE url = $1 AND quote = $2`, url, quote).Scan(&out); err != nil {
			t.Fatal(err)
		}

		return out
	}

	for _, q := range shared {
		_ = store.SaveLink(ctx, id("https://journal.dev/", q), id("https://issue.dev/", q), Same, 0.99, "m")
	}

	morozov := id("https://journal.dev/", quotes["https://journal.dev/"][3])
	_ = store.SaveLink(ctx, morozov, id("https://issue.dev/", quotes["https://issue.dev/"][3]), Same, 0.9, "m")
	_ = store.SaveLink(ctx, morozov, id("https://other.dev/", quotes["https://other.dev/"][0]), Same, 0.8, "m")

	ledger, err := store.Ledger(ctx, owner, lab)
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range ledger.Facts {
		want := 1
		if strings.Contains(f.Quote, "Морозов") {
			want = 2
		}

		if f.Agree != want {
			t.Errorf("%s %q agreed by %d, want %d", f.URL, f.Quote, f.Agree, want)
		}
	}

	if ledger.Agreed != 1 {
		t.Errorf("%d groups agreed by 2+, want the one other.dev joins", ledger.Agreed)
	}

	all := []string{"https://journal.dev/", "https://issue.dev/", "https://other.dev/"}

	read, err := store.PageFacts(ctx, "", []string{"https://journal.dev/"}, all)
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range read {
		if want := map[bool]int{true: 2, false: 1}[f.ID == morozov]; f.Agree != want {
			t.Errorf("read for an answer: %q agreed by %d, want %d", f.Quote, f.Agree, want)
		}
	}

	// One page quoting one sentence of the other, which cites it three ways,
	// shares one sentence, not three.
	_, _ = pool.Exec(ctx, `DELETE FROM fact_links`)
	once := id("https://other.dev/", quotes["https://other.dev/"][0])
	for i, q := range []string{shared[0], "Ещё одна фраза перед ней, длинная и с собственным смыслом. " + shared[0], shared[0] + " И фраза после неё, тоже длинная и своя."} {
		_ = store.SaveChunk(ctx, "https://journal.dev/", "i2", Digested{Ordinal: i, TextHash: "t2", Model: "m", Facts: []Fact{{Claim: q, Quote: q}}})
		_ = store.SaveLink(ctx, id("https://journal.dev/", q), once, Different, 0.7, "m")
	}

	_, _ = pool.Exec(ctx, `UPDATE facts SET quote = $2 WHERE id = $1`, once, shared[0])

	if r, err := store.reprints(ctx, "", all); err != nil || len(r) != 0 {
		t.Errorf("one sentence quoted counted as a reprint: %v, %v", r, err)
	}

	_, _ = pool.Exec(ctx, `UPDATE facts SET quote = $2 WHERE id = $1`, once, quotes["https://other.dev/"][0])

	_, _ = pool.Exec(ctx, `DELETE FROM fact_links`)
	for _, q := range shared {
		_ = store.SaveLink(ctx, id("https://journal.dev/", q), id("https://issue.dev/", q), Same, 0.99, "m")
	}

	_ = store.SaveLink(ctx, morozov, id("https://issue.dev/", quotes["https://issue.dev/"][3]), Same, 0.9, "m")
	_ = store.SaveLink(ctx, morozov, id("https://other.dev/", quotes["https://other.dev/"][0]), Same, 0.8, "m")

	// Two sentences in common are a quotation, not yet a reprint.
	_, _ = pool.Exec(ctx, `DELETE FROM fact_links WHERE a = $1 OR b = $1`, id("https://journal.dev/", shared[0]))

	read, _ = store.PageFacts(ctx, "", []string{"https://journal.dev/"}, all)
	if i := slices.IndexFunc(read, func(f LabFact) bool { return f.ID == morozov }); i < 0 || read[i].Agree != 3 {
		t.Errorf("read %+v", read)
	}
}

func TestALabsFactsAreFoundByMeaning(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()

	var owner, lab string
	if err := pool.QueryRow(ctx, `
		WITH u AS (INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id)
		INSERT INTO labs (owner_id, name) SELECT id, 'chiefs' FROM u RETURNING owner_id, id`).Scan(&owner, &lab); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `
		WITH s AS (INSERT INTO sources (lab_id, kind, url, max_depth, max_links) VALUES ($1, 'research', 'https://a.dev/', 1, 1) RETURNING id),
		p AS (INSERT INTO pages (url, host, status, published_at) VALUES ('https://a.dev/', 'a.dev', 200, '2021-06-01') RETURNING id)
		INSERT INTO source_pages (source_id, page_id) SELECT s.id, p.id FROM s, p`, lab); err != nil {
		t.Fatal(err)
	}

	_ = store.SaveChunk(ctx, "https://a.dev/", "i1", Digested{Ordinal: 0, TextHash: "t", Model: "m", Facts: []Fact{
		{Claim: "banana prices rose.", Quote: "Bananas cost more."},
		{Claim: "chiefs compete with the state.", Quote: "Chiefs and the state compete."},
	}})

	embedder := &wordEmbedder{}
	relater := NewRelater(zap.NewNop().Sugar(), store, embedder, nil, nil, RelateConfig{EmbedBatch: 10})
	if err := relater.Embed(ctx); err != nil {
		t.Fatal(err)
	}

	service := NewLedgerService(store).FindsBy(embedder)

	found, err := service.Find(ctx, owner, lab, FactQuery{Text: "chiefs of the state", Limit: 1})
	if err != nil || !found.ByMeaning || found.Matched != 2 || len(found.Groups) != 1 || found.Groups[0].Facts[0].Quote != "Chiefs and the state compete." ||
		found.Groups[0].Facts[0].Published == nil || len(found.Facts) != 0 {
		t.Errorf("found %+v, %v", found, err)
	}

	if found, _ := NewLedgerService(store).Find(ctx, owner, lab, FactQuery{Text: "bananas cost"}); found.ByMeaning || len(found.Groups) != 1 || found.Groups[0].Facts[0].Claim != "banana prices rose." {
		t.Errorf("by words: %+v", found)
	}

	// Digested since the last embedding: found by its words, not lost.
	_ = store.SaveChunk(ctx, "https://a.dev/", "i1", Digested{Ordinal: 1, TextHash: "t1", Model: "m", Facts: []Fact{{Claim: "Bridges opened in 2016.", Quote: "The bridges opened in 2016."}}})

	if found, err := service.Find(ctx, owner, lab, FactQuery{Text: "when were the bridges opened"}); err != nil || !found.ByMeaning || found.ByWords != 1 ||
		len(found.Groups) != 1 || found.Groups[0].Facts[0].Claim != "Bridges opened in 2016." {
		t.Errorf("not embedded yet: %+v, %v", found, err)
	}

	if _, err := service.Find(ctx, "01890000-0000-7000-8000-000000000000", lab, FactQuery{}); !errors.Is(err, labs.ErrNotFound) {
		t.Errorf("another's lab: %v", err)
	}
}

func TestALabsChangesAreCountedFromWhenItWasLastLookedAt(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewPostgresStore(pool)
	service := NewLedgerService(store)
	ctx := context.Background()

	var owner, lab string
	if err := pool.QueryRow(ctx, `
		WITH u AS (INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id)
		INSERT INTO labs (owner_id, name) SELECT id, 'chiefs' FROM u RETURNING owner_id, id`).Scan(&owner, &lab); err != nil {
		t.Fatal(err)
	}

	for _, u := range []string{"https://a.dev/", "https://b.dev/"} {
		if _, err := pool.Exec(ctx, `
			WITH s AS (INSERT INTO sources (lab_id, kind, url, max_depth, max_links) VALUES ($1, 'research', $2, 1, 1) RETURNING id),
			p AS (INSERT INTO pages (url, host, status) VALUES ($2, 'h', 200) RETURNING id)
			INSERT INTO source_pages (source_id, page_id) SELECT s.id, p.id FROM s, p`, lab, u); err != nil {
			t.Fatal(err)
		}

		_, _ = pool.Exec(ctx, `INSERT INTO page_reviews (url, content_hash, decision, model, tool_calls, seconds) VALUES ($1, 'r', 'index', 'm', 0, 1)`, u)
		_ = store.SaveChunk(ctx, u, "i1", Digested{Ordinal: 0, TextHash: "t", Model: "m", Facts: []Fact{{Claim: "Built in " + u, Quote: "q " + u}, {Claim: "Gone " + u, Quote: "g " + u}}})
	}

	var a, b, gone string
	_ = pool.QueryRow(ctx, `SELECT (SELECT id FROM facts WHERE quote = 'q https://a.dev/'), (SELECT id FROM facts WHERE quote = 'q https://b.dev/'), (SELECT id FROM facts WHERE quote = 'g https://a.dev/')`).Scan(&a, &b, &gone)
	_ = store.SaveLink(ctx, a, b, Contradict, 0.9, "m")
	_, _ = pool.Exec(ctx, `UPDATE facts SET stale_at = now() WHERE id = $1`, gone)

	c, err := service.Changes(ctx, owner, lab, time.Now().Add(-time.Hour))
	if err != nil || c.Pages != 2 || c.Facts != 3 || c.Gone != 1 || c.Contested != 1 {
		t.Errorf("changes %+v, %v", c, err)
	}

	if c, _ := service.Changes(ctx, owner, lab, time.Now().Add(time.Minute)); c.Pages+c.Facts+c.Gone+c.Contested != 0 {
		t.Errorf("nothing changed since: %+v", c)
	}

	// A page the shared base had read long ago joins the lab: new to it.
	_, _ = pool.Exec(ctx, `UPDATE page_reviews SET reviewed_at = now() - interval '30 days'`)
	_, _ = pool.Exec(ctx, `UPDATE facts SET created_at = now() - interval '30 days'`)
	_, _ = pool.Exec(ctx, `UPDATE source_pages SET added_at = now() - interval '30 days' WHERE page_id = (SELECT id FROM pages WHERE url = 'https://a.dev/')`)

	if c, _ := service.Changes(ctx, owner, lab, time.Now().Add(-time.Hour)); c.Pages != 1 || c.Facts != 2 {
		t.Errorf("a page that joined the lab: %+v", c)
	}

	if _, err := service.Changes(ctx, "01890000-0000-7000-8000-000000000000", lab, time.Now()); !errors.Is(err, labs.ErrNotFound) {
		t.Errorf("another's lab: %v", err)
	}
}

func TestAPageJoiningALabAfterItWasRelatedHasItsFactsComparedThere(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()

	var owner string
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id`).Scan(&owner); err != nil {
		t.Fatal(err)
	}

	newLab := func(name string) string {
		t.Helper()

		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO labs (owner_id, name) VALUES ($1, $2) RETURNING id`, owner, name).Scan(&id); err != nil {
			t.Fatal(err)
		}

		return id
	}

	join := func(lab, url, added string) {
		t.Helper()

		if _, err := pool.Exec(ctx, `
			WITH s AS (INSERT INTO sources (lab_id, kind, url, max_depth, max_links) VALUES ($1, 'research', $2, 1, 1) RETURNING id),
			p AS (INSERT INTO pages (url, host, status) VALUES ($2, 'h', 200) ON CONFLICT (url) DO UPDATE SET host = EXCLUDED.host RETURNING id)
			INSERT INTO source_pages (source_id, page_id, added_at) SELECT s.id, p.id, now() + $3::interval FROM s, p`, lab, url, added); err != nil {
			t.Fatal(err)
		}
	}

	// The page is digested for the first lab, so its fact is older than any
	// of the second lab's.
	first, second := newLab("first"), newLab("second")
	join(first, "https://p.dev/", "-1 hour")
	_ = store.SaveChunk(ctx, "https://p.dev/", "i1", Digested{Ordinal: 0, TextHash: "t", Model: "m", Facts: []Fact{{Claim: "chiefs compete with the state", Quote: "q p"}}})
	join(second, "https://q.dev/", "-1 hour")
	_ = store.SaveChunk(ctx, "https://q.dev/", "i1", Digested{Ordinal: 0, TextHash: "t", Model: "m", Facts: []Fact{{Claim: "chiefs never compete with the state", Quote: "q q"}}})

	model := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), store, &wordEmbedder{}, model, noSketches{}, RelateConfig{Shortlist: 0.7})

	if err := r.Embed(ctx); err != nil {
		t.Fatal(err)
	}

	if err := r.Relate(ctx); err != nil || len(model.asked) != 0 {
		t.Fatalf("one fact a lab, still asked: %v, %v", model.asked, err)
	}

	join(second, "https://p.dev/", "0")

	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	var relation string
	_ = pool.QueryRow(ctx, `SELECT relation FROM fact_links`).Scan(&relation)

	if relation != Contradict || len(model.asked) != 2 {
		t.Errorf("link %q, asked %d: the page that joined was not compared with the lab's facts", relation, len(model.asked))
	}

	if due, _ := store.LabsToRelate(ctx, embedKey(&wordEmbedder{}), r.stateKey()); len(due) != 0 {
		t.Errorf("related, still due: %v", due)
	}
}

func TestAPageAssignedToATopicIsDigestedOnceFetched(t *testing.T) {
	pool := dbtest.NewPool(t)
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		WITH u AS (INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id),
		l AS (INSERT INTO labs (owner_id, name) SELECT id, 'chiefs' FROM u RETURNING id)
		INSERT INTO topic_pages (lab_id, page_url) SELECT l.id, url FROM l,
			unnest(ARRAY['https://assigned.dev/', 'https://gone.dev/', 'https://unfetched.dev/', 'https://unreviewed.dev/', 'https://unknown.dev/']) url`); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO pages (url, host, status) VALUES
		('https://assigned.dev/', 'assigned.dev', 200), ('https://gone.dev/', 'gone.dev', 404), ('https://unfetched.dev/', 'unfetched.dev', NULL),
		('https://unreviewed.dev/', 'unreviewed.dev', 200), ('https://shared.dev/', 'shared.dev', 200)`); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO page_reviews (url, content_hash, decision, model, tool_calls, seconds)
		SELECT 'https://' || h || '.dev/', 'r1', 'index', 'm', 0, 1 FROM unnest(ARRAY['assigned', 'gone', 'unfetched', 'unknown', 'shared']) h`); err != nil {
		t.Fatal(err)
	}

	due, err := NewPostgresStore(pool).Due(ctx, 10)
	if err != nil || len(due) != 1 || due[0].URL != "https://assigned.dev/" {
		t.Errorf("due %+v, %v: the assigned page alone is fetched, reviewed and in a topic", due, err)
	}
}

// ground is a database with labs to put pages and facts in.
type ground struct {
	t     *testing.T
	pool  *pgxpool.Pool
	store *PostgresStore
}

func newGround(t *testing.T) ground {
	pool := dbtest.NewPool(t)
	return ground{t, pool, NewPostgresStore(pool)}
}

func (g ground) id(sql string, args ...any) string {
	g.t.Helper()

	var id string
	if err := g.pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		g.t.Fatalf("%s: %v", sql, err)
	}

	return id
}

func (g ground) exec(sql string, args ...any) {
	g.t.Helper()

	if _, err := g.pool.Exec(context.Background(), sql, args...); err != nil {
		g.t.Fatalf("%s: %v", sql, err)
	}
}

func (g ground) user(name string) string {
	return g.id(`INSERT INTO users (username, password_hash) VALUES ($1, 'x') RETURNING id::text`, name)
}

func (g ground) lab(owner, name string) string {
	return g.id(`INSERT INTO labs (owner_id, name) VALUES ($1, $2) RETURNING id::text`, owner, name)
}

// assign puts a page in a lab with no source of the lab's bringing it in.
func (g ground) assign(lab, url string) {
	g.exec(`INSERT INTO pages (url, host, status) VALUES ($1, 'h', 200) ON CONFLICT (url) DO NOTHING`, url)
	g.exec(`INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, $2)`, lab, url)
}

func (g ground) source(lab, url string) {
	g.exec(`WITH s AS (INSERT INTO sources (lab_id, kind, url, max_depth, max_links) VALUES ($1, 'research', $2, 1, 1) RETURNING id),
		p AS (INSERT INTO pages (url, host, status) VALUES ($2, 'h', 200) ON CONFLICT (url) DO UPDATE SET host = EXCLUDED.host RETURNING id)
		INSERT INTO source_pages (source_id, page_id) SELECT s.id, p.id FROM s, p`, lab, url)
}

func (g ground) fact(url, claim string) {
	g.t.Helper()

	if err := g.store.SaveChunk(context.Background(), url, "i1", Digested{TextHash: "t", Model: "m", Facts: []Fact{{Claim: claim, Quote: claim}}}); err != nil {
		g.t.Fatal(err)
	}
}

func TestAnAgentsClaimDoesNotKeepTheDigesterFromSavingItsOwn(t *testing.T) {
	g := newGround(t)
	owner, other := g.user("lein"), g.user("other")
	lab := g.lab(owner, "Raft")
	g.source(lab, "https://a.dev/")

	const quote = "Raft elects a leader."
	g.exec(`INSERT INTO facts (url, index_hash, ordinal, claim, quote, model, submitted_by) VALUES ('https://a.dev/', 'i1', 0, 'an agent said', $1, 'agent', $2)`, quote, other)
	g.fact("https://a.dev/", quote)

	count := `SELECT count(*)::text FROM facts WHERE url = 'https://a.dev/' AND submitted_by IS NULL`
	if n := g.id(count); n != "1" {
		t.Fatalf("%s facts of the digester's own, want 1", n)
	}

	// Its own fact on the quote is still not added twice.
	if err := g.store.SaveChunk(context.Background(), "https://a.dev/", "i1", Digested{Ordinal: 1, TextHash: "t1", Model: "m", Facts: []Fact{{Claim: "again", Quote: quote}}}); err != nil {
		t.Fatal(err)
	}
	if n := g.id(count); n != "1" {
		t.Errorf("%s facts of the digester's own on one quote", n)
	}

	// Another user's claim is no fact of this lab's to relate.
	r := NewRelater(zap.NewNop().Sugar(), g.store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{})
	if err := r.Embed(context.Background()); err != nil {
		t.Fatal(err)
	}
	claims, err := g.store.LabClaims(context.Background(), lab, embedKey(&wordEmbedder{}))
	if err != nil || len(claims) != 1 || claims[0].Text != quote {
		t.Errorf("claims of the lab %+v, %v", claims, err)
	}

	g.exec(`UPDATE facts SET submitted_by = $1 WHERE submitted_by IS NOT NULL`, owner)
	if claims, _ := g.store.LabClaims(context.Background(), lab, embedKey(&wordEmbedder{})); len(claims) != 2 {
		t.Errorf("%d claims, want the owner's own submission too", len(claims))
	}
}

func TestFactsOfAssignedPagesAreRelatedInTheirLab(t *testing.T) {
	g := newGround(t)
	ctx := context.Background()
	lab := g.lab(g.user("lein"), "chiefs")
	g.source(lab, "https://a.dev/")
	g.assign(lab, "https://b.dev/")
	// Held both ways, a page is one page.
	g.assign(lab, "https://a.dev/")
	g.fact("https://a.dev/", "chiefs compete with the state")
	g.fact("https://b.dev/", "chiefs never compete with the state")

	r := NewRelater(zap.NewNop().Sugar(), g.store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{Shortlist: 0.7})
	if err := r.Embed(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	if rel := g.id(`SELECT string_agg(relation, ',') FROM fact_links`); rel != Contradict {
		t.Errorf("links %q", rel)
	}
	if claims, _ := g.store.LabClaims(ctx, lab, embedKey(&wordEmbedder{})); len(claims) != 2 || claims[0].Added.IsZero() || claims[1].Added.IsZero() {
		t.Errorf("claims %+v", claims)
	}
}

func TestALabMergedIntoSinceIsNotRecordedAsRelated(t *testing.T) {
	g := newGround(t)
	ctx := context.Background()
	lab, model := g.lab(g.user("lein"), "chiefs"), embedKey(&wordEmbedder{})
	r := NewRelater(zap.NewNop().Sugar(), g.store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{})

	add := func(url string) string {
		t.Helper()
		g.assign(lab, url)
		g.fact(url, "chiefs compete with the state")
		if err := r.Embed(ctx); err != nil {
			t.Fatal(err)
		}
		due, err := g.store.LabsToRelate(ctx, model, "s")
		if err != nil {
			t.Fatal(err)
		}
		return due[lab]
	}
	state := func(signature string) string {
		t.Helper()
		if err := g.store.SetLabState(ctx, lab, model, signature, "upto", time.Now(), "s"); err != nil {
			t.Fatal(err)
		}
		_, _, state, err := g.store.LabState(ctx, lab)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	before := add("https://a.dev/")
	after := add("https://b.dev/")
	if got := state(before); got != "" {
		t.Errorf("recorded as related by %q, with facts nobody compared", got)
	}
	if got := state(after); got != "s" {
		t.Errorf("not recorded as related: %q", got)
	}
}

// The state a relater saves while a merge is under way must not outlive it.
func TestAStateSavedDuringAMergeWaitsForIt(t *testing.T) {
	g := newGround(t)
	ctx := context.Background()
	lab, model := g.lab(g.user("lein"), "chiefs"), embedKey(&wordEmbedder{})
	g.assign(lab, "https://a.dev/")
	g.fact("https://a.dev/", "chiefs compete with the state")
	g.fact("https://b.dev/", "chiefs rival the state")
	g.exec(`INSERT INTO pages (url, host, status) VALUES ('https://b.dev/', 'h', 200)`)
	if err := NewRelater(zap.NewNop().Sugar(), g.store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{}).Embed(ctx); err != nil {
		t.Fatal(err)
	}
	due, err := g.store.LabsToRelate(ctx, model, "s")
	if err != nil {
		t.Fatal(err)
	}

	merge, err := g.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = merge.Rollback(ctx) }()
	for _, sql := range []string{`SELECT 1 FROM labs WHERE id = $1 FOR UPDATE`, `DELETE FROM fact_lab_state WHERE lab_id = $1`,
		`INSERT INTO topic_pages (lab_id, page_url) VALUES ($1, 'https://b.dev/')`} {
		if _, err := merge.Exec(ctx, sql, lab); err != nil {
			t.Fatal(err)
		}
	}

	saved := make(chan error, 1)
	go func() { saved <- g.store.SetLabState(ctx, lab, model, due[lab], "upto", time.Now(), "s") }()
	for waiting := ""; waiting != "t"; time.Sleep(5 * time.Millisecond) {
		waiting = g.id(`SELECT left(EXISTS (SELECT 1 FROM pg_locks l JOIN pg_stat_activity a USING (pid) WHERE NOT l.granted AND a.datname = current_database())::text, 1)`)
	}
	if err := merge.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-saved; err != nil {
		t.Fatal(err)
	}

	if _, _, state, err := g.store.LabState(ctx, lab); err != nil || state != "" {
		t.Errorf("recorded as related by %q though the merge brought facts in, %v", state, err)
	}
}

func TestAPageThatWillNeverBeDigestedIsNotWaitedFor(t *testing.T) {
	g := newGround(t)
	owner := g.user("lein")
	lab := g.lab(owner, "chiefs")
	g.source(lab, "https://sourced.dev/")
	g.assign(lab, "https://fetched.dev/")
	g.assign(lab, "https://gone.dev/")
	g.exec(`UPDATE pages SET status = 404 WHERE url <> 'https://fetched.dev/'`)
	g.exec(`INSERT INTO page_reviews (url, content_hash, decision, model, tool_calls, seconds) SELECT url, 'r', 'index', 'm', 0, 1 FROM pages`)

	due, err := g.store.Due(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := g.store.Ledger(context.Background(), owner, lab); err != nil || l.Pages != 2 || len(due) != l.Pages {
		t.Errorf("the ledger waits for %d pages, %d are due, %v", l.Pages, len(due), err)
	}
}

func TestFactsOfAssignedPagesAreInTheLedgerAndItsChanges(t *testing.T) {
	g := newGround(t)
	ctx := context.Background()
	owner := g.user("lein")
	lab := g.lab(owner, "chiefs")
	g.source(lab, "https://a.dev/")
	// Held both ways, a page is one page.
	g.assign(lab, "https://a.dev/")
	g.assign(lab, "https://b.dev/")
	g.assign(g.lab(owner, "other"), "https://c.dev/")
	for _, u := range []string{"https://a.dev/", "https://b.dev/", "https://c.dev/"} {
		g.fact(u, "chiefs compete at "+u)
	}

	ledger := NewLedgerService(g.store)
	l, err := ledger.Ledger(ctx, owner, lab)
	if err != nil || len(l.Facts) != 2 || l.Facts[0].URL != "https://a.dev/" || l.Facts[1].URL != "https://b.dev/" {
		t.Errorf("ledger %+v, %v", l.Facts, err)
	}
	if found, err := ledger.Find(ctx, owner, lab, FactQuery{Text: "b.dev chiefs"}); err != nil || found.Matched != 2 {
		t.Errorf("found %+v, %v", found.Groups, err)
	}
	if c, err := ledger.Changes(ctx, owner, lab, time.Now().Add(-time.Hour)); err != nil || c.Facts != 2 {
		t.Errorf("changes %+v, %v", c, err)
	}
}

func TestAQuoteKeptWithItsLineBreaksCarriesOver(t *testing.T) {
	g := newGround(t)
	ctx := context.Background()
	g.source(g.lab(g.user("lein"), "chiefs"), "https://a.dev/")
	g.fact("https://a.dev/", "Chiefs compete.")
	if _, err := g.pool.Exec(ctx, `UPDATE facts SET quote = E'Chiefs compete\nwith the state', index_hash = 'old'`); err != nil {
		t.Fatal(err)
	}

	carried := func(index, text string) {
		t.Helper()
		if err := g.store.Version(ctx, "https://a.dev/", "r", index, []int{0}, []ChunkText{{0, text}}); err != nil {
			t.Fatal(err)
		}
		if hash := g.id(`SELECT coalesce(max(index_hash), 'stale') FROM facts WHERE stale_at IS NULL`); hash != index {
			t.Errorf("%q left at %q", text, hash)
		}
	}
	carried("new", "Chiefs compete\nwith the state.")

	// A quote normalized already may change when it is again.
	const stammer = "He told them: w- w- wait for the state."
	if _, err := g.pool.Exec(ctx, `UPDATE facts SET quote = $1`, Normalize(stammer)); err != nil {
		t.Fatal(err)
	}
	carried("newer", stammer)
}

func TestTopicsArePairedNearestFirstWithinAnOwner(t *testing.T) {
	g := newGround(t)
	ctx := context.Background()
	owner, other := g.user("lein"), g.user("other")

	labs := map[string]string{}
	for _, name := range []string{"root", "mid", "leaf", "sibling", "friend", "far", "empty"} {
		labs[name] = g.lab(owner, name)
	}
	labs["theirs"] = g.lab(other, "theirs")

	names := map[string]string{}
	for name, id := range labs {
		names[id] = name
		if name != "empty" {
			g.source(id, "https://"+name+".dev/")
			g.fact("https://"+name+".dev/", "chiefs compete, says "+name)
		}
	}

	relate := func(parent, child, relation, by string) {
		g.exec(`INSERT INTO theme_relations (parent_id, child_id, owner_id, relation) VALUES ($1, $2, $3, $4)`, labs[parent], labs[child], by, relation)
	}
	relate("root", "mid", "contains", owner)
	relate("mid", "leaf", "contains", owner)
	relate("root", "sibling", "contains", owner)
	relate("friend", "leaf", "related", owner)

	if err := NewRelater(zap.NewNop().Sugar(), g.store, &wordEmbedder{}, &judge{}, noSketches{}, RelateConfig{}).Embed(ctx); err != nil {
		t.Fatal(err)
	}

	pairs, err := g.store.TopicPairs(ctx, embedKey(&wordEmbedder{}))
	if err != nil {
		t.Fatal(err)
	}

	got, last := map[[2]string]int{}, 0
	for _, p := range pairs {
		if p.Distance < last {
			t.Errorf("%s and %s at %d come after %d", names[p.A], names[p.B], p.Distance, last)
		}
		last = p.Distance
		got[key(names[p.A], names[p.B])] = p.Distance
	}

	want := map[[2]string]int{
		{"mid", "root"}: 0, {"leaf", "mid"}: 0, {"leaf", "root"}: 0, {"root", "sibling"}: 0,
		{"mid", "sibling"}: 1, {"friend", "leaf"}: 1,
		{"leaf", "sibling"}: 2, {"friend", "root"}: 2, {"friend", "mid"}: 2, {"friend", "sibling"}: 2,
		{"far", "root"}: 2, {"far", "mid"}: 2, {"far", "leaf"}: 2, {"far", "sibling"}: 2, {"far", "friend"}: 2,
	}
	if len(pairs) != len(want) || !maps.Equal(got, want) {
		t.Errorf("pairs %v\nwant  %v", got, want)
	}

	// A loop of themes ends too.
	relate("leaf", "root", "contains", owner)
	if pairs, err := g.store.TopicPairs(ctx, embedKey(&wordEmbedder{})); err != nil || len(pairs) != len(want) {
		t.Errorf("%d pairs in a loop, %v", len(pairs), err)
	}
}

func TestFactsAreComparedAcrossTheTopicsOfOneOwner(t *testing.T) {
	g := newGround(t)
	ctx := context.Background()
	owner, other := g.user("lein"), g.user("other")

	for name, claim := range map[string]string{"one": "chiefs compete with the state", "two": "chiefs never compete with the state"} {
		lab := g.lab(owner, name)
		g.source(lab, "https://"+name+".dev/")
		g.fact("https://"+name+".dev/", claim)
	}
	theirs := g.lab(other, "theirs")
	g.source(theirs, "https://theirs.dev/")
	g.fact("https://theirs.dev/", "chiefs rival the state")

	model := &judge{}
	r := NewRelater(zap.NewNop().Sugar(), g.store, &wordEmbedder{}, model, noSketches{}, RelateConfig{Shortlist: 0.7}).AcrossTopics(g.store)
	if err := r.Embed(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Relate(ctx); err != nil {
		t.Fatal(err)
	}

	if rel := g.id(`SELECT coalesce(string_agg(relation, ','), '') FROM fact_links`); rel != Contradict || len(model.asked) != 2 {
		t.Errorf("links %q after %d calls: the owner's two topics are compared, another's never", rel, len(model.asked))
	}
}

func TestTheLabsOfADigestedPageAreKnownWithWhatTheyStillWaitFor(t *testing.T) {
	g := newGround(t)
	ctx := context.Background()
	owner := g.user("lein")
	done, waiting, named, unrelated := g.lab(owner, "done"), g.lab(owner, "waiting"), g.lab(owner, "named"), g.lab(owner, "unrelated")

	g.source(done, "https://p.dev/")
	g.assign(waiting, "https://p.dev/")
	g.assign(waiting, "https://due.dev/")
	g.source(waiting, "https://due.dev/")
	g.source(waiting, "https://held.dev/")
	g.source(unrelated, "https://due.dev/")

	for _, h := range []string{"due", "held"} {
		g.exec(`INSERT INTO page_reviews (url, content_hash, decision, model, tool_calls, seconds) VALUES ($1, 'r1', 'index', 'm', 0, 1)`, "https://"+h+".dev/")
	}
	if err := g.store.Skip(ctx, "https://held.dev/", "r1", "no chunks in the index"); err != nil {
		t.Fatal(err)
	}

	got, err := g.store.LabsDigesting(ctx, []string{"https://p.dev/", "https://nowhere.dev/"}, []string{named})
	if err != nil {
		t.Fatal(err)
	}

	byLab := map[string]LabDigest{}
	for _, d := range got {
		byLab[d.LabID] = d
	}

	if len(got) != 3 || len(byLab[done].Due) != 0 || len(byLab[named].Due) != 0 || byLab[named].OwnerID != owner {
		t.Errorf("labs %+v", got)
	}
	if due := byLab[waiting].Due; len(due) != 1 || due[0].URL != "https://due.dev/" || due[0].ReviewHash != "r1" || due[0].ReviewedAt.IsZero() {
		t.Errorf("still due %+v: a page held back is not waited for, one held twice is one", due)
	}

	if none, err := g.store.LabsDigesting(ctx, []string{"https://p.dev/"}, nil); err != nil || len(none) != 2 {
		t.Errorf("by page alone: %+v, %v", none, err)
	}
}
