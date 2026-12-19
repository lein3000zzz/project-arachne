ALTER TABLE labs
    ADD COLUMN IF NOT EXISTS watch_hours   INT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS watch_last_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS watch_next_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS labs_watch_next ON labs (watch_next_at) WHERE watch_hours > 0;
