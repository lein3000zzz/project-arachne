-- Who handed a claim in through the harness; NULL for facts the digester drew.
ALTER TABLE facts ADD COLUMN IF NOT EXISTS submitted_by uuid REFERENCES users (id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS facts_submitted_by ON facts (submitted_by) WHERE submitted_by IS NOT NULL;
