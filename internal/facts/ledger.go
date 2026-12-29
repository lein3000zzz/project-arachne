package facts

import (
	"context"
	"errors"
	"slices"
	"time"
	"web-crawler/internal/embedding"
	"web-crawler/internal/labs"

	"github.com/jackc/pgx/v5"
)

// LabFact is a fact of one of a lab's pages, as the lab shows it.
type LabFact struct {
	ID    string `json:"id"`
	Claim string `json:"claim"`
	About string `json:"about"`
	Quote string `json:"quote"`
	URL   string `json:"url"`
	Title string `json:"title"`
	// When the page says it was published, if it does.
	Published *time.Time `json:"published,omitempty"`
	Ordinal   int        `json:"ordinal"`
	Stale     bool       `json:"stale"`
	// Facts of other pages that say the same share a group; Agree is how many
	// independent texts its group spans, itself included.
	Group         string   `json:"group"`
	Agree         int      `json:"agree"`
	Languages     []string `json:"languages,omitempty"`
	CrossLanguage bool     `json:"cross_language,omitempty"`
	// The facts of the lab that cannot be true along with this one.
	Contested []string `json:"contested,omitempty"`
	// Read for an answer: the facts it is a restatement of.
	Same []string `json:"-"`
}

// Ledger is a lab's facts and how far digesting its pages has come.
type Ledger struct {
	Facts []LabFact `json:"facts"`
	// The lab's pages kept on review, and those digested as far as planned.
	Pages    int `json:"pages"`
	Digested int `json:"digested"`
	// Held back: the index has no chunks of the version reviewed.
	Waiting int `json:"waiting"`
	Chunks  int `json:"chunks"`
	// Offered by the model and not borne out by the sentences it named.
	Rejected int     `json:"rejected"`
	Seconds  float64 `json:"seconds_per_chunk"`
	// Groups that two or more pages state, and facts something contests.
	Agreed        int `json:"agreed"`
	Contested     int `json:"contested"`
	CrossLanguage int `json:"cross_language,omitempty"`
}

// Most facts a lab shows at once; a find looks through far more.
const (
	maxLabFacts   = 5000
	maxFoundFacts = 50000
)

// Ledger is the lab's facts, its owner's alone: a claim an agent submitted for
// another user is not among them, though the page is the lab's too.
func (s *PostgresStore) Ledger(ctx context.Context, ownerID, labID string) (Ledger, error) {
	return s.ledger(ctx, ownerID, labID, maxLabFacts)
}

func (s *PostgresStore) ledger(ctx context.Context, ownerID, labID string, limit int) (Ledger, error) {
	l, _, err := s.ledgerWithTexts(ctx, ownerID, labID, limit)
	return l, err
}

func (s *PostgresStore) ledgerWithTexts(ctx context.Context, ownerID, labID string, limit int) (Ledger, texts, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM labs WHERE id = $1 AND owner_id = $2)`, labID, ownerID).Scan(&exists); err != nil {
		return Ledger{}, texts{}, err
	}

	if !exists {
		return Ledger{}, texts{}, labs.ErrNotFound
	}

	const labPages = `
		SELECT DISTINCT p.url, coalesce(p.title, '') AS title, p.published_at FROM pages p
		JOIN (` + heldPages + `) h ON h.url = p.url
		WHERE h.lab_id = $1`

	rows, err := s.pool.Query(ctx, `
		WITH lp AS (`+labPages+`)
		SELECT f.id, f.claim, f.about, f.quote, f.url, lp.title, lp.published_at, f.ordinal, f.stale_at IS NOT NULL
		FROM facts f JOIN lp ON lp.url = f.url
		WHERE f.submitted_by IS NULL OR f.submitted_by = $3
		ORDER BY f.stale_at IS NOT NULL, f.url, f.ordinal, f.id
		LIMIT $2`, labID, limit, ownerID)
	if err != nil {
		return Ledger{}, texts{}, err
	}

	l := Ledger{}

	l.Facts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (LabFact, error) {
		var f LabFact
		err := row.Scan(&f.ID, &f.Claim, &f.About, &f.Quote, &f.URL, &f.Title, &f.Published, &f.Ordinal, &f.Stale)

		return f, err
	})
	if err != nil {
		return Ledger{}, texts{}, err
	}

	t, err := s.relateLedger(ctx, ownerID, &l)
	if err != nil {
		return Ledger{}, texts{}, err
	}

	var seconds *float64

	err = s.pool.QueryRow(ctx, `
		WITH lp AS (`+labPages+`),
		-- Those that may come due, as duePages has it.
		kept AS (
			SELECT lp.url FROM lp JOIN page_reviews r ON r.url = lp.url AND r.decision = 'index' JOIN pages p ON p.url = lp.url
			WHERE p.status BETWEEN 200 AND 299 OR EXISTS (SELECT 1 FROM source_pages sp WHERE sp.page_id = p.id)),
		done AS (
			SELECT f.url FROM fact_pages f JOIN kept USING (url) JOIN page_reviews r ON r.url = f.url AND r.content_hash = f.review_hash
			WHERE f.planned <@ coalesce((SELECT array_agg(c.ordinal) FROM fact_chunks c WHERE c.url = f.url AND c.index_hash = f.index_hash), '{}')),
		chunks AS (
			SELECT c.* FROM fact_chunks c JOIN fact_pages f ON f.url = c.url AND f.index_hash = c.index_hash JOIN kept ON kept.url = c.url)
		SELECT (SELECT count(*) FROM kept), (SELECT count(*) FROM done), (SELECT count(*) FROM chunks),
			(SELECT coalesce(sum(rejected), 0) FROM chunks), (SELECT avg(seconds) FROM chunks WHERE model <> 'carried over'),
			(SELECT count(*) FROM fact_skips k JOIN kept USING (url) JOIN page_reviews r ON r.url = k.url AND r.content_hash = k.review_hash)`,
		labID).Scan(&l.Pages, &l.Digested, &l.Chunks, &l.Rejected, &seconds, &l.Waiting)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Ledger{}, texts{}, err
	}

	if seconds != nil {
		l.Seconds = *seconds
	}

	return l, t, nil
}

type factLink struct {
	a, b     string
	relation string
}

// relateLedger groups the live facts that say the same and marks those
// something contradicts, from the pairs compared.
func (s *PostgresStore) relateLedger(ctx context.Context, ownerID string, l *Ledger) (texts, error) {
	var ids []string
	for _, f := range l.Facts {
		if !f.Stale {
			ids = append(ids, f.ID)
		}
	}

	rows, err := s.pool.Query(ctx, `SELECT a, b, relation FROM fact_links WHERE relation <> 'different' AND a = ANY($1) AND b = ANY($1)`, ids)
	if err != nil {
		return texts{}, err
	}
	defer rows.Close()

	var links []factLink
	for rows.Next() {
		var lk factLink
		if err := rows.Scan(&lk.a, &lk.b, &lk.relation); err != nil {
			return texts{}, err
		}

		links = append(links, lk)
	}

	if err := rows.Err(); err != nil {
		return texts{}, err
	}

	var all []string
	for _, f := range l.Facts {
		if !slices.Contains(all, f.URL) {
			all = append(all, f.URL)
		}
	}

	t, err := s.textsOf(ctx, ownerID, all)
	if err != nil {
		return texts{}, err
	}

	applyLedgerLinks(l, links, t)

	return t, nil
}

func applyLedgerLinks(l *Ledger, links []factLink, t texts) {
	index := map[string]int{}
	for i, f := range l.Facts {
		l.Facts[i].Group, l.Facts[i].Agree, l.Facts[i].Contested = f.ID, 1, nil
		l.Facts[i].Languages, l.Facts[i].CrossLanguage = nil, false
		if !f.Stale {
			index[f.ID] = i
		}
	}

	l.Agreed, l.Contested, l.CrossLanguage = 0, 0, 0

	groups := newSets(len(l.Facts))
	var contradicts [][2]int

	for _, lk := range links {
		i, okA := index[lk.a]
		j, okB := index[lk.b]
		if !okA || !okB {
			continue
		}

		switch lk.relation {
		case Same:
			groups.join(i, j)
		case Contradict:
			contradicts = append(contradicts, [2]int{i, j})
		}
	}

	stated := map[int][]statement{}
	members := map[int][]int{}
	langs := map[int][]string{}

	for i, f := range l.Facts {
		root := groups.find(i)
		stated[root] = append(stated[root], statement{f.URL, f.Quote})

		if lang := factLang(f); lang != "" && !slices.Contains(langs[root], lang) {
			langs[root] = append(langs[root], lang)
		}

		if !f.Stale {
			members[root] = append(members[root], i)
		}
	}

	agree := map[int]int{}
	crossLang := map[int]bool{}
	for root, group := range stated {
		agree[root] = t.independent(group)
		slices.Sort(langs[root])

		if agree[root] > 1 {
			l.Agreed++
			if len(langs[root]) >= 2 {
				crossLang[root] = true
				l.CrossLanguage++
			}
		}
	}

	opposed := map[int][]int{}
	seenPair := map[[2]int]bool{}

	for _, edge := range contradicts {
		ri, rj := groups.find(edge[0]), groups.find(edge[1])
		if ri == rj {
			continue
		}

		p := [2]int{min(ri, rj), max(ri, rj)}
		if seenPair[p] {
			continue
		}

		seenPair[p] = true
		opposed[ri] = append(opposed[ri], rj)
		opposed[rj] = append(opposed[rj], ri)
	}

	for i, f := range l.Facts {
		root := groups.find(i)
		l.Facts[i].Group, l.Facts[i].Agree = l.Facts[root].ID, agree[root]
		if len(langs[root]) > 0 {
			l.Facts[i].Languages = slices.Clone(langs[root])
		}
		l.Facts[i].CrossLanguage = crossLang[root]

		if f.Stale {
			continue
		}

		for _, otherRoot := range opposed[root] {
			for _, j := range members[otherRoot] {
				if l.Facts[j].URL != f.URL {
					l.Facts[i].Contested = append(l.Facts[i].Contested, l.Facts[j].ID)
				}
			}
		}

		if len(l.Facts[i].Contested) > 0 {
			l.Contested++
		}
	}
}

// LedgerService gives labs their ledgers.
type LedgerService struct {
	store    *PostgresStore
	embedder embedding.Embedder
}

func NewLedgerService(store *PostgresStore) *LedgerService {
	return &LedgerService{store: store}
}

func (s *LedgerService) Ledger(ctx context.Context, ownerID, labID string) (Ledger, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	return s.store.Ledger(ctx, ownerID, labID)
}
