ALTER TABLE labs ADD COLUMN IF NOT EXISTS rejected_tags text[] NOT NULL DEFAULT '{}';

CREATE TABLE IF NOT EXISTS bookmarks (
    id         uuid PRIMARY KEY,
    owner_id   uuid NOT NULL,
    kind       text NOT NULL, -- 'topic' | 'source' | 'claim' | 'thread'
    target_id  text NOT NULL,
    title      text NOT NULL DEFAULT '',
    url        text NOT NULL DEFAULT '',
    note       text NOT NULL DEFAULT '',
    collection text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS bookmarks_owner_kind_target_idx
    ON bookmarks (owner_id, kind, target_id);
CREATE INDEX IF NOT EXISTS bookmarks_owner_created_idx
    ON bookmarks (owner_id, created_at DESC);
