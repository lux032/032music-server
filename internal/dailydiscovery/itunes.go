package dailydiscovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/appmeta"
	"github.com/lux032/032music-server/internal/netfetch"
	"github.com/lux032/032music-server/internal/sourcegate"
	"github.com/lux032/032music-server/internal/storage"
)

const DefaultITunesBaseURL = "https://itunes.apple.com"

// CatalogRelease represents a verified real release from the iTunes / Apple Music JP catalog.
type CatalogRelease struct {
	CollectionID int64
	ArtistID     int64
	Artist       string
	Title        string
	ReleaseType  string // Single, EP, Album
	ReleaseDate  string // YYYY-MM-DD
	TrackCount   int
	CoverURL     string
	StoreURL     string
	Tracks       []string
}

// ITunesClient queries Apple's public iTunes Search & Lookup API (country=jp) for
// authoritative release discovery and album tracklist verification.
type ITunesClient struct {
	HTTP      *http.Client
	Gate      *sourcegate.Gate
	BaseURL   string
	Country   string
	UserAgent string
}

func NewITunesClient(gate *sourcegate.Gate) *ITunesClient {
	return &ITunesClient{
		HTTP:      netfetch.NewPublicClient(20 * time.Second),
		Gate:      gate,
		BaseURL:   DefaultITunesBaseURL,
		Country:   "jp",
		UserAgent: "032-Music-Server/dev (" + appmeta.RepoURL + ")",
	}
}

type itunesResponse struct {
	ResultCount int            `json:"resultCount"`
	Results     []itunesResult `json:"results"`
}

type itunesResult struct {
	WrapperType       string `json:"wrapperType"`
	Kind              string `json:"kind"`
	ArtistID          int64  `json:"artistId"`
	CollectionID      int64  `json:"collectionId"`
	ArtistName        string `json:"artistName"`
	CollectionName    string `json:"collectionName"`
	TrackName         string `json:"trackName"`
	ReleaseDate       string `json:"releaseDate"`
	TrackCount        int    `json:"trackCount"`
	TrackNumber       int    `json:"trackNumber"`
	DiscNumber        int    `json:"discNumber"`
	ArtworkURL100     string `json:"artworkUrl100"`
	CollectionViewURL string `json:"collectionViewUrl"`
	ArtistLinkURL     string `json:"artistLinkUrl"`
}

func (c *ITunesClient) country() string {
	if strings.TrimSpace(c.Country) == "" {
		return "jp"
	}
	return strings.TrimSpace(c.Country)
}

func (c *ITunesClient) baseURL() string {
	b := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if b == "" {
		return DefaultITunesBaseURL
	}
	return b
}

func (c *ITunesClient) get(ctx context.Context, path string, q url.Values, target any) error {
	if c.Gate != nil {
		if err := c.Gate.Wait(ctx, "itunes"); err != nil {
			return err
		}
	}
	fullURL := c.baseURL() + path + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return err
	}
	ua := c.UserAgent
	if ua == "" {
		ua = "032-Music-Server/dev (" + appmeta.RepoURL + ")"
	}
	req.Header.Set("User-Agent", ua)
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = netfetch.NewPublicClient(20 * time.Second)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if sourcegate.IsRateLimitResponse("itunes", resp.StatusCode, resp.Header) || resp.StatusCode == http.StatusForbidden {
		d := sourcegate.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		if c.Gate != nil {
			c.Gate.Block("itunes", time.Now().Add(d))
		}
		return fmt.Errorf("iTunes API limited (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("iTunes API HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("decode iTunes response: %w", err)
	}
	return nil
}

// ArtistReleases looks up an artist (matching any name in candidateNames) on iTunes JP
// and returns verified releases sorted newest-first.
func (c *ITunesClient) ArtistReleases(ctx context.Context, candidateNames []string, limit int) ([]CatalogRelease, error) {
	if limit <= 0 {
		limit = 25
	}
	normSet := map[string]bool{}
	primaryQuery := ""
	for _, n := range candidateNames {
		trimmed := strings.TrimSpace(n)
		if trimmed == "" {
			continue
		}
		if primaryQuery == "" {
			primaryQuery = trimmed
		}
		if k := storage.NormalizeDailyDiscoveryKey(trimmed); k != "" {
			normSet[k] = true
		}
	}
	if primaryQuery == "" {
		return nil, errors.New("empty artist name")
	}

	// Step 1: Resolve exact artistId via musicArtist search.
	var artistID int64
	for _, queryName := range candidateNames {
		queryName = strings.TrimSpace(queryName)
		if queryName == "" {
			continue
		}
		q := url.Values{
			"term":    {queryName},
			"country": {c.country()},
			"lang":    {"ja_jp"},
			"media":   {"music"},
			"entity":  {"musicArtist"},
			"limit":   {"10"},
		}
		var res itunesResponse
		if err := c.get(ctx, "/search", q, &res); err != nil {
			return nil, err
		}
		for _, r := range res.Results {
			if r.ArtistID <= 0 {
				continue
			}
			if artistNameMatches(r.ArtistName, normSet) {
				artistID = r.ArtistID
				break
			}
		}
		if artistID > 0 {
			break
		}
	}

	var rawCollections []itunesResult
	if artistID > 0 {
		// Step 2: Authoritative lookup by artistId.
		q := url.Values{
			"id":      {strconv.FormatInt(artistID, 10)},
			"country": {c.country()},
			"lang":    {"ja_jp"},
			"entity":  {"album"},
			"limit":   {strconv.Itoa(limit)},
		}
		var res itunesResponse
		if err := c.get(ctx, "/lookup", q, &res); err != nil {
			return nil, err
		}
		for _, r := range res.Results {
			if r.WrapperType == "collection" {
				rawCollections = append(rawCollections, r)
			}
		}
	} else {
		// Fallback: album search with strict artist verification.
		q := url.Values{
			"term":    {primaryQuery},
			"country": {c.country()},
			"lang":    {"ja_jp"},
			"media":   {"music"},
			"entity":  {"album"},
			"limit":   {strconv.Itoa(limit)},
		}
		var res itunesResponse
		if err := c.get(ctx, "/search", q, &res); err != nil {
			return nil, err
		}
		for _, r := range res.Results {
			if r.WrapperType == "collection" && artistNameMatches(r.ArtistName, normSet) {
				rawCollections = append(rawCollections, r)
			}
		}
	}

	out := make([]CatalogRelease, 0, len(rawCollections))
	seenCol := map[int64]bool{}
	for _, r := range rawCollections {
		if r.CollectionID <= 0 || seenCol[r.CollectionID] {
			continue
		}
		if !artistNameMatches(r.ArtistName, normSet) && (artistID == 0 || r.ArtistID != artistID) {
			continue
		}
		if isNoisyCompilation(r.ArtistName, r.CollectionName) {
			continue
		}
		seenCol[r.CollectionID] = true
		out = append(out, toCatalogRelease(r))
	}
	// Sort newest release date first.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].ReleaseDate > out[i].ReleaseDate {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out, nil
}

// SearchRelease searches iTunes JP for a specific artist + release title combination
// and returns matching verified releases.
func (c *ITunesClient) SearchRelease(ctx context.Context, artistNames []string, title string) ([]CatalogRelease, error) {
	normArtists := map[string]bool{}
	primaryArtist := ""
	for _, a := range artistNames {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if primaryArtist == "" {
			primaryArtist = a
		}
		if k := storage.NormalizeDailyDiscoveryKey(a); k != "" {
			normArtists[k] = true
		}
	}
	term := strings.TrimSpace(primaryArtist + " " + strings.TrimSpace(title))
	if term == "" {
		return nil, errors.New("empty search term")
	}
	q := url.Values{
		"term":    {term},
		"country": {c.country()},
		"lang":    {"ja_jp"},
		"media":   {"music"},
		"entity":  {"album"},
		"limit":   {"15"},
	}
	var res itunesResponse
	if err := c.get(ctx, "/search", q, &res); err != nil {
		return nil, err
	}
	out := make([]CatalogRelease, 0, len(res.Results))
	for _, r := range res.Results {
		if r.WrapperType != "collection" || r.CollectionID <= 0 {
			continue
		}
		if len(normArtists) > 0 && !artistNameMatches(r.ArtistName, normArtists) {
			continue
		}
		if isNoisyCompilation(r.ArtistName, r.CollectionName) {
			continue
		}
		out = append(out, toCatalogRelease(r))
	}
	return out, nil
}

// CollectionTracks fetches the full song tracklist for an iTunes collectionId.
func (c *ITunesClient) CollectionTracks(ctx context.Context, collectionID int64) ([]string, error) {
	if collectionID <= 0 {
		return nil, errors.New("invalid collection id")
	}
	q := url.Values{
		"id":      {strconv.FormatInt(collectionID, 10)},
		"country": {c.country()},
		"lang":    {"ja_jp"},
		"entity":  {"song"},
		"limit":   {"200"},
	}
	var res itunesResponse
	if err := c.get(ctx, "/lookup", q, &res); err != nil {
		return nil, err
	}
	tracks := make([]string, 0, len(res.Results))
	for _, r := range res.Results {
		if r.WrapperType != "track" || strings.TrimSpace(r.TrackName) == "" {
			continue
		}
		if r.CollectionID > 0 && r.CollectionID != collectionID {
			continue
		}
		if r.Kind != "" && r.Kind != "song" {
			continue
		}
		tracks = append(tracks, strings.TrimSpace(r.TrackName))
	}
	return tracks, nil
}

func toCatalogRelease(r itunesResult) CatalogRelease {
	rawTitle := strings.TrimSpace(r.CollectionName)
	relType := ""
	lower := strings.ToLower(rawTitle)
	switch {
	case strings.HasSuffix(lower, " - single"):
		relType = "Single"
		rawTitle = strings.TrimSpace(rawTitle[:len(rawTitle)-len(" - Single")])
	case strings.HasSuffix(lower, " - ep"):
		relType = "EP"
		rawTitle = strings.TrimSpace(rawTitle[:len(rawTitle)-len(" - EP")])
	default:
		switch {
		case r.TrackCount > 0 && r.TrackCount <= 3:
			relType = "Single"
		case r.TrackCount >= 4 && r.TrackCount <= 6:
			relType = "EP"
		default:
			relType = "Album"
		}
	}
	relDate := ""
	if len(r.ReleaseDate) >= 10 {
		relDate = r.ReleaseDate[:10]
	}
	cover := upgradeITunesArtwork(r.ArtworkURL100)
	if !safeHTTPURL(cover) {
		cover = ""
	}
	storeURL := strings.TrimSpace(r.CollectionViewURL)
	if !safeHTTPURL(storeURL) {
		storeURL = ""
	}
	return CatalogRelease{
		CollectionID: r.CollectionID,
		ArtistID:     r.ArtistID,
		Artist:       strings.TrimSpace(r.ArtistName),
		Title:        rawTitle,
		ReleaseType:  relType,
		ReleaseDate:  relDate,
		TrackCount:   r.TrackCount,
		CoverURL:     cover,
		StoreURL:     storeURL,
	}
}

func upgradeITunesArtwork(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.Replace(s, "/100x100bb.", "/600x600bb.", 1)
	s = strings.Replace(s, "/100x100-", "/600x600-", 1)
	return s
}

var reArtistCreditSplit = regexp.MustCompile(`(?i)(?:\s+(?:feat\.?|ft\.?|featuring)\s+|\s+(?:&|×|x|/)\s+|,\s*|、|・)`)

// splitArtistSegments splits a multi-artist credit string safely on the original UTF-8
// string without using lowercase byte offsets (which can panic on Unicode case folding).
func splitArtistSegments(credit string) []string {
	parts := reArtistCreditSplit.Split(credit, -1)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func artistNameMatches(candidate string, normSet map[string]bool) bool {
	if len(normSet) == 0 {
		return false
	}
	if k := storage.NormalizeDailyDiscoveryKey(candidate); normSet[k] {
		return true
	}
	// Handle collaborations like "A & B", "A, B", "A feat. B", "A × B":
	// require one of the explicitly credited artist segments to match exactly.
	for _, p := range splitArtistSegments(candidate) {
		if k := storage.NormalizeDailyDiscoveryKey(p); k != "" && normSet[k] {
			return true
		}
	}
	return false
}

func isNoisyCompilation(artist, title string) bool {
	la := strings.ToLower(strings.TrimSpace(artist))
	lt := strings.ToLower(strings.TrimSpace(title))
	if la == "various artists" || la == "ヴァリアス・アーティスト" || strings.Contains(la, "karaoke") || strings.Contains(la, "オルゴール") {
		return true
	}
	for _, marker := range []string{"(karaoke", "[karaoke", "カラオケ", "オルゴール", "music box", "tribute to "} {
		if strings.Contains(lt, marker) {
			return true
		}
	}
	return false
}
