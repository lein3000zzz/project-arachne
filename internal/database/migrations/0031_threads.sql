CREATE TABLE IF NOT EXISTS research_threads (
    id           uuid PRIMARY KEY,
    owner_id     uuid NOT NULL,
    title        text NOT NULL DEFAULT '',
    include_tags text[] NOT NULL DEFAULT '{}',
    exclude_tags text[] NOT NULL DEFAULT '{}',
    match_mode   text NOT NULL DEFAULT 'any',
    topic_id     uuid REFERENCES labs(id) ON DELETE SET NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS research_threads_owner_updated_idx
    ON research_threads (owner_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS research_turns (
    id                 uuid PRIMARY KEY,
    thread_id          uuid NOT NULL REFERENCES research_threads(id) ON DELETE CASCADE,
    seq                int NOT NULL,
    kind               text NOT NULL DEFAULT 'answer', -- 'answer' | 'web_fetch' | 'counter' | 'search'
    question           text NOT NULL,
    resolved_query     text NOT NULL DEFAULT '',
    routed_mode        text NOT NULL DEFAULT 'answer', -- 'answer' | 'decompose' | 'search'
    answer_text        text NOT NULL DEFAULT '',
    weak               boolean NOT NULL DEFAULT false,
    abstained          boolean NOT NULL DEFAULT false,
    needs_web_lookup   boolean NOT NULL DEFAULT false,
    suggested_tags     text[] NOT NULL DEFAULT '{}',
    sources_json       jsonb NOT NULL DEFAULT '[]'::jsonb,
    verification_json  jsonb NOT NULL DEFAULT '{}'::jsonb,
    conflicts_json     jsonb NOT NULL DEFAULT '[]'::jsonb,
    hops_json          jsonb NOT NULL DEFAULT '[]'::jsonb,
    counter_json       jsonb NOT NULL DEFAULT '[]'::jsonb,
    compare_json       jsonb NOT NULL DEFAULT '{}'::jsonb,
    scope_summary      text NOT NULL DEFAULT '',
    model              text NOT NULL DEFAULT '',
    duration_ms        bigint NOT NULL DEFAULT 0,
    created_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (thread_id, seq)
);
CREATE INDEX IF NOT EXISTS research_turns_thread_seq_idx
    ON research_turns (thread_id, seq ASC);
