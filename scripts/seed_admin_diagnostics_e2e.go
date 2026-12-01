//go:build ignore

// seed_admin_diagnostics_e2e.go seeds and resets isolated SQLite test fixtures
// for tests/e2e/admin-failure-diagnostics.spec.js.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	_ "modernc.org/sqlite"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "seed_admin_diagnostics_e2e: "+format+"\n", args...)
	os.Exit(1)
}

func openRaw(dbPath string) *sql.DB {
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		fail("open raw sqlite: %v", err)
	}
	return db
}

func mustExec(db *sql.DB, query string, args ...any) sql.Result {
	res, err := db.Exec(query, args...)
	if err != nil {
		fail("exec %q: %v", query, err)
	}
	return res
}

func mustInt64Arg(idx int) int64 {
	if len(os.Args) <= idx {
		fail("missing integer argument at index %d", idx)
	}
	v, err := strconv.ParseInt(os.Args[idx], 10, 64)
	if err != nil || v <= 0 {
		fail("invalid positive integer arg[%d]=%q", idx, os.Args[idx])
	}
	return v
}

func cmdInit(dbPath string) {
	ctx := context.Background()
	s, err := storage.Open(dbPath)
	if err != nil {
		fail("open store: %v", err)
	}
	defer s.Close()

	if err := s.MarkSetupWizardCompleted(ctx); err != nil {
		fail("mark setup wizard completed: %v", err)
	}
	if err := s.EnsureLibrary(ctx, "Diag E2E Library", "/diag-e2e"); err != nil {
		fail("ensure library: %v", err)
	}
	lib, err := s.LibraryByRoot(ctx, "/diag-e2e")
	if err != nil {
		fail("library by root: %v", err)
	}

	tracks := []struct {
		path     string
		title    string
		album    string
		artist   string
		composer string
	}{
		{"diag/01.flac", "Solo Signal", "Diag Album 1", "Solo Bio Artist", ""},
		{"diag/02.flac", "Multi Signal", "Diag Album 2", "Multi Bio Performer", "Multi Bio Composer"},
		{"diag/03.flac", "Image Signal", "Diag Album 3", "Multi Image Performer", ""},
		{"diag/04.flac", "Stale Signal", "Diag Album 4", "Stale Prune Artist", ""},
		{"diag/05.flac", "XSS Signal", "Diag Album 5", "XSS Bio Artist", ""},
	}
	for i, tr := range tracks {
		if err := s.ImportTrack(ctx, storage.ImportInput{
			LibraryID:    lib.ID,
			RelativePath: tr.path,
			FileSize:     1024,
			ModifiedAtNS: int64(i + 1),
			Metadata: metadata.AudioMetadata{
				Title:          tr.title,
				Album:          tr.album,
				Year:           2026,
				Artists:        []string{tr.artist},
				AlbumArtists:   []string{tr.artist},
				Composer:       tr.composer,
				DiscNumber:     1,
				TrackNumber:    1,
				DurationMillis: 180000,
			},
		}); err != nil {
			fail("import track %s: %v", tr.path, err)
		}
	}

	artists, err := s.ArtistsForMatching(ctx)
	if err != nil {
		fail("list artists: %v", err)
	}
	byName := map[string]int64{}
	for _, a := range artists {
		byName[a.Name] = a.ID
	}
	required := []string{
		"Solo Bio Artist",
		"Multi Bio Performer",
		"Multi Bio Composer",
		"Multi Image Performer",
		"Stale Prune Artist",
		"XSS Bio Artist",
	}
	for _, name := range required {
		if byName[name] <= 0 {
			fail("expected artist %q not found after import", name)
		}
	}

	// Only Multi Image Performer gets a confirmed MusicBrainz profile so image
	// auto-queue treats it as active (non-stale). Bio auto-queue test artists
	// intentionally have no external profile so retrying Solo Bio Artist drains
	// cleanly in-process without making any outbound internet requests.
	db := openRaw(dbPath)
	defer db.Close()
	mustExec(db,
		`INSERT OR REPLACE INTO artist_external_profiles(artist_id,source,external_id,display_name,raw_json,fetched_at) VALUES(?,'musicbrainz','11111111-1111-1111-1111-111111111111','Multi Image Performer','{}','2026-12-01T00:00:00Z')`,
		byName["Multi Image Performer"],
	)

	out := map[string]int64{
		"libraryId":           lib.ID,
		"soloBioArtistId":     byName["Solo Bio Artist"],
		"multiBioPerformerId": byName["Multi Bio Performer"],
		"multiBioComposerId":  byName["Multi Bio Composer"],
		"multiImageArtistId":  byName["Multi Image Performer"],
		"staleBioArtistId":    byName["Stale Prune Artist"],
		"xssBioArtistId":      byName["XSS Bio Artist"],
	}
	enc, err := json.Marshal(out)
	if err != nil {
		fail("marshal output: %v", err)
	}
	fmt.Println(string(enc))
}

func cmdReset(dbPath string) {
	db := openRaw(dbPath)
	defer db.Close()

	stmts := []string{
		`DELETE FROM artist_biography_auto_queue`,
		`DELETE FROM artist_image_auto_queue`,
		`DELETE FROM artist_biography_backfill_items`,
		`DELETE FROM artist_biography_backfill_runs`,
		`DELETE FROM artist_image_backfill_items`,
		`DELETE FROM artist_image_backfill_runs`,
		`DELETE FROM artist_match_run_items`,
		`DELETE FROM artist_match_runs`,
		`DELETE FROM ai_review_run_items`,
		`DELETE FROM ai_review_runs`,
		`DELETE FROM work_poster_failures`,
		`UPDATE release_group_rebuild SET status='not_ready', scan_job_id=NULL, error_message='', updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=1`,
		`DELETE FROM scan_errors`,
		`DELETE FROM scan_jobs`,
		`UPDATE artists SET user_biography='' WHERE COALESCE(user_biography,'')<>''`,
		`DELETE FROM artist_biographies`,
	}
	for _, stmt := range stmts {
		mustExec(db, stmt)
	}
}

func cmdSeedSingleBio(dbPath string, artistID int64, errText string) {
	db := openRaw(dbPath)
	defer db.Close()
	mustExec(db,
		`INSERT OR REPLACE INTO artist_biography_auto_queue(artist_id,trigger_source,force_refresh,revision,status,attempts,next_retry_at,last_error,updated_at)
		 VALUES(?, 'manual_confirm', 0, 1, 'failed', 3, '2026-12-01T08:00:00Z', ?, '2026-12-01T08:00:00Z')`,
		artistID, errText,
	)
}

func cmdSeedMultiAuto(dbPath string, bioPerfID, bioCreditID, imgPerfID int64) {
	db := openRaw(dbPath)
	defer db.Close()
	mustExec(db,
		`INSERT OR REPLACE INTO artist_biography_auto_queue(artist_id,trigger_source,force_refresh,revision,status,attempts,next_retry_at,last_error,updated_at)
		 VALUES(?, 'auto_match', 0, 1, 'failed', 3, '2026-12-01T08:01:00Z', 'wikipedia request context deadline exceeded (after 15s)', '2026-12-01T08:01:00Z')`,
		bioPerfID,
	)
	mustExec(db,
		`INSERT OR REPLACE INTO artist_biography_auto_queue(artist_id,trigger_source,force_refresh,revision,status,attempts,next_retry_at,last_error,updated_at)
		 VALUES(?, 'manual_confirm', 0, 1, 'failed', 3, '2026-12-01T08:02:00Z', 'last.fm returned HTTP 429 too many requests https://ws.audioscrobbler.com/2.0/?api_key=SHOULD_NOT_LEAK', '2026-12-01T08:02:00Z')`,
		bioCreditID,
	)
	mustExec(db,
		`INSERT OR REPLACE INTO artist_image_auto_queue(artist_id,trigger_source,status,attempts,next_retry_at,last_error,updated_at)
		 VALUES(?, 'auto_match', 'failed', 3, NULL, 'fanart.tv returned HTTP 401 unauthorized ?api_key=FANART_SECRET_999', '2026-12-01T08:03:00Z')`,
		imgPerfID,
	)
}

func cmdGiveBio(dbPath string, artistID int64, bioText string) {
	db := openRaw(dbPath)
	defer db.Close()
	mustExec(db, `UPDATE artists SET user_biography=? WHERE id=?`, bioText, artistID)
}

func cmdCountBioQueue(dbPath string, artistID int64) {
	db := openRaw(dbPath)
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM artist_biography_auto_queue WHERE artist_id=?`, artistID).Scan(&n); err != nil {
		fail("count bio queue: %v", err)
	}
	fmt.Println(n)
}

func cmdSeedLegacyRun(dbPath string) {
	db := openRaw(dbPath)
	defer db.Close()
	res := mustExec(db,
		`INSERT INTO artist_biography_backfill_runs(status,mode,scope,total_items,processed_items,filled_items,missing_items,skipped_items,failed_items,created_at,finished_at)
		 VALUES('completed','missing','all',10,10,6,0,0,4,'2026-11-20T08:00:00Z','2026-11-20T08:01:25Z')`,
	)
	id, err := res.LastInsertId()
	if err != nil {
		fail("last insert id: %v", err)
	}
	fmt.Println(id)
}

func cmdSeedRG135(dbPath string, libraryID int64) {
	db := openRaw(dbPath)
	defer db.Close()

	// Healthy regular scan job so regular scan card remains healthy and proves
	// RG rebuild failures are strictly deduplicated from regular scan failures.
	regRes := mustExec(db,
		`INSERT INTO scan_jobs(library_id,scan_type,status,discovered_files,processed_files,skipped_files,failed_files,missing_files,created_at,started_at,finished_at)
		 VALUES(?,'incremental','completed',5,5,0,0,0,'2026-12-01T07:50:00Z','2026-12-01T07:50:01Z','2026-12-01T07:50:05Z')`,
		libraryID,
	)
	regJobID, _ := regRes.LastInsertId()

	rgRes := mustExec(db,
		`INSERT INTO scan_jobs(library_id,scan_type,status,discovered_files,processed_files,skipped_files,failed_files,missing_files,is_release_group_rebuild,created_at,started_at,finished_at)
		 VALUES(?,'full','completed',200,65,0,135,0,1,'2026-12-01T08:00:00Z','2026-12-01T08:00:01Z','2026-12-01T08:02:10Z')`,
		libraryID,
	)
	rgJobID, _ := rgRes.LastInsertId()

	tx, err := db.Begin()
	if err != nil {
		fail("begin tx: %v", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO scan_errors(scan_job_id,relative_path,error_code,message,created_at) VALUES(?,?,?,?,?)`)
	if err != nil {
		fail("prepare scan_errors insert: %v", err)
	}
	for i := 1; i <= 135; i++ {
		code := "metadata_failed"
		msg := fmt.Sprintf("flac: corrupt vorbis tag header on file #%03d", i)
		if i%3 == 0 {
			code = "import_failed"
			msg = fmt.Sprintf("permission denied reading file #%03d", i)
		}
		rel := fmt.Sprintf("rg-e2e/album-%03d/track-%03d.flac", i, i)
		if _, err := stmt.Exec(rgJobID, rel, code, msg, "2026-12-01T08:01:00Z"); err != nil {
			fail("insert scan_error %d: %v", i, err)
		}
	}
	stmt.Close()
	if _, err := tx.Exec(
		`UPDATE release_group_rebuild SET status='ready', scan_job_id=?, error_message='', updated_at='2026-12-01T08:02:10Z' WHERE id=1`,
		rgJobID,
	); err != nil {
		fail("update release_group_rebuild: %v", err)
	}
	if err := tx.Commit(); err != nil {
		fail("commit rg 135: %v", err)
	}

	out, _ := json.Marshal(map[string]int64{
		"regularJobId": regJobID,
		"rgJobId":      rgJobID,
	})
	fmt.Println(string(out))
}

func cmdSeedBioBatch(dbPath string, count int) {
	db := openRaw(dbPath)
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		fail("begin tx: %v", err)
	}
	for i := 1; i <= count; i++ {
		name := fmt.Sprintf("Batch Bio Artist %03d", i)
		identKey := fmt.Sprintf("batch-bio-artist-%03d", i)
		var artistID int64
		err := tx.QueryRow(`SELECT id FROM artists WHERE identity_key=? LIMIT 1`, identKey).Scan(&artistID)
		if err == sql.ErrNoRows {
			res, insErr := tx.Exec(
				`INSERT INTO artists(display_name, sort_name, identity_key) VALUES(?, ?, ?)`,
				name, name, identKey,
			)
			if insErr != nil {
				fail("insert batch artist %d: %v", i, insErr)
			}
			artistID, _ = res.LastInsertId()
		} else if err != nil {
			fail("lookup batch artist %d: %v", i, err)
		}
		ts := fmt.Sprintf("2026-12-01T08:%02d:%02dZ", i/60, i%60)
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO artist_biography_auto_queue(artist_id,trigger_source,force_refresh,revision,status,attempts,next_retry_at,last_error,updated_at)
			 VALUES(?, 'auto_match', 0, 1, 'failed', 3, ?, ?, ?)`,
			artistID, ts, fmt.Sprintf("wikipedia request timeout after 15s (batch item #%03d)", i), ts,
		); err != nil {
			fail("insert batch bio queue %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		fail("commit bio batch: %v", err)
	}
	fmt.Println(count)
}

func main() {
	if len(os.Args) < 3 {
		fail("usage: seed_admin_diagnostics_e2e.go <cmd> <db-path> [args...]")
	}
	cmd := os.Args[1]
	dbPath := os.Args[2]
	switch cmd {
	case "init":
		cmdInit(dbPath)
	case "reset":
		cmdReset(dbPath)
	case "seed-single-bio":
		if len(os.Args) < 5 {
			fail("usage: seed-single-bio <db-path> <artist-id> <error-text>")
		}
		cmdSeedSingleBio(dbPath, mustInt64Arg(3), os.Args[4])
	case "seed-multi-auto":
		cmdSeedMultiAuto(dbPath, mustInt64Arg(3), mustInt64Arg(4), mustInt64Arg(5))
	case "seed-bio-batch":
		cmdSeedBioBatch(dbPath, int(mustInt64Arg(3)))
	case "give-bio":
		if len(os.Args) < 5 {
			fail("usage: give-bio <db-path> <artist-id> <bio-text>")
		}
		cmdGiveBio(dbPath, mustInt64Arg(3), os.Args[4])
	case "count-bio-queue":
		cmdCountBioQueue(dbPath, mustInt64Arg(3))
	case "seed-legacy-run":
		cmdSeedLegacyRun(dbPath)
	case "seed-rg-135":
		cmdSeedRG135(dbPath, mustInt64Arg(3))
	default:
		fail("unknown command %q", cmd)
	}
}
