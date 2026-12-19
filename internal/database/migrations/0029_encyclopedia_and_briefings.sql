-- Living Encyclopedia entries, proactive agent briefings, and parallel topic
-- agent missions.

ALTER TABLE labs
    ADD COLUMN IF NOT EXISTS intent_preset text NOT NULL DEFAULT 'default',
    ADD COLUMN IF NOT EXISTS custom_intent text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS topic_entries (
    lab_id         uuid        PRIMARY KEY REFERENCES labs(id) ON DELETE CASCADE,
    title          text        NOT NULL DEFAULT '',
    summary        text        NOT NULL DEFAULT '',
    body_markdown  text        NOT NULL DEFAULT '',
    frontier_json  jsonb       NOT NULL DEFAULT '[]'::jsonb,
    conflicts_json jsonb       NOT NULL DEFAULT '[]'::jsonb,
    wikilinks      text[]      NOT NULL DEFAULT '{}',
    version        int         NOT NULL DEFAULT 1,
    updated_at     timestamptz NOT NULL DEFAULT now(),
    updated_by     text        NOT NULL DEFAULT 'deterministic'
);

CREATE TABLE IF NOT EXISTS agent_briefings (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id      uuid        NOT NULL,
    lab_id        uuid        REFERENCES labs(id) ON DELETE CASCADE,
    kind          text        NOT NULL,
    severity      text        NOT NULL DEFAULT 'info',
    title         text        NOT NULL,
    body          text        NOT NULL,
    action_prompt text        NOT NULL DEFAULT '',
    status        text        NOT NULL DEFAULT 'unread',
    dedupe_key    text        NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS agent_briefings_owner_status_created_idx
    ON agent_briefings (owner_id, status, created_at DESC);

CREATE UNIQUE INDEX IF NOT EXISTS agent_briefings_owner_dedupe_uidx
    ON agent_briefings (owner_id, dedupe_key)
    WHERE dedupe_key <> '';

CREATE TABLE IF NOT EXISTS agent_missions (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id      uuid        NOT NULL,
    lab_id        uuid        NOT NULL REFERENCES labs(id) ON DELETE CASCADE,
    intent_preset text        NOT NULL DEFAULT 'default',
    custom_intent text        NOT NULL DEFAULT '',
    instruction   text        NOT NULL DEFAULT '',
    status        text        NOT NULL DEFAULT 'running',
    steps_json    jsonb       NOT NULL DEFAULT '[]'::jsonb,
    summary       text        NOT NULL DEFAULT '',
    error         text        NOT NULL DEFAULT '',
    started_at    timestamptz NOT NULL DEFAULT now(),
    finished_at   timestamptz
);

CREATE INDEX IF NOT EXISTS agent_missions_lab_started_idx
    ON agent_missions (lab_id, started_at DESC);
