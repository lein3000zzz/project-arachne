CREATE TABLE IF NOT EXISTS theme_relations (
    parent_id  uuid NOT NULL REFERENCES labs(id) ON DELETE CASCADE,
    child_id   uuid NOT NULL REFERENCES labs(id) ON DELETE CASCADE,
    owner_id   uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    relation   text NOT NULL DEFAULT 'contains' CHECK (relation IN ('contains', 'related')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (parent_id, child_id),
    CHECK (parent_id <> child_id)
);
CREATE INDEX IF NOT EXISTS theme_relations_owner_parent_idx ON theme_relations (owner_id, parent_id);
CREATE INDEX IF NOT EXISTS theme_relations_owner_child_idx ON theme_relations (owner_id, child_id);

CREATE TABLE IF NOT EXISTS knowledge_concepts (
    id                uuid PRIMARY KEY DEFAULT uuidv7(),
    owner_id          uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    slug              text NOT NULL,
    title             text NOT NULL,
    kind              text NOT NULL DEFAULT 'concept' CHECK (kind IN ('concept', 'mechanism', 'question', 'thesis', 'user_note')),
    summary           text NOT NULL DEFAULT '',
    body_markdown     text NOT NULL DEFAULT '',
    authorship        text NOT NULL DEFAULT 'verified' CHECK (authorship IN ('verified', 'agent_verified', 'user_note')),
    epistemic_status  text NOT NULL DEFAULT 'consensus' CHECK (epistemic_status IN ('consensus', 'contested', 'thin', 'open', 'personal')),
    open_questions    jsonb NOT NULL DEFAULT '[]'::jsonb,
    tags              text[] NOT NULL DEFAULT '{}',
    source_urls       text[] NOT NULL DEFAULT '{}',
    fact_ids          uuid[] NOT NULL DEFAULT '{}',
    independent_texts int NOT NULL DEFAULT 0,
    contested         boolean NOT NULL DEFAULT false,
    driver_name       text NOT NULL DEFAULT '',
    model             text NOT NULL DEFAULT '',
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    UNIQUE (owner_id, slug)
);
CREATE INDEX IF NOT EXISTS knowledge_concepts_owner_updated_idx ON knowledge_concepts (owner_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS knowledge_concepts_owner_kind_idx ON knowledge_concepts (owner_id, kind);

CREATE TABLE IF NOT EXISTS knowledge_concept_topics (
    concept_id uuid NOT NULL REFERENCES knowledge_concepts(id) ON DELETE CASCADE,
    topic_id   uuid NOT NULL REFERENCES labs(id) ON DELETE CASCADE,
    PRIMARY KEY (concept_id, topic_id)
);
CREATE INDEX IF NOT EXISTS knowledge_concept_topics_topic_idx ON knowledge_concept_topics (topic_id);

CREATE TABLE IF NOT EXISTS knowledge_edges (
    id              uuid PRIMARY KEY DEFAULT uuidv7(),
    owner_id        uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    from_concept_id uuid NOT NULL REFERENCES knowledge_concepts(id) ON DELETE CASCADE,
    to_concept_id   uuid NOT NULL REFERENCES knowledge_concepts(id) ON DELETE CASCADE,
    relation        text NOT NULL CHECK (relation IN ('part_of', 'causes', 'enables', 'contrasts_with', 'refutes', 'depends_on', 'evolves_from', 'answers', 'relates_to')),
    rationale       text NOT NULL DEFAULT '',
    authorship      text NOT NULL DEFAULT 'verified' CHECK (authorship IN ('verified', 'agent_verified', 'user_note')),
    confidence      real NOT NULL DEFAULT 1.0,
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (from_concept_id, to_concept_id, relation),
    CHECK (from_concept_id <> to_concept_id)
);
CREATE INDEX IF NOT EXISTS knowledge_edges_owner_from_idx ON knowledge_edges (owner_id, from_concept_id);
CREATE INDEX IF NOT EXISTS knowledge_edges_owner_to_idx ON knowledge_edges (owner_id, to_concept_id);
