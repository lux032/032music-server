package storage

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMigration101UpgradePreservesDataAndConstraints(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "migration101.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	// Upgrade to version 100 first and populate existing tables before applying 101.
	if err = s.MigrateUpTo(ctx, 100); err != nil {
		t.Fatalf("migrate up to 100: %v", err)
	}

	if _, err = s.db.ExecContext(ctx, `INSERT INTO libraries(id,name,root_path) VALUES(1,'Music','/music')`); err != nil {
		t.Fatalf("seed library: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artists(id,display_name,sort_name,identity_key) VALUES(1,'澤野弘之','sawano hiroyuki','sawano hiroyuki')`); err != nil {
		t.Fatalf("seed artist: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO works(id,title,normalized_title,type,year) VALUES(10,'進撃の巨人','進撃の巨人','anime',2013)`); err != nil {
		t.Fatalf("seed work: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artist_match_runs(id,status,total_artists,processed_artists,failed_artists,durable_version) VALUES(1,'completed',1,1,1,1)`); err != nil {
		t.Fatalf("seed artist_match_runs: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artist_match_run_items(id,run_id,stage,object_id,input_json,status,outcome) VALUES(1,1,'artists',1,'{"name":"澤野弘之"}','completed','failed')`); err != nil {
		t.Fatalf("seed artist_match_run_items: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO enrichment_runs(id,status,scope,total,processed,failed,durable_version) VALUES(2,'completed','all',1,1,1,1)`); err != nil {
		t.Fatalf("seed enrichment_runs: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO enrichment_run_items(id,run_id,stage,object_id,parameters_json,status,outcome) VALUES(2,2,'works',10,'{}','completed','failed')`); err != nil {
		t.Fatalf("seed enrichment_run_items: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artist_biography_backfill_runs(id,status,total_items,processed_items,failed_items) VALUES(3,'completed',1,1,1)`); err != nil {
		t.Fatalf("seed artist_biography_backfill_runs: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artist_biography_backfill_items(id,run_id,artist_id,artist_name,status,outcome,error) VALUES(3,3,1,'澤野弘之','completed','failed','timeout')`); err != nil {
		t.Fatalf("seed artist_biography_backfill_items: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artist_image_backfill_runs(id,status,mode,total_items,processed_items,failed_items) VALUES(4,'completed','matched',1,1,1)`); err != nil {
		t.Fatalf("seed artist_image_backfill_runs: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artist_image_backfill_items(id,run_id,artist_id,artist_name,status,outcome,error) VALUES(4,4,1,'澤野弘之','completed','failed','403')`); err != nil {
		t.Fatalf("seed artist_image_backfill_items: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artist_biography_auto_queue(artist_id,status,attempts,last_error) VALUES(1,'failed',3,'bio timeout')`); err != nil {
		t.Fatalf("seed artist_biography_auto_queue: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artist_image_auto_queue(artist_id,status,attempts,last_error) VALUES(1,'failed',3,'img timeout')`); err != nil {
		t.Fatalf("seed artist_image_auto_queue: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO ai_review_runs(id,scope,status,total,processed,failed) VALUES(5,'works_all','completed',1,1,1)`); err != nil {
		t.Fatalf("seed ai_review_runs: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO scan_jobs(id,library_id,scan_type,status,failed_files) VALUES(6,1,'full','completed',1)`); err != nil {
		t.Fatalf("seed scan_jobs: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO scan_jobs(id,library_id,scan_type,status,failed_files) VALUES(7,1,'full','completed',2)`); err != nil {
		t.Fatalf("seed rg scan_jobs: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE release_group_rebuild SET status='ready',scan_job_id=7 WHERE id=1`); err != nil {
		t.Fatalf("seed release_group_rebuild: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO scan_errors(id,scan_job_id,relative_path,error_code,message) VALUES(6,6,'ost/01.flac','read_error','permission denied')`); err != nil {
		t.Fatalf("seed scan_errors: %v", err)
	}

	// Apply migration 101 and verify repeat migration is idempotent.
	if err = s.Migrate(ctx); err != nil {
		t.Fatalf("migrate to latest: %v", err)
	}
	if err = s.Migrate(ctx); err != nil {
		t.Fatalf("repeat migrate: %v", err)
	}

	// Verify existing rows retained and new columns defaulted to empty string (NOT NULL).
	var matchErr string
	if err = s.db.QueryRowContext(ctx, `SELECT error FROM artist_match_run_items WHERE id=1`).Scan(&matchErr); err != nil {
		t.Fatalf("read artist_match_run_items.error: %v", err)
	}
	if matchErr != "" {
		t.Fatalf("expected default empty artist_match_run_items.error, got %q", matchErr)
	}

	var enrichErr, enrichUpdated string
	if err = s.db.QueryRowContext(ctx, `SELECT error, updated_at FROM enrichment_run_items WHERE id=2`).Scan(&enrichErr, &enrichUpdated); err != nil {
		t.Fatalf("read enrichment_run_items new columns: %v", err)
	}
	if enrichErr != "" || enrichUpdated != "" {
		t.Fatalf("expected default empty enrichment_run_items error/updated_at, got %q / %q", enrichErr, enrichUpdated)
	}

	// Verify scan_jobs.is_release_group_rebuild column backfill, default, and CHECK constraint.
	var regFlag, rgFlag int
	if err = s.db.QueryRowContext(ctx, `SELECT is_release_group_rebuild FROM scan_jobs WHERE id=6`).Scan(&regFlag); err != nil {
		t.Fatalf("read scan_jobs(6).is_release_group_rebuild: %v", err)
	}
	if err = s.db.QueryRowContext(ctx, `SELECT is_release_group_rebuild FROM scan_jobs WHERE id=7`).Scan(&rgFlag); err != nil {
		t.Fatalf("read scan_jobs(7).is_release_group_rebuild: %v", err)
	}
	if regFlag != 0 || rgFlag != 1 {
		t.Fatalf("expected is_release_group_rebuild regular=0 rg=1, got regular=%d rg=%d", regFlag, rgFlag)
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE scan_jobs SET is_release_group_rebuild=2 WHERE id=6`); err == nil {
		t.Fatalf("expected CHECK constraint failure for scan_jobs.is_release_group_rebuild=2")
	}

	// Verify ai_review_run_items UNIQUE(run_id, target_kind, target_id), STRICT, and ON DELETE CASCADE.
	if _, err = s.db.ExecContext(ctx, `INSERT INTO ai_review_run_items(run_id,target_kind,target_id,error) VALUES(5,'work_match',10,'initial timeout')`); err != nil {
		t.Fatalf("insert ai_review_run_items: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO ai_review_run_items(run_id,target_kind,target_id,error) VALUES(5,'work_match',10,'duplicate')`); err == nil {
		t.Fatalf("expected UNIQUE constraint failure on duplicate ai_review_run_items")
	}
	if _, err = s.db.ExecContext(ctx, `
		INSERT INTO ai_review_run_items(run_id,target_kind,target_id,error)
		VALUES(5,'work_match',10,'updated timeout')
		ON CONFLICT(run_id,target_kind,target_id) DO UPDATE SET error=excluded.error
	`); err != nil {
		t.Fatalf("upsert ai_review_run_items: %v", err)
	}
	var aiErr, aiUpdated string
	if err = s.db.QueryRowContext(ctx, `SELECT error, updated_at FROM ai_review_run_items WHERE run_id=5 AND target_kind='work_match' AND target_id=10`).Scan(&aiErr, &aiUpdated); err != nil {
		t.Fatalf("query upserted ai_review_run_items: %v", err)
	}
	if aiErr != "updated timeout" || aiUpdated == "" {
		t.Fatalf("unexpected ai_review_run_items row: error=%q updated_at=%q", aiErr, aiUpdated)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO ai_review_run_items(run_id,target_kind,target_id,error) VALUES(5,'work_match','not-an-int','bad type')`); err == nil {
		t.Fatalf("expected STRICT type check failure on ai_review_run_items.target_id")
	}
	if _, err = s.db.ExecContext(ctx, `DELETE FROM ai_review_runs WHERE id=5`); err != nil {
		t.Fatalf("delete ai_review_runs parent: %v", err)
	}
	var aiCount int
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ai_review_run_items WHERE run_id=5`).Scan(&aiCount); err != nil {
		t.Fatalf("count ai_review_run_items after cascade: %v", err)
	}
	if aiCount != 0 {
		t.Fatalf("expected ai_review_run_items CASCADE delete, got %d remaining", aiCount)
	}

	// Verify work_poster_failures schema (NO poster_url), PK upsert, STRICT, and ON DELETE CASCADE.
	cols := migration101TableColumns(t, ctx, s, "work_poster_failures")
	wantCols := []string{"work_id", "work_title", "error", "failed_at"}
	if !reflect.DeepEqual(cols, wantCols) {
		t.Fatalf("work_poster_failures columns=%v, want %v", cols, wantCols)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO work_poster_failures(work_id,work_title,error) VALUES(10,'進撃の巨人','HTTP 404')`); err != nil {
		t.Fatalf("insert work_poster_failures: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO work_poster_failures(work_id,work_title,error) VALUES(10,'進撃の巨人','dup')`); err == nil {
		t.Fatalf("expected PK constraint failure on duplicate work_poster_failures")
	}
	if _, err = s.db.ExecContext(ctx, `
		INSERT INTO work_poster_failures(work_id,work_title,error)
		VALUES(10,'進撃の巨人','HTTP 429')
		ON CONFLICT(work_id) DO UPDATE SET work_title=excluded.work_title, error=excluded.error
	`); err != nil {
		t.Fatalf("upsert work_poster_failures: %v", err)
	}
	var posterErr, posterFailedAt string
	if err = s.db.QueryRowContext(ctx, `SELECT error, failed_at FROM work_poster_failures WHERE work_id=10`).Scan(&posterErr, &posterFailedAt); err != nil {
		t.Fatalf("query work_poster_failures: %v", err)
	}
	if posterErr != "HTTP 429" || posterFailedAt == "" {
		t.Fatalf("unexpected work_poster_failures row: error=%q failed_at=%q", posterErr, posterFailedAt)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO work_poster_failures(work_id,work_title,error) VALUES('not-an-int','x','y')`); err == nil {
		t.Fatalf("expected STRICT type check failure on work_poster_failures.work_id")
	}
	if _, err = s.db.ExecContext(ctx, `DELETE FROM works WHERE id=10`); err != nil {
		t.Fatalf("delete works parent: %v", err)
	}
	var posterCount int
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_poster_failures WHERE work_id=10`).Scan(&posterCount); err != nil {
		t.Fatalf("count work_poster_failures after cascade: %v", err)
	}
	if posterCount != 0 {
		t.Fatalf("expected work_poster_failures CASCADE delete, got %d remaining", posterCount)
	}

	// Verify all expected composite indexes and their column order.
	wantIndexes := map[string][]string{
		"idx_artist_match_run_items_run_outcome_id":          {"run_id", "outcome", "id"},
		"idx_enrichment_run_items_run_outcome_id":            {"run_id", "outcome", "id"},
		"idx_artist_biography_backfill_items_run_outcome_id": {"run_id", "outcome", "id"},
		"idx_artist_image_backfill_items_run_outcome_id":     {"run_id", "outcome", "id"},
		"idx_artist_biography_auto_queue_status_updated":     {"status", "updated_at", "artist_id"},
		"idx_artist_image_auto_queue_status_updated":         {"status", "updated_at", "artist_id"},
		"idx_ai_review_run_items_run_id":                     {"run_id", "id"},
		"idx_work_poster_failures_failed_at":                 {"failed_at", "work_id"},
		"idx_scan_errors_job":                                {"scan_job_id", "id"},
	}
	for idxName, wantCols := range wantIndexes {
		gotCols := migration101IndexColumns(t, ctx, s, idxName)
		if !reflect.DeepEqual(gotCols, wantCols) {
			t.Fatalf("index %s columns=%v, want %v", idxName, gotCols, wantCols)
		}
	}

	// Verify upgraded 100 -> 101 database passes backup creation & strict schema validation.
	backups := NewBackups(dbPath, dir, "/music")
	if err = backups.Initialize(); err != nil {
		t.Fatalf("initialize backups: %v", err)
	}
	snapName, err := backups.Create(ctx, "manual", 0)
	if err != nil {
		t.Fatalf("create backup after 100->101 upgrade: %v", err)
	}
	val, err := backups.Validate(ctx, filepath.Join(backups.Directory, snapName))
	if err != nil {
		t.Fatalf("validate backup after 100->101 upgrade: %v", err)
	}
	if val.Version < 101 {
		t.Fatalf("expected validated backup version >= 101, got %d", val.Version)
	}
}

func migration101TableColumns(t *testing.T, ctx context.Context, s *Store, table string) []string {
	t.Helper()
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatalf("pragma_table_info(%s): %v", table, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var col string
		if err = rows.Scan(&col); err != nil {
			t.Fatalf("scan column for %s: %v", table, err)
		}
		cols = append(cols, col)
	}
	if err = rows.Err(); err != nil {
		t.Fatalf("rows err for %s: %v", table, err)
	}
	return cols
}

func migration101IndexColumns(t *testing.T, ctx context.Context, s *Store, idx string) []string {
	t.Helper()
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, idx)
	if err != nil {
		t.Fatalf("pragma_index_info(%s): %v", idx, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var col string
		if err = rows.Scan(&col); err != nil {
			t.Fatalf("scan index column for %s: %v", idx, err)
		}
		cols = append(cols, col)
	}
	if err = rows.Err(); err != nil {
		t.Fatalf("rows err for index %s: %v", idx, err)
	}
	return cols
}
