package topicagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/labs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	invalidTextRepresentation = "22P02"
	maxSnapshotFacts          = 5000
	maxSnapshotWorks          = 500
)

// PostgresStore implements Store against Postgres.
type PostgresStore struct {
	pool *pgxpool.Pool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func (s *PostgresStore) TopicSnapshot(ctx context.Context, ownerID, labID string) (TopicSnapshot, error) {
	var (
		snap         TopicSnapshot
		preset, cust string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, owner_id, name, topic, coalesce(intent_preset, 'default'), coalesce(custom_intent, '')
		FROM labs
		WHERE id = $1 AND owner_id = $2`,
		labID, ownerID,
	).Scan(&snap.LabID, &snap.OwnerID, &snap.Name, &snap.Topic, &preset, &cust)
	if isInvalidUUID(err) || errors.Is(err, pgx.ErrNoRows) {
		return TopicSnapshot{}, labs.ErrNotFound
	}
	if err != nil {
		return TopicSnapshot{}, err
	}

	snap.Intent = Intent{Preset: IntentPreset(preset), Custom: cust}
	if norm, normErr := NormalizeIntent(preset, cust); normErr == nil {
		snap.Intent = norm
	}

	if err := s.hydrateSnapshot(ctx, &snap); err != nil {
		return TopicSnapshot{}, err
	}

	return snap, nil
}

func (s *PostgresStore) ListTopicSnapshots(ctx context.Context, ownerID string) ([]TopicSnapshot, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, owner_id, name, topic, coalesce(intent_preset, 'default'), coalesce(custom_intent, '')
		FROM labs
		WHERE owner_id = $1
		ORDER BY updated_at DESC, id DESC`,
		ownerID,
	)
	if isInvalidUUID(err) {
		return []TopicSnapshot{}, nil
	}
	if err != nil {
		return nil, err
	}

	snaps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TopicSnapshot, error) {
		var (
			snap         TopicSnapshot
			preset, cust string
		)
		if scanErr := row.Scan(&snap.LabID, &snap.OwnerID, &snap.Name, &snap.Topic, &preset, &cust); scanErr != nil {
			return TopicSnapshot{}, scanErr
		}
		snap.Intent = Intent{Preset: IntentPreset(preset), Custom: cust}
		if norm, normErr := NormalizeIntent(preset, cust); normErr == nil {
			snap.Intent = norm
		}
		return snap, nil
	})
	if err != nil {
		return nil, err
	}

	for i := range snaps {
		if err := s.hydrateSnapshot(ctx, &snaps[i]); err != nil {
			return nil, err
		}
	}

	return snaps, nil
}

func (s *PostgresStore) hydrateSnapshot(ctx context.Context, snap *TopicSnapshot) error {
	labIDs, relLatest, err := s.descendantLabIDs(ctx, snap.OwnerID, snap.LabID)
	if err != nil {
		return err
	}
	if relLatest.After(snap.LatestData) {
		snap.LatestData = relLatest
	}
	snap.Nested = slices.DeleteFunc(slices.Clone(labIDs), func(id string) bool { return id == snap.LabID })

	pageRows, err := s.pool.Query(ctx, `
		SELECT DISTINCT p.url, coalesce(p.title, '')
		FROM pages p
		WHERE EXISTS (
			SELECT 1
			FROM source_pages sp
			JOIN sources s ON s.id = sp.source_id
			WHERE sp.page_id = p.id AND s.lab_id = ANY($1::uuid[])
		)
		OR EXISTS (
			SELECT 1
			FROM topic_pages tp
			WHERE tp.page_url = p.url AND tp.lab_id = ANY($1::uuid[])
		)
		ORDER BY p.url`, labIDs)
	if err != nil {
		return err
	}

	pageTitles := make(map[string]string)
	for pageRows.Next() {
		var u, title string
		if err := pageRows.Scan(&u, &title); err != nil {
			pageRows.Close()
			return err
		}
		snap.PageURLs = append(snap.PageURLs, u)
		pageTitles[u] = title
	}
	pageRows.Close()
	if err := pageRows.Err(); err != nil {
		return err
	}

	if err := s.pool.QueryRow(ctx, `SELECT coalesce(array_agg(url), '{}') FROM sources WHERE lab_id = $1`, snap.LabID).Scan(&snap.SourceURLs); err != nil {
		return err
	}

	joined, err := s.pagesJoinedAt(ctx, labIDs)
	if err != nil {
		return err
	}
	if joined.After(snap.LatestData) {
		snap.LatestData = joined
	}

	if len(snap.PageURLs) > 0 {
		facts, changed, err := s.loadFacts(ctx, snap.OwnerID, snap.PageURLs, pageTitles)
		if err != nil {
			return err
		}
		snap.Facts = facts
		if changed.After(snap.LatestData) {
			snap.LatestData = changed
		}
		for _, f := range facts {
			if f.CreatedAt.After(snap.LatestData) {
				snap.LatestData = f.CreatedAt
			}
		}
	}

	works, err := s.loadWorks(ctx, labIDs)
	if err != nil {
		return err
	}
	snap.Works = works
	for _, w := range works {
		if w.CreatedAt.After(snap.LatestData) {
			snap.LatestData = w.CreatedAt
		}
	}

	siblings, err := s.loadSiblings(ctx, snap.OwnerID, snap.LabID, snap.PageURLs, snap.Facts)
	if err != nil {
		return err
	}
	snap.Siblings = siblings

	entry, err := s.readEntryRow(ctx, snap.LabID)
	if err == nil {
		snap.Entry = &entry
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}

	return nil
}

// pagesJoinedAt is when the topics last gained a page: its facts may be older
// than the entry and new to it all the same.
func (s *PostgresStore) pagesJoinedAt(ctx context.Context, labIDs []string) (time.Time, error) {
	var latest *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT greatest(
			(SELECT max(sp.added_at) FROM source_pages sp JOIN sources s ON s.id = sp.source_id WHERE s.lab_id = ANY($1::uuid[])),
			(SELECT max(tp.created_at) FROM topic_pages tp WHERE tp.lab_id = ANY($1::uuid[]))
		)`, labIDs).Scan(&latest)
	if err != nil || latest == nil {
		return time.Time{}, err
	}
	return *latest, nil
}

// descendantLabIDs returns labID together with all recursively nested child
// themes linked via theme_relations (relation = 'contains') owned by ownerID.
func (s *PostgresStore) descendantLabIDs(ctx context.Context, ownerID, labID string) ([]string, time.Time, error) {
	rows, err := s.pool.Query(ctx, `
		WITH RECURSIVE tree AS (
			SELECT $1::uuid AS lab_id, ARRAY[$1::uuid] AS path, NULL::timestamptz AS linked_at
			UNION ALL
			SELECT tr.child_id, tree.path || tr.child_id, tr.created_at
			FROM theme_relations tr
			JOIN tree ON tree.lab_id = tr.parent_id
			WHERE tr.owner_id = $2
			  AND tr.relation = 'contains'
			  AND NOT (tr.child_id = ANY(tree.path))
		)
		SELECT lab_id::text, max(linked_at)
		FROM tree
		GROUP BY lab_id
		ORDER BY lab_id`, labID, ownerID)
	if isInvalidUUID(err) {
		return []string{labID}, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()

	var (
		ids    []string
		latest time.Time
	)
	for rows.Next() {
		var (
			id       string
			linkedAt *time.Time
		)
		if err := rows.Scan(&id, &linkedAt); err != nil {
			return nil, time.Time{}, err
		}
		ids = append(ids, id)
		if linkedAt != nil && linkedAt.After(latest) {
			latest = *linkedAt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, time.Time{}, err
	}
	if len(ids) == 0 {
		ids = []string{labID}
	}
	return ids, latest, nil
}

// loadFacts reads the facts of the pages that the owner may see, and when one
// of them last went stale or was linked to another.
func (s *PostgresStore) loadFacts(ctx context.Context, ownerID string, urls []string, pageTitles map[string]string) ([]FactSnapshot, time.Time, error) {
	var changed time.Time
	latest := func(t *time.Time) {
		if t != nil && t.After(changed) {
			changed = *t
		}
	}

	rows, err := s.pool.Query(ctx, `
		SELECT f.id, f.claim, f.about, f.quote, f.url, f.created_at, f.stale_at
		FROM facts f
		WHERE f.url = ANY($1)
		  AND (f.submitted_by IS NULL OR f.submitted_by = $3::uuid)
		ORDER BY f.stale_at IS NOT NULL, f.url, f.ordinal, f.id
		LIMIT $2`, urls, maxSnapshotFacts, ownerID)
	if err != nil {
		return nil, time.Time{}, err
	}

	facts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (FactSnapshot, error) {
		var (
			f       FactSnapshot
			staleAt *time.Time
		)
		err := row.Scan(&f.ID, &f.Claim, &f.About, &f.Quote, &f.URL, &f.CreatedAt, &staleAt)
		f.Stale = staleAt != nil
		latest(staleAt)
		f.Title = pageTitles[f.URL]
		f.Agree = 1
		return f, err
	})
	if err != nil {
		return nil, time.Time{}, err
	}

	liveIDs := make([]string, 0, len(facts))
	for _, f := range facts {
		if !f.Stale {
			liveIDs = append(liveIDs, f.ID)
		}
	}
	if len(liveIDs) == 0 {
		return facts, changed, nil
	}

	linkRows, err := s.pool.Query(ctx, `
		SELECT a, b, relation, checked_at
		FROM fact_links
		WHERE relation <> 'different' AND a = ANY($1) AND b = ANY($1)`, liveIDs)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer linkRows.Close()

	var links []factLinkRow
	for linkRows.Next() {
		var (
			lk        factLinkRow
			checkedAt time.Time
		)
		if err := linkRows.Scan(&lk.a, &lk.b, &lk.rel, &checkedAt); err != nil {
			return nil, time.Time{}, err
		}
		latest(&checkedAt)
		links = append(links, lk)
	}
	if err := linkRows.Err(); err != nil {
		return nil, time.Time{}, err
	}

	applyFactLinks(facts, links)
	return facts, changed, nil
}

type factLinkRow struct {
	a, b, rel string
}

func applyFactLinks(facts []FactSnapshot, links []factLinkRow) {
	idx := make(map[string]int, len(facts))
	parent := make([]int, len(facts))
	for i, f := range facts {
		parent[i] = i
		if !f.Stale {
			idx[f.ID] = i
		}
	}

	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[rb] = ra
		}
	}

	for _, lk := range links {
		ia, okA := idx[lk.a]
		ib, okB := idx[lk.b]
		if !okA || !okB {
			continue
		}
		switch lk.rel {
		case "same":
			union(ia, ib)
		case "contradict":
			if !slices.Contains(facts[ia].Contested, lk.b) {
				facts[ia].Contested = append(facts[ia].Contested, lk.b)
			}
			if !slices.Contains(facts[ib].Contested, lk.a) {
				facts[ib].Contested = append(facts[ib].Contested, lk.a)
			}
		}
	}

	type compStats struct {
		urls  map[string]struct{}
		langs map[string]struct{}
	}
	comps := make(map[int]*compStats)
	for i, f := range facts {
		if f.Stale {
			continue
		}
		root := find(i)
		cs, ok := comps[root]
		if !ok {
			cs = &compStats{
				urls:  make(map[string]struct{}),
				langs: make(map[string]struct{}),
			}
			comps[root] = cs
		}
		cs.urls[f.URL] = struct{}{}
		if lang := detectScriptLang(f.Quote, f.Claim); lang != "" {
			cs.langs[lang] = struct{}{}
		}
	}

	for i, f := range facts {
		if f.Stale {
			continue
		}
		cs := comps[find(i)]
		facts[i].Agree = max(len(cs.urls), 1)
		if len(cs.langs) > 0 {
			langs := make([]string, 0, len(cs.langs))
			for l := range cs.langs {
				langs = append(langs, l)
			}
			slices.Sort(langs)
			facts[i].Languages = langs
			facts[i].CrossLanguage = len(langs) >= 2
		}
	}
}

func (s *PostgresStore) loadWorks(ctx context.Context, labIDs []string) ([]WorkSnapshot, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, w.url, w.kind, w.title, w.snippet, w.site,
		       coalesce(w.year, 0), coalesce(w.cited_by, 0), w.verdict,
		       w.source_id IS NOT NULL, coalesce(st.name, ''), w.created_at
		FROM works w
		LEFT JOIN lab_subtopics st ON st.id = w.subtopic_id
		WHERE w.lab_id = ANY($1::uuid[])
		ORDER BY coalesce(w.year, 0) DESC, coalesce(w.cited_by, 0) DESC, (w.source_id IS NOT NULL) DESC, w.created_at DESC
		LIMIT $2`, labIDs, maxSnapshotWorks)
	if err != nil {
		return nil, err
	}

	raw, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkSnapshot, error) {
		var w WorkSnapshot
		err := row.Scan(
			&w.ID, &w.URL, &w.Kind, &w.Title, &w.Snippet, &w.Site,
			&w.Year, &w.CitedBy, &w.Verdict, &w.Read, &w.Subtopic, &w.CreatedAt,
		)
		return w, err
	})
	if err != nil || len(labIDs) <= 1 {
		return raw, err
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]WorkSnapshot, 0, len(raw))
	for _, w := range raw {
		key := strings.TrimSpace(w.URL)
		if key != "" {
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
		}
		out = append(out, w)
	}
	return out, nil
}

func (s *PostgresStore) loadSiblings(ctx context.Context, ownerID, labID string, urls []string, facts []FactSnapshot) ([]SiblingTopic, error) {
	byLab := make(map[string]*SiblingTopic)

	if len(urls) > 0 {
		rows, err := s.pool.Query(ctx, `
			SELECT DISTINCT l.id, l.name, l.topic, p.url
			FROM labs l
			JOIN sources s ON s.lab_id = l.id
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE l.owner_id = $1 AND l.id <> $2 AND p.url = ANY($3)
			ORDER BY l.name, p.url`, ownerID, labID, urls)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, name, topic, u string
			if err := rows.Scan(&id, &name, &topic, &u); err != nil {
				rows.Close()
				return nil, err
			}
			sib, ok := byLab[id]
			if !ok {
				sib = &SiblingTopic{LabID: id, Name: name, Topic: topic}
				byLab[id] = sib
			}
			sib.SharedURLs = append(sib.SharedURLs, u)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	var subjects []string
	for _, f := range facts {
		if f.Stale {
			continue
		}
		if subj := strings.ToLower(strings.TrimSpace(f.About)); subj != "" && !slices.Contains(subjects, subj) {
			subjects = append(subjects, subj)
		}
	}

	if len(subjects) > 0 {
		rows, err := s.pool.Query(ctx, `
			SELECT DISTINCT l.id, l.name, l.topic, lower(trim(f.about))
			FROM labs l
			JOIN sources s ON s.lab_id = l.id
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			JOIN facts f ON f.url = p.url AND f.stale_at IS NULL
			  AND (f.submitted_by IS NULL OR f.submitted_by = l.owner_id)
			WHERE l.owner_id = $1 AND l.id <> $2 AND lower(trim(f.about)) = ANY($3)
			ORDER BY l.name`, ownerID, labID, subjects)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, name, topic, subj string
			if err := rows.Scan(&id, &name, &topic, &subj); err != nil {
				rows.Close()
				return nil, err
			}
			sib, ok := byLab[id]
			if !ok {
				sib = &SiblingTopic{LabID: id, Name: name, Topic: topic}
				byLab[id] = sib
			}
			if !slices.Contains(sib.SharedSubjects, subj) {
				sib.SharedSubjects = append(sib.SharedSubjects, subj)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	out := make([]SiblingTopic, 0, len(byLab))
	for _, sib := range byLab {
		out = append(out, *sib)
	}
	return out, nil
}

func (s *PostgresStore) GetEntry(ctx context.Context, ownerID, labID string) (TopicEntry, error) {
	if err := s.ensureLabOwned(ctx, ownerID, labID); err != nil {
		return TopicEntry{}, err
	}
	return s.readEntryRow(ctx, labID)
}

const entryCols = `lab_id, title, summary, body_markdown, frontier_json, conflicts_json, wikilinks, version, updated_at, updated_by`

func scanEntry(row pgx.Row) (TopicEntry, error) {
	var (
		e            TopicEntry
		rawFrontier  []byte
		rawConflicts []byte
	)
	if err := row.Scan(
		&e.LabID, &e.Title, &e.Summary, &e.BodyMarkdown,
		&rawFrontier, &rawConflicts, &e.Wikilinks,
		&e.Version, &e.UpdatedAt, &e.UpdatedBy,
	); err != nil {
		return TopicEntry{}, err
	}

	e.Frontier = []FrontierItem{}
	if len(rawFrontier) > 0 {
		_ = json.Unmarshal(rawFrontier, &e.Frontier)
	}
	e.Conflicts = []ConflictItem{}
	if len(rawConflicts) > 0 {
		_ = json.Unmarshal(rawConflicts, &e.Conflicts)
	}
	if e.Wikilinks == nil {
		e.Wikilinks = []string{}
	}

	return e, nil
}

func (s *PostgresStore) readEntryRow(ctx context.Context, labID string) (TopicEntry, error) {
	e, err := scanEntry(s.pool.QueryRow(ctx, `
		SELECT `+entryCols+`
		FROM topic_entries
		WHERE lab_id = $1`, labID))
	if isInvalidUUID(err) || errors.Is(err, pgx.ErrNoRows) {
		return TopicEntry{}, ErrNotFound
	}
	return e, err
}

// entryArgs are an entry's columns as written, up to the wikilinks.
func entryArgs(entry TopicEntry) ([]any, error) {
	frontier := entry.Frontier
	if frontier == nil {
		frontier = []FrontierItem{}
	}
	conflicts := entry.Conflicts
	if conflicts == nil {
		conflicts = []ConflictItem{}
	}
	wikilinks := entry.Wikilinks
	if wikilinks == nil {
		wikilinks = []string{}
	}

	rawFrontier, err := json.Marshal(frontier)
	if err != nil {
		return nil, err
	}
	rawConflicts, err := json.Marshal(conflicts)
	if err != nil {
		return nil, err
	}

	return []any{entry.LabID, entry.Title, entry.Summary, entry.BodyMarkdown, rawFrontier, rawConflicts, wikilinks}, nil
}

func (s *PostgresStore) RefreshEntry(ctx context.Context, ownerID string, entry TopicEntry, version int) (TopicEntry, error) {
	if err := s.ensureLabOwned(ctx, ownerID, entry.LabID); err != nil {
		return TopicEntry{}, err
	}

	args, err := entryArgs(entry)
	if err != nil {
		return TopicEntry{}, err
	}

	updatedBy := strings.TrimSpace(entry.UpdatedBy)
	if updatedBy == "" {
		updatedBy = updatedByCompiler
	}
	args = append(args, updatedBy)

	var row pgx.Row
	if version == 0 {
		row = s.pool.QueryRow(ctx, `
			INSERT INTO topic_entries (lab_id, title, summary, body_markdown, frontier_json, conflicts_json, wikilinks, version, updated_at, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 1, now(), $8)
			ON CONFLICT (lab_id) DO NOTHING
			RETURNING `+entryCols, args...)
	} else {
		row = s.pool.QueryRow(ctx, `
			UPDATE topic_entries SET
				title = $2,
				summary = $3,
				body_markdown = $4,
				frontier_json = $5,
				conflicts_json = $6,
				wikilinks = $7,
				version = version + ((title, summary, body_markdown, frontier_json, conflicts_json, wikilinks)
					IS DISTINCT FROM ($2, $3, $4, $5::jsonb, $6::jsonb, $7::text[]))::int,
				updated_at = now(),
				updated_by = $8
			WHERE lab_id = $1 AND version = $9
			  AND ($8 <> $10 OR btrim(updated_by) IN ('', $10, $11) OR starts_with(btrim(updated_by), $11 || ':'))
			RETURNING `+entryCols, append(args, version, updatedByCompiler, updatedByPolish)...)
	}

	saved, err := scanEntry(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.readEntryRow(ctx, entry.LabID)
	}
	return saved, err
}

func (s *PostgresStore) SetIntent(ctx context.Context, ownerID, labID string, intent Intent) (Intent, error) {
	var preset, custom string
	err := s.pool.QueryRow(ctx, `
		UPDATE labs
		SET intent_preset = $3, custom_intent = $4, updated_at = now()
		WHERE id = $1 AND owner_id = $2
		RETURNING intent_preset, custom_intent`,
		labID, ownerID, string(intent.Preset), intent.Custom,
	).Scan(&preset, &custom)
	if isInvalidUUID(err) || errors.Is(err, pgx.ErrNoRows) {
		return Intent{}, labs.ErrNotFound
	}
	if err != nil {
		return Intent{}, err
	}
	return Intent{Preset: IntentPreset(preset), Custom: custom}, nil
}

func (s *PostgresStore) CreateMission(ctx context.Context, m Mission) (Mission, error) {
	if err := s.ensureLabOwned(ctx, m.OwnerID, m.LabID); err != nil {
		return Mission{}, err
	}
	if m.ID == "" {
		m.ID = newUUID()
	}
	steps := m.Steps
	if steps == nil {
		steps = []MissionStep{}
	}
	rawSteps, err := json.Marshal(steps)
	if err != nil {
		return Mission{}, err
	}

	var out Mission
	var preset string
	var outSteps []byte
	err = s.pool.QueryRow(ctx, `
		INSERT INTO agent_missions (id, owner_id, lab_id, intent_preset, custom_intent, instruction, status, steps_json, summary, error, started_at, finished_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING id, owner_id, lab_id, intent_preset, custom_intent, instruction, status, steps_json, summary, error, started_at, finished_at`,
		m.ID, m.OwnerID, m.LabID, string(m.IntentPreset), m.CustomIntent, m.Instruction,
		m.Status, rawSteps, m.Summary, m.Error, m.StartedAt, m.FinishedAt,
	).Scan(
		&out.ID, &out.OwnerID, &out.LabID, &preset, &out.CustomIntent, &out.Instruction,
		&out.Status, &outSteps, &out.Summary, &out.Error, &out.StartedAt, &out.FinishedAt,
	)
	if err != nil {
		return Mission{}, err
	}
	out.IntentPreset = IntentPreset(preset)
	out.Steps = []MissionStep{}
	if len(outSteps) > 0 {
		_ = json.Unmarshal(outSteps, &out.Steps)
	}
	return out, nil
}

func (s *PostgresStore) UpdateMission(ctx context.Context, m Mission) error {
	steps := m.Steps
	if steps == nil {
		steps = []MissionStep{}
	}
	rawSteps, err := json.Marshal(steps)
	if err != nil {
		return err
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE agent_missions
		SET status = $2, steps_json = $3, summary = $4, error = $5, finished_at = $6
		WHERE id = $1`,
		m.ID, m.Status, rawSteps, m.Summary, m.Error, m.FinishedAt,
	)
	if isInvalidUUID(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ListMissions(ctx context.Context, ownerID, labID string, limit int) ([]Mission, error) {
	if err := s.ensureLabOwned(ctx, ownerID, labID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, owner_id, lab_id, intent_preset, custom_intent, instruction, status, steps_json, summary, error, started_at, finished_at
		FROM agent_missions
		WHERE lab_id = $1 AND owner_id = $2
		ORDER BY started_at DESC, id DESC
		LIMIT $3`, labID, ownerID, limit)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Mission, error) {
		var (
			m        Mission
			preset   string
			rawSteps []byte
		)
		if scanErr := row.Scan(
			&m.ID, &m.OwnerID, &m.LabID, &preset, &m.CustomIntent, &m.Instruction,
			&m.Status, &rawSteps, &m.Summary, &m.Error, &m.StartedAt, &m.FinishedAt,
		); scanErr != nil {
			return Mission{}, scanErr
		}
		m.IntentPreset = IntentPreset(preset)
		m.Steps = []MissionStep{}
		if len(rawSteps) > 0 {
			_ = json.Unmarshal(rawSteps, &m.Steps)
		}
		return m, nil
	})
}

const briefingCols = `id, owner_id, lab_id::text, kind, severity, title, body, action_prompt, action_json, status, dedupe_key, created_at`

func scanBriefing(row pgx.Row) (Briefing, error) {
	var (
		b         Briefing
		labID     *string
		rawAction []byte
	)
	if err := row.Scan(
		&b.ID, &b.OwnerID, &labID, &b.Kind, &b.Severity, &b.Title,
		&b.Body, &b.ActionPrompt, &rawAction, &b.Status, &b.DedupeKey, &b.CreatedAt,
	); err != nil {
		return Briefing{}, err
	}
	if labID != nil {
		b.LabID = *labID
	}
	if len(rawAction) > 0 {
		if err := json.Unmarshal(rawAction, &b.Action); err != nil {
			return Briefing{}, fmt.Errorf("reading the action of briefing %s: %w", b.ID, err)
		}
	}
	return b, nil
}

func (s *PostgresStore) SaveBriefings(ctx context.Context, briefings []Briefing) ([]Briefing, error) {
	saved := make([]Briefing, 0, len(briefings))
	for _, b := range briefings {
		if b.ID == "" {
			b.ID = newUUID()
		}
		if b.Status == "" {
			b.Status = BriefingUnread
		}
		if b.Severity == "" {
			b.Severity = SeverityInfo
		}
		if b.CreatedAt.IsZero() {
			b.CreatedAt = time.Now().UTC()
		}

		var rawAction []byte
		if b.Action != nil {
			var err error
			if rawAction, err = json.Marshal(b.Action); err != nil {
				return nil, err
			}
		}

		out, err := scanBriefing(s.pool.QueryRow(ctx, `
			WITH saved AS (
				INSERT INTO agent_briefings (id, owner_id, lab_id, kind, severity, title, body, action_prompt, action_json, status, dedupe_key, created_at)
				VALUES ($1, $2, nullif($3, '')::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12)
				ON CONFLICT (owner_id, dedupe_key) WHERE dedupe_key <> '' DO NOTHING
				RETURNING *
			), superseded AS (
				-- Not by the user, whose dismissal keeps the key and with it the briefing away.
				UPDATE agent_briefings SET status = 'dismissed', dedupe_key = ''
				WHERE $13 AND owner_id = $2 AND lab_id = nullif($3, '')::uuid AND kind = $4 AND status = 'unread' AND dedupe_key <> $11
			)
			SELECT `+briefingCols+` FROM saved`,
			b.ID, b.OwnerID, b.LabID, b.Kind, b.Severity, b.Title, b.Body, b.ActionPrompt, rawAction, b.Status, b.DedupeKey, b.CreatedAt, supersedes(b.Kind),
		))
		if errors.Is(err, pgx.ErrNoRows) {
			// Deduplicated against an existing briefing; skip cleanly.
			continue
		}
		if err != nil {
			return nil, err
		}
		saved = append(saved, out)
	}
	return saved, nil
}

func (s *PostgresStore) ListBriefings(ctx context.Context, ownerID string, filter BriefingFilter) ([]Briefing, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+briefingCols+`
		FROM agent_briefings
		WHERE owner_id = $1
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR lab_id = nullif($3, '')::uuid)
		  AND ($4 = '' OR kind = $4)
		ORDER BY (status = 'unread') DESC, created_at DESC, id DESC
		LIMIT $5`,
		ownerID, filter.Status, filter.LabID, filter.Kind, filter.Limit,
	)
	if isInvalidUUID(err) {
		return []Briefing{}, nil
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Briefing, error) { return scanBriefing(row) })
}

func (s *PostgresStore) SetBriefingStatus(ctx context.Context, ownerID, briefingID, status string) (Briefing, error) {
	b, err := scanBriefing(s.pool.QueryRow(ctx, `
		UPDATE agent_briefings
		SET status = $3
		WHERE id = $1 AND owner_id = $2
		RETURNING `+briefingCols,
		briefingID, ownerID, status,
	))
	if isInvalidUUID(err) || errors.Is(err, pgx.ErrNoRows) {
		return Briefing{}, ErrNotFound
	}
	return b, err
}

func (s *PostgresStore) ensureLabOwned(ctx context.Context, ownerID, labID string) error {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM labs WHERE id = $1 AND owner_id = $2)`, labID, ownerID).Scan(&exists)
	if isInvalidUUID(err) || (err == nil && !exists) {
		return labs.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("checking lab ownership: %w", err)
	}
	return nil
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == invalidTextRepresentation
}

func detectScriptLang(quote, claim string) string {
	text := strings.TrimSpace(quote)
	if text == "" {
		text = claim
	}
	var letters, cyrillic, latin, cjk int
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		switch {
		case unicode.In(r, unicode.Cyrillic):
			cyrillic++
		case unicode.In(r, unicode.Latin):
			latin++
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
			cjk++
		}
	}
	if letters < 4 {
		return ""
	}
	if cyrillic*10 >= letters*3 && cyrillic >= cjk {
		return "ru"
	}
	if cjk*10 >= letters*3 {
		return "cjk"
	}
	if latin*2 >= letters {
		return "en"
	}
	return ""
}
