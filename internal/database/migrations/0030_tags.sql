ALTER TABLE labs ADD COLUMN IF NOT EXISTS tags text[] NOT NULL DEFAULT '{}';

CREATE TABLE IF NOT EXISTS page_tags (
    owner_id   uuid NOT NULL,
    page_url   text NOT NULL,
    tag        text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, page_url, tag)
);
CREATE INDEX IF NOT EXISTS page_tags_owner_tag_idx ON page_tags (owner_id, tag);
