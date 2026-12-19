ALTER TABLE labs
    ADD COLUMN IF NOT EXISTS protocol jsonb NOT NULL DEFAULT '{}'::jsonb;
