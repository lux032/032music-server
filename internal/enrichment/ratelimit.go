package enrichment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/sourcegate"
	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
	"github.com/lux032/032music-server/internal/websearch"
)

// ErrRateLimited marks errors caused by a remote source asking us to back off
// (HTTP 429, or 503 with a Retry-After header, or the Last.fm rate-limit error
// code 29). Run loops stop the current run when they see it instead of
// counting it towards the consecutive-failure circuit breaker.
var ErrRateLimited = sourcegate.ErrRateLimited

// RateLimitError describes one rate-limit response from a remote source.
type RateLimitError struct {
	CooldownOnly bool
	Source       string
	StatusCode   int
	RetryAfter   time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("%s rate limited (HTTP %d), retry after %s", e.Source, e.StatusCode, e.RetryAfter)
}

func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

func asRateLimited(err error) *RateLimitError {
	var rateLimited *RateLimitError
	if errors.As(err, &rateLimited) {
		return rateLimited
	}
	var llmErr *tagging.LLMError
	if errors.As(err, &llmErr) && llmErr.Kind == tagging.KindRateLimit {
		return &RateLimitError{Source: "ai", StatusCode: http.StatusTooManyRequests, RetryAfter: defaultRateLimitBackoff}
	}
	var webErr *websearch.WebError
	if errors.As(err, &webErr) && webErr.Status == http.StatusTooManyRequests {
		source := strings.ToLower(strings.TrimSpace(webErr.Provider))
		if source == "" {
			source = "websearch"
		}
		ra := webErr.RetryAfter
		if ra <= 0 {
			ra = defaultRateLimitBackoff
		}
		return &RateLimitError{Source: source, StatusCode: http.StatusTooManyRequests, RetryAfter: ra}
	}
	return nil
}

const (
	// defaultRateLimitBackoff applies when Retry-After is missing or invalid.
	defaultRateLimitBackoff = time.Minute
	// maxRateLimitBackoff caps any Retry-After a server sends.
	maxRateLimitBackoff = 10 * time.Minute
)

// parseRetryAfter interprets a Retry-After header value, which is either a
// number of seconds or an HTTP date. Missing or unparsable values fall back
// to defaultRateLimitBackoff; the result is capped at maxRateLimitBackoff.
func parseRetryAfter(h string, now time.Time) time.Duration {
	return sourcegate.ParseRetryAfter(h, now)
}

// isRateLimitResponse reports whether the response asks the client to back
// off: 429 always does; 503 only when it carries a Retry-After header.
func isRateLimitResponse(status int, header http.Header) bool {
	return status == http.StatusTooManyRequests ||
		(status == http.StatusServiceUnavailable && header.Get("Retry-After") != "")
}

// sleepContext waits d or until ctx is done. It is the default Manager.sleep
// and stays a field so tests can observe waits without really sleeping.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// noteRateLimited pushes back the next allowed request time of a throttled
// source. Gate-owned sources share their cooldown with other gate users;
// other sources keep their cooldown in the manager.
func (m *Manager) noteRateLimited(source string, retryAfter time.Duration) {
	until := m.clockNow().Add(retryAfter)
	m.blockSourceUntil(source, until)
}

// NoteRateLimited records a rate-limit backoff for source. It is exported so
// integration tests outside this package (HTTP handlers) can put a manager
// into the backoff state without a network round trip.
func (m *Manager) NoteRateLimited(source string, retryAfter time.Duration) {
	m.noteRateLimited(source, retryAfter)
}

// SetMusicBrainzBaseURL overrides the MusicBrainz API base URL. 只供测试使用，
// 只能在管理器空闲时调用（没有进行中的匹配/刷新任务，否则会与在读请求产生
// 数据竞争）。
func (m *Manager) SetMusicBrainzBaseURL(base string) { m.musicBrainzBase = base }

// SetBangumiBaseURL overrides the Bangumi subject API base URL for integration
// tests. Interactive tests use an httptest server and never access the network.
func (m *Manager) SetBangumiBaseURL(base string) { m.phaseEndpoints = bangumiEndpoints(base) }

// SetPosterBackfillTestHook 安装海报补全的测试钩子（在 goroutine 开始处理
// 列表前调用）。只供测试使用，让“正在补全”状态的观察成为确定性事件。
func (m *Manager) SetPosterBackfillTestHook(hook func()) { m.testPosterBackfillHook = hook }

// SetArtistImageBackfillTestHook 安装头像补全的测试钩子（在补全项下载前、
// guarded 写入前调用）。只供测试使用，让并发自定义头像/身份漂移的写入
// 拒绝成为确定性事件。
func (m *Manager) SetArtistImageBackfillTestHook(hook func(artistID int64)) {
	m.testImageBackfillHook = hook
}

// rateLimitBackoff returns the fixed wait for the nth consecutive rate-limit
// response on one item (1-based): 30s, 60s, then 180s. Fixed steps are used
// instead of the source's Retry-After because sources may omit it or send very
// short values, which burned through the retry budget almost instantly.
func rateLimitBackoff(attempt int) time.Duration {
	switch {
	case attempt <= 1:
		return 30 * time.Second
	case attempt == 2:
		return time.Minute
	default:
		return 3 * time.Minute
	}
}

// logSourceResponse records diagnostic headers without exposing the requested
// artist, URL query, credentials or response body. Log only throttling and
// server errors; expected cache misses (404) remain quiet.
func (m *Manager) logSourceResponse(source, operation string, response *http.Response) {
	if response.StatusCode != http.StatusTooManyRequests && response.StatusCode < 500 {
		return
	}
	m.logger.Warn("metadata source response",
		"source", source,
		"operation", operation,
		"status", response.StatusCode,
		"rateLimited", sourcegate.IsRateLimitResponse(source, response.StatusCode, response.Header),
		"retryAfter", response.Header.Get("Retry-After"),
		"rateLimitLimit", response.Header.Get("X-RateLimit-Limit"),
		"rateLimitRemaining", response.Header.Get("X-RateLimit-Remaining"),
		"rateLimitReset", response.Header.Get("X-RateLimit-Reset"),
		"date", response.Header.Get("Date"),
	)
}

// rateLimitedError records the backoff for source and returns the error.
func (m *Manager) rateLimitedError(source string, statusCode int, retryAfter time.Duration) *RateLimitError {
	m.noteRateLimited(source, retryAfter)
	return &RateLimitError{Source: source, StatusCode: statusCode, RetryAfter: retryAfter}
}

// doSourceJSON performs a JSON request for source, translating 429 (and 503
// with Retry-After) into a RateLimitError and pushing back the source's next
// allowed request time.
func (m *Manager) doSourceJSON(client *http.Client, req *http.Request, source string, target any) error {
	if err := m.checkSourceCooldown(source); err != nil {
		return err
	}
	response, err := client.Do(req)
	if err != nil {
		return RedactSourceError(err)
	}
	defer response.Body.Close()
	m.logSourceResponse(source, "json", response)
	if sourcegate.IsRateLimitResponse(source, response.StatusCode, response.Header) {
		retryAfter := parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
		return m.rateLimitedError(source, response.StatusCode, retryAfter)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("remote service returned %s", response.Status)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(target)
}

// sourceDisplayName renders a rate-limited source in Chinese run messages.
func sourceDisplayName(source string) string {
	if strings.HasPrefix(source, "artist image:") {
		if host := strings.TrimSpace(strings.TrimPrefix(source, "artist image:")); host != "" {
			return "图片源（" + host + "）"
		}
		return "歌手图片"
	}
	if strings.HasPrefix(source, "artist image") {
		return "歌手图片"
	}
	switch source {
	case "bangumi":
		return "Bangumi"
	case "musicbrainz":
		return "MusicBrainz"
	case "lastfm":
		return "Last.fm"
	case "wikidata":
		return "Wikidata"
	case "wikipedia":
		return "Wikipedia"
	case "spotify":
		return "Spotify"
	case "deezer":
		return "Deezer"
	case "fanart":
		return "Fanart.tv"
	case "ai":
		return "AI 模型服务"
	case "tavily":
		return "Tavily 联网"
	case "native":
		return "模型原生联网"
	case "deepseek":
		return "DeepSeek 联网"
	case "work poster":
		return "作品海报"
	default:
		return "外部来源"
	}
}

// rateLimitRunMessage is the persisted run message when a run stops because a
// source rate limited it.
func rateLimitRunMessage(err *RateLimitError) string {
	status := err.StatusCode
	if status == 0 {
		status = http.StatusTooManyRequests
	}
	return fmt.Sprintf("%s 限流（%d），已停止本轮，约 %d 分钟后可重试", sourceDisplayName(err.Source), status, rateLimitMinutes(err.RetryAfter))
}

// rateLimitMinutes renders a backoff duration as whole minutes (at least 1).
func rateLimitMinutes(d time.Duration) int {
	minutes := int((d + time.Minute - 1) / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	return minutes
}

// noticeSourceName renders the source for interactive notices: image
// download labels collapse to "图片源" so messages do not read redundantly
// ("图片/简介因歌手图片限流"). Run messages keep the specific label via
// sourceDisplayName.
func noticeSourceName(source string) string {
	if strings.HasPrefix(source, "artist image") || source == "work poster" {
		return "图片源"
	}
	return sourceDisplayName(source)
}

// RateLimitedSourceName returns the notice-facing Chinese name of the source
// that rate limited the request; ok is false for every other error.
func RateLimitedSourceName(err error) (name string, ok bool) {
	rateLimited := asRateLimited(err)
	if rateLimited == nil {
		return "", false
	}
	return noticeSourceName(rateLimited.Source), true
}

// RateLimitNoticeParts returns the notice-facing Chinese source name and the
// backoff in whole minutes for interactive handler messages.
func RateLimitNoticeParts(err error) (source string, minutes int, ok bool) {
	rateLimited := asRateLimited(err)
	if rateLimited == nil {
		return "", 0, false
	}
	return noticeSourceName(rateLimited.Source), rateLimitMinutes(rateLimited.RetryAfter), true
}

// RateLimitNotice renders a friendly Chinese notice for interactive handlers
// when err is a rate-limit error. ok is false for every other error.
func RateLimitNotice(err error) (notice string, ok bool) {
	source, minutes, ok := RateLimitNoticeParts(err)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%s 限流中，约 %d 分钟后再试", source, minutes), true
}

const (
	defaultBangumiInterval = 500 * time.Millisecond
	minBangumiInterval     = 200 * time.Millisecond
	maxBangumiInterval     = 10 * time.Second
	// defaultMBInterval is the MusicBrainz request spacing. MB's official cap is
	// 1 request/second, but running continuously at the cap for hours still
	// triggers intermittent 503s from its overload protection, so the default
	// stays below the cap.
	defaultMBInterval = 2 * time.Second
)

// parseBangumiIntervalMS parses MUSIC_SERVER_BANGUMI_INTERVAL_MS (milliseconds,
// 200–10000). ok is false for unparsable or out-of-range values.
func parseBangumiIntervalMS(value string) (interval time.Duration, ok bool) {
	ms, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0, false
	}
	interval = time.Duration(ms) * time.Millisecond
	if interval < minBangumiInterval || interval > maxBangumiInterval {
		return 0, false
	}
	return interval, true
}

// mbIntervalFromEnv reads the MusicBrainz request interval from
// MUSIC_SERVER_MB_INTERVAL_MS, falling back to defaultMBInterval (with a
// warning) for missing or invalid values. Bounds match the Bangumi interval.
func mbIntervalFromEnv(logger *slog.Logger) time.Duration {
	raw := strings.TrimSpace(os.Getenv("MUSIC_SERVER_MB_INTERVAL_MS"))
	if raw == "" {
		return defaultMBInterval
	}
	if interval, ok := parseBangumiIntervalMS(raw); ok {
		return interval
	}
	logger.Warn("invalid MUSIC_SERVER_MB_INTERVAL_MS, using default", "value", raw, "default", defaultMBInterval.String())
	return defaultMBInterval
}

// BangumiIntervalFromEnv reads the Bangumi request interval from
// MUSIC_SERVER_BANGUMI_INTERVAL_MS, falling back to the default (with a
// warning) for missing or invalid values.
func BangumiIntervalFromEnv(logger *slog.Logger) time.Duration {
	raw := strings.TrimSpace(os.Getenv("MUSIC_SERVER_BANGUMI_INTERVAL_MS"))
	if raw == "" {
		return defaultBangumiInterval
	}
	if interval, ok := parseBangumiIntervalMS(raw); ok {
		return interval
	}
	logger.Warn("invalid MUSIC_SERVER_BANGUMI_INTERVAL_MS, using default", "value", raw, "default", defaultBangumiInterval.String())
	return defaultBangumiInterval
}

func (m *Manager) blockSourceUntil(source string, until time.Time) {
	if m.gate.Owns(source) {
		m.gate.Block(source, until)
		return
	}
	m.cooldownMu.Lock()
	defer m.cooldownMu.Unlock()
	if m.blockedUntil == nil {
		m.blockedUntil = map[string]time.Time{}
	}
	if len(m.blockedUntil) > 256 {
		now := m.clockNow()
		for k, exp := range m.blockedUntil {
			if !exp.After(now) {
				delete(m.blockedUntil, k)
			}
		}
	}
	if until.After(m.blockedUntil[source]) {
		m.blockedUntil[source] = until
	}
}
func (m *Manager) sourceBlockedUntil(source string) time.Time {
	if m.gate.Owns(source) {
		return m.gate.BlockedUntil(source)
	}
	m.cooldownMu.Lock()
	defer m.cooldownMu.Unlock()
	return m.blockedUntil[source]
}
func (m *Manager) checkSourceCooldown(source string) error {
	until := m.sourceBlockedUntil(source)
	if until.After(m.clockNow()) {
		return &RateLimitError{CooldownOnly: true, Source: source, StatusCode: 429, RetryAfter: until.Sub(m.clockNow())}
	}
	return nil
}

func (m *Manager) clockNow() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

type sanitizedSourceError struct {
	msg string
	err error
}

func (e sanitizedSourceError) Error() string { return e.msg }
func (e sanitizedSourceError) Unwrap() error { return e.err }

// RedactSourceError 剥离 *url.Error 包裹的请求 URL 并调用共享脱敏 helper
// 清除残余凭据后再返回错误：Last.fm、Fanart.tv 等来源的请求 URL 含有 api_key
// 等敏感查询参数，网络层或透传错误直接记日志或落库会泄漏。
func RedactSourceError(err error) error {
	if err == nil {
		return nil
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		err = urlErr.Err
	}
	raw := err.Error()
	sanitized := storage.SanitizeError(raw)
	if sanitized == raw {
		return err
	}
	return sanitizedSourceError{msg: sanitized, err: err}
}

func MBIntervalFromEnv(logger *slog.Logger) time.Duration { return mbIntervalFromEnv(logger) }

// SetSourceGate must be called before starting any workers.
func (m *Manager) SetSourceGate(g *sourcegate.Gate) {
	if !g.Owns("musicbrainz") || !g.Owns("bangumi") {
		m.logger.Error("source gate must register musicbrainz and bangumi")
		return
	}
	m.gate = g
}
