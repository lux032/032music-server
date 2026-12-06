package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/scanner"
	"github.com/lux032/032music-server/internal/storage"
)

func TestAdminDeleteTracksAndTrackDeleteRulesFlow(t *testing.T) {
	ctx := context.Background()
	store := credentialTestStore(t)
	cfg := credentialTestConfig(t)
	musicRoot := t.TempDir()
	cfg.MusicDirectory = musicRoot

	if err := store.EnsureLibrary(ctx, "Default", musicRoot); err != nil {
		t.Fatal(err)
	}
	library, err := store.LibraryByRoot(ctx, musicRoot)
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	scanMgr := scanner.New(ctx, store, logger, library, t.TempDir())
	app, err := NewApp(cfg, store, scanMgr, nil, logger, "test")
	if err != nil {
		t.Fatal(err)
	}
	handler := app.Handler()

	// Seed 2 albums: Multi (3 tracks) and Solo (1 track by SoloArtist).
	seed := []storage.ImportInput{
		{
			LibraryID:    library.ID,
			RelativePath: "Multi/01.flac",
			FileSize:     100,
			ModifiedAtNS: 100,
			Metadata:     metadata.AudioMetadata{Title: "Track One", Album: "Multi", Artists: []string{"Band"}, AlbumArtists: []string{"Band"}, DiscNumber: 1, TrackNumber: 1},
		},
		{
			LibraryID:    library.ID,
			RelativePath: "Multi/02:bonus\r\nline.flac",
			FileSize:     100,
			ModifiedAtNS: 100,
			Metadata:     metadata.AudioMetadata{Title: "Bonus Track", Album: "Multi", Artists: []string{"Band"}, AlbumArtists: []string{"Band"}, DiscNumber: 1, TrackNumber: 2},
		},
		{
			LibraryID:    library.ID,
			RelativePath: "Multi/03.flac",
			FileSize:     100,
			ModifiedAtNS: 100,
			Metadata:     metadata.AudioMetadata{Title: "Track Three", Album: "Multi", Artists: []string{"Band"}, AlbumArtists: []string{"Band"}, DiscNumber: 1, TrackNumber: 3},
		},
		{
			LibraryID:    library.ID,
			RelativePath: "Solo/01.flac",
			FileSize:     100,
			ModifiedAtNS: 100,
			Metadata:     metadata.AudioMetadata{Title: "Only Song", Album: "Solo", Artists: []string{"SoloArtist"}, AlbumArtists: []string{"SoloArtist"}, DiscNumber: 1, TrackNumber: 1},
		},
	}
	for _, in := range seed {
		full := filepath.Join(musicRoot, filepath.FromSlash(in.RelativePath))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("fLaC"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := store.ImportTrack(ctx, in); err != nil {
			t.Fatal(err)
		}
	}

	albums, err := store.ListAlbums(ctx, storage.Filters{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	albumByTitle := map[string]int64{}
	for _, al := range albums {
		albumByTitle[al.Title] = al.ID
	}
	tracks, err := store.ListTracks(ctx, storage.Filters{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	trackByTitle := map[string]int64{}
	for _, tr := range tracks {
		trackByTitle[tr.Title] = tr.ID
	}

	// Unauthenticated POST /admin/tracks/delete and /admin/library/rules/tracks/delete must be rejected.
	for _, path := range []string{"/admin/tracks/delete", albumRulesPath + "/tracks/delete"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader("track=1")))
		if rec.Code != http.StatusSeeOther && rec.Code != http.StatusFound && rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("unauthenticated POST %s = %d, want rejected", path, rec.Code)
		}
	}

	cookie := mustLogin(t, handler, "admin", testAdminPassword)

	// Album detail page and /admin/tracks must render single-track removal UI.
	albumPage := getWithCookie(handler, "/admin/albums/"+strconv.FormatInt(albumByTitle["Multi"], 10), cookie)
	if albumPage.Code != http.StatusOK {
		t.Fatalf("GET album detail = %d", albumPage.Code)
	}
	albumBody := albumPage.Body.String()
	for _, want := range []string{
		`data-track-delete-selected`,
		`data-track-bulk-delete-form`,
		`action="/admin/tracks/delete"`,
		`data-track-delete-confirm`,
		`disabled data-requires-confirm`,
		`从曲库移除所选`,
		`从曲库移除`,
	} {
		if !strings.Contains(albumBody, want) {
			t.Fatalf("album detail page missing %q", want)
		}
	}
	tracksPage := getWithCookie(handler, "/admin/tracks", cookie)
	if tracksPage.Code != http.StatusOK {
		t.Fatalf("GET /admin/tracks = %d", tracksPage.Code)
	}
	if !strings.Contains(tracksPage.Body.String(), `class="drawer-danger-zone"`) || !strings.Contains(tracksPage.Body.String(), `disabled data-requires-confirm`) || !strings.Contains(tracksPage.Body.String(), `action="/admin/tracks/delete"`) {
		t.Fatal("/admin/tracks page missing drawer single-track delete UI")
	}
	// Empty single-track rules zero state on /admin/library/rules.
	emptyRulesPage := getWithCookie(handler, albumRulesPath, cookie)
	if emptyRulesPage.Code != http.StatusOK || !strings.Contains(emptyRulesPage.Body.String(), "没有单曲屏蔽规则") {
		t.Fatalf("empty rules page missing single-track zero-state (status=%d)", emptyRulesPage.Code)
	}

	// REST API DELETE /api/v1/tracks/{id} must NOT be exposed.
	apiDel := httptest.NewRecorder()
	apiReq := httptest.NewRequest(http.MethodDelete, "/api/v1/tracks/"+strconv.FormatInt(trackByTitle["Track One"], 10), nil)
	apiReq.AddCookie(cookie)
	handler.ServeHTTP(apiDel, apiReq)
	if apiDel.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /api/v1/tracks/{id} = %d, want 405", apiDel.Code)
	}

	// Forged CSRF must return 403 and keep DB intact.
	badCSRF := postSecurity(t, app, handler, cookie, "/admin/tracks/delete", url.Values{
		"csrfToken": {"forged"},
		"track":     {strconv.FormatInt(trackByTitle["Bonus Track"], 10)},
	})
	if badCSRF.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF status = %d, want 403", badCSRF.Code)
	}
	if cnt, _ := store.CountTrackDeleteRules(ctx); cnt != 0 {
		t.Fatalf("expected 0 rules after bad CSRF, got %d", cnt)
	}

	// Malformed URL-encoded form body must be rejected with 400 BEFORE deleting any valid track ID.
	malformedReq := httptest.NewRequest(http.MethodPost, "/admin/tracks/delete", strings.NewReader("track="+strconv.FormatInt(trackByTitle["Track One"], 10)+"&track=%ZZ"))
	malformedReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	malformedReq.AddCookie(cookie)
	malformedRec := httptest.NewRecorder()
	handler.ServeHTTP(malformedRec, malformedReq)
	if malformedRec.Code != http.StatusBadRequest {
		t.Fatalf("malformed form status = %d, want 400", malformedRec.Code)
	}
	if cnt, _ := store.CountTrackDeleteRules(ctx); cnt != 0 {
		t.Fatalf("malformed form mutated rules: got %d, want 0", cnt)
	}

	// Empty selection redirects cleanly.
	emptySel := postSecurity(t, app, handler, cookie, "/admin/tracks/delete", url.Values{
		"returnTo": {"/admin/albums/" + strconv.FormatInt(albumByTitle["Multi"], 10)},
	})
	if emptySel.Code != http.StatusSeeOther || !strings.Contains(emptySel.Header().Get("Location"), url.QueryEscape("请先选择要移除的歌曲")) {
		t.Fatalf("empty selection: status=%d loc=%q", emptySel.Code, emptySel.Header().Get("Location"))
	}

	// 1. Delete one track ("Bonus Track" with colon in path) from Multi album -> stays on album page.
	multiPath := "/admin/albums/" + strconv.FormatInt(albumByTitle["Multi"], 10)
	delOne := postSecurity(t, app, handler, cookie, "/admin/tracks/delete", url.Values{
		"track":    {strconv.FormatInt(trackByTitle["Bonus Track"], 10)},
		"returnTo": {multiPath},
	})
	if delOne.Code != http.StatusSeeOther {
		t.Fatalf("delete single track status = %d", delOne.Code)
	}
	loc1 := delOne.Header().Get("Location")
	if !strings.HasPrefix(loc1, multiPath+"?notice=") || !strings.Contains(loc1, url.QueryEscape("已从曲库移除 1 首歌曲")) {
		t.Fatalf("delete single track location = %q", loc1)
	}

	// 2. Batch delete remaining 2 tracks of Multi album -> album becomes empty & redirects to /admin/albums.
	delRest := postSecurity(t, app, handler, cookie, "/admin/tracks/delete", url.Values{
		"track":    {strconv.FormatInt(trackByTitle["Track One"], 10), strconv.FormatInt(trackByTitle["Track Three"], 10)},
		"returnTo": {multiPath},
	})
	if delRest.Code != http.StatusSeeOther {
		t.Fatalf("delete remaining tracks status = %d", delRest.Code)
	}
	loc2 := delRest.Header().Get("Location")
	if !strings.HasPrefix(loc2, "/admin/albums?notice=") || !strings.Contains(loc2, url.QueryEscape("所属空专辑已一并移除")) {
		t.Fatalf("delete last tracks of album should redirect to /admin/albums, got %q", loc2)
	}

	// Stale concurrent second request targeting the already-deleted album detail page must ALSO fall back to /admin/albums (not 404).
	staleDel := postSecurity(t, app, handler, cookie, "/admin/tracks/delete", url.Values{
		"track":    {strconv.FormatInt(trackByTitle["Track One"], 10)},
		"returnTo": {multiPath},
	})
	if staleDel.Code != http.StatusSeeOther || !strings.HasPrefix(staleDel.Header().Get("Location"), "/admin/albums?notice=") {
		t.Fatalf("stale delete from removed album should redirect to /admin/albums, got status=%d loc=%q", staleDel.Code, staleDel.Header().Get("Location"))
	}

	// 3. Delete sole track of Solo album from artist detail returnTo -> orphan artist redirects to /admin/artists/album.
	artists, err := store.ListArtists(ctx, storage.Filters{Query: "SoloArtist", Limit: 10})
	if err != nil || len(artists) != 1 {
		t.Fatalf("find SoloArtist: %+v err=%v", artists, err)
	}
	delSolo := postSecurity(t, app, handler, cookie, "/admin/tracks/delete", url.Values{
		"track":    {strconv.FormatInt(trackByTitle["Only Song"], 10)},
		"returnTo": {"/admin/artists/" + strconv.FormatInt(artists[0].ID, 10)},
	})
	if delSolo.Code != http.StatusSeeOther || !strings.HasPrefix(delSolo.Header().Get("Location"), "/admin/artists/album?notice=") {
		t.Fatalf("delete solo artist's last track location = %q (status=%d)", delSolo.Header().Get("Location"), delSolo.Code)
	}

	// Rules page renders all 4 single-track delete rules (including colon path).
	if cnt, err := store.CountTrackDeleteRules(ctx); err != nil || cnt != 4 {
		t.Fatalf("CountTrackDeleteRules = (%d, %v), want 4", cnt, err)
	}
	rulesPage := getWithCookie(handler, albumRulesPath, cookie)
	if rulesPage.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", albumRulesPath, rulesPage.Code)
	}
	rulesBody := rulesPage.Body.String()
	colonRuleValue := encodeTrackDeleteRuleValue(library.ID, "Multi/02:bonus\r\nline.flac")
	for _, want := range []string{
		`已屏蔽入库的单曲（4）`,
		`action="/admin/library/rules/tracks/delete"`,
		`Bonus Track`,
		colonRuleValue,
		`Only Song`,
		`Solo/01.flac`,
		`需一并解除专辑规则后才能重新入库`,
	} {
		if !strings.Contains(rulesBody, want) {
			t.Fatalf("rules page missing %q", want)
		}
	}

	// Invalid CSRF on /admin/library/rules/tracks/delete returns 403.
	badRuleCSRF := postSecurity(t, app, handler, cookie, albumRulesPath+"/tracks/delete", url.Values{
		"csrfToken": {"forged"},
		"trackRule": {colonRuleValue},
	})
	if badRuleCSRF.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF on track rules delete = %d, want 403", badRuleCSRF.Code)
	}

	// Unblock colon+CRLF-path track rule with rescan=1; the other 3 files remain on
	// disk so their delete rules stay active for the subsequent batch unblock.
	unblockOne := postSecurity(t, app, handler, cookie, albumRulesPath+"/tracks/delete", url.Values{
		"trackRule": {colonRuleValue},
		"rescan":    {"1"},
	})
	if unblockOne.Code != http.StatusSeeOther || !strings.Contains(unblockOne.Header().Get("Location"), url.QueryEscape("已解除 1 条单曲屏蔽规则，并已启动增量扫描")) {
		t.Fatalf("unblock track rule with rescan: status=%d loc=%q", unblockOne.Code, unblockOne.Header().Get("Location"))
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, jobErr := store.LatestScanJob(ctx)
		if jobErr == nil && job.ID > 0 && job.Status != "queued" && job.Status != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Re-importing Multi/02:bonus\r\nline.flac now succeeds!
	res, err := store.ImportTrackBatchDetailed(ctx, []storage.ImportInput{seed[1]})
	if err != nil || len(res) != 1 || res[0].RuleSkipped || res[0].Err != nil {
		t.Fatalf("re-import after unblock = %+v, err=%v; want normal import", res, err)
	}

	// Batch unblock remaining 3 rules using encoded values.
	unblockBatch := postSecurity(t, app, handler, cookie, albumRulesPath+"/tracks/delete", url.Values{
		"trackRule": {
			encodeTrackDeleteRuleValue(library.ID, "Multi/01.flac"),
			encodeTrackDeleteRuleValue(library.ID, "Multi/03.flac"),
			encodeTrackDeleteRuleValue(library.ID, "Solo/01.flac"),
		},
	})
	if unblockBatch.Code != http.StatusSeeOther || !strings.Contains(unblockBatch.Header().Get("Location"), url.QueryEscape("已解除 3 条单曲屏蔽规则")) {
		t.Fatalf("batch unblock track rules: status=%d loc=%q", unblockBatch.Code, unblockBatch.Header().Get("Location"))
	}
	if cnt, err := store.CountTrackDeleteRules(ctx); err != nil || cnt != 0 {
		t.Fatalf("CountTrackDeleteRules after batch unblock = (%d, %v), want 0", cnt, err)
	}

	// Lifting a rule from a secondary library NOT serviced by a.scanner must NOT report starting a scan.
	otherRoot := t.TempDir()
	if err := store.EnsureLibrary(ctx, "Secondary", otherRoot); err != nil {
		t.Fatal(err)
	}
	otherLib, err := store.LibraryByRoot(ctx, otherRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ImportTrack(ctx, storage.ImportInput{
		LibraryID:    otherLib.ID,
		RelativePath: "Ext/01.flac",
		FileSize:     100,
		ModifiedAtNS: 100,
		Metadata:     metadata.AudioMetadata{Title: "Ext Song", Album: "Ext", Artists: []string{"ExtArtist"}, AlbumArtists: []string{"ExtArtist"}, DiscNumber: 1, TrackNumber: 1},
	}); err != nil {
		t.Fatal(err)
	}
	extTracks, err := store.ListTracks(ctx, storage.Filters{Query: "Ext Song", Limit: 5})
	if err != nil || len(extTracks) != 1 {
		t.Fatalf("find Ext Song: %+v err=%v", extTracks, err)
	}
	if _, err := store.DeleteTracks(ctx, []int64{extTracks[0].ID}); err != nil {
		t.Fatal(err)
	}
	otherUnblock := postSecurity(t, app, handler, cookie, albumRulesPath+"/tracks/delete", url.Values{
		"trackRule": {encodeTrackDeleteRuleValue(otherLib.ID, "Ext/01.flac")},
		"rescan":    {"1"},
	})
	if otherUnblock.Code != http.StatusSeeOther || !strings.Contains(otherUnblock.Header().Get("Location"), url.QueryEscape("未触发扫描")) {
		t.Fatalf("other-library unblock with rescan = status %d loc %q, want non-scanned notice", otherUnblock.Code, otherUnblock.Header().Get("Location"))
	}
}
