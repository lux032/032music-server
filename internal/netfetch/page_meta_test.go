package netfetch

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestParsePageImageMeta(t *testing.T) {
	rawHTML := `<!doctype html>
<html>
<head>
  <title>Test Artist Official</title>
  <meta property="og:title" content="Test Artist Official Profile">
  <meta property="og:description" content="Japanese anisong vocalist and composer.">
  <meta property="og:image" content="/assets/portrait.jpg">
  <meta name="twitter:image" content="https://cdn.example.com/artist/logo-favicon.png">
  <script type="application/ld+json">
  {"@type":"MusicGroup","name":"Test Artist","image":"https://cdn.example.com/artist/main.webp"}
  </script>
</head>
<body>
  <img src="/assets/live-photo.jpg" alt="Test Artist live portrait">
  <img src="/assets/site-logo.png" alt="Site Logo">
</body>
</html>`

	meta := ParsePageImageMeta("https://artist.example.com/profile", "https://artist.example.com/profile", rawHTML)
	if meta.Title != "Test Artist Official Profile" {
		t.Fatalf("unexpected title: %q", meta.Title)
	}
	if meta.Description != "Japanese anisong vocalist and composer." {
		t.Fatalf("unexpected description: %q", meta.Description)
	}
	if len(meta.Images) != 3 {
		t.Fatalf("expected 3 non-junk images, got %d: %+v", len(meta.Images), meta.Images)
	}
	if meta.Images[0].URL != "https://artist.example.com/assets/portrait.jpg" || meta.Images[0].Kind != "og:image" {
		t.Fatalf("unexpected first image: %+v", meta.Images[0])
	}
	if meta.Images[1].URL != "https://cdn.example.com/artist/main.webp" || meta.Images[1].Kind != "jsonld" {
		t.Fatalf("unexpected second image: %+v", meta.Images[1])
	}
	if meta.Images[2].URL != "https://artist.example.com/assets/live-photo.jpg" || meta.Images[2].Kind != "img" {
		t.Fatalf("unexpected third image: %+v", meta.Images[2])
	}
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 120, G: 80, B: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInspectImageQuality(t *testing.T) {
	if w, h, ok, reason := InspectImageQuality(makeTestPNG(t, 400, 400)); !ok || w != 400 || h != 400 {
		t.Fatalf("expected 400x400 valid, got ok=%v %dx%d reason=%s", ok, w, h, reason)
	}
	for _, size := range [][2]int{{100, 100}, {100, 280}, {280, 100}} {
		if _, _, ok, reason := InspectImageQuality(makeTestPNG(t, size[0], size[1])); !ok {
			t.Errorf("expected %dx%d portrait to pass: %s", size[0], size[1], reason)
		}
	}
	if _, _, ok, _ := InspectImageQuality(makeTestPNG(t, 64, 64)); ok {
		t.Fatal("expected 64x64 icon to be rejected")
	}
	if _, _, ok, _ := InspectImageQuality(makeTestPNG(t, 900, 200)); ok {
		t.Fatal("expected 900x200 wide banner to be rejected")
	}
	// Tall VTuber full-body portrait (0.28 aspect ratio) must pass (>= 0.25).
	if _, _, ok, reason := InspectImageQuality(makeTestPNG(t, 280, 1000)); !ok {
		t.Fatalf("expected 280x1000 VTuber standing visual (0.28 aspect) to pass: %s", reason)
	}
	// Extreme narrow strip (0.15 aspect ratio) must still be rejected (< 0.25).
	if _, _, ok, _ := InspectImageQuality(makeTestPNG(t, 150, 1000)); ok {
		t.Fatal("expected 150x1000 extreme strip (0.15 aspect) to be rejected")
	}
}

func TestParsePageImageMetaModernAttributesAndIconAlt(t *testing.T) {
	rawHTML := `<!doctype html>
<html>
<head>
  <title>フレン・E・ルスタリオ</title>
  <link rel="image_src" href="/images/link-portrait.png">
</head>
<body>
  <img src="data:image/gif;base64,R0lGODlhAQABAAAAACw=" data-original="/images/lazy-stand.png" alt="フレン・E・ルスタリオ 立ち絵">
  <img src="/images/small.jpg" srcset="/images/ch-200.jpg 200w, /images/ch-900.jpg 900w, /images/ch-400.jpg 400w" alt="Furen channel icon">
  <img data-lazy-src="/images/lazy-fallback.webp" alt="profile icon">
  <img src="/images/app-icon.png" alt="Site Icon">
  <img src="/images/bare-icon.png" alt="icon">
</body>
</html>`

	meta := ParsePageImageMeta("https://vtuber.example.jp/furen", "https://vtuber.example.jp/furen", rawHTML)
	urls := make([]string, 0, len(meta.Images))
	for _, img := range meta.Images {
		urls = append(urls, img.URL)
	}
	want := []string{
		"https://vtuber.example.jp/images/link-portrait.png",
		"https://vtuber.example.jp/images/lazy-stand.png",
		"https://vtuber.example.jp/images/ch-900.jpg",
		"https://vtuber.example.jp/images/lazy-fallback.webp",
	}
	if len(urls) != len(want) {
		t.Fatalf("got %d images %v, want %v", len(urls), urls, want)
	}
	for i := range want {
		if urls[i] != want[i] {
			t.Fatalf("image[%d] = %q, want %q (all=%v)", i, urls[i], want[i], urls)
		}
	}
}

func TestFetchPageImageMetaReadsBeyond256KiB(t *testing.T) {
	// Pad > 300 KiB of inline script before og:image / img to verify 1 MiB cap.
	padding := strings.Repeat("x", 320<<10)
	htmlDoc := "<!doctype html><html><head><title>Large SPA</title><script>var pad='" + padding + "';</script>" +
		`<meta property="og:image" content="https://yt3.googleusercontent.com/furen=s900.jpg"></head><body></body></html>`

	client := &http.Client{Transport: imageTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(htmlDoc)),
			Request:    r,
		}, nil
	})}
	meta, err := FetchPageImageMeta(context.Background(), client, "http://93.184.216.34/channel", "test-UA")
	if err != nil {
		t.Fatalf("FetchPageImageMeta: %v", err)
	}
	if len(meta.Images) != 1 || meta.Images[0].URL != "https://yt3.googleusercontent.com/furen=s900.jpg" {
		t.Fatalf("expected image beyond 256 KiB to be extracted, got %+v", meta.Images)
	}
}

func TestParsePageImageMetaSrcsetCommasAndAttributeFallback(t *testing.T) {
	rawHTML := `<!doctype html>
<html>
<body>
  <img srcset="https://cdn.example.com/c_fill,w_400/portrait.jpg 400w, https://cdn.example.com/c_fill,w_900/portrait.jpg 900w" alt="VTuber portrait">
  <img srcset="/img/default_avatar.png 1200w, /img/usable-600.jpg 600w" src="/img/fallback.jpg" alt="artist photo">
</body>
</html>`
	meta := ParsePageImageMeta("https://example.com/artist", "https://example.com/artist", rawHTML)
	if len(meta.Images) != 2 {
		t.Fatalf("expected 2 images, got %+v", meta.Images)
	}
	if meta.Images[0].URL != "https://cdn.example.com/c_fill,w_900/portrait.jpg" {
		t.Fatalf("comma srcset parsed wrong: %q", meta.Images[0].URL)
	}
	if meta.Images[1].URL != "https://example.com/img/usable-600.jpg" {
		t.Fatalf("expected fallback from junk 1200w to usable 600w, got %q", meta.Images[1].URL)
	}
}
