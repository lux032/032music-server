package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func TestDashboardStatisticsCacheAndWriteInvalidation(t *testing.T) {
	ctx := context.Background()
	app, store, _ := setupTestApp(t)
	cookie := loginCookie(t, app)
	handler := app.Handler()

	var clockMu sync.Mutex
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	app.statsCache.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	var libID int64
	if err := store.EnsureLibrary(ctx, "StatsLib", "/music"); err != nil {
		t.Fatal(err)
	}
	lib, err := store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	libID = lib.ID

	if err := store.ImportTrack(ctx, storage.ImportInput{
		LibraryID: libID, RelativePath: "st/01.flac", FileSize: 100, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{Title: "S1", Album: "StatsAlb", Artists: []string{"StatsArt"}, AlbumArtists: []string{"StatsArt"}, DiscNumber: 1, TrackNumber: 1},
	}); err != nil {
		t.Fatal(err)
	}

	// Warm cache concurrently via /admin/status.
	getStatus := func() storage.Statistics {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/admin/status", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /admin/status = %d: %s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Statistics storage.Statistics `json:"statistics"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("unmarshal /admin/status: %v", err)
		}
		return payload.Statistics
	}

	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := getStatus()
			if st.Tracks != 1 || st.Albums != 1 {
				t.Errorf("concurrent /admin/status = %+v, want tracks=1 albums=1", st)
			}
		}()
	}
	wg.Wait()

	// Direct DB mutation within idle TTL returns cached value (tracks=1).
	if err := store.ImportTrack(ctx, storage.ImportInput{
		LibraryID: libID, RelativePath: "st/02.flac", FileSize: 100, ModifiedAtNS: 2,
		Metadata: metadata.AudioMetadata{Title: "S2", Album: "StatsAlb", Artists: []string{"StatsArt"}, AlbumArtists: []string{"StatsArt"}, DiscNumber: 1, TrackNumber: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if cached := getStatus(); cached.Tracks != 1 {
		t.Fatalf("expected cached Tracks=1 within idle TTL, got %d", cached.Tracks)
	}

	// Rejected (401/403/404) or unrelated POST requests must NOT evict the cache.
	unauthPost := httptest.NewRecorder()
	handler.ServeHTTP(unauthPost, httptest.NewRequest(http.MethodPost, "/admin/playlists", strings.NewReader("name=NoAuth")))
	badCSRF := httptest.NewRequest(http.MethodPost, "/admin/playlists", strings.NewReader("csrfToken=bad&name=BadCSRF"))
	badCSRF.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badCSRF.AddCookie(cookie)
	badCSRFRec := httptest.NewRecorder()
	handler.ServeHTTP(badCSRFRec, badCSRF)
	if badCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF status = %d, want 403", badCSRFRec.Code)
	}
	if stillCached := getStatus(); stillCached.Tracks != 1 {
		t.Fatalf("rejected POST evicted statistics cache: Tracks=%d, want 1", stillCached.Tracks)
	}

	// scanCacheKey ignores volatile file progress counters during an active scan.
	k1 := scanCacheKey(storage.ScanJob{ID: 7, Status: "running", StartedAt: "2026-11-30T12:00:00Z", ProcessedFiles: 10})
	k2 := scanCacheKey(storage.ScanJob{ID: 7, Status: "running", StartedAt: "2026-11-30T12:00:00Z", ProcessedFiles: 45, SkippedFiles: 3})
	if k1 != k2 {
		t.Fatalf("scanCacheKey should stay stable across progress counters: %q != %q", k1, k2)
	}

	// An HTTP state-changing POST immediately invalidates the statistics cache.
	dashHTML := getAdmin(t, handler, cookie, "/admin")
	csrfMarker := `name="csrf-token" content="`
	idx := strings.Index(dashHTML, csrfMarker)
	if idx < 0 {
		t.Fatal("csrf meta tag missing")
	}
	rest := dashHTML[idx+len(csrfMarker):]
	csrf := rest[:strings.IndexByte(rest, '"')]
	form := strings.NewReader("csrfToken=" + csrf + "&name=FavPL")
	postReq := httptest.NewRequest(http.MethodPost, "/admin/playlists", form)
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.AddCookie(cookie)
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /admin/playlists = %d: %s", postRec.Code, postRec.Body.String())
	}

	fresh := getStatus()
	if fresh.Tracks != 2 || fresh.Playlists != 1 {
		t.Fatalf("after HTTP write /admin/status = %+v, want tracks=2 playlists=1", fresh)
	}

	// Advance past idle TTL after another direct DB change -> refreshes automatically.
	if err := store.ImportTrack(ctx, storage.ImportInput{
		LibraryID: libID, RelativePath: "st/03.flac", FileSize: 100, ModifiedAtNS: 3,
		Metadata: metadata.AudioMetadata{Title: "S3", Album: "StatsAlb", Artists: []string{"StatsArt"}, AlbumArtists: []string{"StatsArt"}, DiscNumber: 1, TrackNumber: 3},
	}); err != nil {
		t.Fatal(err)
	}
	clockMu.Lock()
	now = now.Add(statsCacheIdleTTL + time.Second)
	clockMu.Unlock()
	if expired := getStatus(); expired.Tracks != 3 {
		t.Fatalf("after TTL expiry /admin/status Tracks = %d, want 3", expired.Tracks)
	}
}
