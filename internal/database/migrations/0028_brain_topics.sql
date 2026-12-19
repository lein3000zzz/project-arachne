ALTER TABLE labs ADD COLUMN IF NOT EXISTS slug text NOT NULL DEFAULT '';
ALTER TABLE labs ADD COLUMN IF NOT EXISTS intent_preset text NOT NULL DEFAULT 'default';
ALTER TABLE labs ADD COLUMN IF NOT EXISTS custom_intent text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS topic_pages (
    lab_id      uuid NOT NULL REFERENCES labs(id) ON DELETE CASCADE,
    page_url    text NOT NULL,
    assigned_by text NOT NULL DEFAULT 'user',
    confidence  double precision NOT NULL DEFAULT 1.0,
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (lab_id, page_url)
);
CREATE INDEX IF NOT EXISTS topic_pages_url_idx ON topic_pages (page_url);
