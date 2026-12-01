package enrichment

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func TestArtistBiographyAutoQueueCreditArtistAndStatus(t *testing.T) {
	bt := newBioTransport()
	bt.mbBody = bioMBBody
	bt.wikidataBody = bioWikidataBody
	bt.wikiExtract = "通过异步队列补全的幕后作曲家简介。"
	manager, _ := bioBackfillManager(t, bt, "LeadSinger")
	ctx := context.Background()

	lib, err := manager.store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.store.ImportTrack(ctx, storage.ImportInput{
		LibraryID: lib.ID, RelativePath: "aqbio/1.flac", FileSize: 1, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title: "Theme", Album: "OST", Artists: []string{"LeadSinger"}, AlbumArtists: []string{"LeadSinger"},
			Composer: "AutoQueueCredit", DiscNumber: 1, TrackNumber: 1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	creditID := bioArtistID(t, manager.store, "AutoQueueCredit")
	confirmBioIdentity(t, manager.store, creditID, "mbid-aq-credit")

	observedRunning := make(chan ArtistBiographyAutoQueueStatus, 1)
	proceed := make(chan struct{})
	var releaseOnce sync.Once
	releaseProceed := func() { releaseOnce.Do(func() { close(proceed) }) }
	defer releaseProceed()

	q := manager.ensureAutoBiographyQueue()
	q.mu.Lock()
	q.testItemHook = func(artistID int64) {
		if artistID == creditID {
			observedRunning <- manager.ArtistBiographyAutoQueueStatus(ctx)
			<-proceed
		}
	}
	q.mu.Unlock()

	if !manager.QueueAutoConfirmedArtistBiography(ctx, creditID, "auto_match") {
		t.Fatal("expected pure credit artist to enqueue into auto biography queue")
	}
	select {
	case st := <-observedRunning:
		if st.Running != 1 || st.CurrentArtist != "AutoQueueCredit" {
			t.Fatalf("in-flight status = %+v, want running=1 currentArtist=AutoQueueCredit", st)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for auto biography worker to claim credit artist")
	}
	releaseProceed()
	manager.Wait()

	finalStatus := manager.ArtistBiographyAutoQueueStatus(ctx)
	if finalStatus.Pending != 0 || finalStatus.Running != 0 || finalStatus.Failed != 0 || finalStatus.Processed != 1 || finalStatus.Filled != 1 {
		t.Fatalf("final status = %+v, want drained processed=1 filled=1", finalStatus)
	}
	detail, err := manager.store.ArtistDetail(ctx, creditID)
	if err != nil || !strings.Contains(detail.Biography, "幕后作曲家简介") {
		t.Fatalf("credit detail bio = %q err=%v", detail.Biography, err)
	}
}

func TestArtistBiographyAutoQueueCooldownDeferralAndForceRefresh(t *testing.T) {
	bt := newBioTransport()
	bt.mbBody = bioMBBody
	bt.wikidataBody = bioWikidataBody
	bt.wikiExtract = "冷却恢复后自动重试补全的简介。"

	manager, _ := bioBackfillManager(t, bt, "Vocalist")
	ctx := context.Background()
	lib, err := manager.store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.store.ImportTrack(ctx, storage.ImportInput{
		LibraryID: lib.ID, RelativePath: "retrybio/1.flac", FileSize: 1, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title: "Retry Song", Album: "Retry OST", Artists: []string{"Vocalist"}, AlbumArtists: []string{"Vocalist"},
			Lyricist: "RetryCredit", DiscNumber: 1, TrackNumber: 1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	creditID := bioArtistID(t, manager.store, "RetryCredit")
	confirmBioIdentity(t, manager.store, creditID, "mbid-retry-credit")

	// Seed fresh pre-confirmation missing rows: manual_confirm must STILL force a fresh lookup
	// after the cooldown expires rather than skipping on stale pre-confirmation caches.
	for _, lang := range []string{"zh", "ja", "en"} {
		if err := manager.store.UpsertArtistBiography(ctx, creditID, storage.ArtistBiography{
			Source: "wikipedia", Language: lang, Status: "missing",
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-trigger short shared cooldown on wikipedia (1s) and set fast retry backoff (1s).
	manager.NoteRateLimited("wikipedia", 1*time.Second)
	q := manager.ensureAutoBiographyQueue()
	q.mu.Lock()
	q.retryBackoff = func(int) time.Duration { return 1 * time.Second }
	q.mu.Unlock()

	if !manager.QueueAutoConfirmedArtistBiography(ctx, creditID, "manual_confirm") {
		t.Fatal("expected RetryCredit to enqueue")
	}

	// Wait for first attempt to observe cooldown and defer without calling Wikipedia or charging attempts.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stats, _ := manager.store.ArtistBiographyAutoQueueStats(ctx)
		if stats.Pending == 1 && stats.Running == 0 && stats.NextRetryAt != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if bt.wikiReqs.Load() != 0 {
		t.Fatalf("cooldown pre-check must prevent Wikipedia call while blocked, got %d", bt.wikiReqs.Load())
	}

	// After the 1s cooldown expires, timer wakes the worker, force-refreshes past the old missing cache, and fills!
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		st := manager.ArtistBiographyAutoQueueStatus(ctx)
		if st.Pending == 0 && st.Running == 0 && st.Filled == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	manager.Wait()

	finalStatus := manager.ArtistBiographyAutoQueueStatus(ctx)
	if finalStatus.Filled != 1 || finalStatus.Pending != 0 || finalStatus.Failed != 0 {
		t.Fatalf("expected auto-retry success after cooldown, got %+v", finalStatus)
	}
	detail, err := manager.store.ArtistDetail(ctx, creditID)
	if err != nil || !strings.Contains(detail.Biography, "自动重试补全的简介") {
		t.Fatalf("retried detail bio = %q err=%v", detail.Biography, err)
	}
}

func TestArtistBiographyAutoQueueMergeTransferAndTerminalFailure(t *testing.T) {
	// Part 1: Merging a queued artist before processing transfers work to the canonical target.
	bt := newBioTransport()
	bt.mbBody = bioMBBody
	bt.wikidataBody = bioWikidataBody
	bt.wikiExtract = "合并目标继承补全的简介。"
	manager, srcID := bioBackfillManager(t, bt, "MergeSourceBio")
	ctx := context.Background()
	dstID := bioImportArtist(t, manager.store, "MergeTargetBio")
	confirmBioIdentity(t, manager.store, srcID, "mbid-merge-src")

	if ok, err := manager.store.EnqueueArtistBiographyAutoQueue(ctx, srcID, "auto_match"); err != nil || !ok {
		t.Fatalf("enqueue src: (%v, %v)", ok, err)
	}
	if _, err := manager.store.MergeArtists(ctx, srcID, dstID); err != nil {
		t.Fatal(err)
	}
	manager.WakeAutoBiographyQueue()
	manager.Wait()

	detail, err := manager.store.ArtistDetail(ctx, dstID)
	if err != nil || !strings.Contains(detail.Biography, "合并目标继承补全的简介") {
		t.Fatalf("expected canonical target to receive transferred bio refresh, got bio=%q err=%v", detail.Biography, err)
	}

	// Part 2: Persistent transient 500 failure exhausts 3 attempts and marks row failed without writing missing rows.
	btFail := newBioTransport()
	btFail.mbBody = bioMBBody
	btFail.wikidataBody = bioWikidataBody
	var failCalls atomic.Int32
	btFail.onRequest = func(r *http.Request) {
		if strings.Contains(r.URL.Host, "wikipedia.org") {
			failCalls.Add(1)
			btFail.wikiStatus.Store(http.StatusInternalServerError)
		}
	}
	manager2, failID := bioBackfillManager(t, btFail, "AlwaysFailBio")
	confirmBioIdentity(t, manager2.store, failID, "mbid-always-fail")
	q2 := manager2.ensureAutoBiographyQueue()
	q2.mu.Lock()
	q2.retryBackoff = func(int) time.Duration { return 1 * time.Second }
	q2.mu.Unlock()

	if !manager2.QueueAutoConfirmedArtistBiography(ctx, failID, "auto_match") {
		t.Fatal("expected AlwaysFailBio to enqueue")
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := manager2.ArtistBiographyAutoQueueStatus(ctx)
		if st.Failed == 1 && st.Pending == 0 && st.Running == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	manager2.Wait()
	st2 := manager2.ArtistBiographyAutoQueueStatus(ctx)
	if st2.Failed != 1 || st2.Errored != 1 || st2.Pending != 0 {
		t.Fatalf("expected terminal failure after 3 attempts, got %+v", st2)
	}
	if rows := bioRowCount(t, manager2, failID); rows != 0 {
		t.Fatalf("failed attempts must not persist missing negative cache, got %d", rows)
	}
	if failCalls.Load() < 3 {
		t.Fatalf("expected at least 3 failed attempts, got %d", failCalls.Load())
	}

	// Subsequent manual refresh succeeds and clears the stale failed queue entry.
	btFail.onRequest = nil
	btFail.wikiStatus.Store(http.StatusOK)
	btFail.wikiExtract = "手动刷新恢复的简介。"
	if err := manager2.RefreshArtistBiographies(ctx, failID, true); err != nil {
		t.Fatalf("manual recovery refresh: %v", err)
	}
	stAfterRecovery := manager2.ArtistBiographyAutoQueueStatus(ctx)
	if stAfterRecovery.Failed != 0 {
		t.Fatalf("expected failed count cleared after manual recovery, got %+v", stAfterRecovery)
	}
}

func TestArtistBiographyAutoQueueStartupRecovery(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "recover_bio_queue.db")
	store, err := storage.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureLibrary(ctx, "Test", "/music"); err != nil {
		t.Fatal(err)
	}
	lib, err := store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ImportTrack(ctx, storage.ImportInput{
		LibraryID: lib.ID, RelativePath: "rec/1.flac", FileSize: 1, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title: "T", Album: "A", Artists: []string{"RecSinger"}, AlbumArtists: []string{"RecSinger"},
			Arranger: "RecoveredCredit", DiscNumber: 1, TrackNumber: 1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	creditID := bioArtistID(t, store, "RecoveredCredit")
	confirmBioIdentity(t, store, creditID, "mbid-recover-1")

	if ok, err := store.EnqueueArtistBiographyAutoQueue(ctx, creditID, "auto_match"); err != nil || !ok {
		t.Fatalf("enqueue: (%v, %v)", ok, err)
	}
	if _, err := store.ClaimNextArtistBiographyAutoQueueItem(ctx); err != nil {
		t.Fatalf("claim to simulate crash while running: %v", err)
	}

	// Creating a new Manager simulates server restart: running row must recover to pending.
	baseCtx, cancel := context.WithCancel(context.Background())
	bt := newBioTransport()
	bt.mbBody = bioMBBody
	bt.wikidataBody = bioWikidataBody
	bt.wikiExtract = "服务重启恢复后补全的简介。"

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := New(baseCtx, store, logger, t.TempDir())
	manager.client = &http.Client{Transport: roundTripFunc(bt.roundTrip), Timeout: 5 * time.Second}
	manager.sleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() {
		cancel()
		manager.Wait()
	})

	stats, err := store.ArtistBiographyAutoQueueStats(ctx)
	if err != nil || stats.Pending != 1 || stats.Running != 0 {
		t.Fatalf("expected startup recovery running->pending, got %+v err=%v", stats, err)
	}

	manager.WakeAutoBiographyQueue()
	manager.Wait()

	detail, err := store.ArtistDetail(ctx, creditID)
	if err != nil || !strings.Contains(detail.Biography, "服务重启恢复后补全的简介") {
		t.Fatalf("recovered detail bio = %q err=%v", detail.Biography, err)
	}
}

func TestArtistBiographyAutoQueueRetryWakesWorkerAndStateGuard(t *testing.T) {
	bt := newBioTransport()
	bt.mbBody = bioMBBody
	bt.wikidataBody = bioWikidataBody
	bt.wikiExtract = "重试唤醒后补全的简介。"
	manager, oneID := bioBackfillManager(t, bt, "RetryBioOne")
	ctx := context.Background()
	twoID := bioImportArtist(t, manager.store, "RetryBioTwo")
	runningID := bioImportArtist(t, manager.store, "RunningBioThree")

	confirmBioIdentity(t, manager.store, oneID, "mbid-retry-bio-1")
	confirmBioIdentity(t, manager.store, twoID, "mbid-retry-bio-2")
	confirmBioIdentity(t, manager.store, runningID, "mbid-retry-bio-3")

	for _, id := range []int64{oneID, twoID, runningID} {
		if ok, err := manager.store.EnqueueArtistBiographyAutoQueue(ctx, id, "auto_match"); err != nil || !ok {
			t.Fatalf("enqueue %d: (%v, %v)", id, ok, err)
		}
	}
	for _, id := range []int64{oneID, twoID} {
		for a := 0; a < 3; a++ {
			if _, err := manager.store.RetryArtistBiographyAutoQueueItem(ctx, id, 1, time.Second, 3, "timeout"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := manager.store.ClaimNextArtistBiographyAutoQueueItem(ctx); err != nil {
		t.Fatal(err)
	}

	// State guard: retrying a running item returns Matched=false, Status="running" without clobbering.
	runRes, err := manager.RetryFailedArtistBiographyAutoQueueItem(ctx, runningID)
	if err != nil || runRes.Matched || runRes.Status != "running" {
		t.Fatalf("retry running = (%+v, %v), want matched=false status=running", runRes, err)
	}

	// Single retry on oneID transitions to pending, wakes worker, and fills biography (leaving twoID failed).
	res1, err := manager.RetryFailedArtistBiographyAutoQueueItem(ctx, oneID)
	if err != nil || !res1.Matched || res1.Status != "pending" {
		t.Fatalf("retry oneID = (%+v, %v)", res1, err)
	}
	manager.Wait()
	d1, err := manager.store.ArtistDetail(ctx, oneID)
	if err != nil || !strings.Contains(d1.Biography, "重试唤醒后补全的简介") {
		t.Fatalf("oneID bio after retry = %q err=%v", d1.Biography, err)
	}
	stats, err := manager.store.ArtistBiographyAutoQueueStats(ctx)
	if err != nil || stats.Failed != 1 || stats.Running != 1 {
		t.Fatalf("stats after single retry = (%+v, %v), want failed=1 running=1", stats, err)
	}

	// Bulk retry explicit IDs [twoID, runningID] affects only twoID and wakes worker.
	affected, err := manager.RetryFailedArtistBiographyAutoQueueItems(ctx, []int64{twoID, runningID})
	if err != nil || affected != 1 {
		t.Fatalf("bulk retry = (%d, %v), want 1", affected, err)
	}
	manager.Wait()
	d2, err := manager.store.ArtistDetail(ctx, twoID)
	if err != nil || !strings.Contains(d2.Biography, "重试唤醒后补全的简介") {
		t.Fatalf("twoID bio after bulk retry = %q err=%v", d2.Biography, err)
	}
	stats, err = manager.store.ArtistBiographyAutoQueueStats(ctx)
	if err != nil || stats.Failed != 0 || stats.Running != 1 {
		t.Fatalf("final stats = (%+v, %v), want failed=0 running=1", stats, err)
	}
}
