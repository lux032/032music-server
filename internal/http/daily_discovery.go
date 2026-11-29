package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/dailydiscovery"
	"github.com/lux032/032music-server/internal/listenbrainz"
	"github.com/lux032/032music-server/internal/netfetch"
	"github.com/lux032/032music-server/internal/storage"
)

type dailyDiscoveryItemDTO struct {
	ID                  int64                              `json:"id"`
	EditionID           int64                              `json:"editionId"`
	EditionDate         string                             `json:"editionDate,omitempty"`
	Lane                string                             `json:"lane"`
	ReleaseKey          string                             `json:"releaseKey"`
	Artist              string                             `json:"artist"`
	CanonicalArtist     string                             `json:"canonicalArtist"`
	Title               string                             `json:"title"`
	ReleaseType         string                             `json:"releaseType"`
	ReleaseDate         string                             `json:"releaseDate"`
	CoverAvailable      bool                               `json:"coverAvailable"`
	CoverURL            string                             `json:"coverUrl"`
	ListenLinks         []storage.DailyDiscoveryListenLink `json:"listenLinks"`
	Reason              string                             `json:"reason"`
	Badges              []storage.DailyDiscoveryBadge      `json:"badges"`
	PlayCount           int                                `json:"playCount"`
	NewTrackCount       int                                `json:"newTrackCount"`
	ExcludedSingleCount int                                `json:"excludedSingleCount"`
	LocalOwned          bool                               `json:"localOwned"`
	Status              string                             `json:"status"`
	CreatedAt           string                             `json:"createdAt"`
	UpdatedAt           string                             `json:"updatedAt"`
}

type dailyDiscoveryEditionDTO struct {
	ID          int64                   `json:"id"`
	EditionDate string                  `json:"editionDate"`
	Gaps        []string                `json:"gaps"`
	Items       []dailyDiscoveryItemDTO `json:"items"`
	CreatedAt   string                  `json:"createdAt"`
	UpdatedAt   string                  `json:"updatedAt"`
}

func toDailyDiscoveryItemDTO(it storage.DailyDiscoveryItem) dailyDiscoveryItemDTO {
	hasCover := it.CoverExt != "" || it.CoverURL != ""
	coverURL := ""
	if hasCover {
		coverURL = fmt.Sprintf("/admin/discover/daily/covers/%d", it.ID)
	}
	return dailyDiscoveryItemDTO{
		ID:                  it.ID,
		EditionID:           it.EditionID,
		EditionDate:         it.EditionDate,
		Lane:                it.Lane,
		ReleaseKey:          it.ReleaseKey,
		Artist:              it.Artist,
		CanonicalArtist:     it.CanonicalArtist,
		Title:               it.Title,
		ReleaseType:         it.ReleaseType,
		ReleaseDate:         it.ReleaseDate,
		CoverAvailable:      hasCover,
		CoverURL:            coverURL,
		ListenLinks:         it.ListenLinks,
		Reason:              it.Reason,
		Badges:              it.Badges,
		PlayCount:           it.PlayCount,
		NewTrackCount:       it.NewTrackCount,
		ExcludedSingleCount: it.ExcludedSingleCount,
		LocalOwned:          it.LocalOwned,
		Status:              it.Status,
		CreatedAt:           it.CreatedAt,
		UpdatedAt:           it.UpdatedAt,
	}
}

func (a *App) dailyDiscoveryRunning() bool {
	return a.dailyDiscovery != nil && a.dailyDiscovery.Running()
}

func (a *App) dailyDiscoveryAllowLocal() bool {
	return a.dailyAllowLocal || os.Getenv("MUSIC_SERVER_DAILY_DISCOVERY_ALLOW_LOCAL") == "1"
}

func (a *App) dailyDiscoveryConfiguredSummary(ctx context.Context) (aiReady, wsReady, acqReady bool) {
	if ai, err := a.store.AISettings(ctx); err == nil {
		aiReady = strings.TrimSpace(ai.BaseURL) != "" && strings.TrimSpace(ai.APIKey) != "" && strings.TrimSpace(ai.Model) != ""
	}
	if a.webSearch != nil {
		if _, err := a.webSearch.ClientFromStore(ctx, a.store); err == nil {
			wsReady = true
		}
	}
	if acq, err := a.store.AcquisitionSettings(ctx); err == nil {
		acqReady = acq.Enabled
	}
	return aiReady, wsReady, acqReady
}

func (a *App) handleDailyDiscoveryJSON(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && !a.validCSRFHeader(r) {
		writeAPIError(w, 403, "csrf_invalid", "CSRF 校验失败")
		return
	}
	ctx := r.Context()

	switch r.URL.Path {
	case "/admin/discover/daily/status.json":
		st, err := a.store.DailyDiscoverySettings(ctx)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		counts, err := a.store.DailyDiscoveryCounts(ctx)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		var latestRun *storage.DailyDiscoveryRun
		if run, err := a.store.LatestDailyDiscoveryRun(ctx); err == nil {
			latestRun = &run
		}
		aiReady, wsReady, acqReady := a.dailyDiscoveryConfiguredSummary(ctx)
		writeJSON(w, 200, map[string]any{
			"settings":            st,
			"running":             a.dailyDiscoveryRunning(),
			"counts":              counts,
			"latestRun":           latestRun,
			"aiConfigured":        aiReady,
			"webSearchConfigured": wsReady,
			"acquisitionEnabled":  acqReady,
		})
		return

	case "/admin/discover/daily/editions.json":
		lane := r.URL.Query().Get("lane")
		if lane == "" {
			lane = "all"
		}
		if lane != "all" && lane != "new_release" && lane != "backlog" && lane != "explore" {
			writeAPIError(w, 400, "invalid_lane", "无效通道筛选")
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		editions, err := a.store.ListDailyDiscoveryEditions(ctx, lane, limit, offset)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		counts, err := a.store.DailyDiscoveryCounts(ctx)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		dtos := make([]dailyDiscoveryEditionDTO, 0, len(editions))
		for _, ed := range editions {
			items := make([]dailyDiscoveryItemDTO, 0, len(ed.Items))
			for _, it := range ed.Items {
				items = append(items, toDailyDiscoveryItemDTO(it))
			}
			dtos = append(dtos, dailyDiscoveryEditionDTO{
				ID:          ed.ID,
				EditionDate: ed.EditionDate,
				Gaps:        ed.Gaps,
				Items:       items,
				CreatedAt:   ed.CreatedAt,
				UpdatedAt:   ed.UpdatedAt,
			})
		}
		writeJSON(w, 200, map[string]any{
			"editions": dtos,
			"counts":   counts,
			"running":  a.dailyDiscoveryRunning(),
		})
		return

	case "/admin/discover/daily/watchlist.json":
		items, err := a.store.ListDailyDiscoveryWatchlist(ctx, "pending")
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		counts, err := a.store.DailyDiscoveryCounts(ctx)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"items": items, "counts": counts})
		return

	case "/admin/discover/daily/handled.json":
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		items, err := a.store.ListDailyDiscoveryHandled(ctx, limit, offset)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		counts, err := a.store.DailyDiscoveryCounts(ctx)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		dtos := make([]dailyDiscoveryItemDTO, 0, len(items))
		for _, it := range items {
			dtos = append(dtos, toDailyDiscoveryItemDTO(it))
		}
		writeJSON(w, 200, map[string]any{"items": dtos, "counts": counts})
		return

	case "/admin/discover/daily/settings.json":
		st, err := a.store.DailyDiscoverySettings(ctx)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		groups, err := a.store.ListDailyDiscoveryAliasGroups(ctx)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		localGroups, _ := a.store.LocalArtistAliasGroups(ctx)
		aiReady, wsReady, acqReady := a.dailyDiscoveryConfiguredSummary(ctx)
		writeJSON(w, 200, map[string]any{
			"settings":            st,
			"aliasGroups":         groups,
			"localAliasCount":     len(localGroups),
			"aiConfigured":        aiReady,
			"webSearchConfigured": wsReady,
			"acquisitionEnabled":  acqReady,
		})
		return

	case "/admin/discover/daily/settings":
		var body struct {
			Enabled            bool   `json:"enabled"`
			LBUsername         string `json:"lbUsername"`
			LBServerURL        string `json:"lbServerUrl"`
			MusicButlerFeedURL string `json:"musicbutlerFeedUrl"`
			ClearFeed          bool   `json:"clearFeed"`
			ScheduleHourUTC    *int   `json:"scheduleHourUtc"`
			TZOffsetMinutes    *int   `json:"tzOffsetMinutes"`
			TimezoneName       string `json:"timezoneName"`
			DailyQuota         *int   `json:"dailyQuota"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
			writeAPIError(w, 400, "invalid_body", "请求格式无效")
			return
		}
		lbServer := strings.TrimSpace(body.LBServerURL)
		if lbServer != "" {
			norm, err := listenbrainz.NormalizeServerURL(lbServer)
			if err != nil {
				writeAPIError(w, 400, "invalid_lb_server", err.Error())
				return
			}
			if u, parseErr := url.Parse(norm); parseErr != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				writeAPIError(w, 400, "invalid_lb_server", "ListenBrainz 服务器地址不得包含认证凭据、查询参数或片段")
				return
			}
			lbServer = norm
		}
		feedURL := strings.TrimSpace(body.MusicButlerFeedURL)
		if feedURL != "" {
			if a.dailyDiscoveryAllowLocal() {
				u, err := url.Parse(feedURL)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
					writeAPIError(w, 400, "invalid_feed_url", "MusicButler Feed 地址无效，请使用不含凭据的 HTTP(S) 地址")
					return
				}
			} else if err := netfetch.ValidateURLNotLiteralPrivate(feedURL); err != nil {
				writeAPIError(w, 400, "invalid_feed_url", "MusicButler Feed 地址无效或指向内网地址，请使用公网 HTTP(S) 地址")
				return
			}
		}
		hourUTC := -1
		if body.ScheduleHourUTC != nil {
			hourUTC = *body.ScheduleHourUTC
		}
		quota := 0
		if body.DailyQuota != nil {
			quota = *body.DailyQuota
		}
		if err := a.store.UpdateDailyDiscoverySettings(ctx, storage.DailyDiscoverySettingsUpdate{
			Enabled:            body.Enabled,
			LBUsername:         strings.TrimSpace(body.LBUsername),
			LBServerURL:        lbServer,
			MusicButlerFeedURL: feedURL,
			ClearFeed:          body.ClearFeed,
			ScheduleHourUTC:    hourUTC,
			TZOffsetMinutes:    body.TZOffsetMinutes,
			TimezoneName:       strings.TrimSpace(body.TimezoneName),
			DailyQuota:         quota,
		}); err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		st, err := a.store.DailyDiscoverySettings(ctx)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "settings": st})
		return

	case "/admin/discover/daily/aliases":
		var body struct {
			Names []string `json:"names"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeAPIError(w, 400, "invalid_body", "请求格式无效")
			return
		}
		group, err := a.store.AddDailyDiscoveryAliasGroup(ctx, body.Names)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "group": group})
		return

	case "/admin/discover/daily/refresh":
		if a.dailyDiscovery == nil {
			writeAPIError(w, 503, "unavailable", "每日发掘服务暂不可用")
			return
		}
		var body struct {
			Trigger         string `json:"trigger"`
			TZOffsetMinutes *int   `json:"tzOffsetMinutes"`
			TimezoneName    string `json:"timezoneName"`
		}
		if r.ContentLength != 0 {
			if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				writeAPIError(w, 400, "invalid_body", "请求格式无效")
				return
			}
		}
		trigger := body.Trigger
		if trigger == "" {
			trigger = "manual"
		}
		if trigger != "manual" && trigger != "more" {
			writeAPIError(w, 400, "invalid_trigger", "无效的刷新类型")
			return
		}
		st, err := a.store.DailyDiscoverySettings(ctx)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		if strings.TrimSpace(st.LBUsername) == "" && !st.FeedSet {
			writeAPIError(w, 400, "not_configured", "请先在每日发掘设置中填写 ListenBrainz 用户名或 MusicButler Feed 地址")
			return
		}
		if st.TZOffsetMinutes == nil && st.TimezoneName == "" && (body.TZOffsetMinutes != nil || strings.TrimSpace(body.TimezoneName) != "") {
			_ = a.store.BackfillDailyDiscoveryTimezone(ctx, body.TZOffsetMinutes, strings.TrimSpace(body.TimezoneName))
		}
		if err := a.dailyDiscovery.TriggerRefresh(trigger); err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		writeJSON(w, 202, map[string]any{"ok": true, "running": true})
		return

	case "/admin/discover/daily/watchlist":
		var body struct {
			Artist          string   `json:"artist"`
			Title           string   `json:"title"`
			ReleaseType     string   `json:"releaseType"`
			ReleaseDate     string   `json:"releaseDate"`
			ExcludedSingles []string `json:"excludedSingles"`
			Note            string   `json:"note"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeAPIError(w, 400, "invalid_body", "请求格式无效")
			return
		}
		artist := strings.TrimSpace(body.Artist)
		title := strings.TrimSpace(body.Title)
		relDate := strings.TrimSpace(body.ReleaseDate)
		if artist == "" || title == "" || relDate == "" {
			writeAPIError(w, 400, "invalid_watchlist", "请填写艺人、发行标题和预定发行日期")
			return
		}
		if _, err := time.Parse("2006-01-02", relDate); err != nil {
			writeAPIError(w, 400, "invalid_date", "发行日期格式须为 YYYY-MM-DD")
			return
		}
		localAliases, _ := a.store.LocalArtistAliasGroups(ctx)
		userAliases, _ := a.store.ListDailyDiscoveryAliasGroups(ctx)
		resolver := dailydiscovery.NewAliasResolver(localAliases, userAliases)
		rk := dailydiscovery.BuildReleaseKey(resolver, artist, title)
		if rk == "" {
			writeAPIError(w, 400, "invalid_watchlist", "艺人或发行标题无效")
			return
		}
		relType := strings.TrimSpace(body.ReleaseType)
		if relType != "Single" && relType != "EP" && relType != "Album" {
			relType = "Album"
		}
		excl := []string{}
		for _, s := range body.ExcludedSingles {
			if t := strings.TrimSpace(s); t != "" {
				excl = append(excl, t)
			}
		}
		item, err := a.store.UpsertDailyDiscoveryWatchlist(ctx, storage.DailyDiscoveryWatchItem{
			ReleaseKey:      rk,
			Artist:          artist,
			CanonicalArtist: resolver.Canonical(artist),
			Title:           title,
			ReleaseType:     relType,
			ReleaseDate:     relDate,
			Source:          "manual",
			ExcludedSingles: excl,
			Note:            strings.TrimSpace(body.Note),
			Status:          "pending",
		})
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		counts, _ := a.store.DailyDiscoveryCounts(ctx)
		writeJSON(w, 200, map[string]any{"ok": true, "item": item, "counts": counts})
		return
	}

	// Path-parameterized routes: aliases/{groupId}, watchlist/{watchId}, items/{itemId}/{action}
	if raw := r.PathValue("groupId"); raw != "" {
		gid, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || gid <= 0 {
			writeAPIError(w, 400, "invalid_group_id", "无效的别名组 ID")
			return
		}
		if err := a.store.DeleteDailyDiscoveryAliasGroup(ctx, gid); err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}

	if raw := r.PathValue("watchId"); raw != "" {
		wid, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || wid <= 0 {
			writeAPIError(w, 400, "invalid_watch_id", "无效的待查条目 ID")
			return
		}
		if err := a.store.DeleteDailyDiscoveryWatchlist(ctx, wid); err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		counts, _ := a.store.DailyDiscoveryCounts(ctx)
		writeJSON(w, 200, map[string]any{"ok": true, "counts": counts})
		return
	}

	if raw := r.PathValue("itemId"); raw != "" {
		itemID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || itemID <= 0 {
			writeAPIError(w, 400, "invalid_item", "无效的条目 ID")
			return
		}
		var newStatus string
		switch r.PathValue("action") {
		case "listened":
			newStatus = "listened"
		case "ignore":
			newStatus = "ignored"
		case "restore":
			newStatus = "active"
		default:
			http.NotFound(w, r)
			return
		}
		updated, err := a.store.UpdateDailyDiscoveryItemStatus(ctx, itemID, newStatus)
		if err != nil {
			a.dailyDiscoveryError(w, err)
			return
		}
		counts, _ := a.store.DailyDiscoveryCounts(ctx)
		writeJSON(w, 200, map[string]any{"ok": true, "item": toDailyDiscoveryItemDTO(updated), "counts": counts})
		return
	}

	http.NotFound(w, r)
}

func (a *App) handleDailyDiscoveryCover(w http.ResponseWriter, r *http.Request) {
	itemID, err := strconv.ParseInt(r.PathValue("itemId"), 10, 64)
	if err != nil || itemID <= 0 {
		writeAPIError(w, 400, "invalid_item", "无效的条目 ID")
		return
	}
	if a.dailyDiscovery == nil {
		http.NotFound(w, r)
		return
	}
	path, err := a.dailyDiscovery.CachedCover(r.Context(), itemID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, path)
}

func (a *App) dailyDiscoveryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrInvalidDailyDiscoverySettings):
		writeAPIError(w, 400, "invalid_settings", "定时小时须在 0–23（或留空），每日额度须在 1–20（或留空）")
	case errors.Is(err, storage.ErrInvalidAliasGroup):
		writeAPIError(w, 400, "invalid_alias_group", "别名等价组至少需要 2 个不同的艺人名")
	case errors.Is(err, storage.ErrAcquisitionTargetActive):
		writeAPIError(w, 409, "acquisition_active", "该条目正在获取中，请先取消获取任务")
	case errors.Is(err, dailydiscovery.ErrAlreadyRunning):
		writeAPIError(w, 409, "running", "每日发掘正在刷新中，请稍候")
	case errors.Is(err, dailydiscovery.ErrNotConfigured):
		writeAPIError(w, 400, "not_configured", err.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeAPIError(w, 404, "not_found", "对应记录不存在")
	default:
		// Never log raw err directly in case a future wrapped error includes a URL/secret.
		a.logger.Error("daily discovery request failed", "kind", fmt.Sprintf("%T", err))
		writeAPIError(w, 500, "daily_discovery_failed", "每日发掘请求失败，请稍后重试")
	}
}
