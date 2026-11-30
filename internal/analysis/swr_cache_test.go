package analysis

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func TestStatsCacheSWRNonBlockingAndFailureSummary(t *testing.T) {
	fx := newFixture(t, 2, Options{CalibrationTarget: 10, MinCalibration: 10})
	// Use a thread-safe clock for concurrent Start + Snapshot calls.
	var clockMu sync.Mutex
	curNow := fx.now
	fx.svc.opts.Now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	// Start lifecycle context first, then set a known analysis version.
	runCtx, cancel := context.WithCancel(fx.ctx)
	fx.svc.Start(runCtx)
	defer func() {
		cancel()
		fx.svc.Wait()
	}()
	fx.svc.mu.Lock()
	fx.svc.version = fakeVersion
	fx.svc.mu.Unlock()

	// Warm the cache via concurrent cold callers (single-flight).
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			snap, err := fx.svc.Snapshot(fx.ctx)
			if err != nil || snap.Stats == nil || snap.Stats.Eligible != 2 {
				t.Errorf("cold Snapshot = %+v err=%v", snap, err)
			}
		}()
	}
	wg.Wait()

	// Import a third track directly in DB and expire idle TTL (> 45s).
	lib, err := fx.store.LibraryByRoot(fx.ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.store.ImportTrack(fx.ctx, storage.ImportInput{
		LibraryID: lib.ID, RelativePath: "Extra/3.flac", FileSize: 10, ModifiedAtNS: 3,
		Metadata: metadata.AudioMetadata{Title: "T3", Album: "Al", Artists: []string{"A"}, AlbumArtists: []string{"A"}, DiscNumber: 1, TrackNumber: 3},
	}); err != nil {
		t.Fatal(err)
	}
	clockMu.Lock()
	curNow = curNow.Add(statsIdleTTL + time.Second)
	clockMu.Unlock()

	// SWR must immediately return the previous valid snapshot (Eligible=2) and
	// refresh asynchronously to Eligible=3.
	first, err := fx.svc.Snapshot(fx.ctx)
	if err != nil || first.Stats == nil {
		t.Fatalf("stale Snapshot: %+v err=%v", first, err)
	}
	if first.Stats.Eligible != 2 {
		t.Fatalf("SWR expected stale Eligible=2 immediately, got %d", first.Stats.Eligible)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := fx.svc.Snapshot(fx.ctx)
		if err == nil && snap.Stats != nil && snap.Stats.Eligible == 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	refreshed, err := fx.svc.Snapshot(fx.ctx)
	if err != nil || refreshed.Stats == nil || refreshed.Stats.Eligible != 3 {
		t.Fatalf("async SWR refresh did not converge to Eligible=3: %+v err=%v", refreshed, err)
	}

	// FailureSummary reads directly from audio_analysis_failures.
	perm, retry, err := fx.svc.FailureSummary(fx.ctx)
	if err != nil || perm != 0 || retry != 0 {
		t.Fatalf("FailureSummary = (%d,%d) err=%v, want (0,0)", perm, retry, err)
	}
}
