package facts

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

// PageFacts is the live facts of the pages given, as an answer reads them:
// each with how many independent texts among the pages `among` state it
// (direct restatements, itself included, copies of one text once), which facts
// there it is the same as, and which contradict it. A claim an agent submitted
// is there for its submitter alone; with no ownerID, none is.
func (s *PostgresStore) PageFacts(ctx context.Context, ownerID string, urls, among []string) ([]LabFact, error) {
	rows, err := s.pool.Query(ctx, `
		WITH mine AS (
			SELECT * FROM facts WHERE stale_at IS NULL AND url = ANY($1)
			AND (submitted_by IS NULL OR submitted_by = nullif($3, '')::uuid)),
		linked AS (
			SELECT m.id AS fact, CASE WHEN l.a = m.id THEN l.b ELSE l.a END AS other, l.relation
			FROM mine m JOIN fact_links l ON (l.a = m.id OR l.b = m.id) AND l.relation <> 'different'),
		live AS (
			SELECT k.fact, k.other, k.relation, o.url, o.quote FROM linked k JOIN facts o ON o.id = k.other
			WHERE o.stale_at IS NULL AND o.url = ANY($2)
			AND (o.submitted_by IS NULL OR o.submitted_by = nullif($3, '')::uuid))
		SELECT m.id, m.claim, m.about, m.quote, m.url, m.ordinal,
			coalesce((SELECT array_agg(v.url) FROM live v WHERE v.fact = m.id AND v.relation = 'same'), '{}'),
			coalesce((SELECT array_agg(v.quote) FROM live v WHERE v.fact = m.id AND v.relation = 'same'), '{}'),
			coalesce((SELECT array_agg(v.other::text) FROM live v WHERE v.fact = m.id AND v.relation = 'same'), '{}'),
			coalesce((SELECT array_agg(v.other::text) FROM live v WHERE v.fact = m.id AND v.relation = 'contradict'), '{}')
		FROM mine m ORDER BY m.url, m.ordinal, m.id`, urls, among, ownerID)
	if err != nil {
		return nil, err
	}

	var stating [][]statement

	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (LabFact, error) {
		var (
			f            LabFact
			urls, quotes []string
		)

		err := row.Scan(&f.ID, &f.Claim, &f.About, &f.Quote, &f.URL, &f.Ordinal, &urls, &quotes, &f.Same, &f.Contested)
		f.Group = f.ID

		stated := []statement{{f.URL, f.Quote}}
		for i := range min(len(urls), len(quotes)) {
			stated = append(stated, statement{urls[i], quotes[i]})
		}

		stating = append(stating, stated)

		return f, err
	})
	if err != nil {
		return nil, err
	}

	var all []string
	for _, stated := range stating {
		for _, st := range stated {
			if !slices.Contains(all, st.url) {
				all = append(all, st.url)
			}
		}
	}

	t, err := s.textsOf(ctx, ownerID, all)
	if err != nil {
		return nil, err
	}

	for i := range list {
		list[i].Agree = t.independent(stating[i])
		var langs []string
		for j, st := range stating[i] {
			lang := detectLang(st.quote)
			if lang == "" && j == 0 {
				lang = factLang(list[i])
			}
			if lang != "" && !slices.Contains(langs, lang) {
				langs = append(langs, lang)
			}
		}
		slices.Sort(langs)
		if len(langs) > 0 {
			list[i].Languages = langs
		}
		list[i].CrossLanguage = list[i].Agree > 1 && len(langs) >= 2
	}

	return list, nil
}

// DigestedKey names a chunk text of a page as DigestedTexts gives it.
func DigestedKey(url, textHash string) string { return url + "\x00" + textHash }

// DigestedTexts is the chunk texts of the pages that were digested into
// facts, by DigestedKey: an answer reads a passage as facts only when its own
// text was digested.
func (s *PostgresStore) DigestedTexts(ctx context.Context, urls []string) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT url, text_hash FROM fact_chunks WHERE url = ANY($1) AND error = ''`, urls)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]bool{}

	for rows.Next() {
		var url, hash string
		if err := rows.Scan(&url, &hash); err != nil {
			return nil, err
		}

		out[DigestedKey(url, hash)] = true
	}

	return out, rows.Err()
}

// AnswerLedger is the ledger as answers use it: facts to read, and the
// digester to ask for the passages that have none yet.
type AnswerLedger struct {
	store    *PostgresStore
	digester *Digester
}

// NewAnswerLedger takes a nil digester where none runs: answers read the
// facts there are, and nothing is digested for them.
func NewAnswerLedger(store *PostgresStore, digester *Digester) *AnswerLedger {
	return &AnswerLedger{store: store, digester: digester}
}

func (l *AnswerLedger) PageFacts(ctx context.Context, ownerID string, urls, among []string) ([]LabFact, error) {
	return l.store.PageFacts(ctx, ownerID, urls, among)
}

func (l *AnswerLedger) DigestedTexts(ctx context.Context, urls []string) (map[string]bool, error) {
	return l.store.DigestedTexts(ctx, urls)
}

func (l *AnswerLedger) WantPassages(url string, passages []string) {
	if l.digester != nil {
		l.digester.WantPassages(url, passages)
	}
}
