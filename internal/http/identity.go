package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/lux032/032music-server/internal/enrichment"
	"github.com/lux032/032music-server/internal/storage"
)

type matchReviewItem struct {
	Artist        storage.Artist
	Candidates    []storage.ArtistCandidate
	Conflicts     map[int64]storage.ArtistIdentityConflict
	PageURLs      map[int64]string
	RoleBreakdown []storage.ArtistRoleSummary
	AI            *aiDecisionView
}

func (m matchReviewItem) ConflictFor(candidateID int64) *storage.ArtistIdentityConflict {
	if m.Conflicts == nil {
		return nil
	}
	if c, ok := m.Conflicts[candidateID]; ok {
		return &c
	}
	return nil
}

func (m matchReviewItem) CandidateURL(candidateID int64) string {
	if m.PageURLs == nil {
		return ""
	}
	return m.PageURLs[candidateID]
}

func (m matchReviewItem) AIRecommendedCandidate() *storage.ArtistCandidate {
	if m.AI == nil || m.AI.SelectedCandidateID <= 0 {
		return nil
	}
	for i := range m.Candidates {
		if m.Candidates[i].ID == m.AI.SelectedCandidateID {
			return &m.Candidates[i]
		}
	}
	return nil
}

func (m matchReviewItem) CanQuickAcceptAI() bool {
	return m.AI != nil && m.AI.Action == storage.AIActionRecommendAccept &&
		m.AIRecommendedCandidate() != nil && m.ConflictFor(m.AI.SelectedCandidateID) == nil
}

func (m matchReviewItem) IsAIRecommended(candidateID int64) bool {
	return m.AI != nil && m.AI.Action == storage.AIActionRecommendAccept && m.AI.SelectedCandidateID == candidateID
}

// SortedCandidates puts the AI-recommended candidate first while preserving
// the relative order of all other candidates.
func (m matchReviewItem) SortedCandidates() []storage.ArtistCandidate {
	if m.AI == nil || m.AI.Action != storage.AIActionRecommendAccept || m.AI.SelectedCandidateID <= 0 || len(m.Candidates) <= 1 {
		return m.Candidates
	}
	idx := -1
	for i := range m.Candidates {
		if m.Candidates[i].ID == m.AI.SelectedCandidateID {
			idx = i
			break
		}
	}
	if idx <= 0 {
		return m.Candidates
	}
	out := make([]storage.ArtistCandidate, 0, len(m.Candidates))
	out = append(out, m.Candidates[idx])
	out = append(out, m.Candidates[:idx]...)
	out = append(out, m.Candidates[idx+1:]...)
	return out
}

func (m matchReviewItem) HasConflict() bool {
	return len(m.Conflicts) > 0
}

func (m matchReviewItem) AIFilterBucket() string {
	if m.AI != nil {
		switch m.AI.Action {
		case storage.AIActionRecommendAccept:
			return "accept"
		case storage.AIActionRecommendReject:
			return "reject"
		}
	}
	return "uncertain"
}

type artistReleaseGroup struct {
	Title       string
	Description string
	Releases    []storage.Album
}
type identityPageData struct {
	SearchAliases    []storage.ArtistSearchAlias
	ActiveArtistRun  *artistRunView
	LastArtistRun    *artistRunView
	ArtistRunHistory []artistRunView

	Chrome
	Section, Notice, ReturnTo              string
	Settings                               []storage.MetadataSourceSetting
	ArtistIdentitySettings                 storage.ArtistIdentitySettings
	BiographySettings                      storage.BiographySettings
	ConvergeableConflictCount              int
	LastFMScrobble                         lastFMScrobbleView
	ListenBrainz                           listenBrainzView
	IdentityConflict                       *storage.ArtistIdentityConflict
	Artist                                 *storage.ArtistDetail
	Artists                                []storage.Artist
	Albums                                 []storage.Album
	ReleaseGroups                          []artistReleaseGroup
	ArtistAlbumCols                        int
	Tracks                                 []storage.Track
	TracksArePopular                       bool
	Review                                                   []matchReviewItem
	CreditCorrectionReview                                   []matchReviewItem
	ReviewTotal, ReviewTabTotal, ReviewLimit, ReviewOffset   int
	ReviewPage                                               int
	ReviewBuckets                                            storage.ArtistReviewBucketCounts
	CreditReviewTotal, CreditReviewLimit, CreditReviewOffset int
	CreditReviewPage                                         int
	CreditHighConfidenceCount                                int
	ReviewQuery, ReviewSource                                string
	// 历史任务分页（GET server 控制，1 起页码）。
	ArtistRunsPage  int
	ArtistRunsTotal int
	ArtistRunsLimit int
	Merges          []storage.MergeOperation
	MatchRuns       []storage.ArtistMatchRun
	ImageBackfill   artistImageBackfillView
	BioBackfill     artistBiographyBackfillView
	AutoQueue       autoQueueCombinedStatus
	AIConfigured    bool
	AIReviewEnabled bool
	ActiveAIRun     *storage.AIReviewRun
	LastAIRun       *storage.AIReviewRun
	AIRunHistory    []aiReviewRunView
	AIApplied           []storage.AIReviewAppliedItem
	MatchTab            string
	InitialAIFilter     string
	InitialAvatarFilter string

	ProfileCreditRoles  []storage.CreditRoleCount
	ProfileCreditTracks []storage.Track
}

func (d identityPageData) TabReturnTo(tab string) string {
	base := d.ReturnTo
	if base == "" {
		base = "/admin/matches"
	}
	u, err := url.Parse(base)
	if err != nil {
		if tab == "" || tab == "identity" {
			return "/admin/matches"
		}
		return "/admin/matches?tab=" + url.QueryEscape(tab)
	}
	q := u.Query()
	q.Del("notice")
	if tab != "identity" {
		q.Del("ai")
	}
	if tab != "avatars" {
		q.Del("filter")
	}
	if tab == "identity" && q.Get("runsPage") == "" && q.Get("creditsPage") == "" {
		q.Del("tab")
	} else if tab != "" {
		q.Set("tab", tab)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (d identityPageData) HasAnyActiveRun() bool {
	return d.ActiveArtistRun != nil || d.ActiveAIRun != nil || d.ImageBackfill.Active != nil || d.BioBackfill.Active != nil
}

func (d identityPageData) ImageCoveragePercent() int {
	if d.ImageBackfill.Total <= 0 {
		return 0
	}
	pct := d.ImageBackfill.Cached * 100 / d.ImageBackfill.Total
	if pct > 100 {
		return 100
	}
	if pct < 0 {
		return 0
	}
	return pct
}

func (d identityPageData) BioFilledCount() int {
	filled := d.BioBackfill.Total - d.BioBackfill.Missing
	if filled < 0 {
		return 0
	}
	return filled
}

func (d identityPageData) BioCoveragePercent() int {
	if d.BioBackfill.Total <= 0 {
		return 0
	}
	pct := d.BioFilledCount() * 100 / d.BioBackfill.Total
	if pct > 100 {
		return 100
	}
	return pct
}

func (d identityPageData) ReviewAcceptCount() int {
	return d.ReviewBuckets.Accept
}

func (d identityPageData) ReviewRejectCount() int {
	return d.ReviewBuckets.Reject
}

func (d identityPageData) ReviewUncertainCount() int {
	return d.ReviewBuckets.Uncertain
}

func (d identityPageData) ReviewConflictCount() int {
	return d.ReviewBuckets.Conflict
}

func (a *App) identityBase(r *http.Request, section string) identityPageData {
	session, _ := a.sessions.get(r)
	return identityPageData{Chrome: a.chromeFor(r.Context(), session, identityNavKey(section)), Section: section, Notice: r.URL.Query().Get("notice"), ReturnTo: r.URL.RequestURI()}
}

// identityNavKey maps the identity section to the sidebar navigation key.
func identityNavKey(section string) string {
	switch section {
	case "settings", "matches", "merges":
		return section
	default:
		return "artists"
	}
}

func (a *App) handleMetadataSettings(w http.ResponseWriter, r *http.Request) {
	data := a.identityBase(r, "settings")
	settings, err := a.store.MetadataSourceSettings(r.Context())
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	for i := range settings {
		settings[i].APIKey = ""
	}
	data.Settings = settings
	data.ArtistIdentitySettings, _ = a.store.ArtistIdentitySettings(r.Context())
	data.BiographySettings, _ = a.store.BiographySettings(r.Context())
	data.LastFMScrobble = a.lastFMScrobbleView(r)
	data.ListenBrainz = a.listenBrainzView(r)
	a.render(w, 200, "metadata-settings.html", data)
}

// metadataScopeLabel renders the source key with its brand name in success
// notices, so users see "MusicBrainz 设置已保存" instead of a raw scope key.
func metadataScopeLabel(scope string) string {
	switch scope {
	case "musicbrainz":
		return "MusicBrainz"
	case "lastfm":
		return "Last.fm"
	case "bangumi":
		return "Bangumi"
	default:
		return scope
	}
}

func (a *App) handleSaveMetadataSettings(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	scope := r.FormValue("scope")
	existingLastFM, _ := a.store.MetadataSourceSetting(r.Context(), "lastfm")
	if scope == "artist_identity" {
		enabled := r.FormValue("canonical_native_name_enabled") != ""
		if err := a.store.SaveArtistIdentitySettings(r.Context(), storage.ArtistIdentitySettings{
			CanonicalNativeNameEnabled: enabled,
		}); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		notice := "艺术家规范命名策略已保存（已关闭自动统一为 MusicBrainz 原文名）"
		if enabled {
			if converged, convErr := a.store.ConvergeCanonicalArtistNames(r.Context()); convErr == nil && converged > 0 {
				notice = fmt.Sprintf("艺术家规范命名策略已保存，已同步将 %d 位存量已确认艺人统一为 MusicBrainz 原文名", converged)
			} else {
				notice = "艺术家规范命名策略已保存（已开启自动统一为 MusicBrainz 原文名）"
			}
		}
		redirectWithNotice(w, r, "/admin/settings/metadata", notice)
		return
	}
	if scope == "biography" {
		biographySettings := storage.BiographySettings{
			PreferredLanguages:   strings.TrimSpace(r.FormValue("biography_languages")),
			SourcePriority:       strings.TrimSpace(r.FormValue("biography_source_priority")),
			WikipediaEnabled:     r.FormValue("wikipedia_enabled") != "",
			EnglishFallback:      r.FormValue("biography_english_fallback") != "",
			CacheDays:            int(parseInt64(r.FormValue("biography_cache_days"))),
			TargetLanguage:       strings.TrimSpace(r.FormValue("biography_target_language")),
			AITranslateEnabled:   r.FormValue("biography_ai_translate_enabled") != "",
			AIWebFallbackEnabled: r.FormValue("biography_ai_web_fallback_enabled") != "",
			AIModel:              strings.TrimSpace(r.FormValue("biography_ai_model")),
		}
		if err := a.store.SaveBiographySettings(r.Context(), biographySettings); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		redirectWithNotice(w, r, "/admin/settings/metadata", "歌手简介策略设置已保存")
		return
	}

	// 单卡独立保存逻辑
	if scope != "" {
		validScope := false
		for _, s := range []string{"musicbrainz", "lastfm", "bangumi"} {
			if scope == s {
				validScope = true
				break
			}
		}
		if validScope {
			setting := storage.MetadataSourceSetting{
				Source:             scope,
				Enabled:            r.FormValue(scope+"_enabled") != "",
				AutoMatch:          r.FormValue(scope+"_auto") != "",
				Priority:           int(parseInt64(r.FormValue(scope + "_priority"))),
				CacheDays:          int(parseInt64(r.FormValue(scope + "_cache_days"))),
				Language:           r.FormValue(scope + "_language"),
				APIKey:             strings.TrimSpace(r.FormValue(scope + "_api_key")),
				ApplicationName:    r.FormValue(scope + "_application_name"),
				ApplicationVersion: r.FormValue(scope + "_application_version"),
				Contact:            r.FormValue(scope + "_contact"),
			}
			if scope == "musicbrainz" && setting.Enabled && strings.TrimSpace(setting.Contact) == "" {
				redirectWithNotice(w, r, "/admin/settings/metadata", "启用 MusicBrainz 时必须填写联系邮箱或项目地址")
				return
			}
			if strings.IndexFunc(setting.Contact, unicode.IsControl) >= 0 {
				redirectWithNotice(w, r, "/admin/settings/metadata", "联系方式不能包含换行等控制字符")
				return
			}
			if scope == "lastfm" && setting.Enabled && setting.APIKey == "" && !existingLastFM.HasAPIKey {
				redirectWithNotice(w, r, "/admin/settings/metadata", "首次启用 Last.fm 时必须填写 API Key")
				return
			}
			if err := a.store.SaveMetadataSourceSetting(r.Context(), setting); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			redirectWithNotice(w, r, "/admin/settings/metadata", fmt.Sprintf("%s 设置已保存", metadataScopeLabel(scope)))
			return
		}
		http.Error(w, "invalid scope", 400)
		return
	}
}

func (a *App) handleCancelArtistMatching(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	message := "任务已停止"
	if a.enrichment == nil {
		message = "任务已结束或不存在"
	} else if err := a.enrichment.CancelArtistMatching(parseInt64(r.PathValue("id"))); errors.Is(err, enrichment.ErrRunNotActive) || errors.Is(err, sql.ErrNoRows) {
		message = "任务已结束或不存在"
	} else if err != nil {
		a.logger.Error("cancel artist run", "error", err)
		message = "停止任务失败，请稍后重试"
	}
	redirectWithNotice(w, r, safeAdminReturnTo(r.FormValue("returnTo"), "/admin/matches"), message)
}

func artistScanModeLabel(mode string) string {
	if storage.ParseArtistScanMode(mode) == storage.ArtistScanFull {
		return "全局补全"
	}
	return "初次增量"
}

func artistImageModeLabel(mode string) string {
	switch storage.NormalizeArtistImageBackfillMode(mode) {
	case "all":
		return "全库补全"
	case "web_fallback":
		return "联网 AI 兜底"
	case "rescan_all":
		return "全库强制重扫"
	case "audit_all":
		return "全量 AI 审查与替换"
	case "audit_force":
		return "全量强制重审"
	default:
		return "仅已匹配身份"
	}
}

func artistImageIssueLabel(issue string) string {
	switch strings.ToLower(strings.TrimSpace(issue)) {
	case "garbage":
		return "非头像垃圾图"
	case "album_cover":
		return "专辑封面"
	case "low_quality":
		return "画质/构图欠佳"
	case "wrong_subject":
		return "疑似非本人"
	default:
		return "待人工复核"
	}
}

func artistBioModeLabel(mode string) string {
	switch storage.NormalizeArtistBiographyBackfillMode(mode) {
	case "retranslate":
		return "重译已有简介"
	case "rescan_all":
		return "全量重扫"
	default:
		return "补全缺失简介"
	}
}

func artistBioScopeLabel(scope string) string {
	switch storage.NormalizeArtistBiographyBackfillScope(scope) {
	case "all":
		return "全部人员"
	case "credits":
		return "仅幕后人员"
	default:
		return "仅演唱歌手"
	}
}

func (a *App) handleRunArtistMatching(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), "/admin/matches")
	if a.enrichment == nil {
		redirectWithNotice(w, r, returnTo, "任务服务不可用")
		return
	}
	mode := storage.ParseArtistScanMode(r.FormValue("mode"))
	if _, err := a.enrichment.StartAllWithMode(r.Context(), mode); err != nil {
		message := "启动任务失败，请稍后重试"
		if errors.Is(err, enrichment.ErrNoEligibleArtists) {
			if mode == storage.ArtistScanFull {
				message = "没有需要全局补全扫描的艺术家"
			} else {
				message = "没有未初次扫描的艺术家"
			}
		} else if errors.Is(err, storage.ErrArtistRunState) || errors.Is(err, enrichment.ErrRunNotActive) {
			message = "已有活动或暂停任务，请查看任务并手动继续"
			if run, e := a.store.UnfinishedDurableArtistRun(r.Context()); e == nil && storage.ArtistRunAutoResumeEligible(run) {
				message = autoResumeNotice(run.WaitingUntil)
			}
		} else {
			a.logger.Error("start artist matching", "error", err)
		}
		redirectWithNotice(w, r, returnTo, message)
		return
	}

	if mode == storage.ArtistScanFull {
		redirectWithNotice(w, r, returnTo, "全局补全扫描任务已启动")
		return
	}
	redirectWithNotice(w, r, returnTo, "自动匹配任务已启动")
}

func (a *App) handleMatchArtist(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	id := parseInt64(r.PathValue("id"))
	result, err := a.enrichment.MatchArtist(r.Context(), id)
	if err != nil {
		var partial *enrichment.ArtistMatchPartialError
		if result.AutoMatched && errors.As(err, &partial) {
			a.logger.Warn("artist matched with attachment failure", "artistId", id, "error", err)
			redirectWithNotice(w, r, artistProfilePath(id), partial.Notice())
			return
		}
		if notice, ok := enrichment.RateLimitNotice(err); ok {
			if result.AutoMatched {
				// The match was confirmed before the rate limit hit; do not let
				// the notice read like the match failed.
				source, minutes, _ := enrichment.RateLimitNoticeParts(err)
				notice = fmt.Sprintf("已自动确认匹配，但图片/简介因 %s 限流暂未获取，约 %d 分钟后可重试", source, minutes)
			}
			redirectWithNotice(w, r, artistProfilePath(id), notice)
			return
		}
		redirectWithNotice(w, r, artistProfilePath(id), err.Error())
		return
	}
	message := "已生成候选，需要人工确认"
	if result.AutoMatched {
		message = "两个来源身份一致，已自动匹配"
	}
	redirectWithNotice(w, r, artistProfilePath(id), message)
}

func (a *App) handleConfirmArtistMatch(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	a.confirmArtistCandidate(w, r, parseInt64(r.PathValue("id")), parseInt64(r.PathValue("candidate")))
}

// handleSearchArtistCandidates runs a user-supplied MusicBrainz search (name,
// MusicBrainz URL or MBID). An explicit MBID is confirmed immediately.
func (a *App) handleSearchArtistCandidates(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	id := parseInt64(r.PathValue("id"))
	if a.enrichment == nil {
		redirectWithNotice(w, r, artistProfilePath(id), "任务服务不可用")
		return
	}
	result, err := a.enrichment.SearchArtistCandidates(r.Context(), id, r.FormValue("query"))
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.NotFound(w, r)
		case errors.Is(err, enrichment.ErrManualSearchEmpty), errors.Is(err, enrichment.ErrManualSearchUnavailable):
			redirectWithNotice(w, r, artistProfilePath(id), err.Error())
		default:
			if notice, ok := enrichment.RateLimitNotice(err); ok {
				redirectWithNotice(w, r, artistProfilePath(id), notice)
				return
			}
			redirectWithNotice(w, r, artistProfilePath(id), "搜索失败："+enrichment.RedactSourceError(err).Error())
		}
		return
	}
	if result.ConfirmCandidateID > 0 {
		a.confirmArtistCandidate(w, r, id, result.ConfirmCandidateID)
		return
	}
	message := "没有找到匹配的 MusicBrainz 歌手，可换个写法或直接粘贴 MusicBrainz 链接"
	if result.CandidateCount > 0 {
		message = fmt.Sprintf("找到 %d 个候选，请在右侧“匹配候选”中核对后确认", result.CandidateCount)
	}
	redirectWithNotice(w, r, artistProfilePath(id), message)
}

func (a *App) confirmArtistCandidate(w http.ResponseWriter, r *http.Request, id, candidateID int64) {
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), artistProfilePath(id))
	var queuedAutoBio bool
	var confirmErr error
	if a.enrichment != nil {
		queuedAutoBio, confirmErr = a.store.ConfirmArtistCandidateAndQueueBiography(r.Context(), id, candidateID)
	} else {
		confirmErr = a.store.ConfirmArtistCandidate(r.Context(), id, candidateID)
	}
	if confirmErr != nil {
		var conflict *storage.ArtistExternalIDConflictError
		if errors.As(confirmErr, &conflict) {
			http.Redirect(w, r, artistProfilePath(id)+"&identityConflict="+strconv.FormatInt(candidateID, 10), http.StatusSeeOther)
		} else if errors.Is(confirmErr, storage.ErrCompositeArtistIdentity) {
			redirectWithNotice(w, r, returnTo, confirmErr.Error())
		} else if errors.Is(confirmErr, sql.ErrNoRows) {
			redirectWithNotice(w, r, returnTo, "候选不存在或已变化，请重新匹配")
		} else {
			a.logger.Error("confirm artist identity", "artistId", id, "error", confirmErr)
			http.Error(w, "确认身份失败，请稍后重试", http.StatusInternalServerError)
		}
		return
	}
	rateLimitedSource := ""
	queuedAutoImage := false
	if a.enrichment != nil {
		if queuedAutoBio {
			a.enrichment.WakeAutoBiographyQueue()
		}
		queuedAutoImage = a.enrichment.QueueAutoConfirmedArtistImage(context.WithoutCancel(r.Context()), id, "manual_confirm")
		if !queuedAutoImage {
			if err := a.enrichment.RefreshConfirmedArtistImage(r.Context(), id); err != nil && !errors.Is(err, sql.ErrNoRows) {
				if source, ok := enrichment.RateLimitedSourceName(err); ok {
					rateLimitedSource = source
				}
				a.logger.Warn("cache confirmed artist image", "artistId", id, "error", enrichment.RedactSourceError(err))
			}
		}
		if rateLimitedSource == "" && queuedAutoBio {
			if source, ok := a.enrichment.ActiveBiographySourceCooldownForArtist(r.Context(), id); ok {
				rateLimitedSource = source
			}
		}
	}
	message := "外部身份已经人工确认"
	switch {
	case queuedAutoImage && queuedAutoBio:
		message = "外部身份已经人工确认，头像将在后台自动质检补全，简介将在后台自动补全"
	case queuedAutoImage:
		message = "外部身份已经人工确认，头像将在后台自动质检补全"
	case queuedAutoBio:
		message = "外部身份已经人工确认，简介将在后台自动补全"
	}
	if rateLimitedSource != "" {
		switch {
		case queuedAutoImage && queuedAutoBio:
			message = fmt.Sprintf("已确认匹配；%s 限流中，头像与简介已加入后台队列等待冷却后自动补全，也可稍后手动刷新", rateLimitedSource)
		case queuedAutoBio:
			message = fmt.Sprintf("已确认匹配；%s 限流中，简介已加入后台队列等待冷却后自动补全；头像可稍后在“艺术家匹配与审核”页用“已匹配艺术家头像补全”补齐，也可稍后手动刷新", rateLimitedSource)
		case queuedAutoImage:
			message = fmt.Sprintf("已确认匹配；%s 限流中，头像已加入后台队列等待冷却后自动补全，简介可稍后手动刷新", rateLimitedSource)
		default:
			message = fmt.Sprintf("已确认匹配；%s 限流中，头像可稍后在“艺术家匹配与审核”页用“已匹配艺术家头像补全”补齐，简介可稍后手动刷新", rateLimitedSource)
		}
	}
	redirectWithNotice(w, r, returnTo, message)
}

func (a *App) handleRefreshArtistBiographies(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	id := parseInt64(r.PathValue("id"))
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), artistProfilePath(id))
	if a.enrichment == nil {
		redirectWithNotice(w, r, returnTo, "简介服务不可用")
		return
	}
	allowWeb := r.FormValue("web_fallback") == "1"
	var refreshErr error
	if allowWeb {
		refreshErr = a.enrichment.RefreshArtistBiographiesWithOptions(r.Context(), id, true, enrichment.BiographyRefreshOptions{AllowWebFallback: true})
	} else {
		refreshErr = a.enrichment.RefreshArtistBiographies(r.Context(), id, true)
	}
	if err := refreshErr; err != nil {
		if errors.Is(err, enrichment.ErrNoBiographyLanguages) {
			// P2-6：语言配置为空与“未确认身份”明确区分。
			redirectWithNotice(w, r, returnTo, "未配置简介语言，请在数据来源设置中配置简介语言")
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			// M3：无已确认 MusicBrainz 身份（含合并继承）时给出安全文案，
			// 不回显原始 sql.ErrNoRows。
			redirectWithNotice(w, r, returnTo, "未确认 MusicBrainz 身份，无法刷新简介")
			return
		}
		if errors.Is(err, storage.ErrArtistBiographyBackfillState) {
			redirectWithNotice(w, r, returnTo, "身份或任务状态已变化，简介未写入，请重试")
			return
		}
		if notice, ok := enrichment.RateLimitNotice(err); ok {
			redirectWithNotice(w, r, returnTo, notice)
			return
		}
		redirectWithNotice(w, r, returnTo, "简介刷新失败："+enrichment.RedactSourceError(err).Error())
		return
	}
	if allowWeb {
		if detail, dErr := a.store.ArtistDetail(r.Context(), id); dErr == nil && detail.Biography == "" {
			redirectWithNotice(w, r, returnTo, "未能从公开网页确认该歌手的可靠简介资料")
			return
		}
	}
	redirectWithNotice(w, r, returnTo, "简介缓存已刷新")
}

func (a *App) handleSelectArtistBiography(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	id := parseInt64(r.PathValue("id"))
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), artistProfilePath(id))
	source := r.FormValue("source")
	language := r.FormValue("language")
	if r.FormValue("reset") != "" {
		source, language = "", ""
	}
	if err := a.store.SetArtistBiographyPreference(r.Context(), id, source, language); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	message := "已为该歌手固定简介版本"
	if source == "" {
		message = "已恢复全局简介优先级"
	}
	redirectWithNotice(w, r, returnTo, message)
}

func (a *App) handleRejectArtistMatch(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	id := parseInt64(r.PathValue("id"))
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), artistProfilePath(id))
	if err := a.store.RejectArtistCandidate(r.Context(), id, parseInt64(r.PathValue("candidate"))); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	redirectWithNotice(w, r, returnTo, "候选已拒绝")
}

func (a *App) handleRejectAllArtistMatches(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	id := parseInt64(r.PathValue("id"))
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), artistProfilePath(id))
	count, err := a.store.RejectAllArtistCandidates(r.Context(), id, strings.TrimSpace(r.FormValue("source")))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	message := "没有待拒绝的候选"
	if count > 0 {
		message = fmt.Sprintf("已全部拒绝 %d 个候选", count)
	}
	redirectWithNotice(w, r, returnTo, message)
}

func (a *App) handleArtistPage(w http.ResponseWriter, r *http.Request) {
	data := a.identityBase(r, "artists")
	id := parseInt64(r.PathValue("id"))
	detail, err := a.store.ArtistDetail(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), 500)
		return
	}
	q := r.URL.Query()
	if detail.MergedIntoID != 0 {
		target, e := a.store.CanonicalArtistID(r.Context(), id)
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		if q.Has("credit") {
			if q.Get("notice") == "" {
				q.Set("notice", "该歌手已合并，正在显示目标歌手")
			}
			http.Redirect(w, r, creditDetailPath(target, q, true), 303)
		} else {
			path := "/admin/artists/" + strconv.FormatInt(target, 10)
			if q.Get("view") == "profile" {
				path = artistProfilePath(target)
			}
			redirectWithNotice(w, r, path, "该歌手已合并，正在显示目标歌手")
		}
		return
	}
	if !q.Has("identityConflict") {
		if q.Has("credit") || (q.Get("view") != "profile" && detail.AlbumCount == 0 && detail.PerformedTrackCount == 0 && detail.CreditTrackCount > 0) {
			http.Redirect(w, r, creditDetailPath(id, q, true), 303)
			return
		}
	}
	data.Artist = &detail
	data.SearchAliases, err = a.store.ArtistSearchAliases(r.Context(), id)
	if err != nil {
		a.renderAdminFeatureError(w, "search aliases", err)
		return
	}

	if candidateID := parseInt64(r.URL.Query().Get("identityConflict")); candidateID > 0 {
		conflict, conflictErr := a.store.ArtistIdentityConflict(r.Context(), id, candidateID)
		if conflictErr == nil {
			data.IdentityConflict = &conflict
		} else {
			data.Notice = "身份冲突已变化，请重新核对候选"
		}
	}
	releases, err := a.store.ArtistDiscography(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data.ReleaseGroups = groupArtistDiscography(releases)
	data.ArtistAlbumCols = artistAlbumGridCols(r)
	data.Tracks, data.TracksArePopular, err = a.store.ArtistHighlightTracks(r.Context(), id, storage.ArtistTopTrackLimit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if detail.CreditTrackCount > 0 {
		data.ProfileCreditRoles, err = a.store.ArtistCreditRoles(r.Context(), id)
		if err == nil {
			data.ProfileCreditTracks, err = a.store.ListTracks(r.Context(), storage.Filters{
				Limit: 4, Focus: storage.TrackFocus{Credits: []storage.CreditFilter{{Role: "any", ArtistID: id}}},
			})
		}
		if err != nil {
			a.logger.Warn("load artist profile credits", "artist", id, "error", err)
		}
	}
	a.render(w, 200, "artist.html", data)
}

// groupArtistDiscography preserves the date order supplied by storage within
// every group. Ownership is classified before release type, so a guest track
// on someone else's album never becomes a personal album or single.
func groupArtistDiscography(releases []storage.ArtistRelease) []artistReleaseGroup {
	personal := []storage.Album{}
	collaborations := artistReleaseGroup{Title: "合作发行", Description: "与其他专辑艺人共同署名的发行"}
	appearances := artistReleaseGroup{Title: "参与作品", Description: "曲目演唱参与及多人合辑，不计入个人发行"}
	for _, release := range releases {
		switch release.Relation {
		case "personal":
			personal = append(personal, release.Album)
		case "collaboration":
			collaborations.Releases = append(collaborations.Releases, release.Album)
		case "appearance":
			appearances.Releases = append(appearances.Releases, release.Album)
		}
	}
	groups := groupArtistReleases(personal)
	for _, group := range []artistReleaseGroup{collaborations, appearances} {
		if len(group.Releases) > 0 {
			groups = append(groups, group)
		}
	}
	return groups
}

func groupArtistReleases(albums []storage.Album) []artistReleaseGroup {
	groups := []artistReleaseGroup{
		{Title: "专辑"},
		{Title: "单曲与 EP"},
		{Title: "合辑与现场"},
		{Title: "其他发行"},
	}
	for _, album := range albums {
		// ReleaseKind 已合并手动纠正、标签与本地推断；为空时回退 AlbumType。
		kind := album.ReleaseKind
		if kind == "" {
			kind = album.AlbumType
		}
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "single", "ep":
			groups[1].Releases = append(groups[1].Releases, album)
		case "compilation", "live":
			groups[2].Releases = append(groups[2].Releases, album)
		case "soundtrack", "bootleg", "other":
			groups[3].Releases = append(groups[3].Releases, album)
		default:
			groups[0].Releases = append(groups[0].Releases, album)
		}
	}
	result := make([]artistReleaseGroup, 0, len(groups))
	for _, group := range groups {
		if len(group.Releases) > 0 {
			result = append(result, group)
		}
	}
	return result
}

func (a *App) handleMergeArtist(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	sourceID := parseInt64(r.PathValue("id"))
	targetID := parseInt64(r.FormValue("targetArtist"))
	operation, err := a.store.MergeArtists(r.Context(), sourceID, targetID)
	if err != nil {
		redirectWithNotice(w, r, artistProfilePath(sourceID), err.Error())
		return
	}
	redirectWithNotice(w, r, artistProfilePath(targetID), "歌手合并完成，可在合并历史中回退；操作 #"+strconv.FormatInt(operation, 10))
}

func (a *App) handleResetArtistIdentity(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	id := parseInt64(r.PathValue("id"))
	returnTo := artistProfilePath(id)
	if r.FormValue("confirm") != "1" {
		redirectWithNotice(w, r, returnTo, "请二次确认解除身份，未修改数据")
		return
	}
	err := a.store.ResetArtistIdentity(r.Context(), id, r.FormValue("source"), r.FormValue("expectedID"))
	if err != nil {
		redirectWithNotice(w, r, returnTo, "身份已变化或解除失败，请刷新后核对")
		return
	}
	redirectWithNotice(w, r, returnTo, "已解除并排除该身份，重新匹配不会再自动绑定它；可在“匹配候选”中手动搜索或选择正确歌手。其他来源如有错误需分别解除。")
}

func (a *App) handleMergeIdentityConflict(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	sourceID := parseInt64(r.PathValue("id"))
	candidateID := parseInt64(r.PathValue("candidate"))
	defaultErrReturn := artistProfilePath(sourceID) + "&identityConflict=" + strconv.FormatInt(candidateID, 10)
	errReturn := safeAdminReturnTo(r.FormValue("returnTo"), defaultErrReturn)
	if r.FormValue("confirm") != "1" {
		redirectWithNotice(w, r, errReturn, "请核对歌手并二次确认，尚未执行合并")
		return
	}
	targetID := parseInt64(r.FormValue("expectedTarget"))
	operation, err := a.store.MergeArtistsForIdentityConflict(r.Context(), sourceID, candidateID, targetID)
	if err != nil {
		message := "合并失败，未执行合并，请刷新后重新核对"
		if errors.Is(err, storage.ErrIdentityConflictStale) {
			message = err.Error()
		} else {
			a.logger.Error("merge identity conflict", "artistId", sourceID, "error", err)
		}
		redirectWithNotice(w, r, errReturn, message)
		return
	}
	successReturn := safeAdminReturnTo(r.FormValue("returnTo"), artistProfilePath(targetID))
	redirectWithNotice(w, r, successReturn, fmt.Sprintf("歌手合并完成（操作 #%d），可在合并历史回退；未新增或迁移候选身份绑定", operation))
}

func (a *App) handleMergeHistory(w http.ResponseWriter, r *http.Request) {
	data := a.identityBase(r, "merges")
	operations, err := a.store.MergeOperations(r.Context())
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	data.Merges = operations
	a.render(w, 200, "merge-history.html", data)
}
func (a *App) handleRollbackMerge(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	if err := a.store.RollbackArtistMerge(r.Context(), parseInt64(r.PathValue("id"))); err != nil {
		redirectWithNotice(w, r, "/admin/merges", err.Error())
		return
	}
	redirectWithNotice(w, r, "/admin/merges", "合并已经回退")
}

func (a *App) handleMatchReview(w http.ResponseWriter, r *http.Request) {
	data := a.identityBase(r, "matches")
	// 活动任务置顶：直接查未完成的 durable run，不受历史分页影响。
	if active, err := a.store.UnfinishedDurableArtistRun(r.Context()); err == nil {
		view := artistRunDTO(active)
		data.ActiveArtistRun = &view
	} else if !errors.Is(err, sql.ErrNoRows) {
		a.logger.Error("matches active run", "error", err)
	}
	data.ArtistRunsPage, data.ArtistRunsLimit = runsPageNumber(r), 10
	creditsPage, _ := strconv.Atoi(r.URL.Query().Get("creditsPage"))
	if creditsPage < 1 {
		creditsPage = 1
	}
	if creditsPage > 1000000 {
		creditsPage = 1000000
	}
	switch r.URL.Query().Get("tab") {
	case "identity", "credits", "avatars", "tasks":
		data.MatchTab = r.URL.Query().Get("tab")
	default:
		if creditsPage > 1 && r.URL.Query().Get("page") == "" {
			data.MatchTab = "credits"
		} else if data.ArtistRunsPage > 1 && r.URL.Query().Get("page") == "" && r.URL.Query().Get("q") == "" && r.URL.Query().Get("source") == "" {
			data.MatchTab = "tasks"
		} else {
			data.MatchTab = "identity"
		}
	}
	switch aiFilter := strings.TrimSpace(r.URL.Query().Get("ai")); aiFilter {
	case "accept", "reject", "uncertain", "conflict":
		data.InitialAIFilter = aiFilter
	default:
		data.InitialAIFilter = "all"
	}
	switch avatarFilter := strings.TrimSpace(r.URL.Query().Get("filter")); avatarFilter {
	case "unsearched", "queued", "not_found", "replacement", "failed":
		data.InitialAvatarFilter = avatarFilter
	default:
		data.InitialAvatarFilter = "all"
	}
	runsOffset := (data.ArtistRunsPage - 1) * data.ArtistRunsLimit
	if runs, count, err := a.store.ListDurableArtistRuns(r.Context(), data.ArtistRunsLimit, runsOffset); err == nil {
		data.ArtistRunsTotal = count
		for _, run := range runs {
			if data.ActiveArtistRun != nil && run.ID == data.ActiveArtistRun.ID {
				continue
			}
			view := artistRunDTO(run)
			// “最近任务”只在第一页从页内取；其余页走单条最新终态查询（见下）。
			if data.ArtistRunsPage == 1 && data.LastArtistRun == nil && run.Status != "running" && run.Status != "paused" && run.Status != "queued" {
				copy := view
				data.LastArtistRun = &copy
			}
			data.ArtistRunHistory = append(data.ArtistRunHistory, view)
		}
	}
	if data.LastArtistRun == nil {
		if latest, err := a.store.LatestFinishedDurableArtistRun(r.Context()); err == nil {
			view := artistRunDTO(latest)
			data.LastArtistRun = &view
		}
	}

	pageNumber, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if pageNumber < 1 {
		pageNumber = 1
	}
	if pageNumber > 1000000 {
		pageNumber = 1000000
	}
	source := r.URL.Query().Get("source")
	if source != "" && source != "musicbrainz" && source != "lastfm" {
		http.Error(w, "invalid source", 400)
		return
	}
	const reviewPageSize = 50
	reviewQuery := r.URL.Query().Get("q")
	reviewFilter := storage.ArtistReviewFilter{Query: reviewQuery, Source: source, AIFilter: data.InitialAIFilter, Limit: reviewPageSize, Offset: (pageNumber - 1) * reviewPageSize}
	identityPage, creditsPageData, err := a.store.PendingArtistReviewSplitPages(r.Context(), reviewFilter, reviewPageSize, (creditsPage-1)*reviewPageSize)
	if err != nil {
		http.Error(w, "加载艺术家审核失败", 500)
		return
	}
	// If confirming/rejecting the last item on page N > 1 emptied that page,
	// clamp to the last non-empty page instead of showing a misleading empty state.
	needRefetch := false
	if identityPage.Total > 0 && identityPage.Offset >= identityPage.Total {
		pageNumber = (identityPage.Total-1)/reviewPageSize + 1
		needRefetch = true
	}
	if creditsPageData.Total > 0 && creditsPageData.Offset >= creditsPageData.Total {
		creditsPage = (creditsPageData.Total-1)/reviewPageSize + 1
		needRefetch = true
	}
	if needRefetch {
		reviewFilter.Offset = (pageNumber - 1) * reviewPageSize
		identityPage, creditsPageData, err = a.store.PendingArtistReviewSplitPages(r.Context(), reviewFilter, reviewPageSize, (creditsPage-1)*reviewPageSize)
		if err != nil {
			http.Error(w, "加载艺术家审核失败", 500)
			return
		}
	}
	data.ReviewTotal, data.ReviewTabTotal, data.ReviewLimit, data.ReviewOffset = identityPage.Total, identityPage.UnfilteredTotal, identityPage.Limit, identityPage.Offset
	data.ReviewBuckets = identityPage.Buckets
	data.ReviewPage = pageNumber
	data.CreditReviewTotal, data.CreditReviewLimit, data.CreditReviewOffset = creditsPageData.Total, creditsPageData.Limit, creditsPageData.Offset
	data.CreditReviewPage = creditsPage
	data.ReviewQuery, data.ReviewSource = r.URL.Query().Get("q"), source
	var reviewIDs, creditIDs []int64
	for _, item := range identityPage.Items {
		reviewIDs = append(reviewIDs, item.Artist.ID)
	}
	for _, item := range creditsPageData.Items {
		creditIDs = append(creditIDs, item.Artist.ID)
	}
	artistAIMap, _ := a.store.AIReviewDecisionsForTargets(r.Context(), storage.AITargetArtistMatch, reviewIDs)
	creditAIMap, _ := a.store.AIReviewDecisionsForTargets(r.Context(), storage.AITargetCreditSplit, creditIDs)
	creditRolesMap, _ := a.store.ArtistRoleBreakdownForIDs(r.Context(), creditIDs)
	if highCands, hErr := a.store.HighConfidencePendingCreditSplits(r.Context(), 92); hErr == nil {
		data.CreditHighConfidenceCount = len(highCands)
	}
	if convCount, cErr := a.store.CountConvergeableArtistConflicts(r.Context()); cErr == nil {
		data.ConvergeableConflictCount = convCount
	}
	for _, item := range identityPage.Items {
		review := matchReviewItem{Artist: item.Artist, Candidates: item.Candidates, Conflicts: item.Conflicts, PageURLs: item.PageURLs}
		if d, ok := artistAIMap[item.Artist.ID]; ok {
			review.AI = buildAIDecisionView(d)
		}
		data.Review = append(data.Review, review)
	}
	for _, item := range creditsPageData.Items {
		review := matchReviewItem{Artist: item.Artist, Candidates: item.Candidates, Conflicts: item.Conflicts, PageURLs: item.PageURLs, RoleBreakdown: creditRolesMap[item.Artist.ID]}
		if d, ok := creditAIMap[item.Artist.ID]; ok {
			review.AI = buildAIDecisionView(d)
		}
		data.CreditCorrectionReview = append(data.CreditCorrectionReview, review)
	}
	artistAIScopes := []string{"artists_all", "artist_matches", "credit_splits"}
	data.AIConfigured, data.AIReviewEnabled, data.ActiveAIRun, data.LastAIRun = a.aiReviewMeta(r.Context(), artistAIScopes)
	if aiRuns, err := a.store.ListAIReviewRuns(r.Context(), artistAIScopes, 10); err == nil {
		for _, run := range aiRuns {
			if data.ActiveAIRun != nil && run.ID == data.ActiveAIRun.ID {
				continue
			}
			data.AIRunHistory = append(data.AIRunHistory, aiReviewRunViewFrom(run))
		}
	} else {
		a.logger.Error("matches ai review history", "error", err)
	}
	if applied, err := a.store.RecentAIAppliedDecisions(r.Context(), []string{storage.AITargetArtistMatch, storage.AITargetCreditSplit}, 30); err == nil {
		data.AIApplied = applied
	}
	data.AutoQueue = a.loadAutoQueueCombinedStatus(r.Context())
	// 头像补全区块：统计只读 DB+磁盘；失败只记日志，页面其余部分照常渲染。
	if a.enrichment != nil {
		if cached, total, statsErr := a.enrichment.ArtistImageBackfillStats(r.Context()); statsErr == nil {
			data.ImageBackfill.Cached, data.ImageBackfill.Total = cached, total
			data.ImageBackfill.Missing = total - cached
		} else {
			a.logger.Error("artist image backfill stats", "error", statsErr)
		}
	}
	if active, activeErr := a.store.UnfinishedArtistImageBackfillRun(r.Context()); activeErr == nil {
		view := artistImageRunDTO(active)
		data.ImageBackfill.Active = &view
	} else if !errors.Is(activeErr, sql.ErrNoRows) {
		a.logger.Error("matches active image backfill run", "error", activeErr)
	}
	if runs, histErr := a.store.ListArtistImageBackfillRuns(r.Context(), 10); histErr == nil {
		for _, run := range runs {
			if data.ImageBackfill.Active != nil && run.ID == data.ImageBackfill.Active.ID {
				continue
			}
			view := artistImageRunDTO(run)
			if data.ImageBackfill.Active == nil && data.ImageBackfill.Last == nil {
				cp := view
				data.ImageBackfill.Last = &cp
			}
			data.ImageBackfill.History = append(data.ImageBackfill.History, view)
		}
	} else {
		a.logger.Error("matches image backfill history", "error", histErr)
	}
	if data.ImageBackfill.Active == nil && data.ImageBackfill.Last == nil {
		if latest, latestErr := a.store.LatestArtistImageBackfillRun(r.Context()); latestErr == nil {
			view := artistImageRunDTO(latest)
			data.ImageBackfill.Last = &view
		} else if !errors.Is(latestErr, sql.ErrNoRows) {
			a.logger.Error("matches latest image backfill run", "error", latestErr)
		}
	}
	if imgSt, stErr := a.store.ArtistImageSettings(r.Context()); stErr == nil {
		data.ImageBackfill.Settings = &imgSt
	} else {
		a.logger.Error("matches artist image settings", "error", stErr)
	}
	data.ImageBackfill.WebSearchReady, data.ImageBackfill.WebSearchSummary, _, _, _ = a.webSearchStatusSummary(r.Context())
	if actions, actErr := a.store.RecentArtistImageAuditActions(r.Context(), 30); actErr == nil {
		data.ImageBackfill.RecentAuditActions = actions
	} else {
		a.logger.Error("matches artist image audit actions", "error", actErr)
	}
	if a.enrichment != nil {
		data.ImageBackfill.SearchQueue = a.enrichment.ArtistImageSearchQueueSnapshot()
	} else {
		data.ImageBackfill.SearchQueue = enrichment.ArtistImageSearchQueueSnapshot{Status: "idle"}
	}
	const artistImageCandidateLimit = 30
	if count, err := a.store.PendingArtistImageCandidateCount(r.Context()); err == nil {
		data.ImageBackfill.PendingCount = count
	} else {
		a.logger.Error("matches pending artist image count", "error", err)
	}
	var cands []storage.ArtistImageCandidate
	var candErr error
	if data.ImageBackfill.PendingCount > artistImageCandidateLimit && data.InitialAvatarFilter != "all" {
		var queuedIDs []int64
		if data.InitialAvatarFilter == "queued" && data.ImageBackfill.SearchQueue.Status == "running" {
			seen := map[int64]bool{}
			if cid := data.ImageBackfill.SearchQueue.CurrentID; cid > 0 {
				queuedIDs = append(queuedIDs, cid)
				seen[cid] = true
			}
			for cid := range data.ImageBackfill.SearchQueue.QueuedPositions {
				if cid > 0 && !seen[cid] {
					queuedIDs = append(queuedIDs, cid)
					seen[cid] = true
				}
			}
		}
		cands, candErr = a.store.PendingArtistImageCandidatesFiltered(r.Context(), data.InitialAvatarFilter, queuedIDs, artistImageCandidateLimit)
		if candErr == nil {
			data.ImageBackfill.ServerFiltered = true
		}
	} else {
		cands, candErr = a.store.PendingArtistImageCandidates(r.Context(), artistImageCandidateLimit)
	}
	if candErr == nil {
		data.ImageBackfill.PendingCandidates = cands
		if len(cands) > data.ImageBackfill.PendingCount {
			data.ImageBackfill.PendingCount = len(cands)
		}
	} else {
		a.logger.Error("matches pending artist image candidates", "error", candErr)
	}
	// 人物简介补全区块：统计只读 DB（按歌手与纯幕后互斥分项）；失败只记日志，页面其余部分照常渲染。
	if a.enrichment != nil {
		if scopeStats, statsErr := a.enrichment.ArtistBiographyBackfillScopeStats(r.Context()); statsErr == nil {
			data.BioBackfill.PerformerTotal = scopeStats.PerformerTotal
			data.BioBackfill.PerformerMissing = scopeStats.PerformerMissing
			data.BioBackfill.CreditTotal = scopeStats.CreditTotal
			data.BioBackfill.CreditMissing = scopeStats.CreditMissing
			data.BioBackfill.Total = scopeStats.AllTotal()
			data.BioBackfill.Missing = scopeStats.AllMissing()
		} else {
			a.logger.Error("artist biography backfill stats", "error", statsErr)
		}
	}
	if active, activeErr := a.store.UnfinishedArtistBiographyBackfillRun(r.Context()); activeErr == nil {
		view := artistBiographyRunDTO(active)
		data.BioBackfill.Active = &view
	} else if !errors.Is(activeErr, sql.ErrNoRows) {
		a.logger.Error("matches active biography backfill run", "error", activeErr)
	}
	if runs, histErr := a.store.ListArtistBiographyBackfillRuns(r.Context(), 10); histErr == nil {
		for _, run := range runs {
			if data.BioBackfill.Active != nil && run.ID == data.BioBackfill.Active.ID {
				continue
			}
			view := artistBiographyRunDTO(run)
			if data.BioBackfill.Active == nil && data.BioBackfill.Last == nil {
				cp := view
				data.BioBackfill.Last = &cp
			}
			data.BioBackfill.History = append(data.BioBackfill.History, view)
		}
	} else {
		a.logger.Error("matches biography backfill history", "error", histErr)
	}
	if data.BioBackfill.Active == nil && data.BioBackfill.Last == nil {
		if latest, latestErr := a.store.LatestArtistBiographyBackfillRun(r.Context()); latestErr == nil {
			view := artistBiographyRunDTO(latest)
			data.BioBackfill.Last = &view
		} else if !errors.Is(latestErr, sql.ErrNoRows) {
			a.logger.Error("matches latest biography backfill run", "error", latestErr)
		}
	}
	a.render(w, 200, "match-review.html", data)
}

func (a *App) handleConvergeArtistConflicts(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	returnTo := safeAdminReturnTo(r.FormValue("returnTo"), "/admin/matches")
	res, err := a.store.ConvergeDeterministicArtistConflicts(r.Context())
	if err != nil {
		a.logger.Error("converge deterministic artist conflicts", "error", err)
		redirectWithNotice(w, r, returnTo, "存量同 MBID 重复艺人收敛失败："+err.Error())
		return
	}
	var notice string
	switch {
	case res.Merged > 0 && res.Failed > 0:
		notice = fmt.Sprintf("已一键收敛 %d 位同 MBID 重复艺人（跳过 %d 位，失败 %d 位），可前往「合并历史」核对或一键回退", res.Merged, res.Skipped, res.Failed)
	case res.Merged > 0:
		notice = fmt.Sprintf("已一键收敛 %d 位同 MBID 重复艺人（跳过 %d 位），可前往「合并历史」核对或一键回退", res.Merged, res.Skipped)
	default:
		notice = "当前没有满足安全条件的可收敛同 MBID 重复艺人"
	}
	redirectWithNotice(w, r, returnTo, notice)
}

func redirectWithNotice(w http.ResponseWriter, r *http.Request, path, message string) {
	// L1：fragment 必须在 query 之后，否则 notice 会被拼进 fragment 里丢失。
	fragment := ""
	if idx := strings.IndexByte(path, '#'); idx >= 0 {
		fragment = path[idx:]
		path = path[:idx]
	}
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	http.Redirect(w, r, path+separator+"notice="+url.QueryEscape(message)+fragment, 303)
}
