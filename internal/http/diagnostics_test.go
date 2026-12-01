package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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

	"github.com/lux032/032music-server/internal/enrichment"
	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func diagTestApp(t *testing.T) (*App, *storage.Store, http.Handler, *enrichment.Manager, *http.Cookie, string) {
	t.Helper()
	app, store, _ := setupTestApp(t)
	ctx := context.Background()
	cacheDir := t.TempDir()
	mgr := enrichment.New(ctx, store, slog.New(slog.NewTextHandler(io.Discard, nil)), cacheDir)
	app.enrichment = mgr
	cookie := loginCookie(t, app)
	handler := app.Handler()

	// Extract CSRF token from /admin/review meta tag.
	body := getAdmin(t, handler, cookie, "/admin/review")
	const marker = `name="csrf-token" content="`
	idx := strings.Index(body, marker)
	if idx < 0 {
		t.Fatal("missing csrf-token meta tag")
	}
	rest := body[idx+len(marker):]
	csrf := rest[:strings.IndexByte(rest, '"')]
	return app, store, handler, mgr, cookie, csrf
}

func diagDoJSON(t *testing.T, handler http.Handler, method, target string, cookie *http.Cookie, csrf string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, body)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func seedDiagArtistWithRole(t *testing.T, store *storage.Store, libID int64, relPath, performerName, composerName string) (performerID, composerID int64) {
	t.Helper()
	ctx := context.Background()
	db := openReviewTestDB(t, store)
	meta := metadata.AudioMetadata{
		Title:        "Track " + relPath,
		Album:        "Album " + relPath,
		Artists:      []string{performerName},
		AlbumArtists: []string{performerName},
		DiscNumber:   1,
		TrackNumber:  1,
	}
	if composerName != "" {
		meta.Composer = composerName
	}
	if err := store.ImportTrack(ctx, storage.ImportInput{
		LibraryID:    libID,
		RelativePath: relPath,
		FileSize:     128,
		ModifiedAtNS: 1,
		Metadata:     meta,
	}); err != nil {
		t.Fatalf("import %s: %v", relPath, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name=?`, performerName).Scan(&performerID); err != nil {
		t.Fatalf("lookup performer %s: %v", performerName, err)
	}
	if composerName != "" {
		if err := db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name=?`, composerName).Scan(&composerID); err != nil {
			t.Fatalf("lookup composer %s: %v", composerName, err)
		}
	}
	return performerID, composerID
}

func TestAutoQueueDiagnosticsAuthCSRFStateGuardAndBatchValidation(t *testing.T) {
	app, store, handler, _, cookie, csrf := diagTestApp(t)
	ctx := context.Background()
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)

	// 1. Auth checks: all GET & POST auto-queue endpoints reject unauthenticated calls with 401 + no-store.
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/admin/matches/biographies/auto-queue/items.json"},
		{http.MethodGet, "/admin/matches/images/auto-queue/items.json"},
		{http.MethodGet, "/admin/matches/auto-queues/status.json"},
		{http.MethodPost, "/admin/matches/biographies/auto-queue/1/retry"},
		{http.MethodPost, "/admin/matches/biographies/auto-queue/1/dismiss"},
		{http.MethodPost, "/admin/matches/biographies/auto-queue/retry-failed"},
		{http.MethodPost, "/admin/matches/biographies/auto-queue/clear-failed"},
		{http.MethodPost, "/admin/matches/images/auto-queue/1/retry"},
		{http.MethodPost, "/admin/matches/images/auto-queue/1/dismiss"},
		{http.MethodPost, "/admin/matches/images/auto-queue/retry-failed"},
		{http.MethodPost, "/admin/matches/images/auto-queue/clear-failed"},
	} {
		rec := diagDoJSON(t, handler, tc.method, tc.path, nil, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauth status = %d, want 401", tc.method, tc.path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s %s unauth Cache-Control = %q, want no-store", tc.method, tc.path, got)
		}
	}

	// 2. CSRF checks: all POST endpoints reject missing/bad CSRF with 403 + no-store.
	for _, path := range []string{
		"/admin/matches/biographies/auto-queue/1/retry",
		"/admin/matches/biographies/auto-queue/1/dismiss",
		"/admin/matches/biographies/auto-queue/retry-failed",
		"/admin/matches/biographies/auto-queue/clear-failed",
		"/admin/matches/images/auto-queue/1/retry",
		"/admin/matches/images/auto-queue/1/dismiss",
		"/admin/matches/images/auto-queue/retry-failed",
		"/admin/matches/images/auto-queue/clear-failed",
	} {
		rec := diagDoJSON(t, handler, http.MethodPost, path, cookie, "wrong-csrf", map[string]any{"artistIds": []int64{1}})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST %s bad CSRF status = %d, want 403", path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("POST %s bad CSRF Cache-Control = %q, want no-store", path, got)
		}
	}

	// Seed performer + pure credit composer + running artist.
	perfID, creditID := seedDiagArtistWithRole(t, store, libID, "aq/01.flac", "Aimer", "Hiroyuki Sawano")
	runningID, _ := seedDiagArtistWithRole(t, store, libID, "aq/02.flac", "milet", "")
	for _, id := range []int64{perfID, creditID, runningID} {
		if _, err := db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id,source,external_id,display_name,raw_json,fetched_at) VALUES(?,'musicbrainz',?,'Artist','{}','2026-12-01T00:00:00Z')`, id, "mbid-"+strconv.FormatInt(id, 10)); err != nil {
			t.Fatal(err)
		}
	}

	// Insert failed biography auto-queue rows including legacy raw api_key credential.
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_biography_auto_queue(artist_id,trigger_source,status,attempts,next_retry_at,last_error) VALUES
		(?,'manual_confirm','failed',3,'2026-12-01T00:00:00Z','Get "https://ws.audioscrobbler.com/2.0/?api_key=BIO_SECRET_999&method=artist.getinfo": context deadline exceeded after 60s'),
		(?,'auto_match','failed',3,'2026-12-01T00:00:00Z','HTTP 429 too many requests'),
		(?,'auto_match','running',1,'2026-12-01T00:00:00Z','')`, perfID, creditID, runningID); err != nil {
		t.Fatal(err)
	}

	// 3. GET biography auto-queue items: pagination validation, entity URL performer vs credit, DTO redaction.
	if rec := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/biographies/auto-queue/items.json?limit=0", cookie, "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("limit=0 status = %d, want 400", rec.Code)
	}
	if rec := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/biographies/auto-queue/items.json?offset=-1", cookie, "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("offset=-1 status = %d, want 400", rec.Code)
	}
	if rec := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/biographies/auto-queue/items.json?status=running", cookie, "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("status=running status = %d, want 400", rec.Code)
	}

	rec := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/biographies/auto-queue/items.json?status=failed&limit=200&offset=0", cookie, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET bio items = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("GET bio items Cache-Control = %q, want no-store", got)
	}
	if strings.Contains(rec.Body.String(), "BIO_SECRET_999") {
		t.Fatalf("bio items leaked api_key secret: %s", rec.Body.String())
	}
	var bioPage diagResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &bioPage); err != nil {
		t.Fatal(err)
	}
	if bioPage.Total != 2 || bioPage.RecordedTotal != 2 || bioPage.RunFailedCount != 2 || !bioPage.DetailAvailable || bioPage.Limit != 100 || len(bioPage.Items) != 2 {
		t.Fatalf("unexpected bioPage metadata: %+v", bioPage)
	}
	urlsByID := map[int64]string{}
	for _, it := range bioPage.Items {
		urlsByID[it.EntityID] = it.URL
		if it.RetryURL == "" || it.DismissURL == "" || it.Attempts != 3 || it.MaxAttempts != 3 {
			t.Errorf("incomplete bio diag item: %+v", it)
		}
	}
	if urlsByID[perfID] != "/admin/artists/"+strconv.FormatInt(perfID, 10)+"?view=profile" {
		t.Errorf("performer url = %q", urlsByID[perfID])
	}
	if urlsByID[creditID] != "/admin/credits/"+strconv.FormatInt(creditID, 10) {
		t.Errorf("pure credit url = %q", urlsByID[creditID])
	}

	// 4. State-guard idempotency: retrying a running row returns 200 matched=false and does not clobber status.
	rec = diagDoJSON(t, handler, http.MethodPost, "/admin/matches/biographies/auto-queue/"+strconv.FormatInt(runningID, 10)+"/retry", cookie, csrf, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry running bio item = %d: %s", rec.Code, rec.Body.String())
	}
	var actionResp struct {
		OK      bool   `json:"ok"`
		Matched bool   `json:"matched"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &actionResp); err != nil {
		t.Fatal(err)
	}
	if !actionResp.OK || actionResp.Matched || actionResp.Status != "running" {
		t.Fatalf("retry running item resp = %+v, want matched=false status=running", actionResp)
	}

	// Dismissing perfID succeeds; repeating returns 200 matched=false idempotently.
	rec = diagDoJSON(t, handler, http.MethodPost, "/admin/matches/biographies/auto-queue/"+strconv.FormatInt(perfID, 10)+"/dismiss", cookie, csrf, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss bio item = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &actionResp); err != nil || !actionResp.Matched {
		t.Fatalf("first dismiss resp = %+v err=%v", actionResp, err)
	}
	rec = diagDoJSON(t, handler, http.MethodPost, "/admin/matches/biographies/auto-queue/"+strconv.FormatInt(perfID, 10)+"/dismiss", cookie, csrf, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat dismiss bio item = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &actionResp); err != nil || actionResp.Matched {
		t.Fatalf("repeat dismiss must be idempotent matched=false: %+v err=%v", actionResp, err)
	}

	// Now total failed == 1 (only creditID): combined status & bio status expose singleFailure!
	statusRec := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/auto-queues/status.json", cookie, "", nil)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET auto-queues/status.json = %d", statusRec.Code)
	}
	var combined autoQueueCombinedStatus
	if err := json.Unmarshal(statusRec.Body.Bytes(), &combined); err != nil {
		t.Fatal(err)
	}
	if combined.TotalFailed != 1 || combined.SingleFailure == nil || combined.SingleFailure.ArtistID != creditID || combined.SingleFailure.QueueKind != "bio" || combined.SingleFailure.URL != "/admin/credits/"+strconv.FormatInt(creditID, 10) {
		t.Fatalf("unexpected combined singleFailure: %+v", combined)
	}

	// 5. Batch validation: empty, >100, and non-positive IDs return 400.
	over100 := make([]int64, 101)
	for i := range over100 {
		over100[i] = int64(i + 1)
	}
	for _, body := range []map[string]any{
		{"artistIds": []int64{}},
		{"artistIds": []int64{0}},
		{"artistIds": []int64{-5}},
		{"artistIds": over100},
	} {
		for _, path := range []string{
			"/admin/matches/biographies/auto-queue/retry-failed",
			"/admin/matches/biographies/auto-queue/clear-failed",
			"/admin/matches/images/auto-queue/retry-failed",
			"/admin/matches/images/auto-queue/clear-failed",
		} {
			r := diagDoJSON(t, handler, http.MethodPost, path, cookie, csrf, body)
			if r.Code != http.StatusBadRequest {
				t.Fatalf("POST %s invalid batch %v status = %d, want 400", path, len(body["artistIds"].([]int64)), r.Code)
			}
		}
	}

	// Form-encoded batch clear with csrf_token field works cleanly.
	formVals := url.Values{
		"csrf_token": {csrf},
		"artistIds":  {strconv.FormatInt(creditID, 10)},
	}
	formReq := httptest.NewRequest(http.MethodPost, "/admin/matches/biographies/auto-queue/clear-failed", strings.NewReader(formVals.Encode()))
	formReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	formReq.AddCookie(cookie)
	formRec := httptest.NewRecorder()
	handler.ServeHTTP(formRec, formReq)
	if formRec.Code != http.StatusOK {
		t.Fatalf("form clear-failed status = %d: %s", formRec.Code, formRec.Body.String())
	}

	// 6. Image auto-queue: clearedNoLongerNeeded when artist has no confirmed MB profile (or custom image).
	ineligibleID, _ := seedDiagArtistWithRole(t, store, libID, "aq/03.flac", "NoMBArtist", "")
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_image_auto_queue(artist_id,trigger_source,status,attempts,last_error) VALUES
		(?,'auto_match','failed',3,'fanart lookup failed: https://webservice.fanart.tv/v3/music/id?api_key=FANART_SECRET_123'),
		(?,'auto_match','failed',3,'timeout waiting for deezer')`, perfID, ineligibleID); err != nil {
		t.Fatal(err)
	}

	// Direct retry on ineligibleID clears row with clearedNoLongerNeeded=true!
	imgRetryIneligible := diagDoJSON(t, handler, http.MethodPost, "/admin/matches/images/auto-queue/"+strconv.FormatInt(ineligibleID, 10)+"/retry", cookie, csrf, nil)
	if imgRetryIneligible.Code != http.StatusOK {
		t.Fatalf("image retry ineligible status = %d: %s", imgRetryIneligible.Code, imgRetryIneligible.Body.String())
	}
	var imgRetryResp struct {
		OK                    bool   `json:"ok"`
		Matched               bool   `json:"matched"`
		Retried               bool   `json:"retried"`
		ClearedNoLongerNeeded bool   `json:"clearedNoLongerNeeded"`
		Message               string `json:"message"`
	}
	if err := json.Unmarshal(imgRetryIneligible.Body.Bytes(), &imgRetryResp); err != nil {
		t.Fatal(err)
	}
	if !imgRetryResp.OK || !imgRetryResp.Matched || imgRetryResp.Retried || !imgRetryResp.ClearedNoLongerNeeded || imgRetryResp.Message != "已无需补图，记录已清除" {
		t.Fatalf("unexpected image retry ineligible resp: %+v", imgRetryResp)
	}

	// Eligible image failed item redacts FANART_SECRET_123 on GET items.json.
	imgListRec := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/images/auto-queue/items.json", cookie, "", nil)
	if imgListRec.Code != http.StatusOK {
		t.Fatalf("GET image items = %d: %s", imgListRec.Code, imgListRec.Body.String())
	}
	if strings.Contains(imgListRec.Body.String(), "FANART_SECRET_123") {
		t.Fatalf("image items leaked fanart api_key: %s", imgListRec.Body.String())
	}
	var imgPage diagResponse
	if err := json.Unmarshal(imgListRec.Body.Bytes(), &imgPage); err != nil {
		t.Fatal(err)
	}
	if imgPage.Total != 1 || len(imgPage.Items) != 1 || imgPage.Items[0].EntityID != perfID {
		t.Fatalf("unexpected image items page: %+v", imgPage)
	}
	if !quietAccessLogPath("/admin/matches/auto-queues/status.json") {
		t.Fatal("/admin/matches/auto-queues/status.json must be quiet in access log")
	}
	_ = app
}

func TestCoreBatchRunItemsDiagnosticsAndRedaction(t *testing.T) {
	_, store, handler, _, cookie, _ := diagTestApp(t)
	ctx := context.Background()
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)

	// 1. Auth + path ID validation + 404 across all 5 run items endpoints.
	runItemEndpoints := []string{
		"/admin/matches/runs",
		"/admin/matches/images/runs",
		"/admin/matches/biographies/runs",
		"/admin/ai-review/runs",
		"/admin/enrichment/runs",
	}
	for _, base := range runItemEndpoints {
		if rec := diagDoJSON(t, handler, http.MethodGet, base+"/1/items.json", nil, "", nil); rec.Code != http.StatusUnauthorized || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unauth %s = %d cc=%q", base, rec.Code, rec.Header().Get("Cache-Control"))
		}
		if rec := diagDoJSON(t, handler, http.MethodGet, base+"/abc/items.json", cookie, "", nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("non-numeric %s = %d, want 400", base, rec.Code)
		}
		if rec := diagDoJSON(t, handler, http.MethodGet, base+"/999999/items.json", cookie, "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("missing %s = %d, want 404", base, rec.Code)
		}
		if rec := diagDoJSON(t, handler, http.MethodGet, base+"/1/items.json?limit=-2", cookie, "", nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad limit %s = %d, want 400", base, rec.Code)
		}
	}

	// Seed entities: performer, pure credit artist, album, track, work.
	perfID, creditID := seedDiagArtistWithRole(t, store, libID, "runs/01.flac", "YOASOBI", "Ayase")
	var albumID, trackID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM albums LIMIT 1`).Scan(&albumID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT id FROM tracks LIMIT 1`).Scan(&trackID); err != nil {
		t.Fatal(err)
	}
	work, err := store.CreateWork(ctx, storage.WorkInput{Title: "Frieren", Type: "anime"})
	if err != nil {
		t.Fatal(err)
	}
	// Mark perfID as now having a confirmed external profile & manual biography & custom image -> resolved in batch histories!
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id,source,external_id,display_name,raw_json,fetched_at) VALUES(?,'musicbrainz','mbid-yoasobi','YOASOBI','{}','2026-12-01T00:00:00Z')`, perfID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE artists SET user_biography='Manual bio' WHERE id=?`, perfID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_custom_images(artist_id,content_hash,mime_type,file_path,byte_size) VALUES(?,'hash1','image/jpeg','custom.jpg',123)`, perfID); err != nil {
		t.Fatal(err)
	}
	// Mark album as linked to work -> resolved in enrichment run items!
	if err := store.AddWorkAlbum(ctx, work.ID, albumID, "ost"); err != nil {
		t.Fatal(err)
	}

	// A. Artist Identity Match Run: 2 failed items (1 resolved performer + 1 unresolved credit with legacy api_key) + 1 pre-101 legacy run.
	res, err := db.ExecContext(ctx, `INSERT INTO artist_match_runs(status,total_artists,processed_artists,failed_artists,error_message,durable_version,finished_at) VALUES('failed',2,2,2,'Authorization: Bearer RUN_SECRET_1',1,'2026-12-01T00:05:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	artistRunID, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_match_run_items(run_id,object_id,status,outcome,error,input_json) VALUES
		(?,?,'completed','failed','context deadline exceeded','{}'),
		(?,?,'completed','failed','https://ws.audioscrobbler.com/2.0/?api_key=LEGACY_KEY_11&format=json 401 unauthorized','{}')`, artistRunID, perfID, artistRunID, creditID); err != nil {
		t.Fatal(err)
	}
	res, err = db.ExecContext(ctx, `INSERT INTO artist_match_runs(status,total_artists,processed_artists,failed_artists,durable_version) VALUES('completed',4,4,4,0)`)
	if err != nil {
		t.Fatal(err)
	}
	legacyArtistRunID, _ := res.LastInsertId()

	// Test pagination (limit=1, offset=0 and offset=1) + double-boundary redaction + resolved status + URLs.
	rPage1 := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/runs/"+strconv.FormatInt(artistRunID, 10)+"/items.json?limit=1&offset=0", cookie, "", nil)
	if rPage1.Code != http.StatusOK || rPage1.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("artist run items page1 = %d", rPage1.Code)
	}
	if strings.Contains(rPage1.Body.String(), "RUN_SECRET_1") {
		t.Fatalf("runErrorMessage leaked secret: %s", rPage1.Body.String())
	}
	var p1 diagResponse
	if err := json.Unmarshal(rPage1.Body.Bytes(), &p1); err != nil {
		t.Fatal(err)
	}
	if p1.Total != 2 || p1.RecordedTotal != 2 || p1.RunFailedCount != 2 || !p1.DetailAvailable || len(p1.Items) != 1 || p1.Items[0].Status != "resolved" || p1.Items[0].URL != "/admin/artists/"+strconv.FormatInt(perfID, 10)+"?view=profile" {
		t.Fatalf("unexpected artist match page1: %+v", p1)
	}
	rPage2 := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/runs/"+strconv.FormatInt(artistRunID, 10)+"/items.json?limit=1&offset=1", cookie, "", nil)
	if strings.Contains(rPage2.Body.String(), "LEGACY_KEY_11") {
		t.Fatalf("artist match page2 leaked api_key: %s", rPage2.Body.String())
	}
	var p2 diagResponse
	if err := json.Unmarshal(rPage2.Body.Bytes(), &p2); err != nil {
		t.Fatal(err)
	}
	if len(p2.Items) != 1 || p2.Items[0].Status != "failed" || p2.Items[0].URL != "/admin/credits/"+strconv.FormatInt(creditID, 10) || p2.Items[0].ReasonKind != storage.DiagnosticReasonAuth401 {
		t.Fatalf("unexpected artist match page2: %+v", p2)
	}
	rLegacy := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/runs/"+strconv.FormatInt(legacyArtistRunID, 10)+"/items.json", cookie, "", nil)
	var pLeg diagResponse
	if err := json.Unmarshal(rLegacy.Body.Bytes(), &pLeg); err != nil {
		t.Fatal(err)
	}
	if pLeg.DetailAvailable || pLeg.RunFailedCount != 4 || pLeg.RecordedTotal != 0 || len(pLeg.Items) != 0 {
		t.Fatalf("expected legacy detailAvailable=false: %+v", pLeg)
	}

	// B. Artist Image Backfill Run: 1 resolved (custom image) item + legacy api_key redaction.
	res, err = db.ExecContext(ctx, `INSERT INTO artist_image_backfill_runs(status,mode,total_items,processed_items,failed_items,finished_at) VALUES('completed','all',1,1,1,'2026-12-01T00:04:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	imgRunID, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_image_backfill_items(run_id,artist_id,artist_name,status,outcome,error) VALUES(?,?,?,'completed','failed','https://fanart.tv/?api_key=IMG_LEGACY_SECRET HTTP 403 forbidden')`, imgRunID, perfID, "YOASOBI"); err != nil {
		t.Fatal(err)
	}
	rImg := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/images/runs/"+strconv.FormatInt(imgRunID, 10)+"/items.json", cookie, "", nil)
	if rImg.Code != http.StatusOK || strings.Contains(rImg.Body.String(), "IMG_LEGACY_SECRET") {
		t.Fatalf("image run items = %d body=%s", rImg.Code, rImg.Body.String())
	}
	var imgResp diagResponse
	_ = json.Unmarshal(rImg.Body.Bytes(), &imgResp)
	if !imgResp.DetailAvailable || len(imgResp.Items) != 1 || imgResp.Items[0].Status != "resolved" {
		t.Fatalf("unexpected image run items: %+v", imgResp)
	}

	// C. Artist Biography Backfill Run: 1 resolved (manual bio) item.
	res, err = db.ExecContext(ctx, `INSERT INTO artist_biography_backfill_runs(status,mode,scope,total_items,processed_items,failed_items,finished_at) VALUES('completed','missing','all',1,1,1,'2026-12-01T00:04:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	bioRunID, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_biography_backfill_items(run_id,artist_id,artist_name,status,outcome,error) VALUES(?,?,?,'completed','failed','openai timeout 30s')`, bioRunID, perfID, "YOASOBI"); err != nil {
		t.Fatal(err)
	}
	rBio := diagDoJSON(t, handler, http.MethodGet, "/admin/matches/biographies/runs/"+strconv.FormatInt(bioRunID, 10)+"/items.json", cookie, "", nil)
	if rBio.Code != http.StatusOK {
		t.Fatalf("bio run items = %d", rBio.Code)
	}
	var bioResp diagResponse
	_ = json.Unmarshal(rBio.Body.Bytes(), &bioResp)
	if !bioResp.DetailAvailable || len(bioResp.Items) != 1 || bioResp.Items[0].Status != "resolved" {
		t.Fatalf("unexpected bio run items: %+v", bioResp)
	}

	// D. AI Review Run: real entity title & URL (not placeholder), resolved when no pending candidate, legacy detailAvailable=false.
	aiRun, err := store.CreateAIReviewRun(ctx, "artists_all", false, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAIReviewRunFailedItem(ctx, aiRun.ID, storage.AITargetArtistMatch, creditID, "AI provider 401 unauthorized Bearer AI_SECRET_XYZ"); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishAIReviewRun(ctx, aiRun.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	rAI := diagDoJSON(t, handler, http.MethodGet, "/admin/ai-review/runs/"+strconv.FormatInt(aiRun.ID, 10)+"/items.json", cookie, "", nil)
	if rAI.Code != http.StatusOK || strings.Contains(rAI.Body.String(), "AI_SECRET_XYZ") {
		t.Fatalf("ai run items = %d body=%s", rAI.Code, rAI.Body.String())
	}
	var aiResp diagResponse
	_ = json.Unmarshal(rAI.Body.Bytes(), &aiResp)
	if !aiResp.DetailAvailable || len(aiResp.Items) != 1 || aiResp.Items[0].Title != "Ayase" || aiResp.Items[0].URL != "/admin/credits/"+strconv.FormatInt(creditID, 10) || aiResp.Items[0].RepairURL != "/admin/settings/ai" {
		t.Fatalf("unexpected ai run items: %+v", aiResp)
	}

	// E. Bangumi Enrichment Run: album (resolved), track (links to parent album), work (links to /admin/works/{id}).
	res, err = db.ExecContext(ctx, `INSERT INTO enrichment_runs(status,scope,force,total,processed,failed,error_message,durable_version,started_at,finished_at) VALUES('failed','all',0,3,3,3,'连续五次来源失败：https://api.bgm.tv/?access_token=BGM_TOK_99',1,'2026-12-01T00:00:00Z','2026-12-01T00:01:30Z')`)
	if err != nil {
		t.Fatal(err)
	}
	enrRunID, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO enrichment_run_items(run_id,stage,object_id,status,outcome,error,parameters_json) VALUES
		(?,'albums',?,'completed','failed','bangumi 429 rate limit','{}'),
		(?,'tracks',?,'completed','failed','bangumi timeout 15s','{}'),
		(?,'works',?,'completed','failed','bangumi 404 not found','{}')`, enrRunID, albumID, enrRunID, trackID, enrRunID, work.ID); err != nil {
		t.Fatal(err)
	}
	rEnr := diagDoJSON(t, handler, http.MethodGet, "/admin/enrichment/runs/"+strconv.FormatInt(enrRunID, 10)+"/items.json", cookie, "", nil)
	if rEnr.Code != http.StatusOK || strings.Contains(rEnr.Body.String(), "BGM_TOK_99") {
		t.Fatalf("enrichment run items = %d body=%s", rEnr.Code, rEnr.Body.String())
	}
	var enrResp diagResponse
	_ = json.Unmarshal(rEnr.Body.Bytes(), &enrResp)
	if !enrResp.DetailAvailable || enrResp.Total != 3 || len(enrResp.Items) != 3 {
		t.Fatalf("unexpected enrichment run items: %+v", enrResp)
	}
	if enrResp.Items[0].URL != "/admin/albums/"+strconv.FormatInt(albumID, 10) || enrResp.Items[0].Status != "resolved" {
		t.Errorf("enrichment album item = %+v", enrResp.Items[0])
	}
	if enrResp.Items[1].URL != "/admin/albums/"+strconv.FormatInt(albumID, 10) {
		t.Errorf("enrichment track item should link to album, got %+v", enrResp.Items[1])
	}
	if enrResp.Items[2].URL != "/admin/works/"+strconv.FormatInt(work.ID, 10) || enrResp.Items[2].Status != "failed" {
		t.Errorf("enrichment work item = %+v", enrResp.Items[2])
	}

	// Verify run history JSON endpoints include duration & detailAvailable & sanitized errorMessage.
	enrListRec := diagDoJSON(t, handler, http.MethodGet, "/admin/enrichment/runs", cookie, "", nil)
	if enrListRec.Code != http.StatusOK || strings.Contains(enrListRec.Body.String(), "BGM_TOK_99") {
		t.Fatalf("GET /admin/enrichment/runs = %d body=%s", enrListRec.Code, enrListRec.Body.String())
	}
	var enrList struct {
		Runs []enrichmentRunView `json:"runs"`
	}
	if err := json.Unmarshal(enrListRec.Body.Bytes(), &enrList); err != nil || len(enrList.Runs) == 0 {
		t.Fatalf("unmarshal enrichment runs: %v %+v", err, enrList)
	}
	if enrList.Runs[0].Duration != "1分30秒" || !enrList.Runs[0].DetailAvailable || enrList.Runs[0].RecordedFailedCount != 3 {
		t.Fatalf("enrichment run history view missing duration/detailAvailable: %+v", enrList.Runs[0])
	}

	// Verify SSR pages render cleanly with enriched history view-models.
	for _, page := range []string{"/admin/matches", "/admin/work-review", "/admin/enrichment"} {
		body := getAdmin(t, handler, cookie, page)
		if body == "" {
			t.Fatalf("empty SSR render for %s", page)
		}
	}
}

func TestWorkPosterFailuresAndRetryEndpoints(t *testing.T) {
	_, store, handler, _, cookie, csrf, posterDir := batch8PosterApp(t)
	ctx := context.Background()

	// Auth & CSRF guards.
	if rec := diagDoJSON(t, handler, http.MethodGet, "/admin/enrichment/posters/status.json", nil, "", nil); rec.Code != http.StatusUnauthorized || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unauth poster status = %d cc=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := diagDoJSON(t, handler, http.MethodGet, "/admin/enrichment/posters/failures.json", nil, "", nil); rec.Code != http.StatusUnauthorized || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unauth poster failures = %d cc=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := diagDoJSON(t, handler, http.MethodPost, "/admin/enrichment/posters/1/retry", nil, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth poster retry = %d, want 401", rec.Code)
	}
	if rec := diagDoJSON(t, handler, http.MethodPost, "/admin/enrichment/posters/1/retry", cookie, "bad", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF poster retry = %d, want 403", rec.Code)
	}
	if rec := diagDoJSON(t, handler, http.MethodPost, "/admin/enrichment/posters/abc/retry", cookie, csrf, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid workId poster retry = %d, want 400", rec.Code)
	}
	if rec := diagDoJSON(t, handler, http.MethodPost, "/admin/enrichment/posters/999999/retry", cookie, csrf, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing workId poster retry = %d, want 404", rec.Code)
	}

	// Seed 2 works with poster failures (one will later be cached on disk, one stays unreachable via 127.0.0.1 SSRF block).
	w1, err := store.CreateWork(ctx, storage.WorkInput{Title: "Bocchi", Type: "anime", PosterURL: "http://127.0.0.1/bocchi-fail.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	w2, err := store.CreateWork(ctx, storage.WorkInput{Title: "Frieren", Type: "anime", PosterURL: "http://127.0.0.1/frieren-fail.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertWorkPosterFailure(ctx, w1.ID, w1.Title, "HTTP 403 forbidden https://cdn.example/?token=POSTER_SECRET_88"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertWorkPosterFailure(ctx, w2.ID, w2.Title, "context deadline exceeded 10s"); err != nil {
		t.Fatal(err)
	}

	// GET failures.json redacts secrets, omits posterUrl, links to /admin/works/{id}, and supports pagination.
	rec := diagDoJSON(t, handler, http.MethodGet, "/admin/enrichment/posters/failures.json?limit=1&offset=0", cookie, "", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET poster failures = %d cc=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	rawBody := rec.Body.String()
	if strings.Contains(rawBody, "POSTER_SECRET_88") || strings.Contains(rawBody, "posterUrl") || strings.Contains(rawBody, "bocchi-fail.jpg") {
		t.Fatalf("poster failures leaked secret or poster_url: %s", rawBody)
	}
	var page diagResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || len(page.Items) != 1 || !strings.HasPrefix(page.Items[0].URL, "/admin/works/") || !strings.HasSuffix(page.Items[0].RetryURL, "/retry") {
		t.Fatalf("unexpected poster failures page: %+v", page)
	}
	stRec := diagDoJSON(t, handler, http.MethodGet, "/admin/enrichment/posters/status.json", cookie, "", nil)
	if stRec.Code != http.StatusOK || stRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET poster status = %d", stRec.Code)
	}
	var posterStatus struct {
		FailureCount int `json:"failureCount"`
	}
	if err := json.Unmarshal(stRec.Body.Bytes(), &posterStatus); err != nil || posterStatus.FailureCount != 2 {
		t.Fatalf("poster status = %+v err=%v", posterStatus, err)
	}

	// Retry unreachable poster returns 502 with ok=false.
	failRetry := diagDoJSON(t, handler, http.MethodPost, "/admin/enrichment/posters/"+strconv.FormatInt(w1.ID, 10)+"/retry", cookie, csrf, nil)
	if failRetry.Code != http.StatusBadGateway {
		t.Fatalf("unreachable poster retry status = %d, want 502: %s", failRetry.Code, failRetry.Body.String())
	}

	// Seed a cached work + stale failure row and retry -> succeeds 200 and deletes failure row.
	wCached := seedCachedWorkPoster(t, store, posterDir, "cached-retry-work")
	if err := store.UpsertWorkPosterFailure(ctx, wCached.ID, wCached.Title, "transient error"); err != nil {
		t.Fatal(err)
	}
	okRetry := diagDoJSON(t, handler, http.MethodPost, "/admin/enrichment/posters/"+strconv.FormatInt(wCached.ID, 10)+"/retry", cookie, csrf, nil)
	if okRetry.Code != http.StatusOK {
		t.Fatalf("cached poster retry status = %d: %s", okRetry.Code, okRetry.Body.String())
	}
	var retryResp struct {
		OK     bool  `json:"ok"`
		WorkID int64 `json:"workId"`
	}
	if err := json.Unmarshal(okRetry.Body.Bytes(), &retryResp); err != nil || !retryResp.OK || retryResp.WorkID != wCached.ID {
		t.Fatalf("unexpected poster retry ok resp: %+v err=%v", retryResp, err)
	}
}

func TestScanErrorsReleaseGroupPaginationAndStatusParity(t *testing.T) {
	_, store, handler, _, cookie, _ := diagTestApp(t)
	ctx := context.Background()
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)

	// 1. Auth checks: 401 + no-store for scan diagnostic endpoints & /admin/status.
	for _, path := range []string{"/admin/scan/jobs/1/errors.json", "/admin/scan/rg/errors.json", "/admin/scan/jobs.json", "/admin/status"} {
		rec := diagDoJSON(t, handler, http.MethodGet, path, nil, "", nil)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unauth %s = %d cc=%q", path, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
	if rec := diagDoJSON(t, handler, http.MethodGet, "/admin/scan/jobs/not-a-num/errors.json", cookie, "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad scan job id = %d, want 400", rec.Code)
	}
	if rec := diagDoJSON(t, handler, http.MethodGet, "/admin/scan/jobs/999999/errors.json", cookie, "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing scan job id = %d, want 404", rec.Code)
	}

	// 2a. Before any finished regular scan exists, a running scan keeps /admin/status diagnostic fields at healthy zero-state.
	regJob1, err := store.CreateScanJob(ctx, libID, "incremental")
	if err != nil {
		t.Fatal(err)
	}
	_ = store.StartScanJob(ctx, regJob1, 10)
	_ = store.UpdateScanJobProgress(ctx, regJob1, 8, 0, 0, 2, "")
	if _, err := db.ExecContext(ctx, `INSERT INTO scan_errors(scan_job_id,relative_path,error_code,message) VALUES
		(?,'AlbumA/01.flac','metadata_failed','id3v2 corrupt frame'),
		(?,'AlbumA/02.flac','import_failed','sqlite busy https://host/?token=SCAN_SECRET_77')`, regJob1, regJob1); err != nil {
		t.Fatal(err)
	}
	type adminStatusPayload struct {
		Scan                    storage.ScanJob `json:"scan"`
		LatestJobID             int64           `json:"latestJobId"`
		LatestJobStatus         string          `json:"latestJobStatus"`
		DiagJobID               int64           `json:"diagJobId"`
		LatestFinishedJobID     int64           `json:"latestFinishedJobId"`
		LatestFinishedJobStatus string          `json:"latestFinishedJobStatus"`
		LatestJobErrorMessage   string          `json:"latestJobErrorMessage"`
		FailedFiles             int64           `json:"failedFiles"`
		RecordedErrorCount      int64           `json:"recordedErrorCount"`
		DetailAvailable         bool            `json:"detailAvailable"`
		IsMountProtected        bool            `json:"isMountProtected"`
		DiagKey                 string          `json:"diagKey"`
	}
	var stPayload adminStatusPayload
	initRunningRec := diagDoJSON(t, handler, http.MethodGet, "/admin/status", cookie, "", nil)
	if initRunningRec.Code != http.StatusOK {
		t.Fatalf("GET /admin/status while first scan running = %d", initRunningRec.Code)
	}
	if err := json.Unmarshal(initRunningRec.Body.Bytes(), &stPayload); err != nil {
		t.Fatal(err)
	}
	if stPayload.LatestJobID != regJob1 || stPayload.LatestJobStatus != "running" || stPayload.Scan.ID != regJob1 ||
		stPayload.DiagJobID != 0 || stPayload.LatestFinishedJobID != 0 || stPayload.LatestFinishedJobStatus != "" ||
		stPayload.FailedFiles != 0 || stPayload.RecordedErrorCount != 0 || stPayload.DiagKey != "" || stPayload.IsMountProtected {
		t.Fatalf("running scan before first finished scan must keep diagnostic fields zero-state: %+v", stPayload)
	}

	// 2b. Finish Regular scan #1 with 2 failed files (including legacy raw token in scan_errors).
	_ = store.FinishScanJob(ctx, regJob1, "completed", 0, "")

	// 3. Seed RG rebuild scan #2 (linked in release_group_rebuild) with 135 failed files!
	rgJob, err := store.CreateScanJob(ctx, libID, "full")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BeginReleaseGroupRebuild(ctx, rgJob); err != nil {
		t.Fatal(err)
	}
	_ = store.StartScanJob(ctx, rgJob, 200)
	_ = store.UpdateScanJobProgress(ctx, rgJob, 65, 0, 0, 135, "")
	for i := 1; i <= 135; i++ {
		path := "RG/Disc" + strconv.Itoa(i) + "/track.flac"
		if err := store.AddScanError(ctx, rgJob, path, "metadata_failed", "permission denied"); err != nil {
			t.Fatal(err)
		}
	}
	_ = store.FinishScanJob(ctx, rgJob, "completed", 0, "")
	if err := store.CompleteReleaseGroupRebuild(ctx); err != nil {
		t.Fatal(err)
	}

	// 4. Verify regular scan #1 errors endpoint (Chinese labels + secret redacted).
	rec1 := diagDoJSON(t, handler, http.MethodGet, "/admin/scan/jobs/"+strconv.FormatInt(regJob1, 10)+"/errors.json", cookie, "", nil)
	if rec1.Code != http.StatusOK || strings.Contains(rec1.Body.String(), "SCAN_SECRET_77") {
		t.Fatalf("scan job 1 errors = %d body=%s", rec1.Code, rec1.Body.String())
	}
	var scanPage1 diagResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &scanPage1); err != nil {
		t.Fatal(err)
	}
	if scanPage1.Total != 2 || len(scanPage1.Items) != 2 || scanPage1.Items[0].Title != "AlbumA/01.flac" || scanPage1.Items[0].OutcomeLabel != storage.ScanErrorCodeLabel("metadata_failed") || scanPage1.Items[1].OutcomeLabel != storage.ScanErrorCodeLabel("import_failed") {
		t.Fatalf("unexpected scan job 1 errors: %+v", scanPage1)
	}

	// 5. Verify RG rebuild >100 pagination via BOTH /admin/scan/rg/errors.json and /admin/scan/jobs/{rgJob}/errors.json!
	rgTail := diagDoJSON(t, handler, http.MethodGet, "/admin/scan/rg/errors.json?limit=50&offset=100", cookie, "", nil)
	if rgTail.Code != http.StatusOK {
		t.Fatalf("GET rg errors tail = %d", rgTail.Code)
	}
	var rgPage diagResponse
	if err := json.Unmarshal(rgTail.Body.Bytes(), &rgPage); err != nil {
		t.Fatal(err)
	}
	if rgPage.Total != 135 || rgPage.RecordedTotal != 135 || rgPage.RunFailedCount != 135 || len(rgPage.Items) != 35 || rgPage.Items[34].Title != "RG/Disc135/track.flac" {
		t.Fatalf("RG pagination tail wrong: total=%d len=%d last=%v", rgPage.Total, len(rgPage.Items), rgPage.Items)
	}

	// 6. Verify /admin/scan/jobs.json tags RG rebuild vs regular scan and binds concrete scan:<id> keys.
	jobsRec := diagDoJSON(t, handler, http.MethodGet, "/admin/scan/jobs.json?limit=10&offset=0", cookie, "", nil)
	if jobsRec.Code != http.StatusOK {
		t.Fatalf("GET scan/jobs.json = %d", jobsRec.Code)
	}
	var jobsPayload struct {
		Total int                  `json:"total"`
		Items []scanJobHistoryItem `json:"items"`
	}
	if err := json.Unmarshal(jobsRec.Body.Bytes(), &jobsPayload); err != nil {
		t.Fatal(err)
	}
	if jobsPayload.Total != 2 || len(jobsPayload.Items) != 2 || !jobsPayload.Items[0].IsReleaseGroupRebuild || jobsPayload.Items[0].DiagKey != "scan:"+strconv.FormatInt(rgJob, 10) || jobsPayload.Items[1].IsReleaseGroupRebuild || jobsPayload.Items[1].DiagKey != "scan:"+strconv.FormatInt(regJob1, 10) {
		t.Fatalf("unexpected scan jobs history: %+v", jobsPayload)
	}

	// 7. /admin/status & dashboard SSR parity: MUST report regular scan #1 (2 failed), NEVER RG rebuild #2 (135 failed)!
	statusRec := diagDoJSON(t, handler, http.MethodGet, "/admin/status", cookie, "", nil)
	if statusRec.Code != http.StatusOK || statusRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /admin/status = %d", statusRec.Code)
	}
	stPayload = adminStatusPayload{}
	if err := json.Unmarshal(statusRec.Body.Bytes(), &stPayload); err != nil {
		t.Fatal(err)
	}
	if stPayload.LatestJobID != regJob1 || stPayload.Scan.ID != regJob1 || stPayload.DiagJobID != regJob1 || stPayload.LatestFinishedJobID != regJob1 || stPayload.FailedFiles != 2 || stPayload.RecordedErrorCount != 2 || !stPayload.DetailAvailable || stPayload.DiagKey != "scan:"+strconv.FormatInt(regJob1, 10) {
		t.Fatalf("/admin/status failed RG dedup: %+v", stPayload)
	}
	dashBody := getAdmin(t, handler, cookie, "/admin")
	if !strings.Contains(dashBody, "失败 2") || strings.Contains(dashBody, "失败 135") {
		t.Fatalf("dashboard SSR must show regular scan failed=2, not RG 135")
	}

	// 7b. Starting a new running regular scan #3 keeps scan/latestJobStatus="running" while diagnostic fields
	// in BOTH /admin/status and dashboard SSR stay anchored to LatestFinishedRegularScanJob (#1)!
	regJob3, _ := store.CreateScanJob(ctx, libID, "incremental")
	_ = store.StartScanJob(ctx, regJob3, 10)
	_ = store.UpdateScanJobProgress(ctx, regJob3, 3, 0, 0, 0, "AlbumB/03.flac")
	statusRunningRec := diagDoJSON(t, handler, http.MethodGet, "/admin/status", cookie, "", nil)
	stPayload = adminStatusPayload{}
	if err := json.Unmarshal(statusRunningRec.Body.Bytes(), &stPayload); err != nil {
		t.Fatal(err)
	}
	if stPayload.Scan.ID != regJob3 || stPayload.LatestJobID != regJob3 || stPayload.LatestJobStatus != "running" ||
		stPayload.DiagJobID != regJob1 || stPayload.LatestFinishedJobID != regJob1 || stPayload.LatestFinishedJobStatus != "completed" ||
		stPayload.FailedFiles != 2 || stPayload.RecordedErrorCount != 2 || !stPayload.DetailAvailable || stPayload.DiagKey != "scan:"+strconv.FormatInt(regJob1, 10) {
		t.Fatalf("/admin/status must anchor diagnostic fields to latest finished scan while new scan is running: %+v", stPayload)
	}
	dashRunningBody := getAdmin(t, handler, cookie, "/admin")
	if !strings.Contains(dashRunningBody, `data-scan-status="running"`) ||
		!strings.Contains(dashRunningBody, `data-scan-diag-key="scan:`+strconv.FormatInt(regJob1, 10)+`"`) {
		t.Fatalf("dashboard SSR must preserve ScanDiagKey from latest finished scan while new scan is running")
	}

	// 8. Finishing healthy regular scan #3 clears current failure state in BOTH /admin/status & dashboard SSR.
	_ = store.UpdateScanJobProgress(ctx, regJob3, 10, 0, 0, 0, "")
	_ = store.FinishScanJob(ctx, regJob3, "completed", 0, "")
	statusRec3 := diagDoJSON(t, handler, http.MethodGet, "/admin/status", cookie, "", nil)
	stPayload = adminStatusPayload{}
	_ = json.Unmarshal(statusRec3.Body.Bytes(), &stPayload)
	if stPayload.LatestJobID != regJob3 || stPayload.DiagJobID != regJob3 || stPayload.FailedFiles != 0 || stPayload.DiagKey != "" {
		t.Fatalf("healthy regular scan should clear status failure: %+v", stPayload)
	}

	// 9. S1 mount protection abort sets isMountProtected=true and diagKey, and persists while a retry scan is running.
	regJob4, _ := store.CreateScanJob(ctx, libID, "incremental")
	_ = store.FinishScanJob(ctx, regJob4, "failed", 0, "scan discovered 0 files but the library has 42 available files; refusing to mark the library missing (is /music mounted?)")
	statusRec4 := diagDoJSON(t, handler, http.MethodGet, "/admin/status", cookie, "", nil)
	stPayload = adminStatusPayload{}
	_ = json.Unmarshal(statusRec4.Body.Bytes(), &stPayload)
	if stPayload.LatestJobID != regJob4 || stPayload.DiagJobID != regJob4 || stPayload.LatestJobStatus != "failed" || !stPayload.IsMountProtected || stPayload.DiagKey != "scan:"+strconv.FormatInt(regJob4, 10) {
		t.Fatalf("mount protected scan status mismatch: %+v", stPayload)
	}
	regJob5, _ := store.CreateScanJob(ctx, libID, "incremental")
	_ = store.StartScanJob(ctx, regJob5, 5)
	statusRec5 := diagDoJSON(t, handler, http.MethodGet, "/admin/status", cookie, "", nil)
	stPayload = adminStatusPayload{}
	_ = json.Unmarshal(statusRec5.Body.Bytes(), &stPayload)
	if stPayload.LatestJobID != regJob5 || stPayload.LatestJobStatus != "running" ||
		stPayload.DiagJobID != regJob4 || stPayload.LatestFinishedJobID != regJob4 || stPayload.LatestFinishedJobStatus != "failed" ||
		!stPayload.IsMountProtected || stPayload.DiagKey != "scan:"+strconv.FormatInt(regJob4, 10) {
		t.Fatalf("mount protected diagnostic fields must remain anchored to finished job while retry scan runs: %+v", stPayload)
	}
	dashMountRunning := getAdmin(t, handler, cookie, "/admin")
	if !strings.Contains(dashMountRunning, `data-scan-diag-key="scan:`+strconv.FormatInt(regJob4, 10)+`"`) ||
		!strings.Contains(dashMountRunning, "检查存储挂载后重试") {
		t.Fatalf("dashboard SSR must keep ScanDiagKey & ScanIsMountProtected from latest finished failed scan during running retry")
	}
}

func TestReviewHubTrackedTerminalLookupAndRing3Diagnostics(t *testing.T) {
	app, store, handler, _, cookie, _ := diagTestApp(t)
	ctx := context.Background()
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)

	// Seed clean artists + work (zero Ring 1 pending review candidates!).
	a1, a2 := seedDiagArtistWithRole(t, store, libID, "hub/01.flac", "Aimer", "Kajiura Yuki")
	a3, _ := seedDiagArtistWithRole(t, store, libID, "hub/02.flac", "AlreadyBio", "")
	if _, err := db.ExecContext(ctx, `UPDATE artists SET user_biography='Has Bio' WHERE id=?`, a3); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{a1, a2} {
		if _, err := db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id,source,external_id,display_name,raw_json,fetched_at) VALUES(?,'musicbrainz',?,'Artist','{}','2026-12-01T00:00:00Z')`, id, "mbid-hub-"+strconv.FormatInt(id, 10)); err != nil {
			t.Fatal(err)
		}
	}
	w1, err := store.CreateWork(ctx, storage.WorkInput{Title: "PosterFailWork", Type: "anime", PosterURL: "http://127.0.0.1/p.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertWorkPosterFailure(ctx, w1.ID, w1.Title, "HTTP 403"); err != nil {
		t.Fatal(err)
	}

	// Seed auto-queue failures (including 1 stale bio failure on a3 which must be pruned!).
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_biography_auto_queue(artist_id,status,attempts,last_error) VALUES(?,'failed',3,'timeout'),(?,'failed',3,'stale')`, a1, a3); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_image_auto_queue(artist_id,status,attempts,last_error) VALUES(?,'failed',3,'timeout')`, a2); err != nil {
		t.Fatal(err)
	}

	// Seed healthy regular scan #1 and failed RG rebuild #2 (dedup test!).
	regJob, _ := store.CreateScanJob(ctx, libID, "incremental")
	_ = store.FinishScanJob(ctx, regJob, "completed", 0, "")
	rgJob, _ := store.CreateScanJob(ctx, libID, "full")
	_ = store.BeginReleaseGroupRebuild(ctx, rgJob)
	_ = store.UpdateScanJobProgress(ctx, rgJob, 5, 0, 0, 2, "")
	_ = store.AddScanError(ctx, rgJob, "rg/a.flac", "metadata_failed", "bad tag")
	_ = store.AddScanError(ctx, rgJob, "rg/b.flac", "metadata_failed", "bad tag")
	_ = store.FinishScanJob(ctx, rgJob, "completed", 0, "")
	_ = store.CompleteReleaseGroupRebuild(ctx)

	// Seed terminal failed runs across all 5 core batch pipelines (plus an active enrichment run to verify skipping!).
	res, err := db.ExecContext(ctx, `INSERT INTO artist_match_runs(status,total_artists,processed_artists,failed_artists,error_message,durable_version) VALUES('failed',2,2,1,'api_key=HUB_SEC_1',1)`)
	if err != nil {
		t.Fatal(err)
	}
	artistRunID, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_match_run_items(run_id,object_id,status,outcome,error,input_json) VALUES(?,?,'completed','failed','boom','{}')`, artistRunID, a1); err != nil {
		t.Fatal(err)
	}

	res, err = db.ExecContext(ctx, `INSERT INTO artist_image_backfill_runs(status,mode,total_items,processed_items,failed_items) VALUES('completed','all',1,1,1)`)
	if err != nil {
		t.Fatal(err)
	}
	imgRunID, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_image_backfill_items(run_id,artist_id,artist_name,status,outcome,error) VALUES(?,?,?,'completed','failed','timeout')`, imgRunID, a1, "Aimer"); err != nil {
		t.Fatal(err)
	}

	res, err = db.ExecContext(ctx, `INSERT INTO artist_biography_backfill_runs(status,mode,scope,total_items,processed_items,failed_items) VALUES('completed','missing','all',1,1,1)`)
	if err != nil {
		t.Fatal(err)
	}
	bioRunID, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_biography_backfill_items(run_id,artist_id,artist_name,status,outcome,error) VALUES(?,?,?,'completed','failed','timeout')`, bioRunID, a2, "Kajiura Yuki"); err != nil {
		t.Fatal(err)
	}

	worksAI, err := store.CreateAIReviewRun(ctx, "works_all", false, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAIReviewRunFailedItem(ctx, worksAI.ID, storage.AITargetWorkMatch, w1.ID, "ai timeout"); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishAIReviewRun(ctx, worksAI.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}

	artistsAI, err := store.CreateAIReviewRun(ctx, "artists_all", false, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertAIReviewRunFailedItem(ctx, artistsAI.ID, storage.AITargetArtistMatch, a1, "ai 401"); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishAIReviewRun(ctx, artistsAI.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}

	res, err = db.ExecContext(ctx, `INSERT INTO enrichment_runs(status,scope,force,total,processed,failed,error_message,durable_version) VALUES('failed','all',0,1,1,1,'连续五次失败 token=HUB_SEC_2',1)`)
	if err != nil {
		t.Fatal(err)
	}
	enrFinishedID, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO enrichment_run_items(run_id,stage,object_id,status,outcome,error,parameters_json) VALUES(?,'works',?,'completed','failed','bangumi 503','{}')`, enrFinishedID, w1.ID); err != nil {
		t.Fatal(err)
	}

	res, err = db.ExecContext(ctx, `INSERT INTO enrichment_runs(status,scope,force,total,processed,failed,durable_version) VALUES('running','all',0,10,2,0,1)`)
	if err != nil {
		t.Fatal(err)
	}
	enrActiveID, _ := res.LastInsertId()

	// 1. NO 5-minute fallback: without tracked=, recentFinished MUST be empty even though runs just finished!
	noTrackedRec := diagDoJSON(t, handler, http.MethodGet, "/admin/review/tasks/active.json", cookie, "", nil)
	if noTrackedRec.Code != http.StatusOK || noTrackedRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("active.json without tracked = %d", noTrackedRec.Code)
	}
	var snap reviewHubActiveTasks
	if err := json.Unmarshal(noTrackedRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.RecentFinished) != 0 {
		t.Fatalf("without tracked=, recentFinished must be empty (no 5-min fallback): %+v", snap.RecentFinished)
	}

	// 2. Exact tracked= lookup: dedup, ignore malformed/unknown AND non-persistent kinds (artistAlias/avatarSearch), skip still-active, redact secrets!
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_alias_jobs(artist_id,owner_id,mbid,origin,status,detail) VALUES(?,?, 'mbid-alias-1', 'manual', 'failed', 'timeout')`, a1, a1); err != nil {
		t.Fatal(err)
	}
	nonPersistentRec := diagDoJSON(t, handler, http.MethodGet, "/admin/review/tasks/active.json?tracked="+url.QueryEscape("artistAlias:1,avatarSearch:1"), cookie, "", nil)
	if nonPersistentRec.Code != http.StatusOK {
		t.Fatalf("active.json with non-persistent tracked = %d", nonPersistentRec.Code)
	}
	if err := json.Unmarshal(nonPersistentRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.RecentFinished) != 0 {
		t.Fatalf("artistAlias:1 and avatarSearch:1 must NEVER fabricate recentFinished entries, got: %+v", snap.RecentFinished)
	}

	trackedParam := strings.Join([]string{
		"artist:" + strconv.FormatInt(artistRunID, 10),
		"artistMatch:" + strconv.FormatInt(artistRunID, 10), // duplicate alias
		"artistImage:" + strconv.FormatInt(imgRunID, 10),
		"artistBio:" + strconv.FormatInt(bioRunID, 10),
		"aiReview:" + strconv.FormatInt(worksAI.ID, 10),
		"aiReviewArtists:" + strconv.FormatInt(artistsAI.ID, 10),
		"enrichment:" + strconv.FormatInt(enrFinishedID, 10),
		"enrichment:" + strconv.FormatInt(enrActiveID, 10), // still active -> must stay out of recentFinished
		"artistAlias:1",
		"avatarSearch:1",
		"unknownKind:1",
		"artist:-5",
		"artist:abc",
		"malformed",
	}, ",")
	trackedRec := diagDoJSON(t, handler, http.MethodGet, "/admin/review/tasks/active.json?tracked="+url.QueryEscape(trackedParam), cookie, "", nil)
	if trackedRec.Code != http.StatusOK {
		t.Fatalf("active.json with tracked = %d: %s", trackedRec.Code, trackedRec.Body.String())
	}
	if strings.Contains(trackedRec.Body.String(), "HUB_SEC_1") || strings.Contains(trackedRec.Body.String(), "HUB_SEC_2") {
		t.Fatalf("tracked recentFinished leaked secrets: %s", trackedRec.Body.String())
	}
	if err := json.Unmarshal(trackedRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.RecentFinished) != 6 {
		t.Fatalf("expected 6 exact recentFinished entries, got %d: %+v", len(snap.RecentFinished), snap.RecentFinished)
	}
	diagKeys := map[string]reviewHubFinishedTask{}
	for _, rf := range snap.RecentFinished {
		diagKeys[rf.DiagKey] = rf
	}
	for _, wantKey := range []string{
		"run:artist:" + strconv.FormatInt(artistRunID, 10),
		"run:image:" + strconv.FormatInt(imgRunID, 10),
		"run:bio:" + strconv.FormatInt(bioRunID, 10),
		"run:ai:" + strconv.FormatInt(worksAI.ID, 10),
		"run:ai:" + strconv.FormatInt(artistsAI.ID, 10),
		"run:enrichment:" + strconv.FormatInt(enrFinishedID, 10),
	} {
		rf, ok := diagKeys[wantKey]
		if !ok || !rf.DetailAvailable || rf.ManageURL == "" {
			t.Errorf("missing or incomplete recentFinished %q: %+v", wantKey, rf)
		}
	}

	// 3. Max 20 cap on tracked= entries.
	var manyTokens []string
	for i := 0; i < 25; i++ {
		r, err := db.ExecContext(ctx, `INSERT INTO artist_match_runs(status,total_artists,processed_artists,failed_artists,durable_version) VALUES('completed',1,1,0,1)`)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := r.LastInsertId()
		manyTokens = append(manyTokens, "artist:"+strconv.FormatInt(id, 10))
	}
	capRec := diagDoJSON(t, handler, http.MethodGet, "/admin/review/tasks/active.json?tracked="+url.QueryEscape(strings.Join(manyTokens, ",")), cookie, "", nil)
	if err := json.Unmarshal(capRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.RecentFinished) != 20 {
		t.Fatalf("tracked cap must bound recentFinished to 20, got %d", len(snap.RecentFinished))
	}

	// 4. Ring 3 lightweight aggregation: verify concrete scan:<rgJob> DiagKey, RG dedup, read-only poster count, stale auto-queue pruning, and sidebar badge isolation!
	// Delete the 25 clean artist_match_runs so artistRunID is again the latest finished run for Ring 3 verification.
	if _, err := db.ExecContext(ctx, `DELETE FROM artist_match_runs WHERE id > ?`, artistRunID); err != nil {
		t.Fatal(err)
	}
	// Replace enrichment manager with known cache root and pre-populate a cached poster file on disk for w1.
	// Ring 3 MUST use read-only a.store.CountWorkPosterFailures(ctx) and NEVER probe disk or DELETE work_poster_failures!
	posterCacheRoot := t.TempDir()
	app.enrichment = enrichment.New(ctx, store, slog.New(slog.NewTextHandler(io.Discard, nil)), filepath.Join(posterCacheRoot, "artist-images"))
	posterDir := filepath.Join(posterCacheRoot, "work-posters")
	if err := os.MkdirAll(posterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	posterFile := filepath.Join(posterDir, fmt.Sprintf("%x.jpg", sha256.Sum256([]byte(w1.PosterURL))))
	if err := os.WriteFile(posterFile, []byte{0xff, 0xd8, 0xff, 0xd9}, 0o644); err != nil {
		t.Fatal(err)
	}

	summary, err := store.ReviewHubSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ops := app.loadReviewHubOpsItems(ctx, summary)
	opByDiag := map[string]reviewHubOpsItem{}
	rgDiagKey := "scan:" + strconv.FormatInt(rgJob, 10)
	for _, op := range ops {
		if op.DiagKey != "" {
			opByDiag[op.DiagKey] = op
		}
		if strings.Contains(op.Title, "常规曲库扫描") {
			t.Errorf("Ring 3 must NOT emit regular scan alert when only RG rebuild failed: %+v", op)
		}
		if op.DiagKey == "rg" {
			t.Errorf("Ring 3 RG alert must bind concrete scan:<rgJob> when ScanJobID > 0, got %+v", op)
		}
	}
	for _, wantDiag := range []string{
		"auto:bio",
		"auto:image",
		rgDiagKey,
		"run:artist:" + strconv.FormatInt(artistRunID, 10),
		"run:image:" + strconv.FormatInt(imgRunID, 10),
		"run:bio:" + strconv.FormatInt(bioRunID, 10),
		"run:ai:" + strconv.FormatInt(worksAI.ID, 10),
		"run:ai:" + strconv.FormatInt(artistsAI.ID, 10),
		"run:enrichment:" + strconv.FormatInt(enrFinishedID, 10),
		"poster",
	} {
		op, ok := opByDiag[wantDiag]
		if !ok {
			t.Errorf("Ring 3 missing expected DiagKey %q (got keys: %v)", wantDiag, opByDiag)
			continue
		}
		if op.Severity != "warning" && op.Severity != "danger" {
			t.Errorf("Ring 3 item %q missing Severity: %+v", wantDiag, op)
		}
	}
	if op := opByDiag[rgDiagKey]; op.URL != "/admin?diag="+rgDiagKey || !strings.Contains(op.Title, "发行组身份重建") {
		t.Errorf("Ring 3 RG alert mismatch: %+v", op)
	}
	if op := opByDiag["auto:bio"]; !strings.Contains(op.Title, "1 位") {
		t.Errorf("Ring 3 auto:bio should count only 1 non-stale artist, got %q", op.Title)
	}
	// Confirm work_poster_failures row was NOT deleted by read-only Ring 3 load.
	if rawCount, err := store.CountWorkPosterFailures(ctx); err != nil || rawCount != 1 {
		t.Fatalf("Ring 3 must NOT prune/delete work_poster_failures during GET: count=%d err=%v", rawCount, err)
	}

	// Add a failed regular scan (S1 mount protection: failed_files=0, non-empty ErrorMessage) -> Ring 3 includes
	// scan:<id> with danger severity AND DetailAvailable=true so in-place [查看] opens .diag-rail!
	failRegJob, _ := store.CreateScanJob(ctx, libID, "incremental")
	_ = store.FinishScanJob(ctx, failRegJob, "failed", 0, "scan discovered 0 files; refusing to mark the library missing (is /music mounted?)")
	// Add a failed batch run with failed=0 and non-empty ErrorMessage (job-level abort) -> also DetailAvailable=true.
	resAbortEnr, err := db.ExecContext(ctx, `INSERT INTO enrichment_runs(status,scope,force,total,processed,failed,error_message,durable_version) VALUES('failed','all',0,5,0,0,'上游 503 熔断',1)`)
	if err != nil {
		t.Fatal(err)
	}
	abortEnrID, _ := resAbortEnr.LastInsertId()
	opsWithScan := app.loadReviewHubOpsItems(ctx, summary)
	foundScan := false
	foundAbortEnr := false
	for _, op := range opsWithScan {
		if op.DiagKey == "scan:"+strconv.FormatInt(failRegJob, 10) {
			foundScan = true
			if op.Severity != "danger" || !op.DetailAvailable {
				t.Errorf("failed regular scan with ErrorMessage must be danger & DetailAvailable=true: %+v", op)
			}
		}
		if op.DiagKey == "run:enrichment:"+strconv.FormatInt(abortEnrID, 10) {
			foundAbortEnr = true
			if op.Severity != "danger" || !op.DetailAvailable {
				t.Errorf("failed enrichment run with ErrorMessage must be danger & DetailAvailable=true: %+v", op)
			}
		}
	}
	if !foundScan {
		t.Fatalf("Ring 3 missing failed regular scan DiagKey scan:%d", failRegJob)
	}
	if !foundAbortEnr {
		t.Fatalf("Ring 3 missing job-level failed enrichment run DiagKey run:enrichment:%d", abortEnrID)
	}

	// Legacy pre-migration completed run with failed>0 and 0 item rows MUST stay DetailAvailable=false with empty DiagKey.
	if _, err := db.ExecContext(ctx, `INSERT INTO enrichment_runs(status,scope,force,total,processed,failed,durable_version) VALUES('completed','all',0,5,5,2,1)`); err != nil {
		t.Fatal(err)
	}
	opsWithLegacy := app.loadReviewHubOpsItems(ctx, summary)
	foundLegacy := false
	for _, op := range opsWithLegacy {
		if strings.Contains(op.Title, "元数据自动增强") && strings.Contains(op.Title, "有 2 项失败") {
			foundLegacy = true
			if op.DetailAvailable || op.DiagKey != "" {
				t.Errorf("legacy pre-migration run without item details must keep DetailAvailable=false & DiagKey=\"\": %+v", op)
			}
		}
	}
	if !foundLegacy {
		t.Fatalf("Ring 3 missing legacy enrichment failure summary op")
	}

	// Sidebar nav-badge isolation: despite 11+ Ring 3 failures, core pending review is 0 -> ZERO nav-badge rendered!
	hubHTML := getAdmin(t, handler, cookie, "/admin/review")
	for _, forbiddenBadge := range []string{
		`data-badge-key="core"`,
		`data-badge-key="work-review"`,
		`data-badge-key="matches"`,
		`data-badge-key="artist-aliases"`,
	} {
		if strings.Contains(hubHTML, forbiddenBadge) {
			t.Errorf("sidebar nav-badge %s must NOT mix Ring 3 failure counts when Ring 1 core=0", forbiddenBadge)
		}
	}
	// Re-verify /admin/review HTTP GET left work_poster_failures intact.
	if rawCount, err := store.CountWorkPosterFailures(ctx); err != nil || rawCount != 1 {
		t.Fatalf("GET /admin/review must NOT delete work_poster_failures: count=%d err=%v", rawCount, err)
	}
}
