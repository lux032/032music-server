package telegram

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

const DefaultAPIBaseURL = "https://api.telegram.org"

var botPathTokenRe = regexp.MustCompile(`(?i)/bot[^/\s?#&"']+`)

// RedactToken removes both the explicit bot token and any Telegram /bot<token>
// URL path segment from error messages, logs, or stored diagnostics.
func RedactToken(s, token string) string {
	if s == "" {
		return ""
	}
	out := s
	if token = strings.TrimSpace(token); token != "" {
		out = strings.ReplaceAll(out, token, "[REDACTED]")
	}
	out = botPathTokenRe.ReplaceAllString(out, "/bot[REDACTED]")
	return out
}

// ValidateAPIBaseURL validates and normalizes an optional custom Telegram Bot
// API base URL while preserving escaped path segments and rejecting URLs that
// accidentally embed a /bot<token> credential path.
func ValidateAPIBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultAPIBaseURL, nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.New("API 地址格式无效")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("API 地址必须以 http:// 或 https:// 开头")
	}
	if strings.TrimSpace(parsed.Hostname()) == "" {
		return "", errors.New("API 地址缺少主机名")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("API 地址不能包含凭据、查询参数或片段")
	}
	escapedPath := parsed.EscapedPath()
	if botPathTokenRe.MatchString(parsed.Path) || botPathTokenRe.MatchString(escapedPath) {
		return "", errors.New("API 地址只需填写域名或反代前缀，不能包含 /bot<Token> 路径")
	}

	parsed.Scheme = scheme
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	if parsed.RawPath != "" {
		parsed.RawPath = strings.TrimRight(parsed.RawPath, "/")
	}
	return parsed.String(), nil
}
