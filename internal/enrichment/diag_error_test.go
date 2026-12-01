package enrichment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/storage"
)

func newDiagErrorTestManager(t *testing.T, rt http.RoundTripper) *Manager {
	t.Helper()
	store, err := storage.Open(filepath.Join(t.TempDir(), "diag-enrichment.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	m := newManagedTestManager(t, context.Background(), store, slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir())
	m.client = &http.Client{Transport: rt}
	return m
}

func TestLastFMClientErrorSanitizesAPIKeyAndPreservesRateLimit(t *testing.T) {
	ctx := context.Background()
	setting := storage.MetadataSourceSetting{
		Source:             "lastfm",
		Enabled:            true,
		APIKey:             "LASTFM_TOP_SECRET_123",
		Language:           "ja",
		ApplicationName:    "032music",
		ApplicationVersion: "1.0",
	}

	t.Run("network url.Error strips api_key at client boundary", func(t *testing.T) {
		m := newDiagErrorTestManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("connection reset by peer")
		}))
		_, _, err := m.lastFMInfoLanguage(ctx, storage.ArtistMatchInput{ID: 1, Name: "澤野弘之"}, setting, "ja")
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), "LASTFM_TOP_SECRET_123") || strings.Contains(err.Error(), "api_key") {
			t.Fatalf("lastFMInfoLanguage leaked api_key: %q", err.Error())
		}
		if !strings.Contains(err.Error(), "connection reset by peer") {
			t.Fatalf("unexpected error text: %q", err.Error())
		}
	})

	t.Run("embedded url and bearer token in inner error are sanitized", func(t *testing.T) {
		m := newDiagErrorTestManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("proxy failed for %s Authorization: Bearer sk-proxy-777", r.URL.String())
		}))
		_, _, err := m.lastFMInfoLanguage(ctx, storage.ArtistMatchInput{ID: 1, Name: "澤野弘之"}, setting, "ja")
		if err == nil {
			t.Fatal("expected error")
		}
		for _, secret := range []string{"LASTFM_TOP_SECRET_123", "sk-proxy-777"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("lastFMInfoLanguage leaked %q: %q", secret, err.Error())
			}
		}
		if !strings.Contains(err.Error(), "api_key=[REDACTED]") || !strings.Contains(err.Error(), "Bearer [REDACTED]") {
			t.Fatalf("expected sanitized placeholders in error: %q", err.Error())
		}
	})

	t.Run("HTTP 429 rate-limit passthrough preserved without leaking key", func(t *testing.T) {
		m := newDiagErrorTestManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Status:     "429 Too Many Requests",
				Header:     http.Header{"Retry-After": {"12"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		}))
		_, _, err := m.lastFMInfoLanguage(ctx, storage.ArtistMatchInput{ID: 1, Name: "澤野弘之"}, setting, "ja")
		rateErr := asRateLimited(err)
		if rateErr == nil || rateErr.Source != "lastfm" || rateErr.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("expected lastfm RateLimitError, got %v", err)
		}
		if strings.Contains(err.Error(), "LASTFM_TOP_SECRET_123") {
			t.Fatalf("rate limit error leaked key: %q", err.Error())
		}
	})
}

func TestFanartClientErrorSanitizesAPIKeyAndPreservesDiagnostics(t *testing.T) {
	ctx := context.Background()
	const (
		mbid   = "11111111-2222-3333-4444-555555555555"
		apiKey = "FANART_TOP_SECRET_888"
	)

	t.Run("timeout preserves DeadlineExceeded without leaking api_key", func(t *testing.T) {
		m := newDiagErrorTestManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}))
		_, err := m.fanartArtistImage(ctx, mbid, apiKey)
		if err == nil {
			t.Fatal("expected error")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded in error chain, got %v", err)
		}
		if strings.Contains(err.Error(), apiKey) || strings.Contains(err.Error(), "api_key") {
			t.Fatalf("fanartArtistImage leaked api_key: %q", err.Error())
		}
		if reason := storage.ClassifyDiagnosticError(err.Error()); reason.Kind != storage.DiagnosticReasonTimeout {
			t.Fatalf("expected timeout classification, got %+v", reason)
		}
	})

	t.Run("embedded url with api_key is sanitized", func(t *testing.T) {
		m := newDiagErrorTestManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("upstream dial %s failed", r.URL.String())
		}))
		_, err := m.fanartArtistImage(ctx, mbid, apiKey)
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), apiKey) {
			t.Fatalf("fanartArtistImage leaked api_key: %q", err.Error())
		}
		if !strings.Contains(err.Error(), "api_key=[REDACTED]") {
			t.Fatalf("expected redacted placeholder in error: %q", err.Error())
		}
	})

	t.Run("HTTP 401 classifies as auth_401 with artist-images repair link", func(t *testing.T) {
		m := newDiagErrorTestManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Status:     "401 Unauthorized",
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		}))
		_, err := m.fanartArtistImage(ctx, mbid, apiKey)
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.Contains(err.Error(), apiKey) {
			t.Fatalf("fanartArtistImage leaked api_key: %q", err.Error())
		}
		reason := storage.ClassifyDiagnosticError(err.Error())
		if reason.Kind != storage.DiagnosticReasonAuth401 || reason.RepairURL != "/admin/settings/artist-images" {
			t.Fatalf("unexpected classification for fanart 401: %+v (err=%q)", reason, err.Error())
		}
	})

	t.Run("HTTP 429 rate-limit passthrough preserved", func(t *testing.T) {
		m := newDiagErrorTestManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Status:     "429 Too Many Requests",
				Header:     http.Header{"Retry-After": {"20"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		}))
		_, err := m.fanartArtistImage(ctx, mbid, apiKey)
		rateErr := asRateLimited(err)
		if rateErr == nil || rateErr.Source != "fanart" {
			t.Fatalf("expected fanart RateLimitError, got %v", err)
		}
		if strings.Contains(err.Error(), apiKey) {
			t.Fatalf("fanart rate-limit error leaked key: %q", err.Error())
		}
	})
}

func TestRedactSourceErrorSanitizesStringifiedCredentialsAndPreservesRateLimit(t *testing.T) {
	raw := errors.New(`Get "https://ws.audioscrobbler.com/2.0/?api_key=RAW_SECRET&method=artist.getinfo": Authorization: Bearer tok-secret-1`)
	got := RedactSourceError(raw)
	for _, secret := range []string{"RAW_SECRET", "tok-secret-1"} {
		if strings.Contains(got.Error(), secret) {
			t.Fatalf("RedactSourceError leaked %q: %q", secret, got.Error())
		}
	}
	if !strings.Contains(got.Error(), "api_key=[REDACTED]") || !strings.Contains(got.Error(), "Bearer [REDACTED]") {
		t.Fatalf("unexpected redacted error: %q", got.Error())
	}

	wrappedRate := fmt.Errorf("request https://webservice.fanart.tv/v3/music/1?api_key=RATE_SECRET: %w", &RateLimitError{
		Source:     "fanart",
		StatusCode: http.StatusTooManyRequests,
		RetryAfter: 10 * time.Second,
	})
	redactedRate := RedactSourceError(wrappedRate)
	if strings.Contains(redactedRate.Error(), "RATE_SECRET") {
		t.Fatalf("wrapped rate limit error leaked secret: %q", redactedRate.Error())
	}
	if rate := asRateLimited(redactedRate); rate == nil || rate.Source != "fanart" {
		t.Fatalf("expected RateLimitError unwrap to survive RedactSourceError, got %v", redactedRate)
	}
}
