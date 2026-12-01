package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/enrichment"
	"github.com/lux032/032music-server/internal/storage"
)

type enrichmentRunRequest struct {
	Scope    string `json:"scope"`
	TargetID int64  `json:"targetId"`
	Force    bool   `json:"force"`
}

type enrichmentWorkReview struct {
	Work       storage.Work
	Candidates []storage.WorkMatchCandidate
	AI         *aiDecisionView
}

func (w enrichmentWorkReview) AIRecommendedCandidate() *storage.WorkMatchCandidate {
	if w.AI == nil || w.AI.SelectedCandidateID <= 0 {
		return nil
	}
	for i := range w.Candidates {
		if w.Candidates[i].ID == w.AI.SelectedCandidateID {
			return &w.Candidates[i]
		}
	}
	return nil
}

type enrichmentArtistReview struct {
	Artist     storage.Artist
	Candidates []storage.ArtistRelationCandidate
}

var errAlbumCandidateConflict = errors.New("没有可写入的作品关联：该条目可能已被拒绝、抑制，或存在作品身份冲突")
var errTrackCandidateConflict = errors.New("track subject candidate conflict")

type enrichmentPageData struct {
	ActiveRun *enrichmentRunView
	LastRun   *enrichmentRunView
	History   []enrichmentRunView
	// 历史分页（GET server 控制，1 起页码；HistoryTotal 为真实总数）。
	HistoryPage  int
	HistoryTotal int
	HistoryLimit int
	Chrome
	Notice             string
	Runs               []storage.EnrichmentRun
	Artists            []enrichmentArtistReview
	PendingArtistCount int
	TotalPendingCount  int
	AlbumCount         int
	TrackCount         int
	WorkCount          int
	// 批次 8 C1：作品海报缓存状态；PosterTotal<0 表示统计不可用（无管理器）。
	PosterCached           int
	PosterTotal            int
	WorkPosterFailureCount int
	PosterBackfillRunning  bool
	PosterLast             *enrichment.PosterBackfillResult
}

// workReviewCtx 是候选卡片子模板需要的页面级上下文（CSRF、当前分组与过滤）。
type workReviewCtx struct {
	CSRFToken string
	Group     string
	AlbumID   int64
}

type albumCandCard struct {
	Ctx  workReviewCtx
	Cand storage.AlbumSubjectCandidate
	AI   *aiDecisionView
}

func (c albumCandCard) IsAIRecCandidate() bool {
	return c.AI != nil && c.AI.SelectedCandidateID == c.Cand.ID && c.AI.Action == storage.AIActionRecommendAccept
}

func (c albumCandCard) IsWorkChecked(subjectID int64) bool {
	if c.AI == nil || c.AI.SelectedCandidateID != c.Cand.ID || len(c.AI.SelectedWorks) == 0 {
		return true
	}
	return c.AI.SelectedWorks[subjectID]
}

func (c albumCandCard) HasAIPick() bool {
	return c.IsAIRecCandidate() && len(c.AI.SelectedWorks) > 0
}

func (c albumCandCard) IsWorkAIPicked(subjectID int64) bool {
	return c.HasAIPick() && c.AI.SelectedWorks[subjectID]
}

func (c albumCandCard) AIWorkNames() string {
	if !c.HasAIPick() {
		return ""
	}
	var names []string
	for _, t := range c.Cand.Tieups {
		if c.AI.SelectedWorks[t.SubjectID] {
			names = append(names, "《"+t.Title+"》")
		}
	}
	return strings.Join(names, "、")
}

type trackCandCard struct {
	Ctx  workReviewCtx
	Cand storage.TrackSubjectCandidate
	AI   *aiDecisionView
}

func (c trackCandCard) IsAIRecCandidate() bool {
	return c.AI != nil && c.AI.SelectedCandidateID == c.Cand.ID && c.AI.Action == storage.AIActionRecommendAccept
}

func (c trackCandCard) IsWorkChecked(subjectID int64) bool {
	if c.AI == nil || c.AI.SelectedCandidateID != c.Cand.ID || len(c.AI.SelectedWorks) == 0 {
		return true
	}
	return c.AI.SelectedWorks[subjectID]
}

func (c trackCandCard) EffectiveRole(subjectID int64, orig string) string {
	if c.AI != nil && c.AI.SelectedCandidateID == c.Cand.ID {
		if r := c.AI.SelectedRoles[subjectID]; r != "" {
			return r
		}
	}
	return orig
}

func (c trackCandCard) HasAIPick() bool {
	return c.IsAIRecCandidate() && len(c.AI.SelectedWorks) > 0
}

func (c trackCandCard) IsWorkAIPicked(subjectID int64) bool {
	return c.HasAIPick() && c.AI.SelectedWorks[subjectID]
}

func (c trackCandCard) AIWorkSummary() string {
	if !c.HasAIPick() {
		return ""
	}
	var parts []string
	for _, t := range c.Cand.Tieups {
		if c.AI.SelectedWorks[t.SubjectID] {
			role := c.EffectiveRole(t.SubjectID, t.Role)
			parts = append(parts, "《"+t.Title+"》("+workRoleShortLabel(role)+")")
		}
	}
	return strings.Join(parts, "、")
}

type workReviewAlbumGroup struct {
	AlbumID    int64
	AlbumTitle string
	Artist     string
	Year       int
	TrackCount int
	ArtworkURL string
	AlbumCards []albumCandCard
	TrackCards []trackCandCard
}

type workReviewWorkGroup struct {
	WorkTitle  string
	WorkType   string
	AlbumCards []albumCandCard
	TrackCards []trackCandCard
}

type workReviewPageData struct {
	Chrome
	ActiveTab             string // "albums" | "tracks" | "works" | "series"
	Group                 string // "album" | "work"
	AlbumID               int64  // optional filter
	Notice                string
	ConflictWork          *storage.Work
	AlbumSubjectCount     int
	TrackSubjectCount     int
	WorkCandidateCount    int
	SeriesSuggestionCount int
	TotalPendingCount     int
	AlbumSubjects         []storage.AlbumSubjectCandidate
	TrackSubjects         []storage.TrackSubjectCandidate
	WorkReviews           []enrichmentWorkReview
	AlbumGroups           []workReviewAlbumGroup
	WorkGroups            []workReviewWorkGroup
	// 系列建议 Tab（D54）：与作品对齐 Tab 相同，不支持分组切换与 albumId 过滤。
	SeriesGroups    []seriesSuggestionGroup
	SeriesCards     []seriesSuggestionCard
	SeriesTruncated bool // 建议超过 200 条：仅显示前 200 条
	// 批量审核栏（Issue #3）：BatchTotal 是本页可勾选的卡片数，为 0 时不显示。
	BatchTotal    int
	BatchReturnTo string
	// AI 初审与存量清理状态
	AIConfigured    bool
	AIReviewEnabled bool
	ActiveAIRun     *storage.AIReviewRun
	LastAIRun       *storage.AIReviewRun
	AIRunHistory    []aiReviewRunView
	AIFilter        string
	AIApplied       []storage.AIReviewAppliedItem
	AlbumAIMap      map[int64]*aiDecisionView
	TrackAIMap      map[int64]*aiDecisionView
}

func (data *workReviewPageData) buildGroups() {
	ctx := workReviewCtx{CSRFToken: data.CSRFToken, Group: data.Group, AlbumID: data.AlbumID}
	wrapAlbum := func(c storage.AlbumSubjectCandidate) albumCandCard {
		return albumCandCard{Ctx: ctx, Cand: c, AI: data.AlbumAIMap[c.AlbumID]}
	}
	wrapTrack := func(c storage.TrackSubjectCandidate) trackCandCard {
		return trackCandCard{Ctx: ctx, Cand: c, AI: data.TrackAIMap[c.TrackID]}
	}
	if data.Group == "work" {
		workMap := map[string]*workReviewWorkGroup{}
		var order []string
		for _, c := range data.AlbumSubjects {
			title := c.AlbumTitle
			typ := "album"
			if len(c.Tieups) > 0 {
				title = c.Tieups[0].Title
				typ = c.Tieups[0].Type
			}
			g, ok := workMap[title]
			if !ok {
				g = &workReviewWorkGroup{WorkTitle: title, WorkType: typ}
				workMap[title] = g
				order = append(order, title)
			}
			g.AlbumCards = append(g.AlbumCards, wrapAlbum(c))
		}
		for _, c := range data.TrackSubjects {
			title := c.TrackTitle
			typ := "track"
			if len(c.Tieups) > 0 {
				title = c.Tieups[0].Title
				typ = c.Tieups[0].Type
			}
			g, ok := workMap[title]
			if !ok {
				g = &workReviewWorkGroup{WorkTitle: title, WorkType: typ}
				workMap[title] = g
				order = append(order, title)
			}
			g.TrackCards = append(g.TrackCards, wrapTrack(c))
		}
		data.WorkGroups = make([]workReviewWorkGroup, 0, len(order))
		for _, name := range order {
			data.WorkGroups = append(data.WorkGroups, *workMap[name])
		}
		// 不原地修改排序用的 slice：先复制再排序。
		sortedAlbums := append([]storage.AlbumSubjectCandidate(nil), data.AlbumSubjects...)
		sort.Slice(sortedAlbums, func(i, j int) bool {
			ti, tj := sortedAlbums[i].AlbumTitle, sortedAlbums[j].AlbumTitle
			if len(sortedAlbums[i].Tieups) > 0 {
				ti = sortedAlbums[i].Tieups[0].Title
			}
			if len(sortedAlbums[j].Tieups) > 0 {
				tj = sortedAlbums[j].Tieups[0].Title
			}
			return ti < tj
		})
		data.AlbumSubjects = sortedAlbums
		sortedTracks := append([]storage.TrackSubjectCandidate(nil), data.TrackSubjects...)
		sort.Slice(sortedTracks, func(i, j int) bool {
			ti, tj := sortedTracks[i].TrackTitle, sortedTracks[j].TrackTitle
			if len(sortedTracks[i].Tieups) > 0 {
				ti = sortedTracks[i].Tieups[0].Title
			}
			if len(sortedTracks[j].Tieups) > 0 {
				tj = sortedTracks[j].Tieups[0].Title
			}
			return ti < tj
		})
		data.TrackSubjects = sortedTracks
		return
	}

	albumMap := map[int64]*workReviewAlbumGroup{}
	var albumOrder []int64
	for _, c := range data.AlbumSubjects {
		g, ok := albumMap[c.AlbumID]
		if !ok {
			g = &workReviewAlbumGroup{
				AlbumID:    c.AlbumID,
				AlbumTitle: c.AlbumTitle,
				Artist:     c.AlbumArtist,
				Year:       c.AlbumYear,
				TrackCount: c.AlbumTrackCount,
				ArtworkURL: c.AlbumArtworkURL,
			}
			albumMap[c.AlbumID] = g
			albumOrder = append(albumOrder, c.AlbumID)
		}
		g.AlbumCards = append(g.AlbumCards, wrapAlbum(c))
	}
	for _, c := range data.TrackSubjects {
		g, ok := albumMap[c.AlbumID]
		if !ok {
			g = &workReviewAlbumGroup{
				AlbumID:    c.AlbumID,
				AlbumTitle: c.AlbumTitle,
				Artist:     c.TrackArtist,
				ArtworkURL: c.AlbumArtworkURL,
			}
			albumMap[c.AlbumID] = g
			albumOrder = append(albumOrder, c.AlbumID)
		}
		g.TrackCards = append(g.TrackCards, wrapTrack(c))
	}
	data.AlbumGroups = make([]workReviewAlbumGroup, 0, len(albumOrder))
	for _, id := range albumOrder {
		data.AlbumGroups = append(data.AlbumGroups, *albumMap[id])
	}
}

func normalizeEnrichmentRequest(value enrichmentRunRequest) (enrichmentRunRequest, error) {
	value.Scope = strings.ToLower(strings.TrimSpace(value.Scope))
	if value.Scope == "" {
		value.Scope = "all"
	}
	switch value.Scope {
	case "all", "albums", "tracks", "works":
		value.TargetID = 0
	case "work", "album":
		if value.TargetID <= 0 {
			return value, fmt.Errorf("targetId is required for %s scope", value.Scope)
		}
	default:
		return value, fmt.Errorf("unsupported enrichment scope %q", value.Scope)
	}
	return value, nil
}

func (a *App) startEnrichmentRunRequest(ctx context.Context, request enrichmentRunRequest) (storage.EnrichmentRun, error) {
	if a.startEnrichment != nil {
		return a.startEnrichment(ctx, request)
	}
	if a.enrichment == nil {
		return storage.EnrichmentRun{}, errors.New("enrichment manager is unavailable")
	}
	return a.enrichment.StartRun(ctx, enrichment.RunRequest{Scope: request.Scope, TargetID: request.TargetID, Force: request.Force})
}

func (a *App) handleAPIStartEnrichment(w http.ResponseWriter, r *http.Request) {
	var request enrichmentRunRequest
	if !decode(w, r, &request) {
		return
	}
	request, err := normalizeEnrichmentRequest(request)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_enrichment_request", err.Error())
		return
	}
	run, err := a.startEnrichmentRunRequest(r.Context(), request)
	if err != nil {
		writeAPIError(w, http.StatusConflict, "enrichment_not_started", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, run)
}

func (a *App) handleAPICancelEnrichment(w http.ResponseWriter, r *http.Request) {
	id := parseInt64(r.PathValue("id"))
	run, err := a.store.EnrichmentRun(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "Enrichment run not found.")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "query_failed", err.Error())
		return
	}
	if run.Status != "running" || a.enrichment == nil {
		writeAPIError(w, http.StatusConflict, "run_not_active", "Enrichment run is not active.")
		return
	}
	if err = a.enrichment.CancelRun(id); err != nil {
		writeAPIError(w, http.StatusConflict, "run_not_active", "Enrichment run is not active.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handleAPIEnrichmentRuns(w http.ResponseWriter, r *http.Request) {
	limit, offset := pageValues(r)
	values, err := a.store.ListEnrichmentRuns(r.Context(), limit, offset)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "query_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": values})
}

func (a *App) handleAPIEnrichmentRun(w http.ResponseWriter, r *http.Request) {
	value, err := a.store.EnrichmentRun(r.Context(), parseInt64(r.PathValue("id")))
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "Enrichment run not found.")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "query_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, value)
}

func (a *App) handleAPIWorkEnrichmentCandidates(w http.ResponseWriter, r *http.Request) {
	values, err := a.store.WorkMatchCandidates(r.Context(), parseInt64(r.PathValue("workId")))
	apiResult(w, values, err)
}

func (a *App) handleAPIWorkCandidateDecision(w http.ResponseWriter, r *http.Request, status string) {
	workID := parseInt64(r.PathValue("workId"))
	candidateID := parseInt64(r.PathValue("candidateId"))
	var err error
	if status == "confirmed" {
		err = a.store.ConfirmWorkMatchCandidate(r.Context(), workID, candidateID, 0)
		if err == nil {
			a.queueWorkPoster(workID)
		}
	} else {
		err = a.store.SetWorkMatchCandidateStatus(r.Context(), workID, candidateID, status)
	}
	writeDecisionResult(w, err)
}

func (a *App) handleAPIArtistRelationCandidates(w http.ResponseWriter, r *http.Request) {
	values, err := a.store.ArtistRelationCandidates(r.Context(), parseInt64(r.PathValue("artistId")))
	apiResult(w, values, err)
}

func (a *App) handleAPIArtistRelationDecision(w http.ResponseWriter, r *http.Request, status string) {
	err := a.store.SetArtistRelationCandidateStatus(r.Context(), parseInt64(r.PathValue("artistId")), parseInt64(r.PathValue("candidateId")), status)
	writeDecisionResult(w, err)
}

func writeDecisionResult(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "Candidate not found.")
		return
	}
	var conflict *storage.WorkExternalIDConflictError
	if errors.As(err, &conflict) {
		writeAPIError(w, http.StatusConflict, "external_id_conflict", conflict.Error())
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "decision_failed", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) enrichmentReviews(ctx context.Context) ([]enrichmentWorkReview, []enrichmentArtistReview, int, int, error) {
	workIDs, workCount, err := a.store.PendingWorkReviewIDs(ctx)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	var pendingWorks map[int64][]storage.WorkMatchCandidate
	if len(workIDs) > 0 {
		if pendingWorks, err = a.store.PendingWorkMatchCandidates(ctx, workIDs...); err != nil {
			return nil, nil, 0, 0, err
		}
	}
	works, err := a.store.WorksByIDs(ctx, workIDs)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	workReviews := make([]enrichmentWorkReview, 0, len(works))
	for _, work := range works {
		workReviews = append(workReviews, enrichmentWorkReview{Work: work, Candidates: pendingWorks[work.ID]})
	}
	artistIDs, artistCount, err := a.store.PendingArtistReviewIDs(ctx)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	var pendingRelations map[int64][]storage.ArtistRelationCandidate
	if len(artistIDs) > 0 {
		if pendingRelations, err = a.store.PendingArtistRelationCandidates(ctx, artistIDs...); err != nil {
			return nil, nil, 0, 0, err
		}
	}
	artists, err := a.store.ArtistsByIDs(ctx, artistIDs)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	artistReviews := make([]enrichmentArtistReview, 0, len(artists))
	for _, artist := range artists {
		artistReviews = append(artistReviews, enrichmentArtistReview{Artist: artist, Candidates: pendingRelations[artist.ID]})
	}
	return workReviews, artistReviews, workCount, artistCount, nil
}

func (a *App) handleAdminEnrichment(w http.ResponseWriter, r *http.Request) {
	session, _ := a.sessions.get(r)
	data := enrichmentPageData{Chrome: a.chromeFor(r.Context(), session, "enrichment"), Notice: r.URL.Query().Get("notice"), PosterTotal: -1}
	// 活动任务置顶：直接查未完成的 durable run，不受历史分页影响。
	if active, err := a.store.UnfinishedDurableEnrichmentRun(r.Context()); err == nil {
		view := enrichmentRunDTO(active)
		data.ActiveRun = &view
	} else if !errors.Is(err, sql.ErrNoRows) {
		a.logger.Error("enrichment active run", "error", err)
	}
	data.HistoryPage, data.HistoryLimit = runsPageNumber(r), 10
	offset := (data.HistoryPage - 1) * data.HistoryLimit
	if durableRuns, total, err := a.store.ListDurableEnrichmentRuns(r.Context(), data.HistoryLimit, offset); err == nil {
		data.HistoryTotal = total
		for _, run := range durableRuns {
			data.Runs = append(data.Runs, run.EnrichmentRun)
			if data.ActiveRun != nil && run.ID == data.ActiveRun.ID {
				continue
			}
			view := enrichmentRunDTO(run)
			// “最近任务”只在第一页从页内取；其余页走独立最新查询（见下）。
			if data.HistoryPage == 1 && data.LastRun == nil && run.Status != "running" && run.Status != "paused" && run.Status != "queued" {
				cp := view
				data.LastRun = &cp
			}
			data.History = append(data.History, view)
		}
	} else {
		a.logger.Error("enrichment run history", "error", err)
	}
	// 第一页没有终态任务，或在其他历史页：单独取最近一次终态任务。
	if data.LastRun == nil {
		if latest, _, err := a.store.ListDurableEnrichmentRuns(r.Context(), 5, 0); err == nil {
			for _, run := range latest {
				if run.Status == "running" || run.Status == "paused" || run.Status == "queued" {
					continue
				}
				view := enrichmentRunDTO(run)
				data.LastRun = &view
				break
			}
		}
	}

	albumCount, trackCount, workCount, seriesCount, _ := a.store.PendingWorkReviewCounts(r.Context())
	data.AlbumCount = albumCount
	data.TrackCount = trackCount
	data.WorkCount = workCount
	data.TotalPendingCount = albumCount + trackCount + workCount + seriesCount
	// 批次 8 C1：海报缓存状态只读本地文件，不访问网络。
	if a.enrichment != nil {
		if cached, total, err := a.enrichment.WorkPosterCacheStats(r.Context()); err == nil {
			data.PosterCached, data.PosterTotal = cached, total
		}
		if failCount, err := a.enrichment.CountWorkPosterFailures(r.Context()); err == nil {
			data.WorkPosterFailureCount = failCount
		}
		data.PosterBackfillRunning = a.enrichment.PosterBackfillRunning()
		data.PosterLast = a.enrichment.LastPosterBackfill()
	} else if failCount, err := a.store.CountWorkPosterFailures(r.Context()); err == nil {
		data.WorkPosterFailureCount = failCount
	}
	// D44：艺术家关系候选的审核保留在 /admin/enrichment，不迁到作品关联审核页。
	var reviewErr error
	_, data.Artists, _, data.PendingArtistCount, reviewErr = a.enrichmentReviews(r.Context())
	if reviewErr != nil {
		// 艺术家关系候选是该页的附属区块：查询失败记日志，页面其余部分照常渲染。
		a.logger.Error("enrichment artist reviews", "error", reviewErr)
	}
	a.render(w, http.StatusOK, "enrichment-jobs.html", data)
}

// handleWorkPosterBackfill 手动触发一次缺失海报补全（批次 8 C1）。
func (a *App) handleWorkPosterBackfill(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if a.enrichment == nil {
		redirectWithNotice(w, r, "/admin/enrichment", "增强管理器不可用")
		return
	}
	// L3：手动按钮忽略失败记录，强制重试全部缺失海报。
	if a.enrichment.RetryWorkPosterBackfill() {
		redirectWithNotice(w, r, "/admin/enrichment", "已开始补全缺失的作品海报")
	} else {
		redirectWithNotice(w, r, "/admin/enrichment", "正在补全作品海报，无需重复启动")
	}
}

func (a *App) handleAdminWorkReview(w http.ResponseWriter, r *http.Request) {
	session, _ := a.sessions.get(r)
	tab := r.URL.Query().Get("tab")
	if tab != "tracks" && tab != "works" && tab != "series" {
		tab = "albums"
	}
	group := r.URL.Query().Get("group")
	if group != "work" {
		group = "album"
	}
	albumID := parseInt64(r.URL.Query().Get("albumId"))
	aiFilter := r.URL.Query().Get("ai")
	switch aiFilter {
	case "recommended", "reject", "uncertain":
	default:
		aiFilter = "all"
	}

	data := workReviewPageData{
		Chrome:    a.chromeFor(r.Context(), session, "work-review"),
		ActiveTab: tab,
		Group:     group,
		AlbumID:   albumID,
		Notice:    r.URL.Query().Get("notice"),
		AIFilter:  aiFilter,
	}
	workAIScopes := []string{"works_all", "albums", "tracks", "works", "series"}
	data.AIConfigured, data.AIReviewEnabled, data.ActiveAIRun, data.LastAIRun = a.aiReviewMeta(r.Context(), workAIScopes)
	if aiRuns, aiErr := a.store.ListAIReviewRuns(r.Context(), workAIScopes, 10); aiErr == nil {
		for _, run := range aiRuns {
			if data.ActiveAIRun != nil && run.ID == data.ActiveAIRun.ID {
				continue
			}
			data.AIRunHistory = append(data.AIRunHistory, aiReviewRunViewFrom(run))
		}
	} else {
		a.logger.Error("work review ai history", "error", aiErr)
	}
	if applied, err := a.store.RecentAIAppliedDecisions(r.Context(), []string{storage.AITargetAlbumSubject, storage.AITargetTrackSubject, storage.AITargetWorkMatch, storage.AITargetSeriesSuggestion}, 30); err == nil {
		data.AIApplied = applied
	}
	matchAIFilter := func(ai *aiDecisionView) bool {
		switch aiFilter {
		case "recommended":
			return ai != nil && ai.Action == storage.AIActionRecommendAccept
		case "reject":
			return ai != nil && ai.Action == storage.AIActionRecommendReject
		case "uncertain":
			return ai == nil || ai.Action == storage.AIActionUncertain
		default:
			return true
		}
	}
	loadAIMap := func(kind string, ids []int64) map[int64]*aiDecisionView {
		res := map[int64]*aiDecisionView{}
		if len(ids) == 0 {
			return res
		}
		raw, err := a.store.AIReviewDecisionsForTargets(r.Context(), kind, ids)
		if err != nil {
			a.logger.Error("load ai decisions", "kind", kind, "error", err)
			return res
		}
		for id, d := range raw {
			res[id] = buildAIDecisionView(d)
		}
		return res
	}
	if conflictID := parseInt64(r.URL.Query().Get("conflictWorkId")); conflictID > 0 {
		if conflict, conflictErr := a.store.WorkByID(r.Context(), conflictID); conflictErr == nil {
			data.ConflictWork = &conflict
		}
	}

	var err error
	var seriesCount int
	data.AlbumSubjectCount, data.TrackSubjectCount, data.WorkCandidateCount, seriesCount, err = a.store.PendingWorkReviewCounts(r.Context())
	if err != nil {
		a.logger.Error("work review counts", "error", err)
		http.Error(w, "work review unavailable", http.StatusInternalServerError)
		return
	}
	data.SeriesSuggestionCount = seriesCount
	// L5：TotalPendingCount 与导航角标同口径，始终是全局总数；带 albumId
	// 过滤时只把专辑/曲目两个 Tab 的计数覆盖为过滤后的数量（M3），总数
	// 不随之缩小（该字段当前不渲染在页面上，导航角标由 chromeFor 单独按
	// 全局口径计算）。
	data.TotalPendingCount = data.AlbumSubjectCount + data.TrackSubjectCount + data.WorkCandidateCount + data.SeriesSuggestionCount
	if albumID > 0 {
		// M3：过滤状态下 Tab 计数显示过滤后的数量（专辑/曲目两个 Tab）。
		data.AlbumSubjectCount, data.TrackSubjectCount, err = a.store.PendingAlbumReviewCounts(r.Context(), albumID)
		if err != nil {
			a.logger.Error("work review album counts", "error", err)
			http.Error(w, "work review unavailable", http.StatusInternalServerError)
			return
		}
	}

	switch tab {
	case "albums":
		cands, err := a.store.PendingAlbumSubjectCandidates(r.Context(), albumID, 200)
		if err != nil {
			a.logger.Error("work review album candidates", "error", err)
			http.Error(w, "work review unavailable", http.StatusInternalServerError)
			return
		}
		ids := make([]int64, 0, len(cands))
		for _, c := range cands {
			ids = append(ids, c.AlbumID)
		}
		data.AlbumAIMap = loadAIMap(storage.AITargetAlbumSubject, ids)
		for _, c := range cands {
			if matchAIFilter(data.AlbumAIMap[c.AlbumID]) {
				data.AlbumSubjects = append(data.AlbumSubjects, c)
			}
		}
		data.buildGroups()
	case "tracks":
		cands, err := a.store.PendingTrackSubjectCandidates(r.Context(), albumID, 200)
		if err != nil {
			a.logger.Error("work review track candidates", "error", err)
			http.Error(w, "work review unavailable", http.StatusInternalServerError)
			return
		}
		ids := make([]int64, 0, len(cands))
		for _, c := range cands {
			ids = append(ids, c.TrackID)
		}
		data.TrackAIMap = loadAIMap(storage.AITargetTrackSubject, ids)
		for _, c := range cands {
			if matchAIFilter(data.TrackAIMap[c.TrackID]) {
				data.TrackSubjects = append(data.TrackSubjects, c)
			}
		}
		data.buildGroups()
	case "works":
		// 作品对齐候选与专辑无关，按专辑分组/过滤没有意义：忽略 group 与 albumId。
		var err error
		reviews, _, _, _, err := a.enrichmentReviews(r.Context())
		if err != nil {
			a.logger.Error("work review work candidates", "error", err)
			http.Error(w, "work review unavailable", http.StatusInternalServerError)
			return
		}
		ids := make([]int64, 0, len(reviews))
		for _, rv := range reviews {
			ids = append(ids, rv.Work.ID)
		}
		workAIMap := loadAIMap(storage.AITargetWorkMatch, ids)
		for _, rv := range reviews {
			rv.AI = workAIMap[rv.Work.ID]
			if matchAIFilter(rv.AI) {
				data.WorkReviews = append(data.WorkReviews, rv)
			}
		}
	case "series":
		// 系列建议（D54）：与作品对齐 Tab 相同，忽略 group 与 albumId。
		suggestions, err := a.store.PendingSeriesSuggestions(r.Context(), 200, 0)
		if err != nil {
			a.logger.Error("work review series suggestions", "error", err)
			http.Error(w, "work review unavailable", http.StatusInternalServerError)
			return
		}
		// L2：超过 200 条时提示“仅显示前 200 条”（角标计数与列表同口径）。
		data.SeriesTruncated = data.SeriesSuggestionCount > len(suggestions)
		ids := make([]int64, 0, len(suggestions))
		for _, sg := range suggestions {
			ids = append(ids, sg.ID)
		}
		seriesAIMap := loadAIMap(storage.AITargetSeriesSuggestion, ids)
		filteredSuggestions := make([]storage.SeriesSuggestion, 0, len(suggestions))
		for _, sg := range suggestions {
			if matchAIFilter(seriesAIMap[sg.ID]) {
				filteredSuggestions = append(filteredSuggestions, sg)
			}
		}
		data.SeriesGroups, data.SeriesCards = a.seriesSuggestionCards(data.CSRFToken, filteredSuggestions)
		for i := range data.SeriesGroups {
			for j := range data.SeriesGroups[i].Cards {
				data.SeriesGroups[i].Cards[j].AI = seriesAIMap[data.SeriesGroups[i].Cards[j].ID]
			}
		}
		for i := range data.SeriesCards {
			data.SeriesCards[i].AI = seriesAIMap[data.SeriesCards[i].ID]
		}
		data.BatchTotal = len(filteredSuggestions)
		data.BatchReturnTo = "/admin/work-review?tab=series"
	}
	switch tab {
	case "albums", "tracks":
		data.BatchTotal = len(data.AlbumSubjects) + len(data.TrackSubjects)
		data.BatchReturnTo = "/admin/work-review?tab=" + tab + "&group=" + group
		if albumID > 0 {
			data.BatchReturnTo += "&albumId=" + strconv.FormatInt(albumID, 10)
		}
	}

	a.render(w, http.StatusOK, "work-review.html", data)
}

// autoResumeNotice 是限流等待中的任务被重复启动时的固定中文提示。
func autoResumeNotice(waitingUntil string) string {
	if t, err := time.Parse(time.RFC3339Nano, waitingUntil); err == nil {
		return "任务正在等待限流恢复，将于 " + t.Local().Format("15:04:05") + " 自动继续"
	}
	return "任务正在等待限流恢复，到点后将自动继续"
}

func (a *App) handleAdminStartEnrichment(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	request, err := normalizeEnrichmentRequest(enrichmentRunRequest{Scope: r.FormValue("scope"), TargetID: parseInt64(r.FormValue("targetId")), Force: r.FormValue("force") != ""})
	if err != nil {
		a.logger.Warn("start enrichment run rejected", "error", err)
		redirectWithNotice(w, r, "/admin/enrichment", "启动参数无效，请检查任务范围与目标")
		return
	}
	if _, err = a.startEnrichmentRunRequest(r.Context(), request); err != nil {
		message := "操作失败，请检查任务状态后重试"
		if errors.Is(err, storage.ErrEnrichmentRunState) {
			// 双击或已有暂停任务是可预期的用户状态，不是系统错误。
			a.logger.Warn("start enrichment run conflict", "error", err)
			message = "已存在进行或暂停中的任务，请先恢复或取消该任务"
			if run, e := a.store.UnfinishedDurableEnrichmentRun(r.Context()); e == nil && storage.EnrichmentRunAutoResumeEligible(run) {
				message = autoResumeNotice(run.WaitingUntil)
			}
		} else {
			a.logger.Error("start enrichment run", "error", err)
		}
		redirectWithNotice(w, r, safeAdminReturnTo(r.FormValue("returnTo"), "/admin/enrichment"), message)
		return
	}
	redirectWithNotice(w, r, "/admin/enrichment", "元数据增强任务已启动")
}

func (a *App) handleAdminCancelEnrichment(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	message := "任务已停止"
	if a.enrichment == nil {
		message = "任务已结束或不存在"
	} else if err := a.enrichment.CancelRun(parseInt64(r.PathValue("id"))); errors.Is(err, enrichment.ErrRunNotActive) {
		message = "任务已结束或不存在"
	} else if err != nil {
		a.logger.Error("cancel enrichment run", "error", err)
		message = "停止任务失败，请稍后重试"
	}
	redirectWithNotice(w, r, safeAdminReturnTo(r.FormValue("returnTo"), "/admin/enrichment"), message)
}

func (a *App) handleAdminWorkCandidatesRejectAll(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	ids := make([]int64, 0, len(r.Form["candidateIds"]))
	for _, raw := range r.Form["candidateIds"] {
		ids = append(ids, parseInt64(raw))
	}
	count, err := a.store.RejectWorkMatchCandidates(r.Context(), parseInt64(r.PathValue("workId")), ids)
	message := fmt.Sprintf("已忽略当前 %d 个候选，保留本地作品及音乐关联；以后不会重新建议这些条目", count)
	if err != nil {
		message = err.Error()
	}
	redirectWithNotice(w, r, safeAdminReturnTo(r.FormValue("returnTo"), "/admin/work-review?tab=works"), message)
}

func (a *App) handleAdminWorkCandidateDecision(w http.ResponseWriter, r *http.Request, status string) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	workID := parseInt64(r.PathValue("workId"))
	candidateID := parseInt64(r.PathValue("candidateId"))
	var err error
	if status == "confirmed" {
		err = a.store.ConfirmWorkMatchCandidate(r.Context(), workID, candidateID, 0)
		if err == nil {
			a.queueWorkPoster(workID)
		}
	} else {
		err = a.store.SetWorkMatchCandidateStatus(r.Context(), workID, candidateID, status)
	}
	message := "作品候选已" + map[string]string{"confirmed": "确认", "rejected": "拒绝"}[status]
	if err != nil {
		message = err.Error()
	}
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), "/admin/work-review?tab=works")
	var conflict *storage.WorkExternalIDConflictError
	if errors.As(err, &conflict) {
		returnTo = adminURLWithParam(returnTo, "conflictWorkId", strconv.FormatInt(conflict.OwnerWorkID, 10))
	}
	redirectWithNotice(w, r, returnTo, message)
}

func (a *App) handleAdminArtistRelationDecision(w http.ResponseWriter, r *http.Request, status string) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	err := a.store.SetArtistRelationCandidateStatus(r.Context(), parseInt64(r.PathValue("artistId")), parseInt64(r.PathValue("candidateId")), status)
	message := "艺术家关系候选已" + map[string]string{"confirmed": "确认", "rejected": "拒绝"}[status]
	if err != nil {
		message = err.Error()
	}
	redirectWithNotice(w, r, safeAdminReturnTo(r.FormValue("returnTo"), "/admin/enrichment"), message)
}

// runsPageNumber parses the 1-based ?runsPage= history pagination parameter.
func runsPageNumber(r *http.Request) int {
	page, _ := strconv.Atoi(r.URL.Query().Get("runsPage"))
	if page < 1 {
		return 1
	}
	if page > 1000000 {
		return 1000000
	}
	return page
}

// runStatusLabel 是匹配与增强两个页面统一的任务状态中文映射。
func runStatusLabel(status string) string {
	switch status {
	case "running":
		return "进行中"
	case "paused":
		return "已暂停"
	case "completed":
		return "已完成"
	case "failed":
		return "已失败"
	case "cancelled":
		return "已停止"
	case "queued":
		return "排队中"
	default:
		return status
	}
}

// pauseReasonLabel 将持久化的暂停原因映射为可读中文。
func pauseReasonLabel(reason string) string {
	switch reason {
	case "manual":
		return "手动暂停"
	case "server_restart":
		return "服务重启中断"
	case "shutdown":
		return "服务关闭"
	case "rate_limit_count":
		return "同一对象连续限流"
	case "rate_limit_wait_budget":
		return "限流等待超出 30 分钟预算"
	case "rate_limit_exhausted":
		return "自动重试已用尽"
	case "storage_or_runtime_error":
		return "存储或运行错误"
	default:
		return reason
	}
}

// enrichmentScopeLabel 是增强任务范围的中文标签，force 由模板单独加徽标。
func enrichmentScopeLabel(run enrichmentRunView) string {
	base := ""
	switch run.Scope {
	case "all":
		base = "全部（专辑、曲目及作品）"
	case "albums":
		base = "动画专辑"
	case "tracks":
		base = "曲目"
	case "works":
		base = "作品对齐与系列"
	case "album":
		base = "单个专辑"
	case "work":
		base = "单个作品"
	default:
		base = run.Scope
	}
	if run.TargetID != 0 {
		base += " #" + strconv.FormatInt(run.TargetID, 10)
	}
	return base
}

// percentDone 计算进度百分比（total<=0 时为 0）。
func percentDone(processed, total int) int {
	if total <= 0 {
		return 0
	}
	value := processed * 100 / total
	if value > 100 {
		return 100
	}
	return value
}

// clockOf 将 RFC3339Nano 时间渲染为本地 HH:MM:SS；解析失败原样返回。
func clockOf(value string) string {
	if value == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return value
	}
	return parsed.Local().Format("15:04:05")
}

// runAutoResumes 报告暂停任务是否由限流自动恢复机制接管：只有限流原因
// 的暂停才允许页面宣称“将于某时刻自动继续”，手动暂停绝不能这样写。
func runAutoResumes(status, pauseReason string) bool {
	if status != "paused" {
		return false
	}
	switch pauseReason {
	case "rate_limit_count", "rate_limit_wait_budget", "server_restart":
		return true
	}
	return false
}

// waitSourceLabel 将内部限流来源键映射为可读中文标签（含按域名隔离的图片源）。
func waitSourceLabel(source string) string {
	s := strings.TrimSpace(source)
	if s == "" {
		return ""
	}
	if s == "artist image" {
		return "图片源"
	}
	if strings.HasPrefix(s, "artist image:") {
		if host := strings.TrimSpace(strings.TrimPrefix(s, "artist image:")); host != "" {
			return "图片源（" + host + "）"
		}
		return "图片源"
	}
	switch s {
	case "musicbrainz":
		return "MusicBrainz"
	case "lastfm":
		return "Last.fm"
	case "bangumi":
		return "Bangumi"
	case "deezer":
		return "Deezer"
	case "fanart":
		return "Fanart.tv"
	case "wikipedia":
		return "Wikipedia"
	case "wikidata":
		return "Wikidata"
	case "spotify":
		return "Spotify"
	case "ai":
		return "AI 模型服务"
	case "tavily":
		return "Tavily 联网"
	case "deepseek":
		return "DeepSeek 联网"
	case "websearch":
		return "联网搜索"
	case "work poster":
		return "作品海报"
	default:
		return s
	}
}

// waitUntilFuture 报告限流截止时间是否仍处于未来（活跃等待中）。
func waitUntilFuture(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	ts, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return false
	}
	return ts.After(time.Now())
}

// waitTotalLabel 将累计限流等待毫秒数渲染为可读时长。
func waitTotalLabel(ms int64) string {
	if ms <= 0 {
		return "0 秒"
	}
	seconds := ms / 1000
	if seconds >= 90 {
		return fmt.Sprintf("%d 分钟", (seconds+30)/60)
	}
	return fmt.Sprintf("%d 秒", seconds)
}

func enrichmentRunProgress(run storage.EnrichmentRun) int {
	if run.Total <= 0 {
		return 0
	}
	value := run.Processed * 100 / run.Total
	if value > 100 {
		return 100
	}
	return value
}

func enrichmentTargetLabel(run storage.EnrichmentRun) string {
	if run.TargetID == 0 {
		return run.Scope
	}
	return run.Scope + " #" + strconv.FormatInt(run.TargetID, 10)
}

// 批次 8：增强任务的分阶段进度展示。阶段集合由范围推导；计数为 -1 的阶段
// 显示“待统计”（曲目阶段可能有上万首，任务开始时预算太贵，见 phase4.go）。
var enrichmentStageOrder = []struct {
	key, label string
}{
	{"albums", "专辑"},
	{"tracks", "曲目"},
	{"works", "作品"},
	{"series", "系列"},
}

func enrichmentRunStages(run storage.EnrichmentRun) []string {
	switch run.Scope {
	case "all":
		return []string{"albums", "tracks", "works", "series"}
	case "albums":
		return []string{"albums"}
	case "tracks":
		return []string{"tracks"}
	case "album":
		return []string{"albums", "tracks", "works"}
	case "works":
		return []string{"works", "series"}
	case "work":
		return []string{"works"}
	default:
		return nil
	}
}

func enrichmentStageCount(run storage.EnrichmentRun, stage string) int {
	switch stage {
	case "albums":
		return run.StageAlbums
	case "tracks":
		return run.StageTracks
	case "works":
		return run.StageWorks
	case "series":
		// 系列阶段没有单独计数列：进入过该阶段即为 1 个处理单元。
		if run.Stage == "series" {
			return 1
		}
		return -1
	default:
		return -1
	}
}

// enrichmentStageLine 返回类似“阶段：曲目（2/4）· 专辑 145 · 曲目 3,210 ·
// 作品 待统计 · 系列 待统计”的一行说明；旧行（迁移前无阶段数据）返回空串。
func enrichmentStageLine(run storage.EnrichmentRun) string {
	stages := enrichmentRunStages(run)
	if len(stages) == 0 {
		return ""
	}
	hasData := false
	for _, stage := range stages {
		if enrichmentStageCount(run, stage) >= 0 {
			hasData = true
			break
		}
	}
	if !hasData {
		return ""
	}
	labels := map[string]string{}
	for _, item := range enrichmentStageOrder {
		labels[item.key] = item.label
	}
	var b strings.Builder
	if run.Status == "running" && run.Stage != "" {
		position := 0
		for i, stage := range stages {
			if stage == run.Stage {
				position = i + 1
				break
			}
		}
		if position > 0 {
			fmt.Fprintf(&b, "阶段：%s（%d/%d）· ", labels[run.Stage], position, len(stages))
		}
	} else {
		b.WriteString("分阶段：")
	}
	for i, stage := range stages {
		if i > 0 {
			b.WriteString(" · ")
		}
		b.WriteString(labels[stage])
		b.WriteString(" ")
		if count := enrichmentStageCount(run, stage); count >= 0 {
			b.WriteString(formatIntGroup(count))
		} else {
			b.WriteString("待统计")
		}
	}
	return b.String()
}

// formatIntGroup 以千分位渲染计数（曲目阶段可能上万）。
func formatIntGroup(n int) string {
	digits := strconv.Itoa(n)
	if len(digits) <= 3 {
		return digits
	}
	var b strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

func positivePathID(value string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("path id must be a positive integer")
	}
	return id, nil
}

func (a *App) handleAPIAlbumSubjectCandidates(w http.ResponseWriter, r *http.Request) {
	albumID, err := positivePathID(r.PathValue("albumId"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_id", err.Error())
		return
	}
	values, err := a.store.AlbumSubjectCandidates(r.Context(), albumID)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "Album not found.")
		return
	}
	apiResult(w, values, err)
}
func (a *App) decideAlbumSubject(ctx context.Context, albumID, candidateID int64, accept bool, selected []int64) error {
	if !accept {
		return a.store.RejectAlbumSubjectCandidate(ctx, albumID, candidateID)
	}
	outcome, ids, err := a.store.ConfirmAlbumSubjectCandidate(ctx, albumID, candidateID, 0, "", false, selected)
	if err == nil && outcome != "succeeded" {
		return errAlbumCandidateConflict
	}
	if err == nil {
		for _, id := range ids {
			a.queueWorkPoster(id)
		}
	}
	return err
}
func (a *App) handleAPIAlbumSubjectDecision(w http.ResponseWriter, r *http.Request, accept bool) {
	var selected []int64
	if accept && r.Body != nil {
		var body struct {
			WorkSubjectIDs []int64 `json:"workSubjectIds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			selected = body.WorkSubjectIDs
		} else if !errors.Is(err, io.EOF) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
	}
	albumID, err := positivePathID(r.PathValue("albumId"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_id", err.Error())
		return
	}
	candidateID, err := positivePathID(r.PathValue("candidateId"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_id", err.Error())
		return
	}
	err = a.decideAlbumSubject(r.Context(), albumID, candidateID, accept, selected)
	if errors.Is(err, errAlbumCandidateConflict) || errors.Is(err, storage.ErrCandidateNotPending) {
		writeAPIError(w, http.StatusConflict, "candidate_conflict", err.Error())
		return
	}
	if errors.Is(err, storage.ErrInvalidWork) {
		writeAPIError(w, http.StatusBadRequest, "invalid_work", err.Error())
		return
	}
	writeDecisionResult(w, err)
}
func (a *App) handleAdminAlbumSubjectDecision(w http.ResponseWriter, r *http.Request, accept bool) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	albumID := parseInt64(r.PathValue("albumId"))
	candidateID := parseInt64(r.PathValue("candidateId"))
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), "/admin/work-review?tab=albums")
	var selected []int64
	if accept && r.FormValue("onlySelected") == "1" {
		for _, val := range r.Form["workSubjectIds"] {
			id := parseInt64(val)
			if id > 0 {
				selected = append(selected, id)
			}
		}
		if len(selected) == 0 {
			redirectWithNotice(w, r, returnTo, "请至少选择一部作品")
			return
		}
	}
	err := a.decideAlbumSubject(r.Context(), albumID, candidateID, accept, selected)
	message := "专辑候选已拒绝"
	if accept {
		message = "专辑候选已确认"
	}
	if err != nil {
		message = err.Error()
	}
	redirectWithNotice(w, r, returnTo, message)
}
func (a *App) handleAPITrackSubjectCandidates(w http.ResponseWriter, r *http.Request) {
	trackID, err := positivePathID(r.PathValue("trackId"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_id", err.Error())
		return
	}
	values, err := a.store.TrackSubjectCandidates(r.Context(), trackID)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "Track not found.")
		return
	}
	apiResult(w, values, err)
}

func (a *App) decideTrackSubject(ctx context.Context, trackID, candidateID int64, accept bool, selected []int64, roles map[int64]string) error {
	if !accept {
		return a.store.RejectTrackSubjectCandidate(ctx, trackID, candidateID)
	}
	if len(selected) == 0 {
		return fmt.Errorf("%w: select at least one work", storage.ErrInvalidWork)
	}
	outcome, ids, err := a.store.ConfirmTrackSubjectCandidate(ctx, trackID, candidateID, 0, "", false, selected, roles)
	if err == nil && outcome != "succeeded" {
		return errTrackCandidateConflict
	}
	if err == nil {
		for _, id := range ids {
			a.queueWorkPoster(id)
		}
	}
	return err
}

func (a *App) handleAPITrackSubjectDecision(w http.ResponseWriter, r *http.Request, accept bool) {
	var selected []int64
	var roles map[int64]string
	if accept && r.Body != nil {
		var body struct {
			WorkSubjectIDs []int64           `json:"workSubjectIds"`
			Roles          map[string]string `json:"roles"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			selected = body.WorkSubjectIDs
			roles = map[int64]string{}
			for key, role := range body.Roles {
				id, e := strconv.ParseInt(key, 10, 64)
				if e != nil || id <= 0 {
					writeAPIError(w, http.StatusBadRequest, "invalid_request", "roles keys must be work subject ids")
					return
				}
				roles[id] = role
			}
		} else if !errors.Is(err, io.EOF) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
	}
	trackID, err := positivePathID(r.PathValue("trackId"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_id", err.Error())
		return
	}
	candidateID, err := positivePathID(r.PathValue("candidateId"))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_id", err.Error())
		return
	}
	err = a.decideTrackSubject(r.Context(), trackID, candidateID, accept, selected, roles)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "Candidate not found.")
		return
	}
	if errors.Is(err, errTrackCandidateConflict) || errors.Is(err, storage.ErrCandidateNotPending) {
		writeAPIError(w, http.StatusConflict, "candidate_conflict", err.Error())
		return
	}
	if errors.Is(err, storage.ErrInvalidWork) {
		writeAPIError(w, http.StatusBadRequest, "invalid_work", err.Error())
		return
	}
	writeDecisionResult(w, err)
}

func (a *App) handleAdminTrackSubjectDecision(w http.ResponseWriter, r *http.Request, accept bool) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), "/admin/work-review?tab=tracks")
	var selected []int64
	var roles map[int64]string
	if accept {
		for _, value := range r.Form["workSubjectIds"] {
			id := parseInt64(value)
			if id > 0 {
				selected = append(selected, id)
			}
		}
		if len(selected) == 0 {
			redirectWithNotice(w, r, returnTo, "请至少选择一部作品")
			return
		}
		roles = map[int64]string{}
		for key, values := range r.Form {
			if !strings.HasPrefix(key, "role-") || len(values) == 0 {
				continue
			}
			id := parseInt64(strings.TrimPrefix(key, "role-"))
			if id > 0 {
				roles[id] = values[0]
			}
		}
	}
	err := a.decideTrackSubject(r.Context(), parseInt64(r.PathValue("trackId")), parseInt64(r.PathValue("candidateId")), accept, selected, roles)
	message := "曲目候选已拒绝"
	if accept {
		message = "曲目候选已确认"
	}
	if err != nil {
		message = err.Error()
	}
	redirectWithNotice(w, r, returnTo, message)
}

func (a *App) handleAdminAlbumSubjectSearch(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	albumID := parseInt64(r.PathValue("albumId"))
	_, err := a.startEnrichmentRunRequest(r.Context(), enrichmentRunRequest{Scope: "album", TargetID: albumID})
	message := "Bangumi 专辑查询任务已启动"
	if err != nil {
		message = "任务正在运行或无法启动：" + err.Error()
	}
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), "/admin/albums/"+strconv.FormatInt(albumID, 10))
	redirectWithNotice(w, r, returnTo, message)
}
