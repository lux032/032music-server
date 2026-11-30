package loudness

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func TestStatsCacheSWRNonBlockingAndFailureSummary(t *testing.T) {
	ctx := context.Background()
	store, err := storage.Open(filepath.Join(t.TempDir(), "loudness_swr.db"))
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
	for i := 1; i <= 2; i++ {
		if err := store.ImportTrack(ctx, storage.ImportInput{
			LibraryID: lib.ID, RelativePath: "t" + string(rune('0'+i)) + ".flac", FileSize: 100, ModifiedAtNS: int64(i),
			Metadata: metadata.AudioMetadata{Title: "T", Album: "Al", Artists: []string{"A"}, AlbumArtists: []string{"A"}, DiscNumber: 1, TrackNumber: i},
		}); err != nil {
			t.Fatal(err)
		}
	}

	var clockMu sync.Mutex
	curNow := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	svc := New(store, nil, Options{
		// Nil measurer keeps worker idle while Start sets lifecycle context for SWR.
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curNow
		},
	})
	runCtx, cancel := context.WithCancel(ctx)
	svc.Start(runCtx)
	defer func() {
		cancel()
		svc.Wait()
	}()

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			snap, err := svc.Snapshot(ctx)
			if err != nil || snap.Stats == nil || snap.Stats.Eligible != 2 {
				t.Errorf("cold Snapshot = %+v err=%v", snap, err)
			}
		}()
	}
	wg.Wait()

	if err := store.ImportTrack(ctx, storage.ImportInput{
		LibraryID: lib.ID, RelativePath: "t3.flac", FileSize: 100, ModifiedAtNS: 3,
		Metadata: metadata.AudioMetadata{Title: "T3", Album: "Al", Artists: []string{"A"}, AlbumArtists: []string{"A"}, DiscNumber: 1, TrackNumber: 3},
	}); err != nil {
		t.Fatal(err)
	}
	clockMu.Lock()
	curNow = curNow.Add(statsIdleTTL + time.Second)
	clockMu.Unlock()

	first, err := svc.Snapshot(ctx)
	if err != nil || first.Stats == nil || first.Stats.Eligible != 2 {
		t.Fatalf("SWR expected stale Eligible=2 immediately, got %+v err=%v", first, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := svc.Snapshot(ctx)
		if err == nil && snap.Stats != nil && snap.Stats.Eligible == 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	refreshed, err := svc.Snapshot(ctx)
	if err != nil || refreshed.Stats == nil || refreshed.Stats.Eligible != 3 {
		t.Fatalf("async SWR refresh did not converge to Eligible=3: %+v err=%v", refreshed, err)
	}

	perm, retry, err := svc.FailureSummary(ctx)
	if err != nil || perm != 0 || retry != 0 {
		t.Fatalf("FailureSummary = (%d,%d) err=%v, want (0,0)", perm, retry, err)
	}
}
