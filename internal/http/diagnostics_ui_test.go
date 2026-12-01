package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/lux032/032music-server/internal/storage"
)

func TestDiagnosticsAssetsAndGuardrails(t *testing.T) {
	app, _, _ := setupTestApp(t)

	readAsset := func(name string) string {
		t.Helper()
		f, ok := app.assets.files[name]
		if !ok {
			t.Fatalf("missing embedded asset %q", name)
		}
		return string(f.body)
	}

	adminJS := readAsset("admin.js")
	if strings.Contains(adminJS, "请查看控制台日志") {
		t.Fatal("admin.js must not retain dead-end text 请查看控制台日志")
	}
	for _, want := range []string{
		`/^(auto:(bio|image)|run:(artist|ai|image|bio|enrichment):\d+|scan:\d+|rg|poster)$/`,
		`032:pjax-before-swap`,
		`032:pjax-applied`,
		`032:diag-opened`,
		`032:nowplaying-opened`,
		`AbortController`,
		`X-CSRF-Token`,
		`tracked=`,
		`snapshotIds`,
		`serverOffset`,
		`renderedIds`,
		`panelGen`,
		`reconcileReviewHubOpsAutoQueues`,
		`player-fullscreen`,
		`pre.textContent`,
		`issue-strip-mobile-action`,
	} {
		if !strings.Contains(adminJS, want) {
			t.Errorf("admin.js missing required diagnostics contract %q", want)
		}
	}

	npJS := readAsset("now-playing.js")
	for _, want := range []string{`032:diag-opened`, `032:nowplaying-opened`, `classList.contains('diag-open')`} {
		if !strings.Contains(npJS, want) {
			t.Errorf("now-playing.js missing mutual exclusion event %q", want)
		}
	}

	shellCSS := readAsset("shell.css")
	for _, want := range []string{
		`.diag-rail`,
		`body.admin-workspace.diag-open`,
		`body:has(#player-fullscreen) :is(.sidebar, .now-playing, .np-expand, .diag-rail)`,
		`calc(var(--player-h) + 60px)`,
		`body.np-animated .diag-rail`,
	} {
		if !strings.Contains(shellCSS, want) {
			t.Errorf("shell.css missing diagnostics rule %q", want)
		}
	}

	pagesCSS := readAsset("pages.css")
	for _, want := range []string{
		`.issue-strip`,
		`.issue-strip-desktop-actions`,
		`.issue-strip-mobile-action`,
		`.diag-rail-head`,
		`.diag-rail-job-alert`,
		`.diag-item`,
		`.diag-raw-box`,
		`.diag-link-btn`,
		`.job-danger-box`,
		`.job-warn-box`,
		`.legacy-no-detail`,
		`.diag-update-notice`,
		`.run-row .run-status`,
	} {
		if !strings.Contains(pagesCSS, want) {
			t.Errorf("pages.css missing diagnostics style %q", want)
		}
	}
	if strings.Contains(pagesCSS, `.diag-item.is-subdued { opacity:`) {
		t.Error("pages.css must not dim .diag-item.is-subdued with whole-row opacity")
	}
}

func TestDashboardDiagnosticsSSR(t *testing.T) {
	app, store, handler, _, cookie, _ := diagTestApp(t)
	ctx := context.Background()
	libID := ensureReviewTestLibrary(t, store)

	// 1. Healthy state: fatal box & file failure trigger remain hidden.
	body := getAdmin(t, handler, cookie, "/admin")
	if strings.Contains(body, "请查看控制台日志") {
		t.Fatal("dashboard must not contain 请查看控制台日志")
	}
	if !strings.Contains(body, `id="scan-fatal-box" class="job-danger-box" role="alert" tabindex="-1" hidden`) {
		t.Fatal("healthy dashboard must hide #scan-fatal-box")
	}
	if !strings.Contains(body, `id="scan-errors-trigger" class="diag-link-btn" data-diag-key="" hidden`) {
		t.Fatal("healthy dashboard must hide #scan-errors-trigger")
	}

	// 2. Finished regular scan with 2 file errors + RG rebuild with 135 errors.
	regJob, err := store.CreateScanJob(ctx, libID, "incremental")
	if err != nil {
		t.Fatal(err)
	}
	_ = store.StartScanJob(ctx, regJob, 10)
	_ = store.AddScanError(ctx, regJob, "a/01.flac", "metadata_failed", "corrupt flac header")
	_ = store.AddScanError(ctx, regJob, "a/02.flac", "import_failed", "permission denied")
	_ = store.UpdateScanJobProgress(ctx, regJob, 8, 0, 0, 2, "")
	_ = store.FinishScanJob(ctx, regJob, "completed", 0, "")

	rgJob, err := store.CreateScanJob(ctx, libID, "full")
	if err != nil {
		t.Fatal(err)
	}
	_ = store.BeginReleaseGroupRebuild(ctx, rgJob)
	_ = store.StartScanJob(ctx, rgJob, 135)
	for i := 1; i <= 135; i++ {
		_ = store.AddScanError(ctx, rgJob, "rg/file-"+strconv.Itoa(i)+".flac", "metadata_failed", "bad tag")
	}
	_ = store.UpdateScanJobProgress(ctx, rgJob, 0, 0, 0, 135, "")
	_ = store.FinishScanJob(ctx, rgJob, "completed", 0, "")
	_ = store.CompleteReleaseGroupRebuild(ctx)

	body = getAdmin(t, handler, cookie, "/admin")
	regKey := "scan:" + strconv.FormatInt(regJob, 10)
	rgKey := "scan:" + strconv.FormatInt(rgJob, 10)
	for _, want := range []string{
		`id="scan-errors-trigger" class="diag-link-btn" data-diag-key="` + regKey + `">2 个文件读取失败 · 查看</button>`,
		`<details class="scan-history-details">`,
		`最近扫描记录（2）`,
		`data-diag-key="` + rgKey + `">135 个文件读取失败</button>`,
		`data-diag-key="rg">135 个文件读取失败 · 查看</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	if strings.Contains(body, `<details class="scan-history-details" open`) {
		t.Error("scan history must be collapsed by default")
	}
	if strings.Contains(body, `identity-failures`) {
		t.Error("RG rebuild card must not render old truncated inline identity-failures list")
	}

	// 3. S1 mount protection abort renders visible danger box with recovery suggestion and zeros live counts.
	abortJob, err := store.CreateScanJob(ctx, libID, "incremental")
	if err != nil {
		t.Fatal(err)
	}
	_ = store.UpdateScanJobProgress(ctx, abortJob, 99, 10, 5, 0, "")
	_ = store.FinishScanJob(ctx, abortJob, "failed", 42, "scan discovered 0 files but the library has 42 available files; refusing to mark the library missing (is /music mounted?)")
	body = getAdmin(t, handler, cookie, "/admin")
	for _, want := range []string{
		`id="scan-fatal-box" class="job-danger-box" role="alert" tabindex="-1">`,
		`检查存储挂载后重试`,
		`class="is-failed" style="width:0%"`,
		`<p id="scan-detail" class="result-count">发现 0 · 已处理 0 · 跳过 0 · 失败 0 · 丢失 0</p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("S1 aborted dashboard missing %q", want)
		}
	}
	_ = app
}

func TestWorkbenchesAndReviewHubDiagnosticsSSR(t *testing.T) {
	app, store, handler, _, cookie, _ := diagTestApp(t)
	ctx := context.Background()
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)

	a1, a2 := seedDiagArtistWithRole(t, store, libID, "ui/01.flac", "Aimer", "Hiroyuki Sawano")
	for _, id := range []int64{a1, a2} {
		if _, err := db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id,source,external_id,display_name,raw_json,fetched_at) VALUES(?,'musicbrainz',?,'Artist','{}','2026-12-01T00:00:00Z')`, id, "mbid-"+strconv.FormatInt(id, 10)); err != nil {
			t.Fatal(err)
		}
	}
	work, err := store.CreateWork(ctx, storage.WorkInput{Title: "Frieren", Type: "anime"})
	if err != nil {
		t.Fatal(err)
	}
	workID := work.ID

	// 1. Healthy /admin/matches hides .issue-strip and removes legacy dual banners.
	matchesHealthy := getAdmin(t, handler, cookie, "/admin/matches")
	if strings.Contains(matchesHealthy, "avatar-auto-queue-banner") {
		t.Fatal("/admin/matches must not retain legacy .avatar-auto-queue-banner")
	}
	if !strings.Contains(matchesHealthy, `data-auto-queue-strip aria-label="自动补全状态提醒" role="status" aria-live="polite" hidden>`) {
		t.Fatal("healthy /admin/matches must hide .issue-strip")
	}

	// 2. Single auto-queue failure renders L1 inline retry/detail/dismiss controls.
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_biography_auto_queue(artist_id,status,attempts,last_error) VALUES(?, 'failed', 3, 'context deadline exceeded')`, a1); err != nil {
		t.Fatal(err)
	}
	matchesSingle := getAdmin(t, handler, cookie, "/admin/matches")
	for _, want := range []string{
		`issue-strip-desktop-actions`,
		`data-strip-retry="/admin/matches/biographies/auto-queue/` + strconv.FormatInt(a1, 10) + `/retry"`,
		`data-diag-key="auto:bio"`,
		`data-strip-dismiss="/admin/matches/biographies/auto-queue/` + strconv.FormatInt(a1, 10) + `/dismiss"`,
		`class="strip-btn issue-strip-mobile-action" data-diag-key="auto:bio">处理</button>`,
		`Aimer`,
	} {
		if !strings.Contains(matchesSingle, want) {
			t.Errorf("single-failure /admin/matches missing %q", want)
		}
	}

	// 3. Multi auto-queue failure (bio + image) collapses into single strip with combined trigger.
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_image_auto_queue(artist_id,status,attempts,last_error) VALUES(?, 'failed', 3, 'HTTP 429 rate limited')`, a2); err != nil {
		t.Fatal(err)
	}
	matchesMulti := getAdmin(t, handler, cookie, "/admin/matches")
	for _, want := range []string{
		`2 项自动补全失败`,
		`补简介 1`,
		`补图 1`,
		`data-diag-combined="1"`,
		`查看并处理`,
	} {
		if !strings.Contains(matchesMulti, want) {
			t.Errorf("multi-failure /admin/matches missing %q", want)
		}
	}

	// 4. AI Review runs (one with detail, one legacy without detail) + Bio backfill run (unique entry).
	resAI1, err := db.ExecContext(ctx, `INSERT INTO ai_review_runs(scope,status,total,processed,auto_applied,recommended,uncertain,skipped,failed,created_at,finished_at) VALUES('artists_all','completed',5,5,2,1,0,1,1,'2026-12-01T08:00:00Z','2026-12-01T08:01:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	aiRun1, _ := resAI1.LastInsertId()
	if err := store.UpsertAIReviewRunFailedItem(ctx, aiRun1, storage.AITargetArtistMatch, a1, "401 unauthorized"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO ai_review_runs(scope,status,total,processed,skipped,failed,created_at,finished_at) VALUES('artists_all','completed',4,4,0,3,'2026-11-30T08:00:00Z','2026-11-30T08:00:30Z')`); err != nil {
		t.Fatal(err)
	}
	matchesTasks := getAdmin(t, handler, cookie, "/admin/matches?tab=tasks")
	aiDiagAttr := `data-diag-key="run:ai:` + strconv.FormatInt(aiRun1, 10) + `"`
	if c := strings.Count(matchesTasks, aiDiagAttr); c != 1 {
		t.Fatalf("expected exactly 1 trigger %q (latest run = history row 1), got %d", aiDiagAttr, c)
	}
	for _, want := range []string{
		`跳过 1`,
		`失败 3（早于诊断升级，未记录明细）`,
	} {
		if !strings.Contains(matchesTasks, want) {
			t.Errorf("/admin/matches?tab=tasks missing %q", want)
		}
	}

	// 5. Work review AI run renders .Failed and .Skipped + unique drill-down.
	resWorkAI, err := db.ExecContext(ctx, `INSERT INTO ai_review_runs(scope,status,total,processed,auto_applied,recommended,uncertain,skipped,failed,created_at,finished_at) VALUES('works_all','completed',6,6,3,1,0,1,1,'2026-12-01T08:10:00Z','2026-12-01T08:11:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	workAIRunID, _ := resWorkAI.LastInsertId()
	if err := store.UpsertAIReviewRunFailedItem(ctx, workAIRunID, storage.AITargetWorkMatch, workID, "timeout"); err != nil {
		t.Fatal(err)
	}
	workReviewBody := getAdmin(t, handler, cookie, "/admin/work-review")
	workAIDiag := `data-diag-key="run:ai:` + strconv.FormatInt(workAIRunID, 10) + `"`
	if c := strings.Count(workReviewBody, workAIDiag); c != 1 {
		t.Fatalf("work-review expected exactly 1 trigger %q, got %d", workAIDiag, c)
	}
	if !strings.Contains(workReviewBody, "跳过 1") {
		t.Error("work-review LastAIRun must render .Skipped")
	}

	// 6. /admin/enrichment poster failures + enrichment run unique drill-down + duration column.
	if _, err := db.ExecContext(ctx, `UPDATE works SET poster_url='https://example.com/frieren.jpg' WHERE id=?`, workID); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertWorkPosterFailure(ctx, workID, "Frieren", "HTTP 503 upstream"); err != nil {
		t.Fatal(err)
	}
	enrRun, err := store.CreateDurableEnrichmentRun(ctx, "works", 0, false, []string{"works"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE enrichment_runs SET status='failed', total=5, processed=5, failed=1, error_message='连续 5 次来源请求失败', finished_at='2026-12-01T08:20:00Z' WHERE id=?`, enrRun.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO enrichment_run_items(run_id,stage,object_id,parameters_json,status,outcome,error) VALUES(?,'works',?,'{}','completed','failed','HTTP 503')`, enrRun.ID, workID); err != nil {
		t.Fatal(err)
	}
	// 6a. Single enrichment run must NOT render an empty collapsible history table.
	enrichSingle := getAdmin(t, handler, cookie, "/admin/enrichment")
	enrDiag := `data-diag-key="run:enrichment:` + strconv.FormatInt(enrRun.ID, 10) + `"`
	if c := strings.Count(enrichSingle, enrDiag); c != 1 {
		t.Fatalf("/admin/enrichment expected exactly 1 trigger %q, got %d", enrDiag, c)
	}
	if strings.Contains(enrichSingle, `<details class="run-history`) {
		t.Error("/admin/enrichment with only 1 run must not render empty history <details>")
	}
	for _, want := range []string{
		`当前缺失/失败 1 部`,
		`data-diag-key="poster"`,
		`查看失败作品 (1)`,
		`<span class="run-latest-tag">最近</span>`,
		`连续 5 次来源请求失败`,
	} {
		if !strings.Contains(enrichSingle, want) {
			t.Errorf("/admin/enrichment (single run) missing %q", want)
		}
	}

	// 6b. Adding an earlier enrichment run reveals collapsible history table with 起止时间 / 耗时.
	enrRunOlder, err := store.CreateDurableEnrichmentRun(ctx, "works", 0, false, []string{"works"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE enrichment_runs SET status='completed', total=3, processed=3, failed=0, created_at='2026-11-30T08:00:00Z', finished_at='2026-11-30T08:01:00Z' WHERE id=?`, enrRunOlder.ID); err != nil {
		t.Fatal(err)
	}
	enrichBody := getAdmin(t, handler, cookie, "/admin/enrichment")
	for _, want := range []string{
		`<details class="run-history`,
		`更早记录 · 任务记录（共 2 条）`,
		`起止时间 / 耗时`,
	} {
		if !strings.Contains(enrichBody, want) {
			t.Errorf("/admin/enrichment (multi run) missing %q", want)
		}
	}

	// 7. /admin/review Ring 3 renders in-place [查看] button + secondary [前往] link (including S1 danger job abort)
	// and keeps nav-badge strictly Ring 1 (=0).
	s1Job, err := store.CreateScanJob(ctx, libID, "incremental")
	if err != nil {
		t.Fatal(err)
	}
	_ = store.FinishScanJob(ctx, s1Job, "failed", 0, "scan discovered 0 files but the library has 42 available files; refusing to mark the library missing (is /music mounted?)")

	req := httptest.NewRequest(http.MethodGet, "/admin/review", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/review = %d", rec.Code)
	}
	hubBody := rec.Body.String()
	s1DiagKey := "scan:" + strconv.FormatInt(s1Job, 10)
	for _, want := range []string{
		`id="review-hub-ops"`,
		`data-ops-diag-key="auto:bio"`,
		`data-ops-diag-key="auto:image"`,
		`data-ops-diag-key="poster"`,
		`data-ops-diag-key="` + s1DiagKey + `"`,
		`data-diag-key="` + s1DiagKey + `">查看</button>`,
		`data-diag-key="auto:bio"`,
		`data-diag-key="auto:image"`,
		`data-diag-key="poster"`,
		`>查看</button>`,
		`>前往</a>`,
	} {
		if !strings.Contains(hubBody, want) {
			t.Errorf("/admin/review missing %q", want)
		}
	}
	if strings.Contains(hubBody, `data-badge-key="core"`) {
		t.Error("sidebar core nav-badge must not appear when Ring 1 core pending count is 0 (even with Ring 3 failures)")
	}
	_ = app
}
