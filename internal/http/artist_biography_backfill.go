package httpapi

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/lux032/032music-server/internal/enrichment"
	"github.com/lux032/032music-server/internal/storage"
)

// 人物简介补全的页面视图与管理路由。复用匹配任务 run-card 标记与 admin.js
// 轮询约定（data-run-kind="artistBio"）。

type artistBiographyRunView struct {
	ID                  int64  `json:"id"`
	Status              string `json:"status"`
	Mode                string `json:"mode"`
	Scope               string `json:"scope"`
	Total               int    `json:"total"`
	Processed           int    `json:"processed"`
	Filled              int    `json:"filled"`
	Missing             int    `json:"missing"`
	Skipped             int    `json:"skipped"`
	Failed              int    `json:"failed"`
	RecordedFailedCount int    `json:"recordedFailedCount"`
	DetailAvailable     bool   `json:"detailAvailable"`
	Current             string `json:"current"`
	ErrorMessage        string `json:"errorMessage"`
	PauseReason         string `json:"pauseReason"`
	WaitSource          string `json:"waitSource"`
	WaitingUntil        string `json:"waitingUntil"`
	WaitTotalMS         int64  `json:"waitTotalMs"`
	CreatedAt           string `json:"createdAt"`
	FinishedAt          string `json:"finishedAt"`
	Duration            string `json:"duration"`
	Resumable           bool   `json:"resumable"`
}

func artistBiographyRunDTO(r storage.ArtistBiographyBackfillRun) artistBiographyRunView {
	return artistBiographyRunView{
		ID:                  r.ID,
		Status:              r.Status,
		Mode:                r.Mode,
		Scope:               storage.NormalizeArtistBiographyBackfillScope(r.Scope),
		Total:               r.Total,
		Processed:           r.Processed,
		Filled:              r.Filled,
		Missing:             r.Missing,
		Skipped:             r.Skipped,
		Failed:              r.Failed,
		RecordedFailedCount: r.RecordedFailedCount,
		DetailAvailable:     r.DetailAvailable,
		Current:             r.Current,
		ErrorMessage:        storage.SanitizeAndTruncateError(r.ErrorMessage, storage.DefaultDiagnosticErrorMaxRunes),
		PauseReason:         r.PauseReason,
		WaitSource:          r.WaitSource,
		WaitingUntil:        r.WaitingUntil,
		WaitTotalMS:         r.WaitTotalMS,
		CreatedAt:           r.CreatedAt,
		FinishedAt:          r.FinishedAt,
		Duration:            formatRunDuration(r.CreatedAt, r.FinishedAt),
		Resumable:           r.Status == "paused",
	}
}

// artistBiographyBackfillView 是 /admin/matches 页“人物简介补全”区块的
// 数据：歌手/幕后分项与汇总统计（只读 DB）以及活动/最近任务与历史列表。
type artistBiographyBackfillView struct {
	Missing, Total                   int
	PerformerMissing, PerformerTotal int
	CreditMissing, CreditTotal       int
	Active                           *artistBiographyRunView
	Last                             *artistBiographyRunView
	History                          []artistBiographyRunView
}

func (a *App) artistBiographyRunError(w http.ResponseWriter, err error) {
	if errors.Is(err, storage.ErrArtistBiographyBackfillState) || errors.Is(err, enrichment.ErrRunNotActive) {
		http.Error(w, "任务状态已变化或有其他活动任务", 409)
	} else if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "任务不存在", 404)
	} else {
		a.logger.Error("artist biography backfill request", "error", err)
		http.Error(w, "任务操作失败，请稍后重试", 500)
	}
}

// handleStartArtistBiographyBackfill 启动一轮歌手简介补全。已有活动或暂停
// 任务、没有候选时都以 notice 反馈，不报错页。
func (a *App) handleStartArtistBiographyBackfill(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), "/admin/matches")
	if a.enrichment == nil {
		redirectWithNotice(w, r, returnTo, "任务服务不可用")
		return
	}
	mode := storage.NormalizeArtistBiographyBackfillMode(r.FormValue("mode"))
	rawScope := strings.TrimSpace(r.FormValue("scope"))
	if rawScope == "" {
		rawScope = "all"
	}
	scope := storage.NormalizeArtistBiographyBackfillScope(rawScope)
	if _, err := a.enrichment.StartArtistBiographyBackfillWithOptions(r.Context(), mode, scope); err != nil {
		message := "启动补全失败，请稍后重试"
		switch {
		case errors.Is(err, enrichment.ErrNoArtistBiographyBackfillCandidates):
			message = "没有需要补全简介的人员"
		case errors.Is(err, storage.ErrArtistBiographyBackfillState) || errors.Is(err, enrichment.ErrRunNotActive):
			message = "已有活动或暂停中的补全任务，请查看任务并手动继续"
			if run, e := a.store.UnfinishedArtistBiographyBackfillRun(r.Context()); e == nil && storage.ArtistBiographyBackfillAutoResumeEligible(run) {
				message = autoResumeNotice(run.WaitingUntil)
			}
		default:
			a.logger.Error("start artist biography backfill", "error", err)
		}
		redirectWithNotice(w, r, returnTo, message)
		return
	}
	scopeLabel := artistBioScopeLabel(scope)
	notice := fmt.Sprintf("人物简介补全任务已启动（%s）", scopeLabel)
	switch mode {
	case "retranslate":
		notice = fmt.Sprintf("已有简介重译任务已启动（%s，复用本地缓存）", scopeLabel)
	case "rescan_all":
		notice = fmt.Sprintf("人物简介全量重扫任务已启动（%s，按新策略重新抓取并翻译）", scopeLabel)
	}
	redirectWithNotice(w, r, returnTo, notice)
}

func (a *App) handlePauseArtistBiographyBackfill(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if a.enrichment == nil {
		http.Error(w, "任务服务不可用", 503)
		return
	}
	if err := a.enrichment.PauseArtistBiographyBackfill(parseInt64(r.PathValue("id"))); err != nil {
		a.artistBiographyRunError(w, err)
		return
	}
	redirectWithNotice(w, r, safeAdminReturnTo(r.FormValue("returnTo"), "/admin/matches"), "补全任务已暂停，可手动继续")
}

func (a *App) handleResumeArtistBiographyBackfill(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if a.enrichment == nil {
		http.Error(w, "任务服务不可用", 503)
		return
	}
	if err := a.enrichment.ResumeArtistBiographyBackfill(r.Context(), parseInt64(r.PathValue("id"))); err != nil {
		a.artistBiographyRunError(w, err)
		return
	}
	redirectWithNotice(w, r, safeAdminReturnTo(r.FormValue("returnTo"), "/admin/matches"), "补全任务已继续，已处理对象不会重复")
}

func (a *App) handleCancelArtistBiographyBackfill(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if a.enrichment == nil {
		http.Error(w, "任务服务不可用", 503)
		return
	}
	if err := a.enrichment.CancelArtistBiographyBackfill(parseInt64(r.PathValue("id"))); err != nil {
		a.artistBiographyRunError(w, err)
		return
	}
	redirectWithNotice(w, r, safeAdminReturnTo(r.FormValue("returnTo"), "/admin/matches"), "补全任务已停止")
}

// handleActiveArtistBiographyBackfill 是 run-card 轮询端点：返回当前未完成
// （running/queued/paused）的补全任务，没有时 run 为 null。
func (a *App) handleActiveArtistBiographyBackfill(w http.ResponseWriter, r *http.Request) {
	run, err := a.store.UnfinishedArtistBiographyBackfillRun(r.Context())
	if errors.Is(err, sql.ErrNoRows) {
		writeArtistJSON(w, map[string]any{"run": nil})
		return
	}
	if err != nil {
		a.artistBiographyRunError(w, err)
		return
	}
	writeArtistJSON(w, map[string]any{"run": artistBiographyRunDTO(run)})
}

func (a *App) handleArtistBiographyAutoQueueStatus(w http.ResponseWriter, r *http.Request) {
	var status enrichment.ArtistBiographyAutoQueueStatus
	if a.enrichment != nil {
		status = a.enrichment.ArtistBiographyAutoQueueStatus(r.Context())
	} else if st, err := a.store.ArtistBiographyAutoQueueStats(r.Context()); err == nil {
		status = enrichment.ArtistBiographyAutoQueueStatus{
			Pending: st.Pending,
			Running: st.Running,
			Failed:  st.Failed,
		}
	}
	payload := map[string]any{"autoQueue": status}
	if status.Failed == 1 {
		if single := a.loadSingleBioAutoQueueFailure(r.Context()); single != nil {
			payload["singleFailure"] = single
		}
	}
	writeArtistJSON(w, payload)
}
