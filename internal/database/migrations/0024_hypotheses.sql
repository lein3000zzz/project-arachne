CREATE TABLE lab_hypotheses (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    lab_id       uuid        NOT NULL REFERENCES labs (id) ON DELETE CASCADE,
    owner_id     uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    statement    text        NOT NULL,
    notes        text        NOT NULL DEFAULT '',
    status       text        NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'supported', 'challenged', 'inconclusive', 'refuted')),
    dossier_json jsonb,
    evaluated_at timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX lab_hypotheses_lab_created_idx ON lab_hypotheses (lab_id, created_at DESC);
