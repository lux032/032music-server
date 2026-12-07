package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/appmeta"
)

const defaultHTTPTimeout = 20 * time.Second

func rejectRedirects(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

type SendMessageRequest struct {
	ChatID          string `json:"chat_id"`
	Text            string `json:"text"`
	MessageThreadID int64  `json:"message_thread_id,omitempty"`
}

// APIError represents a non-OK response from the Telegram Bot API.
type APIError struct {
	StatusCode  int
	ErrorCode   int
	Description string
	RetryAfter  int
}

func (e *APIError) Error() string {
	code := e.StatusCode
	if code == 0 || (code >= 200 && code < 300 && e.ErrorCode != 0) {
		code = e.ErrorCode
	}
	if e.Description != "" {
		return fmt.Sprintf("Telegram API 错误 (%d): %s", code, e.Description)
	}
	return fmt.Sprintf("Telegram API HTTP %d", e.StatusCode)
}

func (e *APIError) RateLimited() bool {
	if e.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if e.StatusCode >= 300 {
		return false
	}
	return e.ErrorCode == http.StatusTooManyRequests
}

func (e *APIError) Permanent() bool {
	if e.StatusCode >= 300 {
		switch e.StatusCode {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return true
		default:
			return false
		}
	}
	switch e.ErrorCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	default:
		return false
	}
}

func (e *APIError) Temporary() bool {
	if e.RateLimited() {
		return true
	}
	if e.StatusCode >= 500 {
		return true
	}
	if e.StatusCode >= 300 {
		return false
	}
	return e.ErrorCode >= 500
}

type Client struct {
	HTTP      *http.Client
	BaseURL   string
	Token     string
	UserAgent string
}

// NewClient constructs a Telegram Bot API client that respects HTTP_PROXY /
// HTTPS_PROXY / NO_PROXY via http.DefaultTransport while disabling automatic
// redirects so token-bearing URLs and message bodies are never forwarded.
func NewClient(token, baseURL string) *Client {
	normalized, err := ValidateAPIBaseURL(baseURL)
	if err != nil {
		normalized = DefaultAPIBaseURL
	}
	return &Client{
		HTTP: &http.Client{
			Timeout:       defaultHTTPTimeout,
			CheckRedirect: rejectRedirects,
		},
		BaseURL:   normalized,
		Token:     strings.TrimSpace(token),
		UserAgent: "032-Music-Server (" + appmeta.RepoURL + ")",
	}
}

type apiResponse struct {
	OK          bool   `json:"ok"`
	ErrorCode   int    `json:"error_code"`
	Description string `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

func (c *Client) SendMessage(ctx context.Context, payload SendMessageRequest) error {
	token := strings.TrimSpace(c.Token)
	if token == "" {
		return errors.New("Bot Token 未配置")
	}
	payload.ChatID = strings.TrimSpace(payload.ChatID)
	if payload.ChatID == "" {
		return errors.New("Chat ID 未配置")
	}
	baseURL, err := ValidateAPIBaseURL(c.BaseURL)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("编码消息失败: %w", err)
	}
	endpoint := baseURL + "/bot" + token + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New(RedactToken(err.Error(), token))
	}
	req.Header.Set("Content-Type", "application/json")
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout:       defaultHTTPTimeout,
			CheckRedirect: rejectRedirects,
		}
	} else if httpClient.CheckRedirect == nil {
		clone := *httpClient
		clone.CheckRedirect = rejectRedirects
		httpClient = &clone
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return errors.New(RedactToken(err.Error(), token))
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return &APIError{
			StatusCode:  resp.StatusCode,
			Description: "目标地址返回重定向响应（已拒绝跟随以保护 Bot Token）",
		}
	}

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if readErr != nil {
		return errors.New(RedactToken(readErr.Error(), token))
	}

	var parsed apiResponse
	_ = json.Unmarshal(respBody, &parsed)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && parsed.OK {
		return nil
	}

	desc := RedactToken(strings.TrimSpace(parsed.Description), token)
	if desc == "" && len(respBody) > 0 {
		snippet := strings.TrimSpace(string(respBody))
		if len(snippet) > 200 {
			snippet = snippet[:200] + "..."
		}
		desc = RedactToken(snippet, token)
	}
	return &APIError{
		StatusCode:  resp.StatusCode,
		ErrorCode:   parsed.ErrorCode,
		Description: desc,
		RetryAfter:  parsed.Parameters.RetryAfter,
	}
}
