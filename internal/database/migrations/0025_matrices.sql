-- Quote-anchored evidence matrices comparing lab sources across user-defined
-- research columns.
CREATE TABLE lab_matrices (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    lab_id     uuid        NOT NULL REFERENCES labs (id) ON DELETE CASCADE,
    owner_id   uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    title      text        NOT NULL,
    prompt     text        NOT NULL DEFAULT '',
    columns    jsonb       NOT NULL DEFAULT '[]',
    rows       jsonb       NOT NULL DEFAULT '[]',
    status     text        NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'done', 'failed')),
    model      text        NOT NULL DEFAULT '',
    error      text        NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX lab_matrices_lab_created_idx ON lab_matrices (lab_id, created_at DESC);
