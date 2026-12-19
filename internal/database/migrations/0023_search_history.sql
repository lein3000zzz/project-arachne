-- Per-user history of completed answers, web lookups, and searches with their
-- rendered snapshots for instant replay.
CREATE TABLE search_history (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id       uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    kind           text        NOT NULL CHECK (kind IN ('answer', 'web', 'search')),
    query          text        NOT NULL,
    lab_ids        uuid[]      NOT NULL DEFAULT '{}',
    mode           text        NOT NULL DEFAULT '',
    host           text        NOT NULL DEFAULT '',
    scope          text        NOT NULL DEFAULT '',
    answer_preview text        NOT NULL DEFAULT '',
    sources_count  int         NOT NULL DEFAULT 0,
    cited_count    int         NOT NULL DEFAULT 0,
    weak           boolean     NOT NULL DEFAULT false,
    abstain        boolean     NOT NULL DEFAULT false,
    result_json    jsonb,
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX search_history_owner_created_idx ON search_history (owner_id, created_at DESC);
