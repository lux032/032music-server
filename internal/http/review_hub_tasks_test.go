package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/analysis"
	"github.com/lux032/032music-server/internal/artistaliases"
	"github.com/lux032/032music-server/internal/enrichment"
	"github.com/lux032/032music-server/internal/loudness"
	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
)

func TestReviewHubActiveTasksEndpointAuthAndAggregation(t *testing.T) {
	app, store, _ := setupTestApp(t)
	ctx := context.Background()
	app.enrichment = enrichment.New(ctx, store, slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir())
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)
	cookie := loginCookie(t, app)
	handler := app.Handler()

	if !quietAccessLogPath("/admin/review/tasks/active.json") {
		t.Fatalf("/admin/review/tasks/active.json must be in quietAccessLogPath")
	}

	// 1. Unauthenticated request is rejected with 401 and Cache-Control: no-store.
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/admin/review/tasks/active.json", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated active.json status = %d, want 401", unauthRec.Code)
	}
	if got := unauthRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("unauthenticated active.json Cache-Control = %q, want no-store", got)
	}

	// 2. Idle state returns empty arrays and zero counts.
	fetchActive := func() reviewHubActiveTasks {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/admin/review/tasks/active.json", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /admin/review/tasks/active.json = %d: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("active.json Cache-Control = %q, want no-store", got)
		}
		var payload reviewHubActiveTasks
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("unmarshal active.json: %v", err)
		}
		return payload
	}
	idle := fetchActive()
	if idle.RunningCount != 0 || idle.PausedCount != 0 || len(idle.Tasks) != 0 || len(idle.AutoQueues) != 0 {
		t.Fatalf("idle active.json = %+v, want all empty", idle)
	}

	// 3. Paused-only state reports runningCount=0 and pausedCount=1.
	artID, _ := seedReviewHubTrack(t, store, db, libID, "tasks/01.flac", "TaskArtist", "TaskAlb", "TaskSong")
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_match_runs(status,total_artists,processed_artists,matched_artists,current_artist,pause_reason,durable_version) VALUES('paused',50,25,20,'Aimer','manual',1)`); err != nil {
		t.Fatal(err)
	}
	pausedOnly := fetchActive()
	if pausedOnly.RunningCount != 0 || pausedOnly.PausedCount != 1 || len(pausedOnly.Tasks) != 1 || pausedOnly.Tasks[0].Key != "artistMatch" {
		t.Fatalf("paused-only active.json = %+v, want running:0 paused:1 artistMatch", pausedOnly)
	}

	// Disabled artist alias queue with queued jobs must NOT falsely report running.
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_alias_jobs(artist_id,owner_id,mbid,origin,status) VALUES(?,?, 'mbid-task', 'manual', 'queued')`, artID, artID); err != nil {
		t.Fatal(err)
	}
	stillPausedOnly := fetchActive()
	if stillPausedOnly.RunningCount != 0 || stillPausedOnly.PausedCount != 1 || len(stillPausedOnly.Tasks) != 1 {
		t.Fatalf("disabled artist_alias queued job must not show as running: %+v", stillPausedOnly)
	}
	if _, err := db.ExecContext(ctx, `UPDATE artist_alias_settings SET enabled=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}

	// 4. Multi-task active state across enrichment, artist match, image backfill, bio backfill,
	// artist alias queue, works AI review, artist AI review, and both auto queues.
	if _, err := db.ExecContext(ctx, `INSERT INTO enrichment_runs(status,scope,force,total,processed,succeeded,current,durable_version) VALUES('running','all',0,20,8,6,'孤独摇滚！',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_image_backfill_runs(status,mode,total_items,processed_items,kept_items,current_artist) VALUES('running','audit_all',100,40,35,'milet')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_biography_backfill_runs(status,scope,mode,total_items,processed_items,filled_items,current_artist,pause_reason) VALUES('paused','all','missing',30,10,8,'ReoNa','manual')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO ai_review_runs(scope,status,total,processed,auto_applied,current_label) VALUES('works_all','running',12,4,2,'Album X')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO ai_review_runs(scope,status,total,processed,recommended,current_label) VALUES('artists_all','paused',15,5,3,'Artist Y')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_image_auto_queue(artist_id,status) VALUES(?, 'pending')`, artID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_biography_auto_queue(artist_id,status) VALUES(?, 'pending')`, artID); err != nil {
		t.Fatal(err)
	}

	got := fetchActive()
	// Running: enrichment, artistImage, artistAlias, aiReviewWorks => 4
	// Paused: artistMatch, artistBio, aiReviewArtists => 3
	if got.RunningCount != 4 || got.PausedCount != 3 || len(got.Tasks) != 7 || got.ActiveAutoQueueCount != 2 {
		t.Fatalf("active.json counts = running:%d paused:%d tasks:%d activeAuto:%d, want 4/3/7/2; got=%+v", got.RunningCount, got.PausedCount, len(got.Tasks), got.ActiveAutoQueueCount, got)
	}
	if len(got.AutoQueues) != 2 {
		t.Fatalf("active.json autoQueues = %d, want 2: %+v", len(got.AutoQueues), got.AutoQueues)
	}
	keys := map[string]reviewHubTaskItem{}
	for _, item := range got.Tasks {
		keys[item.Key] = item
	}
	for _, wantKey := range []string{"enrichment", "artistMatch", "artistImage", "artistBio", "artistAlias", "aiReviewWorks", "aiReviewArtists"} {
		item, ok := keys[wantKey]
		if !ok {
			t.Fatalf("missing task key %q in %+v", wantKey, got.Tasks)
		}
		if item.WorkbenchURL == "" || item.CountsText == "" {
			t.Errorf("task %q missing workbenchUrl or countsText: %+v", wantKey, item)
		}
	}

	// 5. Biography auto-queue failure-only state shows when another task keeps the panel open
	// (with activeAutoQueueCount=0) and stays hidden when everything else is idle.
	if _, err := db.ExecContext(ctx, `DELETE FROM artist_image_auto_queue`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='failed', last_error='timeout'`); err != nil {
		t.Fatal(err)
	}
	withBioFail := fetchActive()
	if withBioFail.ActiveAutoQueueCount != 0 || len(withBioFail.AutoQueues) != 1 || withBioFail.AutoQueues[0].Failed != 1 {
		t.Fatalf("expected failure-only bio chip while tasks active: %+v", withBioFail)
	}
	for _, q := range []string{
		`DELETE FROM enrichment_runs`,
		`DELETE FROM artist_match_runs`,
		`DELETE FROM artist_image_backfill_runs`,
		`DELETE FROM artist_biography_backfill_runs`,
		`DELETE FROM artist_alias_jobs`,
		`DELETE FROM ai_review_runs`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	idleWithOldBioFail := fetchActive()
	if idleWithOldBioFail.HasAny() || len(idleWithOldBioFail.AutoQueues) != 0 {
		t.Fatalf("historical bio failure alone must not open idle panel: %+v", idleWithOldBioFail)
	}

	// 6. Non-persistent singleton queues (artistAlias / avatarSearch) must NEVER fabricate recentFinished entries.
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_alias_jobs(artist_id,owner_id,mbid,origin,status,detail) VALUES(?,?, 'mbid-task-2', 'manual', 'failed', 'upstream 503')`, artID, artID); err != nil {
		t.Fatal(err)
	}
	reqTracked := httptest.NewRequest(http.MethodGet, "/admin/review/tasks/active.json?tracked=artistAlias:1,avatarSearch:1", nil)
	reqTracked.AddCookie(cookie)
	recTracked := httptest.NewRecorder()
	handler.ServeHTTP(recTracked, reqTracked)
	if recTracked.Code != http.StatusOK {
		t.Fatalf("GET active.json?tracked=artistAlias:1,avatarSearch:1 = %d: %s", recTracked.Code, recTracked.Body.String())
	}
	var trackedPayload reviewHubActiveTasks
	if err := json.Unmarshal(recTracked.Body.Bytes(), &trackedPayload); err != nil {
		t.Fatalf("unmarshal tracked active.json: %v", err)
	}
	if len(trackedPayload.RecentFinished) != 0 {
		t.Fatalf("non-persistent tracked kinds must not fabricate recentFinished: %+v", trackedPayload.RecentFinished)
	}
}

func TestReviewHubReturnToForEnrichmentAndAliasControls(t *testing.T) {
	app, store, handler, manager, cookie, csrf := rateLimitTestApp(t)
	ctx := context.Background()
	aliasSvc, err := artistaliases.New(store, nil, artistaliases.Options{})
	if err != nil {
		t.Fatalf("artistaliases.New: %v", err)
	}
	app.SetArtistAliases(aliasSvc)

	// 1. Enrichment pause & resume honor returnTo=/admin/review and reject external returnTo.
	run, err := store.CreateDurableEnrichmentRun(ctx, "tracks", 0, false, []string{"tracks"})
	if err != nil {
		t.Fatal(err)
	}
	runPath := "/admin/enrichment/runs/" + strconv.FormatInt(run.ID, 10)
	rec := postAdminForm(t, handler, cookie, csrf, runPath+"/pause", url.Values{
		"returnTo": {"/admin/review"},
	})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/review?notice=") {
		t.Fatalf("enrichment pause returnTo=/admin/review -> %d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = postAdminForm(t, handler, cookie, csrf, runPath+"/resume", url.Values{
		"returnTo": {"/admin/review"},
	})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/review?notice=") {
		t.Fatalf("enrichment resume returnTo=/admin/review -> %d %q", rec.Code, rec.Header().Get("Location"))
	}
	manager.Wait()

	// Unsafe returnTo on enrichment pause falls back to /admin/enrichment.
	run2, err := store.CreateDurableEnrichmentRun(ctx, "tracks", 0, false, []string{"tracks"})
	if err != nil {
		t.Fatal(err)
	}
	run2Path := "/admin/enrichment/runs/" + strconv.FormatInt(run2.ID, 10)
	unsafePause := postAdminForm(t, handler, cookie, csrf, run2Path+"/pause", url.Values{
		"returnTo": {"https://evil.example/phish"},
	})
	if unsafePause.Code != http.StatusSeeOther || !strings.HasPrefix(unsafePause.Header().Get("Location"), "/admin/enrichment?notice=") {
		t.Fatalf("enrichment pause unsafe returnTo -> %d %q", unsafePause.Code, unsafePause.Header().Get("Location"))
	}

	// 2. Enrichment cancel honors safe returnTo=/admin/review and rejects external returnTo.
	rec = postAdminForm(t, handler, cookie, csrf, run2Path+"/cancel", url.Values{
		"returnTo": {"/admin/review"},
	})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/review?notice=") {
		t.Fatalf("enrichment cancel returnTo=/admin/review -> %d %q", rec.Code, rec.Header().Get("Location"))
	}
	unsafeCancel := postAdminForm(t, handler, cookie, csrf, run2Path+"/cancel", url.Values{
		"returnTo": {"https://evil.example/phish"},
	})
	if unsafeCancel.Code != http.StatusSeeOther || !strings.HasPrefix(unsafeCancel.Header().Get("Location"), "/admin/enrichment?notice=") {
		t.Fatalf("enrichment cancel unsafe returnTo -> %d %q", unsafeCancel.Code, unsafeCancel.Header().Get("Location"))
	}

	// 3. Artist alias pause & resume honor returnTo=/admin/review and reject external returnTo.
	for _, action := range []string{"pause", "resume"} {
		rec := postAdminForm(t, handler, cookie, csrf, "/admin/artist-aliases/"+action, url.Values{
			"returnTo": {"/admin/review"},
		})
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/review?notice=") {
			t.Fatalf("artist-aliases %s returnTo=/admin/review -> %d %q", action, rec.Code, rec.Header().Get("Location"))
		}
	}
	unsafeAlias := postAdminForm(t, handler, cookie, csrf, "/admin/artist-aliases/pause", url.Values{
		"returnTo": {"https://evil.example/phish"},
	})
	if unsafeAlias.Code != http.StatusSeeOther || !strings.HasPrefix(unsafeAlias.Header().Get("Location"), "/admin/artist-aliases?notice=") {
		t.Fatalf("artist-aliases unsafe returnTo -> %d %q", unsafeAlias.Code, unsafeAlias.Header().Get("Location"))
	}
}

func TestReviewHubCachedOnlyPreviewAndLightweightFailureAlerts(t *testing.T) {
	app, store, _ := setupTestApp(t)
	ctx := context.Background()
	app.enrichment = enrichment.New(ctx, store, slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir())
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)

	// Set up remote image server that must never be hit during cachedOnly=1.
	var remoteHits atomic.Int32
	imgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteHits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n"))
	}))
	defer imgServer.Close()

	artID, _ := seedReviewHubTrack(t, store, db, libID, "prev/01.flac", "PreviewArt", "PrevAlb", "PrevSong")
	res, err := db.ExecContext(ctx, `INSERT INTO artist_image_candidates(artist_id,source,image_url,status,kind) VALUES(?,'web',?,'pending','replacement')`,
		artID, imgServer.URL+"/avatar.png")
	if err != nil {
		t.Fatal(err)
	}
	candID, _ := res.LastInsertId()

	// Wire lightweight failure summary services (not started, zero full stats cache).
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	aaSvc := analysis.New(store, nil, analysis.Options{Now: func() time.Time { return now }})
	tagSvc := tagging.New(store, nil, tagging.Options{Now: func() time.Time { return now }})
	lnSvc := loudness.New(store, nil, loudness.Options{Now: func() time.Time { return now }})
	app.SetAudioAnalysis(aaSvc)
	app.SetAITagging(tagSvc)
	app.SetLoudness(lnSvc)

	var trackID, fileID, fSize, fMtime int64
	if err := db.QueryRowContext(ctx, `SELECT track_id, id, file_size, modified_at_ns FROM audio_files LIMIT 1`).Scan(&trackID, &fileID, &fSize, &fMtime); err != nil {
		t.Fatal(err)
	}
	stamp, ok, err := store.TrackTaggingStamp(ctx, trackID)
	if err != nil || !ok {
		t.Fatalf("TrackTaggingStamp ok=%v err=%v", ok, err)
	}
	future := storage.AnalysisTimestamp(now.Add(10 * time.Minute))
	if _, err := db.ExecContext(ctx, `INSERT INTO ai_tagging_failures(track_id,source_stamp,attempts,permanent,last_error,next_retry_at) VALUES(?,?,3,1,'boom',?)`,
		trackID, stamp, future); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO audio_loudness_failures(audio_file_id,file_size,modified_at_ns,analyzer_version,permanent,attempts,next_retry_at,last_error) VALUES(?,?,?,?,1,3,?,'silent')`,
		fileID, fSize, fMtime, storage.LoudnessAnalyzerVersion, future); err != nil {
		t.Fatal(err)
	}

	cookie := loginCookie(t, app)
	handler := app.Handler()

	// 1. cachedOnly=1 preview returns 404 without dialing remote server.
	req := httptest.NewRequest(http.MethodGet, "/admin/matches/images/candidates/"+strconv.FormatInt(candID, 10)+"/preview?cachedOnly=1", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cachedOnly=1 cold preview status = %d, want 404", rec.Code)
	}
	if remoteHits.Load() != 0 {
		t.Fatalf("cachedOnly=1 must not fetch remote image, hits = %d", remoteHits.Load())
	}

	// 2. /admin/review renders lightweight failure alerts for tagging and loudness without hitting remote image server.
	body := getAdmin(t, handler, cookie, "/admin/review")
	for _, want := range []string{
		"AI 打标失败：1 首暂停重试",
		"响度测量失败：1 首无法分析",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/admin/review missing lightweight ops alert %q", want)
		}
	}
	if strings.Contains(body, "/admin/matches/images/candidates/"+strconv.FormatInt(candID, 10)+"/preview") {
		t.Errorf("/admin/review must not emit uncached candidate preview img src")
	}
	if !strings.Contains(body, "review-hub-avatar-placeholder") {
		t.Errorf("/admin/review should render placeholder when candidate preview is not cached and no local avatar exists")
	}
	if remoteHits.Load() != 0 {
		t.Fatalf("/admin/review must not fetch remote candidate image, hits = %d", remoteHits.Load())
	}
}

func TestReviewHubActiveTasksSSRAndSinglePollerContract(t *testing.T) {
	app, store, _ := setupTestApp(t)
	ctx := context.Background()
	app.enrichment = enrichment.New(ctx, store, slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir())
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)
	cookie := loginCookie(t, app)
	handler := app.Handler()

	// 1. All idle -> panel exists with hidden attribute and zero legacy data-run-tasks slots.
	idleHTML := getAdmin(t, handler, cookie, "/admin/review")
	if !strings.Contains(idleHTML, `data-review-hub-tasks`) || !strings.Contains(idleHTML, `data-active-url="/admin/review/tasks/active.json"`) {
		t.Fatalf("idle /admin/review missing unified tasks panel attributes")
	}
	if !strings.Contains(idleHTML, `data-auto-count="0"`) || !strings.Contains(idleHTML, `hidden>`) {
		t.Fatalf("idle /admin/review tasks panel must be hidden in SSR")
	}
	if strings.Contains(idleHTML, `data-run-tasks`) {
		t.Fatalf("/admin/review must not contain legacy multi-endpoint data-run-tasks slots")
	}

	// 2. Seed active enrichment + AI review + auto queue -> rendered in top panel, NOT duplicated in Quick Wins.
	artID, _ := seedReviewHubTrack(t, store, db, libID, "ssr/01.flac", "SSRArtist", "SSRAlb", "SSRSong")
	if _, err := db.ExecContext(ctx, `INSERT INTO enrichment_runs(status,scope,force,total,processed,succeeded,current,durable_version) VALUES('running','all',0,10,3,2,'Bocchi',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO ai_review_runs(scope,status,total,processed,auto_applied,current_label) VALUES('works_all','running',8,2,1,'Album SSR')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_image_auto_queue(artist_id,status) VALUES(?, 'pending')`, artID); err != nil {
		t.Fatal(err)
	}

	activeHTML := getAdmin(t, handler, cookie, "/admin/review")
	for _, want := range []string{
		`data-running-count="2"`,
		`data-auto-count="1"`,
		`2 项进行中`,
		`data-hub-task-key="enrichment"`,
		`data-hub-task-key="aiReviewWorks"`,
		`data-auto-queue-key="artistImageAuto"`,
		`新确认艺人自动补图`,
	} {
		if !strings.Contains(activeHTML, want) {
			t.Errorf("active /admin/review missing %q", want)
		}
	}
	if strings.Contains(activeHTML, `data-run-tasks`) {
		t.Errorf("active /admin/review must not retain legacy data-run-tasks slots")
	}
	// Quick Wins should not render when core=0 & undo=0 even if AI runs are active (unified panel owns them).
	if strings.Contains(activeHTML, `id="review-hub-qw-heading"`) {
		t.Errorf("quick wins should stay hidden when core=0 and undo=0 while active tasks live in top panel")
	}

	// 3. Dashboard exposes data-scan-status on #scan-title so admin.js avoids PJAX burst and idle 1.5s polling.
	dashHTML := getAdmin(t, handler, cookie, "/admin")
	if !strings.Contains(dashHTML, `id="scan-title" data-scan-status=`) {
		t.Errorf("/admin #scan-title must carry data-scan-status attribute")
	}
}
