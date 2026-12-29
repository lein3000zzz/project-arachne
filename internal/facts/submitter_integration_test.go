//go:build integration

package facts_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/atlas"
	"web-crawler/internal/brain"
	"web-crawler/internal/database/dbtest"
	"web-crawler/internal/diagnostics"
	"web-crawler/internal/facts"
	"web-crawler/internal/harness"
	"web-crawler/internal/knowledge"
	"web-crawler/internal/llm"
	"web-crawler/internal/research"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/topicagent"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	sharedURL = "https://shared.dev/"
	otherURL  = "https://other.dev/"
	thirdURL  = "https://third.dev/"

	// In the claim, the subject and the quote of everything alice submitted.
	secret      = "only-alice"
	secretQuote = "The page says only-alice so."
	drawnQuote  = "Chiefs compete with the state."
)

type reader struct{ id, lab, second string }

// sharedPages is two users with the same pages in their topics, facts the
// digester drew from them, and claims alice's agent submitted on them.
type sharedPages struct {
	t          *testing.T
	pool       *pgxpool.Pool
	store      *facts.PostgresStore
	alice, bob reader
	// Drawn: contradicted by the claim alice submitted, and the same as it.
	contested, agreed string
	private           []string
}

func (p *sharedPages) id(sql string, args ...any) string {
	p.t.Helper()

	var id string
	if err := p.pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		p.t.Fatalf("%s: %v", sql, err)
	}

	return id
}

func (p *sharedPages) exec(sql string, args ...any) {
	p.t.Helper()

	if _, err := p.pool.Exec(context.Background(), sql, args...); err != nil {
		p.t.Fatalf("%s: %v", sql, err)
	}
}

func (p *sharedPages) lab(owner, name string, urls ...string) string {
	p.t.Helper()

	lab := p.id(`INSERT INTO labs (owner_id, name) VALUES ($1, $2) RETURNING id::text`, owner, name)
	for _, u := range urls {
		p.exec(`INSERT INTO pages (url, host, status, title, fetched_at) VALUES ($1, 'h', 200, 'T', now()) ON CONFLICT (url) DO NOTHING`, u)
		p.exec(`WITH s AS (INSERT INTO sources (lab_id, kind, url, max_depth, max_links) VALUES ($1, 'research', $2, 1, 1) RETURNING id)
			INSERT INTO source_pages (source_id, page_id) SELECT s.id, p.id FROM s, pages p WHERE p.url = $2`, lab, u)
	}

	return lab
}

func (p *sharedPages) fact(url, claim, about, quote, submitter string) string {
	p.t.Helper()

	return p.id(`INSERT INTO facts (url, index_hash, ordinal, claim, about, quote, model, submitted_by)
		VALUES ($1, 'i', 0, $2, $3, $4, 'm', nullif($5, '')::uuid) RETURNING id::text`, url, claim, about, quote, submitter)
}

func (p *sharedPages) link(a, b, relation string) {
	p.t.Helper()

	if err := p.store.SaveLink(context.Background(), a, b, relation, 0.9, "m"); err != nil {
		p.t.Fatal(err)
	}
}

func newSharedPages(t *testing.T) *sharedPages {
	t.Helper()

	pool := dbtest.NewPool(t)
	p := &sharedPages{t: t, pool: pool, store: facts.NewPostgresStore(pool)}

	for name, r := range map[string]*reader{"alice": &p.alice, "bob": &p.bob} {
		r.id = p.id(`INSERT INTO users (username, password_hash) VALUES ($1, 'x') RETURNING id::text`, name)
		r.lab = p.lab(r.id, "Chiefs", sharedURL, otherURL)
		r.second = p.lab(r.id, "Elsewhere", thirdURL)
	}

	return p
}

func (p *sharedPages) seed() {
	p.fact(sharedURL, drawnQuote, "chiefs", drawnQuote, "")
	p.contested = p.fact(otherURL, "Chiefs never compete with the state.", "chiefs", "Chiefs never compete with the state.", "")
	p.agreed = p.fact(otherURL, "Rivers flood in spring.", "rivers", "Rivers flood in spring.", "")

	live := p.fact(sharedURL, secret+" claims rivers flood", secret, secretQuote, p.alice.id)
	stale := p.fact(sharedURL, secret+" claimed once", secret, "A sentence since gone.", p.alice.id)
	p.private = []string{live, stale, p.fact(thirdURL, secret+" claims more", "chiefs", secretQuote, p.alice.id)}

	p.exec(`UPDATE facts SET stale_at = now() WHERE id = $1`, stale)
	p.link(live, p.contested, facts.Contradict)
	p.link(live, p.agreed, facts.Same)
}

type found []retrieval.Result

func (f found) Search(context.Context, retrieval.Request) ([]retrieval.Result, error) { return f, nil }

type prompted struct{ prompt string }

func (*prompted) Model() string { return "m" }

func (c *prompted) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	c.prompt = req.Messages[0].Content
	return llm.Response{Text: "Yes [1]."}, nil
}

// answerPrompt is what the model reads of the shared page when userID asks.
func (p *sharedPages) answerPrompt(ctx context.Context, userID string) (string, error) {
	chat := &prompted{}

	svc, err := answer.New(found{{URL: sharedURL, Title: "T", Snippet: drawnQuote + " " + secretQuote}}, chat, answer.Config{Sources: 1, MaxTokens: 100})
	if err != nil {
		return "", err
	}

	_, err = svc.ReadsFacts(facts.NewAnswerLedger(p.store, nil)).Answer(ctx, answer.Request{
		Query: "chiefs", OwnerID: userID, LabURLs: []string{sharedURL}, LabOnly: true, FactsOnly: true,
	}, answer.Events{})

	return chat.prompt, err
}

func TestASubmittedClaimIsReadByItsSubmitterAlone(t *testing.T) {
	p := newSharedPages(t)
	p.seed()
	p.exec(`INSERT INTO fact_chunks (url, index_hash, ordinal, text_hash, facts, rejected, seconds, model) VALUES ($1, 'i', 0, $2, 1, 0, 0, 'm')`,
		sharedURL, facts.TextHash("T\n\n"+drawnQuote+" "+secretQuote))

	ledger, writeback := facts.NewLedgerService(p.store), harness.NewPostgresWritebackStore(p.pool, nil)
	topics, brains, diag := topicagent.NewPostgresStore(p.pool), brain.NewPostgresStore(p.pool), diagnostics.NewPostgresStore(p.pool)
	know, urls := knowledge.NewPostgresStore(p.pool), []string{sharedURL, otherURL}

	for name, read := range map[string]func(context.Context, reader) (any, error){
		"ledger":         func(ctx context.Context, r reader) (any, error) { return p.store.Ledger(ctx, r.id, r.lab) },
		"evidence graph": func(ctx context.Context, r reader) (any, error) { return p.store.EvidenceGraph(ctx, r.id, r.lab) },
		"find": func(ctx context.Context, r reader) (any, error) {
			return ledger.Find(ctx, r.id, r.lab, facts.FactQuery{Text: "rivers"})
		},
		"page facts": func(ctx context.Context, r reader) (any, error) { return p.store.PageFacts(ctx, r.id, urls, urls) },
		"answer":     func(ctx context.Context, r reader) (any, error) { return p.answerPrompt(ctx, r.id) },
		"brief": func(ctx context.Context, r reader) (any, error) {
			b, err := harness.NewBriefService(found{{URL: otherURL}}, harness.WithFacts(p.store), harness.WithConflictLookup(writeback)).
				BuildBrief(ctx, r.id, harness.BriefRequest{Query: "rivers"})
			return []any{b.Facts, b.Conflicts}, err
		},
		"encyclopedia": func(ctx context.Context, r reader) (any, error) {
			return topicagent.NewService(topics).GetEntry(ctx, r.id, r.lab)
		},
		"topic snapshot": func(ctx context.Context, r reader) (any, error) { return topics.TopicSnapshot(ctx, r.id, r.lab) },
		"tag evidence": func(ctx context.Context, r reader) (any, error) {
			return brains.TopicTagEvidence(ctx, r.id, uuid.MustParse(r.lab))
		},
		"diagnostics": func(ctx context.Context, r reader) (any, error) { return diag.LabSnapshot(ctx, r.id, r.lab) },
		"atlas": func(ctx context.Context, r reader) (any, error) {
			return atlas.NewPostgresStore(p.pool).Snapshot(ctx, r.id)
		},
		"knowledge":       func(ctx context.Context, r reader) (any, error) { return first(know.ListActiveFacts(ctx, r.id, "")) },
		"knowledge topic": func(ctx context.Context, r reader) (any, error) { return first(know.ListActiveFacts(ctx, r.id, r.lab)) },
	} {
		t.Run(name, func(t *testing.T) {
			mine, err := read(t.Context(), p.alice)
			if err != nil {
				t.Fatal(err)
			}
			if text := fmt.Sprintf("%+v", mine); !strings.Contains(text, secret) {
				t.Errorf("alice does not see the claim they submitted:\n%s", text)
			}

			theirs, err := read(t.Context(), p.bob)
			if err != nil {
				t.Fatal(err)
			}
			text := fmt.Sprintf("%+v", theirs)
			if strings.Contains(text, secret) || slices.ContainsFunc(p.private, func(id string) bool { return strings.Contains(text, id) }) {
				t.Errorf("bob sees alice's claim, or its id:\n%s", text)
			}
		})
	}
}

func first(list []knowledge.FactRecord, _ int, err error) (any, error) { return list, err }

func TestASubmittedClaimCountsForItsSubmitterAlone(t *testing.T) {
	p := newSharedPages(t)
	p.seed()

	brains, know, prisma := brain.NewPostgresStore(p.pool), knowledge.NewPostgresStore(p.pool), research.NewPostgresStore(p.pool)
	writeback := harness.NewPostgresWritebackStore(p.pool, nil)
	urls := []string{sharedURL, otherURL}

	agree := func(list []facts.LabFact) int {
		return list[slices.IndexFunc(list, func(f facts.LabFact) bool { return f.ID == p.agreed })].Agree
	}

	for name, tc := range map[string]struct {
		alice, bob []int
		read       func(context.Context, reader) ([]int, error)
	}{
		"changes": {[]int{4, 1, 1}, []int{3, 0, 0}, func(ctx context.Context, r reader) ([]int, error) {
			c, err := facts.NewLedgerService(p.store).Changes(ctx, r.id, r.lab, time.Unix(0, 0))
			return []int{c.Facts, c.Gone, c.Contested}, err
		}},
		"agreement in the ledger": {[]int{2, 1, 2}, []int{1, 0, 0}, func(ctx context.Context, r reader) ([]int, error) {
			l, err := p.store.Ledger(ctx, r.id, r.lab)
			return []int{agree(l.Facts), l.Agreed, l.Contested}, err
		}},
		"agreement in an answer": {[]int{2}, []int{1}, func(ctx context.Context, r reader) ([]int, error) {
			list, err := p.store.PageFacts(ctx, r.id, urls, urls)
			return []int{agree(list)}, err
		}},
		"prisma": {[]int{2, 4}, []int{2, 3}, func(ctx context.Context, r reader) ([]int, error) {
			flow, err := prisma.PRISMA(ctx, r.lab)
			return []int{flow.DigestedPages, flow.DigestedClaims}, err
		}},
		"prisma of a page with submissions alone": {[]int{1, 1}, []int{0, 0}, func(ctx context.Context, r reader) ([]int, error) {
			flow, err := prisma.PRISMA(ctx, r.second)
			return []int{flow.DigestedPages, flow.DigestedClaims}, err
		}},
		"brain topics": {[]int{4, 2}, []int{3, 0}, func(ctx context.Context, r reader) ([]int, error) {
			list, err := brains.ListTopics(ctx, r.id)
			i := slices.IndexFunc(list, func(s brain.TopicSummary) bool { return s.ID.String() == r.lab })
			return []int{list[i].ClaimCount, list[i].ContestedCount}, err
		}},
		"brain scope": {[]int{4}, []int{3}, func(ctx context.Context, r reader) ([]int, error) {
			res, err := brain.NewService(brains).Resolve(ctx, r.id, brain.ScopeFilter{Include: []uuid.UUID{uuid.MustParse(r.lab)}})
			return []int{res.MatchingClaims}, err
		}},
		"knowledge themes": {[]int{4, 2}, []int{3, 0}, func(ctx context.Context, r reader) ([]int, error) {
			list, err := know.ListThemes(ctx, r.id)
			i := slices.IndexFunc(list, func(rec knowledge.ThemeRecord) bool { return rec.ID == r.lab })
			return []int{list[i].ClaimCount, list[i].ContestedCount}, err
		}},
		"knowledge corpus": {[]int{5}, []int{3}, func(ctx context.Context, r reader) ([]int, error) {
			stats, err := know.CorpusStats(ctx, r.id)
			return []int{stats.Claims}, err
		}},
		"topics on the same subject": {[]int{1}, []int{0}, func(ctx context.Context, r reader) ([]int, error) {
			snap, err := topicagent.NewPostgresStore(p.pool).TopicSnapshot(ctx, r.id, r.lab)
			return []int{len(snap.Siblings)}, err
		}},
		"contradictions of a drawn fact": {[]int{1, 1}, []int{0, 0}, func(ctx context.Context, r reader) ([]int, error) {
			scoped, err := writeback.ContradictionsForFacts(ctx, r.id, []string{p.contested}, urls)
			if err != nil {
				return nil, err
			}
			unscoped, err := writeback.ContradictionsForFacts(ctx, r.id, []string{p.contested}, nil)
			return []int{len(scoped), len(unscoped)}, err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			for who, r := range map[string]struct {
				reader
				want []int
			}{"alice": {p.alice, tc.alice}, "bob": {p.bob, tc.bob}} {
				if got, err := tc.read(t.Context(), r.reader); err != nil || !slices.Equal(got, r.want) {
					t.Errorf("%s counts %v, %v; want %v", who, got, err, r.want)
				}
			}
		})
	}
}

func TestASubmittedClaimCannotBeProbedByItsID(t *testing.T) {
	p := newSharedPages(t)
	p.seed()

	store := diagnostics.NewPostgresStore(p.pool)
	svc := diagnostics.NewService(store)

	for _, id := range p.private {
		q := diagnostics.ProvenanceQuery{FactID: id}

		if labs, err := store.FindOwnerLabs(t.Context(), p.alice.id, q); err != nil || len(labs) != 1 {
			t.Errorf("alice's topics with the claim: %v, %v", labs, err)
		}
		if _, err := svc.OwnerProvenance(t.Context(), p.alice.id, q); err != nil {
			t.Errorf("alice cannot trace the claim they submitted: %v", err)
		}

		if labs, err := store.FindOwnerLabs(t.Context(), p.bob.id, q); !errors.Is(err, diagnostics.ErrNotFound) {
			t.Errorf("bob learned the claim is on one of their pages: %v, %v", labs, err)
		}
		if _, err := svc.OwnerProvenance(t.Context(), p.bob.id, q); !errors.Is(err, diagnostics.ErrNotFound) {
			t.Errorf("bob traced alice's claim: %v", err)
		}
		if _, err := svc.Provenance(t.Context(), p.bob.id, p.bob.lab, q); !errors.Is(err, diagnostics.ErrNotFound) {
			t.Errorf("bob traced alice's claim in their topic: %v", err)
		}
	}
}

// A claim that outlived its submitter would have no submitted_by left, which is
// how a drawn fact that everyone reads looks.
func TestDeletingAUserTakesTheirSubmittedClaims(t *testing.T) {
	p := newSharedPages(t)
	p.seed()

	const mine = "Only bob says chiefs settle disputes."
	kept := p.fact(sharedURL, mine, "chiefs", drawnQuote, p.bob.id)
	p.link(kept, p.contested, facts.Contradict)

	// Each remaining fact, with who submitted it.
	remaining := func() map[string]string {
		t.Helper()

		rows, err := p.pool.Query(t.Context(), `SELECT id::text, coalesce(submitted_by::text, '') FROM facts`)
		if err != nil {
			t.Fatal(err)
		}

		out := map[string]string{}
		var id, submitter string
		if _, err := pgx.ForEachRow(rows, []any{&id, &submitter}, func() error {
			out[id] = submitter
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		return out
	}

	want := remaining()
	for _, id := range p.private {
		if want[id] != p.alice.id {
			t.Fatalf("claim %s was submitted by %q, want alice", id, want[id])
		}
		delete(want, id)
	}
	if len(want) != 4 || want[kept] != p.bob.id {
		t.Fatalf("seeded %v beside alice's claims; want three drawn facts and bob's claim", want)
	}

	p.exec(`DELETE FROM users WHERE id = $1`, p.alice.id)

	if got := remaining(); !maps.Equal(got, want) {
		t.Errorf("facts left by submitter: %v; want %v", got, want)
	}

	if links := p.id(`SELECT count(*)::text FROM fact_links`); links != "1" {
		t.Errorf("%s links left, want bob's alone", links)
	}

	urls := []string{sharedURL, otherURL, thirdURL}

	list, err := p.store.PageFacts(t.Context(), p.bob.id, urls, urls)
	if err != nil || len(list) != len(want) {
		t.Fatalf("bob reads %+v, %v; want the three drawn facts and their own claim", list, err)
	}

	for _, f := range list {
		if _, ok := want[f.ID]; !ok || strings.Contains(f.Claim, secret) {
			t.Errorf("bob reads alice's claim: %+v", f)
		}
	}
}

func TestWithoutAnOwnerOnlyDrawnFactsAreRead(t *testing.T) {
	p := newSharedPages(t)
	p.seed()

	urls := []string{sharedURL, otherURL, thirdURL}

	list, err := p.store.PageFacts(t.Context(), "", urls, urls)
	if err != nil || len(list) != 3 {
		t.Fatalf("read %+v, %v; want the three drawn", list, err)
	}

	for _, f := range list {
		if strings.Contains(f.Claim, secret) || f.Agree != 1 || len(f.Same)+len(f.Contested) != 0 {
			t.Errorf("a submitted claim shows in %+v", f)
		}
	}
}

// Quoting the same sentences from two pages marks them as reprints of one
// text: another user's quotes must not take a reader's agreement away,
// whichever side of the pair they are.
func TestSubmittedQuotesMakeReprintsForTheirSubmitterAlone(t *testing.T) {
	for name, submittedFirst := range map[string]bool{"submitted first": true, "drawn first": false} {
		t.Run(name, func(t *testing.T) {
			p := newSharedPages(t)

			a := p.fact(sharedURL, "Chiefs compete with the state.", "chiefs", "Chiefs compete with the state.", "")
			b := p.fact(otherURL, "The state has rivals in its chiefs.", "chiefs", "The state has rivals in its chiefs.", "")
			p.link(a, b, facts.Same)

			// Ids grow with time, and a link holds the lower one first.
			submitters := []string{"", p.alice.id}
			if submittedFirst {
				slices.Reverse(submitters)
			}

			for _, q := range []string{
				"Henn measured how far each village lies from the nearest administrative centre.",
				"Villages beyond the reach of officials turned to their chiefs for settling disputes.",
				"Survey teams returned every third year to ask the same households about taxation.",
			} {
				p.link(p.fact(sharedURL, q, "survey", q, submitters[0]), p.fact(otherURL, q, "survey", q, submitters[1]), facts.Same)
			}

			for who, tc := range map[string]struct {
				reader
				want int
			}{"alice": {p.alice, 1}, "bob": {p.bob, 2}, "nobody": {reader{}, 2}} {
				if got := p.agreement(tc.reader, a, b); !slices.Equal(got, slices.Repeat([]int{tc.want}, len(got))) || len(got) < 2 {
					t.Errorf("%s: agreed by %v texts, want %d", who, got, tc.want)
				}
			}
		})
	}
}

// agreement is how many texts state each of the facts, in answers and, for a
// signed-in reader, in the ledger.
func (p *sharedPages) agreement(r reader, ids ...string) []int {
	p.t.Helper()

	urls := []string{sharedURL, otherURL}

	list, err := p.store.PageFacts(p.t.Context(), r.id, urls, urls)
	if err != nil {
		p.t.Fatal(err)
	}

	if r.id != "" {
		l, err := p.store.Ledger(p.t.Context(), r.id, r.lab)
		if err != nil {
			p.t.Fatal(err)
		}
		list = append(list, l.Facts...)
	}

	var out []int
	for _, f := range list {
		if slices.Contains(ids, f.ID) {
			out = append(out, f.Agree)
		}
	}

	return out
}
