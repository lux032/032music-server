package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestMigration097PreservesExistingAcquisitionsAndIndexes(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	store.skipMigrationTemplate = true

	// Apply up to 096 first, seed legacy RG acquisition rows + evidence.
	if err := store.MigrateUpTo(ctx, 96); err != nil {
		t.Fatalf("migrate to 96: %v", err)
	}
	const rg = "11111111-1111-4111-8111-111111111111"
	const pub = "22222222-2222-4222-8222-222222222222"
	if _, err := store.db.ExecContext(ctx, `INSERT INTO acquisition_searches(id,rgid,indexer,query,query_key,result_count) VALUES('s1',?,'jpopsuki','Artist Title','artist title',1)`, rg); err != nil {
		t.Fatalf("seed legacy search: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO acquisition_search_results(search_id,idx,title,download_ref) VALUES('s1',0,'Torrent',?)`, "/dl/jpopsuki/?id=1"); err != nil {
		t.Fatalf("seed legacy search result: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO acquisition_tasks(id,public_id,idempotency_key,rgid,title,artist,kind,torrent_title,state) VALUES(7,?,'idem-1',?,'Title','Artist','Album','Torrent','IN_LIBRARY')`, pub, rg); err != nil {
		t.Fatalf("seed legacy task: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO acquisition_evidence(task_id,source,detected_count) VALUES(7,'file',10)`); err != nil {
		t.Fatalf("seed legacy evidence: %v", err)
	}

	// Complete full migration through 097.
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate full: %v", err)
	}

	// Verify foreign key integrity.
	rows, err := store.db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatalf("fk check: %v", err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatalf("foreign_key_check returned violations after migration 097")
	}

	// Verify legacy rows survived with backfilled target_kind/target_key.
	var tk, tkey, gotRG string
	if err := store.db.QueryRowContext(ctx, `SELECT target_kind, target_key, rgid FROM acquisition_tasks WHERE id=7`).Scan(&tk, &tkey, &gotRG); err != nil {
		t.Fatalf("query migrated task: %v", err)
	}
	if tk != "rg" || tkey != "rg:"+rg || gotRG != rg {
		t.Fatalf("unexpected migrated task target: kind=%q key=%q rg=%q", tk, tkey, gotRG)
	}
	var detected int
	if err := store.db.QueryRowContext(ctx, `SELECT detected_count FROM acquisition_evidence WHERE task_id=7`).Scan(&detected); err != nil || detected != 10 {
		t.Fatalf("evidence lost after migration 097: detected=%d err=%v", detected, err)
	}
	var resCount int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM acquisition_search_results WHERE search_id='s1'`).Scan(&resCount); err != nil || resCount != 1 {
		t.Fatalf("acquisition_search_results lost after migration 097: count=%d err=%v", resCount, err)
	}

	// Verify all required 059/085/097 indexes exist.
	for _, idx := range []string{
		"idx_acq_search_key",
		"idx_acquisition_searches_rgid",
		"idx_acq_search_target_key",
		"idx_acq_active_rg",
		"idx_acq_active_target",
		"idx_acq_active_hash",
		"idx_acq_state",
		"idx_acquisition_tasks_rgid",
	} {
		var exists bool
		if err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name=?)`, idx).Scan(&exists); err != nil || !exists {
			t.Fatalf("missing required index %s after migration 097 (err=%v)", idx, err)
		}
	}

	// Verify zero-default settings after migration.
	st, err := store.DailyDiscoverySettings(ctx)
	if err != nil {
		t.Fatalf("settings: %v", err)
	}
	if st.Enabled || st.LBUsername != "" || st.LBServerURL != "" || st.FeedSet || st.ScheduleHourUTC != -1 || st.TZOffsetMinutes != nil || st.TimezoneName != "" || st.DailyQuota != 0 {
		t.Fatalf("expected strictly blank zero-default settings, got %+v", st)
	}
}

func TestDailyDiscoveryStorageLifecycleAndBackupCredentials(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "dd.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// 1. Settings zero defaults + write-only feed URL.
	st, err := store.DailyDiscoverySettings(ctx)
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	if st.Enabled || st.FeedSet || st.LBUsername != "" || st.ScheduleHourUTC != -1 || st.DailyQuota != 0 {
		t.Fatalf("expected blank defaults, got %+v", st)
	}
	if err := store.UpdateDailyDiscoverySettings(ctx, DailyDiscoverySettingsUpdate{
		Enabled:            true,
		LBUsername:         "alice",
		LBServerURL:        "https://api.listenbrainz.org/",
		MusicButlerFeedURL: "https://www.musicbutler.io/users/feeds/secret-uuid-123/",
		ScheduleHourUTC:    2,
		DailyQuota:         3,
	}); err != nil {
		t.Fatalf("update settings: %v", err)
	}
	st, err = store.DailyDiscoverySettings(ctx)
	if err != nil || !st.Enabled || !st.FeedSet || st.LBUsername != "alice" || st.LBServerURL != "https://api.listenbrainz.org" || st.ScheduleHourUTC != 2 || st.DailyQuota != 3 {
		t.Fatalf("unexpected settings after save: %+v err=%v", st, err)
	}
	// Saving with empty MusicButlerFeedURL keeps existing secret.
	if err := store.UpdateDailyDiscoverySettings(ctx, DailyDiscoverySettingsUpdate{
		Enabled:         true,
		LBUsername:      "alice",
		ScheduleHourUTC: 2,
		DailyQuota:      3,
	}); err != nil {
		t.Fatalf("update settings keep feed: %v", err)
	}
	creds, err := store.DailyDiscoveryCredentials(ctx)
	if err != nil || creds.MusicButlerFeedURL != "https://www.musicbutler.io/users/feeds/secret-uuid-123/" {
		t.Fatalf("feed url was not preserved: %+v err=%v", creds, err)
	}
	// Clear feed explicitly.
	if err := store.UpdateDailyDiscoverySettings(ctx, DailyDiscoverySettingsUpdate{
		ClearFeed:       true,
		ScheduleHourUTC: -1,
		DailyQuota:      0,
	}); err != nil {
		t.Fatalf("clear feed: %v", err)
	}
	creds, _ = store.DailyDiscoveryCredentials(ctx)
	if creds.MusicButlerFeedURL != "" {
		t.Fatalf("expected cleared feed URL, got %q", creds.MusicButlerFeedURL)
	}

	// 2. Alias groups CRUD.
	g, err := store.AddDailyDiscoveryAliasGroup(ctx, []string{"Artist JP", "Artist EN"})
	if err != nil || len(g.Names) != 2 {
		t.Fatalf("add alias group: %+v err=%v", g, err)
	}
	groups, err := store.ListDailyDiscoveryAliasGroups(ctx)
	if err != nil || len(groups) != 1 {
		t.Fatalf("list alias groups: %+v err=%v", groups, err)
	}
	if err := store.DeleteDailyDiscoveryAliasGroup(ctx, g.GroupID); err != nil {
		t.Fatalf("delete alias group: %v", err)
	}

	// 3. Editions, items, dedupe, status transitions, watchlist.
	edID, err := store.UpsertDailyDiscoveryEdition(ctx, "2026-11-28", nil)
	if err != nil || edID == 0 {
		t.Fatalf("upsert edition: %d err=%v", edID, err)
	}
	item, err := store.InsertDailyDiscoveryItem(ctx, DailyDiscoveryItem{
		EditionID:       edID,
		Lane:            "new_release",
		ReleaseKey:      "artist::song",
		ExternalID:      "mb-1",
		Artist:          "Artist",
		CanonicalArtist: "artist",
		Title:           "Song",
		ReleaseType:     "Single",
		ReleaseDate:     "2026-11-28",
		ListenLinks:     []DailyDiscoveryListenLink{{Label: "Apple Music", URL: "https://music.apple.com/jp/album/1"}},
		Badges:          []DailyDiscoveryBadge{{Text: "常听歌手", Kind: "neutral"}},
		Reason:          "test reason",
	})
	if err != nil || item.ID == 0 {
		t.Fatalf("insert item: %+v err=%v", item, err)
	}
	keys, exts, err := store.DailyDiscoverySeenKeys(ctx)
	if err != nil || keys["artist::song"] != "reported" || exts["mb-1"] != "reported" {
		t.Fatalf("unexpected seen keys: %v %v err=%v", keys, exts, err)
	}
	if _, err := store.UpdateDailyDiscoveryItemStatus(ctx, item.ID, "listened"); err != nil {
		t.Fatalf("mark listened: %v", err)
	}
	keys, _, _ = store.DailyDiscoverySeenKeys(ctx)
	if keys["artist::song"] != "listened" {
		t.Fatalf("expected listened disposition, got %q", keys["artist::song"])
	}
	handled, err := store.ListDailyDiscoveryHandled(ctx, 10, 0)
	if err != nil || len(handled) != 1 {
		t.Fatalf("list handled: %d err=%v", len(handled), err)
	}
	// Restore item, bind an active daily acquisition task, and verify status mutation is rejected.
	if _, err := store.UpdateDailyDiscoveryItemStatus(ctx, item.ID, "active"); err != nil {
		t.Fatalf("restore active: %v", err)
	}
	if _, err := store.CreateAcquisitionTask(ctx, AcquisitionTask{
		IdempotencyKey: "daily-lock-test",
		TargetKind:     "daily",
		DailyItemID:    item.ID,
		Title:          item.Title,
		Artist:         item.Artist,
		Kind:           "Single",
		TorrentTitle:   "Artist - Song FLAC",
		DownloadRef:    "/dl/jpopsuki/?id=99",
	}); err != nil {
		t.Fatalf("create daily acquisition task: %v", err)
	}
	if _, err := store.UpdateDailyDiscoveryItemStatus(ctx, item.ID, "ignored"); err != ErrAcquisitionTargetActive {
		t.Fatalf("expected ErrAcquisitionTargetActive when mutating actively acquired item, got %v", err)
	}

	// Watchlist due check.
	w, err := store.UpsertDailyDiscoveryWatchlist(ctx, DailyDiscoveryWatchItem{
		ReleaseKey:      "eve::aiyou",
		Artist:          "Eve",
		CanonicalArtist: "eve",
		Title:           "AIYOU",
		ReleaseType:     "EP",
		ReleaseDate:     "2026-11-25",
		Source:          "manual",
	})
	if err != nil || w.ID == 0 {
		t.Fatalf("upsert watchlist: %v", err)
	}
	due, err := store.DueDailyDiscoveryWatchlist(ctx, "2026-11-28")
	if err != nil || len(due) != 1 || due[0].ID != w.ID {
		t.Fatalf("due watchlist: %+v err=%v", due, err)
	}
	// Auto-added watchlist entry soft-dismisses on delete so future runs do not recreate it.
	aw, err := store.UpsertDailyDiscoveryWatchlist(ctx, DailyDiscoveryWatchItem{
		ReleaseKey: "auto::future", Artist: "Auto", CanonicalArtist: "auto", Title: "Future",
		ReleaseType: "Album", ReleaseDate: "2027-02-01", Source: "auto",
	})
	if err != nil {
		t.Fatalf("upsert auto watch: %v", err)
	}
	if err := store.DeleteDailyDiscoveryWatchlist(ctx, aw.ID); err != nil {
		t.Fatalf("delete auto watch: %v", err)
	}
	// Re-upserting same auto entry must stay dismissed and NOT reappear in pending list.
	if _, err := store.UpsertDailyDiscoveryWatchlist(ctx, DailyDiscoveryWatchItem{
		ReleaseKey: "auto::future", Artist: "Auto", CanonicalArtist: "auto", Title: "Future",
		ReleaseType: "Album", ReleaseDate: "2027-02-01", Source: "auto",
	}); err != nil {
		t.Fatalf("re-upsert auto watch: %v", err)
	}
	pendingWatch, _ := store.ListDailyDiscoveryWatchlist(ctx, "pending")
	for _, pw := range pendingWatch {
		if pw.ReleaseKey == "auto::future" {
			t.Fatalf("dismissed auto watchlist item reappeared: %+v", pw)
		}
	}
	if err := store.TouchDailyDiscoveryArtistCheck(ctx, "artist", "Artist", 42, time.Now()); err != nil {
		t.Fatalf("touch artist check: %v", err)
	}
	checks, err := store.DailyDiscoveryArtistChecks(ctx)
	if err != nil || checks["artist"].LastPlayCount != 42 {
		t.Fatalf("artist checks: %+v err=%v", checks, err)
	}

	// 4. Backup restore preserves current MusicButler feed URL and never resurrects old backup secret.
	oldDB, source := backupFixture(t, 0)
	if err := oldDB.UpdateDailyDiscoverySettings(ctx, DailyDiscoverySettingsUpdate{
		MusicButlerFeedURL: "https://www.musicbutler.io/users/feeds/old-secret/",
		ScheduleHourUTC:    -1,
	}); err != nil {
		t.Fatalf("seed old feed: %v", err)
	}
	backupName, err := source.Create(ctx, "manual", 0)
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}

	curDB, backups := backupFixture(t, 0)
	if err := curDB.UpdateDailyDiscoverySettings(ctx, DailyDiscoverySettingsUpdate{
		MusicButlerFeedURL: "https://www.musicbutler.io/users/feeds/current-secret/",
		ScheduleHourUTC:    -1,
	}); err != nil {
		t.Fatalf("seed current feed: %v", err)
	}
	stageName, _, err := backups.Stage(ctx, filepath.Join(source.Directory, backupName))
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if err := backups.Arm(ctx, stageName); err != nil {
		t.Fatalf("arm: %v", err)
	}
	curDB.Close()
	if restored, err := backups.PrepareRestore(ctx); err != nil || !restored {
		t.Fatalf("prepare restore: restored=%v err=%v", restored, err)
	}
	reopened, err := Open(backups.Database)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if err := reopened.Migrate(ctx); err != nil {
		t.Fatalf("migrate reopened: %v", err)
	}
	if err := backups.CompleteRestore(ctx, reopened); err != nil {
		t.Fatalf("complete restore: %v", err)
	}
	gotCreds, err := reopened.DailyDiscoveryCredentials(ctx)
	if err != nil || gotCreds.MusicButlerFeedURL != "https://www.musicbutler.io/users/feeds/current-secret/" {
		t.Fatalf("expected current feed URL preserved across restore, got %+v err=%v", gotCreds, err)
	}
}

func TestDailyDiscoveryTimezonePersistenceAndBackfill(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "dd_tz.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Out-of-range offset or invalid timezone name must be rejected.
	badOff := 999
	if err := store.UpdateDailyDiscoverySettings(ctx, DailyDiscoverySettingsUpdate{
		ScheduleHourUTC: 23, TZOffsetMinutes: &badOff,
	}); err != ErrInvalidDailyDiscoverySettings {
		t.Fatalf("expected ErrInvalidDailyDiscoverySettings for offset 999, got %v", err)
	}
	if err := store.UpdateDailyDiscoverySettings(ctx, DailyDiscoverySettingsUpdate{
		ScheduleHourUTC: 23, TimezoneName: "../etc/passwd",
	}); err != ErrInvalidDailyDiscoverySettings {
		t.Fatalf("expected ErrInvalidDailyDiscoverySettings for bad tz name, got %v", err)
	}

	// Backfill populates timezone only when currently unset.
	off480 := 480
	if err := store.BackfillDailyDiscoveryTimezone(ctx, &off480, "Asia/Shanghai"); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	st, err := store.DailyDiscoverySettings(ctx)
	if err != nil || st.TZOffsetMinutes == nil || *st.TZOffsetMinutes != 480 || st.TimezoneName != "Asia/Shanghai" {
		t.Fatalf("after backfill: %+v err=%v", st, err)
	}
	// Second backfill with different offset must NOT overwrite existing timezone.
	offMinus300 := -300
	if err := store.BackfillDailyDiscoveryTimezone(ctx, &offMinus300, "America/New_York"); err != nil {
		t.Fatalf("second backfill: %v", err)
	}
	st, _ = store.DailyDiscoverySettings(ctx)
	if st.TZOffsetMinutes == nil || *st.TZOffsetMinutes != 480 || st.TimezoneName != "Asia/Shanghai" {
		t.Fatalf("backfill must not overwrite saved timezone: %+v", st)
	}
	// Updating settings without tz fields preserves saved timezone.
	if err := store.UpdateDailyDiscoverySettings(ctx, DailyDiscoverySettingsUpdate{
		Enabled: true, LBUsername: "lux032", ScheduleHourUTC: 23, DailyQuota: 3,
	}); err != nil {
		t.Fatalf("update preserving tz: %v", err)
	}
	st, _ = store.DailyDiscoverySettings(ctx)
	if st.TZOffsetMinutes == nil || *st.TZOffsetMinutes != 480 || st.TimezoneName != "Asia/Shanghai" {
		t.Fatalf("update without tz fields wiped timezone: %+v", st)
	}
	// Explicit update overrides timezone.
	if err := store.UpdateDailyDiscoverySettings(ctx, DailyDiscoverySettingsUpdate{
		Enabled: true, LBUsername: "lux032", ScheduleHourUTC: 12, TZOffsetMinutes: &offMinus300, TimezoneName: "America/New_York", DailyQuota: 3,
	}); err != nil {
		t.Fatalf("explicit tz update: %v", err)
	}
	st, _ = store.DailyDiscoverySettings(ctx)
	if st.TZOffsetMinutes == nil || *st.TZOffsetMinutes != -300 || st.TimezoneName != "America/New_York" {
		t.Fatalf("explicit tz update failed: %+v", st)
	}
}
