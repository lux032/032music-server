package storage

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DefaultDiagnosticErrorMaxRunes is the default rune-safe truncation limit for
// persisted and rendered failure diagnostic error messages.
const DefaultDiagnosticErrorMaxRunes = 500

const (
	DiagnosticReasonTimeout      = "timeout"
	DiagnosticReasonRateLimit    = "rate_limit"
	DiagnosticReasonAuth401      = "auth_401"
	DiagnosticReasonHTTP403      = "http_403"
	DiagnosticReasonStorageError = "storage_error"
	DiagnosticReasonFileRead     = "file_read"
	DiagnosticReasonParseError   = "parse_error"
	DiagnosticReasonNotFound     = "not_found"
	DiagnosticReasonUnknown      = "unknown"
)

// DiagnosticReason describes the user-facing category and concise Chinese
// summary derived from a sanitized diagnostic error message.
type DiagnosticReason struct {
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	Summary     string `json:"summary"`
	RepairURL   string `json:"repairUrl,omitempty"`
	RepairLabel string `json:"repairLabel,omitempty"`
}

// DiagnosticReasonCount aggregates failure diagnostics by reason kind.
type DiagnosticReasonCount struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

const redactedPlaceholder = "[REDACTED]"

var (
	diagURLSchemeRe  = regexp.MustCompile(`(?i)https?://`)
	diagJSONSecretRe = regexp.MustCompile(`(?i)("(?:api_key|apikey|api-key|x-api-key|x_api_key|x-auth-token|x_auth_token|access_token|access-token|refresh_token|id_token|client_secret|api_secret|session_key|secret|token|signature|api_sig|password|passwd|auth|authorization)"\s*:\s*")((?:\\.|[^"\\\r\n])*)("|\z)`)
	diagAuthHeaderRe = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization\s*[:=]\s*)(?:(bearer|basic|token|digest|apikey|api-key)\s+)?(\[REDACTED\]|[^\s"',;}\])<>]+)`)
	diagAPIHeaderRe  = regexp.MustCompile(`(?i)\b((?:x-api-key|x-auth-token|api-key)\s*:\s*)(\[REDACTED\]|[^\s"',;}\])<>]+)`)
	diagBearerRe     = regexp.MustCompile(`(?i)\b(bearer)\s+(\[REDACTED\]|[^\s"',;}\])<>]+)`)
	diagBasicRe      = regexp.MustCompile(`(?i)\b(basic)\s+(\[REDACTED\]|[^\s"',;}\])<>]+)`)
	diagQueryParamRe = regexp.MustCompile(`([A-Za-z0-9_%-]+)=`)

	diagHTTPStatus401Re = regexp.MustCompile(`(?i)(?:http|status|code|returned|error|response)[^0-9]{0,12}401\b|\b401\s+unauthorized\b`)
	diagHTTPStatus403Re = regexp.MustCompile(`(?i)(?:http|status|code|returned|error|response)[^0-9]{0,12}403\b|\b403\s+forbidden\b`)
	diagHTTPStatus404Re = regexp.MustCompile(`(?i)(?:http|status|code|returned|error|response)[^0-9]{0,12}404\b|\b404\s+not\s+found\b|\b410\s+gone\b`)
	diagHTTPStatus429Re = regexp.MustCompile(`(?i)(?:http|status|code|returned|error|response)[^0-9]{0,12}429\b|\b429\s+too\s+many\b`)
	diagHTTPStatus504Re = regexp.MustCompile(`(?i)(?:http|status|code|returned|error|response)[^0-9]{0,12}504\b|\b504\s+gateway\b`)
	diagHTTPStatus5xxRe = regexp.MustCompile(`(?i)(?:http|status|code|returned|error|response)[^0-9]{0,12}(50[0-3])\b`)
	diagDurationRe      = regexp.MustCompile(`(?i)(?:after\s+|timeout\s*[:(]?\s*|\()(\d+(?:\.\d+)?)\s*(ms|s|m)\b`)
	diagWhitespaceRunRe = regexp.MustCompile(`[\t\r\n]+`)
	diagAISourceRe      = regexp.MustCompile(`(?i)(?:^|[\s:/_(-])(openai|anthropic|gemini|llm|ai_review|ai_web|ai_translated)(?:$|[\s:/_)-])|\bai\s+(?:service|provider|model|review|api|client|request|search|web|translate|tagging)\b|chat/completions|ai\s*(?:服务|模型|预审|翻译|联网)`)
)

var diagBearerNonSecretWords = map[string]bool{
	"token":          true,
	"header":         true,
	"auth":           true,
	"authentication": true,
	"credential":     true,
	"credentials":    true,
	"scheme":         true,
}

var diagReasonPriority = map[string]int{
	DiagnosticReasonTimeout:      1,
	DiagnosticReasonRateLimit:    2,
	DiagnosticReasonAuth401:      3,
	DiagnosticReasonHTTP403:      4,
	DiagnosticReasonStorageError: 5,
	DiagnosticReasonFileRead:     6,
	DiagnosticReasonParseError:   7,
	DiagnosticReasonNotFound:     8,
	DiagnosticReasonUnknown:      9,
}

var diagSensitiveQueryKeys = map[string]bool{
	"api_key":       true,
	"apikey":        true,
	"x_api_key":     true,
	"token":         true,
	"access_token":  true,
	"refresh_token": true,
	"id_token":      true,
	"auth_token":    true,
	"session_token": true,
	"x_auth_token":  true,
	"key":           true,
	"secret":        true,
	"api_secret":    true,
	"client_secret": true,
	"signature":     true,
	"api_sig":       true,
	"sig":           true,
	"auth":          true,
	"authorization": true,
	"password":      true,
	"passwd":        true,
	"session_key":   true,
}

func isSensitiveQueryKey(rawKey string) bool {
	decoded := rawKey
	if unescaped, err := url.QueryUnescape(rawKey); err == nil {
		decoded = unescaped
	}
	normalized := strings.ToLower(strings.TrimSpace(decoded))
	normalized = strings.ReplaceAll(normalized, "-", "_")
	return diagSensitiveQueryKeys[normalized]
}

// SanitizeError strips sensitive credentials from raw diagnostic errors while
// preserving readable context, Chinese text, and file paths. It is idempotent
// so it can be applied safely at both write and DTO read boundaries.
func SanitizeError(raw string) string {
	if raw == "" {
		return ""
	}
	s := diagJSONSecretRe.ReplaceAllStringFunc(raw, func(match string) string {
		parts := diagJSONSecretRe.FindStringSubmatch(match)
		if len(parts) != 4 {
			return match
		}
		prefix, val, suffix := parts[1], parts[2], parts[3]
		trimmed := strings.TrimSpace(val)
		if trimmed == "" || trimmed == redactedPlaceholder {
			return match
		}
		if strings.Contains(strings.ToLower(prefix), `"authorization"`) {
			if scheme, rest, ok := splitAuthScheme(trimmed); ok {
				if rest == redactedPlaceholder {
					return match
				}
				return prefix + scheme + " " + redactedPlaceholder + suffix
			}
		}
		return prefix + redactedPlaceholder + suffix
	})

	s = redactURLs(s)

	s = diagAuthHeaderRe.ReplaceAllStringFunc(s, func(match string) string {
		parts := diagAuthHeaderRe.FindStringSubmatch(match)
		if len(parts) != 4 {
			return match
		}
		prefix, scheme, val := parts[1], parts[2], parts[3]
		if val == redactedPlaceholder {
			return match
		}
		if scheme != "" {
			return prefix + scheme + " " + redactedPlaceholder
		}
		return prefix + redactedPlaceholder
	})

	s = diagAPIHeaderRe.ReplaceAllStringFunc(s, func(match string) string {
		parts := diagAPIHeaderRe.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		if parts[2] == redactedPlaceholder {
			return match
		}
		return parts[1] + redactedPlaceholder
	})

	s = diagBearerRe.ReplaceAllStringFunc(s, func(match string) string {
		parts := diagBearerRe.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		tok := parts[2]
		if tok == redactedPlaceholder || diagBearerNonSecretWords[strings.ToLower(tok)] {
			return match
		}
		return parts[1] + " " + redactedPlaceholder
	})

	s = diagBasicRe.ReplaceAllStringFunc(s, func(match string) string {
		parts := diagBasicRe.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		tok := parts[2]
		if tok == redactedPlaceholder || !looksLikeBasicCredential(tok) {
			return match
		}
		return parts[1] + " " + redactedPlaceholder
	})

	s = redactQueryParams(s)
	return s
}

func redactURLs(s string) string {
	locs := diagURLSchemeRe.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	cursor := 0
	for _, loc := range locs {
		start := loc[0]
		if start < cursor {
			continue
		}
		end := scanURLSpanEnd(s, start)
		if end <= start {
			continue
		}
		redacted := redactSingleURL(s[start:end], 0)
		out.WriteString(s[cursor:start])
		out.WriteString(redacted)
		cursor = end
	}
	if cursor == 0 {
		return s
	}
	out.WriteString(s[cursor:])
	return out.String()
}

func scanURLSpanEnd(s string, start int) int {
	i := start
	parenDepth := 0
	for i < len(s) {
		if strings.HasPrefix(s[i:], redactedPlaceholder) {
			i += len(redactedPlaceholder)
			continue
		}
		b := s[i]
		if b >= utf8.RuneSelf {
			break
		}
		switch b {
		case ' ', '\t', '\n', '\r', '"', '\'', '`', '<', '>':
			goto done
		case '(':
			parenDepth++
		case ')':
			if parenDepth == 0 {
				goto done
			}
			parenDepth--
		case ']', '}':
			goto done
		case '\\':
			if isJSONURLEscapeAt(s, i) {
				i += 6
				continue
			}
			goto done
		}
		i++
	}
done:
	// Trim trailing sentence/list punctuation (e.g. "GET https://...?api_key=a,b, timeout").
	for i > start {
		prev := s[i-1]
		if prev == ',' || prev == '.' || prev == ':' || prev == ';' {
			if i == len(s) || s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] >= utf8.RuneSelf {
				i--
				continue
			}
		}
		break
	}
	return i
}

func isJSONURLEscapeAt(s string, i int) bool {
	if i+6 > len(s) || s[i] != '\\' || (s[i+1] != 'u' && s[i+1] != 'U') {
		return false
	}
	switch strings.ToLower(s[i : i+6]) {
	case `\u0026`, `\u003f`, `\u003d`:
		return true
	default:
		return false
	}
}

func redactSingleURL(rawURL string, depth int) string {
	schemeEnd := strings.Index(rawURL, "://")
	if schemeEnd < 0 {
		return rawURL
	}
	prefix := rawURL[:schemeEnd+3]
	rest := rawURL[schemeEnd+3:]

	// Redact URL userinfo (user:pass@host) without crossing '/', '?', '#'.
	authEnd := len(rest)
	for i := 0; i < len(rest); i++ {
		if rest[i] == '/' || rest[i] == '?' || rest[i] == '#' || hasJSONEscapePrefix(rest[i:], `\u003f`) {
			authEnd = i
			break
		}
	}
	if at := strings.LastIndexByte(rest[:authEnd], '@'); at >= 0 {
		if rest[:at] != redactedPlaceholder {
			rest = redactedPlaceholder + rest[at:]
		}
	}

	// Split optional fragment (#...) first, then query (? or \u003f).
	fragIdx := strings.IndexByte(rest, '#')
	beforeFrag := rest
	frag := ""
	if fragIdx >= 0 {
		beforeFrag = rest[:fragIdx]
		frag = "#" + redactURLQueryString(rest[fragIdx+1:], depth)
	}

	qIdx, qLen := findQueryStart(beforeFrag)
	if qIdx < 0 {
		return prefix + beforeFrag + frag
	}
	pathPart := beforeFrag[:qIdx]
	qSep := beforeFrag[qIdx : qIdx+qLen]
	queryPart := redactURLQueryString(beforeFrag[qIdx+qLen:], depth)
	return prefix + pathPart + qSep + queryPart + frag
}

func findQueryStart(s string) (idx, sepLen int) {
	for i := 0; i < len(s); i++ {
		if s[i] == '?' {
			return i, 1
		}
		if hasJSONEscapePrefix(s[i:], `\u003f`) {
			return i, 6
		}
	}
	return -1, 0
}

func hasJSONEscapePrefix(s, targetLower string) bool {
	if len(s) < len(targetLower) {
		return false
	}
	return strings.ToLower(s[:len(targetLower)]) == targetLower
}

func redactURLQueryString(rawQuery string, depth int) string {
	if rawQuery == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(rawQuery))
	i := 0
	for i < len(rawQuery) {
		// Copy query delimiters (&amp;, \u0026, &). Commas are NOT delimiters in URL queries.
		if delimLen := queryDelimiterLenAt(rawQuery, i); delimLen > 0 {
			out.WriteString(rawQuery[i : i+delimLen])
			i += delimLen
			continue
		}
		pairStart := i
		for i < len(rawQuery) && queryDelimiterLenAt(rawQuery, i) == 0 {
			i++
		}
		out.WriteString(redactURLQueryPair(rawQuery[pairStart:i], depth))
	}
	return out.String()
}

func queryDelimiterLenAt(s string, i int) int {
	if s[i] == '&' {
		if i+5 <= len(s) && strings.EqualFold(s[i:i+5], "&amp;") {
			return 5
		}
		return 1
	}
	if hasJSONEscapePrefix(s[i:], `\u0026`) {
		return 6
	}
	return 0
}

func redactURLQueryPair(pair string, depth int) string {
	eqIdx, eqLen := -1, 0
	for i := 0; i < len(pair); i++ {
		if pair[i] == '=' {
			eqIdx, eqLen = i, 1
			break
		}
		if hasJSONEscapePrefix(pair[i:], `\u003d`) {
			eqIdx, eqLen = i, 6
			break
		}
	}
	if eqIdx < 0 {
		return pair
	}
	rawKey := pair[:eqIdx]
	eqSep := pair[eqIdx : eqIdx+eqLen]
	rawVal := pair[eqIdx+eqLen:]
	if isSensitiveQueryKey(rawKey) {
		if rawVal == "" || rawVal == redactedPlaceholder {
			return pair
		}
		return rawKey + eqSep + redactedPlaceholder
	}
	if depth < 2 {
		lowerVal := strings.ToLower(rawVal)
		if strings.HasPrefix(lowerVal, "http://") || strings.HasPrefix(lowerVal, "https://") {
			return rawKey + eqSep + redactSingleURL(rawVal, depth+1)
		}
		if strings.Contains(lowerVal, "%3a%2f%2f") {
			if unescaped, err := url.QueryUnescape(rawVal); err == nil {
				lowerUnescaped := strings.ToLower(unescaped)
				if strings.HasPrefix(lowerUnescaped, "http://") || strings.HasPrefix(lowerUnescaped, "https://") {
					if redacted := redactSingleURL(unescaped, depth+1); redacted != unescaped {
						return rawKey + eqSep + url.QueryEscape(redacted)
					}
				}
			}
		}
	}
	return pair
}

func splitAuthScheme(v string) (scheme, rest string, ok bool) {
	idx := strings.IndexAny(v, " \t")
	if idx <= 0 {
		return "", "", false
	}
	scheme = v[:idx]
	switch strings.ToLower(scheme) {
	case "bearer", "basic", "token", "digest", "apikey", "api-key":
		return scheme, strings.TrimSpace(v[idx+1:]), true
	default:
		return "", "", false
	}
}

func looksLikeBasicCredential(tok string) bool {
	if len(tok) < 4 {
		return false
	}
	var hasUpper, hasLower, hasDigit, hasSymbol bool
	for _, r := range tok {
		switch {
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r >= '0' && r <= '9':
			hasDigit = true
		case r == '=' || r == '+' || r == '/' || r == ':' || r == '_' || r == '-':
			hasSymbol = true
		}
	}
	if hasDigit || hasSymbol || (hasUpper && hasLower) {
		return true
	}
	return hasUpper && !hasLower && len(tok) >= 6
}

func redactQueryParams(s string) string {
	matches := diagQueryParamRe.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	cursor := 0
	for _, loc := range matches {
		start, end := loc[0], loc[1]
		keyStart, keyEnd := loc[2], loc[3]
		if start < cursor {
			continue
		}
		if !validQueryParamPrefix(s, start) {
			continue
		}
		if !isSensitiveQueryKey(s[keyStart:keyEnd]) {
			continue
		}
		valStart := end
		if strings.HasPrefix(s[valStart:], redactedPlaceholder) {
			continue
		}
		valEnd := scanQueryParamValueEnd(s, valStart)
		if valEnd == valStart {
			continue
		}
		out.WriteString(s[cursor:valStart])
		out.WriteString(redactedPlaceholder)
		cursor = valEnd
	}
	if cursor == 0 {
		return s
	}
	out.WriteString(s[cursor:])
	return out.String()
}

func validQueryParamPrefix(s string, start int) bool {
	if start == 0 {
		return true
	}
	if start >= 6 {
		esc := strings.ToLower(s[start-6 : start])
		if esc == `\u0026` || esc == `\u003f` {
			return true
		}
	}
	r, _ := utf8.DecodeLastRuneInString(s[:start])
	switch r {
	case '?', '&', ';', ' ', '\t', '\n', '\r', '(', '[', '{', '"', '\'', '`', ',':
		return true
	}
	// Allow non-ASCII punctuation separators (e.g. Chinese colon/comma) while
	// rejecting path separators ('/', '\', '.') and identifier characters.
	if r >= utf8.RuneSelf && (unicode.IsPunct(r) || unicode.IsSpace(r)) {
		return true
	}
	return false
}

func scanQueryParamValueEnd(s string, start int) int {
	i := start
	for i < len(s) {
		b := s[i]
		if b < utf8.RuneSelf {
			switch b {
			case ' ', '\t', '\n', '\r', '&', '#', '"', '\'', '`', '<', '>', ')', ']', '}', ';', '\\':
				goto done
			}
			i++
			continue
		}
		// Stop at non-ASCII characters (e.g. Chinese prose or punctuation after an
		// unquoted URL) so surrounding Chinese diagnostic text is never swallowed.
		break
	}
done:
	// Preserve trailing sentence/list punctuation (e.g. "api_key=abc,def123, retry").
	for i > start && (s[i-1] == ':' || s[i-1] == '.' || s[i-1] == ',') {
		if i == len(s) || s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] >= utf8.RuneSelf {
			i--
			continue
		}
		break
	}
	return i
}

// SanitizeAndTruncateError sanitizes credentials, repairs any broken UTF-8,
// normalizes control characters/newlines, and truncates safely by rune count
// with an ellipsis ("…") so multi-byte UTF-8 characters are never split.
func SanitizeAndTruncateError(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = DefaultDiagnosticErrorMaxRunes
	}
	cleaned := strings.ToValidUTF8(SanitizeError(raw), "")
	cleaned = normalizeDiagnosticText(cleaned)
	if cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) <= maxRunes {
		return cleaned
	}
	if maxRunes == 1 {
		return "…"
	}
	trimmed := strings.TrimRightFunc(string(runes[:maxRunes-1]), unicode.IsSpace)
	if trimmed == "" {
		return "…"
	}
	return trimmed + "…"
}

func normalizeDiagnosticText(s string) string {
	if s == "" {
		return ""
	}
	s = diagWhitespaceRunRe.ReplaceAllString(s, " ")
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if r == ' ' {
			if prevSpace {
				continue
			}
			prevSpace = true
		} else {
			prevSpace = false
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// ClassifyDiagnosticError categorizes a raw error message into a stable reason
// kind, concise Chinese label and summary, and optional repair link. Credentials
// are always stripped before classification and summary generation.
func ClassifyDiagnosticError(raw string) DiagnosticReason {
	sanitized := normalizeDiagnosticText(strings.ToValidUTF8(SanitizeError(raw), ""))
	lower := strings.ToLower(sanitized)
	source := detectDiagnosticSource(lower)

	// 1. Rate limiting (HTTP 429, cooldowns, Last.fm error 29).
	if isRateLimitDiagnostic(lower) {
		summary := "外部来源触发限流（HTTP 429），请稍后重试"
		if strings.Contains(lower, "cooldown") || strings.Contains(sanitized, "冷却") {
			summary = "检索密钥或来源处于冷却期，请稍后重试"
		} else if source != "" {
			summary = fmt.Sprintf("%s 触发限流（HTTP 429），请稍后重试", source)
		}
		return DiagnosticReason{
			Kind:    DiagnosticReasonRateLimit,
			Label:   "限流 429",
			Summary: summary,
		}
	}

	// 2. Authentication / API-key configuration errors (401 or AI/API-key 403).
	if isAuthDiagnostic(lower, sanitized) {
		repairURL, repairLabel := diagnosticAuthRepairTarget(lower)
		summary := "外部来源鉴权失败（HTTP 401），请检查凭据配置"
		switch {
		case source != "" && (strings.Contains(lower, "not configured") || strings.Contains(sanitized, "未配置")):
			summary = fmt.Sprintf("%s 未配置有效 API Key", source)
		case source != "":
			summary = fmt.Sprintf("%s 鉴权失败，请检查 API Key 与配置", source)
		case repairURL == "/admin/settings/ai":
			summary = "AI 服务鉴权失败（HTTP 401），请检查 API Key 与配置"
		}
		return DiagnosticReason{
			Kind:        DiagnosticReasonAuth401,
			Label:       "鉴权失败",
			Summary:     summary,
			RepairURL:   repairURL,
			RepairLabel: repairLabel,
		}
	}

	// 3. Timeouts (network, web search, gateway 504, SMB/file I/O timeout).
	if isTimeoutDiagnostic(lower, sanitized) {
		dur := extractTimeoutDuration(sanitized)
		var summary string
		switch {
		case isFileIOContext(lower):
			summary = "文件读取超时" + dur
		case strings.Contains(lower, "websearch") || strings.Contains(lower, "tavily") || strings.Contains(lower, "web fallback") || strings.Contains(sanitized, "联网"):
			summary = "AI 联网检索超时" + dur
		case source != "":
			summary = fmt.Sprintf("%s 请求超时%s", source, dur)
		default:
			summary = "外部请求超时" + dur
		}
		return DiagnosticReason{
			Kind:    DiagnosticReasonTimeout,
			Label:   "请求超时",
			Summary: summary,
		}
	}

	// 4. Upstream HTTP 403 rejection (non-config access denied / anti-bot).
	if isHTTP403Diagnostic(lower, sanitized) {
		summary := "外部来源拒绝访问（HTTP 403）"
		if source != "" {
			summary = fmt.Sprintf("%s 拒绝访问（HTTP 403）", source)
		}
		return DiagnosticReason{
			Kind:    DiagnosticReasonHTTP403,
			Label:   "来源拒绝 403",
			Summary: summary,
		}
	}

	// 5. Storage / database / cache-write failures.
	if isStorageDiagnostic(lower, sanitized) {
		summary := "存储或数据库写入异常"
		switch {
		case strings.Contains(lower, "readonly") || strings.Contains(lower, "read-only") || strings.Contains(sanitized, "只读"):
			summary = "数据库或存储目录处于只读状态，写入被拒绝"
		case strings.Contains(lower, "no space left") || strings.Contains(lower, "disk full") || strings.Contains(sanitized, "磁盘空间"):
			summary = "磁盘空间不足，无法写入数据或缓存"
		case strings.Contains(lower, "locked") || strings.Contains(lower, "busy"):
			summary = "数据库写入锁冲突（SQLite busy），请稍后重试"
		}
		return DiagnosticReason{
			Kind:    DiagnosticReasonStorageError,
			Label:   "存储异常",
			Summary: summary,
		}
	}

	// 6. Local / mounted file read, permission, tag, or audio probe failures.
	if isFileReadDiagnostic(lower, sanitized) {
		summary := "音频文件读取失败"
		switch {
		case strings.Contains(lower, "permission denied") || strings.Contains(sanitized, "权限"):
			summary = "无权读取目标文件，请检查目录访问权限"
		case strings.Contains(lower, "no such file"):
			summary = "目标文件不存在或路径已失效"
		case strings.Contains(lower, "input/output error") || strings.Contains(lower, "stale file handle"):
			summary = "读取文件发生 I/O 错误，请检查存储挂载状态"
		case strings.Contains(lower, "id3") || strings.Contains(lower, "vorbis") || strings.Contains(lower, "tag_read") || strings.Contains(sanitized, "标签"):
			summary = "音频内嵌标签损坏或编码异常，无法读取"
		case strings.Contains(lower, "flac") || strings.Contains(lower, "mp4") || strings.Contains(lower, "m4a") || strings.Contains(lower, "ffprobe") || strings.Contains(lower, "ffmpeg") || strings.Contains(lower, "audio_probe") || strings.Contains(sanitized, "音频探测"):
			summary = "音频文件封装或头部校验失败，无法探测"
		}
		return DiagnosticReason{
			Kind:    DiagnosticReasonFileRead,
			Label:   "文件读取失败",
			Summary: summary,
		}
	}

	// 7. Response / JSON / XML / URL parse failures.
	if isParseDiagnostic(lower, sanitized) {
		summary := "响应数据格式异常，解析失败"
		if source != "" {
			summary = fmt.Sprintf("%s 响应格式异常，解析失败", source)
		}
		return DiagnosticReason{
			Kind:    DiagnosticReasonParseError,
			Label:   "解析异常",
			Summary: summary,
		}
	}

	// 8. Remote resource not found (HTTP 404 / 410).
	if isNotFoundDiagnostic(lower, sanitized) {
		summary := "外部来源返回 404，目标资源不存在"
		if source != "" {
			summary = fmt.Sprintf("%s 返回 404，目标资源不存在", source)
		}
		return DiagnosticReason{
			Kind:    DiagnosticReasonNotFound,
			Label:   "未找到资源",
			Summary: summary,
		}
	}

	// 9. Fallback: unknown, still producing a concise sanitized Chinese summary.
	return DiagnosticReason{
		Kind:    DiagnosticReasonUnknown,
		Label:   "其他错误",
		Summary: buildFallbackSummary(sanitized, lower, source),
	}
}

// SummarizeDiagnosticReasons aggregates a slice of raw error strings into a
// count-descending, deterministically ordered summary suitable for the
// diagnostic rail header.
func SummarizeDiagnosticReasons(rawErrors []string) []DiagnosticReasonCount {
	if len(rawErrors) == 0 {
		return []DiagnosticReasonCount{}
	}
	counts := make(map[string]*DiagnosticReasonCount)
	for _, raw := range rawErrors {
		reason := ClassifyDiagnosticError(raw)
		entry, ok := counts[reason.Kind]
		if !ok {
			entry = &DiagnosticReasonCount{
				Kind:  reason.Kind,
				Label: reason.Label,
			}
			counts[reason.Kind] = entry
		}
		entry.Count++
	}
	out := make([]DiagnosticReasonCount, 0, len(counts))
	for _, entry := range counts {
		out = append(out, *entry)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		pi, pj := diagReasonPriority[out[i].Kind], diagReasonPriority[out[j].Kind]
		if pi != pj {
			return pi < pj
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

func detectDiagnosticSource(lower string) string {
	switch {
	case strings.Contains(lower, "bangumi") || strings.Contains(lower, "bgm.tv"):
		return "Bangumi"
	case strings.Contains(lower, "musicbrainz"):
		return "MusicBrainz"
	case strings.Contains(lower, "last.fm") || strings.Contains(lower, "lastfm") || strings.Contains(lower, "audioscrobbler"):
		return "Last.fm"
	case strings.Contains(lower, "fanart"):
		return "Fanart.tv"
	case strings.Contains(lower, "wikipedia"):
		return "Wikipedia"
	case strings.Contains(lower, "wikidata"):
		return "Wikidata"
	case strings.Contains(lower, "deezer"):
		return "Deezer"
	case strings.Contains(lower, "spotify"):
		return "Spotify"
	case strings.Contains(lower, "tavily"):
		return "Tavily 联网"
	case strings.Contains(lower, "deepseek"):
		return "DeepSeek"
	case diagAISourceRe.MatchString(lower):
		return "AI 服务"
	default:
		return ""
	}
}

func isRateLimitDiagnostic(lower string) bool {
	return diagHTTPStatus429Re.MatchString(lower) ||
		strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "rate-limit") ||
		strings.Contains(lower, "ratelimit") ||
		strings.Contains(lower, "cooldown") ||
		strings.Contains(lower, "retry-after") ||
		strings.Contains(lower, "last.fm error 29") ||
		strings.Contains(lower, "限流") ||
		strings.Contains(lower, "冷却期")
}

func isAuthDiagnostic(lower, raw string) bool {
	if diagHTTPStatus401Re.MatchString(lower) ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "invalid_api_key") ||
		strings.Contains(lower, "invalid api key") ||
		strings.Contains(lower, "api key is not configured") ||
		strings.Contains(lower, "missing api key") ||
		strings.Contains(lower, "authentication failed") ||
		strings.Contains(lower, "auth failed") ||
		strings.Contains(lower, "invalid token") ||
		strings.Contains(lower, "token expired") ||
		strings.Contains(lower, "last.fm error 10") ||
		strings.Contains(lower, "last.fm error 26") ||
		strings.Contains(raw, "鉴权失败") ||
		strings.Contains(raw, "认证失败") ||
		strings.Contains(raw, "密钥无效") {
		return true
	}
	if strings.Contains(lower, "api key") && (strings.Contains(lower, "invalid") || strings.Contains(lower, "expired") || strings.Contains(lower, "missing") || strings.Contains(lower, "rejected") || strings.Contains(lower, "not configured")) {
		return true
	}
	if diagHTTPStatus403Re.MatchString(lower) && isAIOrCredentialAuthContext(lower) {
		return true
	}
	return false
}

func isAIOrCredentialAuthContext(lower string) bool {
	if diagAISourceRe.MatchString(lower) {
		return true
	}
	for _, kw := range []string{"deepseek", "tavily", "api_key", "api key", "apikey", "bearer", "invalid key", "quota", "billing"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func diagnosticAuthRepairTarget(lower string) (string, string) {
	switch {
	case strings.Contains(lower, "last.fm") || strings.Contains(lower, "lastfm") || strings.Contains(lower, "audioscrobbler") || strings.Contains(lower, "bangumi") || strings.Contains(lower, "musicbrainz"):
		return "/admin/settings/metadata", "检查元数据配置"
	case strings.Contains(lower, "fanart"):
		return "/admin/settings/artist-images", "检查图源配置"
	default:
		return "/admin/settings/ai", "检查 AI 配置"
	}
}

func isTimeoutDiagnostic(lower, raw string) bool {
	return strings.Contains(lower, "context deadline exceeded") ||
		strings.Contains(lower, "deadline exceeded") ||
		strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "client.timeout") ||
		strings.Contains(lower, "timed out") ||
		strings.Contains(lower, "timeout") ||
		diagHTTPStatus504Re.MatchString(lower) ||
		strings.Contains(raw, "超时")
}

func extractTimeoutDuration(s string) string {
	m := diagDurationRe.FindStringSubmatch(s)
	if len(m) != 3 {
		return ""
	}
	val := strings.TrimSuffix(m[1], ".0")
	return "（" + val + strings.ToLower(m[2]) + "）"
}

func isFileIOContext(lower string) bool {
	return strings.Contains(lower, "smb") ||
		strings.Contains(lower, "nfs") ||
		strings.Contains(lower, "read /") ||
		strings.Contains(lower, "open /") ||
		strings.Contains(lower, "stat /")
}

func isHTTP403Diagnostic(lower, raw string) bool {
	if strings.Contains(lower, "permission denied") && isFileIOContext(lower) {
		return false
	}
	return diagHTTPStatus403Re.MatchString(lower) ||
		strings.Contains(lower, "forbidden") ||
		strings.Contains(lower, "cloudflare") ||
		strings.Contains(lower, "anti-bot") ||
		strings.Contains(raw, "来源拒绝") ||
		strings.Contains(raw, "拒绝访问")
}

func isStorageDiagnostic(lower, raw string) bool {
	return strings.Contains(lower, "sqlite") ||
		strings.Contains(lower, "database is locked") ||
		strings.Contains(lower, "database table is locked") ||
		strings.Contains(lower, "readonly database") ||
		strings.Contains(lower, "read-only file system") ||
		strings.Contains(lower, "disk full") ||
		strings.Contains(lower, "no space left on device") ||
		strings.Contains(lower, "constraint failed") ||
		strings.Contains(lower, "storage_or_runtime_error") ||
		strings.Contains(lower, "cache write") ||
		strings.Contains(lower, "write cache") ||
		strings.Contains(raw, "数据库") ||
		strings.Contains(raw, "只读") ||
		strings.Contains(raw, "存储异常") ||
		strings.Contains(raw, "写入失败") ||
		strings.Contains(raw, "磁盘空间")
}

func isFileReadDiagnostic(lower, raw string) bool {
	return strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "no such file or directory") ||
		strings.Contains(lower, "input/output error") ||
		strings.Contains(lower, "stale file handle") ||
		strings.Contains(lower, "is a directory") ||
		strings.Contains(lower, "bad file descriptor") ||
		strings.Contains(lower, "open /") ||
		strings.Contains(lower, "stat /") ||
		strings.Contains(lower, "read /") ||
		strings.Contains(lower, "audio_probe") ||
		strings.Contains(lower, "tag_read") ||
		strings.Contains(lower, "id3v") ||
		strings.Contains(lower, "flac:") ||
		strings.Contains(lower, "vorbis") ||
		strings.Contains(lower, "ffprobe") ||
		strings.Contains(lower, "ffmpeg") ||
		strings.Contains(raw, "文件读取") ||
		strings.Contains(raw, "权限不足") ||
		strings.Contains(raw, "音频探测") ||
		strings.Contains(raw, "标签读取")
}

func isParseDiagnostic(lower, raw string) bool {
	return strings.Contains(lower, "invalid character") ||
		strings.Contains(lower, "unexpected end of json") ||
		strings.Contains(lower, "json:") ||
		strings.Contains(lower, "unmarshal") ||
		strings.Contains(lower, "xml syntax") ||
		strings.Contains(lower, "malformed") ||
		strings.Contains(lower, "invalid url") ||
		strings.Contains(lower, "decode ") ||
		strings.Contains(lower, "parse error") ||
		strings.Contains(raw, "解析失败") ||
		strings.Contains(raw, "解析异常") ||
		strings.Contains(raw, "格式错误")
}

func isNotFoundDiagnostic(lower, raw string) bool {
	if strings.Contains(lower, "no such file") {
		return false
	}
	return diagHTTPStatus404Re.MatchString(lower) ||
		strings.Contains(lower, "not found") ||
		strings.Contains(raw, "未找到") ||
		strings.Contains(raw, "已被移除")
}

func buildFallbackSummary(sanitized, lower, source string) string {
	if sanitized == "" {
		return "未知错误"
	}
	if m := diagHTTPStatus5xxRe.FindStringSubmatch(lower); len(m) == 2 {
		if source != "" {
			return fmt.Sprintf("%s 服务暂时不可用（HTTP %s）", source, m[1])
		}
		return fmt.Sprintf("外部服务暂时不可用（HTTP %s）", m[1])
	}
	if strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "no such host") ||
		strings.Contains(lower, "dial tcp") ||
		strings.Contains(lower, "tls:") ||
		strings.Contains(lower, "unexpected eof") {
		if source != "" {
			return fmt.Sprintf("无法连接到 %s，请检查网络或代理设置", source)
		}
		return "网络连接异常，无法连接外部来源"
	}
	if containsHan(sanitized) && !strings.Contains(lower, "http://") && !strings.Contains(lower, "https://") {
		return SanitizeAndTruncateError(sanitized, 120)
	}
	return "执行失败：" + SanitizeAndTruncateError(sanitized, 100)
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
