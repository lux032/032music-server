package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func openReviewTestDB(t *testing.T, store *storage.Store) *sql.DB {
	t.Helper()
	dbPath := httpTestDBPath[store]
	if dbPath == "" {
		t.Fatal("missing test db path for store")
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func ensureReviewTestLibrary(t *testing.T, store *storage.Store) int64 {
	t.Helper()
	ctx := context.Background()
	if err := store.EnsureLibrary(ctx, "Main", "/music"); err != nil {
		t.Fatal(err)
	}
	lib, err := store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	return lib.ID
}

func seedReviewHubTrack(t *testing.T, store *storage.Store, db *sql.DB, libID int64, relPath, artistName, albumTitle, trackTitle string) (artistID, albumID int64) {
	t.Helper()
	ctx := context.Background()
	if err := store.ImportTrack(ctx, storage.ImportInput{
		LibraryID:    libID,
		RelativePath: relPath,
		FileSize:     100,
		ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title:        trackTitle,
			Album:        albumTitle,
			Artists:      []string{artistName},
			AlbumArtists: []string{artistName},
			DiscNumber:   1,
			TrackNumber:  1,
		},
	}); err != nil {
		t.Fatalf("import %s: %v", relPath, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name=?`, artistName).Scan(&artistID); err != nil {
		t.Fatalf("lookup artist %s: %v", artistName, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT id FROM albums WHERE title=?`, albumTitle).Scan(&albumID); err != nil {
		t.Fatalf("lookup album %s: %v", albumTitle, err)
	}
	return artistID, albumID
}

func seedReviewHubAvatarCandidate(t *testing.T, db *sql.DB, artistID int64, kind, searchState string) int64 {
	t.Helper()
	ctx := context.Background()
	res, err := db.ExecContext(ctx, `INSERT INTO artist_image_candidates(artist_id, source, image_url, page_url, title, confidence, reason, width, height, status, kind, issue_type, confidence_score, web_search_state) VALUES (?, 'deezer', 'https://example.com/new.jpg', 'https://example.com/artist', 'Portrait', 'high', 'Clearer portrait', 800, 800, 'pending', ?, 'low_quality', 88, ?)`, artistID, kind, searchState)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func seedReviewHubAliasCandidate(t *testing.T, db *sql.DB, artistID int64, value string) {
	t.Helper()
	ctx := context.Background()
	res, err := db.ExecContext(ctx, `INSERT INTO artist_alias_jobs(artist_id, owner_id, mbid, origin) VALUES (?, ?, 'mbid-alias-test', 'manual')`, artistID, artistID)
	if err != nil {
		t.Fatal(err)
	}
	jobID, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_alias_candidates(job_id, artist_id, owner_id, mbid, value, original_value, language, reason, evidence_json, status) VALUES (?, ?, ?, 'mbid-alias-test', ?, 'Original', 'zh-Hans', 'multiple translations', '[]', 'pending')`, jobID, artistID, artistID, value); err != nil {
		t.Fatal(err)
	}
}

func TestReviewBadgeUnifiedAggregationAndCanceledContext(t *testing.T) {
	app, store, _ := setupTestApp(t)
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)
	cookie := loginCookie(t, app)
	handler := app.Handler()

	// Seed 0 work-review items, 1 avatar candidate, and 1 Chinese alias candidate.
	a1, _ := seedReviewHubTrack(t, store, db, libID, "a1/01.flac", "AvatarOnlyArtist", "Alb1", "Trk1")
	seedReviewHubAvatarCandidate(t, db, a1, "replacement", "")
	a2, _ := seedReviewHubTrack(t, store, db, libID, "a2/01.flac", "AliasOnlyArtist", "Alb2", "Trk2")
	seedReviewHubAliasCandidate(t, db, a2, "测试别名")

	// Home HTML footer links to /admin/review and shows global core badge = 2.
	homeBody := getAdmin(t, handler, cookie, "/admin/home")
	if !strings.Contains(homeBody, `href="/admin/review"`) || !strings.Contains(homeBody, `待审核事项`) {
		t.Fatalf("home footer must link to /admin/review with 待审核事项")
	}
	if !strings.Contains(homeBody, `data-badge-key="core" class="nav-badge">2</span>`) {
		t.Fatalf("home page missing unified core badge 2")
	}

	// /api/v1/home pendingReviewCount matches unified core count = 2.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/home", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/v1/home status = %d", rec.Code)
	}
	var homePayload struct {
		Stats struct {
			PendingReviewCount int `json:"pendingReviewCount"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &homePayload); err != nil {
		t.Fatal(err)
	}
	if homePayload.Stats.PendingReviewCount != 2 {
		t.Fatalf("/api/v1/home pendingReviewCount = %d, want 2", homePayload.Stats.PendingReviewCount)
	}

	// Admin sidebar exposes core=2, matches=1, artist-aliases=1 consistently across desktop & mobile, and no work-review badge.
	dashBody := getAdmin(t, handler, cookie, "/admin")
	for _, want := range []string{
		`data-badge-slot="core"`,
		`data-badge-key="core" class="nav-badge">2</span>`,
		`data-badge-slot="matches"`,
		`data-badge-key="matches" class="nav-badge">1</span>`,
		`data-badge-key="artist-aliases" class="nav-badge">1</span>`,
	} {
		if !strings.Contains(dashBody, want) {
			t.Errorf("dashboard missing expected badge markup %q", want)
		}
	}
	if strings.Contains(dashBody, `data-badge-key="work-review"`) {
		t.Errorf("work-review badge must be omitted when work review count is 0")
	}

	// Cancelled context degrades cleanly to 0 with ReviewCountsLoaded=false so relay never claims all clear.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	chrome := app.chromeFor(cancelled, adminSession{Username: "admin"}, "review-hub")
	if chrome.PendingReviewCount != 0 || chrome.ReviewCounts.Total() != 0 || chrome.ReviewCountsLoaded {
		t.Fatalf("cancelled ctx chrome = (%d, %d, loaded=%v), want (0, 0, false)", chrome.PendingReviewCount, chrome.ReviewCounts.Total(), chrome.ReviewCountsLoaded)
	}
	if relay := chrome.ReviewRelayFor("work-review:albums", 0); relay.AllClear || relay.CountsLoaded {
		t.Fatalf("cancelled ctx relay must not report AllClear: %+v", relay)
	}
}

func TestReviewHubAuthRedirectAndEmptyState(t *testing.T) {
	app, _, _ := setupTestApp(t)
	handler := app.Handler()

	// Unauthenticated request redirects to login.
	unauthReq := httptest.NewRequest(http.MethodGet, "/admin/review", nil)
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusSeeOther {
		t.Fatalf("unauthenticated /admin/review status = %d, want 303", unauthRec.Code)
	}
	if loc := unauthRec.Header().Get("Location"); !strings.HasPrefix(loc, "/admin/login") {
		t.Fatalf("unexpected auth redirect location %q", loc)
	}

	// Authenticated empty state renders cleanly, hides Quick Wins & Ring 3 ops, and handles RG-unready.
	cookie := loginCookie(t, app)
	req := httptest.NewRequest(http.MethodGet, "/admin/review", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/admin/review status = %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("/admin/review Cache-Control = %q, want no-store", got)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"审核中心总览",
		"核心审核已清零",
		"核心内容审核已全部清零",
		"发行组身份尚未就绪",
		"获取任务异常",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("empty /admin/review missing %q", want)
		}
	}
	if strings.Contains(body, `id="review-hub-qw-heading"`) {
		t.Error("quick wins panel should be hidden when core=0 and undo history is empty")
	}
	if strings.Contains(body, `id="review-hub-ops"`) {
		t.Error("Ring 3 ops section should be hidden when all operational counts are 0")
	}
}

func TestReviewHubThreeRingsQuickWinsAndUndo(t *testing.T) {
	app, store, _ := setupTestApp(t)
	ctx := context.Background()
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)
	cookie := loginCookie(t, app)
	handler := app.Handler()

	// 1) Ring 1: Work review album candidate (AI accept) + track candidate (AI reject -> verifies per-tab shortcut routing!)
	_, albumID := seedReviewHubTrack(t, store, db, libID, "yoasobi/01.flac", "YOASOBI", "THE BOOK 2", "Kaibutsu")
	if err := store.SaveAlbumSubjectCandidates(ctx, albumID, []storage.AlbumSubjectCandidate{{ExternalID: "351234", Title: "THE BOOK 2", Score: 92}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetAlbumSubject, TargetID: albumID,
		Action: storage.AIActionRecommendAccept, Confidence: 95, Reason: "Bangumi 专辑条目与曲目完全匹配",
	}); err != nil {
		t.Fatal(err)
	}
	var trackID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM tracks WHERE title='Kaibutsu'`).Scan(&trackID); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveTrackSubjectCandidates(ctx, trackID, []storage.TrackSubjectCandidate{{ExternalID: "351235", Title: "Wrong Track Subject", MatchKind: "exact"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetTrackSubject, TargetID: trackID,
		Action: storage.AIActionRecommendReject, Confidence: 88, Reason: "非对应作品曲目",
	}); err != nil {
		t.Fatal(err)
	}

	// 2) Ring 1: Artist identity conflict (convergeable) + AI accept
	canonicalID, _ := seedReviewHubTrack(t, store, db, libID, "sawano1/01.flac", "SawanoHiroyuki", "Sawano Alb 1", "Track S1")
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id, source, external_id, display_name, raw_json, fetched_at) VALUES (?, 'musicbrainz', 'mbid-sawano-1', 'SawanoHiroyuki', '{}', '2026-11-28T00:00:00Z')`, canonicalID); err != nil {
		t.Fatal(err)
	}
	dupID, _ := seedReviewHubTrack(t, store, db, libID, "sawano2/01.flac", "SawanoHiroyuki (Duplicate)", "Sawano Alb 2", "Track S2")
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_match_candidates(artist_id, source, external_id, display_name, mbid, score, evidence_json, payload_json, status) VALUES (?, 'musicbrainz', 'mbid-sawano-1', 'SawanoHiroyuki', 'mbid-sawano-1', 96, '[]', '{}', 'candidate')`, dupID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetArtistMatch, TargetID: dupID,
		Action: storage.AIActionRecommendAccept, Confidence: 94, Reason: "同一作曲家重复条目",
	}); err != nil {
		t.Fatal(err)
	}

	// 3) Ring 1: Composite credit split (>=92% high confidence)
	compID, _ := seedReviewHubTrack(t, store, db, libID, "comp/01.flac", "LiSA feat. Uru", "Comp Alb", "Comp Track")
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_match_candidates(artist_id, source, external_id, display_name, mbid, score, evidence_json, payload_json, status) VALUES (?, 'musicbrainz', 'mbid-comp-1', 'LiSA', 'mbid-comp-1', 70, '[]', '{}', 'candidate')`, compID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetCreditSplit, TargetID: compID,
		Action: storage.AIActionRecommendAccept, Confidence: 97, Reason: "明确 feat. 合作署名",
		Payload: json.RawMessage(`{"isComposite":true,"parts":["LiSA","Uru"]}`),
	}); err != nil {
		t.Fatal(err)
	}

	// 4) Ring 1: Pending avatar replacement + failed audit review
	avArtist, albumID2 := seedReviewHubTrack(t, store, db, libID, "aimer/01.flac", "Aimer", "Walpurgis", "Wonderland")
	seedReviewHubAvatarCandidate(t, db, avArtist, "replacement", "")
	avFailArtist, _ := seedReviewHubTrack(t, store, db, libID, "evan/01.flac", "Evan Call", "Frieren OST", "Journey")
	seedReviewHubAvatarCandidate(t, db, avFailArtist, "audit_review", "failed")

	// 5) Ring 1: Pending Chinese alias
	aliasArtist, _ := seedReviewHubTrack(t, store, db, libID, "lh/01.flac", "Linked Horizon", "Shingeki", "Guren")
	seedReviewHubAliasCandidate(t, db, aliasArtist, "联结地平线")

	// 6) Unified undo history: 1 applied AI decision + 1 image audit action
	if _, err := store.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetAlbumSubject, TargetID: albumID2,
		Action: storage.AIActionAutoConfirm, Confidence: 98, Reason: "AI 高置信自动绑定", Applied: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_image_audit_actions(run_id, artist_id, action, issue_type, confidence, reason, model, prev_cache_json) VALUES (0, ?, 'replaced', 'low_quality', 95, '高清人像自动替换', 'test', '{}')`, avArtist); err != nil {
		t.Fatal(err)
	}

	// 7) Ring 2: Acquisition ATTENTION task (RG remains unready -> tests fallback + ATTENTION together)
	if _, err := db.ExecContext(ctx, `INSERT INTO acquisition_tasks(public_id, idempotency_key, target_kind, target_key, rgid, title, artist, kind, torrent_title, torrent_size, download_ref, state, attention_reason) VALUES ('11111111-1111-1111-1111-111111111111', 'idem-hub-1', 'rg', 'rg:22222222-2222-2222-2222-222222222222', '22222222-2222-2222-2222-222222222222', 'Walpurgis', 'Aimer', 'Album', 'Aimer.flac', 100, 'ref', 'ATTENTION', 'library_timeout')`); err != nil {
		t.Fatal(err)
	}

	// 8) Ring 3: Unreferenced protected work + missing audio file
	if _, err := store.CreateWork(ctx, storage.WorkInput{Title: "Orphan Protected Work", Type: "anime"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE audio_files SET status='missing' WHERE relative_path='lh/01.flac'`); err != nil {
		t.Fatal(err)
	}

	body := getAdmin(t, handler, cookie, "/admin/review")
	for _, want := range []string{
		"核心待审 7 项",
		"快捷减负与 AI 预审",
		`action="/admin/matches/credits/apply-high-confidence"`,
		`name="returnTo" value="/admin/review"`,
		"AI 与批处理最近自动记录",
		"Walpurgis",
		"高清人像自动替换",
		`/admin/matches/images/audit-actions/`,
		`/admin/ai-review/decisions/`,
		`/admin/work-review?tab=albums&amp;ai=recommended`,
		`/admin/work-review?tab=tracks&amp;ai=reject`,
		`/admin/matches?tab=identity&amp;ai=conflict`,
		`/admin/matches?tab=identity&amp;ai=accept`,
		`/admin/matches?tab=avatars&amp;filter=replacement`,
		`/admin/matches?tab=avatars&amp;filter=failed`,
		"Aimer - Walpurgis",
		"发行组身份尚未就绪",
		`id="review-hub-ops"`,
		"2 类提醒",
		"受保护但无引用作品（1 部）",
		`/admin/works#unreferenced-works`,
		"缺失音频文件（1 个）",
		`/admin/library/missing`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/admin/review missing %q", want)
		}
	}

	// Cross-links on /admin/works and /admin/enrichment
	worksBody := getAdmin(t, handler, cookie, "/admin/works")
	if !strings.Contains(worksBody, `id="unreferenced-works"`) || !strings.Contains(worksBody, `href="/admin/review"`) {
		t.Errorf("/admin/works missing #unreferenced-works anchor or /admin/review cross-link")
	}
	enrichBody := getAdmin(t, handler, cookie, "/admin/enrichment")
	if !strings.Contains(enrichBody, `href="/admin/review"`) || !strings.Contains(enrichBody, `href="/admin/work-review"`) {
		t.Errorf("/admin/enrichment missing /admin/review cross-link or /admin/work-review link")
	}
}

func TestMatchReviewURLFilterPresets(t *testing.T) {
	app, store, _ := setupTestApp(t)
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)
	cookie := loginCookie(t, app)
	handler := app.Handler()

	a1, _ := seedReviewHubTrack(t, store, db, libID, "fp/01.flac", "FilterPresetArtist", "FP Alb", "FP Trk")
	seedReviewHubAvatarCandidate(t, db, a1, "replacement", "")
	a2, _ := seedReviewHubTrack(t, store, db, libID, "fp/02.flac", "FilterAuditArtist", "FP Alb 2", "FP Trk 2")
	seedReviewHubAvatarCandidate(t, db, a2, "audit_review", "failed")

	// Valid identity ?ai=conflict preset
	body := getAdmin(t, handler, cookie, "/admin/matches?tab=identity&ai=conflict")
	if !strings.Contains(body, `data-initial-ai-filter="conflict"`) {
		t.Errorf("expected data-initial-ai-filter=\"conflict\"")
	}

	// Invalid ?ai=bogus gracefully falls back to all
	body = getAdmin(t, handler, cookie, "/admin/matches?tab=identity&ai=bogus")
	if !strings.Contains(body, `data-initial-ai-filter="all"`) {
		t.Errorf("invalid ai param must fall back to all")
	}

	// Valid avatars ?filter=replacement preset hides non-matching audit_review card in SSR first frame!
	body = getAdmin(t, handler, cookie, "/admin/matches?tab=avatars&filter=replacement")
	if !strings.Contains(body, `data-initial-avatar-filter="replacement"`) {
		t.Errorf("expected data-initial-avatar-filter=\"replacement\"")
	}
	if !strings.Contains(body, `class="match-chip active" data-avatar-filter="replacement"`) {
		t.Errorf("expected replacement chip to have active class in SSR")
	}
	if !strings.Contains(body, `data-artist-name="FilterAuditArtist"`) || !strings.Contains(body, `data-artist-name="FilterAuditArtist" data-candidate-kind="audit_review" data-search-state="failed" data-base-search-state="failed" data-base-search-note="" hidden>`) {
		t.Errorf("non-matching avatar card must carry hidden attribute in SSR first frame")
	}

	// Invalid ?filter=unknown gracefully falls back to all
	body = getAdmin(t, handler, cookie, "/admin/matches?tab=avatars&filter=unknown")
	if !strings.Contains(body, `data-initial-avatar-filter="all"`) {
		t.Errorf("invalid filter param must fall back to all")
	}
}

func TestReviewHubQuickWinAndRevertPOSTFlows(t *testing.T) {
	app, store, _ := setupTestApp(t)
	ctx := context.Background()
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)
	cookie := loginCookie(t, app)
	handler := app.Handler()

	// Extract CSRF token from /admin/review
	hubHTML := getAdmin(t, handler, cookie, "/admin/review")
	csrfMarker := `name="csrf-token" content="`
	idx := strings.Index(hubHTML, csrfMarker)
	if idx < 0 {
		t.Fatal("csrf meta tag missing")
	}
	rest := hubHTML[idx+len(csrfMarker):]
	csrf := rest[:strings.IndexByte(rest, '"')]

	// Seed a high-confidence composite split + an applied AI decision + an image audit action.
	compID, albID := seedReviewHubTrack(t, store, db, libID, "post/01.flac", "Aimer feat. chelly", "Collab", "Song 1")
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_match_candidates(artist_id, source, external_id, display_name, mbid, score, evidence_json, payload_json, status) VALUES (?, 'musicbrainz', 'mbid-c', 'Aimer', 'mbid-c', 70, '[]', '{}', 'candidate')`, compID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetCreditSplit, TargetID: compID,
		Action: storage.AIActionRecommendAccept, Confidence: 96, Reason: "feat 拆分",
		Payload: json.RawMessage(`{"isComposite":true,"parts":["Aimer","chelly"]}`),
	}); err != nil {
		t.Fatal(err)
	}
	decID, err := store.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetAlbumSubject, TargetID: albID,
		Action: storage.AIActionAutoConfirm, Confidence: 97, Reason: "自动确认", Applied: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	resAudit, err := db.ExecContext(ctx, `INSERT INTO artist_image_audit_actions(run_id, artist_id, action, issue_type, confidence, reason, model, prev_cache_json) VALUES (0, ?, 'cleared', 'garbage', 95, '清理垃圾图', 'test', '{}')`, compID)
	if err != nil {
		t.Fatal(err)
	}
	auditID, _ := resAudit.LastInsertId()

	post := func(path string, form string, withAuth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if withAuth {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1) Invalid CSRF on batch credit split is rejected (403) with zero mutation.
	if rec := post("/admin/matches/credits/apply-high-confidence", "csrfToken=bad&returnTo=%2Fadmin%2Freview", true); rec.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF status = %d, want 403", rec.Code)
	}
	beforeCounts, _ := store.PendingCoreReviewCounts(ctx)
	if beforeCounts.CreditSplits != 1 {
		t.Fatalf("bad CSRF mutated CreditSplits = %d, want 1", beforeCounts.CreditSplits)
	}

	// 2) External returnTo is rejected safely and falls back to default path.
	rec := post("/admin/matches/converge-conflicts", "csrfToken="+csrf+"&returnTo=https%3A%2F%2Fevil.example%2Fphish", true)
	if rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "evil.example") {
		t.Fatalf("external returnTo redirect = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// 3) Valid POST to converge-conflicts with returnTo=/admin/review redirects cleanly back to /admin/review.
	rec = post("/admin/matches/converge-conflicts", "csrfToken="+csrf+"&returnTo=%2Fadmin%2Freview", true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/review?notice=") {
		t.Fatalf("converge returnTo=/admin/review -> %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// 4) Valid POST to batch high-confidence credit splits applies split, decrements count, and returns to /admin/review.
	rec = post("/admin/matches/credits/apply-high-confidence", "csrfToken="+csrf+"&returnTo=%2Fadmin%2Freview", true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/review?notice=") {
		t.Fatalf("batch split returnTo=/admin/review -> %d %q", rec.Code, rec.Header().Get("Location"))
	}
	afterCounts, _ := store.PendingCoreReviewCounts(ctx)
	if afterCounts.CreditSplits != 0 {
		t.Fatalf("CreditSplits after batch split = %d, want 0", afterCounts.CreditSplits)
	}

	// 5) AI review decision revert rejects invalid CSRF and redirects back to /admin/review on valid CSRF.
	decPath := "/admin/ai-review/decisions/" + itoa64(decID) + "/revert"
	if rec := post(decPath, "csrfToken=wrong&returnTo=%2Fadmin%2Freview", true); rec.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF revert decision status = %d, want 403", rec.Code)
	}
	rec = post(decPath, "csrfToken="+csrf+"&returnTo=%2Fadmin%2Freview", true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/review?notice=") {
		t.Fatalf("valid revert decision -> %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// 6) Artist image audit revert rejects invalid CSRF and redirects back to /admin/review on valid CSRF.
	auditPath := "/admin/matches/images/audit-actions/" + itoa64(auditID) + "/revert"
	if rec := post(auditPath, "csrfToken=wrong&returnTo=%2Fadmin%2Freview", true); rec.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF revert audit status = %d, want 403", rec.Code)
	}
	rec = post(auditPath, "csrfToken="+csrf+"&returnTo=%2Fadmin%2Freview", true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/review?notice=") {
		t.Fatalf("valid revert audit -> %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// 7) AI pre-review start/pause/resume/cancel endpoints reject invalid CSRF, block external returnTo,
	// and redirect back to /admin/review with notice on valid CSRF.
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/admin/ai-review/run", "scope=works_all&"},
		{"/admin/ai-review/runs/999/pause", ""},
		{"/admin/ai-review/runs/999/resume", ""},
		{"/admin/ai-review/runs/999/cancel", ""},
	} {
		if rec := post(tc.path, tc.body+"csrfToken=invalid&returnTo=%2Fadmin%2Freview", true); rec.Code != http.StatusForbidden {
			t.Fatalf("%s bad CSRF = %d, want 403", tc.path, rec.Code)
		}
		if rec := post(tc.path, tc.body+"csrfToken="+csrf+"&returnTo=https%3A%2F%2Fevil.example", true); rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "evil.example") {
			t.Fatalf("%s external returnTo = %d %q", tc.path, rec.Code, rec.Header().Get("Location"))
		}
		if rec := post(tc.path, tc.body+"csrfToken="+csrf+"&returnTo=%2Fadmin%2Freview", true); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/review?notice=") {
			t.Fatalf("%s valid returnTo=/admin/review = %d %q", tc.path, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestReviewNextQueueRelayInZeroStates(t *testing.T) {
	app, store, _ := setupTestApp(t)
	db := openReviewTestDB(t, store)
	libID := ensureReviewTestLibrary(t, store)
	cookie := loginCookie(t, app)
	handler := app.Handler()

	// Unit check of Chrome.NextReviewQueueFor priority & exclusion
	ch := Chrome{ReviewCounts: storage.CoreReviewCounts{AlbumSubjects: 0, TrackSubjects: 2, ArtistAliases: 1}}
	next := ch.NextReviewQueueFor("work-review:albums")
	if next == nil || next.Key != "work-review:tracks" || next.Count != 2 {
		t.Fatalf("NextReviewQueueFor(albums) = %+v, want tracks(2)", next)
	}
	next = ch.NextReviewQueueFor("work-review:tracks")
	if next == nil || next.Key != "artist-aliases" || next.Count != 1 {
		t.Fatalf("NextReviewQueueFor(tracks) = %+v, want artist-aliases(1)", next)
	}
	emptyChrome := Chrome{ReviewCounts: storage.CoreReviewCounts{ArtistAliases: 1}}
	if got := emptyChrome.NextReviewQueueFor("artist-aliases"); got != nil {
		t.Fatalf("NextReviewQueueFor only-self = %+v, want nil", got)
	}

	// Seed only a Chinese alias candidate; work-review & matches are empty -> should relay to artist-aliases!
	a1, _ := seedReviewHubTrack(t, store, db, libID, "relay/01.flac", "RelayAliasArtist", "Relay Alb", "Relay Trk")
	seedReviewHubAliasCandidate(t, db, a1, "接力测试")

	workBody := getAdmin(t, handler, cookie, "/admin/work-review?tab=albums")
	if !strings.Contains(workBody, `当前队列已清空，还有 1 项核心待审`) || !strings.Contains(workBody, `data-review-next-queue="artist-aliases"`) || !strings.Contains(workBody, `下一待审队列：中文别名补全 (1)`) || !strings.Contains(workBody, `href="/admin/review"`) {
		t.Errorf("work-review zero-state missing relay hint or link to artist-aliases")
	}

	matchBody := getAdmin(t, handler, cookie, "/admin/matches?tab=identity")
	if !strings.Contains(matchBody, `data-review-next-queue="artist-aliases"`) {
		t.Errorf("matches identity zero-state missing relay to artist-aliases")
	}

	// When filtering by q, identity zero-state should NOT show misleading next-queue relay.
	filteredMatch := getAdmin(t, handler, cookie, "/admin/matches?tab=identity&q=nonexistent")
	idStart := strings.Index(filteredMatch, `id="match-panel-identity"`)
	idEnd := strings.Index(filteredMatch, `id="match-panel-credits"`)
	if idStart >= 0 && idEnd > idStart && strings.Contains(filteredMatch[idStart:idEnd], `data-review-relay`) {
		t.Errorf("filtered identity zero-state must not render relay actions")
	}

	// Empty all queues -> artist-aliases zero-state shows all-clear link back to /admin/review.
	if _, err := db.ExecContext(context.Background(), `DELETE FROM artist_alias_candidates`); err != nil {
		t.Fatal(err)
	}
	aliasBody := getAdmin(t, handler, cookie, "/admin/artist-aliases")
	if !strings.Contains(aliasBody, "已全部清零 · 返回待审总览") || !strings.Contains(aliasBody, `href="/admin/review"`) {
		t.Errorf("artist-aliases all-clear zero-state missing return to /admin/review")
	}
}
