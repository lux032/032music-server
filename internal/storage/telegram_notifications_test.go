package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
)

func openTelegramTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "music.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate store: %v", err)
	}
	return store
}

func TestTelegramNotificationSettingsRoundTripAndSecretProtection(t *testing.T) {
	ctx := context.Background()
	store := openTelegramTestStore(t)

	initial, err := store.TelegramNotificationSettings(ctx)
	if err != nil {
		t.Fatalf("read initial settings: %v", err)
	}
	if initial.Enabled || initial.BotTokenSet || initial.BatchCollapseThreshold != TelegramDefaultBatchCollapseThreshold {
		t.Fatalf("unexpected initial settings: %+v", initial)
	}

	if err := store.UpdateTelegramNotificationSettings(ctx, TelegramNotificationSettingsUpdate{
		Enabled:                true,
		BotToken:               "123456:SECRET-TOKEN-VALUE",
		ChatID:                 " -1001234567890 ",
		MessageThreadID:        42,
		APIBaseURL:             "https://tg-proxy.example.com/",
		BatchCollapseThreshold: 8,
	}); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	got, err := store.TelegramNotificationSettings(ctx)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if !got.Enabled || !got.BotTokenSet || got.ChatID != "-1001234567890" || got.MessageThreadID != 42 || got.APIBaseURL != "https://tg-proxy.example.com" || got.BatchCollapseThreshold != 8 {
		t.Fatalf("unexpected updated settings: %+v", got)
	}

	// Secret must never appear in settings JSON or credential fmt output.
	rawJSON, _ := json.Marshal(got)
	if strings.Contains(string(rawJSON), "SECRET-TOKEN-VALUE") {
		t.Fatalf("settings JSON leaked bot token: %s", rawJSON)
	}
	creds, err := store.TelegramNotificationCredentials(ctx)
	if err != nil {
		t.Fatalf("read credentials: %v", err)
	}
	if creds.BotToken != "123456:SECRET-TOKEN-VALUE" {
		t.Fatalf("unexpected bot token")
	}
	if strings.Contains(fmt.Sprintf("%v %#v", creds, creds), "SECRET-TOKEN-VALUE") {
		t.Fatalf("credentials String/GoString leaked bot token")
	}

	// Empty token preserves stored secret.
	if err := store.UpdateTelegramNotificationSettings(ctx, TelegramNotificationSettingsUpdate{
		Enabled:                true,
		BotToken:               "",
		ChatID:                 "998877",
		MessageThreadID:        0,
		APIBaseURL:             "",
		BatchCollapseThreshold: 5,
	}); err != nil {
		t.Fatalf("update without token: %v", err)
	}
	creds, _ = store.TelegramNotificationCredentials(ctx)
	if creds.BotToken != "123456:SECRET-TOKEN-VALUE" {
		t.Fatalf("empty token update overwrote secret")
	}

	// ClearToken removes secret and forces enabled=false.
	if err := store.UpdateTelegramNotificationSettings(ctx, TelegramNotificationSettingsUpdate{
		Enabled:                true,
		ClearToken:             true,
		ChatID:                 "998877",
		BatchCollapseThreshold: 5,
	}); err != nil {
		t.Fatalf("clear token: %v", err)
	}
	cleared, _ := store.TelegramNotificationSettings(ctx)
	if cleared.Enabled || cleared.BotTokenSet {
		t.Fatalf("expected enabled=false and botTokenSet=false after ClearToken, got %+v", cleared)
	}
	creds, _ = store.TelegramNotificationCredentials(ctx)
	if creds.BotToken != "" {
		t.Fatalf("expected empty token after ClearToken")
	}
}

func TestTelegramOutboxLifecycle(t *testing.T) {
	ctx := context.Background()
	store := openTelegramTestStore(t)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	if err := store.EnqueueTelegramNotifications(ctx, []TelegramOutboxInput{
		{ScanJobID: 11, Kind: "album", AlbumID: 101, MessageText: "新专辑入库\n专辑：Album A"},
		{ScanJobID: 11, Kind: "summary", MessageText: "新音乐入库汇总"},
	}, now); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	stats, err := store.TelegramOutboxStats(ctx)
	if err != nil || stats.Pending != 2 || stats.Failed != 0 {
		t.Fatalf("unexpected stats: %+v err=%v", stats, err)
	}

	item, ok, err := store.NextDueTelegramNotification(ctx, now)
	if err != nil || !ok || item.AlbumID != 101 {
		t.Fatalf("unexpected first due item: %+v ok=%v err=%v", item, ok, err)
	}

	// Reschedule into future -> not due yet.
	nextAt := now.Add(30 * time.Second)
	if err := store.RescheduleTelegramNotification(ctx, item.ID, 1, nextAt, "HTTP 429 retry after 30s", now); err != nil {
		t.Fatalf("reschedule: %v", err)
	}
	item2, ok, err := store.NextDueTelegramNotification(ctx, now)
	if err != nil || !ok || item2.ID == item.ID {
		t.Fatalf("expected second item due now, got %+v ok=%v err=%v", item2, ok, err)
	}

	// Complete second item.
	if err := store.CompleteTelegramNotification(ctx, item2.ID, now.Add(time.Second)); err != nil {
		t.Fatalf("complete: %v", err)
	}
	// First item is due after nextAt.
	if _, ok, err := store.NextDueTelegramNotification(ctx, now.Add(10*time.Second)); err != nil || ok {
		t.Fatalf("expected no item due before nextAt, ok=%v err=%v", ok, err)
	}
	dueAgain, ok, err := store.NextDueTelegramNotification(ctx, nextAt)
	if err != nil || !ok || dueAgain.ID != item.ID || dueAgain.Attempts != 1 {
		t.Fatalf("expected rescheduled item due at nextAt, got %+v ok=%v err=%v", dueAgain, ok, err)
	}

	// Mark permanently failed, list, retry, and clear.
	if err := store.FailTelegramNotification(ctx, item.ID, 2, "HTTP 403 forbidden", nextAt); err != nil {
		t.Fatalf("fail: %v", err)
	}
	stats, _ = store.TelegramOutboxStats(ctx)
	if stats.Pending != 0 || stats.Failed != 1 {
		t.Fatalf("expected pending=0 failed=1, got %+v", stats)
	}
	failed, err := store.ListFailedTelegramNotifications(ctx, 10)
	if err != nil || len(failed) != 1 || failed[0].LastError != "HTTP 403 forbidden" {
		t.Fatalf("unexpected failed list: %+v err=%v", failed, err)
	}
	retried, err := store.RetryFailedTelegramNotifications(ctx, nextAt.Add(time.Minute))
	if err != nil || retried != 1 {
		t.Fatalf("retry failed: count=%d err=%v", retried, err)
	}
	stats, _ = store.TelegramOutboxStats(ctx)
	if stats.Pending != 1 || stats.Failed != 0 {
		t.Fatalf("expected pending=1 failed=0 after retry, got %+v", stats)
	}

	if err := store.FailTelegramNotification(ctx, item.ID, 1, "HTTP 401 unauthorized", nextAt.Add(2*time.Minute)); err != nil {
		t.Fatalf("fail again: %v", err)
	}
	cleared, err := store.ClearFailedTelegramNotifications(ctx, nextAt.Add(3*time.Minute))
	if err != nil || cleared != 1 {
		t.Fatalf("clear failed: count=%d err=%v", cleared, err)
	}
	stats, _ = store.TelegramOutboxStats(ctx)
	if stats.Pending != 0 || stats.Failed != 0 {
		t.Fatalf("expected empty outbox after clear, got %+v", stats)
	}
}

func TestTelegramAlbumSummariesByIDs(t *testing.T) {
	ctx := context.Background()
	store := openTelegramTestStore(t)
	if err := store.EnsureLibrary(ctx, "Music", "/music"); err != nil {
		t.Fatalf("ensure library: %v", err)
	}
	lib, err := store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatalf("library by root: %v", err)
	}
	if err := store.ImportTrack(ctx, ImportInput{
		LibraryID:    lib.ID,
		RelativePath: "Kessoku/01.flac",
		FileSize:     1000,
		ModifiedAtNS: 100,
		Metadata: metadata.AudioMetadata{
			Title:        "青春コンプレックス",
			Album:        "結束バンド",
			Artists:      []string{"結束バンド"},
			AlbumArtists: []string{"結束バンド"},
			Year:         2022,
			TrackNumber:  1,
			DiscNumber:   1,
			Container:    "flac",
			MIMEType:     "audio/flac",
		},
		AudioProps: metadata.AudioProps{
			Codec:       "flac",
			SampleRate:  48000,
			BitDepth:    24,
			BitrateKbps: 1650,
			Channels:    2,
		},
	}); err != nil {
		t.Fatalf("import track: %v", err)
	}
	albums, err := store.ListAlbums(ctx, Filters{})
	if err != nil || len(albums) != 1 {
		t.Fatalf("list albums: %+v err=%v", albums, err)
	}
	summaries, err := store.TelegramAlbumSummariesByIDs(ctx, []int64{albums[0].ID}, true)
	if err != nil {
		t.Fatalf("summaries: %v", err)
	}
	sum, ok := summaries[albums[0].ID]
	if !ok {
		t.Fatalf("missing album summary for %d", albums[0].ID)
	}
	if sum.Title != "結束バンド" || sum.Artist != "結束バンド" || sum.Year != 2022 || sum.TotalTracks != 1 || sum.Formats != "FLAC" || sum.MaxSampleRate != 48000 || sum.MaxBitDepth != 24 {
		t.Fatalf("unexpected album summary: %+v", sum)
	}

	// Add a 192kHz/16-bit track to the same album: paired quality must come from
	// a single representative file (48kHz/24-bit), never a synthetic 192kHz/24-bit hybrid.
	if err := store.ImportTrack(ctx, ImportInput{
		LibraryID:    lib.ID,
		RelativePath: "Kessoku/02.flac",
		FileSize:     1200,
		ModifiedAtNS: 200,
		Metadata: metadata.AudioMetadata{
			Title:        "Distortion!!",
			Album:        "結束バンド",
			Artists:      []string{"結束バンド"},
			AlbumArtists: []string{"結束バンド"},
			Year:         2022,
			TrackNumber:  2,
			DiscNumber:   1,
			Container:    "flac",
			MIMEType:     "audio/flac",
		},
		AudioProps: metadata.AudioProps{
			Codec:       "flac",
			SampleRate:  192000,
			BitDepth:    16,
			BitrateKbps: 2200,
			Channels:    2,
		},
	}); err != nil {
		t.Fatalf("import second track: %v", err)
	}
	summaries, err = store.TelegramAlbumSummariesByIDs(ctx, []int64{albums[0].ID}, true)
	if err != nil {
		t.Fatalf("summaries after 2nd track: %v", err)
	}
	sum = summaries[albums[0].ID]
	if sum.MaxSampleRate != 48000 || sum.MaxBitDepth != 24 {
		t.Fatalf("expected paired quality from single highest-quality file (48000/24), got %d/%d", sum.MaxSampleRate, sum.MaxBitDepth)
	}
}

func TestTelegramAtomicEnablementRevisionAndRateLimitCooldown(t *testing.T) {
	ctx := context.Background()
	store := openTelegramTestStore(t)
	now := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)

	// Replaying 103 migration SQL directly must succeed idempotently.
	sqlBytes, err := migrationFiles.ReadFile("migrations/103_telegram_notifications.sql")
	if err != nil {
		t.Fatalf("read migration 103: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, string(sqlBytes)); err != nil {
		t.Fatalf("replay migration 103 failed: %v", err)
	}

	// Enabling with empty token & empty retained token must fail atomically.
	err = store.UpdateTelegramNotificationSettings(ctx, TelegramNotificationSettingsUpdate{
		Enabled:                true,
		ChatID:                 "12345",
		BatchCollapseThreshold: 5,
	})
	if err != ErrTelegramIncompleteCredentials {
		t.Fatalf("expected ErrTelegramIncompleteCredentials, got %v", err)
	}

	// Save valid config, then verify conditional enqueue respects revision.
	if err := store.UpdateTelegramNotificationSettings(ctx, TelegramNotificationSettingsUpdate{
		Enabled:                true,
		BotToken:               "555:ATOMIC-TOKEN",
		ChatID:                 "12345",
		BatchCollapseThreshold: 5,
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := store.TelegramDeliveryConfig(ctx)
	if err != nil || !cfg.Enabled || cfg.BotToken != "555:ATOMIC-TOKEN" {
		t.Fatalf("unexpected delivery config: %+v err=%v", cfg, err)
	}

	enqueued, err := store.EnqueueTelegramNotificationsIfEnabled(ctx, "stale-revision", []TelegramOutboxInput{
		{ScanJobID: 1, Kind: "album", AlbumID: 1, MessageText: "stale"},
	}, now)
	if err != nil || enqueued {
		t.Fatalf("expected stale revision enqueue to skip, enqueued=%v err=%v", enqueued, err)
	}
	enqueued, err = store.EnqueueTelegramNotificationsIfEnabled(ctx, cfg.UpdatedAt, []TelegramOutboxInput{
		{ScanJobID: 1, Kind: "album", AlbumID: 1, MessageText: "valid"},
	}, now)
	if err != nil || !enqueued {
		t.Fatalf("expected matching revision enqueue to succeed, enqueued=%v err=%v", enqueued, err)
	}

	due, ok, _ := store.NextDueTelegramNotification(ctx, now)
	if !ok {
		t.Fatal("expected due item")
	}
	cooldown := now.Add(25 * time.Second)
	if err := store.RescheduleTelegramRateLimited(ctx, due.ID, cooldown, cooldown, "429", now); err != nil {
		t.Fatal(err)
	}
	cfgAfter, _ := store.TelegramDeliveryConfig(ctx)
	if !cfgAfter.CooldownUntil.Equal(cooldown) {
		t.Fatalf("expected CooldownUntil=%v, got %v", cooldown, cfgAfter.CooldownUntil)
	}
	dueAfter, ok, _ := store.NextDueTelegramNotification(ctx, cooldown)
	if !ok || dueAfter.Attempts != 0 {
		t.Fatalf("expected rate-limited row attempts=0, got %+v ok=%v", dueAfter, ok)
	}
}

func TestImportTrackBatchDetailedNewFlags(t *testing.T) {
	ctx := context.Background()
	store := openTelegramTestStore(t)
	if err := store.EnsureLibrary(ctx, "Music", "/music"); err != nil {
		t.Fatalf("ensure library: %v", err)
	}
	lib, err := store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatalf("library by root: %v", err)
	}

	makeInput := func(rel, title string, trackNo int) ImportInput {
		return ImportInput{
			LibraryID:    lib.ID,
			RelativePath: rel,
			FileSize:     1000,
			ModifiedAtNS: int64(trackNo * 100),
			Metadata: metadata.AudioMetadata{
				Title:        title,
				Album:        "Album One",
				Artists:      []string{"Artist A"},
				AlbumArtists: []string{"Artist A"},
				Year:         2025,
				TrackNumber:  trackNo,
				DiscNumber:   1,
				Container:    "flac",
				MIMEType:     "audio/flac",
			},
		}
	}

	// Batch 1: two brand-new tracks for a brand-new album.
	res1, err := store.ImportTrackBatchDetailed(ctx, []ImportInput{
		makeInput("AlbumOne/01.flac", "Track 1", 1),
		makeInput("AlbumOne/02.flac", "Track 2", 2),
	})
	if err != nil || len(res1) != 2 {
		t.Fatalf("batch 1: res=%+v err=%v", res1, err)
	}
	if !res1[0].NewTrack || !res1[0].NewAlbum || res1[0].AlbumID == 0 {
		t.Fatalf("expected track 1 NewTrack=true NewAlbum=true, got %+v", res1[0])
	}
	if !res1[1].NewTrack || res1[1].NewAlbum || res1[1].AlbumID != res1[0].AlbumID {
		t.Fatalf("expected track 2 NewTrack=true NewAlbum=false same album, got %+v", res1[1])
	}

	// Mark track 2 missing, then re-import both track 1 (tag edit) and track 2 (missing recovery), plus track 3 (new track in existing album).
	snap, err := store.LoadScanFileSnapshot(ctx, lib.ID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if _, err := store.MarkMissingByIDs(ctx, lib.ID, []int64{snap["AlbumOne/02.flac"].AudioFileID}); err != nil {
		t.Fatalf("mark missing: %v", err)
	}
	// Block track 4 with track delete rule by importing & deleting or directly inserting rule.
	if _, err := store.db.ExecContext(ctx, `INSERT INTO track_delete_rules(library_id, relative_path) VALUES(?, ?)`, lib.ID, "AlbumOne/04.flac"); err != nil {
		t.Fatalf("insert delete rule: %v", err)
	}

	edited := makeInput("AlbumOne/01.flac", "Track 1 (Remastered)", 1)
	res2, err := store.ImportTrackBatchDetailed(ctx, []ImportInput{
		edited,
		makeInput("AlbumOne/02.flac", "Track 2", 2),
		makeInput("AlbumOne/03.flac", "Track 3", 3),
		makeInput("AlbumOne/04.flac", "Track 4", 4),
	})
	if err != nil || len(res2) != 4 {
		t.Fatalf("batch 2: res=%+v err=%v", res2, err)
	}
	if res2[0].NewTrack || res2[0].NewAlbum {
		t.Fatalf("expected tag-edited track NewTrack=false NewAlbum=false, got %+v", res2[0])
	}
	if res2[1].NewTrack || res2[1].NewAlbum {
		t.Fatalf("expected missing-recovered track NewTrack=false NewAlbum=false, got %+v", res2[1])
	}
	if !res2[2].NewTrack || res2[2].NewAlbum || res2[2].AlbumID != res1[0].AlbumID {
		t.Fatalf("expected added track into existing album NewTrack=true NewAlbum=false, got %+v", res2[2])
	}
	if !res2[3].RuleSkipped || res2[3].NewTrack || res2[3].NewAlbum || res2[3].AlbumID != 0 {
		t.Fatalf("expected rule-skipped track, got %+v", res2[3])
	}
}

