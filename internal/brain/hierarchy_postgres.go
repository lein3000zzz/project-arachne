package brain

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type mergeTx interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

const workCollisionCTE = `
	WITH work_map AS (
		SELECT DISTINCT ON (src.id) src.id AS src_id, dst.id AS dst_id
		FROM works src
		JOIN works dst ON dst.lab_id = $1 AND (
			dst.url = src.url
			OR (src.doi <> '' AND dst.doi = src.doi)
			OR (src.openalex_id <> '' AND dst.openalex_id = src.openalex_id)
		)
		WHERE src.lab_id = $2
		ORDER BY src.id, (dst.url = src.url) DESC, (src.doi <> '' AND dst.doi = src.doi) DESC, dst.id ASC
	)`

var _ HierarchyStore = (*PostgresStore)(nil)

func scanThemeRelation(row pgx.CollectableRow) (ThemeRelation, error) {
	var (
		rel         ThemeRelation
		rawParentID string
		rawChildID  string
	)
	if err := row.Scan(&rawParentID, &rawChildID, &rel.Relation, &rel.CreatedAt); err != nil {
		return ThemeRelation{}, err
	}

	var err error
	if rel.ParentID, err = uuid.Parse(rawParentID); err != nil {
		return ThemeRelation{}, err
	}
	if rel.ChildID, err = uuid.Parse(rawChildID); err != nil {
		return ThemeRelation{}, err
	}

	return rel, nil
}

func (s *PostgresStore) ListThemeRelations(ctx context.Context, ownerID string) ([]ThemeRelation, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT parent_id::text, child_id::text, relation, created_at
		FROM theme_relations
		WHERE owner_id = $1
		ORDER BY created_at ASC, parent_id ASC, child_id ASC`, ownerID)
	if isInvalidUUID(err) {
		return []ThemeRelation{}, nil
	}
	if err != nil {
		return nil, err
	}

	rels, err := pgx.CollectRows(rows, scanThemeRelation)
	if err != nil {
		return nil, err
	}
	if rels == nil {
		return []ThemeRelation{}, nil
	}

	return rels, nil
}

func (s *PostgresStore) UpsertThemeRelation(ctx context.Context, ownerID string, parentID, childID uuid.UUID, relation string) error {
	rel, err := NormalizeRelation(relation)
	if err != nil {
		return err
	}
	if parentID == uuid.Nil || childID == uuid.Nil {
		return fmt.Errorf("%w: parent_id and child_id are required", ErrInvalid)
	}
	if parentID == childID {
		if rel == RelationContains {
			return ErrCycle
		}
		return fmt.Errorf("%w: parent_id and child_id must differ", ErrInvalid)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var ownedCount int
	err = tx.QueryRow(ctx, `
		SELECT count(*)::int
		FROM labs
		WHERE owner_id = $1 AND id IN ($2, $3)`,
		ownerID, parentID.String(), childID.String()).Scan(&ownedCount)
	if isInvalidUUID(err) || (err == nil && ownedCount != 2) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	if rel == RelationContains {
		rows, err := tx.Query(ctx, `
			SELECT parent_id::text, child_id::text, relation, created_at
			FROM theme_relations
			WHERE owner_id = $1 AND relation = 'contains'
			FOR UPDATE`, ownerID)
		if err != nil {
			return err
		}
		existing, err := pgx.CollectRows(rows, scanThemeRelation)
		if err != nil {
			return err
		}
		if WouldCreateCycle(existing, parentID, childID) {
			return ErrCycle
		}
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO theme_relations (parent_id, child_id, owner_id, relation)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (parent_id, child_id) DO UPDATE
		SET relation = EXCLUDED.relation
		WHERE theme_relations.owner_id = EXCLUDED.owner_id`,
		parentID.String(), childID.String(), ownerID, rel)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (s *PostgresStore) DeleteThemeRelation(ctx context.Context, ownerID string, parentID, childID uuid.UUID) error {
	if parentID == uuid.Nil || childID == uuid.Nil {
		return fmt.Errorf("%w: parent_id and child_id are required", ErrInvalid)
	}

	var ownedCount int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*)::int
		FROM labs
		WHERE owner_id = $1 AND id IN ($2, $3)`,
		ownerID, parentID.String(), childID.String()).Scan(&ownedCount)
	if isInvalidUUID(err) || (err == nil && ownedCount == 0) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	_, err = s.pool.Exec(ctx, `
		DELETE FROM theme_relations
		WHERE owner_id = $1 AND parent_id = $2 AND child_id = $3`,
		ownerID, parentID.String(), childID.String())
	if isInvalidUUID(err) {
		return ErrNotFound
	}

	return err
}

func (s *PostgresStore) SharedSourceCounts(ctx context.Context, ownerID string, topicID uuid.UUID) (map[uuid.UUID]int, error) {
	if topicID == uuid.Nil {
		return nil, fmt.Errorf("%w: topic_id is required", ErrInvalid)
	}

	var owned bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM labs WHERE id = $1 AND owner_id = $2)`,
		topicID.String(), ownerID).Scan(&owned)
	if isInvalidUUID(err) || (err == nil && !owned) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		WITH user_labs AS (
			SELECT id FROM labs WHERE owner_id = $1
		),
		lab_urls AS (
			SELECT s.lab_id, p.url
			FROM user_labs ul
			JOIN sources s ON s.lab_id = ul.id
			JOIN source_pages sp ON sp.source_id = s.id
			JOIN pages p ON p.id = sp.page_id
			WHERE p.status BETWEEN 200 AND 299
			UNION
			SELECT s.lab_id, s.url
			FROM user_labs ul
			JOIN sources s ON s.lab_id = ul.id
			WHERE s.url <> ''
			UNION
			SELECT tp.lab_id, tp.page_url AS url
			FROM user_labs ul
			JOIN topic_pages tp ON tp.lab_id = ul.id
		),
		target_urls AS (
			SELECT url FROM lab_urls WHERE lab_id = $2
		)
		SELECT lu.lab_id::text, count(DISTINCT lu.url)::int
		FROM lab_urls lu
		JOIN target_urls tu ON tu.url = lu.url
		WHERE lu.lab_id <> $2
		GROUP BY lu.lab_id`,
		ownerID, topicID.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uuid.UUID]int)
	for rows.Next() {
		var (
			rawID string
			count int
		)
		if err := rows.Scan(&rawID, &count); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(rawID)
		if err != nil {
			return nil, err
		}
		out[id] = count
	}

	return out, rows.Err()
}

func (s *PostgresStore) MergeThemes(ctx context.Context, ownerID string, targetID, sourceID uuid.UUID) (MergeResult, error) {
	if targetID == uuid.Nil || sourceID == uuid.Nil {
		return MergeResult{}, fmt.Errorf("%w: target_id and source_id are required", ErrInvalid)
	}
	if targetID == sourceID {
		return MergeResult{}, fmt.Errorf("%w: cannot merge a theme into itself", ErrInvalid)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return MergeResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	res, err := mergeThemesTx(ctx, tx, ownerID, targetID, sourceID)
	if err != nil {
		return MergeResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return MergeResult{}, err
	}

	return res, nil
}

func mergeThemesTx(ctx context.Context, tx mergeTx, ownerID string, targetID, sourceID uuid.UUID) (MergeResult, error) {
	targetStr := targetID.String()
	sourceStr := sourceID.String()

	// Lock both labs in deterministic id order to prevent deadlocks.
	labRows, err := tx.Query(ctx, `
		SELECT id::text, name, coalesce(tags, '{}'), coalesce(rejected_tags, '{}')
		FROM labs
		WHERE owner_id = $1 AND id IN ($2, $3)
		ORDER BY id
		FOR UPDATE`,
		ownerID, targetStr, sourceStr)
	if isInvalidUUID(err) {
		return MergeResult{}, ErrNotFound
	}
	if err != nil {
		return MergeResult{}, err
	}

	var (
		foundTarget    bool
		foundSource    bool
		targetName     string
		sourceName     string
		targetTags     []string
		targetRejected []string
		sourceTags     []string
		sourceRejected []string
	)
	for labRows.Next() {
		var (
			rawID    string
			name     string
			tags     []string
			rejected []string
		)
		if err := labRows.Scan(&rawID, &name, &tags, &rejected); err != nil {
			labRows.Close()
			return MergeResult{}, err
		}
		id, err := uuid.Parse(rawID)
		if err != nil {
			labRows.Close()
			return MergeResult{}, err
		}
		switch id {
		case targetID:
			foundTarget = true
			targetName = name
			targetTags = tags
			targetRejected = rejected
		case sourceID:
			foundSource = true
			sourceName = name
			sourceTags = tags
			sourceRejected = rejected
		}
	}
	if err := labRows.Err(); err != nil {
		return MergeResult{}, err
	}
	if !foundTarget || !foundSource {
		return MergeResult{}, ErrNotFound
	}

	// Reparent lab_subtopics, remapping references on lower(name) collisions first.
	if _, err := tx.Exec(ctx, `
		UPDATE works w
		SET subtopic_id = dst.id
		FROM lab_subtopics src
		JOIN lab_subtopics dst ON dst.lab_id = $1 AND lower(dst.name) = lower(src.name)
		WHERE src.lab_id = $2 AND w.subtopic_id = src.id`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE research_runs rr
		SET focus_subtopic = dst.id
		FROM lab_subtopics src
		JOIN lab_subtopics dst ON dst.lab_id = $1 AND lower(dst.name) = lower(src.name)
		WHERE src.lab_id = $2 AND rr.focus_subtopic = src.id`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE lab_subtopics src
		SET lab_id = $1,
		    position = src.position + base.off
		FROM (SELECT coalesce(max(position) + 1, 0) AS off FROM lab_subtopics WHERE lab_id = $1) base
		WHERE src.lab_id = $2
		  AND NOT EXISTS (
			  SELECT 1 FROM lab_subtopics dst
			  WHERE dst.lab_id = $1 AND lower(dst.name) = lower(src.name)
		  )`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	// Reparent gatherings while respecting the single-running-per-lab partial unique index.
	if _, err := tx.Exec(ctx, `
		UPDATE gatherings
		SET status = 'failed',
		    error = CASE WHEN error = '' THEN 'superseded by theme merge' ELSE error END,
		    finished_at = coalesce(finished_at, now())
		WHERE lab_id = $2
		  AND status = 'running'
		  AND EXISTS (SELECT 1 FROM gatherings WHERE lab_id = $1 AND status = 'running')`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE gatherings
		SET lab_id = $1
		WHERE lab_id = $2`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	// Preserve source_pages, crawl runs, and work source links for URLs already present in target.
	if _, err := tx.Exec(ctx, `
		INSERT INTO source_pages (source_id, page_id, added_at)
		SELECT dst.id, sp.page_id, sp.added_at
		FROM sources src
		JOIN sources dst ON dst.lab_id = $1 AND dst.url = src.url
		JOIN source_pages sp ON sp.source_id = src.id
		WHERE src.lab_id = $2
		ON CONFLICT (source_id, page_id) DO NOTHING`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE runs r
		SET source_id = dst.id
		FROM sources src
		JOIN sources dst ON dst.lab_id = $1 AND dst.url = src.url
		WHERE src.lab_id = $2 AND r.source_id = src.id`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE works w
		SET source_id = dst.id
		FROM sources src
		JOIN sources dst ON dst.lab_id = $1 AND dst.url = src.url
		WHERE src.lab_id = $2 AND w.source_id = src.id`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	// Move non-overlapping sources intact so their source_pages and metadata survive.
	srcTag, err := tx.Exec(ctx, `
		UPDATE sources src
		SET lab_id = $1
		WHERE src.lab_id = $2
		  AND NOT EXISTS (
			  SELECT 1 FROM sources dst
			  WHERE dst.lab_id = $1 AND dst.url = src.url
		  )`,
		targetStr, sourceStr)
	if err != nil {
		return MergeResult{}, err
	}
	movedSources := int(srcTag.RowsAffected())

	// Remap works collisions (url, non-empty doi, non-empty openalex_id) before moving remaining works.
	if _, err := tx.Exec(ctx, workCollisionCTE+`
		UPDATE research_runs rr
		SET focus_work = m.dst_id
		FROM work_map m
		WHERE rr.focus_work = m.src_id`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, workCollisionCTE+`
		INSERT INTO work_finds (work_id, channel, query, via_work, run_id, round, found_at)
		SELECT
			coalesce(mw.dst_id, wf.work_id),
			wf.channel,
			wf.query,
			coalesce(mv.dst_id, wf.via_work),
			wf.run_id,
			wf.round,
			wf.found_at
		FROM work_finds wf
		LEFT JOIN work_map mw ON mw.src_id = wf.work_id
		LEFT JOIN work_map mv ON mv.src_id = wf.via_work
		WHERE mw.src_id IS NOT NULL OR mv.src_id IS NOT NULL
		ON CONFLICT DO NOTHING`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, workCollisionCTE+`
		UPDATE work_links wl
		SET lab_id = $1
		WHERE wl.lab_id = $2
		  AND NOT EXISTS (SELECT 1 FROM work_map m WHERE m.src_id = wl.from_work)
		  AND NOT EXISTS (SELECT 1 FROM work_map m WHERE m.src_id = wl.to_work)`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, workCollisionCTE+`
		INSERT INTO work_links (lab_id, from_work, to_work)
		SELECT $1,
		       coalesce(mf.dst_id, wl.from_work),
		       coalesce(mt.dst_id, wl.to_work)
		FROM work_links wl
		LEFT JOIN work_map mf ON mf.src_id = wl.from_work
		LEFT JOIN work_map mt ON mt.src_id = wl.to_work
		WHERE wl.lab_id = $2
		  AND (mf.src_id IS NOT NULL OR mt.src_id IS NOT NULL)
		  AND coalesce(mf.dst_id, wl.from_work) <> coalesce(mt.dst_id, wl.to_work)
		ON CONFLICT (from_work, to_work) DO NOTHING`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE works src
		SET lab_id = $1
		WHERE src.lab_id = $2
		  AND NOT EXISTS (
			  SELECT 1 FROM works dst
			  WHERE dst.lab_id = $1 AND (
				  dst.url = src.url
				  OR (src.doi <> '' AND dst.doi = src.doi)
				  OR (src.openalex_id <> '' AND dst.openalex_id = src.openalex_id)
			  )
		  )`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	// Reparent research_runs while respecting the single-running-per-lab partial unique index.
	if _, err := tx.Exec(ctx, `
		UPDATE research_runs
		SET status = 'failed',
		    stopped = CASE WHEN stopped = '' THEN 'interrupted' ELSE stopped END,
		    error = CASE WHEN error = '' THEN 'superseded by theme merge' ELSE error END,
		    finished_at = coalesce(finished_at, now())
		WHERE lab_id = $2
		  AND status = 'running'
		  AND EXISTS (SELECT 1 FROM research_runs WHERE lab_id = $1 AND status = 'running')`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE research_runs
		SET lab_id = $1
		WHERE lab_id = $2`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE lab_hypotheses
		SET lab_id = $1, updated_at = now()
		WHERE owner_id = $3 AND lab_id = $2`,
		targetStr, sourceStr, ownerID); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE lab_matrices
		SET lab_id = $1, updated_at = now()
		WHERE owner_id = $3 AND lab_id = $2`,
		targetStr, sourceStr, ownerID); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO lab_questions (lab_id, question, gap, asked_at, dismissed)
		SELECT $1, question, gap, asked_at, dismissed
		FROM lab_questions
		WHERE lab_id = $2
		ON CONFLICT (lab_id, question) DO NOTHING`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	// The gaps moved are still to be shown again should their answer be lost.
	if _, err := tx.Exec(ctx, `
		UPDATE question_resolutions
		SET hidden_in = ARRAY(SELECT DISTINCT unnest(array_replace(hidden_in, $2::uuid, $1::uuid)))
		WHERE owner_id = $3 AND $2::uuid = ANY(hidden_in)`,
		targetStr, sourceStr, ownerID); err != nil {
		return MergeResult{}, err
	}

	// Reset target's relation watermark so merged facts are compared against target's existing facts.
	if _, err := tx.Exec(ctx, `DELETE FROM fact_lab_state WHERE lab_id = $1`, targetStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE topic_entries
		SET lab_id = $1,
		    title = CASE WHEN $3 <> '' THEN $3 ELSE title END
		WHERE lab_id = $2
		  AND NOT EXISTS (SELECT 1 FROM topic_entries WHERE lab_id = $1)`,
		targetStr, sourceStr, targetName); err != nil {
		return MergeResult{}, err
	}

	pagesTag, err := tx.Exec(ctx, `
		INSERT INTO topic_pages (lab_id, page_url, assigned_by, confidence, created_at)
		SELECT $1, page_url, assigned_by, confidence, created_at
		FROM topic_pages
		WHERE lab_id = $2
		ON CONFLICT (lab_id, page_url) DO NOTHING`,
		targetStr, sourceStr)
	if err != nil {
		return MergeResult{}, err
	}
	movedPages := int(pagesTag.RowsAffected())

	conceptsTag, err := tx.Exec(ctx, `
		INSERT INTO knowledge_concept_topics (concept_id, topic_id)
		SELECT concept_id, $1
		FROM knowledge_concept_topics
		WHERE topic_id = $2
		ON CONFLICT (concept_id, topic_id) DO NOTHING`,
		targetStr, sourceStr)
	if err != nil {
		return MergeResult{}, err
	}
	movedConcepts := int(conceptsTag.RowsAffected())

	threadsTag, err := tx.Exec(ctx, `
		UPDATE research_threads
		SET topic_id = $1, updated_at = now()
		WHERE owner_id = $3 AND topic_id = $2`,
		targetStr, sourceStr, ownerID)
	if err != nil {
		return MergeResult{}, err
	}
	movedThreads := int(threadsTag.RowsAffected())

	if _, err := tx.Exec(ctx, `
		INSERT INTO research_thread_topics (thread_id, topic_id)
		SELECT thread_id, $1
		FROM research_thread_topics
		WHERE topic_id = $2
		ON CONFLICT (thread_id, topic_id) DO NOTHING`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM research_thread_topics WHERE topic_id = $1`, sourceStr); err != nil {
		return MergeResult{}, err
	}

	// Drop obsolete cross-topic bridge briefings between target and source, plus any
	// source briefings whose rewritten dedupe_key would collide on (owner_id, dedupe_key).
	// Two source briefings may collide with each other: the lowest id stays.
	if _, err := tx.Exec(ctx, `
		DELETE FROM agent_briefings
		WHERE owner_id = $1
		  AND kind = 'cross_topic_bridge'
		  AND dedupe_key IN ($2, $3)`,
		ownerID,
		"cross_topic_bridge:"+targetStr+":"+sourceStr,
		"cross_topic_bridge:"+sourceStr+":"+targetStr); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM agent_briefings b
		WHERE b.owner_id = $3
		  AND b.lab_id = $2::uuid
		  AND b.dedupe_key <> ''
		  AND EXISTS (
			  SELECT 1 FROM agent_briefings existing
			  WHERE existing.owner_id = $3
			    AND existing.id <> b.id
			    AND (
					(existing.lab_id IS DISTINCT FROM $2::uuid
						AND existing.dedupe_key = replace(b.dedupe_key, ($2::uuid)::text, ($1::uuid)::text))
					OR (existing.lab_id = $2::uuid
						AND existing.id < b.id
						AND replace(existing.dedupe_key, ($2::uuid)::text, ($1::uuid)::text) = replace(b.dedupe_key, ($2::uuid)::text, ($1::uuid)::text))
				)
		  )`,
		targetStr, sourceStr, ownerID); err != nil {
		return MergeResult{}, err
	}

	// Counter-evidence quotes a claim and the pages found on it: the topic is named
	// in its prompt alone, after the claim.
	if _, err := tx.Exec(ctx, `
		UPDATE agent_briefings
		SET lab_id = $1::uuid,
		    title = CASE WHEN $4 <> '' AND $5 <> '' AND kind <> 'counter_evidence' THEN replace(title, $4, $5) ELSE title END,
		    body = CASE WHEN $4 <> '' AND $5 <> '' AND kind <> 'counter_evidence' THEN replace(body, $4, $5) ELSE body END,
		    action_prompt = CASE WHEN $4 = '' OR $5 = '' THEN action_prompt
		                         WHEN kind = 'counter_evidence' THEN replace(action_prompt, '" holds in ' || $4 || '.', '" holds in ' || $5 || '.')
		                         ELSE replace(action_prompt, $4, $5) END,
		    dedupe_key = CASE WHEN dedupe_key <> '' THEN replace(dedupe_key, ($2::uuid)::text, ($1::uuid)::text) ELSE '' END
		WHERE owner_id = $3 AND lab_id = $2::uuid`,
		targetStr, sourceStr, ownerID, sourceName, targetName); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE agent_missions
		SET lab_id = $1
		WHERE owner_id = $3 AND lab_id = $2`,
		targetStr, sourceStr, ownerID); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE artifacts
		SET lab_id = $1
		WHERE lab_id = $2`,
		targetStr, sourceStr); err != nil {
		return MergeResult{}, err
	}

	// Avoid hitting bookmarks_owner_kind_target_idx when target is already bookmarked.
	if _, err := tx.Exec(ctx, `
		DELETE FROM bookmarks
		WHERE owner_id = $3
		  AND kind = 'topic'
		  AND target_id = $2::text
		  AND EXISTS (
			  SELECT 1 FROM bookmarks b2
			  WHERE b2.owner_id = $3 AND b2.kind = 'topic' AND b2.target_id = $1::text
		  )`,
		targetStr, sourceStr, ownerID); err != nil {
		return MergeResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE bookmarks
		SET target_id = $1::text
		WHERE owner_id = $3 AND kind = 'topic' AND target_id = $2::text`,
		targetStr, sourceStr, ownerID); err != nil {
		return MergeResult{}, err
	}

	if err := reparentThemeRelationsTx(ctx, tx, ownerID, targetID, sourceID); err != nil {
		return MergeResult{}, err
	}

	mergedTags := NormalizeTags(append(targetTags, sourceTags...))
	if mergedTags == nil {
		mergedTags = []string{}
	}
	mergedRejected := NormalizeTags(append(targetRejected, sourceRejected...))
	if mergedRejected == nil {
		mergedRejected = []string{}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE labs
		SET tags = $3, rejected_tags = $4, updated_at = now()
		WHERE id = $1 AND owner_id = $2`,
		targetStr, ownerID, mergedTags, mergedRejected); err != nil {
		return MergeResult{}, err
	}

	delTag, err := tx.Exec(ctx, `DELETE FROM labs WHERE id = $1 AND owner_id = $2`, sourceStr, ownerID)
	if err != nil {
		return MergeResult{}, err
	}
	if delTag.RowsAffected() == 0 {
		return MergeResult{}, errors.New("source topic disappeared during merge")
	}

	return MergeResult{
		TargetID:       targetID,
		MergedSourceID: sourceID,
		TargetName:     targetName,
		MovedSources:   movedSources,
		MovedPages:     movedPages,
		MovedThreads:   movedThreads,
		MovedConcepts:  movedConcepts,
		Tags:           mergedTags,
	}, nil
}

func reparentThemeRelationsTx(ctx context.Context, tx mergeTx, ownerID string, targetID, sourceID uuid.UUID) error {
	rows, err := tx.Query(ctx, `
		SELECT parent_id::text, child_id::text, relation, created_at
		FROM theme_relations
		WHERE owner_id = $1
		FOR UPDATE`, ownerID)
	if err != nil {
		return err
	}
	allRels, err := pgx.CollectRows(rows, scanThemeRelation)
	if err != nil {
		return err
	}

	kept := make([]ThemeRelation, 0, len(allRels))
	touching := make([]ThemeRelation, 0)
	keptPairs := make(map[[2]uuid.UUID]struct{}, len(allRels))

	for _, rel := range allRels {
		if rel.ParentID == sourceID || rel.ChildID == sourceID {
			touching = append(touching, rel)
			continue
		}
		kept = append(kept, rel)
		keptPairs[[2]uuid.UUID{rel.ParentID, rel.ChildID}] = struct{}{}
	}

	if len(touching) == 0 {
		return nil
	}

	if _, err := tx.Exec(ctx, `
		DELETE FROM theme_relations
		WHERE owner_id = $1 AND (parent_id = $2 OR child_id = $2)`,
		ownerID, sourceID.String()); err != nil {
		return err
	}

	for _, rel := range touching {
		newParent := rel.ParentID
		newChild := rel.ChildID
		if newParent == sourceID {
			newParent = targetID
		}
		if newChild == sourceID {
			newChild = targetID
		}
		if newParent == newChild {
			continue
		}
		pair := [2]uuid.UUID{newParent, newChild}
		if _, dup := keptPairs[pair]; dup {
			continue
		}
		if isContainsRelation(rel.Relation) && WouldCreateCycle(kept, newParent, newChild) {
			continue
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO theme_relations (parent_id, child_id, owner_id, relation)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (parent_id, child_id) DO NOTHING`,
			newParent.String(), newChild.String(), ownerID, rel.Relation); err != nil {
			return err
		}
		keptPairs[pair] = struct{}{}
		kept = append(kept, ThemeRelation{
			ParentID:  newParent,
			ChildID:   newChild,
			Relation:  rel.Relation,
			CreatedAt: rel.CreatedAt,
		})
	}

	return nil
}
