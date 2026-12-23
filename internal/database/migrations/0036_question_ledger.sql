-- Topics a thread is scoped to, beside its tags: a hidden bridge spans two.
-- A deleted topic stays listed: a thread scoped to it has nothing to answer
-- from, where one that forgot its scope would answer from everything.
CREATE TABLE IF NOT EXISTS research_thread_topics (
    thread_id uuid NOT NULL REFERENCES research_threads (id) ON DELETE CASCADE,
    topic_id  uuid NOT NULL,
    PRIMARY KEY (thread_id, topic_id)
);
CREATE INDEX IF NOT EXISTS research_thread_topics_topic_idx ON research_thread_topics (topic_id);

-- Questions their owner closed, by normalized text. Asked again after
-- resolved_at and failed, a question is open again; so is one whose accepted
-- answer was unlinked or deleted. 'open' is one they reopened: what answered it
-- before then no longer counts.
CREATE TABLE IF NOT EXISTS question_resolutions (
    owner_id     uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    question_key text        NOT NULL,
    question     text        NOT NULL,
    status       text        NOT NULL CHECK (status IN ('resolved', 'dismissed', 'open')),
    edge_id      uuid        REFERENCES knowledge_edges (id) ON DELETE CASCADE,
    concept_id   uuid        REFERENCES knowledge_concepts (id) ON DELETE CASCADE,
    turn_id      uuid        REFERENCES research_turns (id) ON DELETE SET NULL,
    -- Labs whose gap it dismissed, to show again should the answer be lost.
    hidden_in    uuid[]      NOT NULL DEFAULT '{}',
    resolved_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, question_key)
);

ALTER TABLE knowledge_edges DROP CONSTRAINT IF EXISTS knowledge_edges_relation_check;
ALTER TABLE knowledge_edges ADD CONSTRAINT knowledge_edges_relation_check
    CHECK (relation IN ('part_of', 'causes', 'enables', 'contrasts_with', 'refutes', 'depends_on', 'evolves_from', 'answers', 'relates_to', 'supports'));
