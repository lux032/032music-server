package dailydiscovery

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/sourcegate"
)

func TestMusicButlerParseAndSecretRedaction(t *testing.T) {
	ctx := context.Background()
	const secretUUID = "00000000-1111-4222-8333-444444444444"

	rssBody := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:media="http://search.yahoo.com/mrss/">
  <channel>
    <title>MusicButler Feed</title>
    <item>
      <guid>rel-101</guid>
      <title>星街すいせい - 新星目録 (Album)</title>
      <link>https://www.musicbutler.io/releases/101</link>
      <pubDate>Fri, 27 Nov 2026 00:00:00 +0000</pubDate>
      <media:thumbnail url="https://is1-ssl.mzstatic.com/image/thumb/cover.jpg"/>
      <description><![CDATA[
        <p>Release date: 2026-11-27 (Album)</p>
        <a href="https://open.spotify.com/album/abc">Spotify</a>
        <a href="https://music.apple.com/jp/album/12345">Apple Music</a>
        <a href="https://music.youtube.com/playlist?list=OLAK">YouTube Music</a>
      ]]></description>
    </item>
    <item>
      <guid>rel-102</guid>
      <title>Reol — 感情線 (Single)</title>
      <pubDate>Thu, 26 Nov 2026 00:00:00 +0000</pubDate>
      <description><![CDATA[<img src="https://cdn.example.com/reol.png"/> Listen on <a href="https://music.apple.com/jp/album/999">Apple Music</a>]]></description>
    </item>
  </channel>
</rss>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "fail") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = io.WriteString(w, rssBody)
	}))
	defer srv.Close()

	gate := sourcegate.New(sourcegate.Options{Intervals: map[string]time.Duration{"musicbutler": 0}})
	client := NewMusicButlerClient(gate)
	client.HTTP = srv.Client()
	client.AllowPrivateURL = true

	feedURL := srv.URL + "/users/feeds/" + secretUUID + "/"
	items, err := client.Fetch(ctx, feedURL)
	if err != nil {
		t.Fatalf("Fetch RSS: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].Artist != "星街すいせい" || items[0].Title != "新星目録" || items[0].ReleaseType != "Album" || items[0].ReleaseDate != "2026-11-27" {
		t.Fatalf("unexpected item[0]: %+v", items[0])
	}
	if len(items[0].ListenLinks) < 3 || items[0].ListenLinks[0].Label != "Apple Music" || items[0].ListenLinks[1].Label != "Spotify" || items[0].ListenLinks[2].Label != "YouTube Music" {
		t.Fatalf("unexpected listen links ordering: %+v", items[0].ListenLinks)
	}
	if items[1].Artist != "Reol" || items[1].Title != "感情線" || items[1].ReleaseType != "Single" || items[1].CoverURL != "https://cdn.example.com/reol.png" {
		t.Fatalf("unexpected item[1]: %+v", items[1])
	}

	// Failure MUST NOT leak feed URL or UUID.
	_, err = client.Fetch(ctx, srv.URL+"/users/feeds/"+secretUUID+"/fail")
	if err == nil {
		t.Fatalf("expected error on 401")
	}
	if strings.Contains(err.Error(), secretUUID) || strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("error leaked secret feed URL or UUID: %v", err)
	}

	// Public-only enforcement blocks loopback when AllowPrivateURL is false.
	strictClient := NewMusicButlerClient(gate)
	if _, err := strictClient.Fetch(ctx, feedURL); err == nil {
		t.Fatalf("expected strict SSRF check to block loopback feed URL")
	} else if strings.Contains(err.Error(), secretUUID) {
		t.Fatalf("SSRF error leaked UUID: %v", err)
	}
}

func TestMusicButlerSecurityHTMLRejectionRedirectsAndUnicodeSplit(t *testing.T) {
	ctx := context.Background()
	const secretUUID = "deadbeef-1234-4567-89ab-cdef01234567"
	var leakedReferer string

	otherOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedReferer = r.Header.Get("Referer")
		_, _ = io.WriteString(w, `<rss><channel></channel></rss>`)
	}))
	defer otherOrigin.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "redirect-xorigin"):
			http.Redirect(w, r, otherOrigin.URL+"/stolen", http.StatusFound)
		case strings.Contains(r.URL.Path, "html-login"):
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<!doctype html><html><body>Login required</body></html>`)
		case strings.Contains(r.URL.Path, "leak-fields"):
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><item>
  <guid>https://www.musicbutler.io/users/feeds/`+secretUUID+`/item-1</guid>
  <title>Ado: Mirror (Single)</title>
  <link>https://www.musicbutler.io/users/feeds/`+secretUUID+`/</link>
  <pubDate>Fri, 27 Nov 2026 00:00:00 +0000</pubDate>
  <description><![CDATA[
    <img src="https://www.musicbutler.io/users/feeds/`+secretUUID+`/thumb.jpg"/>
    <a href="https://evil-music.apple.com.attacker.com/album/1">Spoofed</a>
    <a href="https://music.apple.com/jp/album/777">Apple Music</a>
  ]]></description>
</item></channel></rss>`)
		}
	}))
	defer srv.Close()

	gate := sourcegate.New(sourcegate.Options{Intervals: map[string]time.Duration{"musicbutler": 0}})
	client := NewMusicButlerClient(gate)
	client.HTTP = srv.Client()
	client.AllowPrivateURL = true

	// Cross-origin redirect MUST be rejected and never send Referer.
	if _, err := client.Fetch(ctx, srv.URL+"/users/feeds/"+secretUUID+"/redirect-xorigin"); err == nil {
		t.Fatalf("expected cross-origin redirect to fail")
	}
	if leakedReferer != "" {
		t.Fatalf("cross-origin redirect leaked Referer: %q", leakedReferer)
	}

	// HTML login page must fail rather than return an empty quiet feed.
	if _, err := client.Fetch(ctx, srv.URL+"/users/feeds/"+secretUUID+"/html-login"); err == nil {
		t.Fatalf("expected HTML response to fail feed parsing")
	}

	// Secret UUID must be hashed/stripped from ExternalID, CoverURL, and ListenLinks; lookalike host rejected; "Artist: Title" parsed.
	items, err := client.Fetch(ctx, srv.URL+"/users/feeds/"+secretUUID+"/leak-fields")
	if err != nil || len(items) != 1 {
		t.Fatalf("Fetch leak-fields: items=%+v err=%v", items, err)
	}
	it := items[0]
	if it.Artist != "Ado" || it.Title != "Mirror" {
		t.Fatalf("expected Artist: Title parsed, got artist=%q title=%q", it.Artist, it.Title)
	}
	if strings.Contains(it.ExternalID, secretUUID) || !strings.HasPrefix(it.ExternalID, "mbfeed:") {
		t.Fatalf("expected hashed opaque external ID without secret, got %q", it.ExternalID)
	}
	if strings.Contains(it.CoverURL, secretUUID) {
		t.Fatalf("CoverURL leaked secret: %q", it.CoverURL)
	}
	if len(it.ListenLinks) != 1 || it.ListenLinks[0].URL != "https://music.apple.com/jp/album/777" {
		t.Fatalf("expected only approved Apple Music link (lookalike and feed link stripped), got %+v", it.ListenLinks)
	}

	// Unicode length-changing lowercase characters (Turkish İ U+0130, Kelvin K U+212A) must never panic or slice out of bounds.
	segs := splitArtistSegments("İstanbul feat. Kelvin & Artist")
	if len(segs) != 3 || segs[0] != "İstanbul" || segs[1] != "Kelvin" || segs[2] != "Artist" {
		t.Fatalf("unexpected Unicode split segments: %#v", segs)
	}
	a, ti := splitArtistTitle("İstanbul by Kelvin", "")
	if a != "Kelvin" || ti != "İstanbul" {
		t.Fatalf("unexpected Unicode splitArtistTitle: %q / %q", a, ti)
	}
}

func TestITunesCatalogLookupTracksAndArtistFiltering(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/search":
			if q.Get("entity") == "musicArtist" {
				_ = json.NewEncoder(w).Encode(itunesResponse{
					ResultCount: 2,
					Results: []itunesResult{
						{WrapperType: "artist", ArtistID: 999, ArtistName: "Fake Cover Band"},
						{WrapperType: "artist", ArtistID: 1001, ArtistName: "米津玄師"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(itunesResponse{ResultCount: 0})
		case "/lookup":
			if q.Get("id") == "1001" && q.Get("entity") == "album" {
				_ = json.NewEncoder(w).Encode(itunesResponse{
					ResultCount: 4,
					Results: []itunesResult{
						{WrapperType: "artist", ArtistID: 1001, ArtistName: "米津玄師"},
						{WrapperType: "collection", CollectionID: 5001, ArtistID: 1001, ArtistName: "米津玄師", CollectionName: "さよーならまたいつか！ - Single", ReleaseDate: "2026-10-15T07:00:00Z", TrackCount: 1, ArtworkURL100: "https://is1-ssl.mzstatic.com/100x100bb.jpg", CollectionViewURL: "https://music.apple.com/jp/album/5001"},
						{WrapperType: "collection", CollectionID: 5002, ArtistID: 1001, ArtistName: "米津玄師", CollectionName: "LOST CORNER", ReleaseDate: "2026-11-01T07:00:00Z", TrackCount: 20, ArtworkURL100: "https://is1-ssl.mzstatic.com/100x100bb.jpg", CollectionViewURL: "https://music.apple.com/jp/album/5002"},
						{WrapperType: "collection", CollectionID: 5003, ArtistID: 1001, ArtistName: "Various Artists", CollectionName: "Karaoke Hits (カラオケ)", ReleaseDate: "2026-11-20T07:00:00Z", TrackCount: 12},
					},
				})
				return
			}
			if q.Get("id") == "5002" && q.Get("entity") == "song" {
				_ = json.NewEncoder(w).Encode(itunesResponse{
					ResultCount: 3,
					Results: []itunesResult{
						{WrapperType: "collection", CollectionID: 5002, CollectionName: "LOST CORNER"},
						{WrapperType: "track", TrackName: "RED OUT"},
						{WrapperType: "track", TrackName: "KICK BACK"},
					},
				})
				return
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	gate := sourcegate.New(sourcegate.Options{Intervals: map[string]time.Duration{"itunes": 0}})
	client := NewITunesClient(gate)
	client.HTTP = srv.Client()
	client.BaseURL = srv.URL

	rels, err := client.ArtistReleases(ctx, []string{"Kenshi Yonezu", "米津玄師"}, 20)
	if err != nil {
		t.Fatalf("ArtistReleases: %v", err)
	}
	if len(rels) != 2 {
		t.Fatalf("expected 2 real releases (karaoke filtered), got %+v", rels)
	}
	// Sorted newest first: LOST CORNER (2026-11-01) then single (2026-10-15).
	if rels[0].Title != "LOST CORNER" || rels[0].ReleaseType != "Album" || !strings.Contains(rels[0].CoverURL, "600x600bb") {
		t.Fatalf("unexpected rels[0]: %+v", rels[0])
	}
	if rels[1].Title != "さよーならまたいつか！" || rels[1].ReleaseType != "Single" {
		t.Fatalf("unexpected rels[1]: %+v", rels[1])
	}

	tracks, err := client.CollectionTracks(ctx, 5002)
	if err != nil || len(tracks) != 2 || tracks[0] != "RED OUT" || tracks[1] != "KICK BACK" {
		t.Fatalf("CollectionTracks = %+v err=%v", tracks, err)
	}
}
