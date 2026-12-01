package enrichment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/lux032/032music-server/internal/netfetch"
	"github.com/lux032/032music-server/internal/storage"
)

// B+2 已匹配艺术家头像补全：持久化 run+items、启动恢复、逐项 claim、
// 暂停/继续/停止、限流等待预算与自动恢复。与身份匹配 durable run 互为独立
// 任务（可同时运行），带宽共享由现有来源限流原语保证（waitMBRateLimit 的
// 请求间隔、blockedUntil 共享冷却桶）；补全绝不改写身份，也绝不进入身份
// 匹配 run 的等待预算通道。

// ErrNoArtistImageBackfillCandidates 表示当前没有需要补全头像的艺术家。
var ErrNoArtistImageBackfillCandidates = errors.New("没有需要补全头像的艺术家")

// artistImageBackfillInterval 是逐项之间的请求间隔（下载与 Last.fm 查询
// 没有自带的请求间隔限制器，这里是唯一的节奏控制）；测试用 fake clock 观测。
const artistImageBackfillInterval = 300 * time.Millisecond

// hasValidArtistImage 报告艺术家当前是否已有有效头像（自定义或磁盘文件
// 确实存在的自动缓存）。“缓存行在、文件丢”按缺失处理（Medium-5 自愈）。
// 只读本地状态，不访问网络。
func (m *Manager) hasValidArtistImage(ctx context.Context, artistID int64) (bool, error) {
	path, _, isCustom, err := m.store.ArtistImagePath(ctx, artistID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if isCustom {
		// DB 级候选已排除自定义头像；这里兜底并发竞态：视作“已有图”。
		return true, nil
	}
	// cache_path 可能为相对路径（数据目录相对配置时）：按现状 as-is 解析，
	// 与 handleArtistImage 的读盘行为保持一致。
	if _, statErr := os.Stat(path); statErr == nil {
		return true, nil
	}
	return false, nil
}

// scanArtistImageBackfill 批量列出 D50 候选并做磁盘存在性检查（一次 SQL
// 取全部候选的有效缓存路径，循环内只做 os.Stat，避免逐艺术家 N+1 查询）。
// 返回候选总数、本地有效缓存数与缺失候选列表。只读 DB 与磁盘，不访问网络。
func (m *Manager) scanArtistImageBackfill(ctx context.Context) (total, cached int, missing []storage.ArtistImageBackfillCandidate, err error) {
	return m.scanArtistImageBackfillForMode(ctx, "matched")
}

func (m *Manager) scanArtistImageBackfillForMode(ctx context.Context, mode string) (total, cached int, missing []storage.ArtistImageBackfillCandidate, err error) {
	rows, err := m.store.ArtistImageBackfillCacheScanForMode(ctx, mode)
	if err != nil {
		return 0, 0, nil, err
	}
	var cachedFiles map[string]struct{}
	cleanImgDir := ""
	if m.imageDirectory != "" {
		cleanImgDir = filepath.Clean(m.imageDirectory)
		if entries, readErr := os.ReadDir(cleanImgDir); readErr == nil {
			cachedFiles = make(map[string]struct{}, len(entries))
			for _, e := range entries {
				if !e.IsDir() {
					cachedFiles[e.Name()] = struct{}{}
				}
			}
		}
	}
	auditMode := storage.IsArtistImageAuditMode(mode)
	auditForce := storage.NormalizeArtistImageBackfillMode(mode) == "audit_force"
	for _, row := range rows {
		total++
		hasFile := false
		if row.CachePath != "" {
			if cachedFiles != nil && filepath.Clean(filepath.Dir(row.CachePath)) == cleanImgDir {
				if _, ok := cachedFiles[filepath.Base(row.CachePath)]; ok {
					hasFile = true
				}
			} else if _, statErr := os.Stat(row.CachePath); statErr == nil {
				hasFile = true
			}
		}
		if hasFile {
			cached++
			if auditMode {
				if !auditForce && row.ContentHash != "" && row.ContentHash == row.ReviewedKeepHash {
					continue
				}
				missing = append(missing, row.Candidate)
			}
			continue
		}
		if auditMode && !auditForce && row.MissingCooldown {
			continue
		}
		missing = append(missing, row.Candidate)
	}
	return total, cached, missing, nil
}

// ArtistImageBackfillStats 统计已确认身份且无自定义头像的艺术家中，本地
// 有效头像的覆盖情况。只读 DB 与磁盘，不访问网络。
func (m *Manager) ArtistImageBackfillStats(ctx context.Context) (cached, total int, err error) {
	total, cached, _, err = m.scanArtistImageBackfill(ctx)
	return cached, total, err
}

// EnrichAutoConfirmedArtist queues the newly confirmed artist for background
// AI-gated avatar acquisition (or unaudited-avatar review) and refreshes
// missing biographies for both performers and behind-the-scenes credits.
// Used after AI auto-confirmation so its behavior matches automatic matching.
func (m *Manager) EnrichAutoConfirmedArtist(ctx context.Context, artistID int64) {
	if !m.QueueAutoConfirmedArtistImage(ctx, artistID, "inline_ai") {
		valid, err := m.hasValidArtistImage(ctx, artistID)
		if err == nil && !valid {
			imgCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if imgErr := m.RefreshConfirmedArtistImage(imgCtx, artistID); imgErr != nil && !errors.Is(imgErr, sql.ErrNoRows) {
				m.logger.Warn("ai artist image refresh failed", "artistId", artistID, "error", RedactSourceError(imgErr))
			}
			cancel()
			m.cacheAutoMatchedArtistImage(ctx, artistID)
		}
	}
	m.QueueAutoConfirmedArtistBiography(ctx, artistID, "inline_ai")
}

// cacheAutoMatchedArtistImage fills a missing avatar after the identity commits.
func (m *Manager) cacheAutoMatchedArtistImage(ctx context.Context, artistID int64) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := m.cacheMissingMatchedArtistImage(ctx, artistID); err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, storage.ErrArtistImageBackfillState) {
		m.logger.Warn("cache artist image after automatic match", "artistId", artistID, "error", RedactSourceError(err))
	}
}

func (m *Manager) cacheMissingMatchedArtistImage(ctx context.Context, artistID int64) error {
	if _, err := m.store.ArtistImageBackfillSubject(ctx, artistID); err != nil {
		return err
	}
	if valid, err := m.hasValidArtistImage(ctx, artistID); valid || err != nil {
		return err
	}
	if _, _, _, err := m.store.ArtistImageIdentitySource(ctx, artistID); err != nil {
		return err
	}
	profiles, err := m.store.ArtistImageProfileSources(ctx, artistID)
	if err != nil {
		return err
	}
	for _, prof := range profiles {
		p := prof
		saveProfile := func(image storage.ArtistImageInput) error {
			return m.store.SaveAutoMatchedArtistImage(ctx, image, p.Source, p.ExternalID, p.RemoteURL)
		}
		err = m.cacheArtistProfileImage(ctx, artistID, p.Source, p.RemoteURL, saveProfile)
		if err == nil || asRateLimited(err) != nil || errors.Is(err, storage.ErrArtistImageBackfillState) || ctx.Err() != nil {
			return err
		}
		m.logger.Debug("stored artist image unavailable after automatic match", "artistId", artistID, "source", p.Source, "error", RedactSourceError(err))
	}
	settings, err := m.store.ArtistImageSettings(ctx)
	if err != nil {
		return err
	}
	if !settings.DeezerEnabled && !settings.BangumiEnabled && (!settings.FanartEnabled || settings.FanartAPIKey == "") {
		return nil
	}
	anchor, err := m.store.ArtistBiographyAnchor(ctx, artistID)
	if err != nil {
		return err
	}
	saveFallback := func(image storage.ArtistImageInput, guardSource, guardExternalID string) error {
		return m.store.SaveAutoMatchedArtistImage(ctx, image, guardSource, guardExternalID, "")
	}
	outcome, errText, rate, _ := m.processStructuredArtistImageFallback(ctx, artistID, anchor, settings, false, saveFallback)
	if rate != nil {
		return rate
	}
	if outcome == "failed" {
		return errors.New(errText)
	}
	return nil
}

// StartArtistImageBackfill 启动一轮持久化头像补全：候选为已确认身份、未
// 合并、本人与合并来源均无自定义头像且本地无有效缓存的艺术家。已有活动
// 或暂停中的补全任务时返回 storage.ErrArtistImageBackfillState。
func (m *Manager) StartArtistImageBackfill(ctx context.Context) (int64, error) {
	return m.StartArtistImageBackfillWithMode(ctx, "matched")
}

// StartArtistImageBackfillWithMode 按指定模式启动头像补全：
//   - matched: 仅已确认身份艺人，使用已启用图源
//   - all: 全库缺图艺人，依次尝试 Tier 1-2 结构化图源（及已开启的 Tier 3-4）
//   - web_fallback: 全库缺图艺人，强制启用 Tier 3 联网搜索 + AI 选图兜底
//   - rescan_all: 全库缺图艺人，忽略负缓存冷却期强制重扫
func (m *Manager) StartArtistImageBackfillWithMode(ctx context.Context, mode string) (int64, error) {
	mode = storage.NormalizeArtistImageBackfillMode(mode)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.imageBackfillRunning {
		return 0, ErrRunNotActive
	}
	if _, err := m.store.UnfinishedArtistImageBackfillRun(ctx); err == nil {
		return 0, storage.ErrArtistImageBackfillState
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	_, _, items, err := m.scanArtistImageBackfillForMode(ctx, mode)
	if err != nil {
		return 0, err
	}
	if len(items) == 0 {
		return 0, ErrNoArtistImageBackfillCandidates
	}
	runID, err := m.store.CreateArtistImageBackfillRunWithMode(ctx, mode, items)
	if err != nil {
		return 0, err
	}
	m.launchArtistImageBackfillLocked(runID)
	return runID, nil
}

func (m *Manager) launchArtistImageBackfillLocked(runID int64) {
	ctx, cancel := context.WithCancel(m.baseCtx)
	done := make(chan struct{})
	m.imageBackfillRunning = true
	m.imageBackfillRunID = runID
	m.imageBackfillCancel = cancel
	m.imageBackfillDone = done
	m.goBackground("artist-image-backfill", func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				m.artistImageBackfillFailure(runID, fmt.Errorf("worker panic: %v", recovered))
			}
			cancel()
			m.mu.Lock()
			m.imageBackfillRunning = false
			m.imageBackfillRunID = 0
			m.imageBackfillCancel = nil
			m.mu.Unlock()
			close(done)
		}()
		m.executeArtistImageBackfill(ctx, runID)
	})
}

func (m *Manager) artistImageBackfillFailure(runID int64, err error) {
	sanitized := RedactSourceError(err)
	errMsg := ""
	if sanitized != nil {
		errMsg = storage.SanitizeAndTruncateError(sanitized.Error(), storage.DefaultDiagnosticErrorMaxRunes)
	}
	m.logger.Error("artist image backfill persistence/execution failed", "runId", runID, "error", sanitized)
	if e := m.store.TransitionArtistImageBackfillRunWithError(context.Background(), runID, "pause", "storage_or_runtime_error", errMsg); e != nil && !errors.Is(e, storage.ErrArtistImageBackfillState) {
		m.logger.Error("pause artist image backfill failed", "runId", runID, "error", e)
	}
}

func (m *Manager) executeArtistImageBackfill(ctx context.Context, runID int64) {
	run, err := m.store.DurableArtistImageBackfillRun(ctx, runID)
	if err != nil {
		if ctx.Err() == nil {
			m.artistImageBackfillFailure(runID, err)
		} else if m.baseCtx.Err() != nil {
			m.pauseArtistImageBackfillShutdown(runID)
		}
		return
	}
	runMode := storage.NormalizeArtistImageBackfillMode(run.Mode)
	for {
		if ctx.Err() != nil {
			if m.baseCtx.Err() != nil {
				m.pauseArtistImageBackfillShutdown(runID)
			}
			return
		}
		item, err := m.store.ClaimArtistImageBackfillItem(ctx, runID)
		if errors.Is(err, sql.ErrNoRows) {
			if e := m.store.TransitionArtistImageBackfillRun(context.Background(), runID, "complete", ""); e != nil {
				m.artistImageBackfillFailure(runID, e)
			}
			return
		}
		if err != nil {
			if !errors.Is(err, storage.ErrArtistImageBackfillState) {
				m.artistImageBackfillFailure(runID, err)
			}
			return
		}
		checkpoint := storage.ArtistImageBackfillCheckpoint{RunID: runID, ItemID: item.ID, ClaimToken: item.ClaimToken}
		rateAttempts := 0
		for {
			outcome, errText, rate := m.processArtistImageBackfillItem(ctx, checkpoint, item, runMode)
			if ctx.Err() != nil {
				if m.baseCtx.Err() != nil {
					m.pauseArtistImageBackfillShutdown(runID)
				}
				return
			}
			if rate != nil {
				if !rate.CooldownOnly {
					rateAttempts++
				}
				deadline := m.clockNow().Add(rateLimitBackoff(rateAttempts))
				if shared := m.sourceBlockedUntil(rate.Source); shared.After(deadline) {
					deadline = shared
				}
				if e := m.store.RecordArtistImageBackfillWait(ctx, checkpoint, rate.Source, deadline, 0, !rate.CooldownOnly); e != nil {
					if errors.Is(e, storage.ErrArtistImageBackfillBudget) {
						// 预算耗尽已持久化暂停：到点后自动继续，不再等人。
						m.scheduleArtistImageBackfillAutoResume(runID)
					} else if !errors.Is(e, storage.ErrArtistImageBackfillState) {
						m.artistImageBackfillFailure(runID, e)
					}
					return
				}
				if e := m.waitArtistImageBackfill(ctx, checkpoint, rate.Source, deadline); e != nil {
					return
				}
				continue
			}
			if e := m.store.CompleteArtistImageBackfillItem(ctx, checkpoint, outcome, errText); e != nil {
				// P2-1：状态冲突是人工暂停/停止/恢复抢先落地的预期竞态（item
				// 保留 in_progress 断点，恢复后重算），正常退出，绝不记 ERROR。
				if errors.Is(e, storage.ErrArtistImageBackfillState) {
					return
				}
				m.artistImageBackfillFailure(runID, e)
				return
			}
			break
		}
		// 逐项间隔是下载与 Last.fm 查询唯一的节奏控制；取消即停。
		if m.sleep(ctx, artistImageBackfillInterval) != nil {
			if m.baseCtx.Err() != nil {
				m.pauseArtistImageBackfillShutdown(runID)
			}
			return
		}
	}
}

func (m *Manager) pauseArtistImageBackfillShutdown(runID int64) {
	if e := m.store.TransitionArtistImageBackfillRun(context.Background(), runID, "pause", "shutdown"); e != nil && !errors.Is(e, storage.ErrArtistImageBackfillState) {
		m.logger.Error("pause shutdown artist image backfill", "error", e)
	}
}

// processArtistImageBackfillItem 处理一个补全项：先实时复查资格（合并/身份
// 解除/并发自定义头像/已补齐），优先尝试已确认身份的图片，然后按设置
// 尝试补充图源。限流以 RateLimitError 返回供
// run 循环等待重试，其余失败归入各终态 outcome。
func (m *Manager) processArtistImageBackfillItem(ctx context.Context, checkpoint storage.ArtistImageBackfillCheckpoint, item storage.ArtistImageBackfillItem, runMode string) (outcome, errText string, rate *RateLimitError) {
	runMode = storage.NormalizeArtistImageBackfillMode(runMode)
	if _, err := m.store.ArtistImageBackfillSubjectForMode(ctx, item.ArtistID, runMode); errors.Is(err, sql.ErrNoRows) {
		return "skipped", "状态已变化（已合并/身份解除/出现自定义头像）", nil
	} else if err != nil {
		return "failed", err.Error(), nil
	}
	valid, err := m.hasValidArtistImage(ctx, item.ArtistID)
	if err != nil {
		return "failed", err.Error(), nil
	}
	if valid {
		if !storage.IsArtistImageAuditMode(runMode) {
			return "skipped", "已有有效头像", nil
		}
		return m.processAuditedArtistImageItem(ctx, checkpoint, item.ArtistID, runMode == "audit_force")
	}

	// When VLM visual verification is enabled, route missing-artist acquisition
	// through the unified Tier 1 -> Tier 2 -> Tier 3 AI gate so bad structured
	// avatars (album covers / logos) are blocked before entering cache.
	if imgSt, stErr := m.store.ArtistImageSettings(ctx); stErr == nil && imgSt.VisionEnabled {
		webAllowed := runMode == "web_fallback" || storage.IsArtistImageAuditMode(runMode) || imgSt.WebFallbackEnabled
		cp := checkpoint
		return m.acquireArtistAvatarWithAIGate(ctx, item.ArtistID, avatarAcquireOptions{
			Checkpoint:        &cp,
			RunMode:           runMode,
			AllowWebFallback:  webAllowed,
			RespectRunBudget:  true,
			RequireVLM:        true,
			RefreshProfiles:   true,
			RecordMissCooling: true,
		})
	}

	// Tier 1: 已确认身份的库存 URL 与 MusicBrainz/Last.fm 刷新
	profiles, err := m.store.ArtistImageProfileSources(ctx, item.ArtistID)
	if err != nil {
		return "failed", err.Error(), nil
	}
	var tier1TransientErr bool
	for _, prof := range profiles {
		if m.testImageBackfillHook != nil {
			m.testImageBackfillHook(item.ArtistID)
		}
		p := prof
		save := func(image storage.ArtistImageInput) error {
			return m.store.SaveArtistImageGuarded(ctx, image, p.Source, p.ExternalID, p.RemoteURL, &checkpoint)
		}
		if dlErr := m.cacheArtistProfileImage(ctx, item.ArtistID, p.Source, p.RemoteURL, save); dlErr != nil {
			if rateErr := asRateLimited(dlErr); rateErr != nil {
				if runMode == "matched" {
					return "", "", rateErr
				}
				tier1TransientErr = true
				continue
			}
			if errors.Is(dlErr, storage.ErrArtistImageBackfillState) {
				return "skipped", "状态已变化，写入被安全拒绝", nil
			}
			tier1TransientErr = true
		} else {
			return "cached", "", nil
		}
	}
	if len(profiles) == 0 {
		queryErr := m.queryConfirmedArtistImageURL(ctx, item.ArtistID, &checkpoint, true)
		if queryErr != nil {
			if rateErr := asRateLimited(queryErr); rateErr != nil {
				return "", "", rateErr
			}
			if errors.Is(queryErr, storage.ErrArtistImageBackfillState) {
				return "skipped", "身份或任务状态已变化，资料未写入", nil
			}
			if !errors.Is(queryErr, sql.ErrNoRows) {
				if runMode == "matched" {
					return "failed", RedactSourceError(queryErr).Error(), nil
				}
				tier1TransientErr = true
			}
		} else {
			refreshedProfiles, pErr := m.store.ArtistImageProfileSources(ctx, item.ArtistID)
			if pErr != nil {
				return "failed", pErr.Error(), nil
			}
			for _, prof := range refreshedProfiles {
				if m.testImageBackfillHook != nil {
					m.testImageBackfillHook(item.ArtistID)
				}
				p := prof
				save := func(image storage.ArtistImageInput) error {
					return m.store.SaveArtistImageGuarded(ctx, image, p.Source, p.ExternalID, p.RemoteURL, &checkpoint)
				}
				if dlErr := m.cacheArtistProfileImage(ctx, item.ArtistID, p.Source, p.RemoteURL, save); dlErr != nil {
					if rateErr := asRateLimited(dlErr); rateErr != nil {
						if runMode == "matched" {
							return "", "", rateErr
						}
						tier1TransientErr = true
						continue
					}
					if errors.Is(dlErr, storage.ErrArtistImageBackfillState) {
						return "skipped", "状态已变化，写入被安全拒绝", nil
					}
					tier1TransientErr = true
				} else {
					return "cached", "", nil
				}
			}
		}
	}

	return m.processComprehensiveArtistImageFallback(ctx, checkpoint, item.ArtistID, runMode, tier1TransientErr)
}

// processAuditedArtistImageItem executes Phase 1 (multimodal audit of existing
// cached avatar) and, on high-confidence invalid verdict, Phase 2 (Tier 1-3
// re-acquisition + VLM verification + replacement or 1.A clearance).
func (m *Manager) processAuditedArtistImageItem(ctx context.Context, checkpoint storage.ArtistImageBackfillCheckpoint, artistID int64, force bool) (outcome, errText string, rate *RateLimitError) {
	return m.processAuditedArtistImageItemOpt(ctx, &checkpoint, artistID, force, true)
}

func (m *Manager) processAuditedArtistImageItemOpt(ctx context.Context, checkpoint *storage.ArtistImageBackfillCheckpoint, artistID int64, force bool, respectRunBudget bool) (outcome, errText string, rate *RateLimitError) {
	imgSettings, err := m.store.ArtistImageSettings(ctx)
	if err != nil {
		return "failed", err.Error(), nil
	}
	eff, err := m.store.ArtistEffectiveImageCache(ctx, artistID)
	if errors.Is(err, sql.ErrNoRows) {
		return "skipped", "缓存状态已变化", nil
	}
	if err != nil {
		return "failed", err.Error(), nil
	}
	if !force && eff.ContentHash != "" {
		if rev, ok, rErr := m.store.ArtistImageReviewByArtist(ctx, artistID); rErr == nil && ok && rev.Verdict == "keep" && rev.ImageHash == eff.ContentHash {
			return "skipped", "当前头像已审查通过", nil
		}
	}
	if m.testImageBackfillHook != nil {
		m.testImageBackfillHook(artistID)
	}
	audit, auditErr := m.auditExistingArtistAvatar(ctx, artistID, eff, imgSettings)
	if auditErr != nil {
		if r := asRateLimited(auditErr); r != nil {
			return "", "", r
		}
		return "failed", RedactSourceError(auditErr).Error(), nil
	}
	if audit.Skipped {
		return "skipped", audit.Reason, nil
	}
	if audit.Verdict == "keep" {
		if saveErr := m.store.SaveArtistImageReview(ctx, storage.ArtistImageReview{
			ArtistID:   artistID,
			ImageHash:  eff.ContentHash,
			Verdict:    "keep",
			IssueType:  "none",
			Confidence: audit.Confidence,
			Reason:     audit.Reason,
			Model:      audit.Model,
		}, checkpoint); saveErr != nil {
			if errors.Is(saveErr, storage.ErrArtistImageBackfillState) {
				return "skipped", "状态已变化，审查记录未写入", nil
			}
			return "failed", saveErr.Error(), nil
		}
		return "kept", "", nil
	}

	threshold := artistImageAuditThreshold(imgSettings)
	if audit.Confidence < threshold {
		// Medium/low confidence suspicion: keep existing image and queue
		// audit_review without consuming web search quota.
		id, candErr := m.store.UpsertArtistImageCandidateOpt(ctx, checkpoint, storage.ArtistImageCandidate{
			ArtistID:        artistID,
			Source:          "ai_audit",
			ImageURL:        auditReviewCandidateURL(eff),
			Confidence:      confidenceLabelFromScore(audit.Confidence, threshold),
			ConfidenceScore: audit.Confidence,
			Kind:            "audit_review",
			IssueType:       audit.IssueType,
			Reason:          audit.Reason,
			Width:           audit.Width,
			Height:          audit.Height,
		})
		if errors.Is(candErr, storage.ErrArtistImageBackfillState) {
			return "skipped", "任务或艺术家状态已变化", nil
		}
		if candErr != nil {
			return "failed", candErr.Error(), nil
		}
		if id != 0 {
			return "candidate", "", nil
		}
		return "skipped", "该疑点已审核", nil
	}

	return m.replaceAuditedArtistAvatarOpt(ctx, checkpoint, artistID, eff, audit, imgSettings, respectRunBudget)
}

// processStructuredArtistImageFallback tries the enabled Tier 2 sources in
// priority order. The caller supplies the write guard for its workflow.
func (m *Manager) processStructuredArtistImageFallback(ctx context.Context, artistID int64, anchor storage.ArtistBiographyAnchor, imgSettings storage.ArtistImageSettings, blockOnImageHostRateLimit bool, save func(image storage.ArtistImageInput, guardSource, guardExternalID string) error) (outcome, errText string, rate *RateLimitError, hadTransientErr bool) {
	logSourceResult := func(source, reason string, details ...any) {
		fields := []any{"artistId", artistID, "artist", anchor.Name, "source", source, "reason", reason}
		m.logger.Debug("artist image fallback source result", append(fields, details...)...)
	}

	exclusions, _ := m.store.ArtistImageRejections(ctx, artistID)
	trySaveStructured := func(srcName, guardSource, guardExternalID, imgURL string, lookupErr error) (bool, string, string, *RateLimitError) {
		if lookupErr != nil {
			if rateErr := asRateLimited(lookupErr); rateErr != nil {
				logSourceResult(srcName, "rate_limited", "stage", "lookup")
				return true, "", "", rateErr
			}
			hadTransientErr = true
			logSourceResult(srcName, "lookup_failed")
			return false, "", "", nil
		}
		if imgURL == "" {
			logSourceResult(srcName, "no_match")
			return false, "", "", nil
		}
		if exclusions.URLs[imgURL] {
			logSourceResult(srcName, "rejected_url")
			return false, "", "", nil
		}
		if !validStructuredArtistImageURL(imgURL) {
			logSourceResult(srcName, "quality_rejected", "detail", "invalid or placeholder image URL")
			return false, "", "", nil
		}
		data, mimeType, ext, dlErr := m.downloadPublicImage(ctx, imgURL, "artist image")
		if dlErr != nil {
			if rateErr := asRateLimited(dlErr); rateErr != nil {
				logSourceResult(srcName, "rate_limited", "stage", "download", "hostKey", rateErr.Source)
				if blockOnImageHostRateLimit {
					return true, "", "", rateErr
				}
				hadTransientErr = true
				return false, "", "", nil
			}
			hadTransientErr = true
			logSourceResult(srcName, "download_failed")
			return false, "", "", nil
		}
		width, height, ok, reason := netfetch.InspectImageQuality(data)
		if !ok {
			logSourceResult(srcName, "quality_rejected", "detail", reason)
			return false, "", "", nil
		}
		hash := fmt.Sprintf("%x", sha256.Sum256(data))
		if exclusions.Hashes[hash] {
			logSourceResult(srcName, "rejected_hash")
			return false, "", "", nil
		}
		cachePath, wErr := writeCacheFile(m.imageDirectory, hash+ext, data)
		if wErr != nil {
			logSourceResult(srcName, "cache_write_failed")
			return true, "failed", wErr.Error(), nil
		}
		if saveErr := save(storage.ArtistImageInput{
			ArtistID:  artistID,
			ByteSize:  int64(len(data)),
			Source:    srcName,
			RemoteURL: imgURL,
			Hash:      hash,
			MIMEType:  mimeType,
			CachePath: cachePath,
		}, guardSource, guardExternalID); saveErr != nil {
			if errors.Is(saveErr, storage.ErrArtistImageBackfillState) {
				logSourceResult(srcName, "state_changed")
				return true, "skipped", "状态已变化，写入被安全拒绝", nil
			}
			logSourceResult(srcName, "cache_save_failed")
			return true, "failed", saveErr.Error(), nil
		}
		m.logger.Info("artist image cached via fallback source", "artistId", artistID, "artist", anchor.Name, "source", srcName, "reason", "cached", "width", width, "height", height)
		return true, "cached", "", nil
	}

	// Tier 2: MBID-anchored Fanart, then Deezer's large portraits, then Bangumi.
	mbid, mbErr := m.store.ArtistExternalID(ctx, artistID, "musicbrainz")
	if imgSettings.FanartEnabled && imgSettings.FanartAPIKey != "" {
		switch {
		case errors.Is(mbErr, sql.ErrNoRows) || mbErr == nil && mbid == "":
			logSourceResult("fanart", "missing_mbid")
		case mbErr != nil:
			hadTransientErr = true
			logSourceResult("fanart", "lookup_failed")
		default:
			imgURL, lookupErr := m.fanartArtistImage(ctx, mbid, imgSettings.FanartAPIKey)
			if done, out, eText, rErr := trySaveStructured("fanart", "musicbrainz", mbid, imgURL, lookupErr); done {
				return out, eText, rErr, hadTransientErr
			}
		}
	}
	if imgSettings.DeezerEnabled {
		if mbErr == nil && mbid != "" {
			if raw, pErr := m.store.ArtistExternalProfileRaw(ctx, artistID, "musicbrainz", mbid); pErr == nil && len(raw) > 0 {
				for _, dzID := range extractStoredDeezerIDs(raw) {
					imgURL, lookupErr := m.deezerArtistImageByID(ctx, dzID)
					if done, out, eText, rErr := trySaveStructured("deezer", "musicbrainz", mbid, imgURL, lookupErr); done {
						return out, eText, rErr, hadTransientErr
					}
				}
			}
		}
		imgURL, _, lookupErr := m.deezerSearchArtistImage(ctx, anchor)
		if done, out, eText, rErr := trySaveStructured("deezer", "", "", imgURL, lookupErr); done {
			return out, eText, rErr, hadTransientErr
		}
	}
	if imgSettings.BangumiEnabled {
		imgURL, _, lookupErr := m.bangumiPersonImage(ctx, anchor)
		if done, out, eText, rErr := trySaveStructured("bangumi", "", "", imgURL, lookupErr); done {
			return out, eText, rErr, hadTransientErr
		}
	}

	return "", "", nil, hadTransientErr
}

func (m *Manager) processComprehensiveArtistImageFallback(ctx context.Context, checkpoint storage.ArtistImageBackfillCheckpoint, artistID int64, runMode string, hadPriorTransientErr bool) (outcome, errText string, rate *RateLimitError) {
	imgSettings, err := m.store.ArtistImageSettings(ctx)
	if err != nil {
		return "failed", err.Error(), nil
	}
	anchor, err := m.store.ArtistBiographyAnchor(ctx, artistID)
	if err != nil {
		return "failed", err.Error(), nil
	}

	save := func(image storage.ArtistImageInput, _, _ string) error {
		return m.store.SaveArtistImageBackfillGuarded(ctx, image, &checkpoint)
	}
	outcome, errText, rate, hadTransientErr := m.processStructuredArtistImageFallback(ctx, artistID, anchor, imgSettings, runMode == "matched", save)
	if hadPriorTransientErr {
		hadTransientErr = true
	}
	if outcome != "" || rate != nil {
		return outcome, errText, rate
	}
	log := m.logger.With("artistId", artistID, "artist", anchor.Name)

	// Tier 3 + 4: Web search + HTML og:image/JSON-LD + LLM selection (+ optional VLM)
	webAllowed := runMode == "web_fallback" || storage.IsArtistImageAuditMode(runMode) || imgSettings.WebFallbackEnabled
	tierReached := "structured"
	if webAllowed {
		if ready, cfgErr := m.canRunArtistImageWebFallback(ctx, imgSettings); !ready {
			if runMode == "web_fallback" && cfgErr != nil {
				return "failed", cfgErr.Error(), nil
			}
			log.Debug("artist image fallback source result", "source", "ai_web", "reason", "not_configured")
		} else {
			reserved, reserveErr := m.store.ReserveArtistImageWebRequest(ctx, checkpoint, artistID, imgSettings.MaxWebRequestsPerRun)
			if errors.Is(reserveErr, storage.ErrArtistImageBackfillState) {
				return "skipped", "任务状态已变化", nil
			}
			if reserveErr != nil {
				return "failed", reserveErr.Error(), nil
			}
			if !reserved {
				log.Debug("artist image fallback source result", "source", "ai_web", "reason", "budget_exhausted")
				return "no_url", "本轮联网搜索预算已用完", nil
			}
			tierReached = "web_fallback"
			officialURLs, _ := m.store.ArtistConfirmedPageURLs(ctx, artistID)
			found, ok, webErr := m.discoverArtistImageFromWeb(ctx, artistID, officialURLs, imgSettings)
			if webErr != nil {
				if rateErr := asRateLimited(webErr); rateErr != nil {
					log.Debug("artist image fallback source result", "source", "ai_web", "reason", "rate_limited")
					return "", "", rateErr
				}
				log.Debug("artist image fallback source result", "source", "ai_web", "reason", "lookup_failed")
				return "failed", RedactSourceError(webErr).Error(), nil
			}
			if !ok {
				log.Debug("artist image fallback source result", "source", "ai_web", "reason", "no_match")
			} else {
				if found.Confidence == "high" && imgSettings.WebAutoApplyHigh {
					hash := fmt.Sprintf("%x", sha256.Sum256(found.Data))
					cachePath, wErr := writeCacheFile(m.imageDirectory, hash+found.Ext, found.Data)
					if wErr != nil {
						return "failed", wErr.Error(), nil
					}
					if saveErr := m.store.SaveArtistImageBackfillGuarded(ctx, storage.ArtistImageInput{
						ArtistID:  artistID,
						ByteSize:  int64(len(found.Data)),
						Source:    found.Source,
						RemoteURL: found.ImageURL,
						Hash:      hash,
						MIMEType:  found.MIMEType,
						CachePath: cachePath,
					}, &checkpoint); saveErr != nil {
						if errors.Is(saveErr, storage.ErrArtistImageBackfillState) {
							_ = m.store.RecordArtistImageBackfillMiss(ctx, checkpoint, artistID, tierReached, imgSettings.NegativeCacheDays)
							return "skipped", "状态已变化，写入被安全拒绝", nil
						}
						return "failed", saveErr.Error(), nil
					}
					log.Debug("artist image fallback source result", "source", found.Source, "reason", "cached", "width", found.Width, "height", found.Height)
					return "cached", "", nil
				}
				m.cacheCandidatePreviewBytes(found.ImageURL, found.Ext, found.Data)
				id, candErr := m.store.UpsertArtistImageBackfillCandidate(ctx, checkpoint, storage.ArtistImageCandidate{
					ArtistID:   artistID,
					Source:     found.Source,
					ImageURL:   found.ImageURL,
					PageURL:    found.PageURL,
					Title:      found.Title,
					Confidence: found.Confidence,
					Reason:     found.Reason,
					Width:      found.Width,
					Height:     found.Height,
				})
				if errors.Is(candErr, storage.ErrArtistImageBackfillState) {
					return "skipped", "任务或艺术家状态已变化", nil
				}
				if candErr != nil {
					return "failed", candErr.Error(), nil
				}
				if id != 0 {
					log.Debug("artist image fallback source result", "source", found.Source, "reason", "candidate")
					return "candidate", "", nil
				}
				_ = m.store.RecordArtistImageBackfillMiss(ctx, checkpoint, artistID, tierReached, imgSettings.NegativeCacheDays)
				log.Debug("artist image fallback source result", "source", found.Source, "reason", "already_reviewed")
				return "skipped", "该候选已审核", nil
			}
		}
	}

	m.logger.Debug("artist image backfill no match across enabled sources", "artistId", artistID, "artist", anchor.Name, "mode", runMode, "tier", tierReached, "transientErr", hadTransientErr)
	if !hadTransientErr {
		if err := m.store.RecordArtistImageBackfillMiss(ctx, checkpoint, artistID, tierReached, imgSettings.NegativeCacheDays); err != nil {
			if errors.Is(err, storage.ErrArtistImageBackfillState) {
				return "skipped", "任务或艺术家状态已变化", nil
			}
			return "failed", err.Error(), nil
		}
	}
	return "no_url", "", nil
}

// queryConfirmedArtistImageURL 仅在库存 URL 为空时调用：按已确认身份向
// 启用的来源（MusicBrainz 按已绑定 MBID 查档，Last.fm 按既有查询上下文）
// 重新取资料以获得图片地址。落库走 RefreshArtistProfileGuarded：单事务内
// 要求 checkpoint 有效且身份仍是读取时的 external_id 才 UPDATE 既有行——
// 网络查询窗口内身份被并发解除不得复活、被并发重新确认不得覆盖，暂停/停
// 止后不得写入；响应身份漂移（external_id 与已确认身份不一致）同样不落库。
// 没有可用来源返回 sql.ErrNoRows；状态冲突返回 ErrArtistImageBackfillState。
func (m *Manager) queryConfirmedArtistImageURL(ctx context.Context, artistID int64, checkpoint *storage.ArtistImageBackfillCheckpoint, expandedImages bool) error {
	refreshed := false
	mbid, err := m.store.ArtistExternalID(ctx, artistID, "musicbrainz")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && mbid != "" {
		if setting, settingErr := m.store.MetadataSourceSetting(ctx, "musicbrainz"); settingErr == nil && setting.Enabled {
			_, profile, lookupErr := m.musicBrainzLookupWithImageSources(ctx, mbid, setting, expandedImages)
			if lookupErr == nil {
				if profile.ExternalID == mbid {
					if upsertErr := m.store.RefreshArtistProfileGuarded(ctx, artistID, profile, mbid, checkpoint); upsertErr != nil {
						return upsertErr
					}
					refreshed = true
				} else {
					m.logger.Warn("musicbrainz identity drift during image backfill; profile not applied", "artistId", artistID, "confirmed", mbid, "returned", profile.ExternalID)
				}
			} else if asRateLimited(lookupErr) != nil {
				return lookupErr
			} else {
				m.logger.Warn("musicbrainz lookup for image backfill", "artistId", artistID, "error", RedactSourceError(lookupErr))
			}
		}
	}
	lastFMID, err := m.store.ArtistExternalID(ctx, artistID, "lastfm")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && lastFMID != "" {
		if setting, settingErr := m.store.MetadataSourceSetting(ctx, "lastfm"); settingErr == nil && setting.Enabled && setting.APIKey != "" {
			artist, artistErr := m.store.ArtistForMatching(ctx, artistID)
			if artistErr != nil {
				return artistErr
			}
			_, profile, lookupErr := m.lastFMInfo(ctx, artist, setting)
			if lookupErr == nil {
				if profile.ExternalID == lastFMID {
					if upsertErr := m.store.RefreshArtistProfileGuarded(ctx, artistID, profile, lastFMID, checkpoint); upsertErr != nil {
						return upsertErr
					}
					refreshed = true
				} else {
					m.logger.Warn("lastfm identity drift during image backfill; profile not applied", "artistId", artistID, "confirmed", lastFMID, "returned", profile.ExternalID)
				}
			} else if asRateLimited(lookupErr) != nil {
				return lookupErr
			} else if !errors.Is(lookupErr, errArtistNotFound) {
				// P2-4：网络层错误可能携带含 api_key 的请求 URL，先脱敏再记日志。
				m.logger.Warn("lastfm lookup for image backfill", "artistId", artistID, "error", RedactSourceError(lookupErr))
			}
		}
	}
	if !refreshed {
		return sql.ErrNoRows
	}
	return nil
}

// cacheArtistProfileImage downloads a stored profile image before its guarded save.
func (m *Manager) cacheArtistProfileImage(ctx context.Context, artistID int64, source, remoteURL string, save func(storage.ArtistImageInput) error) error {
	data, mimeType, extension, err := m.downloadPublicImage(ctx, remoteURL, "artist image")
	if err != nil {
		return err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	cachePath, err := writeCacheFile(m.imageDirectory, hash+extension, data)
	if err != nil {
		return err
	}
	return save(storage.ArtistImageInput{ArtistID: artistID, ByteSize: int64(len(data)), Source: source, RemoteURL: remoteURL, Hash: hash, MIMEType: mimeType, CachePath: cachePath})
}

// waitArtistImageBackfill 等待限流截止时间：共享冷却较长者顺延，等待切片
// 受 30 分钟窗口预算约束并逐段持久化（重启后可恢复）。
func (m *Manager) waitArtistImageBackfill(ctx context.Context, c storage.ArtistImageBackfillCheckpoint, source string, deadline time.Time) error {
	for {
		if shared := m.sourceBlockedUntil(source); shared.After(deadline) {
			deadline = shared
		}
		now := m.clockNow()
		if !deadline.After(now) {
			return nil
		}
		r, err := m.store.DurableArtistImageBackfillRun(ctx, c.RunID)
		if err != nil {
			m.artistImageBackfillFailure(c.RunID, err)
			return err
		}
		budget := 30*time.Minute - time.Duration(r.WaitTotalMS-r.BudgetBaselineMS)*time.Millisecond
		wait := deadline.Sub(now)
		if wait > budget {
			wait = budget
		}
		if wait < 0 {
			wait = 0
		}
		started := m.clockNow()
		sleepErr := m.sleep(ctx, wait)
		elapsed := m.clockNow().Sub(started)
		if elapsed < 0 {
			elapsed = 0
		}
		err = m.store.RecordArtistImageBackfillWait(context.Background(), c, source, deadline, elapsed, false)
		if err != nil {
			if errors.Is(err, storage.ErrArtistImageBackfillBudget) {
				m.scheduleArtistImageBackfillAutoResume(c.RunID)
			} else if !errors.Is(err, storage.ErrArtistImageBackfillState) {
				m.artistImageBackfillFailure(c.RunID, err)
			}
			return err
		}
		if sleepErr != nil {
			if m.baseCtx.Err() != nil {
				m.pauseArtistImageBackfillShutdown(c.RunID)
			}
			return sleepErr
		}
	}
}

// PauseArtistImageBackfill 暂停进行中的补全任务；已完成的项目保留进度。
func (m *Manager) PauseArtistImageBackfill(runID int64) error {
	return m.stopArtistImageBackfill(runID, "pause")
}

// CancelArtistImageBackfill 停止补全任务（终态，不可继续）。
func (m *Manager) CancelArtistImageBackfill(runID int64) error {
	return m.stopArtistImageBackfill(runID, "cancel")
}

func (m *Manager) stopArtistImageBackfill(runID int64, action string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.store.TransitionArtistImageBackfillRun(context.Background(), runID, action, "manual"); err != nil {
		if errors.Is(err, storage.ErrArtistImageBackfillState) {
			return ErrRunNotActive
		}
		return err
	}
	m.cancelAutoResume(artistImageBackfillAutoResumeKind, runID)
	if m.imageBackfillRunID == runID && m.imageBackfillCancel != nil {
		m.imageBackfillCancel()
	}
	return nil
}

// ResumeArtistImageBackfill 继续暂停中的补全任务：先等旧 worker 退出再
// 转移状态，旧 loop 不可能用新纪元的 token 写入。
func (m *Manager) ResumeArtistImageBackfill(ctx context.Context, runID int64) error {
	m.mu.Lock()
	done := m.imageBackfillDone
	oldID := m.imageBackfillRunID
	m.mu.Unlock()
	if oldID == runID && done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.imageBackfillRunning {
		return ErrRunNotActive
	}
	if err := m.store.TransitionArtistImageBackfillRun(ctx, runID, "resume", ""); err != nil {
		return err
	}
	m.cancelAutoResume(artistImageBackfillAutoResumeKind, runID)
	m.launchArtistImageBackfillLocked(runID)
	return nil
}
