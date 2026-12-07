package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientSendMessageCustomBaseURLAndThreadID(t *testing.T) {
	var gotPath string
	var gotBody SendMessageRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer srv.Close()

	client := NewClient("123456:TOP-SECRET", srv.URL+"/")
	err := client.SendMessage(context.Background(), SendMessageRequest{
		ChatID:          "-100999888",
		Text:            "hello world",
		MessageThreadID: 77,
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if gotPath != "/bot123456:TOP-SECRET/sendMessage" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
	if gotBody.ChatID != "-100999888" || gotBody.Text != "hello world" || gotBody.MessageThreadID != 77 {
		t.Fatalf("unexpected request body: %+v", gotBody)
	}
}

func TestClientErrorClassificationAndTokenRedaction(t *testing.T) {
	const secretToken = "987654:SUPER-SECRET-BOT-TOKEN"

	t.Run("429 retry_after", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 12","parameters":{"retry_after":12}}`))
		}))
		defer srv.Close()
		client := NewClient(secretToken, srv.URL)
		err := client.SendMessage(context.Background(), SendMessageRequest{ChatID: "123", Text: "hi"})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || !apiErr.RateLimited() || apiErr.RetryAfter != 12 {
			t.Fatalf("expected 429 APIError with RetryAfter=12, got %v", err)
		}
	})

	t.Run("401 permanent and redacted", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized for /bot` + secretToken + `/sendMessage"}`))
		}))
		defer srv.Close()
		client := NewClient(secretToken, srv.URL)
		err := client.SendMessage(context.Background(), SendMessageRequest{ChatID: "123", Text: "hi"})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || !apiErr.Permanent() {
			t.Fatalf("expected permanent 401 APIError, got %v", err)
		}
		if strings.Contains(err.Error(), secretToken) {
			t.Fatalf("error leaked secret token: %s", err.Error())
		}
	})

	t.Run("network connection failure redacts URL token", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		closedURL := srv.URL
		srv.Close()

		client := NewClient(secretToken, closedURL)
		client.HTTP.Timeout = 2 * time.Second
		err := client.SendMessage(context.Background(), SendMessageRequest{ChatID: "123", Text: "hi"})
		if err == nil {
			t.Fatal("expected network error")
		}
		if strings.Contains(err.Error(), secretToken) {
			t.Fatalf("network error leaked secret token: %s", err.Error())
		}
		if !strings.Contains(err.Error(), "[REDACTED]") {
			t.Fatalf("expected redacted placeholder in network error: %s", err.Error())
		}
	})

	t.Run("HTTP client preserves proxy from environment and disables redirects", func(t *testing.T) {
		client := NewClient(secretToken, "")
		if client.BaseURL != DefaultAPIBaseURL {
			t.Fatalf("default BaseURL = %s, want %s", client.BaseURL, DefaultAPIBaseURL)
		}
		if client.HTTP.Transport != nil {
			t.Fatalf("expected nil Transport to inherit http.DefaultTransport (ProxyFromEnvironment)")
		}
		if client.HTTP.CheckRedirect == nil {
			t.Fatalf("expected CheckRedirect policy to block token-leaking redirects")
		}
	})

	t.Run("redirects are never followed", func(t *testing.T) {
		redirectHits := 0
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirectHits++
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/leak", http.StatusTemporaryRedirect)
		}))
		defer relay.Close()

		client := NewClient(secretToken, relay.URL)
		err := client.SendMessage(context.Background(), SendMessageRequest{ChatID: "123", Text: "hi"})
		if err == nil {
			t.Fatal("expected error for 307 redirect")
		}
		if redirectHits != 0 {
			t.Fatalf("redirect target was contacted %d times; redirects must be blocked", redirectHits)
		}
		if strings.Contains(err.Error(), secretToken) {
			t.Fatalf("redirect error leaked secret token: %s", err.Error())
		}
	})

	t.Run("explicit HTTP status takes precedence over body error_code", func(t *testing.T) {
		srv502 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":403,"description":"upstream gateway error"}`))
		}))
		defer srv502.Close()
		err := NewClient(secretToken, srv502.URL).SendMessage(context.Background(), SendMessageRequest{ChatID: "123", Text: "hi"})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Permanent() || !apiErr.Temporary() {
			t.Fatalf("HTTP 502 with body 403 must be Temporary and not Permanent, got %#v", apiErr)
		}

		srv429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":403,"description":"rate limited","parameters":{"retry_after":9}}`))
		}))
		defer srv429.Close()
		err = NewClient(secretToken, srv429.URL).SendMessage(context.Background(), SendMessageRequest{ChatID: "123", Text: "hi"})
		if !errors.As(err, &apiErr) || !apiErr.RateLimited() || apiErr.Permanent() {
			t.Fatalf("HTTP 429 must be RateLimited and not Permanent, got %#v", apiErr)
		}
	})
}

func TestValidateAPIBaseURL(t *testing.T) {
	if got, err := ValidateAPIBaseURL(""); err != nil || got != DefaultAPIBaseURL {
		t.Fatalf("empty base URL = %q err=%v", got, err)
	}
	if got, err := ValidateAPIBaseURL("https://proxy.example.com/tg/"); err != nil || got != "https://proxy.example.com/tg" {
		t.Fatalf("valid proxy URL = %q err=%v", got, err)
	}
	// Escaped relay path must be preserved and idempotent across repeated validations.
	escaped, err := ValidateAPIBaseURL("https://proxy.example.com/a%2Fb/")
	if err != nil || escaped != "https://proxy.example.com/a%2Fb" {
		t.Fatalf("escaped relay URL = %q err=%v", escaped, err)
	}
	escaped2, err := ValidateAPIBaseURL(escaped)
	if err != nil || escaped2 != escaped {
		t.Fatalf("re-validated escaped URL = %q err=%v", escaped2, err)
	}
	for _, bad := range []string{
		"ftp://example.com",
		"javascript:alert(1)",
		"https://",
		"https://:8443",
		"https://user:pass@example.com",
		"https://example.com?a=1",
		"https://api.telegram.org/bot123456:SECRET/sendMessage",
		"https://proxy.example.com/tg/bot123456:SECRET",
	} {
		_, err := ValidateAPIBaseURL(bad)
		if err == nil {
			t.Fatalf("expected error for invalid base URL %q", bad)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("validation error echoed secret: %s", err.Error())
		}
	}
}
