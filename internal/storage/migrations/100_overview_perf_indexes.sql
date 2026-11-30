-- Optimize dashboard and review-hub overview counts by indexing missing audio
-- files, pending artist alias candidates, and normalized tagged MBID lookups.
CREATE INDEX IF NOT EXISTS idx_audio_files_missing
    ON audio_files(id) WHERE status = 'missing';
CREATE INDEX IF NOT EXISTS idx_artist_alias_candidates_status
    ON artist_alias_candidates(status, id);
CREATE INDEX IF NOT EXISTS idx_file_artist_identity_mbid
    ON audio_file_artist_identities(LOWER(TRIM(mbid)), artist_id)
    WHERE status <> 'conflict' AND mbid <> '';
