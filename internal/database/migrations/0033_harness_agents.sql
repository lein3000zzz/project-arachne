CREATE TABLE IF NOT EXISTS agent_drivers (
    id              uuid        PRIMARY KEY DEFAULT uuidv7(),
    owner_id        uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name            text        NOT NULL,
    kind            text        NOT NULL CHECK (kind IN (
        'http_openai',
        'http_anthropic',
        'http_xai',
        'http_ollama',
        'worker_acp',
        'worker_cli',
        'worker_exec',
        'external_mcp'
    )),
    provider        text        NOT NULL DEFAULT '',
    base_url        text        NOT NULL DEFAULT '',
    model           text        NOT NULL DEFAULT '',
    sealed_key      bytea,
    key_hint        text        NOT NULL DEFAULT '',
    shared          boolean     NOT NULL DEFAULT false,
    is_default      boolean     NOT NULL DEFAULT false,
    max_concurrency integer     NOT NULL DEFAULT 1,
    status          text        NOT NULL DEFAULT 'configured',
    last_seen_at    timestamptz,
    capabilities    jsonb       NOT NULL DEFAULT '{}'::jsonb,
    metadata        jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS agent_drivers_owner_updated_idx
    ON agent_drivers (owner_id, updated_at DESC);

CREATE INDEX IF NOT EXISTS agent_drivers_shared_idx
    ON agent_drivers (shared)
    WHERE shared = true;

CREATE TABLE IF NOT EXISTS harness_jobs (
    id             uuid        PRIMARY KEY DEFAULT uuidv7(),
    owner_id       uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    driver_id      uuid        NOT NULL REFERENCES agent_drivers(id) ON DELETE CASCADE,
    kind           text        NOT NULL DEFAULT 'chat_turn',
    status         text        NOT NULL DEFAULT 'queued' CHECK (status IN (
        'queued',
        'claimed',
        'running',
        'completed',
        'failed',
        'cancelled'
    )),
    payload        jsonb       NOT NULL DEFAULT '{}'::jsonb,
    result         jsonb,
    error          text        NOT NULL DEFAULT '',
    progress_stage text        NOT NULL DEFAULT '',
    claimed_by     text        NOT NULL DEFAULT '',
    lease_until    timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    started_at     timestamptz,
    finished_at    timestamptz
);

CREATE INDEX IF NOT EXISTS harness_jobs_driver_status_created_idx
    ON harness_jobs (driver_id, status, created_at ASC);

CREATE INDEX IF NOT EXISTS harness_jobs_owner_created_idx
    ON harness_jobs (owner_id, created_at DESC);

ALTER TABLE research_turns
    ADD COLUMN IF NOT EXISTS driver_id uuid REFERENCES agent_drivers(id) ON DELETE SET NULL;

ALTER TABLE research_turns
    ADD COLUMN IF NOT EXISTS driver_name text NOT NULL DEFAULT '';

ALTER TABLE research_turns
    ADD COLUMN IF NOT EXISTS epistemic_stamp jsonb NOT NULL DEFAULT '{}'::jsonb;
