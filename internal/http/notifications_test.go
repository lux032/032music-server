package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/telegram"
)

type stubTelegramSender struct {
	fn   func(telegram.SendMessageRequest) error
	sent []telegram.SendMessageRequest
}

func (s *stubTelegramSender) SendMessage(_ context.Context, req telegram.SendMessageRequest) error {
	s.sent = append(s.sent, req)
	if s.fn != nil {
		return s.fn(req)
	}
	return nil
}

func TestNotificationSettingsRoutesAuthCSRFValidationAndQueueActions(t *testing.T) {
	app, cookie, csrf := csrfSessionApp(t)
	ctx := context.Background()
	tgSvc := telegram.NewService(app.store, app.logger)
	tgSvc.SetMinSendInterval(0)
	stub := &stubTelegramSender{}
	tgSvc.SetClientFactory(func(_, _ string) telegram.Sender { return stub })
	app.SetTelegramNotifier(tgSvc)

	handler := app.Handler()
	doForm := func(path string, form url.Values, login bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if login {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// 1. Unauthenticated request is rejected / redirected to login.
	unauth := httptest.NewRequest(http.MethodGet, "/admin/settings/notifications", nil)
	uw := httptest.NewRecorder()
	handler.ServeHTTP(uw, unauth)
	if uw.Code != http.StatusSeeOther && uw.Code != http.StatusFound && uw.Code != http.StatusUnauthorized {
		t.Fatalf("expected redirect/401 for unauthenticated GET, got %d", uw.Code)
	}

	// 2. Unconfigured zero-state page renders cleanly without errors.
	getReq := httptest.NewRequest(http.MethodGet, "/admin/settings/notifications", nil)
	getReq.AddCookie(cookie)
	gw := httptest.NewRecorder()
	handler.ServeHTTP(gw, getReq)
	if gw.Code != http.StatusOK {
		t.Fatalf("GET notifications page = %d", gw.Code)
	}
	if !strings.Contains(gw.Body.String(), "尚未配置 Telegram Bot") {
		t.Fatalf("expected unconfigured zero state in HTML")
	}

	// 3. Invalid CSRF rejected on POST save & POST test.
	badCSRF := doForm("/admin/settings/notifications", url.Values{"csrfToken": {"wrong"}, "chat_id": {"123"}}, true)
	if badCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid CSRF on save, got %d", badCSRF.Code)
	}
	testBadCSRF := httptest.NewRequest(http.MethodPost, "/admin/settings/notifications/test", nil)
	testBadCSRF.AddCookie(cookie)
	testBadCSRF.Header.Set("X-CSRF-Token", "wrong")
	twBad := httptest.NewRecorder()
	handler.ServeHTTP(twBad, testBadCSRF)
	if twBad.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid CSRF on test, got %d", twBad.Code)
	}

	// 4. Enabling without token or chat_id must fail validation without mutating settings.
	w := doForm("/admin/settings/notifications", url.Values{
		"csrfToken":                {csrf},
		"enabled":                  {"on"},
		"chat_id":                  {""},
		"batch_collapse_threshold": {"5"},
	}, true)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "notice=") {
		t.Fatalf("expected validation redirect notice, got code=%d loc=%s", w.Code, w.Header().Get("Location"))
	}
	st, _ := app.store.TelegramNotificationSettings(ctx)
	if st.Enabled {
		t.Fatalf("settings must remain disabled after validation error")
	}

	// Invalid API base URL rejected (including pasted token-bearing Bot API URL).
	for _, badURL := range []string{"ftp://bad.example.com", "https://api.telegram.org/bot123:PASTED-SECRET/sendMessage"} {
		doForm("/admin/settings/notifications", url.Values{
			"csrfToken":    {csrf},
			"bot_token":    {"123:SECRET"},
			"chat_id":      {"999"},
			"api_base_url": {badURL},
		}, true)
		st, _ = app.store.TelegramNotificationSettings(ctx)
		if st.BotTokenSet || st.APIBaseURL != "" {
			t.Fatalf("invalid API base URL %q must not persist settings: %+v", badURL, st)
		}
	}

	// Invalid message_thread_id rejected.
	doForm("/admin/settings/notifications", url.Values{
		"csrfToken":         {csrf},
		"bot_token":         {"123:SECRET"},
		"chat_id":           {"999"},
		"message_thread_id": {"-5"},
	}, true)
	st, _ = app.store.TelegramNotificationSettings(ctx)
	if st.BotTokenSet {
		t.Fatalf("invalid message_thread_id must not persist settings")
	}

	// 5. Valid save persists settings and never leaks bot token in HTML or status JSON.
	const secretToken = "999111:HTTP-TEST-SECRET-TOKEN"
	w = doForm("/admin/settings/notifications", url.Values{
		"csrfToken":                {csrf},
		"enabled":                  {"on"},
		"bot_token":                {secretToken},
		"chat_id":                  {"-100888777"},
		"message_thread_id":        {"18"},
		"api_base_url":             {"https://tg-relay.example.com/"},
		"batch_collapse_threshold": {"7"},
	}, true)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid save, got %d", w.Code)
	}

	// Re-save leaving bot_token blank keeps stored secret.
	w = doForm("/admin/settings/notifications", url.Values{
		"csrfToken":                {csrf},
		"enabled":                  {"on"},
		"bot_token":                {""},
		"chat_id":                  {"-100888777"},
		"message_thread_id":        {"18"},
		"api_base_url":             {"https://tg-relay.example.com"},
		"batch_collapse_threshold": {"6"},
	}, true)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on blank-token update, got %d", w.Code)
	}
	creds, _ := app.store.TelegramNotificationCredentials(ctx)
	if creds.BotToken != secretToken {
		t.Fatalf("expected blank bot_token to preserve stored token")
	}

	// HTML page & status JSON must not contain raw secret token.
	gw2 := httptest.NewRecorder()
	handler.ServeHTTP(gw2, getReq)
	if strings.Contains(gw2.Body.String(), secretToken) {
		t.Fatalf("notifications HTML leaked bot token")
	}
	stReq := httptest.NewRequest(http.MethodGet, "/admin/settings/notifications/status.json", nil)
	stReq.AddCookie(cookie)
	sw := httptest.NewRecorder()
	handler.ServeHTTP(sw, stReq)
	if sw.Code != http.StatusOK || strings.Contains(sw.Body.String(), secretToken) {
		t.Fatalf("status.json failed or leaked token: code=%d body=%s", sw.Code, sw.Body.String())
	}
	var statusDTO notificationsStatusDTO
	if err := json.Unmarshal(sw.Body.Bytes(), &statusDTO); err != nil {
		t.Fatalf("decode status json: %v", err)
	}
	if !statusDTO.Configured || !statusDTO.Settings.Enabled || statusDTO.Settings.BatchCollapseThreshold != 6 || statusDTO.Settings.MessageThreadID != 18 {
		t.Fatalf("unexpected status DTO: %+v", statusDTO)
	}

	// 6. Test send endpoint: success and redacted error.
	testReq := httptest.NewRequest(http.MethodPost, "/admin/settings/notifications/test", nil)
	testReq.AddCookie(cookie)
	testReq.Header.Set("X-CSRF-Token", csrf)
	tw := httptest.NewRecorder()
	handler.ServeHTTP(tw, testReq)
	if tw.Code != http.StatusOK || len(stub.sent) != 1 {
		t.Fatalf("expected 200 and 1 sent test message, code=%d sent=%d body=%s", tw.Code, len(stub.sent), tw.Body.String())
	}

	stub.fn = func(telegram.SendMessageRequest) error {
		return errors.New("Post https://api.telegram.org/bot" + secretToken + "/sendMessage: dial tcp timeout")
	}
	testReq2 := httptest.NewRequest(http.MethodPost, "/admin/settings/notifications/test", nil)
	testReq2.AddCookie(cookie)
	testReq2.Header.Set("X-CSRF-Token", csrf)
	tw2 := httptest.NewRecorder()
	handler.ServeHTTP(tw2, testReq2)
	if tw2.Code != http.StatusBadGateway || strings.Contains(tw2.Body.String(), secretToken) {
		t.Fatalf("expected redacted 502 on test failure, code=%d body=%s", tw2.Code, tw2.Body.String())
	}

	// 7. Failed queue retry & clear actions.
	now := time.Now().UTC()
	if err := app.store.EnqueueTelegramNotifications(ctx, []storage.TelegramOutboxInput{
		{ScanJobID: 1, Kind: "album", AlbumID: 1, MessageText: "新专辑入库\n专辑：Test"},
	}, now); err != nil {
		t.Fatal(err)
	}
	due, ok, _ := app.store.NextDueTelegramNotification(ctx, now)
	if !ok {
		t.Fatal("expected enqueued item")
	}
	if err := app.store.FailTelegramNotification(ctx, due.ID, 1, "Telegram API 错误 (403): Forbidden", now); err != nil {
		t.Fatal(err)
	}
	// A successful test send clears LastError, but the page must NOT show the
	// healthy banner while failed rows remain in the outbox.
	stub.fn = nil
	testReq3 := httptest.NewRequest(http.MethodPost, "/admin/settings/notifications/test", nil)
	testReq3.AddCookie(cookie)
	testReq3.Header.Set("X-CSRF-Token", csrf)
	tw3 := httptest.NewRecorder()
	handler.ServeHTTP(tw3, testReq3)
	if tw3.Code != http.StatusOK {
		t.Fatalf("expected 200 on recovery test send, got %d", tw3.Code)
	}
	gwWarn := httptest.NewRecorder()
	handler.ServeHTTP(gwWarn, getReq)
	if strings.Contains(gwWarn.Body.String(), "投递通道正常，无未处理错误") || !strings.Contains(gwWarn.Body.String(), "历史失败通知") {
		t.Fatalf("page must show failed-queue warning rather than healthy banner while failed rows exist")
	}

	rw := doForm("/admin/settings/notifications/retry", url.Values{"csrfToken": {csrf}}, true)
	if rw.Code != http.StatusSeeOther {
		t.Fatalf("retry code = %d", rw.Code)
	}
	stats, _ := app.store.TelegramOutboxStats(ctx)
	if stats.Pending != 1 || stats.Failed != 0 {
		t.Fatalf("expected pending=1 failed=0 after retry, got %+v", stats)
	}

	if err := app.store.FailTelegramNotification(ctx, due.ID, 1, "Telegram API 错误 (403): Forbidden", now); err != nil {
		t.Fatal(err)
	}
	cw := doForm("/admin/settings/notifications/clear-failed", url.Values{"csrfToken": {csrf}}, true)
	if cw.Code != http.StatusSeeOther {
		t.Fatalf("clear-failed code = %d", cw.Code)
	}
	stats, _ = app.store.TelegramOutboxStats(ctx)
	if stats.Pending != 0 || stats.Failed != 0 {
		t.Fatalf("expected empty outbox after clear-failed, got %+v", stats)
	}

	// 8. Clear token removes secret and forces enabled=false.
	w = doForm("/admin/settings/notifications", url.Values{
		"csrfToken":   {csrf},
		"enabled":     {"on"},
		"clear_token": {"on"},
		"chat_id":     {"-100888777"},
	}, true)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("clear token code = %d", w.Code)
	}
	st, _ = app.store.TelegramNotificationSettings(ctx)
	if st.Enabled || st.BotTokenSet {
		t.Fatalf("expected cleared token to disable notifications, got %+v", st)
	}
}
