package atlas

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"web-crawler/internal/brain"
	"web-crawler/internal/copies"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxAtlasFacts       = 20000
	invalidUUIDSQLState = "22P02"
)

// PostgresStore loads an owner's global AtlasSnapshot from Postgres.
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (s *PostgresStore) Snapshot(ctx context.Context, ownerID string) (AtlasSnapshot, error) {
	topics, err := s.loadTopics(ctx, ownerID)
	if isInvalidUUID(err) {
		return AtlasSnapshot{}, nil
	}
	if err != nil {
		return AtlasSnapshot{}, err
	}
	if len(topics) == 0 {
		return AtlasSnapshot{}, nil
	}

	topicIDs := make([]string, len(topics))
	topicIdx := make(map[string]int, len(topics))
	for i, t := range topics {
		topicIDs[i] = t.ID
		topicIdx[t.ID] = i
	}

	if err := s.enrichTopicEntries(ctx, topicIDs, topics, topicIdx); err != nil {
		return AtlasSnapshot{}, err
	}

	subtopics, err := s.loadSubtopics(ctx, topicIDs)
	if err != nil {
		return AtlasSnapshot{}, err
	}

	sources, pageIDs, err := s.loadPages(ctx, topicIDs)
	if err != nil {
		return AtlasSnapshot{}, err
	}

	extraSources, extraPageIDs, err := s.loadTopicPagesOptional(ctx, topicIDs)
	if err != nil {
		return AtlasSnapshot{}, err
	}
	sources = append(sources, extraSources...)
	pageIDs = append(pageIDs, extraPageIDs...)

	workSources, err := s.loadWorks(ctx, topicIDs)
	if err != nil {
		return AtlasSnapshot{}, err
	}
	sources = append(sources, workSources...)

	pageTags, err := s.loadPageTagsOptional(ctx, ownerID)
	if err != nil {
		return AtlasSnapshot{}, err
	}
	attachSourceTags(sources, topics, pageTags)

	citations, err := s.loadWorkLinks(ctx, topicIDs)
	if err != nil {
		return AtlasSnapshot{}, err
	}

	uniquePageIDs := normalizeIDs(pageIDs)
	if len(uniquePageIDs) > 0 {
		webLinks, err := s.loadPageLinks(ctx, uniquePageIDs)
		if err != nil {
			return AtlasSnapshot{}, err
		}
		citations = append(citations, webLinks...)
	}

	urlSet := make(map[string]bool, len(sources))
	urls := make([]string, 0, len(sources))
	for _, src := range sources {
		if src.URL != "" && !urlSet[src.URL] {
			urlSet[src.URL] = true
			urls = append(urls, src.URL)
		}
	}

	var (
		factRows  []FactRecord
		factLinks []FactLinkRecord
	)
	if len(urls) > 0 {
		factRows, err = s.loadFacts(ctx, ownerID, urls)
		if err != nil {
			return AtlasSnapshot{}, err
		}

		if len(factRows) > 0 {
			factIDs := make([]string, len(factRows))
			for i, f := range factRows {
				factIDs[i] = f.ID
			}
			factLinks, err = s.loadFactLinks(ctx, factIDs)
			if err != nil {
				return AtlasSnapshot{}, err
			}
		}
	}

	return AtlasSnapshot{
		Topics:    topics,
		Subtopics: subtopics,
		Sources:   sources,
		Citations: citations,
		Facts:     factRows,
		FactLinks: factLinks,
	}, nil
}

func (s *PostgresStore) loadTopics(ctx context.Context, ownerID string) ([]TopicRecord, error) {
	cols, _, err := s.tableColumns(ctx, "labs")
	if err != nil {
		return nil, err
	}

	if cols["tags"] {
		rows, err := s.pool.Query(ctx, `
			SELECT id::text, name, topic, updated_at, coalesce(tags, '{}')
			FROM labs
			WHERE owner_id = $1::uuid
			ORDER BY lower(name), id`, ownerID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		var out []TopicRecord
		for rows.Next() {
			var (
				t       TopicRecord
				rawTags []string
			)
			if err := rows.Scan(&t.ID, &t.Name, &t.Intent, &t.UpdatedAt, &rawTags); err != nil {
				return nil, err
			}
			t.Slug = Slug(t.Name)
			t.Tags = brain.NormalizeTags(rawTags)
			out = append(out, t)
		}

		return out, rows.Err()
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id::text, name, topic, updated_at
		FROM labs
		WHERE owner_id = $1::uuid
		ORDER BY lower(name), id`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TopicRecord
	for rows.Next() {
		var t TopicRecord
		if err := rows.Scan(&t.ID, &t.Name, &t.Intent, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.Slug = Slug(t.Name)
		out = append(out, t)
	}

	return out, rows.Err()
}

func (s *PostgresStore) loadPageTagsOptional(ctx context.Context, ownerID string) (map[string][]string, error) {
	var reg *string
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('public.page_tags')::text`).Scan(&reg); err != nil {
		return nil, err
	}
	if reg == nil || *reg == "" {
		return nil, nil
	}

	rows, err := s.pool.Query(ctx, `
		SELECT page_url, tag
		FROM page_tags
		WHERE owner_id = $1::uuid
		ORDER BY page_url, tag`, ownerID)
	if isInvalidUUID(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string][]string)
	for rows.Next() {
		var pageURL, tag string
		if err := rows.Scan(&pageURL, &tag); err != nil {
			return nil, err
		}
		if norm := brain.NormalizeTag(tag); norm != "" {
			out[pageURL] = append(out[pageURL], norm)
		}
	}

	return out, rows.Err()
}

func attachSourceTags(sources []SourceRecord, topics []TopicRecord, pageTags map[string][]string) {
	topicTags := make(map[string][]string, len(topics))
	for _, t := range topics {
		if len(t.Tags) > 0 {
			topicTags[t.ID] = t.Tags
		}
	}

	for i := range sources {
		var combined []string
		if len(sources[i].Tags) > 0 {
			combined = append(combined, sources[i].Tags...)
		}
		if pt := pageTags[sources[i].URL]; len(pt) > 0 {
			combined = append(combined, pt...)
		}
		for _, tid := range sources[i].TopicIDs {
			if tt := topicTags[tid]; len(tt) > 0 {
				combined = append(combined, tt...)
			}
		}
		sources[i].Tags = brain.NormalizeTags(combined)
	}
}

func (s *PostgresStore) loadSubtopics(ctx context.Context, topicIDs []string) ([]SubtopicRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, lab_id::text, position, name, focus
		FROM lab_subtopics
		WHERE lab_id = ANY($1::uuid[])
		ORDER BY lab_id, position, id`, topicIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SubtopicRecord
	for rows.Next() {
		var st SubtopicRecord
		if err := rows.Scan(&st.ID, &st.TopicID, &st.Position, &st.Name, &st.Focus); err != nil {
			return nil, err
		}
		out = append(out, st)
	}

	return out, rows.Err()
}

func (s *PostgresStore) loadPages(ctx context.Context, topicIDs []string) ([]SourceRecord, []string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT
			s.lab_id::text,
			p.id::text,
			p.url,
			coalesce(
				nullif(btrim(p.title), ''),
				(SELECT w.title FROM works w WHERE w.lab_id = s.lab_id AND w.url = p.url AND btrim(w.title) <> '' ORDER BY w.created_at DESC LIMIT 1),
				''
			),
			p.host,
			p.published_at,
			coalesce(r.decision, ''),
			coalesce(r.summary, ''),
			r.sketch,
			fp.url IS NOT NULL
		FROM sources s
		JOIN source_pages sp ON sp.source_id = s.id
		JOIN pages p ON p.id = sp.page_id
		LEFT JOIN page_reviews r ON r.url = p.url
		LEFT JOIN fact_pages fp ON fp.url = p.url
		WHERE s.lab_id = ANY($1::uuid[])
		  AND p.status BETWEEN 200 AND 299`, topicIDs)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var (
		out     []SourceRecord
		pageIDs []string
	)
	for rows.Next() {
		var (
			labID      string
			pageID     string
			rawURL     string
			title      string
			host       string
			published  *time.Time
			decision   string
			summary    string
			sketchRaw  []byte
			isDigested bool
		)
		if err := rows.Scan(&labID, &pageID, &rawURL, &title, &host, &published, &decision, &summary, &sketchRaw, &isDigested); err != nil {
			return nil, nil, err
		}

		status := "pending"
		switch {
		case isDigested:
			status = "digested"
		case decision == "index":
			status = "indexed"
		case decision == "skip":
			status = "skipped"
		}

		year := 0
		if published != nil {
			year = published.UTC().Year()
		}

		domain := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(host)), "www.")
		if domain == "" {
			domain = URLDomain(rawURL)
		}

		out = append(out, SourceRecord{
			URL:           rawURL,
			Title:         title,
			Domain:        domain,
			Abstract:      summary,
			Year:          year,
			PublishedAt:   published,
			ReadStatus:    status,
			IsIndexedPage: true,
			TopicIDs:      []string{labID},
			Sketch:        copies.SketchFrom(sketchRaw),
		})
		pageIDs = append(pageIDs, pageID)
	}

	return out, pageIDs, rows.Err()
}

// loadTopicPagesOptional gracefully incorporates direct topic-to-page links if
// migration 0028's topic_pages table exists in the connected database.
func (s *PostgresStore) loadTopicPagesOptional(ctx context.Context, topicIDs []string) ([]SourceRecord, []string, error) {
	cols, ok, err := s.tableColumns(ctx, "topic_pages")
	if err != nil || !ok {
		return nil, nil, err
	}

	topicCol := firstPresent(cols, "lab_id", "topic_id")
	if topicCol == "" {
		return nil, nil, nil
	}

	urlCol := firstPresent(cols, "page_url", "url")

	var query string
	switch {
	case urlCol != "":
		query = fmt.Sprintf(`
			SELECT DISTINCT
				tp.%s::text,
				coalesce(p.id::text, ''),
				tp.%s,
				coalesce(
					nullif(btrim(p.title), ''),
					(SELECT w.title FROM works w WHERE w.lab_id = tp.%s AND w.url = tp.%s AND btrim(w.title) <> '' ORDER BY w.created_at DESC LIMIT 1),
					''
				),
				coalesce(p.host, ''),
				p.published_at,
				coalesce(r.decision, ''),
				coalesce(r.summary, ''),
				r.sketch,
				fp.url IS NOT NULL
			FROM topic_pages tp
			LEFT JOIN pages p ON p.url = tp.%s
			LEFT JOIN page_reviews r ON r.url = tp.%s
			LEFT JOIN fact_pages fp ON fp.url = tp.%s
			WHERE tp.%s = ANY($1::uuid[])`, topicCol, urlCol, topicCol, urlCol, urlCol, urlCol, urlCol, topicCol)
	case cols["page_id"]:
		query = fmt.Sprintf(`
			SELECT DISTINCT
				tp.%s::text,
				p.id::text,
				p.url,
				coalesce(
					nullif(btrim(p.title), ''),
					(SELECT w.title FROM works w WHERE w.lab_id = tp.%s AND w.url = p.url AND btrim(w.title) <> '' ORDER BY w.created_at DESC LIMIT 1),
					''
				),
				p.host,
				p.published_at,
				coalesce(r.decision, ''),
				coalesce(r.summary, ''),
				r.sketch,
				fp.url IS NOT NULL
			FROM topic_pages tp
			JOIN pages p ON p.id = tp.page_id
			LEFT JOIN page_reviews r ON r.url = p.url
			LEFT JOIN fact_pages fp ON fp.url = p.url
			WHERE tp.%s = ANY($1::uuid[])`, topicCol, topicCol, topicCol)
	default:
		return nil, nil, nil
	}

	rows, err := s.pool.Query(ctx, query, topicIDs)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var (
		out     []SourceRecord
		pageIDs []string
	)
	for rows.Next() {
		var (
			topicID    string
			pageID     string
			rawURL     string
			title      string
			host       string
			published  *time.Time
			decision   string
			summary    string
			sketchRaw  []byte
			isDigested bool
		)
		if err := rows.Scan(&topicID, &pageID, &rawURL, &title, &host, &published, &decision, &summary, &sketchRaw, &isDigested); err != nil {
			return nil, nil, err
		}

		status := "pending"
		switch {
		case isDigested:
			status = "digested"
		case decision == "index":
			status = "indexed"
		case decision == "skip":
			status = "skipped"
		}

		year := 0
		if published != nil {
			year = published.UTC().Year()
		}

		domain := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(host)), "www.")
		if domain == "" {
			domain = URLDomain(rawURL)
		}

		out = append(out, SourceRecord{
			URL:           rawURL,
			Title:         title,
			Domain:        domain,
			Abstract:      summary,
			Year:          year,
			PublishedAt:   published,
			ReadStatus:    status,
			IsIndexedPage: true,
			TopicIDs:      []string{topicID},
			Sketch:        copies.SketchFrom(sketchRaw),
		})
		if pageID != "" {
			pageIDs = append(pageIDs, pageID)
		}
	}

	return out, pageIDs, rows.Err()
}

// enrichTopicEntries gracefully loads Living Encyclopedia prose if migration
// 0029's topic_entries table exists.
func (s *PostgresStore) enrichTopicEntries(ctx context.Context, topicIDs []string, topics []TopicRecord, topicIdx map[string]int) error {
	cols, ok, err := s.tableColumns(ctx, "topic_entries")
	if err != nil || !ok {
		return err
	}

	topicCol := firstPresent(cols, "lab_id", "topic_id")
	bodyCol := firstPresent(cols, "content", "body", "markdown", "prose", "synthesis")
	if topicCol == "" || bodyCol == "" {
		return nil
	}

	orderCol := firstPresent(cols, "updated_at", "created_at")
	var query string
	if orderCol != "" {
		query = fmt.Sprintf(`
			SELECT DISTINCT ON (%s) %s::text, coalesce(%s, '')
			FROM topic_entries
			WHERE %s = ANY($1::uuid[])
			ORDER BY %s, %s DESC`, topicCol, topicCol, bodyCol, topicCol, topicCol, orderCol)
	} else {
		query = fmt.Sprintf(`
			SELECT DISTINCT ON (%s) %s::text, coalesce(%s, '')
			FROM topic_entries
			WHERE %s = ANY($1::uuid[])`, topicCol, topicCol, bodyCol, topicCol)
	}

	rows, err := s.pool.Query(ctx, query, topicIDs)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var tid, body string
		if err := rows.Scan(&tid, &body); err != nil {
			return err
		}
		if idx, found := topicIdx[tid]; found && strings.TrimSpace(body) != "" {
			topics[idx].Encyclopedia = body
		}
	}

	return rows.Err()
}

func (s *PostgresStore) loadWorks(ctx context.Context, topicIDs []string) ([]SourceRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT
			lab_id::text,
			url,
			title,
			snippet,
			site,
			year,
			doi,
			cited_by,
			subtopic_id::text,
			verdict
		FROM works
		WHERE lab_id = ANY($1::uuid[])
		  AND (verdict IN ('keep', 'maybe') OR source_id IS NOT NULL)
		ORDER BY lab_id, created_at, id`, topicIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SourceRecord
	for rows.Next() {
		var (
			labID      string
			rawURL     string
			title      string
			snippet    string
			site       string
			year       *int
			doi        string
			citedBy    *int
			subtopicID *string
			verdict    string
		)
		if err := rows.Scan(&labID, &rawURL, &title, &snippet, &site, &year, &doi, &citedBy, &subtopicID, &verdict); err != nil {
			return nil, err
		}

		src := SourceRecord{
			URL:            rawURL,
			Title:          title,
			Domain:         strings.TrimPrefix(strings.ToLower(strings.TrimSpace(site)), "www."),
			DOI:            strings.TrimSpace(doi),
			Abstract:       snippet,
			ReadStatus:     verdict,
			IsFrontierWork: true,
			TopicIDs:       []string{labID},
		}
		if src.Domain == "" {
			src.Domain = URLDomain(rawURL)
		}
		if year != nil {
			src.Year = *year
		}
		if citedBy != nil {
			src.CitationCount = *citedBy
		}
		if subtopicID != nil && *subtopicID != "" {
			src.SubtopicIDs = []string{*subtopicID}
		}

		out = append(out, src)
	}

	return out, rows.Err()
}

func (s *PostgresStore) loadWorkLinks(ctx context.Context, topicIDs []string) ([]CitationRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT wf.url, wt.url
		FROM work_links wl
		JOIN works wf ON wf.id = wl.from_work
		JOIN works wt ON wt.id = wl.to_work
		WHERE wl.lab_id = ANY($1::uuid[])`, topicIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CitationRecord
	for rows.Next() {
		var c CitationRecord
		if err := rows.Scan(&c.FromURL, &c.ToURL); err != nil {
			return nil, err
		}
		out = append(out, c)
	}

	return out, rows.Err()
}

func (s *PostgresStore) loadPageLinks(ctx context.Context, pageIDs []string) ([]CitationRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT ps.url, pd.url
		FROM links l
		JOIN pages ps ON ps.id = l.src
		JOIN pages pd ON pd.id = l.dst
		WHERE l.kind = 1
		  AND l.src = ANY($1::uuid[])
		  AND l.dst = ANY($1::uuid[])`, pageIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CitationRecord
	for rows.Next() {
		var c CitationRecord
		if err := rows.Scan(&c.FromURL, &c.ToURL); err != nil {
			return nil, err
		}
		out = append(out, c)
	}

	return out, rows.Err()
}

func (s *PostgresStore) loadFacts(ctx context.Context, ownerID string, urls []string) ([]FactRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, url, claim, about, quote, ordinal
		FROM facts
		WHERE url = ANY($1)
		  AND stale_at IS NULL
		  AND (submitted_by IS NULL OR submitted_by = $3::uuid)
		ORDER BY url, ordinal, id
		LIMIT $2`, urls, maxAtlasFacts, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []FactRecord
	for rows.Next() {
		var f FactRecord
		if err := rows.Scan(&f.ID, &f.URL, &f.Claim, &f.About, &f.Quote, &f.Ordinal); err != nil {
			return nil, err
		}
		out = append(out, f)
	}

	return out, rows.Err()
}

func (s *PostgresStore) loadFactLinks(ctx context.Context, factIDs []string) ([]FactLinkRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a::text, b::text, relation
		FROM fact_links
		WHERE relation IN ('same', 'contradict')
		  AND a = ANY($1::uuid[])
		  AND b = ANY($1::uuid[])`, factIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []FactLinkRecord
	for rows.Next() {
		var lk FactLinkRecord
		if err := rows.Scan(&lk.A, &lk.B, &lk.Relation); err != nil {
			return nil, err
		}
		out = append(out, lk)
	}

	return out, rows.Err()
}

func (s *PostgresStore) tableColumns(ctx context.Context, tableName string) (map[string]bool, bool, error) {
	var reg *string
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass($1)::text`, "public."+tableName).Scan(&reg); err != nil {
		return nil, false, err
	}
	if reg == nil || *reg == "" {
		return nil, false, nil
	}

	rows, err := s.pool.Query(ctx, `
		SELECT column_name
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1`, tableName)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, false, err
		}
		cols[name] = true
	}

	return cols, len(cols) > 0, rows.Err()
}

func firstPresent(cols map[string]bool, candidates ...string) string {
	for _, c := range candidates {
		if cols[c] {
			return c
		}
	}
	return ""
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == invalidUUIDSQLState
}
