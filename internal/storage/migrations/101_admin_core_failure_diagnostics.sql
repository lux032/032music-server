-- Admin core failure diagnostics: per-item error tracking for artist match and
-- enrichment durable runs, AI review failed-item table, current-state work
-- poster failure table (without poster_url), and composite offset indexes.

ALTER TABLE artist_match_run_items ADD COLUMN error TEXT NOT NULL DEFAULT '';
ALTER TABLE enrichment_run_items ADD COLUMN error TEXT NOT NULL DEFAULT '';
ALTER TABLE enrichment_run_items ADD COLUMN updated_at TEXT NOT NULL DEFAULT '';
ALTER TABLE scan_jobs ADD COLUMN is_release_group_rebuild INTEGER NOT NULL DEFAULT 0 CHECK (is_release_group_rebuild IN (0, 1));
UPDATE scan_jobs
   SET is_release_group_rebuild = 1
 WHERE id IN (SELECT scan_job_id FROM release_group_rebuild WHERE scan_job_id IS NOT NULL);

CREATE TABLE ai_review_run_items (
    id INTEGER PRIMARY KEY,
    run_id INTEGER NOT NULL REFERENCES ai_review_runs(id) ON DELETE CASCADE,
    target_kind TEXT NOT NULL,
    target_id INTEGER NOT NULL,
    error TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (run_id, target_kind, target_id)
) STRICT;

CREATE TABLE work_poster_failures (
    work_id INTEGER PRIMARY KEY REFERENCES works(id) ON DELETE CASCADE,
    work_title TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    failed_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

CREATE INDEX IF NOT EXISTS idx_artist_match_run_items_run_outcome_id
    ON artist_match_run_items(run_id, outcome, id);
CREATE INDEX IF NOT EXISTS idx_enrichment_run_items_run_outcome_id
    ON enrichment_run_items(run_id, outcome, id);
CREATE INDEX IF NOT EXISTS idx_artist_biography_backfill_items_run_outcome_id
    ON artist_biography_backfill_items(run_id, outcome, id);
CREATE INDEX IF NOT EXISTS idx_artist_image_backfill_items_run_outcome_id
    ON artist_image_backfill_items(run_id, outcome, id);
CREATE INDEX IF NOT EXISTS idx_artist_biography_auto_queue_status_updated
    ON artist_biography_auto_queue(status, updated_at, artist_id);
CREATE INDEX IF NOT EXISTS idx_artist_image_auto_queue_status_updated
    ON artist_image_auto_queue(status, updated_at, artist_id);
CREATE INDEX IF NOT EXISTS idx_ai_review_run_items_run_id
    ON ai_review_run_items(run_id, id);
CREATE INDEX IF NOT EXISTS idx_work_poster_failures_failed_at
    ON work_poster_failures(failed_at DESC, work_id);
CREATE INDEX IF NOT EXISTS idx_scan_errors_job
    ON scan_errors(scan_job_id, id);
