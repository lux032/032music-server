package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
	"github.com/lux032/032music-server/internal/websearch"
)

type httpTestRoundTrip func(*http.Request) (*http.Response, error)

func (f httpTestRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type httpStubWebClient struct {
	results []websearch.SearchResult
	images  []websearch.SearchImage
}

func (s *httpStubWebClient) Search(context.Context, string) ([]websearch.SearchResult, error) {
	return s.results, nil
}
func (s *httpStubWebClient) Fetch(context.Context, string) (string, error) { return "", nil }
func (s *httpStubWebClient) SearchWithImages(context.Context, string) (websearch.SearchResponse, error) {
	return websearch.SearchResponse{Results: s.results, Images: s.images}, nil
}
func (s *httpStubWebClient) SupplementImages(context.Context, string) ([]websearch.SearchImage, error) {
	return s.images, nil
}

type httpStubChat struct {
	fn func(tagging.ChatRequest) (tagging.ChatResult, error)
}

func (s *httpStubChat) Complete(_ context.Context, req tagging.ChatRequest) (tagging.ChatResult, error) {
	return s.fn(req)
}

func makeHTTPTestPNG(t *testing.T, w, h int, r, g, b uint8) []byte {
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
	return buf.Bytes()
}

func TestArtistManualWebSearchMultiCandidatePreviewAdoptAndErrors(t *testing.T) {
	_, store, handler, manager, cookie, csrf := rateLimitTestApp(t)
	ctx := context.Background()

	artists, err := store.ArtistsForMatching(ctx)
	if err != nil || len(artists) == 0 {
		t.Fatalf("artists=%v err=%v", artists, err)
	}
	artistID := artists[0].ID

	img1 := makeHTTPTestPNG(t, 320, 320, 80, 90, 220)
	img2 := makeHTTPTestPNG(t, 280, 900, 180, 100, 60)

	manager.SetHTTPClient(&http.Client{
		Transport: httpTestRoundTrip(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/profile":
				html := `<html><head><title>VTuber Official</title><meta property="og:image" content="http://93.184.216.34/c1.png"></head><body><img src="http://93.184.216.34/c2.png" alt="立ち絵"></body></html>`
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(html)), Request: r}, nil
			case "/c1.png":
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(bytes.NewReader(img1)), Request: r}, nil
			case "/c2.png":
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(bytes.NewReader(img2)), Request: r}, nil
			default:
				return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
		}),
	})
	_ = store.SaveAISettings(ctx, storage.AISettings{BaseURL: "https://api.example.com/v1", APIKey: "sk-test", Model: "m", RequestsPerMinute: 60, Concurrency: 1})
	_ = store.SaveArtistImageSettings(ctx, storage.ArtistImageSettings{
		DeezerEnabled: false, BangumiEnabled: false, WikipediaEnabled: false,
		WebFallbackEnabled: true, VisionEnabled: false, NegativeCacheDays: 30, AuditAutoConfidence: 85,
	})

	// 1. Diagnostic response when search yields 0 pages.
	manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
		return &httpStubWebClient{}, nil
	})
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return &httpStubChat{fn: func(tagging.ChatRequest) (tagging.ChatResult, error) {
			return tagging.ChatResult{Content: `{"sameArtist":false,"candidates":[],"reason":"none"}`}, nil
		}}, nil
	})

	searchURL := fmt.Sprintf("/admin/artists/%d/image/web-search", artistID)
	req := httptest.NewRequest(http.MethodPost, searchURL, strings.NewReader(url.Values{"csrfToken": {csrf}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty search status=%d body=%s", rec.Code, rec.Body.String())
	}
	var emptyResp struct {
		Found      bool                            `json:"found"`
		Candidates []manualArtistImageCandidateDTO `json:"candidates"`
		Diagnostic struct {
			Stage   string `json:"stage"`
			Message string `json:"message"`
		} `json:"diagnostic"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &emptyResp); err != nil {
		t.Fatal(err)
	}
	if emptyResp.Found || len(emptyResp.Candidates) != 0 || emptyResp.Diagnostic.Stage != "search_empty" || emptyResp.Diagnostic.Message == "" {
		t.Fatalf("unexpected empty diagnostic response: %+v", emptyResp)
	}

	// 2. Multi-candidate search returns 2 ephemeral candidates with previewUrl & adoptUrl.
	manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
		return &httpStubWebClient{
			results: []websearch.SearchResult{{URL: "http://93.184.216.34/profile", Title: "VTuber Official"}},
		}, nil
	})
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return &httpStubChat{fn: func(tagging.ChatRequest) (tagging.ChatResult, error) {
			return tagging.ChatResult{
				Content: `{"sameArtist":true,"candidates":[{"imageIndex":0,"confidence":"high","reason":"频道头像"},{"imageIndex":1,"confidence":"high","reason":"官方立绘"}],"reason":"ok"}`,
			}, nil
		}}, nil
	})

	req = httptest.NewRequest(http.MethodPost, searchURL, strings.NewReader(url.Values{"csrfToken": {csrf}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("multi search status=%d body=%s", rec.Code, rec.Body.String())
	}
	var foundResp struct {
		Found      bool                            `json:"found"`
		Candidates []manualArtistImageCandidateDTO `json:"candidates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &foundResp); err != nil {
		t.Fatal(err)
	}
	if !foundResp.Found || len(foundResp.Candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %+v", foundResp)
	}

	// 3. Preview endpoint requires admin auth, sets X-Content-Type-Options: nosniff, and returns PNG bytes.
	c0 := foundResp.Candidates[0]
	unauthReq := httptest.NewRequest(http.MethodGet, c0.PreviewURL, nil)
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusSeeOther && unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated preview status=%d", unauthRec.Code)
	}

	prevReq := httptest.NewRequest(http.MethodGet, c0.PreviewURL, nil)
	prevReq.AddCookie(cookie)
	prevRec := httptest.NewRecorder()
	handler.ServeHTTP(prevRec, prevReq)
	if prevRec.Code != http.StatusOK || prevRec.Header().Get("X-Content-Type-Options") != "nosniff" || prevRec.Header().Get("Cache-Control") != "no-store" || prevRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("preview status=%d headers=%v", prevRec.Code, prevRec.Header())
	}

	// 4. Adopt endpoint requires CSRF.
	noCSRFReq := httptest.NewRequest(http.MethodPost, c0.AdoptURL, strings.NewReader(""))
	noCSRFReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	noCSRFReq.AddCookie(cookie)
	noCSRFRec := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFRec, noCSRFReq)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("adopt without CSRF status=%d, want 403", noCSRFRec.Code)
	}

	// 5. Adopt succeeds (303 redirect) and leaves artist_image_candidates empty.
	adoptBody := url.Values{
		"csrfToken": {csrf},
		"returnTo":  {fmt.Sprintf("/admin/artists/%d?view=profile", artistID)},
	}
	adoptReq := httptest.NewRequest(http.MethodPost, c0.AdoptURL, strings.NewReader(adoptBody.Encode()))
	adoptReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	adoptReq.AddCookie(cookie)
	adoptRec := httptest.NewRecorder()
	handler.ServeHTTP(adoptRec, adoptReq)
	if adoptRec.Code != http.StatusSeeOther {
		t.Fatalf("adopt status=%d body=%s", adoptRec.Code, adoptRec.Body.String())
	}
	pending, _ := store.PendingArtistImageCandidates(ctx, 10)
	if len(pending) != 0 {
		t.Fatalf("expected 0 pending candidates after manual adopt, got %d", len(pending))
	}

	// 6. Re-adopting cleared/expired token returns 410 Gone.
	staleReq := httptest.NewRequest(http.MethodPost, c0.AdoptURL, strings.NewReader(adoptBody.Encode()))
	staleReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	staleReq.AddCookie(cookie)
	staleRec := httptest.NewRecorder()
	handler.ServeHTTP(staleRec, staleReq)
	if staleRec.Code != http.StatusGone {
		t.Fatalf("stale adopt status=%d, want 410", staleRec.Code)
	}

	// 7. Concurrent custom image uploaded before adopt returns 409 Conflict.
	req2 := httptest.NewRequest(http.MethodPost, searchURL, strings.NewReader(url.Values{"csrfToken": {csrf}}.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.AddCookie(cookie)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	var resp2 struct {
		Candidates []manualArtistImageCandidateDTO `json:"candidates"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if len(resp2.Candidates) == 0 {
		t.Fatalf("expected fresh candidate before custom image conflict test, body=%s", rec2.Body.String())
	}
	if _, err := store.SaveCustomArtistImage(ctx, artistID, storage.CustomImageInput{
		Hash: "custom-override", MIMEType: "image/png", FileName: "c.png", Width: 200, Height: 200, ByteSize: 50,
	}); err != nil {
		t.Fatal(err)
	}
	conflictReq := httptest.NewRequest(http.MethodPost, resp2.Candidates[0].AdoptURL, strings.NewReader(adoptBody.Encode()))
	conflictReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	conflictReq.AddCookie(cookie)
	conflictRec := httptest.NewRecorder()
	handler.ServeHTTP(conflictRec, conflictReq)
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("custom image conflict adopt status=%d, want 409", conflictRec.Code)
	}
}
