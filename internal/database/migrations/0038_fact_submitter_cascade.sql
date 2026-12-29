-- A claim goes with the user who submitted it. SET NULL would leave it looking
-- like a fact the digester drew, which everyone with the page reads.
DO $$
DECLARE
    fk name;
BEGIN
    FOR fk IN
        SELECT c.conname
        FROM pg_constraint c
        JOIN pg_attribute a ON a.attrelid = c.conrelid AND c.conkey = ARRAY[a.attnum]
        WHERE c.conrelid = 'facts'::regclass AND c.contype = 'f' AND a.attname = 'submitted_by'
    LOOP
        EXECUTE format('ALTER TABLE facts DROP CONSTRAINT %I', fk);
    END LOOP;

    ALTER TABLE facts ADD CONSTRAINT facts_submitted_by_fkey
        FOREIGN KEY (submitted_by) REFERENCES users (id) ON DELETE CASCADE;
END $$;
