package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lux032/032music-server/internal/acquisition"
	"github.com/lux032/032music-server/internal/dailydiscovery"
	"github.com/lux032/032music-server/internal/storage"
)

func TestDailyDiscoveryHTTPAuthSettingsWatchlistAndNonRGAcquisition(t *testing.T) {
	app, cookie, csrf := csrfSessionApp(t)
	dir := t.TempDir()
	ddSvc := dailydiscovery.New(app.store, nil, dailydiscovery.Options{DataDir: dir})
	app.SetDailyDiscovery(ddSvc)

	// Fake Jackett + qB server for non-RG acquisition test.
	var torrentBytes = []byte("d4:infod4:name1:x6:pieces20:aaaaaaaaaaaaaaaaaaaaee")
	fakeAcq := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "torznab"):
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<rss><channel><item><title>Suisei FLAC</title><link>/dl/jpopsuki/?id=1</link><size>100</size><attr name="seeders" value="8"/></item></channel></rss>`)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			_, _ = w.Write(torrentBytes)
		case strings.HasSuffix(r.URL.Path, "auth/login"):
			_, _ = io.WriteString(w, "Ok.")
		case strings.HasSuffix(r.URL.Path, "app/version"):
			_, _ = io.WriteString(w, "v5.0")
		default:
			_, _ = io.WriteString(w, "[]")
		}
	}))
	defer fakeAcq.Close()
	if err := app.store.UpdateAcquisitionSettings(context.Background(), storage.AcquisitionSettingsUpdate{
		Enabled: true, JackettURL: fakeAcq.URL, JackettAPIKey: "KEY", QBURL: fakeAcq.URL, QBUsername: "u", QBPassword: "p", QBCategory: "music",
	}); err != nil {
		t.Fatalf("seed acq settings: %v", err)
	}
	acqSvc := acquisition.New(app.store, nil, acquisition.Options{})
	app.SetAcquisition(acqSvc)

	handler := app.Handler()
	req := func(method, path, body, token string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth {
			r.AddCookie(cookie)
		}
		if token != "" {
			r.Header.Set("X-CSRF-Token", token)
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	// 1. Auth & CSRF checks.
	if w := req("GET", "/admin/discover/daily/status.json", "", "", false); w.Code != 401 {
		t.Fatalf("expected 401 unauthenticated, got %d", w.Code)
	}
	for _, ep := range []struct{ m, p string }{
		{"POST", "/admin/discover/daily/settings"},
		{"POST", "/admin/discover/daily/aliases"},
		{"DELETE", "/admin/discover/daily/aliases/1"},
		{"POST", "/admin/discover/daily/refresh"},
		{"POST", "/admin/discover/daily/watchlist"},
		{"DELETE", "/admin/discover/daily/watchlist/1"},
		{"POST", "/admin/discover/daily/items/1/listened"},
		{"POST", "/admin/discover/daily/1/search"},
		{"POST", "/admin/discover/daily/1/acquire"},
	} {
		if w := req(ep.m, ep.p, "{}", "", false); w.Code != 401 {
			t.Fatalf("%s %s unauth = %d", ep.m, ep.p, w.Code)
		}
		if w := req(ep.m, ep.p, "{}", "wrong", true); w.Code != 403 {
			t.Fatalf("%s %s bad csrf = %d", ep.m, ep.p, w.Code)
		}
	}

	// 2. Even with RG identity NOT ready, daily discovery settings/status/refresh work cleanly!
	w := req("GET", "/admin/discover/daily/settings.json", "", "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"feedSet":false`) || !strings.Contains(w.Body.String(), `"lbUsername":""`) {
		t.Fatalf("expected zero-default daily settings, got %d %s", w.Code, w.Body.String())
	}

	// Reject loopback MusicButler feed URL in strict mode.
	w = req("POST", "/admin/discover/daily/settings", `{"enabled":true,"musicbutlerFeedUrl":"http://127.0.0.1:9999/feed"}`, csrf, true)
	if w.Code != 400 {
		t.Fatalf("expected 400 for loopback feed URL, got %d %s", w.Code, w.Body.String())
	}
	// Reject userinfo, query, or fragment in custom lbServerUrl.
	for _, badLB := range []string{
		"https://user:pass@api.listenbrainz.org",
		"https://api.listenbrainz.org?foo=bar",
		"https://api.listenbrainz.org#frag",
	} {
		w = req("POST", "/admin/discover/daily/settings", fmt.Sprintf(`{"lbServerUrl":%q}`, badLB), csrf, true)
		if w.Code != 400 {
			t.Fatalf("expected 400 for invalid lbServerUrl %q, got %d %s", badLB, w.Code, w.Body.String())
		}
	}

	// Save valid public MusicButler feed URL + timezone; verify write-only masking (raw URL/UUID never returned).
	const secretFeed = "https://www.musicbutler.io/users/feeds/aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee/"
	w = req("POST", "/admin/discover/daily/settings", fmt.Sprintf(`{"enabled":true,"lbUsername":"alice","musicbutlerFeedUrl":%q,"scheduleHourUtc":23,"tzOffsetMinutes":480,"timezoneName":"Asia/Shanghai","dailyQuota":3}`, secretFeed), csrf, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"feedSet":true`) || !strings.Contains(w.Body.String(), `"tzOffsetMinutes":480`) || !strings.Contains(w.Body.String(), `"timezoneName":"Asia/Shanghai"`) || strings.Contains(w.Body.String(), "aaaaaaaa-bbbb") {
		t.Fatalf("settings save failed or leaked secret: %d %s", w.Code, w.Body.String())
	}
	// Reject invalid timezone offset.
	if wBad := req("POST", "/admin/discover/daily/settings", `{"enabled":true,"lbUsername":"alice","scheduleHourUtc":23,"tzOffsetMinutes":999,"dailyQuota":3}`, csrf, true); wBad.Code != 400 {
		t.Fatalf("expected 400 for invalid tzOffsetMinutes, got %d %s", wBad.Code, wBad.Body.String())
	}

	// 3. Alias group CRUD.
	w = req("POST", "/admin/discover/daily/aliases", `{"names":["米津玄師","Kenshi Yonezu"]}`, csrf, true)
	if w.Code != 200 {
		t.Fatalf("add alias group: %d %s", w.Code, w.Body.String())
	}
	var aliasResp struct {
		Group storage.DailyDiscoveryAliasGroup `json:"group"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &aliasResp)
	if w := req("DELETE", fmt.Sprintf("/admin/discover/daily/aliases/%d", aliasResp.Group.GroupID), "", csrf, true); w.Code != 200 {
		t.Fatalf("delete alias group: %d %s", w.Code, w.Body.String())
	}

	// 4. Watchlist CRUD.
	w = req("POST", "/admin/discover/daily/watchlist", `{"artist":"Eve","title":"AIYOU","releaseType":"EP","releaseDate":"2026-11-25","note":"待查"}`, csrf, true)
	if w.Code != 200 {
		t.Fatalf("add watchlist: %d %s", w.Code, w.Body.String())
	}
	var watchResp struct {
		Item storage.DailyDiscoveryWatchItem `json:"item"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &watchResp)
	w = req("GET", "/admin/discover/daily/watchlist.json", "", "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"AIYOU"`) {
		t.Fatalf("list watchlist: %d %s", w.Code, w.Body.String())
	}
	if w := req("DELETE", fmt.Sprintf("/admin/discover/daily/watchlist/%d", watchResp.Item.ID), "", csrf, true); w.Code != 200 {
		t.Fatalf("delete watchlist: %d %s", w.Code, w.Body.String())
	}

	// 5. Seed a daily item + cached cover, test editions, cover serving, status change, and non-RG acquisition.
	edID, _ := app.store.UpsertDailyDiscoveryEdition(context.Background(), "2026-11-28", nil)
	item, err := app.store.InsertDailyDiscoveryItem(context.Background(), storage.DailyDiscoveryItem{
		EditionID: edID, Lane: "new_release", ReleaseKey: "suisei::stellar",
		Artist: "星街すいせい", CanonicalArtist: "suisei", Title: "Stellar", ReleaseType: "Single", ReleaseDate: "2026-11-28",
	})
	if err != nil {
		t.Fatalf("seed item: %v", err)
	}
	coverDir := filepath.Join(dir, "daily-discovery-covers")
	_ = os.MkdirAll(coverDir, 0o750)
	_ = os.WriteFile(filepath.Join(coverDir, fmt.Sprintf("%d.jpg", item.ID)), []byte("jpegdata"), 0o640)
	_ = app.store.UpdateDailyDiscoveryItemCover(context.Background(), item.ID, ".jpg")

	w = req("GET", fmt.Sprintf("/admin/discover/daily/covers/%d", item.ID), "", "", true)
	if w.Code != 200 || w.Body.String() != "jpegdata" {
		t.Fatalf("cover serve failed: %d %q", w.Code, w.Body.String())
	}

	w = req("GET", "/admin/discover/daily/editions.json", "", "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"Stellar"`) {
		t.Fatalf("editions.json: %d %s", w.Code, w.Body.String())
	}

	// Non-RG Jackett search & acquire (while RG identity is NOT ready!).
	w = req("POST", fmt.Sprintf("/admin/discover/daily/%d/search", item.ID), `{"q":"星街すいせい Stellar"}`, csrf, true)
	if w.Code != 200 {
		t.Fatalf("daily search failed: %d %s", w.Code, w.Body.String())
	}
	var searchResp struct {
		SearchID string `json:"searchId"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &searchResp)
	w = req("POST", fmt.Sprintf("/admin/discover/daily/%d/acquire", item.ID), fmt.Sprintf(`{"searchId":%q,"resultIdx":0,"idempotencyKey":"idem-daily-http"}`, searchResp.SearchID), csrf, true)
	if w.Code != 202 || !strings.Contains(w.Body.String(), `"targetKind":"daily"`) {
		t.Fatalf("daily acquire failed: %d %s", w.Code, w.Body.String())
	}
	w = req("GET", "/admin/discover/acquisitions.json", "", "", true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), fmt.Sprintf("/admin/discover/daily/covers/%d", item.ID)) {
		t.Fatalf("acquisitions.json missing daily task/cover: %d %s", w.Code, w.Body.String())
	}

	// Mutating an actively acquired item must be rejected with 409 acquisition_active.
	if w := req("POST", fmt.Sprintf("/admin/discover/daily/items/%d/listened", item.ID), "", csrf, true); w.Code != 409 || !strings.Contains(w.Body.String(), "acquisition_active") {
		t.Fatalf("expected 409 acquisition_active for acquired item, got %d %s", w.Code, w.Body.String())
	}

	// Status transitions on a non-acquired item: listened -> handled -> restore.
	item2, err := app.store.InsertDailyDiscoveryItem(context.Background(), storage.DailyDiscoveryItem{
		EditionID: edID, Lane: "backlog", ReleaseKey: "reol::missed",
		Artist: "Reol", CanonicalArtist: "reol", Title: "Missed", ReleaseType: "Single", ReleaseDate: "2026-10-10",
	})
	if err != nil {
		t.Fatalf("seed item2: %v", err)
	}
	if w := req("POST", fmt.Sprintf("/admin/discover/daily/items/%d/listened", item2.ID), "", csrf, true); w.Code != 200 {
		t.Fatalf("mark listened: %d %s", w.Code, w.Body.String())
	}
	if w := req("GET", "/admin/discover/daily/handled.json", "", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), `"Missed"`) {
		t.Fatalf("handled.json: %d %s", w.Code, w.Body.String())
	}
	if w := req("POST", fmt.Sprintf("/admin/discover/daily/items/%d/restore", item2.ID), "", csrf, true); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
}
