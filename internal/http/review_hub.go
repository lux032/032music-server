package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/storage"
)

type reviewHubUndoItem struct {
	KindLabel    string
	Title        string
	TargetURL    string
	Detail       string
	RevertAction string
	SortTime     time.Time
}

type reviewHubOpsItem struct {
	Title       string
	Subtitle    string
	URL         string
	ActionLabel string
	Tone        string // "warn" | "danger"
}

type reviewHubPageData struct {
	Chrome
	Notice  string
	Summary storage.ReviewHubSummary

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
	return d.Summary.Core.Total() > 0 ||
		d.ActiveWorksAIRun != nil ||
		d.ActiveArtistAIRun != nil ||
		len(d.UndoItems) > 0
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

func (a *App) loadReviewHubOpsItems(ctx context.Context, summary storage.ReviewHubSummary) []reviewHubOpsItem {
	var ops []reviewHubOpsItem

	if summary.UnreferencedWorksCount > 0 {
		ops = append(ops, reviewHubOpsItem{
			Title:       fmt.Sprintf("受保护但无引用作品（%d 部）", summary.UnreferencedWorksCount),
			Subtitle:    "原位于作品浏览页顶部，已收拢至此便于集中复核删除或重新关联。",
			URL:         "/admin/works#unreferenced-works",
			ActionLabel: "前往处理",
			Tone:        "warn",
		})
	}
	if summary.MissingFilesCount > 0 {
		ops = append(ops, reviewHubOpsItem{
			Title:       fmt.Sprintf("缺失音频文件（%d 个）", summary.MissingFilesCount),
			Subtitle:    "对应曲目已对浏览页隐藏，放回文件重扫可恢复或手动清理。",
			URL:         "/admin/library/missing",
			ActionLabel: "查看与清理",
			Tone:        "warn",
		})
	}

	if snap, err := a.audioAnalysisSnapshot(ctx); err != nil {
		a.logger.Warn("review hub audio analysis snapshot", "error", err)
		ops = append(ops, reviewHubOpsItem{
			Title:       "声学分析状态暂时不可用",
			Subtitle:    "无法读取声学分析失败统计，请进入声学分析页核对。",
			URL:         audioAnalysisPath,
			ActionLabel: "前往核对",
			Tone:        "warn",
		})
	} else if snap.Stats != nil && (snap.Stats.PermanentFailures > 0 || snap.Stats.RetryPending > 0) {
		tone := "warn"
		if snap.Stats.PermanentFailures > 0 {
			tone = "danger"
		}
		ops = append(ops, reviewHubOpsItem{
			Title:       "声学分析失败：" + formatFailureSummary(snap.Stats.PermanentFailures, snap.Stats.RetryPending, "永久失败", "等待重试"),
			Subtitle:    "永久失败曲目在文件变化前不再自动重试，可在声学分析页查看错误或手动重试。",
			URL:         audioAnalysisPath,
			ActionLabel: "查看失败",
			Tone:        tone,
		})
	}

	if snap, err := a.aiTaggingSnapshot(ctx); err != nil {
		a.logger.Warn("review hub ai tagging snapshot", "error", err)
		ops = append(ops, reviewHubOpsItem{
			Title:       "AI 打标状态暂时不可用",
			Subtitle:    "无法读取 AI 打标失败统计，请进入打标页核对。",
			URL:         aiTaggingPath,
			ActionLabel: "前往核对",
			Tone:        "warn",
		})
	} else if snap.Stats != nil && (snap.Stats.Permanent > 0 || snap.Stats.RetryPending > 0) {
		tone := "warn"
		if snap.Stats.Permanent > 0 {
			tone = "danger"
		}
		ops = append(ops, reviewHubOpsItem{
			Title:       "AI 打标失败：" + formatFailureSummary(snap.Stats.Permanent, snap.Stats.RetryPending, "暂停重试", "等待自动重试"),
			Subtitle:    "可在 AI 打标页查看错误详情并手动重试失败曲目。",
			URL:         aiTaggingPath,
			ActionLabel: "查看失败",
			Tone:        tone,
		})
	}

	if snap, err := a.loudnessSnapshot(ctx); err != nil {
		a.logger.Warn("review hub loudness snapshot", "error", err)
		ops = append(ops, reviewHubOpsItem{
			Title:       "响度分析状态暂时不可用",
			Subtitle:    "无法读取响度分析失败统计，请进入响度分析页核对。",
			URL:         loudnessPath,
			ActionLabel: "前往核对",
			Tone:        "warn",
		})
	} else if snap.Stats != nil && (snap.Stats.PermanentFailures > 0 || snap.Stats.RetryPending > 0) {
		tone := "warn"
		if snap.Stats.PermanentFailures > 0 {
			tone = "danger"
		}
		ops = append(ops, reviewHubOpsItem{
			Title:       "响度测量失败：" + formatFailureSummary(snap.Stats.PermanentFailures, snap.Stats.RetryPending, "无法分析", "等待重试"),
			Subtitle:    "无法分析的曲目可能静音或损坏，文件变化前不再自动重试。",
			URL:         loudnessPath,
			ActionLabel: "查看失败",
			Tone:        tone,
		})
	}

	if lfm, err := a.store.LastFMScrobbleSettings(ctx); err != nil {
		a.logger.Warn("review hub lastfm settings", "error", err)
	} else {
		loveStats, loveErr := a.store.LastFMLoveQueueStats(ctx)
		if loveErr != nil {
			a.logger.Warn("review hub lastfm love stats", "error", loveErr)
		}
		lastErr := strings.TrimSpace(lfm.LastError)
		loveLastErr := strings.TrimSpace(lfm.LastLoveError)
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
		lastErr := strings.TrimSpace(lb.LastError)
		loveLastErr := strings.TrimSpace(lb.LastLoveError)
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
			})
		}
	}

	return ops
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

	data := reviewHubPageData{
		Chrome:            chrome,
		Notice:            r.URL.Query().Get("notice"),
		Summary:           summary,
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
