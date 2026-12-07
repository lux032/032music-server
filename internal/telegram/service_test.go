package telegram

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/scanner"
	"github.com/lux032/032music-server/internal/storage"
)

type fakeSender struct {
	mu   sync.Mutex
	sent []SendMessageRequest
	fn   func(SendMessageRequest) error
}

func (f *fakeSender) SendMessage(_ context.Context, req SendMessageRequest) error {
	f.mu.Lock()
	f.sent = append(f.sent, req)
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return nil
}

func openServiceTestStore(t *testing.T) (*storage.Store, int64) {
	t.Helper()
	ctx := context.Background()
	store, err := storage.Open(filepath.Join(t.TempDir(), "music.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureLibrary(ctx, "Music", "/music"); err != nil {
		t.Fatal(err)
	}
	lib, err := store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	return store, lib.ID
}

func importSampleAlbum(t *testing.T, store *storage.Store, libID int64, folder, album, artist string, year, tracks int) int64 {
	t.Helper()
	ctx := context.Background()
	var albumID int64
	for i := 1; i <= tracks; i++ {
		res, err := store.ImportTrackBatchDetailed(ctx, []storage.ImportInput{{
			LibraryID:    libID,
			RelativePath: fmt.Sprintf("%s/%02d.flac", folder, i),
			FileSize:     1024,
			ModifiedAtNS: int64(i * 100),
			Metadata: metadata.AudioMetadata{
				Title:        fmt.Sprintf("Track %d", i),
				Album:        album,
				Artists:      []string{artist},
				AlbumArtists: []string{artist},
				Year:         year,
				TrackNumber:  i,
				DiscNumber:   1,
				Container:    "flac",
				MIMEType:     "audio/flac",
			},
			AudioProps: metadata.AudioProps{
				Codec:      "flac",
				SampleRate: 48000,
				BitDepth:   24,
				Channels:   2,
			},
		}})
		if err != nil || len(res) != 1 || res[0].Err != nil {
			t.Fatalf("import %s track %d: res=%+v err=%v", album, i, res, err)
		}
		albumID = res[0].AlbumID
	}
	return albumID
}

func TestFormatMessagesPureTextAndTruncation(t *testing.T) {
	newMsg := FormatAlbumMessage(AlbumDigest{
		Title:         "結束バンド",
		Artist:        "結束バンド",
		Year:          2022,
		AddedTracks:   14,
		TotalTracks:   14,
		NewAlbum:      true,
		Formats:       "FLAC",
		MaxSampleRate: 48000,
		MaxBitDepth:   24,
	})
	for _, want := range []string{"新专辑入库", "专辑：結束バンド", "歌手：結束バンド", "年份：2022", "曲目：14 首（FLAC · 48kHz / 24bit）"} {
		if !strings.Contains(newMsg, want) {
			t.Fatalf("new album message missing %q:\n%s", want, newMsg)
		}
	}
	if strings.Contains(newMsg, "http://") || strings.Contains(newMsg, "https://") {
		t.Fatalf("message must not contain links:\n%s", newMsg)
	}

	appendMsg := FormatAlbumMessage(AlbumDigest{
		Title:         "結束バンド",
		Artist:        "結束バンド",
		AddedTracks:   3,
		TotalTracks:   17,
		NewAlbum:      false,
		Formats:       "FLAC",
		MaxSampleRate: 44100,
		MaxBitDepth:   16,
	})
	if !strings.Contains(appendMsg, "专辑新增曲目") || !strings.Contains(appendMsg, "新增 3 首 / 共 17 首（FLAC · 44.1kHz / 16bit）") {
		t.Fatalf("unexpected append album message:\n%s", appendMsg)
	}

	longTitle := strings.Repeat("超长专辑标题🎵", 800)
	truncated := FormatAlbumMessage(AlbumDigest{
		Title:         longTitle,
		Artist:        strings.Repeat("超长歌手名称", 600),
		Year:          2025,
		AddedTracks:   3,
		TotalTracks:   15,
		NewAlbum:      false,
		Formats:       "FLAC",
		MaxSampleRate: 48000,
		MaxBitDepth:   24,
	})
	if utf16Len(truncated) > maxTelegramUTF16Units {
		t.Fatalf("expected truncated message <= %d UTF-16 units, got %d", maxTelegramUTF16Units, utf16Len(truncated))
	}
	for _, mustKeep := range []string{"专辑新增曲目", "年份：2025", "曲目：新增 3 首 / 共 15 首（FLAC · 48kHz / 24bit）"} {
		if !strings.Contains(truncated, mustKeep) {
			t.Fatalf("truncated album message lost required field %q", mustKeep)
		}
	}
}

func TestServiceHandleScanIngestDisabledAndBatchCollapse(t *testing.T) {
	ctx := context.Background()
	store, libID := openServiceTestStore(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	svc := NewService(store, nil)
	svc.SetClock(func() time.Time { return now })
	svc.SetMinSendInterval(0)
	sender := &fakeSender{}
	svc.SetClientFactory(func(_, _ string) Sender { return sender })

	// Disabled by default: ingest must NOT enqueue anything.
	a1 := importSampleAlbum(t, store, libID, "A1", "Album 1", "Artist 1", 2024, 2)
	svc.HandleScanIngest(ctx, scanner.IngestDelta{
		ScanJobID: 1,
		Albums:    []scanner.IngestAlbumDelta{{AlbumID: a1, AddedTracks: 2, NewAlbum: true}},
	})
	stats, _ := store.TelegramOutboxStats(ctx)
	if stats.Pending != 0 {
		t.Fatalf("expected 0 pending while disabled, got %+v", stats)
	}

	// Enable with threshold=2.
	if err := store.UpdateTelegramNotificationSettings(ctx, storage.TelegramNotificationSettingsUpdate{
		Enabled:                true,
		BotToken:               "111:TOKEN",
		ChatID:                 "555666",
		MessageThreadID:        9,
		BatchCollapseThreshold: 2,
	}); err != nil {
		t.Fatal(err)
	}

	// 2 albums (<= threshold): 1 new album + 1 existing album append -> 2 separate messages.
	a2 := importSampleAlbum(t, store, libID, "A2", "Album 2", "Artist 2", 2025, 3)
	svc.HandleScanIngest(ctx, scanner.IngestDelta{
		ScanJobID: 2,
		Albums: []scanner.IngestAlbumDelta{
			{AlbumID: a1, AddedTracks: 1, NewAlbum: false},
			{AlbumID: a2, AddedTracks: 3, NewAlbum: true},
		},
	})
	svc.Flush(ctx)
	if len(sender.sent) != 2 {
		t.Fatalf("expected 2 sent messages, got %d", len(sender.sent))
	}
	if !strings.Contains(sender.sent[0].Text, "专辑新增曲目") || !strings.Contains(sender.sent[1].Text, "新专辑入库") {
		t.Fatalf("unexpected sent messages: %+v", sender.sent)
	}
	if sender.sent[0].MessageThreadID != 9 || sender.sent[0].ChatID != "555666" {
		t.Fatalf("unexpected target metadata: %+v", sender.sent[0])
	}

	// 3 albums (> threshold=2): collapses into 1 summary message.
	a3 := importSampleAlbum(t, store, libID, "A3", "Album 3", "Artist 3", 2026, 4)
	svc.HandleScanIngest(ctx, scanner.IngestDelta{
		ScanJobID: 3,
		Albums: []scanner.IngestAlbumDelta{
			{AlbumID: a1, AddedTracks: 1, NewAlbum: false},
			{AlbumID: a2, AddedTracks: 2, NewAlbum: false},
			{AlbumID: a3, AddedTracks: 4, NewAlbum: true},
		},
	})
	svc.Flush(ctx)
	if len(sender.sent) != 3 {
		t.Fatalf("expected 1 collapsed summary (total 3), got %d", len(sender.sent))
	}
	summary := sender.sent[2].Text
	if !strings.Contains(summary, "共 3 张专辑，新增 7 首曲目") || !strings.Contains(summary, "Album 3") {
		t.Fatalf("unexpected collapsed summary:\n%s", summary)
	}
}

func TestServiceRetryBackoffRateLimitPermanentFailAndRestartRecovery(t *testing.T) {
	ctx := context.Background()
	store, libID := openServiceTestStore(t)
	now := time.Date(2026, 12, 7, 13, 0, 0, 0, time.UTC)

	if err := store.UpdateTelegramNotificationSettings(ctx, storage.TelegramNotificationSettingsUpdate{
		Enabled:                true,
		BotToken:               "222:SECRET-RETRY",
		ChatID:                 "777",
		BatchCollapseThreshold: 5,
	}); err != nil {
		t.Fatal(err)
	}
	a1 := importSampleAlbum(t, store, libID, "R1", "Retry Album", "Retry Artist", 2025, 1)

	svc := NewService(store, nil)
	svc.SetClock(func() time.Time { return now })
	svc.SetMinSendInterval(0)

	// 1. 429 retry_after=12 -> rescheduled, then picked up by a brand-new Service (restart recovery).
	svc.HandleScanIngest(ctx, scanner.IngestDelta{
		ScanJobID: 10,
		Albums:    []scanner.IngestAlbumDelta{{AlbumID: a1, AddedTracks: 1, NewAlbum: true}},
	})
	svc.SetClientFactory(func(_, _ string) Sender {
		return &fakeSender{fn: func(SendMessageRequest) error {
			return &APIError{StatusCode: 429, ErrorCode: 429, Description: "Too Many Requests", RetryAfter: 12}
		}}
	})
	delay := svc.Flush(ctx)
	if delay != 12*time.Second {
		t.Fatalf("expected 12s delay for 429, got %v", delay)
	}
	stats, _ := store.TelegramOutboxStats(ctx)
	if stats.Pending != 1 || stats.Failed != 0 {
		t.Fatalf("expected pending=1 failed=0 after 429, got %+v", stats)
	}

	// Simulate process restart with new Service instance after 12s.
	restarted := NewService(store, nil)
	restarted.SetClock(func() time.Time { return now.Add(12 * time.Second) })
	restarted.SetMinSendInterval(0)
	okSender := &fakeSender{}
	restarted.SetClientFactory(func(_, _ string) Sender { return okSender })
	restarted.Flush(ctx)
	if len(okSender.sent) != 1 {
		t.Fatalf("expected restarted worker to deliver pending item, sent=%d", len(okSender.sent))
	}
	stats, _ = store.TelegramOutboxStats(ctx)
	if stats.Pending != 0 || stats.Failed != 0 {
		t.Fatalf("expected empty outbox after recovery, got %+v", stats)
	}

	// 2. 403 permanent error -> immediately marked failed and stops retrying.
	restarted.HandleScanIngest(ctx, scanner.IngestDelta{
		ScanJobID: 11,
		Albums:    []scanner.IngestAlbumDelta{{AlbumID: a1, AddedTracks: 1, NewAlbum: false}},
	})
	restarted.SetClientFactory(func(_, _ string) Sender {
		return &fakeSender{fn: func(SendMessageRequest) error {
			return &APIError{StatusCode: 403, ErrorCode: 403, Description: "Forbidden: bot was kicked"}
		}}
	})
	restarted.Flush(ctx)
	stats, _ = store.TelegramOutboxStats(ctx)
	if stats.Pending != 0 || stats.Failed != 1 {
		t.Fatalf("expected pending=0 failed=1 after 403, got %+v", stats)
	}

	// 3. TestMessage redacts token on failure and succeeds on valid sender.
	restarted.SetClientFactory(func(_, _ string) Sender {
		return &fakeSender{fn: func(SendMessageRequest) error {
			return errors.New("Post https://api.telegram.org/bot222:SECRET-RETRY/sendMessage: i/o timeout")
		}}
	})
	err := restarted.SendTestMessage(ctx)
	if err == nil || strings.Contains(err.Error(), "SECRET-RETRY") {
		t.Fatalf("expected redacted test error, got %v", err)
	}
	st, _ := store.TelegramNotificationSettings(ctx)
	if strings.Contains(st.LastError, "SECRET-RETRY") {
		t.Fatalf("stored last_error leaked secret token: %s", st.LastError)
	}

	restarted.SetClientFactory(func(_, _ string) Sender { return okSender })
	if err := restarted.SendTestMessage(ctx); err != nil {
		t.Fatalf("SendTestMessage should succeed: %v", err)
	}
	st, _ = store.TelegramNotificationSettings(ctx)
	if st.LastSentAt == "" || st.LastError != "" {
		t.Fatalf("expected LastSentAt set and LastError cleared after test success, got %+v", st)
	}
}

func TestServiceReloadsConfigMidDrainHonorsCooldownAndContinuesAfterTransient(t *testing.T) {
	ctx := context.Background()
	store, _ := openServiceTestStore(t)
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)

	if err := store.UpdateTelegramNotificationSettings(ctx, storage.TelegramNotificationSettingsUpdate{
		Enabled:                true,
		BotToken:               "333:MID-DRAIN",
		ChatID:                 "chat-1",
		BatchCollapseThreshold: 5,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueTelegramNotifications(ctx, []storage.TelegramOutboxInput{
		{ScanJobID: 1, Kind: "album", AlbumID: 1, MessageText: "msg-1"},
		{ScanJobID: 1, Kind: "album", AlbumID: 2, MessageText: "msg-2"},
	}, now); err != nil {
		t.Fatal(err)
	}

	svc := NewService(store, nil)
	svc.SetClock(func() time.Time { return now })
	svc.SetMinSendInterval(0)

	// 1. Disabling notifications during first send stops second row from being sent.
	var sent []string
	svc.SetClientFactory(func(_, _ string) Sender {
		return &fakeSender{fn: func(req SendMessageRequest) error {
			sent = append(sent, req.Text)
			_ = store.UpdateTelegramNotificationSettings(ctx, storage.TelegramNotificationSettingsUpdate{
				Enabled:                false,
				ChatID:                 "chat-1",
				BatchCollapseThreshold: 5,
			})
			return nil
		}}
	})
	svc.Flush(ctx)
	if len(sent) != 1 || sent[0] != "msg-1" {
		t.Fatalf("expected drain to stop after disable, sent=%v", sent)
	}

	// Re-enable and enqueue another row: row 1 gets transient 500, row 2 still sends in same pass.
	if err := store.UpdateTelegramNotificationSettings(ctx, storage.TelegramNotificationSettingsUpdate{
		Enabled:                true,
		ChatID:                 "chat-1",
		BatchCollapseThreshold: 5,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueTelegramNotifications(ctx, []storage.TelegramOutboxInput{
		{ScanJobID: 2, Kind: "album", AlbumID: 3, MessageText: "msg-3"},
	}, now); err != nil {
		t.Fatal(err)
	}
	sent = nil
	svc.SetClientFactory(func(_, _ string) Sender {
		return &fakeSender{fn: func(req SendMessageRequest) error {
			sent = append(sent, req.Text)
			if req.Text == "msg-2" {
				return &APIError{StatusCode: 500, Description: "internal server error"}
			}
			return nil
		}}
	})
	svc.Flush(ctx)
	if len(sent) != 2 || sent[0] != "msg-2" || sent[1] != "msg-3" {
		t.Fatalf("expected msg-3 to proceed after msg-2 transient backoff, sent=%v", sent)
	}

	// 2. Destination-wide 429 cooldown blocks newly enqueued rows until cooldown expires.
	if err := store.EnqueueTelegramNotifications(ctx, []storage.TelegramOutboxInput{
		{ScanJobID: 3, Kind: "album", AlbumID: 4, MessageText: "msg-4"},
	}, now); err != nil {
		t.Fatal(err)
	}
	svc.SetClientFactory(func(_, _ string) Sender {
		return &fakeSender{fn: func(SendMessageRequest) error {
			return &APIError{StatusCode: 429, Description: "Too Many Requests", RetryAfter: 30}
		}}
	})
	svc.Flush(ctx)
	if err := store.EnqueueTelegramNotifications(ctx, []storage.TelegramOutboxInput{
		{ScanJobID: 4, Kind: "album", AlbumID: 5, MessageText: "msg-5"},
	}, now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	cooldownHits := 0
	svc.SetClock(func() time.Time { return now.Add(5 * time.Second) })
	svc.SetClientFactory(func(_, _ string) Sender {
		return &fakeSender{fn: func(SendMessageRequest) error {
			cooldownHits++
			return nil
		}}
	})
	wait := svc.Flush(ctx)
	if cooldownHits != 0 || wait < 20*time.Second {
		t.Fatalf("expected cooldown to block msg-5, hits=%d wait=%v", cooldownHits, wait)
	}

	// 3. Graceful shutdown ack: canceling ctx right as SendMessage succeeds still removes the row.
	cancelCtx, cancel := context.WithCancel(ctx)
	svc.SetClock(func() time.Time { return now.Add(35 * time.Second) })
	svc.SetClientFactory(func(_, _ string) Sender {
		return &fakeSender{fn: func(SendMessageRequest) error {
			cancel()
			return nil
		}}
	})
	svc.Flush(cancelCtx)
	stats, _ := store.TelegramOutboxStats(ctx)
	// msg-2 (future backoff), msg-4 (sent & acked despite cancel), msg-5 (still pending after loop saw ctx.Done).
	if stats.Pending != 2 {
		t.Fatalf("expected msg-4 acknowledged despite ctx cancel (2 remaining), got %+v", stats)
	}
}
