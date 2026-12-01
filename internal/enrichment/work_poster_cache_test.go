package enrichment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/storage"
)

func TestCachedWorkPosterMemoryIndexAndInvalidation(t *testing.T) {
	store := batch8Store(t)
	ctx := context.Background()
	urlA := "https://example.com/poster-a.jpg"
	urlB := "https://example.com/poster-b.png"
	urlC := "https://example.com/poster-c.webp"

	if _, err := store.CreateWork(ctx, storage.WorkInput{Title: "Work A", Type: "anime", PosterURL: urlA}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateWork(ctx, storage.WorkInput{Title: "Work B", Type: "anime", PosterURL: urlB}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateWork(ctx, storage.WorkInput{Title: "Work C", Type: "anime", PosterURL: urlC}); err != nil {
		t.Fatal(err)
	}

	m := batch8Manager(t, store)
	dir := m.workPosterDirectory()

	// Empty / non-existent directory reports ErrNotExist and loads empty index.
	if _, _, err := m.CachedWorkPoster(urlA); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing dir err = %v, want ErrNotExist", err)
	}

	// Write poster A externally and verify miss refreshes index via directory mtime.
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	keyA := fmt.Sprintf("%x", sha256.Sum256([]byte(urlA)))
	pathA := filepath.Join(dir, keyA+".jpg")
	if err := os.WriteFile(pathA, []byte("jpeg-bytes"), 0o640); err != nil {
		t.Fatal(err)
	}
	// Non-poster temp file must be ignored by ReadDir indexing.
	if err := os.WriteFile(filepath.Join(dir, keyA+".tmp"), []byte("tmp"), 0o640); err != nil {
		t.Fatal(err)
	}

	gotPath, gotMIME, err := m.CachedWorkPoster(urlA)
	if err != nil || gotPath != pathA || gotMIME != "image/jpeg" {
		t.Fatalf("first lookup A: path=%q mime=%q err=%v", gotPath, gotMIME, err)
	}

	// Memory hit serves directly from index even before invalidation.
	if err := os.Remove(pathA); err != nil {
		t.Fatal(err)
	}
	if gotPath, gotMIME, err := m.CachedWorkPoster(urlA); err != nil || gotPath != pathA || gotMIME != "image/jpeg" {
		t.Fatalf("expected in-memory cache hit before invalidation, got path=%q mime=%q err=%v", gotPath, gotMIME, err)
	}

	// Simulate ENOENT invalidation on open failure; subsequent lookup misses cleanly.
	m.InvalidateWorkPoster(urlA)
	// Ensure directory mtime advances cleanly for external change detection.
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(dir, future, future)
	if _, _, err := m.CachedWorkPoster(urlA); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after invalidation err = %v, want ErrNotExist", err)
	}

	// Record a newly written poster via recordCachedWorkPoster (the CacheWorkPoster write path).
	keyB := fmt.Sprintf("%x", sha256.Sum256([]byte(urlB)))
	pathB := filepath.Join(dir, keyB+".png")
	if err := os.WriteFile(pathB, []byte("png-bytes"), 0o640); err != nil {
		t.Fatal(err)
	}
	m.recordCachedWorkPoster(keyB, ".png", "image/png")
	if gotPath, gotMIME, err := m.CachedWorkPoster(urlB); err != nil || gotPath != pathB || gotMIME != "image/png" {
		t.Fatalf("recorded write B: path=%q mime=%q err=%v", gotPath, gotMIME, err)
	}

	// External addition of C with updated directory mtime is picked up by WorkPosterCacheStats and CachedWorkPoster.
	keyC := fmt.Sprintf("%x", sha256.Sum256([]byte(urlC)))
	pathC := filepath.Join(dir, keyC+".webp")
	if err := os.WriteFile(pathC, []byte("webp-bytes"), 0o640); err != nil {
		t.Fatal(err)
	}
	later := future.Add(2 * time.Second)
	_ = os.Chtimes(dir, later, later)

	cached, total, err := m.WorkPosterCacheStats(ctx)
	if err != nil || cached != 2 || total != 3 {
		t.Fatalf("stats cached=%d total=%d err=%v, want 2/3", cached, total, err)
	}
	if gotPath, gotMIME, err := m.CachedWorkPoster(urlC); err != nil || gotPath != pathC || gotMIME != "image/webp" {
		t.Fatalf("external add C: path=%q mime=%q err=%v", gotPath, gotMIME, err)
	}

	// Concurrent reads, stats, writes, and invalidations must remain race-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _, _ = m.CachedWorkPoster(urlB)
				_, _, _ = m.CachedWorkPoster(urlA)
				if idx%2 == 0 {
					_, _, _ = m.WorkPosterCacheStats(ctx)
				} else {
					m.recordCachedWorkPoster(keyB, ".png", "image/png")
					m.InvalidateWorkPoster("https://example.com/nonexistent.jpg")
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestWorkPosterFailuresPersistAcrossRestartAndClearOnRetry(t *testing.T) {
	store := batch8Store(t)
	ctx := context.Background()
	imgDir := filepath.Join(t.TempDir(), "artist-images")
	goodPNG := makeAvatarPNG(t, 200, 200)

	urlRetry := "http://93.184.216.34/posters/retry.png?api_key=poster-secret-1"
	urlExt := "http://93.184.216.34/posters/ext.png"
	wRetry, err := store.CreateWork(ctx, storage.WorkInput{Title: "葬送のフリーレン", Type: "anime", PosterURL: urlRetry})
	if err != nil {
		t.Fatal(err)
	}
	wExt, err := store.CreateWork(ctx, storage.WorkInput{Title: "ぼっち・ざ・ろっく！", Type: "anime", PosterURL: urlExt})
	if err != nil {
		t.Fatal(err)
	}

	var retryReady atomic.Bool
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/posters/retry.png" {
			if retryReady.Load() {
				return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"image/png"}}, goodPNG), nil
			}
			return cannedResponse(http.StatusServiceUnavailable, http.Header{}, "upstream unavailable"), nil
		}
		if r.URL.Path == "/posters/ext.png" {
			return cannedResponse(http.StatusForbidden, http.Header{}, "forbidden"), nil
		}
		return cannedResponse(http.StatusNotFound, http.Header{}, "not found"), nil
	})

	newMgr := func() *Manager {
		baseCtx, cancel := context.WithCancel(context.Background())
		m := New(baseCtx, store, nil, imgDir)
		m.client = &http.Client{Transport: transport, Timeout: 5 * time.Second}
		m.bangumiPace = time.Millisecond
		m.SetPosterBackfillEnabled(false)
		t.Cleanup(func() {
			cancel()
			m.Wait()
		})
		return m
	}

	m1 := newMgr()
	if err := m1.CacheWorkPoster(ctx, wRetry.ID); err == nil {
		t.Fatal("expected wRetry poster download to fail on 503")
	}
	if err := m1.CacheWorkPoster(ctx, wExt.ID); err == nil {
		t.Fatal("expected wExt poster download to fail on 403")
	}

	// Simulate server restart with a brand new Manager backed by the same SQLite DB.
	m2 := newMgr()
	cnt, err := m2.CountWorkPosterFailures(ctx)
	if err != nil || cnt != 2 {
		t.Fatalf("CountWorkPosterFailures after restart = (%d, %v), want 2", cnt, err)
	}
	page, err := m2.ListWorkPosterFailures(ctx, 20, 0)
	if err != nil || page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("ListWorkPosterFailures after restart = (%+v, %v)", page, err)
	}
	for _, it := range page.Items {
		if strings.Contains(it.Error, "poster-secret-1") {
			t.Fatalf("leaked api_key in poster failure: %+v", it)
		}
	}

	// Place wExt poster directly on disk -> ListWorkPosterFailures lazily prunes it!
	extKey := fmt.Sprintf("%x", sha256.Sum256([]byte(urlExt)))
	if err := os.MkdirAll(m2.workPosterDirectory(), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m2.workPosterDirectory(), extKey+".png"), []byte(goodPNG), 0o640); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(m2.workPosterDirectory(), later, later)
	pageAfterExt, err := m2.ListWorkPosterFailures(ctx, 20, 0)
	if err != nil || pageAfterExt.Total != 1 || len(pageAfterExt.Items) != 1 || pageAfterExt.Items[0].WorkID != wRetry.ID {
		t.Fatalf("expected wExt lazily pruned after disk cache, got (%+v, %v)", pageAfterExt, err)
	}

	// Single retry while still failing updates error cleanly.
	if err := m2.RetryWorkPoster(ctx, wRetry.ID); err == nil {
		t.Fatal("expected RetryWorkPoster to fail while upstream still 503")
	}
	if cnt, err := m2.CountWorkPosterFailures(ctx); err != nil || cnt != 1 {
		t.Fatalf("count after failed retry = (%d, %v), want 1", cnt, err)
	}

	// Flip upstream to 200 PNG -> RetryWorkPoster caches poster and deletes failure row!
	retryReady.Store(true)
	if err := m2.RetryWorkPoster(ctx, wRetry.ID); err != nil {
		t.Fatalf("RetryWorkPoster succeeded path err = %v", err)
	}
	if _, _, err := m2.CachedWorkPoster(urlRetry); err != nil {
		t.Fatalf("expected wRetry poster cached on disk, err=%v", err)
	}
	if cnt, err := m2.CountWorkPosterFailures(ctx); err != nil || cnt != 0 {
		t.Fatalf("count after successful retry = (%d, %v), want 0", cnt, err)
	}
	if err := m2.RetryWorkPoster(ctx, 999999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing work RetryWorkPoster err = %v, want ErrNoRows", err)
	}
}

func TestWorkPosterConcurrentURLChangeDoesNotOverwriteOrClear(t *testing.T) {
	store := batch8Store(t)
	ctx := context.Background()
	imgDir := filepath.Join(t.TempDir(), "artist-images")
	goodPNG := makeAvatarPNG(t, 200, 200)

	oldURL := "http://93.184.216.34/posters/old-v1.png"
	newURL := "http://93.184.216.34/posters/new-v2.png"
	w, err := store.CreateWork(ctx, storage.WorkInput{Title: "Race Poster Work", Type: "anime", PosterURL: oldURL})
	if err != nil {
		t.Fatal(err)
	}

	var mode atomic.Int32 // 1 = oldURL fails after concurrent URL change; 2 = oldURL succeeds after concurrent URL change
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/posters/old-v1.png" {
			// Concurrently update works.poster_url to newURL and record newURL's failure while oldURL download is in flight.
			if _, err := store.UpdateWork(ctx, w.ID, storage.WorkInput{Title: w.Title, Type: "anime", PosterURL: newURL}); err != nil {
				t.Errorf("concurrent UpdateWork: %v", err)
			}
			if _, err := store.UpsertWorkPosterFailureGuarded(ctx, w.ID, w.Title, newURL, "newURL 403 error"); err != nil {
				t.Errorf("seed newURL failure: %v", err)
			}
			if mode.Load() == 1 {
				return cannedResponse(http.StatusServiceUnavailable, http.Header{}, "oldURL 503"), nil
			}
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"image/png"}}, goodPNG), nil
		}
		return cannedResponse(http.StatusNotFound, http.Header{}, "not found"), nil
	})

	baseCtx, cancel := context.WithCancel(context.Background())
	m := New(baseCtx, store, nil, imgDir)
	m.client = &http.Client{Transport: transport, Timeout: 5 * time.Second}
	m.SetPosterBackfillEnabled(false)
	t.Cleanup(func() {
		cancel()
		m.Wait()
	})

	// Case 1: oldURL fails after works.poster_url changed -> MUST NOT overwrite newURL's error!
	mode.Store(1)
	if err := m.CacheWorkPoster(ctx, w.ID); err == nil {
		t.Fatal("expected oldURL download to fail")
	}
	page, err := store.ListWorkPosterFailures(ctx, 10, 0)
	if err != nil || page.Total != 1 || page.Items[0].Error != "newURL 403 error" {
		t.Fatalf("stale oldURL failure overwrote newURL failure: (%+v, %v)", page, err)
	}

	// Case 2: reset back to oldURL, then oldURL SUCCEEDS while works.poster_url changed to newURL -> MUST NOT delete newURL's failure!
	if _, err := store.UpdateWork(ctx, w.ID, storage.WorkInput{Title: w.Title, Type: "anime", PosterURL: oldURL}); err != nil {
		t.Fatal(err)
	}
	mode.Store(2)
	if err := m.CacheWorkPoster(ctx, w.ID); err != nil {
		t.Fatalf("expected oldURL download to succeed, got %v", err)
	}
	page, err = store.ListWorkPosterFailures(ctx, 10, 0)
	if err != nil || page.Total != 1 || page.Items[0].Error != "newURL 403 error" {
		t.Fatalf("stale oldURL success cleared newURL failure: (%+v, %v)", page, err)
	}

	// Case 3: oldURL is now cached on disk, while works.poster_url is newURL -> PruneCachedWorkPosterFailures MUST NOT clear newURL's failure!
	pruned, err := m.PruneCachedWorkPosterFailures(ctx)
	if err != nil || pruned != 0 {
		t.Fatalf("PruneCachedWorkPosterFailures = (%d, %v), want 0", pruned, err)
	}
	page, err = store.ListWorkPosterFailures(ctx, 10, 0)
	if err != nil || page.Total != 1 || page.Items[0].Error != "newURL 403 error" {
		t.Fatalf("newURL failure should still remain after prune: (%+v, %v)", page, err)
	}
}
