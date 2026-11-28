// Package listenbrainz submits listens, now-playing updates, metadata lookups,
// and recording love/unlove feedback to ListenBrainz (or compatible servers).
package listenbrainz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/appmeta"
	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/sourcegate"
)

const (
	DefaultServerURL   = "https://api.listenbrainz.org"
	DefaultLabsBaseURL = "https://labs.api.listenbrainz.org"
	// DefaultSimilarArtistsAlgorithm is the ListenBrainz Labs production similarity dataset.
	DefaultSimilarArtistsAlgorithm = "session_based_days_7500_session_300_contribution_5_threshold_10_limit_100_filter_True_skip_30"
	// MaxImportBatch caps one listen_type=import call well below ListenBrainz's
	// MAX_LISTENS_PER_REQUEST (1000) and MAX_LISTEN_PAYLOAD_SIZE limits.
	MaxImportBatch = 100
)

// NormalizeServerURL validates and canonicalizes a ListenBrainz server URL.
func NormalizeServerURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return DefaultServerURL, nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("ListenBrainz 服务器地址无效：%w", err)
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("ListenBrainz 服务器地址必须以 http:// 或 https:// 开头并包含主机名")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

// APIError is an HTTP or API-level error returned by ListenBrainz.
type APIError struct {
	StatusCode int
	Message    string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("ListenBrainz HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("ListenBrainz HTTP %d", e.StatusCode)
}

func (e *APIError) Temporary() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode == http.StatusRequestTimeout || e.StatusCode >= 500
}

func (e *APIError) AuthorizationBroken() bool {
	return e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusForbidden
}

// Unsupported reports endpoints missing on lightweight ListenBrainz-compatible servers.
func (e *APIError) Unsupported() bool {
	return e.StatusCode == http.StatusNotFound || e.StatusCode == http.StatusMethodNotAllowed || e.StatusCode == http.StatusNotImplemented
}

// Client talks to one ListenBrainz-compatible API server.
type Client struct {
	HTTP        *http.Client
	ServerURL   string
	LabsBaseURL string
	UserAgent   string
	Gate        *sourcegate.Gate
}

func NewClient(serverURL string) *Client {
	normalized, err := NormalizeServerURL(serverURL)
	if err != nil {
		normalized = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	}
	return &Client{
		HTTP:        &http.Client{Timeout: 20 * time.Second},
		ServerURL:   normalized,
		LabsBaseURL: DefaultLabsBaseURL,
		UserAgent:   "032-Music-Server/dev (" + appmeta.RepoURL + ")",
	}
}

func (c *Client) call(ctx context.Context, method, path, token string, payload any, target any) error {
	base, err := NormalizeServerURL(c.ServerURL)
	if err != nil {
		return err
	}
	return c.callURL(ctx, method, base+path, path, token, payload, target)
}

func (c *Client) callURL(ctx context.Context, method, fullURL, label, token string, payload any, target any) error {
	if c.Gate != nil {
		if err := c.Gate.Wait(ctx, "listenbrainz"); err != nil {
			return err
		}
	}
	var bodyReader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Token "+strings.TrimSpace(token))
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &errBody)
		msg := strings.TrimSpace(errBody.Error)
		if msg == "" {
			msg = strings.TrimSpace(errBody.Message)
		}
		retryAfter := parseRetryAfter(resp.Header)
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) && c.Gate != nil {
			d := retryAfter
			if d <= 0 {
				d = sourcegate.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
			}
			if d > 10*time.Minute {
				d = 10 * time.Minute
			}
			c.Gate.Block("listenbrainz", time.Now().Add(d))
		}
		return &APIError{
			StatusCode: resp.StatusCode,
			Message:    msg,
			RetryAfter: retryAfter,
		}
	}
	if target == nil || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("decode ListenBrainz %s response: %w", label, err)
	}
	return nil
}

func parseRetryAfter(h http.Header) time.Duration {
	for _, key := range []string{"X-RateLimit-Reset-In", "Retry-After"} {
		val := strings.TrimSpace(h.Get(key))
		if val == "" {
			continue
		}
		if secs, err := strconv.Atoi(val); err == nil && secs > 0 {
			if secs > 3600 {
				secs = 3600
			}
			return time.Duration(secs) * time.Second
		}
		if at, err := http.ParseTime(val); err == nil {
			if d := time.Until(at); d > 0 {
				return min(d, time.Hour)
			}
		}
	}
	return 0
}

// ValidateToken verifies the User Token via GET /1/validate-token and returns user_name.
func (c *Client) ValidateToken(ctx context.Context, token string) (string, error) {
	if strings.TrimSpace(token) == "" {
		return "", errors.New("请填写 ListenBrainz User Token")
	}
	var resp struct {
		Valid    bool   `json:"valid"`
		UserName string `json:"user_name"`
		Message  string `json:"message"`
	}
	if err := c.call(ctx, http.MethodGet, "/1/validate-token", token, nil, &resp); err != nil {
		return "", err
	}
	if !resp.Valid || strings.TrimSpace(resp.UserName) == "" {
		msg := strings.TrimSpace(resp.Message)
		if msg == "" {
			msg = "User Token 无效"
		}
		return "", &APIError{StatusCode: http.StatusUnauthorized, Message: msg}
	}
	return strings.TrimSpace(resp.UserName), nil
}

// Track is one listen or now-playing item submitted to ListenBrainz.
type Track struct {
	Artist          string
	Track           string
	Album           string
	TrackNumber     int
	DurationSeconds int64
	RecordingMBID   string
	ReleaseMBID     string
	ArtistMBIDs     []string
	Timestamp       int64
}

type listenPayloadItem struct {
	ListenedAt    int64         `json:"listened_at,omitempty"`
	TrackMetadata trackMetadata `json:"track_metadata"`
}

type trackMetadata struct {
	ArtistName     string         `json:"artist_name"`
	TrackName      string         `json:"track_name"`
	ReleaseName    string         `json:"release_name,omitempty"`
	AdditionalInfo map[string]any `json:"additional_info,omitempty"`
}

func (t Track) toMetadata() trackMetadata {
	info := map[string]any{
		"submission_client": "032-Music-Server",
	}
	if t.DurationSeconds > 0 {
		info["duration_ms"] = t.DurationSeconds * 1000
	}
	if t.TrackNumber > 0 {
		info["tracknumber"] = t.TrackNumber
	}
	if t.RecordingMBID != "" {
		info["recording_mbid"] = t.RecordingMBID
	}
	if t.ReleaseMBID != "" {
		info["release_mbid"] = t.ReleaseMBID
	}
	if len(t.ArtistMBIDs) > 0 {
		info["artist_mbids"] = t.ArtistMBIDs
	}
	return trackMetadata{
		ArtistName:     t.Artist,
		TrackName:      t.Track,
		ReleaseName:    t.Album,
		AdditionalInfo: info,
	}
}

// SubmitNowPlaying sends listen_type=playing_now with ?return_msid=true and
// returns any recording_msid assigned by MessyBrainz.
func (c *Client) SubmitNowPlaying(ctx context.Context, token string, track Track) (string, error) {
	reqBody := struct {
		ListenType string              `json:"listen_type"`
		Payload    []listenPayloadItem `json:"payload"`
	}{
		ListenType: "playing_now",
		Payload:    []listenPayloadItem{{TrackMetadata: track.toMetadata()}},
	}
	var raw map[string]any
	if err := c.call(ctx, http.MethodPost, "/1/submit-listens?return_msid=true", token, reqBody, &raw); err != nil {
		return "", err
	}
	return extractMSID(raw), nil
}

func extractMSID(raw map[string]any) string {
	if raw == nil {
		return ""
	}
	if v, ok := raw["recording_msid"].(string); ok {
		if id, valid := metadata.NormalizeMusicBrainzID(v); valid {
			return id
		}
	}
	if arr, ok := raw["payload"].([]any); ok && len(arr) > 0 {
		if first, ok := arr[0].(map[string]any); ok {
			if v, ok := first["recording_msid"].(string); ok {
				if id, valid := metadata.NormalizeMusicBrainzID(v); valid {
					return id
				}
			}
		}
	}
	return ""
}

// SubmitListens submits 1 listen as "single" or multiple listens as "import".
func (c *Client) SubmitListens(ctx context.Context, token string, tracks []Track) error {
	if len(tracks) == 0 {
		return nil
	}
	if len(tracks) > MaxImportBatch {
		return fmt.Errorf("at most %d listens per request", MaxImportBatch)
	}
	listenType := "single"
	if len(tracks) > 1 {
		listenType = "import"
	}
	payload := make([]listenPayloadItem, len(tracks))
	for i, track := range tracks {
		payload[i] = listenPayloadItem{
			ListenedAt:    track.Timestamp,
			TrackMetadata: track.toMetadata(),
		}
	}
	reqBody := struct {
		ListenType string              `json:"listen_type"`
		Payload    []listenPayloadItem `json:"payload"`
	}{
		ListenType: listenType,
		Payload:    payload,
	}
	return c.call(ctx, http.MethodPost, "/1/submit-listens", token, reqBody, nil)
}

// LookupMetadata resolves a MusicBrainz recording_mbid via GET /1/metadata/lookup/.
func (c *Client) LookupMetadata(ctx context.Context, token, artist, track, album string) (string, error) {
	query := url.Values{
		"artist_name":    {artist},
		"recording_name": {track},
	}
	if strings.TrimSpace(album) != "" {
		query.Set("release_name", album)
	}
	var resp struct {
		RecordingMBID string `json:"recording_mbid"`
	}
	if err := c.call(ctx, http.MethodGet, "/1/metadata/lookup/?"+query.Encode(), token, nil, &resp); err != nil {
		return "", err
	}
	if id, ok := metadata.NormalizeMusicBrainzID(resp.RecordingMBID); ok {
		return id, nil
	}
	return "", nil
}

// SubmitRecordingFeedback sends score=1 (love) or score=0 (remove feedback) to
// POST /1/feedback/recording-feedback using either recording_mbid or recording_msid.
func (c *Client) SubmitRecordingFeedback(ctx context.Context, token, recordingMBID, recordingMSID string, score int) error {
	payload := map[string]any{"score": score}
	switch {
	case recordingMBID != "":
		payload["recording_mbid"] = recordingMBID
	case recordingMSID != "":
		payload["recording_msid"] = recordingMSID
	default:
		return errors.New("recording_mbid or recording_msid is required")
	}
	return c.call(ctx, http.MethodPost, "/1/feedback/recording-feedback", token, payload, nil)
}

// ArtistStat represents one artist play-count entry from ListenBrainz public stats API.
type ArtistStat struct {
	ArtistName  string   `json:"artist_name"`
	ArtistMBID  string   `json:"artist_mbid,omitempty"`
	ArtistMBIDs []string `json:"artist_mbids,omitempty"`
	ListenCount int      `json:"listen_count"`
}

// Listen represents one historical listen from ListenBrainz public listens API.
type Listen struct {
	ListenedAt  int64    `json:"listened_at"`
	ArtistName  string   `json:"artist_name"`
	TrackName   string   `json:"track_name"`
	ReleaseName string   `json:"release_name"`
	ArtistMBIDs []string `json:"artist_mbids,omitempty"`
}

// SimilarArtist represents one similar artist candidate from ListenBrainz Labs.
type SimilarArtist struct {
	ArtistMBID string  `json:"artist_mbid"`
	Name       string  `json:"name"`
	Score      float64 `json:"score"`
}

// UserArtistStats reads public artist listening stats (week, quarter, all_time) without a token.
// It paginates up to count items (ListenBrainz caps each page at 100).
func (c *Client) UserArtistStats(ctx context.Context, username, rangeName string, count int) ([]ArtistStat, error) {
	user := strings.TrimSpace(username)
	if user == "" {
		return nil, errors.New("ListenBrainz 用户名不能为空")
	}
	switch rangeName {
	case "week", "quarter", "all_time", "month", "year", "this_week", "this_month", "this_year":
	default:
		return nil, fmt.Errorf("unsupported ListenBrainz stats range %q", rangeName)
	}
	if count <= 0 {
		count = 100
	}
	if count > 1000 {
		count = 1000
	}
	out := make([]ArtistStat, 0, min(count, 100))
	offset := 0
	maxPages := (count+99)/100 + 2
	for page := 0; page < maxPages && len(out) < count; page++ {
		pageSize := min(100, count-len(out))
		q := url.Values{
			"range":  {rangeName},
			"count":  {strconv.Itoa(pageSize)},
			"offset": {strconv.Itoa(offset)},
		}
		var resp struct {
			Payload struct {
				Artists          []ArtistStat `json:"artists"`
				TotalArtistCount int          `json:"total_artist_count"`
			} `json:"payload"`
		}
		path := "/1/stats/user/" + url.PathEscape(user) + "/artists?" + q.Encode()
		if err := c.call(ctx, http.MethodGet, path, "", nil, &resp); err != nil {
			return nil, err
		}
		if len(resp.Payload.Artists) == 0 {
			break
		}
		for _, a := range resp.Payload.Artists {
			a.ArtistName = strings.TrimSpace(a.ArtistName)
			if a.ArtistName == "" {
				continue
			}
			seenID := map[string]bool{}
			normMBIDs := make([]string, 0, len(a.ArtistMBIDs)+1)
			if norm, ok := metadata.NormalizeMusicBrainzID(a.ArtistMBID); ok {
				seenID[norm] = true
				normMBIDs = append(normMBIDs, norm)
			}
			for _, id := range a.ArtistMBIDs {
				if norm, ok := metadata.NormalizeMusicBrainzID(id); ok && !seenID[norm] {
					seenID[norm] = true
					normMBIDs = append(normMBIDs, norm)
				}
			}
			a.ArtistMBIDs = normMBIDs
			out = append(out, a)
		}
		offset += len(resp.Payload.Artists)
		if len(resp.Payload.Artists) < pageSize {
			break
		}
		if resp.Payload.TotalArtistCount > 0 && offset >= resp.Payload.TotalArtistCount {
			break
		}
	}
	return out, nil
}

// UserListens fetches one page of public listens for username without requiring a token.
func (c *Client) UserListens(ctx context.Context, username string, minTS, maxTS int64, count int) ([]Listen, error) {
	user := strings.TrimSpace(username)
	if user == "" {
		return nil, errors.New("ListenBrainz 用户名不能为空")
	}
	if count <= 0 {
		count = 100
	}
	if count > 1000 {
		count = 1000
	}
	q := url.Values{"count": {strconv.Itoa(count)}}
	if minTS > 0 {
		q.Set("min_ts", strconv.FormatInt(minTS, 10))
	}
	if maxTS > 0 {
		q.Set("max_ts", strconv.FormatInt(maxTS, 10))
	}
	var resp struct {
		Payload struct {
			Listens []struct {
				ListenedAt    int64 `json:"listened_at"`
				TrackMetadata struct {
					ArtistName     string `json:"artist_name"`
					TrackName      string `json:"track_name"`
					ReleaseName    string `json:"release_name"`
					AdditionalInfo struct {
						ArtistMBIDs []string `json:"artist_mbids"`
					} `json:"additional_info"`
					MBIDMapping struct {
						ArtistMBIDs []string `json:"artist_mbids"`
					} `json:"mbid_mapping"`
				} `json:"track_metadata"`
			} `json:"listens"`
		} `json:"payload"`
	}
	path := "/1/user/" + url.PathEscape(user) + "/listens?" + q.Encode()
	if err := c.call(ctx, http.MethodGet, path, "", nil, &resp); err != nil {
		return nil, err
	}
	out := make([]Listen, 0, len(resp.Payload.Listens))
	for _, raw := range resp.Payload.Listens {
		mbids := raw.TrackMetadata.MBIDMapping.ArtistMBIDs
		if len(mbids) == 0 {
			mbids = raw.TrackMetadata.AdditionalInfo.ArtistMBIDs
		}
		normMBIDs := make([]string, 0, len(mbids))
		for _, id := range mbids {
			if norm, ok := metadata.NormalizeMusicBrainzID(id); ok {
				normMBIDs = append(normMBIDs, norm)
			}
		}
		out = append(out, Listen{
			ListenedAt:  raw.ListenedAt,
			ArtistName:  strings.TrimSpace(raw.TrackMetadata.ArtistName),
			TrackName:   strings.TrimSpace(raw.TrackMetadata.TrackName),
			ReleaseName: strings.TrimSpace(raw.TrackMetadata.ReleaseName),
			ArtistMBIDs: normMBIDs,
		})
	}
	return out, nil
}

// ListensWindowResult describes the listens fetched and whether the full requested
// lower bound (minTS) was covered without hitting the page ceiling.
type ListensWindowResult struct {
	Listens    []Listen
	Complete   bool  // true when history reached <= minTS or exhausted all listens
	FloorTS    int64 // oldest timestamp verified (minTS when Complete, else oldest seen)
	PagesRead  int
}

// UserListensWindow paginates strictly backwards using max_ts ONLY (never combining
// min_ts and max_ts, because upstream ListenBrainz selects the oldest matching rows
// when min_ts is present) and enforces the minTS lower bound locally.
func (c *Client) UserListensWindow(ctx context.Context, username string, minTS, maxTS int64, maxPages int) ([]Listen, error) {
	res, err := c.UserListensWindowDetailed(ctx, username, minTS, maxTS, maxPages)
	return res.Listens, err
}

// UserListensWindowDetailed returns both listens and coverage metadata for hard verification.
func (c *Client) UserListensWindowDetailed(ctx context.Context, username string, minTS, maxTS int64, maxPages int) (ListensWindowResult, error) {
	if maxPages <= 0 {
		maxPages = 5
	}
	const pageSize = 100
	var out ListensWindowResult
	cursorMax := maxTS
	for page := 0; page < maxPages; page++ {
		// Pass minTS=0 to upstream so ListenBrainz always orders strictly newest-first below cursorMax.
		batch, err := c.UserListens(ctx, username, 0, cursorMax, pageSize)
		if err != nil {
			return out, err
		}
		out.PagesRead++
		if len(batch) == 0 {
			out.Complete = true
			out.FloorTS = minTS
			break
		}
		reachedFloor := false
		oldest := int64(0)
		for _, l := range batch {
			if l.ListenedAt > 0 && (oldest == 0 || l.ListenedAt < oldest) {
				oldest = l.ListenedAt
			}
			if minTS > 0 && l.ListenedAt > 0 && l.ListenedAt < minTS {
				reachedFloor = true
				continue
			}
			out.Listens = append(out.Listens, l)
		}
		if oldest > 0 {
			out.FloorTS = oldest
		}
		if reachedFloor || (minTS > 0 && oldest > 0 && oldest <= minTS) {
			out.Complete = true
			out.FloorTS = minTS
			break
		}
		if len(batch) < pageSize {
			out.Complete = true
			out.FloorTS = minTS
			break
		}
		if oldest <= 0 || (cursorMax > 0 && oldest >= cursorMax) {
			// Equal-timestamp page boundary: cannot advance strictly below cursorMax safely.
			break
		}
		cursorMax = oldest
	}
	return out, nil
}

// SimilarArtists queries ListenBrainz Labs public similar-artists endpoint for an artist MBID.
func (c *Client) SimilarArtists(ctx context.Context, artistMBID, algorithm string) ([]SimilarArtist, error) {
	mbid, ok := metadata.NormalizeMusicBrainzID(artistMBID)
	if !ok {
		return nil, errors.New("invalid artist MBID")
	}
	if strings.TrimSpace(algorithm) == "" {
		algorithm = DefaultSimilarArtistsAlgorithm
	}
	labsBase := strings.TrimRight(strings.TrimSpace(c.LabsBaseURL), "/")
	if labsBase == "" {
		labsBase = DefaultLabsBaseURL
	}
	if _, err := NormalizeServerURL(labsBase); err != nil {
		return nil, err
	}
	q := url.Values{
		"artist_mbids": {mbid},
		"algorithm":    {algorithm},
	}
	fullURL := labsBase + "/similar-artists/json?" + q.Encode()
	var raw json.RawMessage
	if err := c.callURL(ctx, http.MethodGet, fullURL, "/similar-artists/json", "", nil, &raw); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var items []SimilarArtist
	if err := json.Unmarshal(raw, &items); err != nil {
		var wrapped struct {
			Payload []SimilarArtist `json:"payload"`
		}
		if err2 := json.Unmarshal(raw, &wrapped); err2 != nil {
			return nil, fmt.Errorf("decode ListenBrainz similar-artists response: %w", err)
		}
		items = wrapped.Payload
	}
	out := make([]SimilarArtist, 0, len(items))
	for _, item := range items {
		item.Name = strings.TrimSpace(item.Name)
		if item.Name == "" {
			continue
		}
		if norm, ok := metadata.NormalizeMusicBrainzID(item.ArtistMBID); ok {
			item.ArtistMBID = norm
		}
		out = append(out, item)
	}
	return out, nil
}
