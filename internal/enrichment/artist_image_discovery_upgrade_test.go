package enrichment

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
	"github.com/lux032/032music-server/internal/websearch"
)

func makeColoredPNG(t *testing.T, w, h int, r, g, b uint8) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

type stubImageSearchWebClient struct {
	mu           sync.Mutex
	queries      []string
	suppQueries  []string
	onSearch     func(q string) (websearch.SearchResponse, error)
	onSupplement func(q string) ([]websearch.SearchImage, error)
}

func (s *stubImageSearchWebClient) Search(ctx context.Context, query string) ([]websearch.SearchResult, error) {
	resp, err := s.SearchWithImages(ctx, query)
	return resp.Results, err
}

func (s *stubImageSearchWebClient) Fetch(ctx context.Context, pageURL string) (string, error) {
	return "", nil
}

func (s *stubImageSearchWebClient) SearchWithImages(ctx context.Context, query string) (websearch.SearchResponse, error) {
	s.mu.Lock()
	s.queries = append(s.queries, query)
	fn := s.onSearch
	s.mu.Unlock()
	if fn != nil {
		return fn(query)
	}
	return websearch.SearchResponse{}, nil
}

func (s *stubImageSearchWebClient) SupplementImages(ctx context.Context, query string) ([]websearch.SearchImage, error) {
	s.mu.Lock()
	s.suppQueries = append(s.suppQueries, query)
	fn := s.onSupplement
	s.mu.Unlock()
	if fn != nil {
		return fn(query)
	}
	return nil, nil
}

func seedVTuberArtist(t *testing.T, manager *Manager, name, album, track string) int64 {
	t.Helper()
	ctx := context.Background()
	if err := manager.store.EnsureLibrary(ctx, "Test", "/music"); err != nil {
		t.Fatal(err)
	}
	lib, err := manager.store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.store.ImportTrack(ctx, storage.ImportInput{
		LibraryID:    lib.ID,
		RelativePath: name + "/01.flac",
		FileSize:     1,
		ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title:        track,
			Album:        album,
			Artists:      []string{name},
			AlbumArtists: []string{name},
			DiscNumber:   1,
			TrackNumber:  1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := writableSafetyDB(t, manager).QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name=?`, name).Scan(&id); err != nil {
		t.Fatalf("artist %q not found after import: %v", name, err)
	}
	return id
}

func TestArtistImageWebDiscovery_VTuberQueryPromptTopKFallbackAndProvenance(t *testing.T) {
	ctx := context.Background()
	logoPNG := makeColoredPNG(t, 240, 240, 200, 40, 40)
	vtuberStandingPNG := makeColoredPNG(t, 280, 1000, 110, 90, 220) // aspect 0.28 (>= 0.25)

	var gotReferers []string
	var mu sync.Mutex
	manager := transportManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/talents/furen":
			hdr := http.Header{"Content-Type": {"text/html; charset=utf-8"}}
			// Only 1 image extracted from HTML so SupplementImages triggers (< 2).
			html := `<html><head><title>フレン・E・ルスタリオ | にじさんじ</title>
				<meta property="og:image" content="http://93.184.216.34/img/hotlink-403.png"></head><body></body></html>`
			return cannedResponse(http.StatusOK, hdr, html), nil
		case "/img/hotlink-403.png":
			mu.Lock()
			gotReferers = append(gotReferers, r.Header.Get("Referer"))
			mu.Unlock()
			return cannedResponse(http.StatusForbidden, http.Header{}, "hotlink denied"), nil
		case "/img/site-logo.png":
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"image/png"}}, logoPNG), nil
		case "/img/furen-standing.png":
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"image/png"}}, vtuberStandingPNG), nil
		default:
			return cannedResponse(http.StatusNotFound, http.Header{}, "not found"), nil
		}
	}))

	if err := manager.store.SaveAISettings(ctx, storage.AISettings{
		BaseURL: "https://api.example.com/v1", APIKey: "sk-test", Model: "gpt-test", RequestsPerMinute: 60, Concurrency: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.SaveArtistImageSettings(ctx, storage.ArtistImageSettings{
		BangumiEnabled: false, DeezerEnabled: false, WikipediaEnabled: false,
		WebFallbackEnabled: true, WebAutoApplyHigh: true, VisionEnabled: true,
		MaxWebRequestsPerRun: 10, NegativeCacheDays: 30, AuditAutoConfidence: 85,
	}); err != nil {
		t.Fatal(err)
	}

	artistID := seedVTuberArtist(t, manager, "フレン・E・ルスタリオ", "にじさんじ 2025 合辑", "RED CODE")
	if err := manager.store.UpsertArtistBiography(ctx, artistID, storage.ArtistBiography{
		Source:    "wikipedia",
		Language:  "ja",
		Biography: "にじさんじ所属のバーチャルライバー。音楽活動も行っている。",
		PageURL:   "https://ja.wikipedia.org/wiki/%E3%83%95%E3%83%AC%E3%83%B3",
		Status:    "found",
	}); err != nil {
		t.Fatal(err)
	}

	webStub := &stubImageSearchWebClient{
		onSearch: func(q string) (websearch.SearchResponse, error) {
			if strings.Contains(q, "official") {
				return websearch.SearchResponse{
					Results: []websearch.SearchResult{
						{URL: "http://93.184.216.34/talents/furen", Title: "フレン・E・ルスタリオ | にじさんじ"},
					},
					UsedNative: true,
				}, nil
			}
			// Stage 2 work-anchored query returns empty here; SupplementImages supplies Tavily images.
			return websearch.SearchResponse{UsedNative: true}, nil
		},
		onSupplement: func(q string) ([]websearch.SearchImage, error) {
			return []websearch.SearchImage{
				{URL: "http://93.184.216.34/img/site-logo.png", Description: "Nijisanji banner logo"},
				{URL: "http://93.184.216.34/img/furen-standing.png", Description: "フレン・E・ルスタリオ 公式立ち絵"},
			}, nil
		},
	}
	manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
		return webStub, nil
	})

	var selectorReq tagging.ChatRequest
	var vlmReqs []tagging.ChatRequest
	vlmCalls := 0
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return &scriptedAuditChat{
			handler: func(req tagging.ChatRequest) (tagging.ChatResult, error) {
				if len(req.Images) == 0 {
					selectorReq = req
					// Return Top-3 ranked candidates: #0 (403) -> #1 (VLM logo reject) -> #2 (tall VTuber standing visual pass!)
					return tagging.ChatResult{
						Content: `{"sameArtist":true,"candidates":[{"imageIndex":0,"confidence":"high","reason":"官网主图"},{"imageIndex":1,"confidence":"medium","reason":"搜索补充图1"},{"imageIndex":2,"confidence":"high","reason":"にじさんじ公式立ち絵"}],"reason":"匹配虚拟艺人公式图"}`,
					}, nil
				}
				vlmReqs = append(vlmReqs, req)
				vlmCalls++
				if vlmCalls == 1 {
					return tagging.ChatResult{Content: `{"valid":false,"confidence":95,"reason":"站点 Logo 徽标"}`}, nil
				}
				return tagging.ChatResult{Content: `{"valid":true,"confidence":93,"reason":"清晰的 VTuber 官方立绘"}`}, nil
			},
		}, nil
	})

	if !strings.Contains(artistImageWebSelectSystemPrompt, "VTuber") {
		t.Fatalf("expected Tier 3 text selection prompt to explicitly allow VTuber visuals")
	}

	results, diag, err := manager.discoverArtistImagesFromWebWithExclusions(
		ctx, artistID, []string{"http://93.184.216.34/official-anchor"},
		storage.ArtistImageSettings{VisionEnabled: true},
		storage.ArtistImageRejectionSet{},
		true, 1, true,
	)
	if err != nil {
		t.Fatalf("discoverArtistImagesFromWebWithExclusions: %v", err)
	}
	if len(results) != 1 || diag.Stage != "ok" {
		t.Fatalf("got results=%d diag=%+v, want 1 ok", len(results), diag)
	}
	if results[0].ImageURL != "http://93.184.216.34/img/furen-standing.png" || results[0].Width != 280 || results[0].Height != 1000 {
		t.Fatalf("unexpected fallback result: %+v", results[0])
	}

	// Verify homepage-first primary query did NOT force-quote compilation album name,
	// and secondary query fired with the album anchor.
	webStub.mu.Lock()
	queries := append([]string(nil), webStub.queries...)
	suppQueries := append([]string(nil), webStub.suppQueries...)
	webStub.mu.Unlock()
	if len(queries) != 2 {
		t.Fatalf("expected 2 stage queries (primary + secondary), got %v", queries)
	}
	if strings.Contains(queries[0], "合辑") || !strings.Contains(queries[0], "official") {
		t.Fatalf("primary query should be homepage-first without album anchor: %q", queries[0])
	}
	if !strings.Contains(queries[1], "合辑") {
		t.Fatalf("secondary query should include album anchor: %q", queries[1])
	}
	if len(suppQueries) != 1 {
		t.Fatalf("expected 1 SupplementImages call when HTML yielded <2 images, got %v", suppQueries)
	}

	// Verify Origin Referer was sent on page-extracted image download.
	mu.Lock()
	refs := append([]string(nil), gotReferers...)
	mu.Unlock()
	if len(refs) == 0 || refs[0] != "http://93.184.216.34/" {
		t.Fatalf("expected origin Referer http://93.184.216.34/, got %v", refs)
	}

	// Verify biographySummary was passed to text selector and VLM, along with candidate provenance.
	if !strings.Contains(selectorReq.User, `"biographySummary"`) || !strings.Contains(selectorReq.User, "バーチャルライバー") {
		t.Fatalf("text selector payload missing biographySummary: %s", selectorReq.User)
	}
	if len(vlmReqs) != 2 {
		t.Fatalf("expected 2 VLM calls (#1 logo reject + #2 standing pass), got %d", len(vlmReqs))
	}
	if !strings.Contains(vlmReqs[1].User, `"biographySummary"`) ||
		!strings.Contains(vlmReqs[1].User, `"candidateSource":"ai_web"`) ||
		!strings.Contains(vlmReqs[1].User, `"candidateKind":"search_image"`) ||
		!strings.Contains(vlmReqs[1].User, `"imageDescription":"フレン・E・ルスタリオ 公式立ち絵"`) ||
		strings.Contains(vlmReqs[1].User, `"pageTitle"`) ||
		!strings.Contains(vlmReqs[1].User, `"selectionReason":"にじさんじ公式立ち絵"`) ||
		!strings.Contains(vlmReqs[1].User, `"officialUrls"`) {
		t.Fatalf("VLM payload missing provenance/biography context: %s", vlmReqs[1].User)
	}

	// Verify auditExistingArtistAvatar also passes biographySummary.
	cachePath, wErr := writeCacheFile(manager.imageDirectory, "audit-vtuber.png", []byte(vtuberStandingPNG))
	if wErr != nil {
		t.Fatal(wErr)
	}
	var auditReq tagging.ChatRequest
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return &scriptedAuditChat{
			handler: func(req tagging.ChatRequest) (tagging.ChatResult, error) {
				auditReq = req
				return tagging.ChatResult{Content: `{"verdict":"keep","issueType":"none","confidence":96,"reason":"官方立绘"}`}, nil
			},
		}, nil
	})
	verdict, err := manager.auditExistingArtistAvatar(ctx, artistID, storage.ArtistEffectiveCacheRow{
		OwnerArtistID: artistID,
		Source:        "ai_web",
		RemoteURL:     "http://93.184.216.34/img/furen-standing.png",
		MIMEType:      "image/png",
		CachePath:     cachePath,
	}, storage.ArtistImageSettings{VisionEnabled: true})
	if err != nil || verdict.Verdict != "keep" {
		t.Fatalf("auditExistingArtistAvatar = (%+v, %v)", verdict, err)
	}
	if !strings.Contains(auditReq.User, `"biographySummary"`) {
		t.Fatalf("audit payload missing biographySummary: %s", auditReq.User)
	}
}

func TestArtistImageWebDiscovery_StageDiagnosticsAndAuditNotePersistence(t *testing.T) {
	ctx := context.Background()
	tinyPNG := makeColoredPNG(t, 40, 40, 50, 50, 50)
	validPNG := makeColoredPNG(t, 300, 300, 60, 120, 200)

	type scenario struct {
		name      string
		wantStage string
		wantSub   string
		pages     []websearch.SearchResult
		html      string
		imgStatus int
		imgBytes  string
		llmResp   string
		vlmResp   string
	}
	cases := []scenario{
		{
			name:      "search_empty",
			wantStage: "search_empty",
			wantSub:   "未返回可用网页",
		},
		{
			name:      "pages_unreachable",
			wantStage: "pages_unreachable",
			wantSub:   "无法访问或未提取到",
			pages:     []websearch.SearchResult{{URL: "http://93.184.216.34/dead", Title: "Dead"}},
			html:      "",
		},
		{
			name:      "llm_rejected",
			wantStage: "llm_rejected",
			wantSub:   "同名无关角色",
			pages:     []websearch.SearchResult{{URL: "http://93.184.216.34/page", Title: "Page"}},
			html:      `<html><head><meta property="og:image" content="http://93.184.216.34/img.png"></head></html>`,
			llmResp:   `{"sameArtist":false,"candidates":[],"reason":"同名无关角色"}`,
		},
		{
			name:      "download_failed",
			wantStage: "download_failed",
			wantSub:   "下载受限",
			pages:     []websearch.SearchResult{{URL: "http://93.184.216.34/page", Title: "Page"}},
			html:      `<html><head><meta property="og:image" content="http://93.184.216.34/img.png"></head></html>`,
			imgStatus: http.StatusForbidden,
			llmResp:   `{"sameArtist":true,"candidates":[{"imageIndex":0,"confidence":"high","reason":"ok"}],"reason":"ok"}`,
		},
		{
			name:      "quality_rejected",
			wantStage: "quality_rejected",
			wantSub:   "分辨率或比例不合规",
			pages:     []websearch.SearchResult{{URL: "http://93.184.216.34/page", Title: "Page"}},
			html:      `<html><head><meta property="og:image" content="http://93.184.216.34/img.png"></head></html>`,
			imgStatus: http.StatusOK,
			imgBytes:  tinyPNG,
			llmResp:   `{"sameArtist":true,"candidates":[{"imageIndex":0,"confidence":"high","reason":"ok"}],"reason":"ok"}`,
		},
		{
			name:      "vlm_rejected",
			wantStage: "vlm_rejected",
			wantSub:   "专辑文字封面",
			pages:     []websearch.SearchResult{{URL: "http://93.184.216.34/page", Title: "Page"}},
			html:      `<html><head><meta property="og:image" content="http://93.184.216.34/img.png"></head></html>`,
			imgStatus: http.StatusOK,
			imgBytes:  validPNG,
			llmResp:   `{"sameArtist":true,"candidates":[{"imageIndex":0,"confidence":"high","reason":"ok"}],"reason":"ok"}`,
			vlmResp:   `{"valid":false,"confidence":95,"reason":"专辑文字封面"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manager := transportManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/dead":
					return cannedResponse(http.StatusForbidden, http.Header{}, "blocked"), nil
				case "/page":
					return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"text/html"}}, tc.html), nil
				case "/img.png":
					return cannedResponse(tc.imgStatus, http.Header{"Content-Type": {"image/png"}}, tc.imgBytes), nil
				default:
					return cannedResponse(http.StatusNotFound, http.Header{}, ""), nil
				}
			}))
			_ = manager.store.SaveAISettings(ctx, storage.AISettings{BaseURL: "https://api.example.com/v1", APIKey: "sk-test", Model: "m", RequestsPerMinute: 60, Concurrency: 1})
			_ = manager.store.SaveArtistImageSettings(ctx, storage.ArtistImageSettings{WebFallbackEnabled: true, VisionEnabled: true, NegativeCacheDays: 30})
			artistID := seedVTuberArtist(t, manager, "DiagArtist-"+tc.name, "Alb", "Trk")
			manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
				return &stubImageSearchWebClient{
					onSearch: func(string) (websearch.SearchResponse, error) {
						return websearch.SearchResponse{Results: tc.pages}, nil
					},
				}, nil
			})
			manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
				return &scriptedAuditChat{
					handler: func(req tagging.ChatRequest) (tagging.ChatResult, error) {
						if len(req.Images) == 0 {
							return tagging.ChatResult{Content: tc.llmResp}, nil
						}
						return tagging.ChatResult{Content: tc.vlmResp}, nil
					},
				}, nil
			})

			// Also verify queue search persists the concrete diagnostic into web_search_note on the last case.
			if tc.name == "vlm_rejected" {
				candID, err := manager.store.UpsertArtistImageCandidate(ctx, storage.ArtistImageCandidate{
					ArtistID: artistID, Source: "ai_audit", ImageURL: "audit://old", Confidence: "high", Kind: "audit_review", IssueType: "album_cover",
				})
				if err != nil {
					t.Fatal(err)
				}
				outcome := manager.executeQueuedAuditSearch(ctx, queuedAuditSearchItem{
					candidateID: candID, artistID: artistID, artistName: "DiagArtist-" + tc.name,
				})
				if outcome.Outcome != "not_found" || !strings.Contains(outcome.Note, tc.wantSub) {
					t.Fatalf("queue outcome = %+v, want note containing %q", outcome, tc.wantSub)
				}
				persisted, err := manager.store.ArtistImageCandidateByID(ctx, candID)
				if err != nil || persisted.WebSearchState != "not_found_manual" || !strings.Contains(persisted.WebSearchNote, tc.wantSub) {
					t.Fatalf("persisted candidate = (%+v, %v), want note containing %q", persisted, err, tc.wantSub)
				}
				return
			}

			_, ok, diag, err := manager.discoverArtistImageFromWebWithExclusionsDiag(
				ctx, artistID, nil, storage.ArtistImageSettings{VisionEnabled: true}, storage.ArtistImageRejectionSet{}, true, false,
			)
			if err != nil || ok {
				t.Fatalf("got ok=%v err=%v, want not found", ok, err)
			}
			if diag.Stage != tc.wantStage || !strings.Contains(diag.Message, tc.wantSub) {
				t.Fatalf("diag = %+v, want stage=%q msg containing %q", diag, tc.wantStage, tc.wantSub)
			}
		})
	}
}

func TestManualArtistImageSearch_MultiSourceEphemeralAdoptAndGuards(t *testing.T) {
	ctx := context.Background()
	deezerPNG := makeColoredPNG(t, 500, 500, 30, 140, 220)
	web1PNG := makeColoredPNG(t, 400, 400, 140, 60, 210)
	web2PNG := makeColoredPNG(t, 360, 900, 220, 120, 40) // VTuber vertical portrait
	logoPNG := makeColoredPNG(t, 200, 200, 250, 20, 20)

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	manager := transportManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Host == "api.deezer.com" && strings.HasPrefix(r.URL.Path, "/search/artist"):
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"application/json"}}, `{"data":[{"id":901,"name":"フレン・E・ルスタリオ","link":"https://www.deezer.com/artist/901","picture_xl":"http://93.184.216.34/dz/901.png"}]}`), nil
		case r.URL.Host == "api.deezer.com" && strings.HasPrefix(r.URL.Path, "/artist/901/albums"):
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"application/json"}}, `{"data":[{"title":"Debut Single"}]}`), nil
		case r.URL.Path == "/dz/901.png":
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"image/png"}}, deezerPNG), nil
		case r.URL.Path == "/furen-official":
			html := `<html><head><title>フレン・E・ルスタリオ</title>
				<meta property="og:image" content="http://93.184.216.34/web/1.png">
				</head><body>
				<img src="http://93.184.216.34/web/logo.png" alt="banner">
				<img src="http://93.184.216.34/web/2.png" alt="フレン・E・ルスタリオ 立ち絵">
				</body></html>`
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"text/html"}}, html), nil
		case r.URL.Path == "/web/1.png":
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"image/png"}}, web1PNG), nil
		case r.URL.Path == "/web/2.png":
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"image/png"}}, web2PNG), nil
		case r.URL.Path == "/web/logo.png":
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"image/png"}}, logoPNG), nil
		default:
			return cannedResponse(http.StatusNotFound, http.Header{}, `{}`), nil
		}
	}))
	manager.now = func() time.Time { return now }

	_ = manager.store.SaveAISettings(ctx, storage.AISettings{BaseURL: "https://api.example.com/v1", APIKey: "sk-test", Model: "m", RequestsPerMinute: 60, Concurrency: 1})
	_ = manager.store.SaveArtistImageSettings(ctx, storage.ArtistImageSettings{
		DeezerEnabled: true, BangumiEnabled: false, WikipediaEnabled: false,
		WebFallbackEnabled: true, VisionEnabled: true, NegativeCacheDays: 30, AuditAutoConfidence: 85,
	})

	artistID := seedVTuberArtist(t, manager, "フレン・E・ルスタリオ", "Debut Single", "Song 1")
	otherArtistID := seedVTuberArtist(t, manager, "Other Artist", "Other Album", "Other Song")

	manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
		return &stubImageSearchWebClient{
			onSearch: func(string) (websearch.SearchResponse, error) {
				return websearch.SearchResponse{
					Results: []websearch.SearchResult{{URL: "http://93.184.216.34/furen-official", Title: "フレン・E・ルスタリオ"}},
				}, nil
			},
		}, nil
	})
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return &scriptedAuditChat{
			handler: func(req tagging.ChatRequest) (tagging.ChatResult, error) {
				if len(req.Images) == 0 {
					return tagging.ChatResult{
						Content: `{"sameArtist":true,"candidates":[{"imageIndex":0,"confidence":"high","reason":"频道头像"},{"imageIndex":1,"confidence":"medium","reason":"站点图"},{"imageIndex":2,"confidence":"high","reason":"官方立绘"}],"reason":"匹配"}`,
					}, nil
				}
				// Reject logo candidate (selectionReason="站点图"), approve Deezer + web1 + web2.
				if strings.Contains(req.User, `"selectionReason":"站点图"`) {
					return tagging.ChatResult{Content: `{"valid":false,"confidence":98,"reason":"明显网站 Logo"}`}, nil
				}
				return tagging.ChatResult{Content: `{"valid":true,"confidence":90,"reason":"清晰官方头像"}`}, nil
			},
		}, nil
	})

	res, err := manager.SearchArtistImageCandidatesNow(ctx, artistID)
	if err != nil {
		t.Fatalf("SearchArtistImageCandidatesNow: %v", err)
	}
	if !res.Found || len(res.Candidates) != 3 {
		t.Fatalf("got found=%v len=%d (%+v), want 3 merged candidates (1 deezer + 2 web, logo filtered)", res.Found, len(res.Candidates), res.Candidates)
	}

	// 1. Must NOT pollute global pending review queue or rejections table.
	pending, err := manager.store.PendingArtistImageCandidates(ctx, 20)
	if err != nil || len(pending) != 0 {
		t.Fatalf("manual search must not pollute artist_image_candidates, got %+v err=%v", pending, err)
	}
	rej, err := manager.store.ArtistImageRejections(ctx, artistID)
	if err != nil || len(rej.URLs) != 0 || len(rej.Hashes) != 0 {
		t.Fatalf("manual search must not write rejections, got %+v err=%v", rej, err)
	}

	// 2. Preview works for owning artist, fails for cross-artist token reuse.
	chosen := res.Candidates[1]
	data, mimeType, err := manager.ManualArtistImageCandidatePreview(ctx, artistID, chosen.Token)
	if err != nil || len(data) == 0 || mimeType != "image/png" {
		t.Fatalf("ManualArtistImageCandidatePreview = (%d bytes, %q, %v)", len(data), mimeType, err)
	}
	if _, _, err := manager.ManualArtistImageCandidatePreview(ctx, otherArtistID, chosen.Token); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-artist preview err = %v, want sql.ErrNoRows", err)
	}
	if err := manager.AdoptManualArtistImageCandidate(ctx, otherArtistID, chosen.Token); !errors.Is(err, ErrManualCandidateExpired) {
		t.Fatalf("cross-artist adopt err = %v, want ErrManualCandidateExpired", err)
	}

	// 3. Adopt chosen candidate directly (even without MusicBrainz profile!).
	if err := manager.AdoptManualArtistImageCandidate(ctx, artistID, chosen.Token); err != nil {
		t.Fatalf("AdoptManualArtistImageCandidate: %v", err)
	}
	eff, err := manager.store.ArtistEffectiveImageCache(ctx, artistID)
	if err != nil || eff.CachePath == "" {
		t.Fatalf("adopted avatar missing from artist_image_cache: %+v err=%v", eff, err)
	}
	// Still zero pending review rows and zero rejections (unselected candidates NOT blacklisted!).
	pending, _ = manager.store.PendingArtistImageCandidates(ctx, 20)
	rej, _ = manager.store.ArtistImageRejections(ctx, artistID)
	if len(pending) != 0 || len(rej.URLs) != 0 {
		t.Fatalf("adopt polluted review queue (%d) or rejections (%d)", len(pending), len(rej.URLs))
	}
	// Ephemeral tokens for this artist are cleared after adoption.
	if err := manager.AdoptManualArtistImageCandidate(ctx, artistID, res.Candidates[0].Token); !errors.Is(err, ErrManualCandidateExpired) {
		t.Fatalf("expected sibling token cleared after adopt, got %v", err)
	}

	// 4. Expired token & concurrent custom image protection.
	res2, err := manager.SearchArtistImageCandidatesNow(ctx, artistID)
	if err != nil || !res2.Found || len(res2.Candidates) == 0 {
		t.Fatalf("second search = (%+v, %v)", res2, err)
	}
	// Advance clock beyond 30m TTL -> expired.
	now = now.Add(31 * time.Minute)
	if err := manager.AdoptManualArtistImageCandidate(ctx, artistID, res2.Candidates[0].Token); !errors.Is(err, ErrManualCandidateExpired) {
		t.Fatalf("expired token adopt err = %v, want ErrManualCandidateExpired", err)
	}

	// Fresh search + concurrent custom image uploaded before adopt -> state conflict!
	now = now.Add(1 * time.Minute)
	res3, err := manager.SearchArtistImageCandidatesNow(ctx, artistID)
	if err != nil || !res3.Found || len(res3.Candidates) == 0 {
		t.Fatalf("third search = (%+v, %v)", res3, err)
	}
	if _, err := manager.store.SaveCustomArtistImage(ctx, artistID, storage.CustomImageInput{
		Hash:     "customhash123",
		MIMEType: "image/png",
		FileName: "custom.png",
		Width:    500,
		Height:   500,
		ByteSize: 123,
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AdoptManualArtistImageCandidate(ctx, artistID, res3.Candidates[0].Token); !errors.Is(err, storage.ErrArtistImageBackfillState) {
		t.Fatalf("expected ErrArtistImageBackfillState when custom image exists, got %v", err)
	}
}

func TestCodexReviewRegressions_ImmutableSnapshotConcurrencyNullIndexAndNoVLMKeep(t *testing.T) {
	// 1. Omitted/null imageIndex must be rejected rather than silently decoding to 0.
	same, items, _, err := parseWebImageSelections(`{"sameArtist":true,"candidates":[{"confidence":"high","reason":"missing index"},{"imageIndex":null,"confidence":"high","reason":"null index"}],"reason":"bad"}`, 3)
	if err != nil || !same || len(items) != 0 {
		t.Fatalf("expected 0 parsed selections for omitted/null imageIndex, got same=%v items=%+v err=%v", same, items, err)
	}
	// 2. Redaction strips URLs and control chars from model reasons.
	if got := sanitizeDiagnosticReason("see https://secret.example.com/a?token=123\nline2", 80); strings.Contains(got, "token=123") || strings.Contains(got, "\n") {
		t.Fatalf("sanitizeDiagnosticReason leaked url/newline: %q", got)
	}

	ctx := context.Background()
	validPNG := makeColoredPNG(t, 320, 320, 90, 110, 210)
	manager := transportManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/p":
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"text/html"}}, `<html><head><meta property="og:image" content="http://93.184.216.34/a.png"></head></html>`), nil
		case "/a.png":
			return cannedResponse(http.StatusOK, http.Header{"Content-Type": {"image/png"}}, validPNG), nil
		default:
			return cannedResponse(http.StatusNotFound, http.Header{}, ""), nil
		}
	}))
	_ = manager.store.SaveAISettings(ctx, storage.AISettings{BaseURL: "https://api.example.com/v1", APIKey: "sk-test", Model: "m", RequestsPerMinute: 60, Concurrency: 1})
	// VisionEnabled=false -> adoption must NOT fabricate a keep review!
	_ = manager.store.SaveArtistImageSettings(ctx, storage.ArtistImageSettings{
		DeezerEnabled: false, BangumiEnabled: false, WikipediaEnabled: false,
		WebFallbackEnabled: true, VisionEnabled: false, NegativeCacheDays: 30, AuditAutoConfidence: 85,
	})
	artistID := seedVTuberArtist(t, manager, "RegressionVTuber", "Alb", "Trk")
	var suppCalls int
	manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
		return &stubImageSearchWebClient{
			onSearch: func(string) (websearch.SearchResponse, error) {
				// UsedNative=false (e.g. Tavily already ran): SupplementImages must NOT fire!
				return websearch.SearchResponse{
					Results:    []websearch.SearchResult{{URL: "http://93.184.216.34/p", Title: "P"}},
					UsedNative: false,
				}, nil
			},
			onSupplement: func(string) ([]websearch.SearchImage, error) {
				suppCalls++
				return nil, nil
			},
		}, nil
	})
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return &scriptedAuditChat{
			handler: func(tagging.ChatRequest) (tagging.ChatResult, error) {
				return tagging.ChatResult{Content: `{"sameArtist":true,"candidates":[{"imageIndex":0,"confidence":"high","reason":"ok"}],"reason":"ok"}`}, nil
			},
		}, nil
	})

	res, err := manager.SearchArtistImageCandidatesNow(ctx, artistID)
	if err != nil || !res.Found || len(res.Candidates) != 1 {
		t.Fatalf("search = (%+v, %v)", res, err)
	}
	if suppCalls != 0 {
		t.Fatalf("SupplementImages must not be called when UsedNative=false, got %d", suppCalls)
	}
	if res.Candidates[0].VLMConfidence != 0 {
		t.Fatalf("VLMConfidence must be 0 when vision disabled, got %d", res.Candidates[0].VLMConfidence)
	}

	tok := res.Candidates[0].Token
	// 3. Concurrent adoption guard: second in-flight reservation for same artist fails with ErrArtistImageBackfillState.
	entry, err := manager.reserveManualAdoption(artistID, tok)
	if err != nil {
		t.Fatalf("first reserveManualAdoption failed: %v", err)
	}
	if _, err := manager.reserveManualAdoption(artistID, tok); !errors.Is(err, storage.ErrArtistImageBackfillState) {
		t.Fatalf("concurrent reserveManualAdoption err = %v, want ErrArtistImageBackfillState", err)
	}
	manager.finishManualAdoption(artistID, false)

	// 4. Tampering with immutable snapshot bytes is rejected on both preview and adopt.
	if err := os.WriteFile(entry.SnapshotPath, []byte("tampered-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.ManualArtistImageCandidatePreview(ctx, artistID, tok); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("tampered snapshot preview err = %v, want sql.ErrNoRows", err)
	}
	if err := manager.AdoptManualArtistImageCandidate(ctx, artistID, tok); !errors.Is(err, ErrManualCandidateExpired) {
		t.Fatalf("tampered snapshot adopt err = %v, want ErrManualCandidateExpired", err)
	}
	// Restore valid snapshot bytes and adopt; verify no keep review is written when vision was disabled.
	if err := os.WriteFile(entry.SnapshotPath, []byte(validPNG), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.AdoptManualArtistImageCandidate(ctx, artistID, tok); err != nil {
		t.Fatalf("AdoptManualArtistImageCandidate: %v", err)
	}
	if rev, ok, err := manager.store.ArtistImageReviewByArtist(ctx, artistID); err != nil || ok {
		t.Fatalf("expected no keep review when vision was disabled, got (%+v, %v, %v)", rev, ok, err)
	}
}
