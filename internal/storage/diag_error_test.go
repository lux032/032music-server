package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDiagErrorSanitizeCredentials(t *testing.T) {
	cases := []struct {
		name         string
		raw          string
		wantContains []string
		wantAbsent   []string
		wantExact    string
	}{
		{
			name:         "lastfm url.Error",
			raw:          `Get "https://ws.audioscrobbler.com/2.0/?api_key=LF_SECRET_123&artist=%E6%BE%A4%E9%87%8E&format=json&method=artist.getinfo": context deadline exceeded`,
			wantContains: []string{"api_key=[REDACTED]", "method=artist.getinfo", "context deadline exceeded"},
			wantAbsent:   []string{"LF_SECRET_123"},
		},
		{
			name:         "fanart url.Error",
			raw:          `Get "https://webservice.fanart.tv/v3/music/11111111-2222-3333-4444-555555555555?api_key=FANART_SECRET_999": dial tcp: i/o timeout`,
			wantContains: []string{"api_key=[REDACTED]", "dial tcp: i/o timeout"},
			wantAbsent:   []string{"FANART_SECRET_999"},
		},
		{
			name:         "html amp and mixed case query params",
			raw:          `<a href="https://example.com/v1?foo=1&amp;API_KEY=HTML_SECRET&amp;Access_Token=TOK_777&amp;bar=2">err</a>`,
			wantContains: []string{"API_KEY=[REDACTED]", "Access_Token=[REDACTED]", "bar=2"},
			wantAbsent:   []string{"HTML_SECRET", "TOK_777"},
		},
		{
			name:         "json escaped ampersand and json secret fields",
			raw:          `{"url":"https://ws.audioscrobbler.com/2.0/?method=artist.getinfo\u0026api_key=JSON_URL_SECRET\u0026format=json","api_key":"JSON_BODY_SECRET","Authorization":"Bearer sk-json-bearer-123","artist":"澤野弘之"}`,
			wantContains: []string{`\u0026api_key=[REDACTED]\u0026format=json`, `"api_key":"[REDACTED]"`, `"Authorization":"Bearer [REDACTED]"`, `"artist":"澤野弘之"`},
			wantAbsent:   []string{"JSON_URL_SECRET", "JSON_BODY_SECRET", "sk-json-bearer-123"},
		},
		{
			name:         "query-like param fragments covering all sensitive keys",
			raw:          `failed params: apikey=k1&token=t2&access_token=at3&key=k4&secret=s5&signature=sig6&auth=a7&api_key=ak8`,
			wantContains: []string{"apikey=[REDACTED]", "token=[REDACTED]", "access_token=[REDACTED]", "key=[REDACTED]", "secret=[REDACTED]", "signature=[REDACTED]", "auth=[REDACTED]", "api_key=[REDACTED]"},
			wantAbsent:   []string{"=k1", "=t2", "=at3", "=k4", "=s5", "=sig6", "=a7", "=ak8"},
		},
		{
			name:         "authorization bearer basic and x-api-key headers",
			raw:          `upstream rejected Authorization: Bearer sk-live-987654, Proxy-Authorization: Basic dXNlcjpwYXNz==, X-Api-Key: tvly-secret-42`,
			wantContains: []string{"Authorization: Bearer [REDACTED]", "Proxy-Authorization: Basic [REDACTED]", "X-Api-Key: [REDACTED]"},
			wantAbsent:   []string{"sk-live-987654", "dXNlcjpwYXNz==", "tvly-secret-42"},
		},
		{
			name:         "standalone bearer and basic tokens",
			raw:          `token error: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig and Basic dXNlcjpwYXNz`,
			wantContains: []string{"Bearer [REDACTED]", "Basic [REDACTED]"},
			wantAbsent:   []string{"eyJhbGciOiJIUzI1NiJ9", "dXNlcjpwYXNz"},
		},
		{
			name:         "url userinfo credentials",
			raw:          `proxy dial https://admin:s3cr3tp4ss@proxy.local:8080/search?token=tok_xyz failed`,
			wantContains: []string{"https://[REDACTED]@proxy.local:8080/search?token=[REDACTED]"},
			wantAbsent:   []string{"admin:s3cr3tp4ss", "s3cr3tp4ss", "tok_xyz"},
		},
		{
			name:         "chinese punctuation around unquoted url preserves chinese text",
			raw:          `调用 https://api.tavily.com/search?api_key=tvly-abc123，检索超时（60s）`,
			wantExact:    `调用 https://api.tavily.com/search?api_key=[REDACTED]，检索超时（60s）`,
			wantAbsent:   []string{"tvly-abc123"},
		},
		{
			name:      "preserves chinese text and file paths and non-secret identifiers",
			raw:       `open /music/澤野弘之/key=C_minor,live/01 - 光の旋律.flac: permission denied (grouping_key=alb-1 hostKey=lain.bgm.tv Basic authentication failed invalid Bearer token)`,
			wantExact: `open /music/澤野弘之/key=C_minor,live/01 - 光の旋律.flac: permission denied (grouping_key=alb-1 hostKey=lain.bgm.tv Basic authentication failed invalid Bearer token)`,
		},
		{
			name:         "url query value containing commas",
			raw:          `Get "https://ws.audioscrobbler.com/2.0/?api_key=abc,def123&artist=%E6%BE%A4%E9%87%8E&format=json": timeout`,
			wantExact:    `Get "https://ws.audioscrobbler.com/2.0/?api_key=[REDACTED]&artist=%E6%BE%A4%E9%87%8E&format=json": timeout`,
			wantAbsent:   []string{"abc", "def123"},
		},
		{
			name:         "unquoted url with comma secret followed by prose comma",
			raw:          `GET https://webservice.fanart.tv/v3/music/123?api_key=abc,def123&foo=bar, retry later`,
			wantExact:    `GET https://webservice.fanart.tv/v3/music/123?api_key=[REDACTED]&foo=bar, retry later`,
			wantAbsent:   []string{"abc", "def123"},
		},
		{
			name:         "unquoted url with comma secret at end followed by prose comma",
			raw:          `GET https://webservice.fanart.tv/v3/music/123?api_key=abc,def123, retry later`,
			wantExact:    `GET https://webservice.fanart.tv/v3/music/123?api_key=[REDACTED], retry later`,
			wantAbsent:   []string{"abc", "def123"},
		},
		{
			name:         "percent-encoded query parameter names and comma values",
			raw:          `https://example.com/v1?api%5Fkey=abc,def%2C123&%74oken=tok1,tok2&lang=ja`,
			wantExact:    `https://example.com/v1?api%5Fkey=[REDACTED]&%74oken=[REDACTED]&lang=ja`,
			wantAbsent:   []string{"abc", "def%2C123", "tok1", "tok2"},
		},
		{
			name:         "html amp and json unicode escape with comma secret values",
			raw:          `{"html":"https://example.com/?a=1&amp;api_key=abc,def123&amp;b=2","jsonUrl":"https://example.com/?a=1\u0026access_token=tok_a,tok_b\u0026b=2"}`,
			wantContains: []string{"&amp;api_key=[REDACTED]&amp;b=2", `\u0026access_token=[REDACTED]\u0026b=2`},
			wantAbsent:   []string{"abc", "def123", "tok_a", "tok_b"},
		},
		{
			name:         "url fragment and nested percent-encoded url with comma secret",
			raw:          `https://proxy.example.com/cb?next=https%3A%2F%2Fapi.example.com%2Fv1%3Fapi_key%3Dabc%2Cdef123%26ok%3D1#access_token=frag1,frag2&token_type=bearer`,
			wantContains: []string{"#access_token=[REDACTED]&token_type=bearer"},
			wantAbsent:   []string{"abc", "def123", "frag1", "frag2"},
		},
		{
			name:         "query-like fragment with comma inside value and trailing prose comma",
			raw:          `failed params: api_key=abc,def123&token=t1,t2, retrying soon`,
			wantExact:    `failed params: api_key=[REDACTED]&token=[REDACTED], retrying soon`,
			wantAbsent:   []string{"abc", "def123", "t1", "t2"},
		},
		{
			name:         "json secret with escaped quotes and backslashes",
			raw:          `{"api_key":"part1\"part2","secret":"slash1\\\"slash2","token":"ends_slash\\","Authorization":"Bearer sk-p1\"p2","artist":"澤野弘之"}`,
			wantExact:    `{"api_key":"[REDACTED]","secret":"[REDACTED]","token":"[REDACTED]","Authorization":"Bearer [REDACTED]","artist":"澤野弘之"}`,
			wantAbsent:   []string{"part1", "part2", "slash1", "slash2", "ends_slash", "sk-p1", "p2"},
		},
		{
			name:         "json error field embedding go url.Error with escaped quotes and comma secret",
			raw:          `{"error":"Get \"https://ws.audioscrobbler.com/2.0/?api_key=abc,def123&format=json\": timeout","api_key":"part1\"part2"}`,
			wantExact:    `{"error":"Get \"https://ws.audioscrobbler.com/2.0/?api_key=[REDACTED]&format=json\": timeout","api_key":"[REDACTED]"}`,
			wantAbsent:   []string{"abc", "def123", "part1", "part2"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeError(tc.raw)
			if tc.wantExact != "" && got != tc.wantExact {
				t.Fatalf("SanitizeError mismatch:\n got: %q\nwant: %q", got, tc.wantExact)
			}
			for _, sub := range tc.wantContains {
				if !strings.Contains(got, sub) {
					t.Errorf("expected %q to contain %q", got, sub)
				}
			}
			for _, bad := range tc.wantAbsent {
				if strings.Contains(got, bad) {
					t.Errorf("expected %q NOT to contain %q", got, bad)
				}
			}
			// Double-boundary idempotency: applying SanitizeError again (and via
			// SanitizeAndTruncateError) must remain identical with zero secret leakage.
			again := SanitizeError(got)
			if again != got {
				t.Fatalf("SanitizeError is not idempotent:\nfirst:  %q\nsecond: %q", got, again)
			}
			doubleTrunc := SanitizeAndTruncateError(got, DefaultDiagnosticErrorMaxRunes)
			for _, bad := range tc.wantAbsent {
				if strings.Contains(doubleTrunc, bad) {
					t.Errorf("double-boundary SanitizeAndTruncateError leaked %q: %q", bad, doubleTrunc)
				}
			}
		})
	}
}

func TestDiagErrorSanitizeAndTruncateUTF8Runes(t *testing.T) {
	// 200 CJK characters = 600 bytes, which old [:500] byte-slicing corrupted mid-rune.
	cjk200 := strings.Repeat("澤", 200)
	got200 := SanitizeAndTruncateError(cjk200, DefaultDiagnosticErrorMaxRunes)
	if got200 != cjk200 {
		t.Fatalf("200-rune CJK string should not be truncated at 500 runes, got len=%d runes", len([]rune(got200)))
	}
	if !utf8.ValidString(got200) {
		t.Fatalf("expected valid UTF-8")
	}

	// 520 CJK characters must truncate cleanly to 500 runes ending with "…".
	cjk520 := strings.Repeat("梶浦由記", 130) // 4 * 130 = 520 runes
	got520 := SanitizeAndTruncateError(cjk520, DefaultDiagnosticErrorMaxRunes)
	if !utf8.ValidString(got520) {
		t.Fatalf("truncated CJK string must be valid UTF-8: %q", got520)
	}
	if runeCount := len([]rune(got520)); runeCount != DefaultDiagnosticErrorMaxRunes {
		t.Fatalf("expected %d runes, got %d", DefaultDiagnosticErrorMaxRunes, runeCount)
	}
	if !strings.HasSuffix(got520, "…") {
		t.Fatalf("expected ellipsis suffix, got %q", got520[len(got520)-10:])
	}

	// Legacy corrupted UTF-8 bytes (e.g. old [:500] mid-character cut) are repaired cleanly.
	corrupted := string([]byte(strings.Repeat("音", 170))[:500]) // 500 % 3 == 2 -> broken trailing UTF-8 bytes
	if utf8.ValidString(corrupted) {
		t.Fatal("test fixture expected invalid UTF-8")
	}
	repaired := SanitizeAndTruncateError(corrupted, 500)
	if !utf8.ValidString(repaired) {
		t.Fatalf("expected repaired valid UTF-8, got %q", repaired)
	}

	// Control characters and newlines are normalized, credentials redacted before truncation.
	noisy := "  line1\r\n\tBearer sk-secret-999\x00\x1b  " + strings.Repeat("乐", 20)
	gotNoisy := SanitizeAndTruncateError(noisy, 30)
	if strings.Contains(gotNoisy, "sk-secret-999") {
		t.Fatalf("secret leaked in truncated error: %q", gotNoisy)
	}
	if strings.ContainsAny(gotNoisy, "\r\n\t\x00\x1b") {
		t.Fatalf("control chars remained: %q", gotNoisy)
	}
	if !utf8.ValidString(gotNoisy) || len([]rune(gotNoisy)) > 30 || !strings.HasSuffix(gotNoisy, "…") {
		t.Fatalf("unexpected truncated result: %q (runes=%d)", gotNoisy, len([]rune(gotNoisy)))
	}

	// maxRunes == 1 edge case and maxRunes <= 0 defaulting.
	if got := SanitizeAndTruncateError("你好世界", 1); got != "…" {
		t.Fatalf("maxRunes=1 got %q, want …", got)
	}
	if got := SanitizeAndTruncateError(cjk520, 0); len([]rune(got)) != DefaultDiagnosticErrorMaxRunes {
		t.Fatalf("maxRunes=0 should default to %d, got %d", DefaultDiagnosticErrorMaxRunes, len([]rune(got)))
	}
}

func TestDiagErrorClassifyAndSummarize(t *testing.T) {
	cases := []struct {
		name            string
		raw             string
		wantKind        string
		wantRepairURL   string
		wantRepairLabel string
		wantSummarySub  string
		wantAbsent      string
	}{
		{
			name:           "web search timeout with duration and secret",
			raw:            `bio.websearch: POST https://api.tavily.com/search?api_key=tvly-secret -> context deadline exceeded after 60.0s`,
			wantKind:       DiagnosticReasonTimeout,
			wantSummarySub: "60s",
			wantAbsent:     "tvly-secret",
		},
		{
			name:           "rate limit 429",
			raw:            `GET https://lain.bgm.tv/pic/cover/l/c4/389.jpg -> HTTP 429 Too Many Requests`,
			wantKind:       DiagnosticReasonRateLimit,
			wantSummarySub: "Bangumi",
		},
		{
			name:            "AI auth 401 repair link",
			raw:             `POST https://api.openai.com/v1/chat/completions -> HTTP 401 Unauthorized (Authorization: Bearer sk-12345)`,
			wantKind:        DiagnosticReasonAuth401,
			wantRepairURL:   "/admin/settings/ai",
			wantRepairLabel: "检查 AI 配置",
			wantSummarySub:  "鉴权失败",
			wantAbsent:      "sk-12345",
		},
		{
			name:            "Last.fm auth error 10 repair link",
			raw:             `Last.fm error 10: invalid api key`,
			wantKind:        DiagnosticReasonAuth401,
			wantRepairURL:   "/admin/settings/metadata",
			wantRepairLabel: "检查元数据配置",
			wantSummarySub:  "Last.fm",
		},
		{
			name:            "Fanart auth 401 repair link",
			raw:             `fanart lookup failed: remote service returned 401 Unauthorized`,
			wantKind:        DiagnosticReasonAuth401,
			wantRepairURL:   "/admin/settings/artist-images",
			wantRepairLabel: "检查图源配置",
			wantSummarySub:  "Fanart.tv",
		},
		{
			name:           "HTTP 403 rejection not misclassified on Japanese romaji title",
			raw:            `GET https://lain.bgm.tv/subject/Mirai no Kioku -> HTTP 403 Forbidden`,
			wantKind:       DiagnosticReasonHTTP403,
			wantSummarySub: "403",
		},
		{
			name:           "storage readonly database",
			raw:            `sqlite: attempt to write a readonly database`,
			wantKind:       DiagnosticReasonStorageError,
			wantSummarySub: "只读",
		},
		{
			name:           "file read permission denied",
			raw:            `open /music/澤野弘之/01.flac: permission denied`,
			wantKind:       DiagnosticReasonFileRead,
			wantSummarySub: "权限",
		},
		{
			name:           "id3 tag malformed is file_read",
			raw:            `id3v2: malformed UTF-16 BOM in TXXX frame`,
			wantKind:       DiagnosticReasonFileRead,
			wantSummarySub: "标签",
		},
		{
			name:           "json parse error",
			raw:            `invalid character '<' looking for beginning of value`,
			wantKind:       DiagnosticReasonParseError,
			wantSummarySub: "解析失败",
		},
		{
			name:           "http 404 not found",
			raw:            `GET https://lain.bgm.tv/pic/cover/l/9a/218.jpg -> HTTP 404 Not Found`,
			wantKind:       DiagnosticReasonNotFound,
			wantSummarySub: "404",
		},
		{
			name:           "unknown fallback 502",
			raw:            `remote service returned 502 Bad Gateway`,
			wantKind:       DiagnosticReasonUnknown,
			wantSummarySub: "502",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyDiagnosticError(tc.raw)
			if got.Kind != tc.wantKind {
				t.Fatalf("Kind=%q, want %q (full=%+v)", got.Kind, tc.wantKind, got)
			}
			if got.Label == "" || got.Summary == "" {
				t.Fatalf("Label and Summary must be non-empty: %+v", got)
			}
			if got.RepairURL != tc.wantRepairURL || got.RepairLabel != tc.wantRepairLabel {
				t.Fatalf("Repair=(%q, %q), want (%q, %q)", got.RepairURL, got.RepairLabel, tc.wantRepairURL, tc.wantRepairLabel)
			}
			if tc.wantSummarySub != "" && !strings.Contains(got.Summary, tc.wantSummarySub) {
				t.Errorf("Summary %q missing %q", got.Summary, tc.wantSummarySub)
			}
			if tc.wantAbsent != "" && strings.Contains(got.Summary, tc.wantAbsent) {
				t.Errorf("Summary leaked secret %q: %q", tc.wantAbsent, got.Summary)
			}
		})
	}

	// Empty input returns non-nil empty slice.
	empty := SummarizeDiagnosticReasons(nil)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty summary, got %#v", empty)
	}

	summary := SummarizeDiagnosticReasons([]string{
		"HTTP 403 Forbidden",
		"context deadline exceeded",
		"HTTP 429 Too Many Requests",
		"i/o timeout",
		"HTTP 429 Too Many Requests",
		"context deadline exceeded",
		"unknown failure",
	})
	if len(summary) != 4 {
		t.Fatalf("expected 4 summary buckets, got %+v", summary)
	}
	if summary[0].Kind != DiagnosticReasonTimeout || summary[0].Count != 3 {
		t.Fatalf("unexpected bucket[0]: %+v", summary[0])
	}
	if summary[1].Kind != DiagnosticReasonRateLimit || summary[1].Count != 2 {
		t.Fatalf("unexpected bucket[1]: %+v", summary[1])
	}
	// Tie between http_403 (priority 4) and unknown (priority 9) is deterministically ordered.
	if summary[2].Kind != DiagnosticReasonHTTP403 || summary[2].Count != 1 {
		t.Fatalf("unexpected bucket[2]: %+v", summary[2])
	}
	if summary[3].Kind != DiagnosticReasonUnknown || summary[3].Count != 1 {
		t.Fatalf("unexpected bucket[3]: %+v", summary[3])
	}
}

func TestBackfillCompleteItemSanitizesAndTruncatesUTF8(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "backfill-diag.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err = s.db.ExecContext(ctx, `INSERT INTO artists(id,display_name,sort_name,identity_key) VALUES(1,'澤野弘之','sawano','sawano')`); err != nil {
		t.Fatal(err)
	}

	// 1. Artist biography backfill item: multi-byte Chinese > 500 runes + Last.fm api_key.
	bioRunID, err := s.CreateArtistBiographyBackfillRunWithOptions(ctx, "missing", "all", []ArtistBiographyBackfillCandidate{{ID: 1, Name: "澤野弘之"}})
	if err != nil {
		t.Fatal(err)
	}
	bioItem, err := s.ClaimArtistBiographyBackfillItem(ctx, bioRunID)
	if err != nil {
		t.Fatal(err)
	}
	rawBioErr := `Get "https://ws.audioscrobbler.com/2.0/?api_key=BIO_SECRET_777&method=artist.getinfo": ` + strings.Repeat("简介获取超时异常", 80)
	if err = s.CompleteArtistBiographyBackfillItem(ctx, ArtistBiographyBackfillCheckpoint{
		RunID: bioRunID, ItemID: bioItem.ID, ClaimToken: bioItem.ClaimToken,
	}, "failed", rawBioErr); err != nil {
		t.Fatal(err)
	}
	var savedBioErr string
	if err = s.db.QueryRowContext(ctx, `SELECT error FROM artist_biography_backfill_items WHERE id=?`, bioItem.ID).Scan(&savedBioErr); err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(savedBioErr) {
		t.Fatalf("saved biography error is invalid UTF-8: %q", savedBioErr)
	}
	if len([]rune(savedBioErr)) != DefaultDiagnosticErrorMaxRunes {
		t.Fatalf("expected %d runes in biography error, got %d", DefaultDiagnosticErrorMaxRunes, len([]rune(savedBioErr)))
	}
	if !strings.HasSuffix(savedBioErr, "…") {
		t.Fatalf("expected ellipsis suffix in biography error: %q", savedBioErr)
	}
	if strings.Contains(savedBioErr, "BIO_SECRET_777") || !strings.Contains(savedBioErr, "api_key=[REDACTED]") {
		t.Fatalf("biography error did not sanitize api_key: %q", savedBioErr)
	}

	// 2. Artist image backfill item: multi-byte Chinese > 500 runes + Fanart api_key & Bearer token.
	imgRunID, err := s.CreateArtistImageBackfillRunWithMode(ctx, "matched", []ArtistImageBackfillCandidate{{ID: 1, Name: "澤野弘之"}})
	if err != nil {
		t.Fatal(err)
	}
	imgItem, err := s.ClaimArtistImageBackfillItem(ctx, imgRunID)
	if err != nil {
		t.Fatal(err)
	}
	rawImgErr := `GET https://webservice.fanart.tv/v3/music/mbid?api_key=IMG_SECRET_888 Authorization: Bearer sk-img-999 ` + strings.Repeat("头像拉取失败测试", 80)
	if err = s.CompleteArtistImageBackfillItem(ctx, ArtistImageBackfillCheckpoint{
		RunID: imgRunID, ItemID: imgItem.ID, ClaimToken: imgItem.ClaimToken,
	}, "failed", rawImgErr); err != nil {
		t.Fatal(err)
	}
	var savedImgErr string
	if err = s.db.QueryRowContext(ctx, `SELECT error FROM artist_image_backfill_items WHERE id=?`, imgItem.ID).Scan(&savedImgErr); err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(savedImgErr) {
		t.Fatalf("saved image error is invalid UTF-8: %q", savedImgErr)
	}
	if len([]rune(savedImgErr)) != DefaultDiagnosticErrorMaxRunes {
		t.Fatalf("expected %d runes in image error, got %d", DefaultDiagnosticErrorMaxRunes, len([]rune(savedImgErr)))
	}
	if !strings.HasSuffix(savedImgErr, "…") {
		t.Fatalf("expected ellipsis suffix in image error: %q", savedImgErr)
	}
	for _, secret := range []string{"IMG_SECRET_888", "sk-img-999"} {
		if strings.Contains(savedImgErr, secret) {
			t.Fatalf("image error leaked secret %q: %q", secret, savedImgErr)
		}
	}
	if !strings.Contains(savedImgErr, "api_key=[REDACTED]") || !strings.Contains(savedImgErr, "Bearer [REDACTED]") {
		t.Fatalf("image error missing redaction markers: %q", savedImgErr)
	}
}
