package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/telegram"
)

const notificationsSettingsPath = "/admin/settings/notifications"

type notificationsSettingsPageData struct {
	Chrome
	Settings     storage.TelegramNotificationSettings
	Stats        storage.TelegramOutboxStats
	FailedItems  []storage.TelegramOutboxItem
	Configured   bool
	Notice       string
	DefaultAPI   string
	MinThreshold int
	MaxThreshold int
}

type notificationsStatusDTO struct {
	Configured  bool                                 `json:"configured"`
	Settings    storage.TelegramNotificationSettings `json:"settings"`
	Stats       storage.TelegramOutboxStats          `json:"stats"`
	FailedItems []storage.TelegramOutboxItem         `json:"failedItems"`
}

func (a *App) handleNotificationsSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	settings, err := a.store.TelegramNotificationSettings(ctx)
	if err != nil {
		a.logger.Error("load telegram notification settings", "error", err)
		http.Error(w, "读取通知设置失败", http.StatusInternalServerError)
		return
	}
	stats, err := a.store.TelegramOutboxStats(ctx)
	if err != nil {
		a.logger.Error("load telegram outbox stats", "error", err)
		http.Error(w, "读取通知队列状态失败", http.StatusInternalServerError)
		return
	}
	failedItems, err := a.store.ListFailedTelegramNotifications(ctx, 20)
	if err != nil {
		a.logger.Error("list failed telegram notifications", "error", err)
		http.Error(w, "读取失败通知记录失败", http.StatusInternalServerError)
		return
	}
	session, _ := a.sessions.get(r)
	a.render(w, http.StatusOK, "notifications-settings.html", notificationsSettingsPageData{
		Chrome:       a.chromeFor(ctx, session, "notifications"),
		Settings:     settings,
		Stats:        stats,
		FailedItems:  failedItems,
		Configured:   settings.BotTokenSet && strings.TrimSpace(settings.ChatID) != "",
		Notice:       r.URL.Query().Get("notice"),
		DefaultAPI:   telegram.DefaultAPIBaseURL,
		MinThreshold: storage.TelegramMinBatchCollapseThreshold,
		MaxThreshold: storage.TelegramMaxBatchCollapseThreshold,
	})
}

func (a *App) handleSaveNotificationsSettings(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "无效表单", http.StatusBadRequest)
		return
	}
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	cur, err := a.store.TelegramNotificationSettings(ctx)
	if err != nil {
		a.logger.Error("load current telegram notification settings", "error", err)
		http.Error(w, "读取通知设置失败", http.StatusInternalServerError)
		return
	}

	enabled := r.FormValue("enabled") != ""
	botToken := strings.TrimSpace(r.FormValue("bot_token"))
	clearToken := r.FormValue("clear_token") != ""
	chatID := strings.TrimSpace(r.FormValue("chat_id"))
	threadRaw := strings.TrimSpace(r.FormValue("message_thread_id"))
	apiBaseURL := strings.TrimSpace(r.FormValue("api_base_url"))
	thresholdRaw := strings.TrimSpace(r.FormValue("batch_collapse_threshold"))

	var threadID int64
	if threadRaw != "" {
		parsed, parseErr := strconv.ParseInt(threadRaw, 10, 64)
		if parseErr != nil || parsed <= 0 {
			redirectWithNotice(w, r, notificationsSettingsPath, "保存失败：话题 ID（message_thread_id）必须为正整数")
			return
		}
		threadID = parsed
	}

	if apiBaseURL != "" {
		validated, valErr := telegram.ValidateAPIBaseURL(apiBaseURL)
		if valErr != nil {
			redirectWithNotice(w, r, notificationsSettingsPath, "保存失败："+valErr.Error())
			return
		}
		apiBaseURL = validated
	}

	threshold := storage.TelegramDefaultBatchCollapseThreshold
	if thresholdRaw != "" {
		parsed, parseErr := strconv.Atoi(thresholdRaw)
		if parseErr != nil || parsed < storage.TelegramMinBatchCollapseThreshold || parsed > storage.TelegramMaxBatchCollapseThreshold {
			redirectWithNotice(w, r, notificationsSettingsPath, fmt.Sprintf("保存失败：批量合并阈值必须在 %d 到 %d 之间", storage.TelegramMinBatchCollapseThreshold, storage.TelegramMaxBatchCollapseThreshold))
			return
		}
		threshold = parsed
	}

	if clearToken {
		enabled = false
		botToken = ""
	} else if enabled {
		hasToken := botToken != "" || cur.BotTokenSet
		if !hasToken || chatID == "" {
			redirectWithNotice(w, r, notificationsSettingsPath, "启用 Telegram 通知前请填写并保存 Bot Token 与目标 Chat ID")
			return
		}
	}

	if err := a.store.UpdateTelegramNotificationSettings(ctx, storage.TelegramNotificationSettingsUpdate{
		Enabled:                enabled,
		BotToken:               botToken,
		ClearToken:             clearToken,
		ChatID:                 chatID,
		MessageThreadID:        threadID,
		APIBaseURL:             apiBaseURL,
		BatchCollapseThreshold: threshold,
	}); err != nil {
		if errors.Is(err, storage.ErrTelegramIncompleteCredentials) {
			redirectWithNotice(w, r, notificationsSettingsPath, "启用 Telegram 通知前请填写并保存 Bot Token 与目标 Chat ID")
			return
		}
		a.logger.Error("save telegram notification settings", "error", telegram.RedactToken(err.Error(), botToken))
		redirectWithNotice(w, r, notificationsSettingsPath, "保存通知设置失败，请稍后重试")
		return
	}

	if a.telegram != nil && enabled {
		a.telegram.Wake()
	}

	if clearToken {
		redirectWithNotice(w, r, notificationsSettingsPath, "已清除 Bot Token 并停用 Telegram 通知")
		return
	}
	redirectWithNotice(w, r, notificationsSettingsPath, "Telegram 通知设置已保存")
}

func (a *App) handleTestTelegramNotification(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRFHeader(r) && !a.validCSRF(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]string{"code": "invalid_csrf", "message": "安全校验失败，请刷新页面后重试"}})
		return
	}
	if a.telegram == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "unavailable", "message": "通知服务未启用"}})
		return
	}
	if err := a.telegram.SendTestMessage(r.Context()); err != nil {
		status := http.StatusBadGateway
		msg := err.Error()
		if strings.Contains(msg, "请先保存") || strings.Contains(msg, "API 地址") {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{"error": map[string]string{"code": "telegram_test_failed", "message": msg}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "测试消息已发送到 Telegram"})
}

func (a *App) handleRetryTelegramNotifications(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	count, err := a.store.RetryFailedTelegramNotifications(r.Context(), time.Now())
	if err != nil {
		a.logger.Error("retry failed telegram notifications", "error", err)
		redirectWithNotice(w, r, notificationsSettingsPath, "重试失败队列出错，请稍后重试")
		return
	}
	if a.telegram != nil && count > 0 {
		a.telegram.Wake()
	}
	if count == 0 {
		redirectWithNotice(w, r, notificationsSettingsPath, "当前没有需要重试的失败消息")
		return
	}
	redirectWithNotice(w, r, notificationsSettingsPath, fmt.Sprintf("已重新入队 %d 条失败消息，后台将立即尝试发送", count))
}

func (a *App) handleClearFailedTelegramNotifications(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	count, err := a.store.ClearFailedTelegramNotifications(r.Context(), time.Now())
	if err != nil {
		a.logger.Error("clear failed telegram notifications", "error", err)
		redirectWithNotice(w, r, notificationsSettingsPath, "清空失败队列出错，请稍后重试")
		return
	}
	if count == 0 {
		redirectWithNotice(w, r, notificationsSettingsPath, "当前没有可清空的失败消息")
		return
	}
	redirectWithNotice(w, r, notificationsSettingsPath, fmt.Sprintf("已清空 %d 条失败通知记录", count))
}

func (a *App) handleTelegramNotificationsStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	settings, err := a.store.TelegramNotificationSettings(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "read_failed", "message": "读取通知配置失败"}})
		return
	}
	stats, err := a.store.TelegramOutboxStats(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "read_failed", "message": "读取队列状态失败"}})
		return
	}
	failed, err := a.store.ListFailedTelegramNotifications(ctx, 20)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"code": "read_failed", "message": "读取失败记录失败"}})
		return
	}
	if failed == nil {
		failed = []storage.TelegramOutboxItem{}
	}
	writeJSON(w, http.StatusOK, notificationsStatusDTO{
		Configured:  settings.BotTokenSet && strings.TrimSpace(settings.ChatID) != "",
		Settings:    settings,
		Stats:       stats,
		FailedItems: failed,
	})
}
