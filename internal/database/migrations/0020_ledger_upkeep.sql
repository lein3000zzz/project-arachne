-- Lab pages the digester could not digest as reviewed - no chunks in the
-- index, or chunks older than the review - so they wait at the back instead
-- of filling every sweep. Tried again once the hold lapses or the page is
-- reviewed anew.
CREATE TABLE fact_skips (
    url         text        PRIMARY KEY,
    review_hash text        NOT NULL,
    reason      text        NOT NULL,
    skipped_at  timestamptz NOT NULL DEFAULT now()
);

-- How far relating a lab's facts got: every pair with a fact up to this id
-- has been asked about, by facts embedded with this model.
ALTER TABLE fact_lab_state ADD COLUMN related_upto text NOT NULL DEFAULT '';
ALTER TABLE fact_lab_state ADD COLUMN embed_model text NOT NULL DEFAULT '';

-- A cited page's length as first checked: a new version far shorter is more
-- likely a broken fetch than a page that dropped the claim's words.
ALTER TABLE artifact_checks ADD COLUMN chars integer NOT NULL DEFAULT 0;

-- When a page or file says it was published: shown to the model beside what
-- it reads, so an old page is not taken for the current state of things.
ALTER TABLE pages ADD COLUMN published_at timestamptz;
