-- Fallback URLs for papers (OA landing page, publisher landing page, DOI)
-- and a guard so JS-rendered retry for empty web pages runs at most once.
ALTER TABLE works
    ADD COLUMN IF NOT EXISTS alt_urls       text[]  NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS rendered_retry boolean NOT NULL DEFAULT false;
