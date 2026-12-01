package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/storage"
)

type reviewHubAvatarPreview struct {
	ID                 int64
	ArtistName         string
	Kind               string
	Reason             string
	CurrentImageURL    string
	HasCachedCandidate bool
}

type reviewHubTaskItem struct {
	Key            string `json:"key"`
	Kind           string `json:"kind"`
	ID             int64  `json:"id"`
	Title          string `json:"title"`
	Status         string `json:"status"`
	StatusLabel    string `json:"statusLabel"`
	Processed      int    `json:"processed"`
	Total          int    `json:"total"`
	Failed         int    `json:"failed"`
	Percent        int    `json:"percent"`
	CountsText     string `json:"countsText"`
	Current        string `json:"current,omitempty"`
	WaitSource     string `json:"waitSource,omitempty"`
	WaitingUntil   string `json:"waitingUntil,omitempty"`
	WaitTotalMS    int64  `json:"waitTotalMs,omitempty"`
	PauseReason    string `json:"pauseReason,omitempty"`
	ErrorMessage   string `json:"errorMessage,omitempty"`
	WorkbenchURL   string `json:"workbenchUrl"`
	WorkbenchLabel string `json:"workbenchLabel"`
	PauseURL       string `json:"pauseUrl,omitempty"`
	ResumeURL      string `json:"resumeUrl,omitempty"`
	CancelURL      string `json:"cancelUrl,omitempty"`
	StopJSONURL    string `json:"stopJsonUrl,omitempty"`
}

type reviewHubFinishedTask struct {
	Key             string `json:"key"`
	Kind            string `json:"kind"`
	ID              int64  `json:"id"`
	Title           string `json:"title"`
	Status          string `json:"status"`
	StatusLabel     string `json:"statusLabel"`
	Failed          int    `json:"failed"`
	ErrorMessage    string `json:"errorMessage,omitempty"`
	DetailAvailable bool   `json:"detailAvailable"`
	DiagKey         string `json:"diagKey,omitempty"`
	ManageURL       string `json:"manageUrl"`
}

type reviewHubAutoQueueItem struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	Active       int    `json:"active"`
	Processed    int    `json:"processed"`
	Failed       int    `json:"failed"`
	Current      string `json:"current,omitempty"`
	SummaryText  string `json:"summaryText"`
	WorkbenchURL string `json:"workbenchUrl"`
}

type reviewHubActiveTasks struct {
	RunningCount         int                      `json:"runningCount"`
	PausedCount          int                      `json:"pausedCount"`
	ActiveAutoQueueCount int                      `json:"activeAutoQueueCount"`
	Tasks                []reviewHubTaskItem      `json:"tasks"`
	AutoQueues           []reviewHubAutoQueueItem `json:"autoQueues"`
	RecentFinished       []reviewHubFinishedTask  `json:"recentFinished"`
}

func (t reviewHubActiveTasks) HasAny() bool {
	return len(t.Tasks) > 0 || t.ActiveAutoQueueCount > 0
}

type reviewHubUndoItem struct {
	KindLabel    string
	Title        string
	TargetURL    string
	Detail       string
	RevertAction string
	SortTime     time.Time
}

type reviewHubOpsItem struct {
	Title           string
	Subtitle        string
	URL             string
	ActionLabel     string
	Tone            string // "warn" | "danger"
	Severity        string // "warning" | "danger"
	DiagKey         string // whitelist key for .diag-rail, empty when non-diagnostic
	DetailAvailable bool
}

type reviewHubPageData struct {
	Chrome
	Notice  string
	Summary storage.ReviewHubSummary

	ActiveTasks       reviewHubActiveTasks
	AvatarPreviews    []reviewHubAvatarPreview
	AIConfigured      bool
	AIReviewEnabled   bool
	ActiveWorksAIRun  *storage.AIReviewRun
	LastWorksAIRun    *storage.AIReviewRun
	ActiveArtistAIRun *storage.AIReviewRun
	LastArtistAIRun   *storage.AIReviewRun
	UndoItems         []reviewHubUndoItem

	NextQueue  *NextReviewQueue
	Ring2Total int
	OpsItems   []reviewHubOpsItem
}

func (d reviewHubPageData) QuickWinSavings() int {
	return d.Summary.ConvergeableConflictCount + d.Summary.CreditHighConfidenceCount
}

func (d reviewHubPageData) HasQuickWinsPanel() bool {
	return d.Summary.Core.Total() > 0 || len(d.UndoItems) > 0
}

func (d reviewHubPageData) WorkReviewDefaultTab() string {
	switch {
	case d.Summary.Core.AlbumSubjects > 0:
		return "albums"
	case d.Summary.Core.TrackSubjects > 0:
		return "tracks"
	case d.Summary.Core.WorkMatches > 0:
		return "works"
	case d.Summary.Core.SeriesSuggestions > 0:
		return "series"
	default:
		return "albums"
	}
}

func (d reviewHubPageData) WorkAIRecommendedTab() string {
	tab, _, _ := d.Summary.WorkAI.BestRecommendedTab()
	if tab == "" {
		return d.WorkReviewDefaultTab()
	}
	return tab
}

func (d reviewHubPageData) WorkAIRecommendedLabel() string {
	_, label, count := d.Summary.WorkAI.BestRecommendedTab()
	if count <= 0 {
		return ""
	}
	if count < d.Summary.WorkAI.TotalRecommended() {
		return fmt.Sprintf("仅看 AI 推荐接受 · %s (%d)", label, count)
	}
	return fmt.Sprintf("仅看 AI 推荐接受 (%d)", count)
}

func (d reviewHubPageData) WorkAIRejectTab() string {
	tab, _, _ := d.Summary.WorkAI.BestRejectTab()
	if tab == "" {
		return d.WorkReviewDefaultTab()
	}
	return tab
}

func (d reviewHubPageData) WorkAIRejectLabel() string {
	_, label, count := d.Summary.WorkAI.BestRejectTab()
	if count <= 0 {
		return ""
	}
	if count < d.Summary.WorkAI.TotalReject() {
		return fmt.Sprintf("仅看 AI 建议拒绝 · %s (%d)", label, count)
	}
	return fmt.Sprintf("仅看 AI 建议拒绝 (%d)", count)
}

func (d reviewHubPageData) IdentityUncertainCount() int {
	uncertain := d.Summary.Core.ArtistIdentity - d.Summary.IdentityAIAcceptCount - d.Summary.IdentityAIRejectCount
	if uncertain < 0 {
		return 0
	}
	return uncertain
}

func (d reviewHubPageData) CreditManualCount() int {
	manual := d.Summary.Core.CreditSplits - d.Summary.CreditHighConfidenceCount - d.Summary.CreditSingleUnitCount
	if manual < 0 {
		return 0
	}
	return manual
}

func (d reviewHubPageData) ArtistAIScopePending() int {
	return d.Summary.Core.ArtistIdentity + d.Summary.Core.CreditSplits
}

func parseReviewTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	} {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts
		}
	}
	return time.Time{}
}

func (a *App) loadReviewHubUndoItems(ctx context.Context) []reviewHubUndoItem {
	const limit = 20
	var items []reviewHubUndoItem

	allKinds := []string{
		storage.AITargetAlbumSubject,
		storage.AITargetTrackSubject,
		storage.AITargetWorkMatch,
		storage.AITargetSeriesSuggestion,
		storage.AITargetArtistMatch,
		storage.AITargetCreditSplit,
	}
	if applied, err := a.store.RecentAIAppliedDecisions(ctx, allKinds, limit); err == nil {
		for _, item := range applied {
			detail := fmt.Sprintf("置信度 %d%%", item.Decision.Confidence)
			if reason := strings.TrimSpace(item.Decision.Reason); reason != "" {
				detail += " · " + reason
			}
			title := strings.TrimSpace(item.TargetTitle)
			if title == "" {
				title = fmt.Sprintf("#%d", item.Decision.TargetID)
			}
			items = append(items, reviewHubUndoItem{
				KindLabel:    aiTargetKindLabel(item.Decision.TargetKind),
				Title:        title,
				TargetURL:    item.TargetURL,
				Detail:       detail,
				RevertAction: fmt.Sprintf("/admin/ai-review/decisions/%d/revert", item.Decision.ID),
				SortTime:     parseReviewTimestamp(item.Decision.UpdatedAt),
			})
		}
	} else {
		a.logger.Warn("review hub recent ai decisions", "error", err)
	}

	if actions, err := a.store.RecentArtistImageAuditActions(ctx, limit); err == nil {
		for _, act := range actions {
			kindLabel := "头像替换"
			if act.Action == "cleared" {
				kindLabel = "头像清理"
			}
			detail := artistImageIssueLabel(act.IssueType)
			if act.Confidence > 0 {
				detail += fmt.Sprintf(" · 置信度 %d%%", act.Confidence)
			}
			if reason := strings.TrimSpace(act.Reason); reason != "" {
				detail += " · " + reason
			}
			items = append(items, reviewHubUndoItem{
				KindLabel:    kindLabel,
				Title:        act.ArtistName,
				TargetURL:    fmt.Sprintf("/admin/artists/%d", act.ArtistID),
				Detail:       detail,
				RevertAction: fmt.Sprintf("/admin/matches/images/audit-actions/%d/revert", act.ID),
				SortTime:     parseReviewTimestamp(act.CreatedAt),
			})
		}
	} else {
		a.logger.Warn("review hub recent image audit actions", "error", err)
	}

	sort.SliceStable(items, func(i, j int) bool {
		return items[i].SortTime.After(items[j].SortTime)
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}

func formatFailureSummary(perm, retry int64, permLabel, retryLabel string) string {
	parts := make([]string, 0, 2)
	if perm > 0 {
		parts = append(parts, fmt.Sprintf("%d 首%s", perm, permLabel))
	}
	if retry > 0 {
		parts = append(parts, fmt.Sprintf("%d 首%s", retry, retryLabel))
	}
	return strings.Join(parts, " · ")
}

func severityForTone(tone string) string {
	if tone == "danger" {
		return "danger"
	}
	return "warning"
}

func isActiveReviewTaskStatus(status string) bool {
	switch status {
	case "running", "queued", "paused":
		return true
	default:
		return false
	}
}

func isArtistAIReviewScope(scope string) bool {
	switch scope {
	case "artists_all", "artist_matches", "credit_splits":
		return true
	default:
		return false
	}
}

func (a *App) loadReviewHubOpsItems(ctx context.Context, summary storage.ReviewHubSummary) []reviewHubOpsItem {
	var ops []reviewHubOpsItem

	if summary.UnreferencedWorksCount > 0 {
		ops = append(ops, reviewHubOpsItem{
			Title:       fmt.Sprintf("受保护但无引用作品（%d 部）", summary.UnreferencedWorksCount),
			Subtitle:    "原位于作品浏览页顶部，已收拢至此便于集中复核删除或重新关联。",
			URL:         "/admin/works#unreferenced-works",
			ActionLabel: "前往处理",
			Tone:        "warn",
			Severity:    "warning",
		})
	}
	if summary.MissingFilesCount > 0 {
		ops = append(ops, reviewHubOpsItem{
			Title:       fmt.Sprintf("缺失音频文件（%d 个）", summary.MissingFilesCount),
			Subtitle:    "对应曲目已对浏览页隐藏，放回文件重扫可恢复或手动清理。",
			URL:         "/admin/library/missing",
			ActionLabel: "查看与清理",
			Tone:        "warn",
			Severity:    "warning",
		})
	}

	// 自动补简介 / 自动补图队列失败（仅统计过滤并清理过期行后的活跃失败数）。
	if bioStats, err := a.store.ArtistBiographyAutoQueueStats(ctx); err != nil {
		a.logger.Warn("review hub bio auto-queue stats", "error", err)
	} else if bioStats.Failed > 0 {
		ops = append(ops, reviewHubOpsItem{
			Title:           fmt.Sprintf("自动补简介队列失败（%d 位）", bioStats.Failed),
			Subtitle:        "新确认艺人自动补简介重试耗尽，可直接查看明细并重试或忽略。",
			URL:             "/admin/matches?tab=tasks&diag=auto:bio",
			ActionLabel:     "查看",
			Tone:            "warn",
			Severity:        "warning",
			DiagKey:         "auto:bio",
			DetailAvailable: true,
		})
	}
	if imgStats, err := a.store.ArtistImageAutoQueueStats(ctx); err != nil {
		a.logger.Warn("review hub image auto-queue stats", "error", err)
	} else if imgStats.Failed > 0 {
		ops = append(ops, reviewHubOpsItem{
			Title:           fmt.Sprintf("自动补图队列失败（%d 位）", imgStats.Failed),
			Subtitle:        "新确认艺人自动补图重试耗尽，可直接查看明细并重试或忽略。",
			URL:             "/admin/matches?tab=avatars&diag=auto:image",
			ActionLabel:     "查看",
			Tone:            "warn",
			Severity:        "warning",
			DiagKey:         "auto:image",
			DetailAvailable: true,
		})
	}

	// 最近一次已完成常规曲库扫描失败（排除 release_group_rebuild.scan_job_id 与 RG 重建去重）。
	if scanJob, err := a.store.LatestFinishedRegularScanJob(ctx); err == nil {
		sanErr := storage.SanitizeAndTruncateError(scanJob.ErrorMessage, 160)
		diagKey := fmt.Sprintf("scan:%d", scanJob.ID)
		switch {
		case scanJob.Status == "failed":
			sub := sanErr
			if sub == "" {
				sub = "最近一次常规曲库扫描异常中止，请检查音乐目录挂载与扫描明细。"
			}
			hasDetail := scanJob.RecordedErrorCount > 0 || sanErr != ""
			item := reviewHubOpsItem{
				Title:           fmt.Sprintf("常规曲库扫描失败（#%d）", scanJob.ID),
				Subtitle:        sub,
				URL:             "/admin?diag=" + diagKey,
				ActionLabel:     "查看",
				Tone:            "danger",
				Severity:        "danger",
				DiagKey:         diagKey,
				DetailAvailable: hasDetail,
			}
			if !hasDetail {
				item.DiagKey = ""
				item.URL = "/admin"
				item.ActionLabel = "前往"
			}
			ops = append(ops, item)
		case scanJob.FailedFiles > 0 || scanJob.RecordedErrorCount > 0:
			failCount := max(scanJob.FailedFiles, scanJob.RecordedErrorCount)
			typeLabel := scanJob.ScanTypeLabel
			if typeLabel == "" {
				typeLabel = storage.ScanJobTypeLabel(scanJob.ScanType, false)
			}
			item := reviewHubOpsItem{
				Title:           fmt.Sprintf("常规曲库扫描失败文件（%d 个）", failCount),
				Subtitle:        fmt.Sprintf("最近一次%s（#%d）存在未成功读取或导入的音频文件。", typeLabel, scanJob.ID),
				URL:             "/admin?diag=" + diagKey,
				ActionLabel:     "查看",
				Tone:            "warn",
				Severity:        "warning",
				DiagKey:         diagKey,
				DetailAvailable: scanJob.DetailAvailable,
			}
			if !scanJob.DetailAvailable {
				item.DiagKey = ""
				item.URL = "/admin"
				item.ActionLabel = "前往"
			}
			ops = append(ops, item)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		a.logger.Warn("review hub latest regular scan job", "error", err)
	}

	// 发行组身份重建失败（与常规曲库扫描严格去重；绑定具体 scan:<scan_job_id>）。
	if rgState, err := a.store.ReleaseGroupRebuildState(ctx); err == nil {
		rgFailCount, cntErr := a.store.ReleaseGroupRebuildFailuresCount(ctx)
		if cntErr != nil {
			a.logger.Warn("review hub rg rebuild failures count", "error", cntErr)
		}
		sanErr := storage.SanitizeAndTruncateError(rgState.Error, 160)
		rgDiagKey := "rg"
		if rgState.ScanJobID > 0 {
			rgDiagKey = fmt.Sprintf("scan:%d", rgState.ScanJobID)
		}
		switch {
		case rgState.Status == "error":
			sub := sanErr
			if sub == "" {
				sub = "发行组身份重建异常中止，请前往控制台核对并重新重建。"
			}
			hasDetail := rgFailCount > 0 || sanErr != ""
			item := reviewHubOpsItem{
				Title:           "发行组身份重建失败",
				Subtitle:        sub,
				URL:             "/admin?diag=" + rgDiagKey,
				ActionLabel:     "查看",
				Tone:            "danger",
				Severity:        "danger",
				DiagKey:         rgDiagKey,
				DetailAvailable: hasDetail,
			}
			if !hasDetail {
				item.DiagKey = ""
				item.URL = "/admin"
				item.ActionLabel = "前往"
			}
			ops = append(ops, item)
		case rgState.Status != "rebuilding" && rgFailCount > 0:
			ops = append(ops, reviewHubOpsItem{
				Title:           fmt.Sprintf("发行组身份重建失败文件（%d 个）", rgFailCount),
				Subtitle:        "部分音频文件未能读取标签，未纳入发行组身份判定，修复后执行增量扫描即可纳入。",
				URL:             "/admin?diag=" + rgDiagKey,
				ActionLabel:     "查看",
				Tone:            "warn",
				Severity:        "warning",
				DiagKey:         rgDiagKey,
				DetailAvailable: true,
			})
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		a.logger.Warn("review hub rg rebuild state", "error", err)
	}

	// 核心批量流水线最近终态失败（单行索引 ORDER BY id DESC LIMIT 1/2，绑定具体 run_id）。
	appendRunFailureOp := func(name string, runID int64, status string, failed int, detailAvailable bool, errMsg, diagPrefix, workbenchURL string) {
		if status != "failed" && failed <= 0 {
			return
		}
		sanErr := storage.SanitizeAndTruncateError(errMsg, 160)
		tone := "warn"
		title := fmt.Sprintf("%s #%d 有 %d 项失败", name, runID, failed)
		sub := fmt.Sprintf("最近一次%s存在 %d 项失败记录，可查看明细并处理。", name, failed)
		if status == "failed" {
			tone = "danger"
			title = fmt.Sprintf("%s #%d 异常失败", name, runID)
			if sanErr != "" {
				sub = sanErr
			} else {
				sub = fmt.Sprintf("最近一次%s异常中止，请检查任务错误与明细。", name)
			}
		} else if sanErr != "" {
			sub = sanErr
		}
		hasDetail := detailAvailable
		if status == "failed" {
			hasDetail = sanErr != "" || (failed > 0 && detailAvailable)
		}
		diagKey := fmt.Sprintf("%s:%d", diagPrefix, runID)
		targetURL := workbenchURL
		actionLabel := "查看"
		if !hasDetail {
			diagKey = ""
			actionLabel = "前往"
			if status != "failed" {
				sub = "早于诊断升级，未记录明细；可前往任务页查看摘要。"
			}
		} else {
			sep := "?"
			if strings.Contains(workbenchURL, "?") {
				sep = "&"
			}
			targetURL = workbenchURL + sep + "diag=" + diagKey
		}
		ops = append(ops, reviewHubOpsItem{
			Title:           title,
			Subtitle:        sub,
			URL:             targetURL,
			ActionLabel:     actionLabel,
			Tone:            tone,
			Severity:        severityForTone(tone),
			DiagKey:         diagKey,
			DetailAvailable: hasDetail,
		})
	}

	if run, err := a.store.LatestFinishedDurableArtistRun(ctx); err == nil {
		appendRunFailureOp("艺术家身份匹配", run.ID, run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:artist", "/admin/matches?tab=tasks")
	} else if !errors.Is(err, sql.ErrNoRows) {
		a.logger.Warn("review hub latest finished artist run", "error", err)
	}

	worksAIScopes := []string{"works_all", "albums", "tracks", "works", "series"}
	if runs, err := a.store.ListAIReviewRuns(ctx, worksAIScopes, 2); err == nil {
		for _, run := range runs {
			if isActiveReviewTaskStatus(run.Status) {
				continue
			}
			appendRunFailureOp("作品 AI 预审", run.ID, run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:ai", "/admin/work-review")
			break
		}
	} else {
		a.logger.Warn("review hub latest works ai review run", "error", err)
	}

	artistAIScopes := []string{"artists_all", "artist_matches", "credit_splits"}
	if runs, err := a.store.ListAIReviewRuns(ctx, artistAIScopes, 2); err == nil {
		for _, run := range runs {
			if isActiveReviewTaskStatus(run.Status) {
				continue
			}
			appendRunFailureOp("艺人 AI 预审", run.ID, run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:ai", "/admin/matches?tab=tasks")
			break
		}
	} else {
		a.logger.Warn("review hub latest artists ai review run", "error", err)
	}

	if runs, err := a.store.ListArtistImageBackfillRuns(ctx, 2); err == nil {
		for _, run := range runs {
			if isActiveReviewTaskStatus(run.Status) {
				continue
			}
			appendRunFailureOp("艺术家头像补全", run.ID, run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:image", "/admin/matches?tab=tasks")
			break
		}
	} else {
		a.logger.Warn("review hub latest artist image backfill run", "error", err)
	}

	if runs, err := a.store.ListArtistBiographyBackfillRuns(ctx, 2); err == nil {
		for _, run := range runs {
			if isActiveReviewTaskStatus(run.Status) {
				continue
			}
			appendRunFailureOp("人物简介补全", run.ID, run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:bio", "/admin/matches?tab=tasks")
			break
		}
	} else {
		a.logger.Warn("review hub latest artist bio backfill run", "error", err)
	}

	if runs, _, err := a.store.ListDurableEnrichmentRuns(ctx, 2, 0); err == nil {
		for _, run := range runs {
			if isActiveReviewTaskStatus(run.Status) {
				continue
			}
			appendRunFailureOp("元数据自动增强", run.ID, run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:enrichment", "/admin/enrichment")
			break
		}
	} else {
		a.logger.Warn("review hub latest enrichment run", "error", err)
	}

	// 严格只读索引计数，避免打开审核中心时做磁盘探测或写删除。
	posterFailCount, posterErr := a.store.CountWorkPosterFailures(ctx)
	if posterErr != nil {
		a.logger.Warn("review hub work poster failure count", "error", posterErr)
	} else if posterFailCount > 0 {
		ops = append(ops, reviewHubOpsItem{
			Title:           fmt.Sprintf("作品海报补全失败（%d 部）", posterFailCount),
			Subtitle:        "部分作品海报未能缓存到本地，可直接查看失败清单并重试。",
			URL:             "/admin/enrichment?diag=poster",
			ActionLabel:     "查看",
			Tone:            "warn",
			Severity:        "warning",
			DiagKey:         "poster",
			DetailAvailable: true,
		})
	}

	if a.audioAnalysis != nil {
		if perm, retry, err := a.audioAnalysis.FailureSummary(ctx); err != nil {
			a.logger.Warn("review hub audio analysis failure summary", "error", err)
			ops = append(ops, reviewHubOpsItem{
				Title:       "声学分析状态暂时不可用",
				Subtitle:    "无法读取声学分析失败统计，请进入声学分析页核对。",
				URL:         audioAnalysisPath,
				ActionLabel: "前往核对",
				Tone:        "warn",
				Severity:    "warning",
			})
		} else if perm > 0 || retry > 0 {
			tone := "warn"
			if perm > 0 {
				tone = "danger"
			}
			ops = append(ops, reviewHubOpsItem{
				Title:       "声学分析失败：" + formatFailureSummary(perm, retry, "永久失败", "等待重试"),
				Subtitle:    "永久失败曲目在文件变化前不再自动重试，可在声学分析页查看错误或手动重试。",
				URL:         audioAnalysisPath,
				ActionLabel: "查看失败",
				Tone:        tone,
				Severity:    severityForTone(tone),
			})
		}
	}

	if a.aiTagging != nil {
		if perm, retry, err := a.aiTagging.FailureSummary(ctx); err != nil {
			a.logger.Warn("review hub ai tagging failure summary", "error", err)
			ops = append(ops, reviewHubOpsItem{
				Title:       "AI 打标状态暂时不可用",
				Subtitle:    "无法读取 AI 打标失败统计，请进入打标页核对。",
				URL:         aiTaggingPath,
				ActionLabel: "前往核对",
				Tone:        "warn",
				Severity:    "warning",
			})
		} else if perm > 0 || retry > 0 {
			tone := "warn"
			if perm > 0 {
				tone = "danger"
			}
			ops = append(ops, reviewHubOpsItem{
				Title:       "AI 打标失败：" + formatFailureSummary(perm, retry, "暂停重试", "等待自动重试"),
				Subtitle:    "可在 AI 打标页查看错误详情并手动重试失败曲目。",
				URL:         aiTaggingPath,
				ActionLabel: "查看失败",
				Tone:        tone,
				Severity:    severityForTone(tone),
			})
		}
	}

	if a.loudness != nil {
		if perm, retry, err := a.loudness.FailureSummary(ctx); err != nil {
			a.logger.Warn("review hub loudness failure summary", "error", err)
			ops = append(ops, reviewHubOpsItem{
				Title:       "响度分析状态暂时不可用",
				Subtitle:    "无法读取响度分析失败统计，请进入响度分析页核对。",
				URL:         loudnessPath,
				ActionLabel: "前往核对",
				Tone:        "warn",
				Severity:    "warning",
			})
		} else if perm > 0 || retry > 0 {
			tone := "warn"
			if perm > 0 {
				tone = "danger"
			}
			ops = append(ops, reviewHubOpsItem{
				Title:       "响度测量失败：" + formatFailureSummary(perm, retry, "无法分析", "等待重试"),
				Subtitle:    "无法分析的曲目可能静音或损坏，文件变化前不再自动重试。",
				URL:         loudnessPath,
				ActionLabel: "查看失败",
				Tone:        tone,
				Severity:    severityForTone(tone),
			})
		}
	}

	if lfm, err := a.store.LastFMScrobbleSettings(ctx); err != nil {
		a.logger.Warn("review hub lastfm settings", "error", err)
	} else {
		loveStats, loveErr := a.store.LastFMLoveQueueStats(ctx)
		if loveErr != nil {
			a.logger.Warn("review hub lastfm love stats", "error", loveErr)
		}
		lastErr := strings.TrimSpace(storage.SanitizeError(lfm.LastError))
		loveLastErr := strings.TrimSpace(storage.SanitizeError(lfm.LastLoveError))
		if (lfm.Enabled || lfm.Connected() || loveStats.Failed > 0) && (lastErr != "" || loveLastErr != "" || loveStats.Failed > 0) {
			title := "Last.fm 同步异常"
			if loveStats.Failed > 0 {
				title = fmt.Sprintf("Last.fm 红心与播放同步异常（%d 首失败）", loveStats.Failed)
			}
			sub := lastErr
			if sub == "" {
				sub = loveLastErr
			}
			if sub == "" {
				sub = "存在待重试的红心同步记录，可在同步设置页检查或手动重试。"
			} else {
				sub = "最近错误：" + sub
			}
			ops = append(ops, reviewHubOpsItem{
				Title:       title,
				Subtitle:    sub,
				URL:         "/admin/settings/metadata#playback-sync",
				ActionLabel: "检查同步",
				Tone:        "danger",
				Severity:    "danger",
			})
		}
	}

	if lb, err := a.store.ListenBrainzSettings(ctx); err != nil {
		a.logger.Warn("review hub listenbrainz settings", "error", err)
	} else {
		loveStats, loveErr := a.store.ListenBrainzLoveQueueStats(ctx)
		if loveErr != nil {
			a.logger.Warn("review hub listenbrainz love stats", "error", loveErr)
		}
		lastErr := strings.TrimSpace(storage.SanitizeError(lb.LastError))
		loveLastErr := strings.TrimSpace(storage.SanitizeError(lb.LastLoveError))
		if (lb.Enabled || lb.Connected() || loveStats.Failed > 0) && (lastErr != "" || loveLastErr != "" || loveStats.Failed > 0) {
			title := "ListenBrainz 同步异常"
			if loveStats.Failed > 0 {
				title = fmt.Sprintf("ListenBrainz 红心与播放同步异常（%d 首失败）", loveStats.Failed)
			}
			sub := lastErr
			if sub == "" {
				sub = loveLastErr
			}
			if sub == "" {
				sub = "存在待重试的红心同步记录，可在同步设置页检查或手动重试。"
			} else {
				sub = "最近错误：" + sub
			}
			ops = append(ops, reviewHubOpsItem{
				Title:       title,
				Subtitle:    sub,
				URL:         "/admin/settings/metadata#playback-sync",
				ActionLabel: "检查同步",
				Tone:        "danger",
				Severity:    "danger",
			})
		}
	}

	return ops
}

func (a *App) buildReviewHubAvatarPreviews(cands []storage.ArtistImageCandidate) []reviewHubAvatarPreview {
	if len(cands) == 0 {
		return nil
	}
	out := make([]reviewHubAvatarPreview, 0, len(cands))
	for _, cand := range cands {
		hasCached := false
		if cand.Kind != "audit_review" && a.enrichment != nil {
			hasCached = a.enrichment.HasCachedCandidatePreview(cand.ImageURL)
		}
		out = append(out, reviewHubAvatarPreview{
			ID:                 cand.ID,
			ArtistName:         cand.ArtistName,
			Kind:               cand.Kind,
			Reason:             cand.Reason,
			CurrentImageURL:    cand.CurrentImageURL,
			HasCachedCandidate: hasCached,
		})
	}
	return out
}

func formatArtistImageCountsText(r storage.ArtistImageBackfillRun) string {
	var b strings.Builder
	fmt.Fprintf(&b, "处理 %d / %d · 已缓存 %d", r.Processed, r.Total, r.Cached)
	if r.Kept > 0 {
		fmt.Fprintf(&b, " · 已保留 %d", r.Kept)
	}
	if r.Replaced > 0 {
		fmt.Fprintf(&b, " · 已替换 %d", r.Replaced)
	}
	if r.Cleared > 0 {
		fmt.Fprintf(&b, " · 已清理 %d", r.Cleared)
	}
	fmt.Fprintf(&b, " · 无地址 %d · 跳过 %d · 失败 %d", r.NoURL, r.Skipped, r.Failed)
	if r.Candidate > 0 {
		fmt.Fprintf(&b, " · 送审 %d", r.Candidate)
	}
	return b.String()
}

func (a *App) loadReviewHubActiveTasks(ctx context.Context, activeWorksAI, activeArtistAI *storage.AIReviewRun, loadAI bool) (reviewHubActiveTasks, bool) {
	out := reviewHubActiveTasks{
		Tasks:          []reviewHubTaskItem{},
		AutoQueues:     []reviewHubAutoQueueItem{},
		RecentFinished: []reviewHubFinishedTask{},
	}
	hadErr := false
	addTask := func(item reviewHubTaskItem) {
		item.ErrorMessage = storage.SanitizeAndTruncateError(item.ErrorMessage, storage.DefaultDiagnosticErrorMaxRunes)
		switch item.Status {
		case "running", "queued":
			out.RunningCount++
		case "paused":
			out.PausedCount++
		}
		out.Tasks = append(out.Tasks, item)
	}

	// 1. 元数据自动增强（Bangumi）
	if run, err := a.store.UnfinishedDurableEnrichmentRun(ctx); err == nil {
		dto := enrichmentRunDTO(run)
		title := fmt.Sprintf("元数据自动增强 #%d · %s", run.ID, enrichmentScopeLabel(dto))
		if run.Force {
			title += " · 强制刷新"
		}
		addTask(reviewHubTaskItem{
			Key:            "enrichment",
			Kind:           "enrichment",
			ID:             run.ID,
			Title:          title,
			Status:         run.Status,
			StatusLabel:    runStatusLabel(run.Status),
			Processed:      run.Processed,
			Total:          run.Total,
			Failed:         run.Failed,
			Percent:        percentDone(run.Processed, run.Total),
			CountsText:     fmt.Sprintf("处理 %d / %d · 成功 %d · 跳过 %d · 审核 %d · 失败 %d", run.Processed, run.Total, run.Succeeded, run.Skipped, run.Review, run.Failed),
			Current:        run.Current,
			WaitSource:     run.WaitSource,
			WaitingUntil:   run.WaitingUntil,
			WaitTotalMS:    run.WaitTotalMS,
			PauseReason:    run.PauseReason,
			ErrorMessage:   run.ErrorMessage,
			WorkbenchURL:   "/admin/enrichment",
			WorkbenchLabel: "增强页",
			PauseURL:       fmt.Sprintf("/admin/enrichment/runs/%d/pause", run.ID),
			ResumeURL:      fmt.Sprintf("/admin/enrichment/runs/%d/resume", run.ID),
			CancelURL:      fmt.Sprintf("/admin/enrichment/runs/%d/cancel", run.ID),
		})
	} else if !errors.Is(err, sql.ErrNoRows) {
		hadErr = true
		a.logger.Warn("review hub active enrichment run", "error", err)
	}

	// 2. 艺术家身份匹配
	if run, err := a.store.UnfinishedDurableArtistRun(ctx); err == nil {
		addTask(reviewHubTaskItem{
			Key:            "artistMatch",
			Kind:           "artist",
			ID:             run.ID,
			Title:          fmt.Sprintf("艺术家身份匹配 #%d · %s", run.ID, artistScanModeLabel(run.ScanMode)),
			Status:         run.Status,
			StatusLabel:    runStatusLabel(run.Status),
			Processed:      run.Processed,
			Total:          run.Total,
			Failed:         run.Failed,
			Percent:        percentDone(run.Processed, run.Total),
			CountsText:     fmt.Sprintf("处理 %d / %d · 匹配 %d · 审核 %d · 无结果 %d · 跳过 %d · 失败 %d", run.Processed, run.Total, run.Matched, run.Review, run.NoResult, run.Skipped, run.Failed),
			Current:        run.Current,
			WaitSource:     run.WaitSource,
			WaitingUntil:   run.WaitingUntil,
			WaitTotalMS:    run.WaitTotalMS,
			PauseReason:    run.PauseReason,
			ErrorMessage:   run.ErrorMessage,
			WorkbenchURL:   "/admin/matches?tab=tasks",
			WorkbenchLabel: "任务与补全",
			PauseURL:       fmt.Sprintf("/admin/matches/runs/%d/pause", run.ID),
			ResumeURL:      fmt.Sprintf("/admin/matches/runs/%d/resume", run.ID),
			CancelURL:      fmt.Sprintf("/admin/matches/runs/%d/cancel", run.ID),
		})
	} else if !errors.Is(err, sql.ErrNoRows) {
		hadErr = true
		a.logger.Warn("review hub active artist run", "error", err)
	}

	// 3. 艺术家头像补全 / AI 视觉质检
	if run, err := a.store.UnfinishedArtistImageBackfillRun(ctx); err == nil {
		title := fmt.Sprintf("头像补全任务 #%d", run.ID)
		if run.Mode != "" {
			title += " · " + artistImageModeLabel(run.Mode)
		}
		addTask(reviewHubTaskItem{
			Key:            "artistImage",
			Kind:           "artistImage",
			ID:             run.ID,
			Title:          title,
			Status:         run.Status,
			StatusLabel:    runStatusLabel(run.Status),
			Processed:      run.Processed,
			Total:          run.Total,
			Failed:         run.Failed,
			Percent:        percentDone(run.Processed, run.Total),
			CountsText:     formatArtistImageCountsText(run),
			Current:        run.Current,
			WaitSource:     run.WaitSource,
			WaitingUntil:   run.WaitingUntil,
			WaitTotalMS:    run.WaitTotalMS,
			PauseReason:    run.PauseReason,
			ErrorMessage:   run.ErrorMessage,
			WorkbenchURL:   "/admin/matches?tab=avatars",
			WorkbenchLabel: "待审头像",
			PauseURL:       fmt.Sprintf("/admin/matches/images/runs/%d/pause", run.ID),
			ResumeURL:      fmt.Sprintf("/admin/matches/images/runs/%d/resume", run.ID),
			CancelURL:      fmt.Sprintf("/admin/matches/images/runs/%d/cancel", run.ID),
		})
	} else if !errors.Is(err, sql.ErrNoRows) {
		hadErr = true
		a.logger.Warn("review hub active artist image run", "error", err)
	}

	// 4. 待审头像批量联网搜图队列
	if a.enrichment != nil {
		sq := a.enrichment.ArtistImageSearchQueueSnapshot()
		if sq.Status == "running" || sq.Waiting > 0 {
			addTask(reviewHubTaskItem{
				Key:            "avatarSearch",
				Kind:           "avatarSearch",
				ID:             1,
				Title:          "待审头像联网搜图队列",
				Status:         "running",
				StatusLabel:    runStatusLabel("running"),
				Processed:      sq.Completed,
				Total:          sq.Total,
				Failed:         sq.Failed,
				Percent:        percentDone(sq.Completed, sq.Total),
				CountsText:     fmt.Sprintf("已搜 %d / %d · 待搜 %d · 找到 %d · 未找到 %d · 失败 %d", sq.Completed, sq.Total, sq.Waiting, sq.Found, sq.NotFound, sq.Failed),
				Current:        sq.CurrentArtist,
				WorkbenchURL:   "/admin/matches?tab=avatars",
				WorkbenchLabel: "待审头像",
				StopJSONURL:    "/admin/matches/images/search-queue/stop",
			})
		}
	}

	// 5. 人物简介批量补全
	if run, err := a.store.UnfinishedArtistBiographyBackfillRun(ctx); err == nil {
		title := fmt.Sprintf("人物简介补全 #%d", run.ID)
		if run.Scope != "" {
			title += " · " + artistBioScopeLabel(run.Scope)
		}
		if run.Mode != "" {
			title += " · " + artistBioModeLabel(run.Mode)
		}
		addTask(reviewHubTaskItem{
			Key:            "artistBio",
			Kind:           "artistBio",
			ID:             run.ID,
			Title:          title,
			Status:         run.Status,
			StatusLabel:    runStatusLabel(run.Status),
			Processed:      run.Processed,
			Total:          run.Total,
			Failed:         run.Failed,
			Percent:        percentDone(run.Processed, run.Total),
			CountsText:     fmt.Sprintf("处理 %d / %d · 已补全 %d · 无简介 %d · 跳过 %d · 失败 %d", run.Processed, run.Total, run.Filled, run.Missing, run.Skipped, run.Failed),
			Current:        run.Current,
			WaitSource:     run.WaitSource,
			WaitingUntil:   run.WaitingUntil,
			WaitTotalMS:    run.WaitTotalMS,
			PauseReason:    run.PauseReason,
			ErrorMessage:   run.ErrorMessage,
			WorkbenchURL:   "/admin/matches?tab=tasks",
			WorkbenchLabel: "任务与补全",
			PauseURL:       fmt.Sprintf("/admin/matches/biographies/runs/%d/pause", run.ID),
			ResumeURL:      fmt.Sprintf("/admin/matches/biographies/runs/%d/resume", run.ID),
			CancelURL:      fmt.Sprintf("/admin/matches/biographies/runs/%d/cancel", run.ID),
		})
	} else if !errors.Is(err, sql.ErrNoRows) {
		hadErr = true
		a.logger.Warn("review hub active artist bio run", "error", err)
	}

	// 6. 中文别名批量补全队列（仅在功能开启或存在运行中作业时展示，避免已关闭功能残留排队项误报进行中）
	if aliasStats, err := a.store.ArtistAliasStats(ctx); err == nil {
		if aliasStats.Queued+aliasStats.Running > 0 {
			aliasSettings, sErr := a.store.ArtistAliasSettings(ctx)
			if sErr != nil {
				hadErr = true
				a.logger.Warn("review hub artist alias settings", "error", sErr)
			} else if aliasSettings.Enabled || aliasStats.Running > 0 {
				status := "running"
				if aliasSettings.Paused {
					status = "paused"
				}
				done := aliasStats.Filled + aliasStats.Missing + aliasStats.Review + aliasStats.Failed + aliasStats.Skipped
				total := done + aliasStats.Queued + aliasStats.Running
				current := ""
				if a.artistAliases != nil {
					current = strings.TrimSpace(a.artistAliases.Detail())
				}
				addTask(reviewHubTaskItem{
					Key:            "artistAlias",
					Kind:           "artistAlias",
					ID:             1,
					Title:          "中文别名批量补全",
					Status:         status,
					StatusLabel:    runStatusLabel(status),
					Processed:      done,
					Total:          total,
					Failed:         aliasStats.Failed,
					Percent:        percentDone(done, total),
					CountsText:     fmt.Sprintf("待处理 %d · 处理中 %d · 已补全 %d · 待审核 %d · 未找到 %d · 失败 %d", aliasStats.Queued, aliasStats.Running, aliasStats.Filled, aliasStats.Pending, aliasStats.Missing, aliasStats.Failed),
					Current:        current,
					WorkbenchURL:   artistAliasPath,
					WorkbenchLabel: "中文别名",
					PauseURL:       artistAliasPath + "/pause",
					ResumeURL:      artistAliasPath + "/resume",
				})
			}
		}
	} else {
		hadErr = true
		a.logger.Warn("review hub artist alias stats", "error", err)
	}

	// 7 & 8. 作品 AI 预审与艺人 AI 预审
	if loadAI {
		worksScopes := []string{"works_all", "albums", "tracks", "works", "series"}
		artistScopes := []string{"artists_all", "artist_matches", "credit_splits"}
		if run, ok, err := a.store.ActiveAIReviewRun(ctx, worksScopes); err != nil {
			hadErr = true
			a.logger.Warn("review hub active works ai review run", "error", err)
		} else if ok {
			cp := run
			activeWorksAI = &cp
		}
		if run, ok, err := a.store.ActiveAIReviewRun(ctx, artistScopes); err != nil {
			hadErr = true
			a.logger.Warn("review hub active artists ai review run", "error", err)
		} else if ok {
			cp := run
			activeArtistAI = &cp
		}
	}
	if activeWorksAI != nil {
		r := activeWorksAI
		addTask(reviewHubTaskItem{
			Key:            "aiReviewWorks",
			Kind:           "aiReview",
			ID:             r.ID,
			Title:          fmt.Sprintf("作品 AI 预审 #%d · %s", r.ID, aiReviewScopeLabel(r.Scope)),
			Status:         r.Status,
			StatusLabel:    runStatusLabel(r.Status),
			Processed:      r.Processed,
			Total:          r.Total,
			Failed:         r.Failed,
			Percent:        percentDone(r.Processed, r.Total),
			CountsText:     fmt.Sprintf("处理 %d / %d · AI 自动处理 %d · 给建议 %d · 不确定 %d · 跳过 %d · 失败 %d", r.Processed, r.Total, r.AutoApplied, r.Recommended, r.Uncertain, r.Skipped, r.Failed),
			Current:        r.CurrentLabel,
			ErrorMessage:   r.ErrorMessage,
			WorkbenchURL:   "/admin/work-review",
			WorkbenchLabel: "作品审核",
			PauseURL:       fmt.Sprintf("/admin/ai-review/runs/%d/pause", r.ID),
			ResumeURL:      fmt.Sprintf("/admin/ai-review/runs/%d/resume", r.ID),
			CancelURL:      fmt.Sprintf("/admin/ai-review/runs/%d/cancel", r.ID),
		})
	}
	if activeArtistAI != nil {
		r := activeArtistAI
		addTask(reviewHubTaskItem{
			Key:            "aiReviewArtists",
			Kind:           "aiReview",
			ID:             r.ID,
			Title:          fmt.Sprintf("艺人 AI 预审 #%d · %s", r.ID, aiReviewScopeLabel(r.Scope)),
			Status:         r.Status,
			StatusLabel:    runStatusLabel(r.Status),
			Processed:      r.Processed,
			Total:          r.Total,
			Failed:         r.Failed,
			Percent:        percentDone(r.Processed, r.Total),
			CountsText:     fmt.Sprintf("处理 %d / %d · AI 自动处理 %d · 给建议 %d · 不确定 %d · 跳过 %d · 失败 %d", r.Processed, r.Total, r.AutoApplied, r.Recommended, r.Uncertain, r.Skipped, r.Failed),
			Current:        r.CurrentLabel,
			ErrorMessage:   r.ErrorMessage,
			WorkbenchURL:   "/admin/matches?tab=identity",
			WorkbenchLabel: "身份审核",
			PauseURL:       fmt.Sprintf("/admin/ai-review/runs/%d/pause", r.ID),
			ResumeURL:      fmt.Sprintf("/admin/ai-review/runs/%d/resume", r.ID),
			CancelURL:      fmt.Sprintf("/admin/ai-review/runs/%d/cancel", r.ID),
		})
	}

	// 新确认艺人后台自动队列（头像自动补图 / 简介自动补全）
	if a.enrichment != nil {
		imgAQ := a.enrichment.ArtistImageAutoQueueStatus(ctx)
		if imgActive := imgAQ.Pending + imgAQ.Running; imgActive > 0 {
			summary := fmt.Sprintf("新确认艺人自动补图 · 排队 %d", imgActive)
			if imgAQ.CurrentArtist != "" {
				summary += " · 当前：" + imgAQ.CurrentArtist
			}
			if imgAQ.Processed > 0 {
				summary += fmt.Sprintf(" · 本次已处理 %d", imgAQ.Processed)
			}
			if imgAQ.Failed > 0 {
				summary += fmt.Sprintf(" · 失败 %d", imgAQ.Failed)
			}
			out.ActiveAutoQueueCount++
			out.AutoQueues = append(out.AutoQueues, reviewHubAutoQueueItem{
				Key:          "artistImageAuto",
				Label:        "新确认艺人自动补图",
				Active:       imgActive,
				Processed:    imgAQ.Processed,
				Failed:       imgAQ.Failed,
				Current:      imgAQ.CurrentArtist,
				SummaryText:  summary,
				WorkbenchURL: "/admin/matches?tab=avatars",
			})
		} else if imgAQ.Failed > 0 && (len(out.Tasks) > 0 || out.ActiveAutoQueueCount > 0) {
			out.AutoQueues = append(out.AutoQueues, reviewHubAutoQueueItem{
				Key:          "artistImageAuto",
				Label:        "新确认艺人自动补图",
				Active:       0,
				Processed:    imgAQ.Processed,
				Failed:       imgAQ.Failed,
				SummaryText:  fmt.Sprintf("新确认艺人自动补图 · %d 项重试失败", imgAQ.Failed),
				WorkbenchURL: "/admin/matches?tab=avatars",
			})
		}
		bioAQ := a.enrichment.ArtistBiographyAutoQueueStatus(ctx)
		if bioActive := bioAQ.Pending + bioAQ.Running; bioActive > 0 {
			summary := fmt.Sprintf("新确认艺人自动补简介 · 排队 %d", bioActive)
			if bioAQ.CurrentArtist != "" {
				summary += " · 当前：" + bioAQ.CurrentArtist
			}
			if bioAQ.Processed > 0 {
				summary += fmt.Sprintf(" · 本次已处理 %d", bioAQ.Processed)
			}
			if bioAQ.Failed > 0 {
				summary += fmt.Sprintf(" · 失败 %d", bioAQ.Failed)
			}
			out.ActiveAutoQueueCount++
			out.AutoQueues = append(out.AutoQueues, reviewHubAutoQueueItem{
				Key:          "artistBioAuto",
				Label:        "新确认艺人自动补简介",
				Active:       bioActive,
				Processed:    bioAQ.Processed,
				Failed:       bioAQ.Failed,
				Current:      bioAQ.CurrentArtist,
				SummaryText:  summary,
				WorkbenchURL: "/admin/matches?tab=tasks",
			})
		} else if bioAQ.Failed > 0 && (len(out.Tasks) > 0 || out.ActiveAutoQueueCount > 0) {
			// Retain biography auto-queue failure summary while the panel is already
			// visible, without letting historical failures open an idle panel alone.
			out.AutoQueues = append(out.AutoQueues, reviewHubAutoQueueItem{
				Key:          "artistBioAuto",
				Label:        "新确认艺人自动补简介",
				Active:       0,
				Processed:    bioAQ.Processed,
				Failed:       bioAQ.Failed,
				SummaryText:  fmt.Sprintf("新确认艺人自动补简介 · %d 项重试失败", bioAQ.Failed),
				WorkbenchURL: "/admin/matches?tab=tasks",
			})
		}
	}

	return out, hadErr
}

const maxTrackedReviewTasks = 20

type trackedTaskRef struct {
	kind string
	id   int64
}

// canonicalTrackedTaskKind maps client-supplied kind/key tokens against the
// strict whitelist of persistent Review Hub run kinds (each backed by a real
// primary-keyed run row).
func canonicalTrackedTaskKind(raw string) (string, bool) {
	switch strings.TrimSpace(raw) {
	case "enrichment":
		return "enrichment", true
	case "artist", "artistMatch":
		return "artist", true
	case "artistImage", "image":
		return "artistImage", true
	case "artistBio", "bio":
		return "artistBio", true
	case "aiReview", "aiReviewWorks", "aiReviewArtists", "ai":
		return "aiReview", true
	default:
		return "", false
	}
}

// parseTrackedReviewTasks parses bounded, deduplicated tracked=kind:id,... query
// parameters strictly against the persistent run kind whitelist (max 20 entries).
func parseTrackedReviewTasks(r *http.Request) []trackedTaskRef {
	rawParams := r.URL.Query()["tracked"]
	if len(rawParams) == 0 {
		return nil
	}
	seen := make(map[trackedTaskRef]struct{}, maxTrackedReviewTasks)
	out := make([]trackedTaskRef, 0, maxTrackedReviewTasks)
	for _, rawParam := range rawParams {
		for _, tok := range strings.Split(rawParam, ",") {
			if len(out) >= maxTrackedReviewTasks {
				return out
			}
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			rawKind, rawID, ok := strings.Cut(tok, ":")
			if !ok || strings.Contains(rawID, ":") {
				continue
			}
			kind, validKind := canonicalTrackedTaskKind(rawKind)
			if !validKind {
				continue
			}
			id, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
			if err != nil || id <= 0 {
				continue
			}
			ref := trackedTaskRef{kind: kind, id: id}
			if _, dup := seen[ref]; dup {
				continue
			}
			seen[ref] = struct{}{}
			out = append(out, ref)
		}
	}
	return out
}

func trackedRunDiag(status string, failed int, detailAvailable bool, errMsg, diagPrefix string, id int64) (string, bool, string) {
	sanErr := storage.SanitizeAndTruncateError(errMsg, storage.DefaultDiagnosticErrorMaxRunes)
	hasDetail := detailAvailable
	if status == "failed" {
		hasDetail = sanErr != "" || (failed > 0 && detailAvailable)
	}
	diagKey := ""
	if hasDetail && (status == "failed" || failed > 0) {
		diagKey = fmt.Sprintf("%s:%d", diagPrefix, id)
	}
	return sanErr, hasDetail, diagKey
}

func (a *App) lookupTrackedFinishedTasks(ctx context.Context, tracked []trackedTaskRef, active []reviewHubTaskItem) []reviewHubFinishedTask {
	out := []reviewHubFinishedTask{}
	if len(tracked) == 0 {
		return out
	}
	activeSet := make(map[trackedTaskRef]struct{}, len(active))
	for _, item := range active {
		if kind, ok := canonicalTrackedTaskKind(item.Kind); ok {
			activeSet[trackedTaskRef{kind: kind, id: item.ID}] = struct{}{}
		}
	}
	for _, ref := range tracked {
		if _, stillActive := activeSet[ref]; stillActive {
			continue
		}
		switch ref.kind {
		case "enrichment":
			run, err := a.store.DurableEnrichmentRun(ctx, ref.id)
			if err != nil || isActiveReviewTaskStatus(run.Status) {
				continue
			}
			dto := enrichmentRunDTO(run)
			title := fmt.Sprintf("元数据自动增强 #%d · %s", run.ID, enrichmentScopeLabel(dto))
			if run.Force {
				title += " · 强制刷新"
			}
			sanErr, hasDetail, diagKey := trackedRunDiag(run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:enrichment", run.ID)
			out = append(out, reviewHubFinishedTask{
				Key:             "enrichment",
				Kind:            "enrichment",
				ID:              run.ID,
				Title:           title,
				Status:          run.Status,
				StatusLabel:     runStatusLabel(run.Status),
				Failed:          run.Failed,
				ErrorMessage:    sanErr,
				DetailAvailable: hasDetail,
				DiagKey:         diagKey,
				ManageURL:       "/admin/enrichment",
			})
		case "artist":
			run, err := a.store.DurableArtistRun(ctx, ref.id)
			if err != nil || isActiveReviewTaskStatus(run.Status) {
				continue
			}
			sanErr, hasDetail, diagKey := trackedRunDiag(run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:artist", run.ID)
			out = append(out, reviewHubFinishedTask{
				Key:             "artistMatch",
				Kind:            "artist",
				ID:              run.ID,
				Title:           fmt.Sprintf("艺术家身份匹配 #%d · %s", run.ID, artistScanModeLabel(run.ScanMode)),
				Status:          run.Status,
				StatusLabel:     runStatusLabel(run.Status),
				Failed:          run.Failed,
				ErrorMessage:    sanErr,
				DetailAvailable: hasDetail,
				DiagKey:         diagKey,
				ManageURL:       "/admin/matches?tab=tasks",
			})
		case "artistImage":
			run, err := a.store.DurableArtistImageBackfillRun(ctx, ref.id)
			if err != nil || isActiveReviewTaskStatus(run.Status) {
				continue
			}
			title := fmt.Sprintf("头像补全任务 #%d", run.ID)
			if run.Mode != "" {
				title += " · " + artistImageModeLabel(run.Mode)
			}
			sanErr, hasDetail, diagKey := trackedRunDiag(run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:image", run.ID)
			out = append(out, reviewHubFinishedTask{
				Key:             "artistImage",
				Kind:            "artistImage",
				ID:              run.ID,
				Title:           title,
				Status:          run.Status,
				StatusLabel:     runStatusLabel(run.Status),
				Failed:          run.Failed,
				ErrorMessage:    sanErr,
				DetailAvailable: hasDetail,
				DiagKey:         diagKey,
				ManageURL:       "/admin/matches?tab=tasks",
			})
		case "artistBio":
			run, err := a.store.DurableArtistBiographyBackfillRun(ctx, ref.id)
			if err != nil || isActiveReviewTaskStatus(run.Status) {
				continue
			}
			title := fmt.Sprintf("人物简介补全 #%d", run.ID)
			if run.Scope != "" {
				title += " · " + artistBioScopeLabel(run.Scope)
			}
			if run.Mode != "" {
				title += " · " + artistBioModeLabel(run.Mode)
			}
			sanErr, hasDetail, diagKey := trackedRunDiag(run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:bio", run.ID)
			out = append(out, reviewHubFinishedTask{
				Key:             "artistBio",
				Kind:            "artistBio",
				ID:              run.ID,
				Title:           title,
				Status:          run.Status,
				StatusLabel:     runStatusLabel(run.Status),
				Failed:          run.Failed,
				ErrorMessage:    sanErr,
				DetailAvailable: hasDetail,
				DiagKey:         diagKey,
				ManageURL:       "/admin/matches?tab=tasks",
			})
		case "aiReview":
			run, err := a.store.AIReviewRunByID(ctx, ref.id)
			if err != nil || isActiveReviewTaskStatus(run.Status) {
				continue
			}
			key := "aiReviewWorks"
			title := fmt.Sprintf("作品 AI 预审 #%d · %s", run.ID, aiReviewScopeLabel(run.Scope))
			manageURL := "/admin/work-review"
			if isArtistAIReviewScope(run.Scope) {
				key = "aiReviewArtists"
				title = fmt.Sprintf("艺人 AI 预审 #%d · %s", run.ID, aiReviewScopeLabel(run.Scope))
				manageURL = "/admin/matches?tab=tasks"
			}
			sanErr, hasDetail, diagKey := trackedRunDiag(run.Status, run.Failed, run.DetailAvailable, run.ErrorMessage, "run:ai", run.ID)
			out = append(out, reviewHubFinishedTask{
				Key:             key,
				Kind:            "aiReview",
				ID:              run.ID,
				Title:           title,
				Status:          run.Status,
				StatusLabel:     runStatusLabel(run.Status),
				Failed:          run.Failed,
				ErrorMessage:    sanErr,
				DetailAvailable: hasDetail,
				DiagKey:         diagKey,
				ManageURL:       manageURL,
			})
		}
	}
	return out
}

func (a *App) handleReviewHubActiveTasks(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	payload, hadErr := a.loadReviewHubActiveTasks(r.Context(), nil, nil, true)
	if hadErr {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "任务状态暂时不可用，请稍后重试"})
		return
	}
	tracked := parseTrackedReviewTasks(r)
	payload.RecentFinished = a.lookupTrackedFinishedTasks(r.Context(), tracked, payload.Tasks)
	writeJSON(w, http.StatusOK, payload)
}

func (a *App) handleReviewHub(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	session, _ := a.sessions.get(r)

	summary, err := a.store.ReviewHubSummary(ctx)
	if err != nil {
		a.logger.Error("load review hub summary", "error", err)
		http.Error(w, "加载审核中心总览失败", http.StatusInternalServerError)
		return
	}

	chrome := Chrome{
		Username:           session.Username,
		CSRFToken:          session.CSRFToken,
		Nav:                "review-hub",
		ReviewCounts:       summary.Core,
		PendingReviewCount: summary.Core.Total(),
		ReviewCountsLoaded: true,
	}

	worksScopes := []string{"works_all", "albums", "tracks", "works", "series"}
	artistScopes := []string{"artists_all", "artist_matches", "credit_splits"}
	aiConfigured, aiEnabled, activeWorksAI, lastWorksAI := a.aiReviewMeta(ctx, worksScopes)
	_, _, activeArtistAI, lastArtistAI := a.aiReviewMeta(ctx, artistScopes)

	ring2Total := summary.AcquisitionAttentionCount
	if summary.DiscoveryRGReady {
		ring2Total += summary.DiscoveryMappingCount + summary.DiscoveryPossibleCount
	}

	activeTasks, _ := a.loadReviewHubActiveTasks(ctx, activeWorksAI, activeArtistAI, false)
	data := reviewHubPageData{
		Chrome:            chrome,
		Notice:            r.URL.Query().Get("notice"),
		Summary:           summary,
		ActiveTasks:       activeTasks,
		AvatarPreviews:    a.buildReviewHubAvatarPreviews(summary.AvatarPreviewCandidates),
		AIConfigured:      aiConfigured,
		AIReviewEnabled:   aiEnabled,
		ActiveWorksAIRun:  activeWorksAI,
		LastWorksAIRun:    lastWorksAI,
		ActiveArtistAIRun: activeArtistAI,
		LastArtistAIRun:   lastArtistAI,
		UndoItems:         a.loadReviewHubUndoItems(ctx),
		NextQueue:         chrome.NextReviewQueueFor(""),
		Ring2Total:        ring2Total,
		OpsItems:          a.loadReviewHubOpsItems(ctx, summary),
	}

	a.render(w, http.StatusOK, "review-center.html", data)
}
