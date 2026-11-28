package dailydiscovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/appmeta"
	"github.com/lux032/032music-server/internal/netfetch"
	"github.com/lux032/032music-server/internal/sourcegate"
	"github.com/lux032/032music-server/internal/storage"
)

// FeedRelease is a single parsed release entry from a MusicButler RSS/Atom feed.
type FeedRelease struct {
	ExternalID  string
	Artist      string
	Title       string
	ReleaseType string
	ReleaseDate string // YYYY-MM-DD
	CoverURL    string
	ListenLinks []storage.DailyDiscoveryListenLink
}

// MusicButlerClient fetches and parses a private MusicButler RSS/Atom feed.
// All errors are strictly redacted so the private feed URL and UUID never leak.
type MusicButlerClient struct {
	HTTP            *http.Client
	Gate            *sourcegate.Gate
	UserAgent       string
	AllowPrivateURL bool // only true in unit tests / isolated E2E harness
}

func NewMusicButlerClient(gate *sourcegate.Gate) *MusicButlerClient {
	return &MusicButlerClient{
		HTTP:      netfetch.NewPublicClient(20 * time.Second),
		Gate:      gate,
		UserAgent: "032-Music-Server/dev (" + appmeta.RepoURL + ")",
	}
}

var (
	reUUID         = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	reFeedURL      = regexp.MustCompile(`(?i)https?://[^\s"'<>]+/feeds/[^\s"'<>]+`)
	reHTMLAnchor   = regexp.MustCompile(`(?is)<a\b[^>]*href\s*=\s*["']([^"']+)["'][^>]*>(.*?)</a>`)
	reHTMLImgSrc   = regexp.MustCompile(`(?is)<img\b[^>]*src\s*=\s*["']([^"']+)["'][^>]*>`)
	rePlainURL     = regexp.MustCompile(`https?://[^\s"'<>()]+`)
	reISODate      = regexp.MustCompile(`\b(20\d{2}-\d{2}-\d{2})\b`)
	reTitleSuffix  = regexp.MustCompile(`(?i)\s*[\(\[（【]\s*(single|ep|mini[- ]?album|album)\s*[\)\]）】]\s*$`)
	reTitleDashTag = regexp.MustCompile(`(?i)\s*-\s*(single|ep)\s*$`)
	reAnyTag       = regexp.MustCompile(`(?s)<[^>]+>`)
	reSplitByWord  = regexp.MustCompile(`(?i)\s+by\s+`)
)

// RedactFeedSecret strips feed URLs and UUID tokens from any message/error text.
func RedactFeedSecret(raw, feedURL string) string {
	s := raw
	if trimmed := strings.TrimSpace(feedURL); trimmed != "" {
		s = strings.ReplaceAll(s, trimmed, "[redacted-feed-url]")
		s = strings.ReplaceAll(s, strings.TrimRight(trimmed, "/"), "[redacted-feed-url]")
	}
	s = reFeedURL.ReplaceAllString(s, "[redacted-feed-url]")
	s = reUUID.ReplaceAllString(s, "[redacted-id]")
	return s
}

func (c *MusicButlerClient) Fetch(ctx context.Context, feedURL string) ([]FeedRelease, error) {
	rawURL := strings.TrimSpace(feedURL)
	if rawURL == "" {
		return nil, errors.New("未配置 MusicButler Feed 地址")
	}
	origURL, parseErr := url.Parse(rawURL)
	if parseErr != nil || (origURL.Scheme != "http" && origURL.Scheme != "https") || origURL.Hostname() == "" || origURL.User != nil {
		return nil, errors.New("MusicButler Feed 地址格式无效")
	}
	if !c.AllowPrivateURL {
		if err := netfetch.ValidatePublicURL(ctx, rawURL); err != nil {
			return nil, errors.New("MusicButler Feed 地址不安全或非公网地址")
		}
	}
	if c.Gate != nil {
		if err := c.Gate.Wait(ctx, "musicbutler"); err != nil {
			return nil, fmt.Errorf("MusicButler 请求受限流冷却：%w", err)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("MusicButler Feed 请求构建失败")
	}
	ua := c.UserAgent
	if ua == "" {
		ua = "032-Music-Server/dev (" + appmeta.RepoURL + ")"
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml;q=0.9, */*;q=0.1")

	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = netfetch.NewPublicClient(20 * time.Second)
	}
	clientCopy := *httpClient
	clientCopy.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		// Never leak private feed path via Referer or cross-origin redirects.
		r.Header.Del("Referer")
		if len(via) >= 6 {
			return errors.New("MusicButler 重定向次数过多")
		}
		if !strings.EqualFold(r.URL.Scheme, origURL.Scheme) || !strings.EqualFold(r.URL.Host, origURL.Host) {
			return errors.New("MusicButler 拒绝跨源重定向")
		}
		if !c.AllowPrivateURL {
			if err := netfetch.ValidatePublicURL(r.Context(), r.URL.String()); err != nil {
				return errors.New("MusicButler 重定向目标不安全")
			}
		}
		return nil
	}

	resp, err := clientCopy.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("MusicButler Feed 拉取失败（网络不可达或超时）")
	}
	defer resp.Body.Close()

	if sourcegate.IsRateLimitResponse("musicbutler", resp.StatusCode, resp.Header) {
		d := sourcegate.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		if c.Gate != nil {
			c.Gate.Block("musicbutler", time.Now().Add(d))
		}
		return nil, fmt.Errorf("MusicButler Feed 触发限流（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("MusicButler Feed 返回 HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		return nil, errors.New("MusicButler Feed 读取失败")
	}
	if len(body) > 4<<20 {
		return nil, errors.New("MusicButler Feed 体积超过 4 MiB 限制")
	}
	items, err := ParseMusicButlerFeed(body)
	if err != nil {
		return nil, errors.New("MusicButler Feed XML 解析失败：" + RedactFeedSecret(err.Error(), rawURL))
	}
	// Strip any accidentally echoed private feed URL/UUID from response-derived fields.
	feedUUIDs := reUUID.FindAllString(strings.ToLower(rawURL), -1)
	containsSecret := func(v string) bool {
		lv := strings.ToLower(v)
		if strings.Contains(lv, "/users/feeds/") || strings.Contains(lv, strings.ToLower(strings.TrimRight(rawURL, "/"))) {
			return true
		}
		for _, id := range feedUUIDs {
			if id != "" && strings.Contains(lv, id) {
				return true
			}
		}
		return false
	}
	for i := range items {
		if containsSecret(items[i].CoverURL) {
			items[i].CoverURL = ""
		}
		filtered := items[i].ListenLinks[:0]
		for _, l := range items[i].ListenLinks {
			if !containsSecret(l.URL) {
				filtered = append(filtered, l)
			}
		}
		items[i].ListenLinks = filtered
	}
	return items, nil
}

type rssFeedXML struct {
	Channel struct {
		Items []rssItemXML `xml:"item"`
	} `xml:"channel"`
}

type rssItemXML struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	GUID        string `xml:"guid"`
	PubDate     string `xml:"pubDate"`
	Author      string `xml:"author"`
	Creator     string `xml:"http://purl.org/dc/elements/1.1/ creator"`
	Description string `xml:"description"`
	Content     string `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
	Categories  []string `xml:"category"`
	Enclosure   struct {
		URL  string `xml:"url,attr"`
		Type string `xml:"type,attr"`
	} `xml:"enclosure"`
	MediaThumb struct {
		URL string `xml:"url,attr"`
	} `xml:"http://search.yahoo.com/mrss/ thumbnail"`
	MediaContent struct {
		URL string `xml:"url,attr"`
	} `xml:"http://search.yahoo.com/mrss/ content"`
}

type atomFeedXML struct {
	XMLName xml.Name       `xml:"feed"`
	Entries []atomEntryXML `xml:"entry"`
}

type atomEntryXML struct {
	ID        string `xml:"id"`
	Title     string `xml:"title"`
	Published string `xml:"published"`
	Updated   string `xml:"updated"`
	Author    struct {
		Name string `xml:"name"`
	} `xml:"author"`
	Links []struct {
		Href string `xml:"href,attr"`
		Rel  string `xml:"rel,attr"`
		Type string `xml:"type,attr"`
	} `xml:"link"`
	Summary    string   `xml:"summary"`
	Content    string   `xml:"content"`
	Categories []struct {
		Term string `xml:"term,attr"`
	} `xml:"category"`
}

// ParseMusicButlerFeed parses either RSS 2.0 or Atom 1.0 feed bytes.
func ParseMusicButlerFeed(data []byte) ([]FeedRelease, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("empty feed body")
	}
	// Detect Atom vs RSS by root element name.
	var root struct {
		XMLName xml.Name
	}
	if err := xml.Unmarshal(trimmed, &root); err != nil {
		return nil, err
	}
	switch strings.ToLower(root.XMLName.Local) {
	case "feed":
		var atom atomFeedXML
		if err := xml.Unmarshal(trimmed, &atom); err != nil {
			return nil, err
		}
		out := make([]FeedRelease, 0, len(atom.Entries))
		for _, e := range atom.Entries {
			var linkURL, imgURL string
			var extraLinks []string
			for _, l := range e.Links {
				href := strings.TrimSpace(l.Href)
				if href == "" {
					continue
				}
				if strings.HasPrefix(strings.ToLower(l.Type), "image/") {
					if imgURL == "" {
						imgURL = href
					}
					continue
				}
				if linkURL == "" && (l.Rel == "" || l.Rel == "alternate") {
					linkURL = href
				}
				extraLinks = append(extraLinks, href)
			}
			var cats []string
			for _, cat := range e.Categories {
				if t := strings.TrimSpace(cat.Term); t != "" {
					cats = append(cats, t)
				}
			}
			dateRaw := strings.TrimSpace(e.Published)
			if dateRaw == "" {
				dateRaw = strings.TrimSpace(e.Updated)
			}
			rel, ok := normalizeFeedItem(
				e.ID, e.Title, e.Author.Name, linkURL, dateRaw,
				e.Summary+"\n"+e.Content, imgURL, cats, extraLinks,
			)
			if ok {
				out = append(out, rel)
			}
		}
		return out, nil
	case "rss", "rdf":
		var rss rssFeedXML
		if err := xml.Unmarshal(trimmed, &rss); err != nil {
			return nil, err
		}
		out := make([]FeedRelease, 0, len(rss.Channel.Items))
		for _, it := range rss.Channel.Items {
			author := strings.TrimSpace(it.Author)
			if author == "" {
				author = strings.TrimSpace(it.Creator)
			}
			imgURL := ""
			if strings.HasPrefix(strings.ToLower(it.Enclosure.Type), "image/") {
				imgURL = strings.TrimSpace(it.Enclosure.URL)
			}
			if imgURL == "" {
				imgURL = strings.TrimSpace(it.MediaThumb.URL)
			}
			if imgURL == "" {
				imgURL = strings.TrimSpace(it.MediaContent.URL)
			}
			extID := strings.TrimSpace(it.GUID)
			if extID == "" {
				extID = strings.TrimSpace(it.Link)
			}
			rel, ok := normalizeFeedItem(
				extID, it.Title, author, it.Link, it.PubDate,
				it.Description+"\n"+it.Content, imgURL, it.Categories, nil,
			)
			if ok {
				out = append(out, rel)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unexpected feed root element <%s>", root.XMLName.Local)
	}
}

func normalizeFeedItem(
	extID, rawTitle, rawAuthor, rawLink, rawDate, rawHTML, coverURL string,
	categories, extraURLs []string,
) (FeedRelease, bool) {
	titleLine := strings.TrimSpace(html.UnescapeString(rawTitle))
	if titleLine == "" {
		return FeedRelease{}, false
	}

	relType := detectReleaseTypeFromHints(titleLine, categories, rawHTML)
	cleanedTitle := stripReleaseTypeSuffix(titleLine)
	artist, title := splitArtistTitle(cleanedTitle, strings.TrimSpace(html.UnescapeString(rawAuthor)))
	if artist == "" || title == "" {
		return FeedRelease{}, false
	}
	title = stripReleaseTypeSuffix(title)

	// Extract release date: prefer explicit valid YYYY-MM-DD in HTML description, fallback to pubDate.
	relDate := ""
	plainDesc := html.UnescapeString(reAnyTag.ReplaceAllString(rawHTML, " "))
	if m := reISODate.FindStringSubmatch(plainDesc); len(m) > 1 && isValidISODate(m[1]) {
		relDate = m[1]
	}
	if relDate == "" {
		relDate = parseFeedDate(rawDate)
	}

	// Cover image: prefer enclosure/media, fallback to <img> in description.
	coverURL = strings.TrimSpace(coverURL)
	if coverURL == "" {
		if m := reHTMLImgSrc.FindStringSubmatch(rawHTML); len(m) > 1 {
			coverURL = strings.TrimSpace(html.UnescapeString(m[1]))
		}
	}
	if !safeHTTPURL(coverURL) {
		coverURL = ""
	}

	// Collect streaming listen links in priority order: Apple Music, Spotify, YouTube Music, then others.
	links := extractListenLinks(rawHTML, rawLink, extraURLs)

	// Hash opaque external IDs so feed GUIDs/links can never carry raw feed credentials into DB/JSON.
	if trimmedExt := strings.TrimSpace(extID); trimmedExt != "" {
		sum := sha256.Sum256([]byte(trimmedExt))
		extID = "mbfeed:" + hex.EncodeToString(sum[:12])
	} else {
		extID = "mbfeed:" + storage.NormalizeDailyDiscoveryKey(artist) + "::" + storage.NormalizeDailyDiscoveryKey(title)
	}

	return FeedRelease{
		ExternalID:  extID,
		Artist:      artist,
		Title:       title,
		ReleaseType: relType,
		ReleaseDate: relDate,
		CoverURL:    coverURL,
		ListenLinks: links,
	}, true
}

func detectReleaseTypeFromHints(title string, categories []string, rawHTML string) string {
	for _, cat := range categories {
		if t := classifyReleaseTypeWord(cat); t != "" {
			return t
		}
	}
	if m := reTitleSuffix.FindStringSubmatch(title); len(m) > 1 {
		if t := classifyReleaseTypeWord(m[1]); t != "" {
			return t
		}
	}
	if m := reTitleDashTag.FindStringSubmatch(title); len(m) > 1 {
		if t := classifyReleaseTypeWord(m[1]); t != "" {
			return t
		}
	}
	plain := strings.ToLower(reAnyTag.ReplaceAllString(rawHTML, " "))
	switch {
	case strings.Contains(plain, "type: single") || strings.Contains(plain, "(single)") || strings.Contains(plain, " single "):
		return "Single"
	case strings.Contains(plain, "type: ep") || strings.Contains(plain, "(ep)") || strings.Contains(plain, " mini album") || strings.Contains(plain, " mini-album"):
		return "EP"
	case strings.Contains(plain, "type: album") || strings.Contains(plain, "(album)") || strings.Contains(plain, " album "):
		return "Album"
	default:
		return "Release"
	}
}

func classifyReleaseTypeWord(word string) string {
	switch strings.ToLower(strings.TrimSpace(word)) {
	case "single", "singles":
		return "Single"
	case "ep", "mini album", "mini-album", "minialbum":
		return "EP"
	case "album", "albums", "lp":
		return "Album"
	default:
		return ""
	}
}

func stripReleaseTypeSuffix(s string) string {
	s = strings.TrimSpace(s)
	s = reTitleSuffix.ReplaceAllString(s, "")
	s = reTitleDashTag.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func splitArtistTitle(line, author string) (string, string) {
	for _, sep := range []string{" — ", " – ", " - ", " ― "} {
		if idx := strings.Index(line, sep); idx > 0 {
			a := strings.TrimSpace(line[:idx])
			t := strings.TrimSpace(line[idx+len(sep):])
			if a != "" && t != "" {
				return a, t
			}
		}
	}
	if author != "" {
		return author, line
	}
	if idx := strings.Index(line, ": "); idx > 0 {
		a := strings.TrimSpace(line[:idx])
		t := strings.TrimSpace(line[idx+2:])
		if a != "" && t != "" {
			return a, t
		}
	}
	if locs := reSplitByWord.FindAllStringIndex(line, -1); len(locs) > 0 {
		last := locs[len(locs)-1]
		t := strings.TrimSpace(line[:last[0]])
		a := strings.TrimSpace(line[last[1]:])
		if a != "" && t != "" {
			return a, t
		}
	}
	return "", line
}

func isValidISODate(s string) bool {
	if len(s) != 10 {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func parseFeedDate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if m := reISODate.FindStringSubmatch(s); len(m) > 1 && isValidISODate(m[1]) {
		return m[1]
	}
	layouts := []string{
		time.RFC1123Z,
		time.RFC1123,
		time.RFC822Z,
		time.RFC822,
		time.RFC3339,
		"Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, 2 Jan 2006 15:04:05 MST",
		"2006-01-02 15:04:05",
		"Jan 2, 2006",
		"January 2, 2006",
	}
	for _, layout := range layouts {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC().Format("2006-01-02")
		}
	}
	return ""
}

func extractListenLinks(rawHTML, primaryLink string, extraURLs []string) []storage.DailyDiscoveryListenLink {
	type cand struct {
		label string
		url   string
		rank  int
	}
	seen := map[string]bool{}
	var cands []cand
	add := func(rawURL, anchorText string) {
		u := strings.TrimSpace(html.UnescapeString(rawURL))
		u = strings.TrimRight(u, ".,;)")
		if !safeHTTPURL(u) || seen[u] {
			return
		}
		// Never store private MusicButler feed URLs as listen links.
		if strings.Contains(strings.ToLower(u), "/users/feeds/") {
			return
		}
		label, rank := classifyListenLink(u, anchorText)
		if label == "" {
			return
		}
		seen[u] = true
		cands = append(cands, cand{label: label, url: u, rank: rank})
	}
	for _, m := range reHTMLAnchor.FindAllStringSubmatch(rawHTML, 24) {
		if len(m) >= 3 {
			text := strings.TrimSpace(html.UnescapeString(reAnyTag.ReplaceAllString(m[2], "")))
			add(m[1], text)
		}
	}
	for _, m := range rePlainURL.FindAllString(rawHTML, 24) {
		add(m, "")
	}
	if primaryLink != "" {
		add(primaryLink, "")
	}
	for _, u := range extraURLs {
		add(u, "")
	}
	// Stable sort by rank (Apple Music -> Spotify -> YouTube Music -> others), deduplicate by label keeping first.
	for i := 0; i < len(cands); i++ {
		for j := i + 1; j < len(cands); j++ {
			if cands[j].rank < cands[i].rank {
				cands[i], cands[j] = cands[j], cands[i]
			}
		}
	}
	out := make([]storage.DailyDiscoveryListenLink, 0, len(cands))
	seenLabel := map[string]bool{}
	for _, c := range cands {
		if seenLabel[c.label] {
			continue
		}
		seenLabel[c.label] = true
		out = append(out, storage.DailyDiscoveryListenLink{Label: c.label, URL: c.url})
		if len(out) >= 4 {
			break
		}
	}
	return out
}

func classifyListenLink(rawURL, anchorText string) (string, int) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return "", 99
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "music.apple.com" || host == "itunes.apple.com" || host == "geo.music.apple.com":
		return "Apple Music", 1
	case host == "open.spotify.com" || host == "play.spotify.com":
		return "Spotify", 2
	case host == "music.youtube.com":
		return "YouTube Music", 3
	case host == "www.youtube.com" || host == "youtube.com" || host == "m.youtube.com" || host == "youtu.be":
		return "YouTube", 4
	case host == "www.musicbutler.io" || host == "musicbutler.io":
		return "MusicButler", 5
	case host == "ototoy.jp" || host == "www.ototoy.jp":
		return "OTOTOY", 6
	case host == "mora.jp" || host == "www.mora.jp":
		return "mora", 7
	case host == "bandcamp.com" || strings.HasSuffix(host, ".bandcamp.com"):
		return "Bandcamp", 8
	case host == "tidal.com" || host == "listen.tidal.com":
		return "TIDAL", 9
	case host == "www.deezer.com" || host == "deezer.com":
		return "Deezer", 10
	case host == "soundcloud.com" || host == "m.soundcloud.com":
		return "SoundCloud", 11
	default:
		// Strictly reject unapproved / lookalike hostnames.
		return "", 99
	}
}

func safeHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil
}
