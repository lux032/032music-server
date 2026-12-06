package storage

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
)

func TestMigrations102TrackDeleteRules(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "migration102.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	if err = s.MigrateUpTo(ctx, 101); err != nil {
		t.Fatalf("migrate up to 101: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO libraries(id,name,root_path) VALUES(1,'Music','/music')`); err != nil {
		t.Fatalf("seed library: %v", err)
	}
	if err = s.Migrate(ctx); err != nil {
		t.Fatalf("migrate to latest: %v", err)
	}
	if err = s.Migrate(ctx); err != nil {
		t.Fatalf("repeat migrate: %v", err)
	}

	cols := migration101TableColumns(t, ctx, s, "track_delete_rules")
	wantCols := []string{"library_id", "relative_path", "track_title", "album_title", "created_at"}
	if !reflect.DeepEqual(cols, wantCols) {
		t.Fatalf("track_delete_rules columns = %v, want %v", cols, wantCols)
	}

	if _, err = s.db.ExecContext(ctx, `INSERT INTO track_delete_rules(library_id,relative_path,track_title,album_title) VALUES(1,'Album/01.flac','Song 1','Album')`); err != nil {
		t.Fatalf("insert track_delete_rules: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO track_delete_rules(library_id,relative_path,track_title,album_title) VALUES(1,'Album/01.flac','dup','Album')`); err == nil {
		t.Fatalf("expected PK constraint failure on duplicate (library_id, relative_path)")
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO track_delete_rules(library_id,relative_path,track_title,album_title) VALUES('bad-int','Album/02.flac','Song 2','Album')`); err == nil {
		t.Fatalf("expected STRICT type check failure on library_id")
	}

	// Backup creation and strict schema validation must pass after 101 -> 102 upgrade.
	backups := NewBackups(dbPath, dir, "/music")
	if err = backups.Initialize(); err != nil {
		t.Fatalf("initialize backups: %v", err)
	}
	snapName, err := backups.Create(ctx, "manual", 0)
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}
	val, err := backups.Validate(ctx, filepath.Join(backups.Directory, snapName))
	if err != nil {
		t.Fatalf("validate backup: %v", err)
	}
	if val.Version < 102 {
		t.Fatalf("expected validated backup version >= 102, got %d", val.Version)
	}

	// ON DELETE CASCADE from libraries.
	if _, err = s.db.ExecContext(ctx, `DELETE FROM libraries WHERE id=1`); err != nil {
		t.Fatalf("delete library: %v", err)
	}
	var remaining int
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM track_delete_rules`).Scan(&remaining); err != nil {
		t.Fatalf("count track_delete_rules: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("expected CASCADE delete on track_delete_rules, got %d remaining", remaining)
	}
}

func (f albumMergeFixture) trackIDByPath(t *testing.T, rel string) int64 {
	t.Helper()
	var id int64
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT track_id FROM audio_files WHERE library_id=? AND relative_path=?`, f.library, rel).Scan(&id); err != nil {
		t.Fatalf("track by path %q: %v", rel, err)
	}
	return id
}

func TestDeleteTracksSingleBatchPlaylistDiscAndOrphans(t *testing.T) {
	f := newAlbumMergeFixture(t)
	importTrack := func(rel, album, title, artist string, disc, trackNo int) {
		t.Helper()
		input := ImportInput{
			LibraryID:    f.library,
			RelativePath: rel,
			FileSize:     100,
			ModifiedAtNS: 1,
			Metadata: metadata.AudioMetadata{
				Title:        title,
				Album:        album,
				Artists:      []string{artist},
				AlbumArtists: []string{artist},
				DiscNumber:   disc,
				TrackNumber:  trackNo,
			},
		}
		if err := f.store.ImportTrack(f.ctx, input); err != nil {
			t.Fatal(err)
		}
	}

	// Multi-disc album with 3 tracks on Disc 1 and 2 tracks on Disc 2.
	importTrack("Multi/01.flac", "Multi", "Keep 1", "Band A", 1, 1)
	importTrack("Multi/02.flac", "Multi", "Drop Single", "Band A", 1, 2)
	importTrack("Multi/03.flac", "Multi", "Keep 3", "Band A", 1, 3)
	importTrack("Multi/2-01.flac", "Multi", "Drop D2-1", "Band A", 2, 1)
	importTrack("Multi/2-02.flac", "Multi", "Drop D2-2", "Band A", 2, 2)

	// Solo single-track album whose artist has no other references.
	importTrack("Solo/01.flac", "Solo Album", "Only Song", "Solo Artist", 1, 1)

	multiAlbumID := f.albumID(t, "Multi")
	soloAlbumID := f.albumID(t, "Solo Album")

	tDrop1 := f.trackIDByPath(t, "Multi/02.flac")
	tDropD21 := f.trackIDByPath(t, "Multi/2-01.flac")
	tDropD22 := f.trackIDByPath(t, "Multi/2-02.flac")
	tSolo := f.trackIDByPath(t, "Solo/01.flac")

	// Set user_title overrides to confirm rule snapshot prefers user-visible titles.
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE tracks SET user_title=? WHERE id=?`, "Custom Song Title", tDrop1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE albums SET user_title=? WHERE id=?`, "Custom Album Title", multiAlbumID); err != nil {
		t.Fatal(err)
	}

	// Create a playlist containing two tracks that will be deleted in one batch.
	pl, err := f.store.CreatePlaylistWithItems(f.ctx, "My Mix", "", []int64{tDropD21, tDropD22, f.trackIDByPath(t, "Multi/01.flac")})
	if err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	revBefore := pl.Revision

	// Reject empty / invalid / nonexistent IDs without mutating anything.
	for _, bad := range [][]int64{nil, {}, {0}, {-1}, {tDrop1, -5}, {999999}} {
		if _, err = f.store.DeleteTracks(f.ctx, bad); !errors.Is(err, ErrTrackSelection) {
			t.Fatalf("DeleteTracks(%v) err = %v, want ErrTrackSelection", bad, err)
		}
	}
	if got := f.count(t, `SELECT COUNT(*) FROM tracks`); got != 6 {
		t.Fatalf("tracks changed after invalid calls: got %d, want 6", got)
	}

	// 1) Delete a single track from Multi album.
	res1, err := f.store.DeleteTracks(f.ctx, []int64{tDrop1})
	if err != nil {
		t.Fatalf("DeleteTracks single: %v", err)
	}
	if res1.DeletedTracks != 1 || res1.DeletedFiles != 1 || len(res1.DeletedAlbumIDs) != 0 {
		t.Fatalf("unexpected single delete result: %+v", res1)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM tracks WHERE album_id=?`, multiAlbumID); got != 4 {
		t.Fatalf("remaining tracks in Multi = %d, want 4", got)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM audio_files WHERE relative_path='Multi/02.flac'`); got != 0 {
		t.Fatalf("audio_files row should be removed")
	}

	// Verify snapshot titles recorded in track_delete_rules.
	var snapTrack, snapAlbum string
	if err = f.store.db.QueryRowContext(f.ctx, `SELECT track_title, album_title FROM track_delete_rules WHERE library_id=? AND relative_path=?`, f.library, "Multi/02.flac").Scan(&snapTrack, &snapAlbum); err != nil {
		t.Fatalf("query track_delete_rules: %v", err)
	}
	if snapTrack != "Custom Song Title" || snapAlbum != "Custom Album Title" {
		t.Fatalf("rule snapshot = (%q, %q), want (Custom Song Title, Custom Album Title)", snapTrack, snapAlbum)
	}

	// 2) Batch delete Disc 2 tracks (with duplicate ID) -> disc_count recalculates to 1 and playlist revision bumps once.
	res2, err := f.store.DeleteTracks(f.ctx, []int64{tDropD21, tDropD22, tDropD21})
	if err != nil {
		t.Fatalf("DeleteTracks batch disc 2: %v", err)
	}
	if res2.DeletedTracks != 2 || res2.DeletedFiles != 2 || len(res2.DeletedAlbumIDs) != 0 {
		t.Fatalf("unexpected batch delete result: %+v", res2)
	}
	var discCount int
	if err = f.store.db.QueryRowContext(f.ctx, `SELECT disc_count FROM albums WHERE id=?`, multiAlbumID).Scan(&discCount); err != nil {
		t.Fatalf("read disc_count: %v", err)
	}
	if discCount != 1 {
		t.Fatalf("Multi disc_count after deleting Disc 2 = %d, want 1", discCount)
	}
	var revAfter int64
	if err = f.store.db.QueryRowContext(f.ctx, `SELECT revision FROM playlists WHERE id=?`, pl.ID).Scan(&revAfter); err != nil {
		t.Fatalf("read playlist revision: %v", err)
	}
	if revAfter != revBefore+1 {
		t.Fatalf("playlist revision = %d, want %d", revAfter, revBefore+1)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM playlist_items WHERE playlist_id=?`, pl.ID); got != 1 {
		t.Fatalf("remaining playlist items = %d, want 1", got)
	}

	// 3) Delete the sole track of Solo Album -> album and orphan artist are cleaned up, rule persists.
	res3, err := f.store.DeleteTracks(f.ctx, []int64{tSolo})
	if err != nil {
		t.Fatalf("DeleteTracks last track: %v", err)
	}
	if res3.DeletedTracks != 1 || len(res3.DeletedAlbumIDs) != 1 || res3.DeletedAlbumIDs[0] != soloAlbumID {
		t.Fatalf("unexpected last-track delete result: %+v", res3)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM albums WHERE id=?`, soloAlbumID); got != 0 {
		t.Fatalf("expected empty Solo Album to be removed")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM artists WHERE display_name='Solo Artist'`); got != 0 {
		t.Fatalf("expected orphan Solo Artist to be removed")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM track_delete_rules WHERE library_id=? AND relative_path='Solo/01.flac'`, f.library); got != 1 {
		t.Fatalf("expected Solo/01.flac rule to persist")
	}
}

func TestTrackDeleteRulesLifecycleAndImportFallback(t *testing.T) {
	f := newAlbumMergeFixture(t)
	f.importFile(t, "Keep/01.flac", "Keep", "Stay", 1, 1)
	f.importFile(t, "Keep/02.flac", "Keep", "Gone", 1, 1)
	f.importFile(t, "Locked/01.flac", "Locked", "Secret", 1, 1)
	f.importFile(t, "Locked/Sub/02.flac", "LockedSub", "Deep", 1, 1)

	goneID := f.trackIDByPath(t, "Keep/02.flac")
	locked1 := f.trackIDByPath(t, "Locked/01.flac")
	locked2 := f.trackIDByPath(t, "Locked/Sub/02.flac")

	if _, err := f.store.DeleteTracks(f.ctx, []int64{goneID, locked1, locked2}); err != nil {
		t.Fatalf("DeleteTracks: %v", err)
	}

	// Load / Count / List.
	paths, err := f.store.LoadTrackDeleteRulePaths(f.ctx, f.library)
	if err != nil {
		t.Fatalf("LoadTrackDeleteRulePaths: %v", err)
	}
	if len(paths) != 3 {
		t.Fatalf("LoadTrackDeleteRulePaths len = %d, want 3", len(paths))
	}
	if _, ok := paths["Keep/02.flac"]; !ok {
		t.Fatalf("missing Keep/02.flac in loaded paths")
	}
	cnt, err := f.store.CountTrackDeleteRules(f.ctx)
	if err != nil || cnt != 3 {
		t.Fatalf("CountTrackDeleteRules = (%d, %v), want (3, nil)", cnt, err)
	}
	listed, err := f.store.ListTrackDeleteRules(f.ctx)
	if err != nil || len(listed) != 3 {
		t.Fatalf("ListTrackDeleteRules = (%d, %v), want 3", len(listed), err)
	}

	// Direct ImportTrackBatchDetailed must respect track_delete_rules and return RuleSkipped=true.
	results, err := f.store.ImportTrackBatchDetailed(f.ctx, []ImportInput{
		{
			LibraryID:    f.library,
			RelativePath: "Keep/02.flac",
			FileSize:     100,
			ModifiedAtNS: 2,
			Metadata:     metadata.AudioMetadata{Title: "Gone", Album: "Keep", Artists: []string{"Singer"}, AlbumArtists: []string{"Singer"}, DiscNumber: 1, TrackNumber: 2},
		},
	})
	if err != nil {
		t.Fatalf("ImportTrackBatchDetailed: %v", err)
	}
	if len(results) != 1 || !results[0].RuleSkipped || results[0].Err != nil {
		t.Fatalf("ImportTrackBatchDetailed result = %+v, want RuleSkipped=true, Err=nil", results)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM audio_files WHERE relative_path='Keep/02.flac'`); got != 0 {
		t.Fatalf("suppressed track should not be imported")
	}

	// Prune guards: empty discovery refuses to prune.
	if pruned, err := f.store.PruneStaleTrackDeleteRules(f.ctx, f.library, nil, nil); err != nil || len(pruned) != 0 {
		t.Fatalf("empty discovery prune = (%+v, %v), want empty", pruned, err)
	}
	// Root unreadable refuses to prune.
	allPresent := map[string]struct{}{"Keep/01.flac": {}}
	if pruned, err := f.store.PruneStaleTrackDeleteRules(f.ctx, f.library, allPresent, []string{"."}); err != nil || len(pruned) != 0 {
		t.Fatalf("root unreadable prune = (%+v, %v), want empty", pruned, err)
	}

	// When nothing is stale, PruneStaleTrackDeleteRules must not acquire a write lock.
	activeAll := map[string]struct{}{
		"Keep/01.flac":       {},
		"Keep/02.flac":       {},
		"Locked/01.flac":     {},
		"Locked/Sub/02.flac": {},
	}
	tx, err := f.store.beginWrite(f.ctx)
	if err != nil {
		t.Fatalf("hold write tx: %v", err)
	}
	shortCtx, cancel := context.WithTimeout(f.ctx, 500*time.Millisecond)
	prunedNone, pruneErr := f.store.PruneStaleTrackDeleteRules(shortCtx, f.library, activeAll, nil)
	cancel()
	_ = tx.Rollback()
	if pruneErr != nil || len(prunedNone) != 0 {
		t.Fatalf("clean prune under held write lock = (%+v, %v), want (nil, nil)", prunedNone, pruneErr)
	}

	// When Keep/02.flac disappears from disk while Locked is unreadable, ONLY Keep/02.flac is pruned.
	discovered := map[string]struct{}{"Keep/01.flac": {}}
	pruned, err := f.store.PruneStaleTrackDeleteRules(f.ctx, f.library, discovered, []string{"Locked"})
	if err != nil {
		t.Fatalf("PruneStaleTrackDeleteRules: %v", err)
	}
	if len(pruned) != 1 || pruned[0].RelativePath != "Keep/02.flac" {
		t.Fatalf("pruned = %+v, want only Keep/02.flac", pruned)
	}

	// After Keep/02.flac rule is pruned, re-importing it succeeds.
	f.importFile(t, "Keep/02.flac", "Keep", "Gone", 1, 3)
	if got := f.count(t, `SELECT COUNT(*) FROM audio_files WHERE relative_path='Keep/02.flac'`); got != 1 {
		t.Fatalf("expected Keep/02.flac to import after rule pruned")
	}

	// Manual DeleteTrackDeleteRules removes remaining rules cleanly (deduped).
	deleted, err := f.store.DeleteTrackDeleteRules(f.ctx, []TrackDeleteRuleKey{
		{LibraryID: f.library, RelativePath: "Locked/01.flac"},
		{LibraryID: f.library, RelativePath: "Locked/01.flac"},
		{LibraryID: f.library, RelativePath: "Locked/Sub/02.flac"},
	})
	if err != nil || deleted != 2 {
		t.Fatalf("DeleteTrackDeleteRules = (%d, %v), want (2, nil)", deleted, err)
	}
	cnt, err = f.store.CountTrackDeleteRules(f.ctx)
	if err != nil || cnt != 0 {
		t.Fatalf("CountTrackDeleteRules after manual delete = (%d, %v), want (0, nil)", cnt, err)
	}
}

func TestTrackDeleteRulesWhitespaceUnreadableGenerationAndReconcile(t *testing.T) {
	f := newAlbumMergeFixture(t)
	f.importFile(t, "Sets/Locked /01.flac", "LockedSpace", "KeepProtected", 1, 1)
	f.importFile(t, "Album/01.flac", "Album", "Song1", 1, 1)
	f.importFile(t, "Album/02.flac", "Album", "Song2", 1, 1)

	lockedSpaceID := f.trackIDByPath(t, "Sets/Locked /01.flac")
	song2ID := f.trackIDByPath(t, "Album/02.flac")
	if _, err := f.store.DeleteTracks(f.ctx, []int64{lockedSpaceID, song2ID}); err != nil {
		t.Fatalf("DeleteTracks: %v", err)
	}

	// Trailing whitespace in unreadable dir name must be preserved so Sets/Locked /01.flac stays protected.
	snap, err := f.store.LoadTrackDeleteRuleSnapshot(f.ctx, f.library)
	if err != nil || len(snap) != 2 {
		t.Fatalf("LoadTrackDeleteRuleSnapshot = (%v, %v), want 2 entries", snap, err)
	}
	// Replace Album/02.flac rule with a newer created_at after snapshot to simulate concurrent replacement.
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE track_delete_rules SET created_at='2099-01-01T00:00:00.000Z' WHERE library_id=? AND relative_path=?`, f.library, "Album/02.flac"); err != nil {
		t.Fatal(err)
	}
	// Prune with empty seenRulePaths and unreadable dir "Sets/Locked ":
	// - Sets/Locked /01.flac is protected by unreadable dir (whitespace preserved)
	// - Album/02.flac has a newer generation created_at than snap -> must NOT be deleted!
	pruned, err := f.store.PruneStaleTrackDeleteRulesSnapshot(f.ctx, f.library, snap, map[string]struct{}{}, []string{"Sets/Locked "})
	if err != nil {
		t.Fatalf("PruneStaleTrackDeleteRulesSnapshot: %v", err)
	}
	if len(pruned) != 0 {
		t.Fatalf("expected 0 pruned (unreadable space + newer generation), got %+v", pruned)
	}
	if cnt, err := f.store.CountTrackDeleteRules(f.ctx); err != nil || cnt != 2 {
		t.Fatalf("remaining rules = (%d, %v), want 2", cnt, err)
	}

	// Simulate a binary rollback that re-imported Album/02.flac while track_delete_rules still holds it.
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO tracks(album_id,title,sort_title,disc_number,track_number) VALUES((SELECT id FROM albums WHERE title='Album'),'Song2','song2',1,2)`); err != nil {
		t.Fatal(err)
	}
	var reimportedTrackID int64
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT id FROM tracks WHERE title='Song2'`).Scan(&reimportedTrackID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO audio_files(library_id,track_id,relative_path,file_size,modified_at_ns,status) VALUES(?,?,?,100,1,'available')`, f.library, reimportedTrackID, "Album/02.flac"); err != nil {
		t.Fatal(err)
	}

	rec, err := f.store.ReconcileBlockedTrackFiles(f.ctx, f.library, []string{"Album/02.flac"})
	if err != nil {
		t.Fatalf("ReconcileBlockedTrackFiles: %v", err)
	}
	if rec.DeletedFiles != 1 || rec.DeletedTracks != 1 {
		t.Fatalf("reconcile result = %+v, want DeletedFiles=1 DeletedTracks=1", rec)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM audio_files WHERE relative_path='Album/02.flac'`); got != 0 {
		t.Fatalf("expected re-imported audio_files row to be removed")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM track_delete_rules WHERE relative_path='Album/02.flac'`); got != 1 {
		t.Fatalf("expected track_delete_rules row to be preserved after reconcile")
	}
}
