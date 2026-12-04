-- What was asked of each lab, and whether it could answer from its own pages.
-- The questions it could not are the lab's gaps, until asked again and answered.
CREATE TABLE lab_questions (
    lab_id    uuid        NOT NULL REFERENCES labs (id) ON DELETE CASCADE,
    question  text        NOT NULL,
    -- Why the lab fell short; empty when it answered.
    gap       text        NOT NULL,
    asked_at  timestamptz NOT NULL DEFAULT now(),
    dismissed boolean     NOT NULL DEFAULT false,
    PRIMARY KEY (lab_id, question)
);

CREATE INDEX lab_questions_gaps ON lab_questions (lab_id, asked_at DESC) WHERE gap <> '' AND NOT dismissed;
