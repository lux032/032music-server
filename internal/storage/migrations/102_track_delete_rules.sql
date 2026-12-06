-- Single-track delete rules survive rescans without touching audio files on
-- disk. Each removed track records its (library_id, relative_path) rows here
-- so the scanner skips them in O(1) before metadata/probe work and ImportTrack
-- enforces the rule as a transactional fallback.
CREATE TABLE track_delete_rules (
    library_id INTEGER NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
    relative_path TEXT NOT NULL,
    track_title TEXT NOT NULL DEFAULT '',
    album_title TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (library_id, relative_path)
) STRICT;
