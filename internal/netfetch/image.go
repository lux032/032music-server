package netfetch

import (
	"context"
	"errors"
	"fmt"
	"github.com/lux032/032music-server/internal/sourcegate"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Image struct {
	Data      []byte
	MIME, Ext string
}

var (
	ErrNotFound           = errors.New("image not found")
	ErrBlockedDestination = errors.New("destination address is not public")
)

func rejectNonPublic(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	return rejectIP(host)
}

var nonPublicPrefixes = func() []netip.Prefix {
	out := []netip.Prefix{}
	for _, raw := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4", "::/96", "::ffff:0:0/96", "64:ff9b::/96", "2002::/16", "fc00::/7", "fe80::/10", "ff00::/8"} {
		out = append(out, netip.MustParsePrefix(raw))
	}
	return out
}()

func rejectIP(host string) error {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: invalid address", ErrBlockedDestination)
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(ip) {
			return fmt.Errorf("%w: address is not public", ErrBlockedDestination)
		}
	}
	return nil
}
func NewPublicClient(timeout time.Duration) *http.Client {
	c, _ := NewPublicClientWithProxy("", timeout)
	return c
}

// NewPublicClientWithProxy constructs an SSRF-safe public HTTP client that
// enforces non-public IP checks on direct dials while honoring an optional
// administrator-configured proxy URL (falling back to HTTP(S)_PROXY env).
func NewPublicClientWithProxy(proxyURL string, timeout time.Duration) (*http.Client, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	// Direct connections check the actual destination IP. An explicitly configured
	// proxy may itself be private; proxied requests rely on URL/DNS validation at
	// the request and every redirect, and on the administrator's trusted proxy.
	t.Proxy = http.ProxyFromEnvironment
	if raw := proxyURL; raw != "" {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") {
			return nil, errors.New("invalid proxy URL")
		}
		t.Proxy = http.ProxyURL(u)
	}
	direct := (&net.Dialer{Timeout: 30 * time.Second, Control: rejectNonPublic}).DialContext
	proxy := (&net.Dialer{Timeout: 30 * time.Second}).DialContext
	type proxyKey struct{}
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if yes, _ := ctx.Value(proxyKey{}).(bool); yes {
			return proxy(ctx, network, address)
		}
		return direct(ctx, network, address)
	}
	return &http.Client{Timeout: timeout, Transport: &publicTransport{transport: t, proxyKey: proxyKey{}}}, nil
}

// Reuse the default image connection pool across callers with nil Transport.
var defaultPublicTransport = sync.OnceValue(func() http.RoundTripper {
	return NewPublicClient(0).Transport
})

type publicTransport struct {
	transport *http.Transport
	proxyKey  any
}

func (t *publicTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	p, e := t.transport.Proxy(r)
	if e != nil {
		return nil, e
	}
	if p != nil {
		r = r.Clone(context.WithValue(r.Context(), t.proxyKey, true))
	}
	return t.transport.RoundTrip(r)
}

// ImageRateLimitError preserves the HTTP response status for legacy callers.
type ImageRateLimitError struct {
	*sourcegate.CooldownError
	StatusCode int
}

// ValidateURLNotLiteralPrivate checks URL syntax (http/https, host present,
// no embedded credentials) and rejects literal non-public IP addresses or
// localhost hostnames without performing a DNS lookup.
func ValidateURLNotLiteralPrivate(raw string) error {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return fmt.Errorf("%w: invalid URL", ErrBlockedDestination)
	}
	host := u.Hostname()
	if host == "localhost" || host == "localhost." {
		return fmt.Errorf("%w: localhost is not public", ErrBlockedDestination)
	}
	if _, e = netip.ParseAddr(host); e == nil {
		return rejectIP(host)
	}
	return nil
}

func ValidatePublicURL(ctx context.Context, raw string) error {
	if e := ValidateURLNotLiteralPrivate(raw); e != nil {
		return e
	}
	u, _ := url.Parse(raw)
	if _, e := netip.ParseAddr(u.Hostname()); e == nil {
		return rejectIP(u.Hostname())
	}
	ips, e := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
	if e != nil {
		return errors.New("resolve image host failed")
	}
	if len(ips) == 0 {
		return errors.New("image host has no address")
	}
	for _, ip := range ips {
		if e = rejectIP(ip.IP.String()); e != nil {
			return e
		}
	}
	return nil
}
// DefaultImageAccept prefers raster formats supported by the local decoder
// (WebP/JPEG/PNG/GIF) so content-negotiating CDNs avoid serving unsupported AVIF.
const DefaultImageAccept = "image/webp,image/jpeg,image/png,image/gif;q=0.8,*/*;q=0.5"

// DownloadOptions configures optional non-sensitive HTTP request headers for
// public image fetches.
type DownloadOptions struct {
	Referer string
	Accept  string
}

// OriginReferer extracts a sanitized origin-only Referer ("scheme://host/")
// from a public http(s) page URL, omitting paths, queries, fragments, and
// rejecting literal non-public/localhost or credential-bearing URLs.
func OriginReferer(rawPageURL string) string {
	trimmed := strings.TrimSpace(rawPageURL)
	if trimmed == "" || ValidateURLNotLiteralPrivate(trimmed) != nil {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/"
}

func DownloadImage(ctx context.Context, client *http.Client, gate *sourcegate.Gate, source, raw, ua string) (Image, error) {
	return DownloadImageWithOptions(ctx, client, gate, source, raw, ua, DownloadOptions{
		Accept: DefaultImageAccept,
	})
}

func DownloadImageWithOptions(ctx context.Context, client *http.Client, gate *sourcegate.Gate, source, raw, ua string, opts DownloadOptions) (Image, error) {
	var zero Image
	if e := ValidatePublicURL(ctx, raw); e != nil {
		return zero, e
	}
	if gate != nil {
		if e := gate.Wait(ctx, source); e != nil {
			return zero, e
		}
	}
	req, e := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if e != nil {
		return zero, errors.New("invalid image request")
	}
	req.Header.Set("User-Agent", ua)
	accept := strings.TrimSpace(opts.Accept)
	if accept == "" {
		accept = DefaultImageAccept
	}
	req.Header.Set("Accept", accept)
	originRef := OriginReferer(opts.Referer)
	if originRef != "" {
		req.Header.Set("Referer", originRef)
	}
	c := *client
	if c.Transport == nil {
		c.Transport = defaultPublicTransport()
	}
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if err := ValidatePublicURL(r.Context(), r.URL.String()); err != nil {
			return err
		}
		// Never let Go's default redirect logic populate Referer with the
		// previous image URL (which may include paths/query tokens).
		if originRef != "" {
			r.Header.Set("Referer", originRef)
		} else {
			r.Header.Del("Referer")
		}
		return nil
	}
	res, e := c.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, errors.New("image request failed")
	}
	defer res.Body.Close()
	if sourcegate.IsRateLimitResponse(source, res.StatusCode, res.Header) {
		d := sourcegate.ParseRetryAfter(res.Header.Get("Retry-After"), time.Now())
		if gate != nil {
			gate.Block(source, time.Now().Add(d))
		}
		return zero, &ImageRateLimitError{CooldownError: &sourcegate.CooldownError{Source: source, RetryAfter: d}, StatusCode: res.StatusCode}
	}
	if res.StatusCode == 404 {
		return zero, ErrNotFound
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return zero, fmt.Errorf("image returned HTTP %d", res.StatusCode)
	}
	data, e := io.ReadAll(io.LimitReader(res.Body, (10<<20)+1))
	if e != nil {
		return zero, errors.New("read image failed")
	}
	if len(data) == 0 || len(data) > 10<<20 {
		return zero, errors.New("image is empty or exceeds 10 MiB")
	}
	mime := http.DetectContentType(data)
	ext := map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}[mime]
	if ext == "" {
		return zero, errors.New("unsupported image type")
	}
	return Image{data, mime, ext}, nil
}
func WriteCacheFile(directory, name string, data []byte) (string, error) {
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return "", err
	}
	cachePath := filepath.Join(directory, name)
	if _, statErr := os.Stat(cachePath); statErr == nil {
		return cachePath, nil
	}
	temporary, err := os.CreateTemp(directory, "download-*")
	if err != nil {
		return "", err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err = temporary.Write(data); err == nil {
		err = temporary.Chmod(0o640)
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	return cachePath, os.Rename(temporaryPath, cachePath)
}

func (e *ImageRateLimitError) Unwrap() error { return e.CooldownError }
