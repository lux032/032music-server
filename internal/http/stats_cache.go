package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lux032/032music-server/internal/storage"
)

const (
	statsCacheIdleTTL     = 15 * time.Second
	statsCacheScanningTTL = 2 * time.Second
	statsQueryTimeout     = 30 * time.Second
)

type statsFlight struct {
	done    chan struct{}
	scanKey string
	gen     uint64
	stats   storage.Statistics
	err     error
}

type statsCacheState struct {
	mu      sync.Mutex
	valid   bool
	stats   storage.Statistics
	at      time.Time
	scanKey string
	gen     uint64
	flight  *statsFlight
	now     func() time.Time
}

// scanCacheKey identifies the scan lifecycle phase without volatile per-file
// progress counters so concurrent readers during a scan share the 2s cache.
func scanCacheKey(job storage.ScanJob) string {
	return fmt.Sprintf("%d:%s:%s:%s", job.ID, job.Status, job.StartedAt, job.FinishedAt)
}

func (a *App) statsCacheNow() time.Time {
	if a.statsCache.now != nil {
		return a.statsCache.now()
	}
	return time.Now()
}

func (a *App) statsCacheTTL() time.Duration {
	if a.scanner != nil && a.scanner.Running() {
		return statsCacheScanningTTL
	}
	return statsCacheIdleTTL
}

// InvalidateStatisticsCache drops the cached dashboard/status library statistics
// so the next reader fetches fresh counts immediately.
func (a *App) InvalidateStatisticsCache() {
	a.statsCache.mu.Lock()
	a.statsCache.valid = false
	a.statsCache.at = time.Time{}
	a.statsCache.scanKey = ""
	a.statsCache.gen++
	a.statsCache.mu.Unlock()
}

// markPipelineStatsDirty marks background analysis/tagging/loudness caches dirty
// after library-level file changes (scan, purge, delete/merge albums).
func (a *App) markPipelineStatsDirty() {
	if a.audioAnalysis != nil {
		a.audioAnalysis.MarkStatsDirty()
	}
	if a.aiTagging != nil {
		a.aiTagging.MarkStatsDirty()
	}
	if a.loudness != nil {
		a.loudness.MarkStatsDirty()
	}
}

func (a *App) cachedStatistics(ctx context.Context, scanKey string) (storage.Statistics, error) {
	ttl := a.statsCacheTTL()
	for {
		if err := ctx.Err(); err != nil {
			return storage.Statistics{}, err
		}
		now := a.statsCacheNow()
		a.statsCache.mu.Lock()
		keyMatches := scanKey == "" || a.statsCache.scanKey == "" || a.statsCache.scanKey == scanKey
		if a.statsCache.valid && keyMatches && !a.statsCache.at.IsZero() && now.Sub(a.statsCache.at) <= ttl {
			stats := a.statsCache.stats
			if scanKey != "" && a.statsCache.scanKey == "" {
				a.statsCache.scanKey = scanKey
			}
			a.statsCache.mu.Unlock()
			return stats, nil
		}
		if a.statsCache.flight != nil {
			flight := a.statsCache.flight
			a.statsCache.mu.Unlock()
			select {
			case <-flight.done:
				if flight.err != nil {
					if errors.Is(flight.err, context.Canceled) && ctx.Err() == nil {
						continue
					}
					return storage.Statistics{}, flight.err
				}
				// If a write invalidated the cache after this flight started,
				// loop once so the caller sees post-write statistics.
				a.statsCache.mu.Lock()
				staleGen := a.statsCache.gen != flight.gen
				a.statsCache.mu.Unlock()
				if staleGen {
					continue
				}
				return flight.stats, nil
			case <-ctx.Done():
				return storage.Statistics{}, ctx.Err()
			}
		}
		flight := &statsFlight{
			done:    make(chan struct{}),
			scanKey: scanKey,
			gen:     a.statsCache.gen,
		}
		a.statsCache.flight = flight
		a.statsCache.mu.Unlock()

		// Detach the shared recount from the initiating caller's cancellation so
		// one disconnecting client never aborts healthy waiters sharing the flight.
		go func(f *statsFlight) {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statsQueryTimeout)
			defer cancel()
			stats, err := a.store.Statistics(rctx)
			fetchedAt := a.statsCacheNow()
			f.stats = stats
			f.err = err

			a.statsCache.mu.Lock()
			if a.statsCache.flight == f {
				a.statsCache.flight = nil
			}
			if err == nil && a.statsCache.gen == f.gen {
				a.statsCache.stats = stats
				a.statsCache.at = fetchedAt
				a.statsCache.scanKey = f.scanKey
				a.statsCache.valid = true
			}
			a.statsCache.mu.Unlock()
			close(f.done)
		}(flight)

		select {
		case <-flight.done:
			if flight.err != nil {
				return storage.Statistics{}, flight.err
			}
			return flight.stats, nil
		case <-ctx.Done():
			return storage.Statistics{}, ctx.Err()
		}
	}
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusCaptureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func statsMutatingPath(path string) bool {
	for _, prefix := range []string{
		"/admin/scan",
		"/admin/library/",
		"/admin/albums",
		"/admin/tracks",
		"/admin/artists",
		"/admin/matches",
		"/admin/merges",
		"/admin/favorites",
		"/admin/playlists",
		"/admin/backups",
		"/api/v1/favorites",
		"/api/v1/playlists",
		"/api/v1/albums",
		"/api/v1/tracks",
		"/api/v1/artists",
		"/api/v1/library",
		"/api/v1/scan",
	} {
		if path == prefix || strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func (a *App) invalidateStatsOnWrite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if !statsMutatingPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		sw := &statusCaptureWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		code := sw.status
		if code == 0 {
			code = http.StatusOK
		}
		// Only invalidate after a successful mutation response; rejected
		// (401/403/404/405/422/5xx) writes or auth redirects to /admin/login
		// must never evict the shared cache.
		isLoginRedirect := code >= 300 && code < 400 && strings.HasPrefix(sw.Header().Get("Location"), "/admin/login")
		if code >= 200 && code < 400 && !isLoginRedirect {
			a.InvalidateStatisticsCache()
		}
	})
}
