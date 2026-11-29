package dailydiscovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/listenbrainz"
	"github.com/lux032/032music-server/internal/sourcegate"
	"github.com/lux032/032music-server/internal/storage"
)

// Minimal 1x1 PNG bytes for cover caching verification.
var tinyPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
	0xDE, 0x00, 0x00, 0x00, 0x0C, 0x49, 0x44, 0x41,
	0x54, 0x08, 0xD7, 0x63, 0xF8, 0xCF, 0xC0, 0x00,
	0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xDD, 0x8D,
	0xB0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4E,
	0x44, 0xAE, 0x42, 0x60, 0x82,
}

func TestDailyDiscoveryFullPipelineQuietDayWatchlistAndMore(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := storage.Open(filepath.Join(dataDir, "dd.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var mu sync.Mutex
	failLB := false
	failFeed := false
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lbDown := failLB
		feedDown := failFeed
		base := srvURL
		mu.Unlock()

		switch {
		case strings.HasPrefix(r.URL.Path, "/cover/"):
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(tinyPNG)
		case strings.HasPrefix(r.URL.Path, "/users/feeds/"):
			if feedDown {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <guid>mb-1</guid>
    <title>星街すいせい - 新星Single (Single)</title>
    <pubDate>Fri, 27 Nov 2026 00:00:00 +0000</pubDate>
    <description><![CDATA[<img src="`+base+`/cover/1.png"/><a href="https://music.apple.com/jp/album/1">Apple Music</a>]]></description>
  </item>
  <item>
    <guid>mb-heard</guid>
    <title>Reol - AlreadyHeard (Single)</title>
    <pubDate>Fri, 27 Nov 2026 00:00:00 +0000</pubDate>
    <description><![CDATA[<a href="https://music.apple.com/jp/album/2">Apple Music</a>]]></description>
  </item>
  <item>
    <guid>mb-future</guid>
    <title>夢限大みゅーたいぷ - It's Our Choice (Album)</title>
    <pubDate>Wed, 27 Jan 2027 00:00:00 +0000</pubDate>
    <description><![CDATA[Release date: 2027-01-27]]></description>
  </item>
</channel></rss>`)
		case r.URL.Path == "/1/stats/user/tester/artists":
			if lbDown {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			rng := r.URL.Query().Get("range")
			if rng == "all_time" {
				// 30 top artists + 1 non-top-30 backlog artist ("AimerBacklog").
				artists := []listenbrainz.ArtistStat{
					{ArtistName: "星街すいせい", ArtistMBIDs: []string{"11111111-1111-4111-8111-111111111111"}, ListenCount: 2500},
					{ArtistName: "Reol", ListenCount: 1300},
				}
				for i := 0; i < 28; i++ {
					artists = append(artists, listenbrainz.ArtistStat{
						ArtistName:  fmt.Sprintf("TopFiller%02d", i),
						ListenCount: 500 - i,
					})
				}
				artists = append(artists, listenbrainz.ArtistStat{
					ArtistName:  "AimerBacklog",
					ListenCount: 34,
				})
				_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"artists": artists, "total_artist_count": len(artists)}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"artists": []listenbrainz.ArtistStat{}}})
		case r.URL.Path == "/1/user/tester/listens":
			if lbDown {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"payload": map[string]any{
					"listens": []map[string]any{
						{
							"listened_at": time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC).Unix(),
							"track_metadata": map[string]any{
								"artist_name":  "Reol",
								"track_name":   "AlreadyHeard",
								"release_name": "AlreadyHeard",
							},
						},
					},
				},
			})
		case r.URL.Path == "/similar-artists/json":
			_, _ = io.WriteString(w, `[{"artist_mbid":"22222222-2222-4222-8222-222222222222","name":"BrandNewRockBand","score":92}]`)
		case r.URL.Path == "/search":
			term := r.URL.Query().Get("term")
			entity := r.URL.Query().Get("entity")
			if entity == "musicArtist" {
				switch term {
				case "AimerBacklog":
					_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 1, Results: []itunesResult{{WrapperType: "artist", ArtistID: 201, ArtistName: "AimerBacklog"}}})
					return
				case "BrandNewRockBand":
					_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 1, Results: []itunesResult{{WrapperType: "artist", ArtistID: 301, ArtistName: "BrandNewRockBand"}}})
					return
				}
			}
			_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 0})
		case r.URL.Path == "/lookup":
			id := r.URL.Query().Get("id")
			entity := r.URL.Query().Get("entity")
			if id == "201" && entity == "album" {
				_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 2, Results: []itunesResult{
					{WrapperType: "collection", CollectionID: 7001, ArtistID: 201, ArtistName: "AimerBacklog", CollectionName: "October Missed - Single", ReleaseDate: "2026-10-12T00:00:00Z", TrackCount: 1, ArtworkURL100: base + "/cover/backlog.png", CollectionViewURL: "https://music.apple.com/jp/album/7001"},
					{WrapperType: "collection", CollectionID: 7002, ArtistID: 201, ArtistName: "AimerBacklog", CollectionName: "September Missed - Single", ReleaseDate: "2026-09-10T00:00:00Z", TrackCount: 1, ArtworkURL100: base + "/cover/backlog2.png", CollectionViewURL: "https://music.apple.com/jp/album/7002"},
				}})
				return
			}
			if id == "301" && entity == "album" {
				_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 1, Results: []itunesResult{
					{WrapperType: "collection", CollectionID: 8001, ArtistID: 301, ArtistName: "BrandNewRockBand", CollectionName: "Literary Echoes", ReleaseDate: "2026-11-05T00:00:00Z", TrackCount: 10, ArtworkURL100: base + "/cover/explore.png", CollectionViewURL: "https://music.apple.com/jp/album/8001"},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	// Configure settings (zero defaults verified before saving).
	if err := store.UpdateDailyDiscoverySettings(ctx, storage.DailyDiscoverySettingsUpdate{
		Enabled:            true,
		LBUsername:         "tester",
		LBServerURL:        srv.URL,
		MusicButlerFeedURL: srv.URL + "/users/feeds/11111111-2222-3333-4444-555555555555/",
		ScheduleHourUTC:    2,
		DailyQuota:         3,
	}); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	// Seed a due watchlist item ("Eve - AIYOU" released 2026-11-25).
	if _, err := store.UpsertDailyDiscoveryWatchlist(ctx, storage.DailyDiscoveryWatchItem{
		ReleaseKey:      "eve::aiyou",
		Artist:          "Eve",
		CanonicalArtist: "eve",
		Title:           "AIYOU",
		ReleaseType:     "EP",
		ReleaseDate:     "2026-11-25",
		Source:          "manual",
	}); err != nil {
		t.Fatalf("seed due watchlist: %v", err)
	}

	now := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	gate := sourcegate.New(sourcegate.Options{Intervals: map[string]time.Duration{"listenbrainz": 0, "musicbutler": 0, "itunes": 0}})
	mbClient := NewMusicButlerClient(gate)
	mbClient.HTTP = srv.Client()
	mbClient.AllowPrivateURL = true
	itClient := NewITunesClient(gate)
	itClient.HTTP = srv.Client()
	itClient.BaseURL = srv.URL

	svc := New(store, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{
		Gate:    gate,
		DataDir: dataDir,
		LBClientFactory: func(serverURL string) *listenbrainz.Client {
			c := listenbrainz.NewClient(serverURL)
			c.LabsBaseURL = srv.URL
			c.HTTP = srv.Client()
			c.Gate = gate
			return c
		},
		MusicButler:       mbClient,
		ITunes:            itClient,
		ImageHTTP:         srv.Client(),
		AllowPrivateCover: true,
		Now:               func() time.Time { return now },
	})

	// Run 1 (scheduled): expects 4 items:
	// - Eve AIYOU (graduated watchlist -> new_release)
	// - 星街すいせい 新星Single (MusicButler -> new_release, 常听歌手 badge, cover cached)
	// - AimerBacklog October Missed (backlog)
	// - BrandNewRockBand Literary Echoes (explore)
	// Reol AlreadyHeard must be skipped; 夢限大みゅーたいぷ 2027-01-27 must enter pending watchlist!
	res, err := svc.RunOnce(ctx, "scheduled")
	if err != nil {
		t.Fatalf("RunOnce scheduled: %v", err)
	}
	if res.NewCount != 4 || len(res.Gaps) != 0 {
		t.Fatalf("unexpected Run 1 result: %+v", res)
	}
	editions, err := store.ListDailyDiscoveryEditions(ctx, "all", 10, 0)
	if err != nil || len(editions) != 1 || len(editions[0].Items) != 4 {
		t.Fatalf("editions after run 1: %+v err=%v", editions, err)
	}
	// Verify cover was cached on disk for 新星Single.
	for _, it := range editions[0].Items {
		if it.Title == "新星Single" {
			p, err := svc.CachedCover(ctx, it.ID)
			if err != nil || p == "" {
				t.Fatalf("expected cached cover for 新星Single, got %q err=%v", p, err)
			}
		}
		if it.Title == "AlreadyHeard" {
			t.Fatalf("already heard single should not be reported")
		}
	}
	watch, err := store.ListDailyDiscoveryWatchlist(ctx, "pending")
	if err != nil || len(watch) != 1 || watch[0].Title != "It's Our Choice" {
		t.Fatalf("expected only future 2027 album in pending watchlist, got %+v err=%v", watch, err)
	}

	// Run 2 on next day with no new items (scheduled) -> quiet day, must NOT create a new empty edition!
	now = now.Add(24 * time.Hour)
	// Note: September Missed is still unseen in backlog on run 2 unless we run "more" first on day 1;
	// let's test "more" first to drain September Missed, then test quiet day!
	now = now.Add(-24 * time.Hour)
	moreRes, err := svc.RunOnce(ctx, "more")
	if err != nil {
		t.Fatalf("RunOnce more: %v", err)
	}
	if moreRes.NewCount != 1 {
		t.Fatalf("expected 'more' to pick 1 remaining backlog single, got %+v", moreRes)
	}

	// Now advance to next day: 0 new items, 0 gaps -> scheduled run stays quiet (no edition for 2026-11-29).
	now = now.Add(24 * time.Hour)
	quietRes, err := svc.RunOnce(ctx, "scheduled")
	if err != nil || quietRes.NewCount != 0 || len(quietRes.Gaps) != 0 {
		t.Fatalf("expected quiet day, got %+v err=%v", quietRes, err)
	}
	editions2, _ := store.ListDailyDiscoveryEditions(ctx, "all", 10, 0)
	if len(editions2) != 1 {
		t.Fatalf("quiet day must not create an empty edition, got %d editions", len(editions2))
	}

	// Run 4: Explicit source-gap reporting when both LB and MusicButler fail (and secret URL redacted).
	mu.Lock()
	failLB = true
	failFeed = true
	mu.Unlock()
	gapRes, err := svc.RunOnce(ctx, "manual")
	if err != nil {
		t.Fatalf("RunOnce gap: %v", err)
	}
	if gapRes.Status != "failed" || len(gapRes.Gaps) < 2 {
		t.Fatalf("expected explicit gaps when both sources fail, got %+v", gapRes)
	}
	for _, g := range gapRes.Gaps {
		if strings.Contains(g, "11111111-2222-3333-4444-555555555555") {
			t.Fatalf("gap leaked secret UUID: %q", g)
		}
	}
}

func TestAlbumAuditWithHeardSingleWatchlistListensFailMoreCapAndCoverExt(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := storage.Open(filepath.Join(dataDir, "dd2.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	listensFail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/1/stats/user/tester/artists":
			if r.URL.Query().Get("range") == "all_time" {
				artists := make([]listenbrainz.ArtistStat, 0, 35)
				for i := 0; i < 30; i++ {
					artists = append(artists, listenbrainz.ArtistStat{ArtistName: fmt.Sprintf("TopSeed%02d", i), ListenCount: 500 - i})
				}
				for i := 0; i < 5; i++ {
					artists = append(artists, listenbrainz.ArtistStat{ArtistName: fmt.Sprintf("BacklogMany%d", i), ListenCount: 25 - i})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"artists": artists, "total_artist_count": len(artists)}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"artists": []listenbrainz.ArtistStat{}}})
		case r.URL.Path == "/1/user/tester/listens":
			if listensFail {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			// User already heard "OldSingle1" (also included on the due album) — album still has 2 unheard tracks!
			_ = json.NewEncoder(w).Encode(map[string]any{
				"payload": map[string]any{
					"listens": []map[string]any{
						{
							"listened_at": time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC).Unix(),
							"track_metadata": map[string]any{
								"artist_name":  "MugenType",
								"track_name":   "OldSingle1",
								"release_name": "OldSingle1 - Single",
							},
						},
					},
				},
			})
		case r.URL.Path == "/search":
			if r.URL.Query().Get("entity") == "musicArtist" {
				term := r.URL.Query().Get("term")
				switch term {
				case "MugenType":
					_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 1, Results: []itunesResult{{WrapperType: "artist", ArtistID: 901, ArtistName: "MugenType"}}})
					return
				case "BacklogMany0", "BacklogMany1", "BacklogMany2", "BacklogMany3", "BacklogMany4":
					idx := int(term[len(term)-1] - '0')
					_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 1, Results: []itunesResult{{WrapperType: "artist", ArtistID: int64(902 + idx), ArtistName: term}}})
					return
				}
			}
			_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 0})
		case r.URL.Path == "/lookup":
			id := r.URL.Query().Get("id")
			entity := r.URL.Query().Get("entity")
			if id == "901" && entity == "album" {
				_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 1, Results: []itunesResult{
					{WrapperType: "collection", CollectionID: 9001, ArtistID: 901, ArtistName: "MugenType", CollectionName: "It's Our Choice", ReleaseDate: "2026-11-27T00:00:00Z", TrackCount: 3},
				}})
				return
			}
			if id == "9001" && entity == "song" {
				_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 3, Results: []itunesResult{
					{WrapperType: "track", Kind: "song", CollectionID: 9001, TrackName: "OldSingle1"},
					{WrapperType: "track", Kind: "song", CollectionID: 9001, TrackName: "BrandNewTrackA"},
					{WrapperType: "track", Kind: "song", CollectionID: 9001, TrackName: "BrandNewTrackB"},
				}})
				return
			}
			if entity == "album" && len(id) == 3 && id >= "902" && id <= "906" {
				idx := int(id[2] - '2')
				_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 1, Results: []itunesResult{
					{
						WrapperType: "collection", CollectionID: int64(9100 + idx), ArtistID: int64(902 + idx),
						ArtistName: fmt.Sprintf("BacklogMany%d", idx), CollectionName: fmt.Sprintf("ExtraSingle%d - Single", idx),
						ReleaseDate: fmt.Sprintf("2026-11-%02dT00:00:00Z", 20-idx), TrackCount: 1,
					},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Set DailyQuota=10 to verify "more" still caps strictly at 3.
	if err := store.UpdateDailyDiscoverySettings(ctx, storage.DailyDiscoverySettingsUpdate{
		LBUsername: "tester", LBServerURL: srv.URL, ScheduleHourUTC: -1, DailyQuota: 10,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertDailyDiscoveryWatchlist(ctx, storage.DailyDiscoveryWatchItem{
		ReleaseKey: "mugentype::its our choice", Artist: "MugenType", CanonicalArtist: "mugentype",
		Title: "It's Our Choice", ReleaseType: "Album", ReleaseDate: "2026-11-27",
		ExternalID: "itunes:9001", ExcludedSingles: []string{"OldSingle1"}, Source: "manual",
	}); err != nil {
		t.Fatal(err)
	}

	gate := sourcegate.New(sourcegate.Options{Intervals: map[string]time.Duration{"listenbrainz": 0, "itunes": 0}})
	itClient := NewITunesClient(gate)
	itClient.HTTP = srv.Client()
	itClient.BaseURL = srv.URL
	svc := New(store, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{
		Gate:    gate,
		DataDir: dataDir,
		LBClientFactory: func(serverURL string) *listenbrainz.Client {
			c := listenbrainz.NewClient(serverURL)
			c.HTTP = srv.Client()
			c.Gate = gate
			return c
		},
		ITunes: itClient,
		Now:    func() time.Time { return time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC) },
	})

	// 1. When listens API fails, due watchlist item MUST remain pending (not graduated unverified).
	listensFail = true
	if _, err := svc.RunOnce(ctx, "manual"); err != nil {
		t.Fatalf("RunOnce with listensFail: %v", err)
	}
	pending, _ := store.ListDailyDiscoveryWatchlist(ctx, "pending")
	if len(pending) != 1 || pending[0].Title != "It's Our Choice" {
		t.Fatalf("expected due watchlist item to remain pending when listens failed, got %+v", pending)
	}

	// 2. When listens recovers, run "more":
	// - Watchlist album graduates (2 unheard tracks > 0 despite OldSingle1 being heard) WITH excluded-single badge!
	// - Backlog is capped strictly at 3 (even though DailyQuota=10 and 5 singles exist)!
	listensFail = false
	res, err := svc.RunOnce(ctx, "more")
	if err != nil {
		t.Fatalf("RunOnce more: %v", err)
	}
	// Watchlist does not run during trigger="more" -> let's verify more cap first (strictly 3).
	if res.NewCount != 3 {
		t.Fatalf("expected trigger='more' to cap strictly at 3 items even with DailyQuota=10, got %+v", res)
	}
	// Now run manual to graduate the due watchlist album with OldSingle1 heard + 2 unheard tracks.
	resManual, err := svc.RunOnce(ctx, "manual")
	if err != nil {
		t.Fatalf("RunOnce manual: %v", err)
	}
	editions, _ := store.ListDailyDiscoveryEditions(ctx, "new_release", 5, 0)
	if len(editions) != 1 || len(editions[0].Items) != 1 || editions[0].Items[0].Title != "It's Our Choice" {
		t.Fatalf("expected album with 2 unheard tracks to graduate despite 1 heard single, got editions=%+v res=%+v", editions, resManual)
	}
	foundBadge := false
	for _, b := range editions[0].Items[0].Badges {
		if strings.Contains(b.Text, "已剔除") {
			foundBadge = true
		}
	}
	if !foundBadge {
		t.Fatalf("expected excluded-single badge on graduated album, got %+v", editions[0].Items[0].Badges)
	}

	// 3. Tampered cover_ext in DB must be rejected by CachedCover allowlist.
	targetID := editions[0].Items[0].ID
	_ = store.UpdateDailyDiscoveryItemCover(ctx, targetID, "/../../etc/passwd")
	if p, err := svc.CachedCover(ctx, targetID); err == nil || p != "" {
		t.Fatalf("expected path-traversal cover_ext to be rejected, got path=%q err=%v", p, err)
	}
}

// Regression test for UTC+8 early-morning schedule (e.g. 07:00 CST = 23:00 UTC previous day):
// 1. A manual refresh on 2026-11-28 evening CST must NOT steal the 3-item quota of the
//    2026-11-29 07:00 CST scheduled run (whose UTC timestamp is still 2026-11-28 23:00Z).
// 2. The 2026-11-29 07:00 CST scheduled run must archive under edition_date "2026-11-29"
//    and treat a 2026-11-29 release as due today (not future).
// 3. If the server was down at 07:00 CST and starts at 08:30 CST (00:30 UTC where 0 < 23),
//    maybeRunScheduled must still catch up for that local day.
func TestDailyDiscoveryUTCPlus8MorningScheduleDoesNotCollideWithPreviousDay(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := storage.Open(filepath.Join(dataDir, "dd_tz_sched.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/1/stats/user/tester/artists":
			if r.URL.Query().Get("range") == "all_time" {
				artists := make([]listenbrainz.ArtistStat, 0, 42)
				for i := 0; i < 30; i++ {
					artists = append(artists, listenbrainz.ArtistStat{ArtistName: fmt.Sprintf("TopArtist%02d", i), ListenCount: 500 - i})
				}
				for i := 0; i < 12; i++ {
					artists = append(artists, listenbrainz.ArtistStat{ArtistName: fmt.Sprintf("PoolArtist%02d", i), ListenCount: 60 - i})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"artists": artists, "total_artist_count": len(artists)}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"artists": []listenbrainz.ArtistStat{}}})
		case r.URL.Path == "/1/user/tester/listens":
			_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"listens": []any{}}})
		case r.URL.Path == "/search":
			term := r.URL.Query().Get("term")
			if r.URL.Query().Get("entity") == "musicArtist" && strings.HasPrefix(term, "PoolArtist") {
				var idx int
				_, _ = fmt.Sscanf(strings.TrimPrefix(term, "PoolArtist"), "%d", &idx)
				_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 1, Results: []itunesResult{{WrapperType: "artist", ArtistID: int64(500 + idx), ArtistName: term}}})
				return
			}
			_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 0})
		case r.URL.Path == "/lookup":
			id := r.URL.Query().Get("id")
			var artistID int
			if r.URL.Query().Get("entity") == "album" && func() bool { _, err := fmt.Sscanf(id, "%d", &artistID); return err == nil && artistID >= 500 && artistID < 520 }() {
				idx := artistID - 500
				relDate := "2026-11-20T00:00:00Z"
				if idx == 3 {
					// Released on 2026-11-29 local date: must NOT be deferred as future at 2026-11-29 07:00+08:00 (2026-11-28 23:00Z).
					relDate = "2026-11-29T00:00:00Z"
				}
				_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 1, Results: []itunesResult{{
					WrapperType:       "collection",
					CollectionID:      int64(6000 + idx),
					ArtistID:          int64(artistID),
					ArtistName:        fmt.Sprintf("PoolArtist%02d", idx),
					CollectionName:    fmt.Sprintf("Track%d - Single", idx),
					ReleaseDate:       relDate,
					TrackCount:        1,
					CollectionViewURL: fmt.Sprintf("https://music.apple.com/jp/album/%d", 6000+idx),
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	off480 := 480 // UTC+8 (Asia/Shanghai), scheduled 07:00 CST => scheduleHourUtc = 23
	if err := store.UpdateDailyDiscoverySettings(ctx, storage.DailyDiscoverySettingsUpdate{
		Enabled:         true,
		LBUsername:      "tester",
		LBServerURL:     srv.URL,
		ScheduleHourUTC: 23,
		TZOffsetMinutes: &off480,
		TimezoneName:    "Asia/Shanghai",
		DailyQuota:      3,
	}); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	var nowMu sync.Mutex
	curNow := time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC) // 2026-11-28 21:00 UTC+8
	setNow := func(ts time.Time) {
		nowMu.Lock()
		curNow = ts
		nowMu.Unlock()
	}
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	gate := sourcegate.New(sourcegate.Options{Intervals: map[string]time.Duration{"listenbrainz": 0, "itunes": 0}})
	itClient := NewITunesClient(gate)
	itClient.HTTP = srv.Client()
	itClient.BaseURL = srv.URL
	svc := New(store, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{
		Gate:    gate,
		DataDir: dataDir,
		LBClientFactory: func(serverURL string) *listenbrainz.Client {
			c := listenbrainz.NewClient(serverURL)
			c.HTTP = srv.Client()
			c.Gate = gate
			return c
		},
		ITunes: itClient,
		Now:    getNow,
	})

	// Step 1: Manual run on 2026-11-28 21:00 CST (13:00 UTC) consumes 3/3 quota for 2026-11-28.
	res1, err := svc.RunOnce(ctx, "manual")
	if err != nil {
		t.Fatalf("manual run 11/28: %v", err)
	}
	if res1.EditionDate != "2026-11-28" || res1.NewCount != 3 {
		t.Fatalf("expected 2026-11-28 with 3 items, got %+v", res1)
	}

	// Step 2: 2026-11-29 06:59 CST (2026-11-28 22:59 UTC) — before 07:00 CST, must NOT run yet.
	setNow(time.Date(2026, 11, 28, 22, 59, 0, 0, time.UTC))
	svc.maybeRunScheduled(ctx)
	if eds, _ := store.ListDailyDiscoveryEditions(ctx, "all", 10, 0); len(eds) != 1 {
		t.Fatalf("scheduled run fired before 07:00 CST: %+v", eds)
	}

	// Step 3: 2026-11-29 07:00 CST (2026-11-28 23:00 UTC) — MUST fire for 2026-11-29 with:
	// - 1 graduated watchlist release (PoolArtist3 Track3, released 2026-11-29, does not consume quota)
	// - 3 full shared-quota backlog items (NOT 0 from 2026-11-28!)
	setNow(time.Date(2026, 11, 28, 23, 0, 0, 0, time.UTC))
	svc.maybeRunScheduled(ctx)
	eds, err := store.ListDailyDiscoveryEditions(ctx, "all", 10, 0)
	if err != nil || len(eds) != 2 {
		t.Fatalf("expected 2 editions (2026-11-29 and 2026-11-28), got %d err=%v", len(eds), err)
	}
	if eds[0].EditionDate != "2026-11-29" || len(eds[0].Items) != 4 {
		t.Fatalf("expected 2026-11-29 edition with 4 items (1 graduated + 3 quota), got date=%s items=%d", eds[0].EditionDate, len(eds[0].Items))
	}
	graduatedCount, quotaCount := 0, 0
	for _, it := range eds[0].Items {
		if it.Lane == "new_release" && it.Title == "Track3" {
			graduatedCount++
		} else if it.Lane == "backlog" || it.Lane == "explore" {
			quotaCount++
		}
	}
	if graduatedCount != 1 || quotaCount != 3 {
		t.Fatalf("expected 1 graduated Track3 + 3 shared-quota items on 2026-11-29, got graduated=%d quota=%d", graduatedCount, quotaCount)
	}
	// Verify the 2026-11-29 release graduated out of pending watchlist at 07:00 CST (23:00Z prev UTC day).
	if watch, _ := store.ListDailyDiscoveryWatchlist(ctx, "pending"); len(watch) != 0 {
		t.Fatalf("expected 2026-11-29 release graduated at 07:00 CST, got watchlist=%+v", watch)
	}

	// Step 4: 2026-11-29 08:30 CST (2026-11-29 00:30 UTC) — already ran for 2026-11-29, must NOT double-run.
	setNow(time.Date(2026, 11, 29, 0, 30, 0, 0, time.UTC))
	svc.maybeRunScheduled(ctx)
	if edsAfter, _ := store.ListDailyDiscoveryEditions(ctx, "all", 10, 0); len(edsAfter) != 2 || len(edsAfter[0].Items) != 4 {
		t.Fatalf("expected no duplicate run at 08:30 CST, got %+v", edsAfter)
	}

	// Step 5: Server wakes up late at 2026-11-30 08:30 CST (2026-11-30 00:30 UTC, where UTC hour 0 < 23) — MUST catch up!
	setNow(time.Date(2026, 11, 30, 0, 30, 0, 0, time.UTC))
	svc.maybeRunScheduled(ctx)
	eds3, err := store.ListDailyDiscoveryEditions(ctx, "all", 10, 0)
	if err != nil || len(eds3) != 3 || eds3[0].EditionDate != "2026-11-30" || len(eds3[0].Items) != 3 {
		t.Fatalf("expected late catch-up edition for 2026-11-30 with 3 items, got %+v err=%v", eds3, err)
	}
}
