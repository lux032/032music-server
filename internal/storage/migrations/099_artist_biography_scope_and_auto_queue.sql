-- Add persisted scope to artist biography backfill runs (performers / credits / all)
-- and persistent async biography auto-fill queue for newly confirmed external identities.

ALTER TABLE artist_biography_backfill_runs
    ADD COLUMN scope TEXT NOT NULL DEFAULT 'performers' CHECK (scope IN ('performers', 'credits', 'all'));

CREATE TABLE artist_biography_auto_queue (
    artist_id INTEGER PRIMARY KEY REFERENCES artists(id) ON DELETE CASCADE,
    trigger_source TEXT NOT NULL DEFAULT 'auto_match',
    force_refresh INTEGER NOT NULL DEFAULT 0 CHECK (force_refresh IN (0, 1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'failed')),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_retry_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

CREATE INDEX idx_artist_biography_auto_queue_claim
    ON artist_biography_auto_queue(status, next_retry_at, created_at);
