package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
)

func TestMigration093ArtistImageAutoQueue(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "upgrade093.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.MigrateUpTo(ctx, 92); err != nil {
		t.Fatalf("migrate up to 92: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("upgrade 092 -> 093: %v", err)
	}
	st, err := s.ArtistImageSettings(ctx)
	if err != nil {
		t.Fatalf("ArtistImageSettings: %v", err)
	}
	if !st.AutoIngestAIEnabled {
		t.Fatal("expected AutoIngestAIEnabled default true after migration 093")
	}
	st.AutoIngestAIEnabled = false
	if err := s.SaveArtistImageSettings(ctx, st); err != nil {
		t.Fatalf("SaveArtistImageSettings: %v", err)
	}
	st2, err := s.ArtistImageSettings(ctx)
	if err != nil || st2.AutoIngestAIEnabled {
		t.Fatalf("expected AutoIngestAIEnabled=false after save, got %+v err=%v", st2, err)
	}
}

func TestArtistImageAutoQueueLifecycleAndGuards(t *testing.T) {
	f := newBackfillFixture(t)
	ctx := f.ctx

	f.importArtistTrack(t, "aq/1.flac", "MBArtist")
	f.importArtistTrack(t, "aq/2.flac", "NoMBArtist")
	f.importArtistTrack(t, "aq/3.flac", "CustomMBArtist")
	mbID := f.artistID(t, "MBArtist")
	noMBID := f.artistID(t, "NoMBArtist")
	customID := f.artistID(t, "CustomMBArtist")

	bindMB := func(aid int64, mbid string) {
		if err := f.store.UpsertExternalArtistProfile(ctx, aid, ExternalArtistProfile{
			Source: "musicbrainz", ExternalID: mbid,
		}); err != nil {
			t.Fatal(err)
		}
	}
	bindMB(mbID, "mbid-0001")
	bindMB(customID, "mbid-0003")
	if _, err := f.store.SaveCustomArtistImage(ctx, customID, CustomImageInput{
		Hash: "custhash093", MIMEType: "image/png", FileName: "c.png", Width: 500, Height: 500, ByteSize: 5,
	}); err != nil {
		t.Fatal(err)
	}

	// Only MB-confirmed non-custom artist should enqueue.
	ok, err := f.store.EnqueueArtistImageAutoQueue(ctx, noMBID, "auto_match")
	if err != nil || ok {
		t.Fatalf("expected NoMBArtist rejected, got (%v, %v)", ok, err)
	}
	ok, err = f.store.EnqueueArtistImageAutoQueue(ctx, customID, "auto_match")
	if err != nil || ok {
		t.Fatalf("expected CustomMBArtist rejected, got (%v, %v)", ok, err)
	}
	ok, err = f.store.EnqueueArtistImageAutoQueue(ctx, mbID, "manual_confirm")
	if err != nil || !ok {
		t.Fatalf("expected MBArtist enqueued, got (%v, %v)", ok, err)
	}

	stats, err := f.store.ArtistImageAutoQueueStats(ctx)
	if err != nil || stats.Pending != 1 || stats.Running != 0 || stats.Failed != 0 {
		t.Fatalf("stats after enqueue = %+v err=%v", stats, err)
	}

	// Claim item -> transitions to running; second claim returns sql.ErrNoRows.
	claimed, err := f.store.ClaimNextArtistImageAutoQueueItem(ctx)
	if err != nil || claimed.ArtistID != mbID || claimed.TriggerSource != "manual_confirm" || claimed.Status != "running" {
		t.Fatalf("claimed = (%+v, %v)", claimed, err)
	}
	if _, err := f.store.ClaimNextArtistImageAutoQueueItem(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows when queue empty, got %v", err)
	}

	// Crash recovery resets running -> pending.
	recovered, err := f.store.RecoverArtistImageAutoQueue(ctx)
	if err != nil || recovered != 1 {
		t.Fatalf("RecoverArtistImageAutoQueue = (%d, %v)", recovered, err)
	}
	claimed, err = f.store.ClaimNextArtistImageAutoQueueItem(ctx)
	if err != nil || claimed.ArtistID != mbID {
		t.Fatalf("re-claim after recover = (%+v, %v)", claimed, err)
	}

	// Retry backoff: attempts 1 and 2 schedule future retry; attempt 3 marks failed.
	failed, err := f.store.RetryArtistImageAutoQueueItem(ctx, mbID, 60*time.Second, 3, "timeout 1")
	if err != nil || failed {
		t.Fatalf("retry #1 = (%v, %v)", failed, err)
	}
	stats, _ = f.store.ArtistImageAutoQueueStats(ctx)
	if stats.Pending != 1 || stats.NextRetryAt == "" {
		t.Fatalf("stats with future retry = %+v", stats)
	}
	// Future next_retry_at prevents immediate claim.
	if _, err := f.store.ClaimNextArtistImageAutoQueueItem(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows while retry is in future, got %v", err)
	}
	failed, err = f.store.RetryArtistImageAutoQueueItem(ctx, mbID, time.Second, 3, "timeout 2")
	if err != nil || failed {
		t.Fatalf("retry #2 = (%v, %v)", failed, err)
	}
	failed, err = f.store.RetryArtistImageAutoQueueItem(ctx, mbID, time.Second, 3, "timeout 3")
	if err != nil || !failed {
		t.Fatalf("retry #3 should mark failed, got (%v, %v)", failed, err)
	}
	stats, _ = f.store.ArtistImageAutoQueueStats(ctx)
	if stats.Failed != 1 || stats.Pending != 0 {
		t.Fatalf("stats after 3rd failure = %+v", stats)
	}

	// Re-enqueue resets failed item back to pending; Complete deletes it.
	ok, err = f.store.EnqueueArtistImageAutoQueue(ctx, mbID, "manual_confirm")
	if err != nil || !ok {
		t.Fatalf("re-enqueue failed item = (%v, %v)", ok, err)
	}
	if err := f.store.CompleteArtistImageAutoQueueItem(ctx, mbID); err != nil {
		t.Fatalf("CompleteArtistImageAutoQueueItem: %v", err)
	}
	stats, _ = f.store.ArtistImageAutoQueueStats(ctx)
	if stats.Pending != 0 || stats.Running != 0 || stats.Failed != 0 {
		t.Fatalf("stats after complete = %+v", stats)
	}
}

func TestArtistImageAutoQueueFailedListStalePruningAndGuards(t *testing.T) {
	f := newBackfillFixture(t)
	ctx := f.ctx

	if err := f.store.ImportTrack(ctx, ImportInput{
		LibraryID: f.library, RelativePath: "iaq_diag/1.flac", FileSize: 100, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title: "T1", Album: "A1", Artists: []string{"ImgPerf1"}, AlbumArtists: []string{"ImgPerf1"},
			Composer: "ImgCredit2", Lyricist: "ImgRunning", Arranger: "ImgStaleCustom",
			DiscNumber: 1, TrackNumber: 1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	f.importArtistTrack(t, "iaq_diag/2.flac", "ImgStaleCached")
	f.importArtistTrack(t, "iaq_diag/3.flac", "ImgStaleMergedSrc")
	f.importArtistTrack(t, "iaq_diag/4.flac", "ImgStaleMergedDst")
	f.importArtistTrack(t, "iaq_diag/5.flac", "ImgStaleUnbound")
	f.importArtistTrack(t, "iaq_diag/6.flac", "ImgPerf3")

	perf1 := f.artistID(t, "ImgPerf1")
	credit2 := f.artistID(t, "ImgCredit2")
	runningID := f.artistID(t, "ImgRunning")
	staleCustom := f.artistID(t, "ImgStaleCustom")
	staleCached := f.artistID(t, "ImgStaleCached")
	staleMergedSrc := f.artistID(t, "ImgStaleMergedSrc")
	staleMergedDst := f.artistID(t, "ImgStaleMergedDst")
	staleUnbound := f.artistID(t, "ImgStaleUnbound")
	perf3 := f.artistID(t, "ImgPerf3")

	for i, aid := range []int64{perf1, credit2, runningID, staleCustom, staleCached, staleMergedSrc, staleUnbound, perf3} {
		f.confirmIdentity(t, aid, "musicbrainz", "mbid-iaq-"+string(rune('a'+i)), "")
		if ok, err := f.store.EnqueueArtistImageAutoQueue(ctx, aid, "auto_match"); err != nil || !ok {
			t.Fatalf("enqueue %d: (%v, %v)", aid, ok, err)
		}
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE artist_image_auto_queue SET status='running' WHERE artist_id=?`, runningID); err != nil {
		t.Fatal(err)
	}

	markFailed := func(aid int64, errText string) {
		for attempt := 0; attempt < 3; attempt++ {
			if _, err := f.store.RetryArtistImageAutoQueueItem(ctx, aid, time.Second, 3, errText); err != nil {
				t.Fatal(err)
			}
		}
	}
	markFailed(perf1, `Get "https://webservice.fanart.tv/v3/music/mbid?api_key=fanart-secret-42": context deadline exceeded after 20s`)
	markFailed(credit2, "HTTP 403 Forbidden from image host")
	markFailed(perf3, "HTTP 403 Forbidden from cdn")
	markFailed(staleCustom, "timeout")
	markFailed(staleCached, "timeout")
	markFailed(staleMergedSrc, "timeout")
	markFailed(staleUnbound, "timeout")

	// Make 4 rows stale after failing: custom image, cached avatar, merged artist, and unbound MBID.
	if _, err := f.store.SaveCustomArtistImage(ctx, staleCustom, CustomImageInput{
		Hash: "stale-custom-hash", MIMEType: "image/png", FileName: "c.png", Width: 400, Height: 400, ByteSize: 10,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `INSERT INTO artist_image_cache(artist_id,source,remote_url,content_hash,mime_type,cache_path,byte_size,fetched_at) VALUES(?,?,?,?,?,?,?,?)`,
		staleCached, "deezer", "https://example.com/a.jpg", "h1", "image/jpeg", "/tmp/a.jpg", 123, "2099-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MergeArtists(ctx, staleMergedSrc, staleMergedDst); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `DELETE FROM artist_external_profiles WHERE artist_id=?`, staleUnbound); err != nil {
		t.Fatal(err)
	}

	// Stats excludes and lazily deletes all 4 stale failed rows.
	stats, err := f.store.ArtistImageAutoQueueStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Failed != 3 || stats.Running != 1 || stats.Pending != 0 {
		t.Fatalf("stats after stale pruning = %+v, want failed=3 running=1 pending=0", stats)
	}
	var rawFailed int
	if err := f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM artist_image_auto_queue WHERE status='failed'`).Scan(&rawFailed); err != nil || rawFailed != 3 {
		t.Fatalf("raw failed count = (%d, %v), want 3", rawFailed, err)
	}

	// Inject legacy unsanitized error directly to verify read-boundary sanitization too.
	if _, err := f.store.db.ExecContext(ctx, `UPDATE artist_image_auto_queue SET last_error=? WHERE artist_id=?`, `https://webservice.fanart.tv/v3/music/x?api_key=legacy-raw-key HTTP 403 Forbidden`, credit2); err != nil {
		t.Fatal(err)
	}

	page1, err := f.store.ListFailedArtistImageAutoQueueItems(ctx, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page1.Total != 3 || len(page1.Items) != 2 {
		t.Fatalf("page1 = %+v", page1)
	}
	if len(page1.ReasonSummary) != 3 {
		t.Fatalf("unexpected reasonSummary = %+v, want 3 buckets (timeout, auth_401, http_403)", page1.ReasonSummary)
	}
	reasonCounts := map[string]int{}
	for _, rc := range page1.ReasonSummary {
		reasonCounts[rc.Kind] = rc.Count
	}
	if reasonCounts[DiagnosticReasonTimeout] != 1 || reasonCounts[DiagnosticReasonAuth401] != 1 || reasonCounts[DiagnosticReasonHTTP403] != 1 {
		t.Fatalf("unexpected reasonCounts = %+v", reasonCounts)
	}
	page2, err := f.store.ListFailedArtistImageAutoQueueItems(ctx, 2, 2)
	if err != nil || len(page2.Items) != 1 {
		t.Fatalf("page2 = (%+v, %v)", page2, err)
	}
	byID := map[int64]ArtistImageAutoQueueFailedItem{}
	for _, it := range append(page1.Items, page2.Items...) {
		byID[it.ArtistID] = it
		if strings.Contains(it.LastError, "fanart-secret-42") || strings.Contains(it.LastError, "legacy-raw-key") {
			t.Fatalf("leaked credential in image auto queue LastError: %+v", it)
		}
		if it.MaxAttempts != ArtistImageAutoQueueMaxAttempts || it.Attempts != 3 {
			t.Fatalf("unexpected metadata: %+v", it)
		}
	}
	if !byID[perf1].IsPerformer || byID[credit2].IsPerformer || !byID[perf3].IsPerformer {
		t.Fatalf("performer flags mismatch: perf1=%v credit2=%v perf3=%v", byID[perf1].IsPerformer, byID[credit2].IsPerformer, byID[perf3].IsPerformer)
	}

	// Single dismiss state guard: running untouched, failed deleted, absent idempotent.
	resRun, err := f.store.DismissFailedArtistImageAutoQueueItem(ctx, runningID)
	if err != nil || resRun.Matched || resRun.Status != "running" {
		t.Fatalf("dismiss running = (%+v, %v)", resRun, err)
	}
	resDel, err := f.store.DismissFailedArtistImageAutoQueueItem(ctx, perf1)
	if err != nil || !resDel.Matched || resDel.Status != "" {
		t.Fatalf("dismiss perf1 = (%+v, %v)", resDel, err)
	}
	resAgain, err := f.store.DismissFailedArtistImageAutoQueueItem(ctx, perf1)
	if err != nil || resAgain.Matched || resAgain.Status != "" {
		t.Fatalf("idempotent dismiss perf1 = (%+v, %v)", resAgain, err)
	}

	// Bulk clear guards.
	if _, err := f.store.ClearFailedArtistImageAutoQueueItems(ctx, nil); !errors.Is(err, ErrAutoQueueInvalidBatch) {
		t.Fatalf("empty bulk clear err = %v", err)
	}
	cleared, err := f.store.ClearFailedArtistImageAutoQueueItems(ctx, []int64{credit2, runningID})
	if err != nil || cleared != 1 {
		t.Fatalf("bulk clear = (%d, %v), want 1", cleared, err)
	}
	// perf3 remains failed, runningID remains running.
	finalStats, err := f.store.ArtistImageAutoQueueStats(ctx)
	if err != nil || finalStats.Failed != 1 || finalStats.Running != 1 {
		t.Fatalf("finalStats = (%+v, %v), want failed=1 running=1", finalStats, err)
	}
}

func TestArtistImageAutoQueuePreservesUnauditedAuditFailuresAndAtomicRetry(t *testing.T) {
	f := newBackfillFixture(t)
	ctx := f.ctx

	f.importArtistTrack(t, "iaq_vlm/1.flac", "UnauditedCachedFail")
	f.importArtistTrack(t, "iaq_vlm/2.flac", "KeptCachedFail")
	f.importArtistTrack(t, "iaq_vlm/3.flac", "DismissedBeforeRetry")
	f.importArtistTrack(t, "iaq_vlm/4.flac", "PendingGuardArtist")
	unauditedID := f.artistID(t, "UnauditedCachedFail")
	keptID := f.artistID(t, "KeptCachedFail")
	dismissedID := f.artistID(t, "DismissedBeforeRetry")
	pendingID := f.artistID(t, "PendingGuardArtist")

	for i, id := range []int64{unauditedID, keptID, dismissedID, pendingID} {
		f.confirmIdentity(t, id, "musicbrainz", "mbid-vlm-"+string(rune('a'+i)), "")
	}

	// Seed an OLD unaudited cached avatar BEFORE enqueue/failure (simulating Policy 2B VLM audit failure).
	if _, err := f.store.db.ExecContext(ctx, `INSERT INTO artist_image_cache(artist_id,source,remote_url,content_hash,mime_type,cache_path,byte_size,fetched_at) VALUES(?,?,?,?,?,?,?,?)`,
		unauditedID, "deezer", "https://example.com/old.jpg", "hash-unaudited", "image/jpeg", "/tmp/old.jpg", 100, "2020-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	// Seed a cached avatar + verdict='keep' review for keptID.
	if _, err := f.store.db.ExecContext(ctx, `INSERT INTO artist_image_cache(artist_id,source,remote_url,content_hash,mime_type,cache_path,byte_size,fetched_at) VALUES(?,?,?,?,?,?,?,?)`,
		keptID, "deezer", "https://example.com/kept.jpg", "hash-kept", "image/jpeg", "/tmp/kept.jpg", 100, "2020-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SaveArtistImageReview(ctx, ArtistImageReview{
		ArtistID: keptID, ImageHash: "hash-kept", Verdict: "keep", IssueType: "none", Confidence: 95, Model: "vlm",
	}, nil); err != nil {
		t.Fatal(err)
	}

	for _, id := range []int64{unauditedID, keptID, pendingID} {
		if ok, err := f.store.EnqueueArtistImageAutoQueue(ctx, id, "auto_match"); err != nil || !ok {
			t.Fatalf("enqueue %d: (%v, %v)", id, ok, err)
		}
	}
	for _, id := range []int64{unauditedID, keptID} {
		for a := 0; a < 3; a++ {
			if _, err := f.store.RetryArtistImageAutoQueueItem(ctx, id, time.Second, 3, "VLM timeout"); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Finding #3 & #4: atomic prune must delete keptID (verdict='keep'), but MUST preserve unauditedID!
	pruned, err := f.store.PruneStaleFailedArtistImageAutoQueue(ctx)
	if err != nil || pruned != 1 {
		t.Fatalf("PruneStaleFailedArtistImageAutoQueue = (%d, %v), want 1", pruned, err)
	}
	page, err := f.store.ListFailedArtistImageAutoQueueItems(ctx, 20, 0)
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ArtistID != unauditedID {
		t.Fatalf("expected unauditedID preserved in failed list, got (%+v, %v)", page, err)
	}

	// Finding #2: atomic retry-only tx MUST NOT insert a missing/dismissed row or clobber pending row.
	resMissing, err := f.store.RetryFailedArtistImageAutoQueueItem(ctx, dismissedID, "")
	if err != nil || resMissing.Matched || resMissing.Retried || resMissing.ClearedNoLongerNeeded || resMissing.Status != "" {
		t.Fatalf("retry on absent/dismissed row = (%+v, %v)", resMissing, err)
	}
	if _, exists, err := f.store.ArtistImageAutoQueueItemStatus(ctx, dismissedID); err != nil || exists {
		t.Fatalf("absent/dismissed row must NEVER be re-inserted, exists=%v err=%v", exists, err)
	}

	resPending, err := f.store.RetryFailedArtistImageAutoQueueItem(ctx, pendingID, "")
	if err != nil || resPending.Matched || resPending.Retried || resPending.Status != "pending" {
		t.Fatalf("retry on pending row = (%+v, %v)", resPending, err)
	}

	// Finding #3: retrying unauditedID with valid disk hash MUST retry (not clear) because no keep review exists.
	resUnaudited, err := f.store.RetryFailedArtistImageAutoQueueItem(ctx, unauditedID, "hash-unaudited")
	if err != nil || !resUnaudited.Matched || !resUnaudited.Retried || resUnaudited.ClearedNoLongerNeeded || resUnaudited.Status != "pending" {
		t.Fatalf("retry unaudited cached artist = (%+v, %v), want retried=true", resUnaudited, err)
	}

	// Re-fail keptID (without running prune) to verify atomic retry behavior with vs without verifiedDiskHash:
	if ok, err := f.store.EnqueueArtistImageAutoQueue(ctx, keptID, "auto_match"); err != nil || !ok {
		t.Fatalf("re-enqueue keptID: (%v, %v)", ok, err)
	}
	for a := 0; a < 3; a++ {
		if _, err := f.store.RetryArtistImageAutoQueueItem(ctx, keptID, time.Second, 3, "VLM timeout"); err != nil {
			t.Fatal(err)
		}
	}
	// Missing disk file (verifiedDiskHash == "") -> MUST allow retry even though DB has keep review!
	resMissingDisk, err := f.store.RetryFailedArtistImageAutoQueueItem(ctx, keptID, "")
	if err != nil || !resMissingDisk.Matched || !resMissingDisk.Retried || resMissingDisk.ClearedNoLongerNeeded {
		t.Fatalf("retry keptID with missing disk file = (%+v, %v), want retried=true", resMissingDisk, err)
	}
	// Fail keptID again and retry WITH verifiedDiskHash=="hash-kept" -> atomically cleared!
	for a := 0; a < 3; a++ {
		if _, err := f.store.RetryArtistImageAutoQueueItem(ctx, keptID, time.Second, 3, "VLM timeout"); err != nil {
			t.Fatal(err)
		}
	}
	resKeptOnDisk, err := f.store.RetryFailedArtistImageAutoQueueItem(ctx, keptID, "hash-kept")
	if err != nil || !resKeptOnDisk.Matched || resKeptOnDisk.Retried || !resKeptOnDisk.ClearedNoLongerNeeded {
		t.Fatalf("retry keptID with valid kept disk file = (%+v, %v), want clearedNoLongerNeeded=true", resKeptOnDisk, err)
	}
}
