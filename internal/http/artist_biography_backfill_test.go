package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

// 页面区块：统计、按钮、活动卡片（暂停表单）、限流倒计时文案、最近任务。
func TestMatchReviewPageBiographyBackfillUI(t *testing.T) {
	_, s, handler, _, cookie, _ := rateLimitTestApp(t)
	ctx := context.Background()
	artists, err := s.ArtistsForMatching(ctx)
	if err != nil || len(artists) == 0 {
		t.Fatalf("artists=%v err=%v", artists, err)
	}
	run, err := s.CreateArtistBiographyBackfillRun(ctx, []storage.ArtistBiographyBackfillCandidate{{ID: artists[0].ID, Name: artists[0].Name}})
	if err != nil {
		t.Fatal(err)
	}
	item, err := s.ClaimArtistBiographyBackfillItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	cp := storage.ArtistBiographyBackfillCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	deadline := time.Now().Add(3 * time.Minute).UTC()
	for i := 0; i < 3; i++ {
		if e := s.RecordArtistBiographyBackfillWait(ctx, cp, "wikipedia", deadline, 0, true); e != nil && i < 2 {
			t.Fatal(e)
		}
	}
	body := adminGetBody(t, handler, cookie, "/admin/matches")
	for _, want := range []string{
		"人物简介补全",
		"共 1 位 · 缺简介待补 1（歌手 1 缺 1 · 幕后 0 缺 0）",
		`data-active-url="/admin/matches/biographies/runs/active.json"`,
		`data-run-kind="artistBio"`,
		"简介补全任务 #" + strconv.FormatInt(run, 10) + " · 仅演唱歌手",
		"已暂停",
		"暂停原因：同一对象连续限流",
		"自动继续",
		"处理 0 / 1 · 已补全 0 · 无简介 0 · 跳过 0 · 失败 0",
		"/admin/matches/biographies/runs/" + strconv.FormatInt(run, 10) + "/resume",
		"/admin/matches/biographies/runs/" + strconv.FormatInt(run, 10) + "/cancel",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
	// 有活动（暂停）任务时不再显示启动按钮。
	if strings.Contains(body, `action="/admin/matches/biographies/backfill"`) {
		t.Fatal("start button must hide while a run is unfinished")
	}

	// 取消后：启动按钮回归（含 scope 下拉），最近任务行展示范围与终态。
	if err = s.TransitionArtistBiographyBackfillRun(ctx, run, "cancel", "manual"); err != nil {
		t.Fatal(err)
	}
	body = adminGetBody(t, handler, cookie, "/admin/matches")
	for _, want := range []string{
		`action="/admin/matches/biographies/backfill"`,
		`name="scope"`,
		`value="all" selected`,
		`value="credits"`,
		"最近补全：#" + strconv.FormatInt(run, 10) + " · 仅演唱歌手",
		"已停止",
		"· 跳过 0 · 失败 0",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q after cancel", want)
		}
	}
}

// 全部管理路由都有 CSRF 保护。
func TestArtistBiographyBackfillRoutesRequireCSRF(t *testing.T) {
	_, _, handler, _, cookie, _ := rateLimitTestApp(t)
	for _, path := range []string{
		"/admin/matches/biographies/backfill",
		"/admin/matches/biographies/runs/1/pause",
		"/admin/matches/biographies/runs/1/resume",
		"/admin/matches/biographies/runs/1/cancel",
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST %s without CSRF: status=%d", path, rec.Code)
		}
	}
}

// 启动→完成（无 MBID 计 skipped_no_mbid，全程零网络）；暂停中的任务阻止
// 重复启动；恢复/暂停/停止路由与 active.json 轮询端点。
func TestArtistBiographyBackfillRoutesFlow(t *testing.T) {
	_, s, handler, _, cookie, csrf := rateLimitTestApp(t)
	ctx := context.Background()
	artists, err := s.ArtistsForMatching(ctx)
	if err != nil || len(artists) == 0 {
		t.Fatalf("artists=%v err=%v", artists, err)
	}

	rec := postAdminForm(t, handler, cookie, csrf, "/admin/matches/biographies/backfill", nil)
	if notice := notice303Of(t, rec); !strings.Contains(notice, "人物简介补全任务已启动（全部人员）") {
		t.Fatalf("notice=%q", notice)
	}
	deadline := time.Now().Add(10 * time.Second)
	var run storage.ArtistBiographyBackfillRun
	for time.Now().Before(deadline) {
		run, err = s.LatestArtistBiographyBackfillRun(ctx)
		if err == nil && run.Status != "running" && run.Status != "queued" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if run.Status != "completed" || run.Skipped != 1 || run.Filled != 0 {
		t.Fatalf("run=%+v err=%v", run, err)
	}

	// 手动制造暂停任务 → 重复启动被拒绝并给出明确提示（重复点击安全）。
	run2, err := s.CreateArtistBiographyBackfillRun(ctx, []storage.ArtistBiographyBackfillCandidate{{ID: artists[0].ID, Name: artists[0].Name}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionArtistBiographyBackfillRun(ctx, run2, "pause", "manual"); err != nil {
		t.Fatal(err)
	}
	rec = postAdminForm(t, handler, cookie, csrf, "/admin/matches/biographies/backfill", nil)
	if notice := notice303Of(t, rec); !strings.Contains(notice, "已有活动或暂停中的补全任务") {
		t.Fatalf("notice=%q", notice)
	}

	// active.json 返回暂停中的任务。
	req := httptest.NewRequest(http.MethodGet, "/admin/matches/biographies/runs/active.json", nil)
	req.AddCookie(cookie)
	activeRec := httptest.NewRecorder()
	handler.ServeHTTP(activeRec, req)
	if activeRec.Code != 200 {
		t.Fatalf("active.json status=%d", activeRec.Code)
	}
	var payload struct {
		Run *artistBiographyRunView `json:"run"`
	}
	if err = json.Unmarshal(activeRec.Body.Bytes(), &payload); err != nil || payload.Run == nil {
		t.Fatalf("active.json=%s err=%v", activeRec.Body.String(), err)
	}
	if payload.Run.ID != run2 || payload.Run.Status != "paused" || !payload.Run.Resumable {
		t.Fatalf("run=%+v", payload.Run)
	}

	// 对已暂停任务再次暂停 → 409；继续 → 303 并跑完。
	rec = postAdminForm(t, handler, cookie, csrf, "/admin/matches/biographies/runs/"+strconv.FormatInt(run2, 10)+"/pause", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("double pause status=%d", rec.Code)
	}
	rec = postAdminForm(t, handler, cookie, csrf, "/admin/matches/biographies/runs/"+strconv.FormatInt(run2, 10)+"/resume", nil)
	if notice := notice303Of(t, rec); !strings.Contains(notice, "补全任务已继续") {
		t.Fatalf("notice=%q", notice)
	}
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		run, err = s.DurableArtistBiographyBackfillRun(ctx, run2)
		if err == nil && run.Status != "running" && run.Status != "queued" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if run.Status != "completed" || run.Skipped != 1 {
		t.Fatalf("run=%+v", run)
	}

	// 已完成任务取消应 409。
	rec = postAdminForm(t, handler, cookie, csrf, "/admin/matches/biographies/runs/"+strconv.FormatInt(run2, 10)+"/cancel", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("cancel completed run status=%d", rec.Code)
	}

	// 不存在的任务 → 404。
	rec = postAdminForm(t, handler, cookie, csrf, "/admin/matches/biographies/runs/999999/cancel", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing run cancel status=%d", rec.Code)
	}

	// 全部结束后 active.json 返回 run:null。
	req = httptest.NewRequest(http.MethodGet, "/admin/matches/biographies/runs/active.json", nil)
	req.AddCookie(cookie)
	activeRec = httptest.NewRecorder()
	handler.ServeHTTP(activeRec, req)
	if !strings.Contains(activeRec.Body.String(), `"run":null`) {
		t.Fatalf("active.json=%s", activeRec.Body.String())
	}

	// 歌手已有 found 版本行 → 无候选 → 启动给出安全文案。
	if err = s.UpsertArtistBiography(ctx, artists[0].ID, storage.ArtistBiography{Source: "wikipedia", Language: "zh", Biography: "已有简介"}); err != nil {
		t.Fatal(err)
	}
	rec = postAdminForm(t, handler, cookie, csrf, "/admin/matches/biographies/backfill", nil)
	if notice := notice303Of(t, rec); !strings.Contains(notice, "没有需要补全简介的人员") {
		t.Fatalf("notice=%q", notice)
	}
}

func TestArtistBiographyBackfillScopeAndAutoQueueEndpoint(t *testing.T) {
	_, s, handler, _, cookie, csrf := rateLimitTestApp(t)
	ctx := context.Background()

	lib, err := s.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ImportTrack(ctx, storage.ImportInput{
		LibraryID: lib.ID, RelativePath: "credit-http/01.flac", FileSize: 100, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title: "OST Track", Album: "OST Album",
			Artists: []string{"Artist"}, AlbumArtists: []string{"Artist"},
			Composer: "PureCreditComposer", DiscNumber: 1, TrackNumber: 1,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Page displays mutually exclusive performer + credit stats.
	body := adminGetBody(t, handler, cookie, "/admin/matches?tab=tasks")
	if !strings.Contains(body, "共 2 位 · 缺简介待补 2（歌手 1 缺 1 · 幕后 1 缺 1）") {
		t.Fatalf("missing dual-scope stats in match-review page")
	}

	// Start credits-only backfill run -> Total=1 (only PureCreditComposer), Scope=credits.
	rec := postAdminForm(t, handler, cookie, csrf, "/admin/matches/biographies/backfill", url.Values{
		"scope": {"credits"},
		"mode":  {"missing"},
	})
	if notice := notice303Of(t, rec); !strings.Contains(notice, "人物简介补全任务已启动（仅幕后人员）") {
		t.Fatalf("credits scope notice = %q", notice)
	}
	deadline := time.Now().Add(10 * time.Second)
	var run storage.ArtistBiographyBackfillRun
	for time.Now().Before(deadline) {
		run, err = s.LatestArtistBiographyBackfillRun(ctx)
		if err == nil && run.Status != "running" && run.Status != "queued" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if run.Status != "completed" || run.Scope != "credits" || run.Total != 1 || run.Skipped != 1 {
		t.Fatalf("credits run = %+v err=%v", run, err)
	}

	// Auto-queue JSON endpoint: unauthenticated -> 401; authenticated -> 200 with autoQueue payload.
	unauthReq := httptest.NewRequest(http.MethodGet, "/admin/matches/biographies/auto-queue.json", nil)
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated auto-queue.json status=%d, want 401", unauthRec.Code)
	}

	if !quietAccessLogPath("/admin/matches/biographies/auto-queue.json") {
		t.Fatal("expected /admin/matches/biographies/auto-queue.json in quietAccessLogPath")
	}

	// Enqueue PureCreditComposer (after confirming MBID) and check JSON response reflects backlog.
	artists, err := s.ArtistsForMatching(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var creditID int64
	for _, a := range artists {
		if a.Name == "PureCreditComposer" {
			creditID = a.ID
		}
	}
	if creditID == 0 {
		t.Fatal("PureCreditComposer not found")
	}
	if err := s.UpsertExternalArtistProfile(ctx, creditID, storage.ExternalArtistProfile{
		Source: "musicbrainz", ExternalID: "mbid-credit-http",
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.EnqueueArtistBiographyAutoQueue(ctx, creditID, "manual_confirm"); err != nil || !ok {
		t.Fatalf("EnqueueArtistBiographyAutoQueue: (%v, %v)", ok, err)
	}

	aqReq := httptest.NewRequest(http.MethodGet, "/admin/matches/biographies/auto-queue.json", nil)
	aqReq.AddCookie(cookie)
	aqRec := httptest.NewRecorder()
	handler.ServeHTTP(aqRec, aqReq)
	if aqRec.Code != http.StatusOK {
		t.Fatalf("authenticated auto-queue.json status=%d", aqRec.Code)
	}
	var aqPayload struct {
		AutoQueue struct {
			Pending int `json:"pending"`
			Running int `json:"running"`
			Failed  int `json:"failed"`
		} `json:"autoQueue"`
	}
	if err := json.Unmarshal(aqRec.Body.Bytes(), &aqPayload); err != nil {
		t.Fatalf("decode auto-queue.json: %v (%s)", err, aqRec.Body.String())
	}
	if aqPayload.AutoQueue.Pending != 1 {
		t.Fatalf("expected pending=1 in auto-queue.json, got %+v", aqPayload.AutoQueue)
	}
}

// M3：无已确认 MusicBrainz 身份的歌手手动刷新简介给出安全文案，不回显
// 原始 sql.ErrNoRows。
func TestRefreshArtistBiographiesNoMBIDNotice(t *testing.T) {
	_, s, handler, _, cookie, csrf := rateLimitTestApp(t)
	ctx := context.Background()
	artists, err := s.ArtistsForMatching(ctx)
	if err != nil || len(artists) == 0 {
		t.Fatalf("artists=%v err=%v", artists, err)
	}
	rec := postAdminForm(t, handler, cookie, csrf, "/admin/artists/"+strconv.FormatInt(artists[0].ID, 10)+"/biographies/refresh", nil)
	if notice := notice303Of(t, rec); !strings.Contains(notice, "未确认 MusicBrainz 身份，无法刷新简介") {
		t.Fatalf("notice=%q", notice)
	}
}

// P2-6：语言配置为空（直写 DB 绕过规范化）时手动刷新给出专用中文提示，
// 与“未确认身份”明确区分。
func TestRefreshArtistBiographiesNoLanguagesNotice(t *testing.T) {
	_, s, handler, _, cookie, csrf := rateLimitTestApp(t)
	ctx := context.Background()
	artists, err := s.ArtistsForMatching(ctx)
	if err != nil || len(artists) == 0 {
		t.Fatalf("artists=%v err=%v", artists, err)
	}
	httpExec(t, s, `UPDATE artist_biography_settings SET preferred_languages='',english_fallback=0 WHERE id=1`)
	rec := postAdminForm(t, handler, cookie, csrf, "/admin/artists/"+strconv.FormatInt(artists[0].ID, 10)+"/biographies/refresh", nil)
	if notice := notice303Of(t, rec); !strings.Contains(notice, "未配置简介语言") {
		t.Fatalf("notice=%q", notice)
	}
}

func TestRefreshArtistBiographiesReturnTo(t *testing.T) {
	_, s, handler, _, cookie, csrf := rateLimitTestApp(t)
	ctx := context.Background()
	artists, err := s.ArtistsForMatching(ctx)
	if err != nil || len(artists) == 0 {
		t.Fatalf("artists=%v err=%v", artists, err)
	}
	id := artists[0].ID
	idStr := strconv.FormatInt(id, 10)
	creditReturn := "/admin/credits/" + idStr + "?role=composer"

	// Refresh with valid /admin/credits returnTo redirects back to credit page (stripping stale notice).
	rec := postAdminForm(t, handler, cookie, csrf, "/admin/artists/"+idStr+"/biographies/refresh", url.Values{
		"returnTo": {creditReturn + "&notice=stale"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status=%d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Path != "/admin/credits/"+idStr || loc.Query().Get("role") != "composer" || !strings.Contains(loc.Query().Get("notice"), "未确认 MusicBrainz 身份") {
		t.Fatalf("unexpected refresh credit returnTo location=%q err=%v", rec.Header().Get("Location"), err)
	}

	// Select biography version with valid /admin/credits returnTo stays on credit page.
	rec = postAdminForm(t, handler, cookie, csrf, "/admin/artists/"+idStr+"/biography", url.Values{
		"reset":    {"1"},
		"returnTo": {creditReturn},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("select status=%d", rec.Code)
	}
	loc, err = url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Path != "/admin/credits/"+idStr || loc.Query().Get("role") != "composer" || loc.Query().Get("notice") == "" {
		t.Fatalf("unexpected select credit returnTo location=%q err=%v", rec.Header().Get("Location"), err)
	}

	// External / non-admin returnTo values must be rejected and fall back to artistProfilePath.
	for _, bad := range []string{"https://evil.example/pwn", "//evil.example/pwn", "/api/v1/tracks"} {
		for _, suffix := range []string{"/biographies/refresh", "/biography"} {
			vals := url.Values{"returnTo": {bad}}
			if suffix == "/biography" {
				vals.Set("reset", "1")
			}
			rec = postAdminForm(t, handler, cookie, csrf, "/admin/artists/"+idStr+suffix, vals)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("bad returnTo %q on %s status=%d", bad, suffix, rec.Code)
			}
			loc, err = url.Parse(rec.Header().Get("Location"))
			if err != nil || loc.Host != "" || loc.Path != "/admin/artists/"+idStr || loc.Query().Get("view") != "profile" {
				t.Fatalf("bad returnTo %q on %s escaped fallback: %q", bad, suffix, rec.Header().Get("Location"))
			}
		}
	}
}
