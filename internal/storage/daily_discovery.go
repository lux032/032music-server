package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var (
	ErrInvalidDailyDiscoverySettings = errors.New("invalid daily discovery settings")
	ErrInvalidAliasGroup             = errors.New("alias group needs at least 2 distinct artist names")
	ErrDailyDiscoveryAlreadySeen     = errors.New("release already recorded in daily discovery history")
)

// DailyDiscoverySettings is safe for HTTP presentation; Feed URL is write-only.
type DailyDiscoverySettings struct {
	Enabled         bool     `json:"enabled"`
	LBUsername      string   `json:"lbUsername"`
	LBServerURL     string   `json:"lbServerUrl"`
	FeedSet         bool     `json:"feedSet"`
	ScheduleHourUTC int      `json:"scheduleHourUtc"` // -1 means unset
	TZOffsetMinutes *int     `json:"tzOffsetMinutes,omitempty"`
	TimezoneName    string   `json:"timezoneName,omitempty"`
	DailyQuota      int      `json:"dailyQuota"` // 0 means unset (runtime defaults to 3)
	LastRunAt       string   `json:"lastRunAt"`
	LastStatus      string   `json:"lastStatus"`
	LastGaps        []string `json:"lastGaps"`
	UpdatedAt       string   `json:"updatedAt"`
}

// EffectiveQuota returns the configured daily quota or 3 when unset.
func (s DailyDiscoverySettings) EffectiveQuota() int {
	if s.DailyQuota >= 1 && s.DailyQuota <= 20 {
		return s.DailyQuota
	}
	return 3
}

// DailyDiscoverySettingsUpdate carries sensitive write-only fields.
type DailyDiscoverySettingsUpdate struct {
	Enabled            bool
	LBUsername         string
	LBServerURL        string
	MusicButlerFeedURL string `json:"-"`
	ClearFeed          bool
	ScheduleHourUTC    int    // -1 means unset
	TZOffsetMinutes    *int   // nil preserves existing timezone offset
	TimezoneName       string // optional IANA timezone name (updated together with TZOffsetMinutes or when non-empty)
	DailyQuota         int    // 0 means unset
}

func (DailyDiscoverySettingsUpdate) String() string   { return "[daily discovery settings update]" }
func (DailyDiscoverySettingsUpdate) GoString() string { return "[daily discovery settings update]" }

// DailyDiscoveryCredentials holds the sensitive MusicButler feed URL for backend use only.
type DailyDiscoveryCredentials struct {
	MusicButlerFeedURL string `json:"-"`
}

func (DailyDiscoveryCredentials) String() string   { return "[daily discovery credentials]" }
func (DailyDiscoveryCredentials) GoString() string { return "[daily discovery credentials]" }

type DailyDiscoveryAliasGroup struct {
	GroupID int64    `json:"groupId"`
	Names   []string `json:"names"`
}

type DailyDiscoveryListenLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

type DailyDiscoveryBadge struct {
	Text string `json:"text"`
	Kind string `json:"kind"` // accent, neutral, success, warning, muted
}

type DailyDiscoveryRun struct {
	ID           int64    `json:"id"`
	RunDate      string   `json:"runDate"`
	TriggerKind  string   `json:"triggerKind"`
	Status       string   `json:"status"`
	NewCount     int      `json:"newCount"`
	Gaps         []string `json:"gaps"`
	ErrorMessage string   `json:"errorMessage"`
	StartedAt    string   `json:"startedAt"`
	FinishedAt   string   `json:"finishedAt"`
}

type DailyDiscoveryEdition struct {
	ID          int64                `json:"id"`
	EditionDate string               `json:"editionDate"`
	Gaps        []string             `json:"gaps"`
	Items       []DailyDiscoveryItem `json:"items"`
	CreatedAt   string               `json:"createdAt"`
	UpdatedAt   string               `json:"updatedAt"`
}

type DailyDiscoveryItem struct {
	ID                  int64                      `json:"id"`
	EditionID           int64                      `json:"editionId"`
	EditionDate         string                     `json:"editionDate,omitempty"`
	Lane                string                     `json:"lane"` // new_release, backlog, explore
	ReleaseKey          string                     `json:"releaseKey"`
	ExternalID          string                     `json:"externalId"`
	Artist              string                     `json:"artist"`
	CanonicalArtist     string                     `json:"canonicalArtist"`
	Title               string                     `json:"title"`
	ReleaseType         string                     `json:"releaseType"`
	ReleaseDate         string                     `json:"releaseDate"`
	CoverURL            string                     `json:"coverUrl"`
	CoverExt            string                     `json:"coverExt"`
	CoverAvailable      bool                       `json:"coverAvailable"`
	ListenLinks         []DailyDiscoveryListenLink `json:"listenLinks"`
	Reason              string                     `json:"reason"`
	Badges              []DailyDiscoveryBadge      `json:"badges"`
	PlayCount           int                        `json:"playCount"`
	NewTrackCount       int                        `json:"newTrackCount"`
	ExcludedSingleCount int                        `json:"excludedSingleCount"`
	LocalOwned          bool                       `json:"localOwned"`
	Status              string                     `json:"status"` // active, listened, ignored, acquired
	CreatedAt           string                     `json:"createdAt"`
	UpdatedAt           string                     `json:"updatedAt"`
}

type DailyDiscoverySeenRelease struct {
	ReleaseKey      string `json:"releaseKey"`
	Artist          string `json:"artist"`
	CanonicalArtist string `json:"canonicalArtist"`
	Title           string `json:"title"`
	ReleaseType     string `json:"releaseType"`
	ReleaseDate     string `json:"releaseDate"`
	ExternalID      string `json:"externalId"`
	Disposition     string `json:"disposition"`
	Note            string `json:"note"`
	FirstSeenAt     string `json:"firstSeenAt"`
	UpdatedAt       string `json:"updatedAt"`
}

type DailyDiscoveryWatchItem struct {
	ID              int64                      `json:"id"`
	ReleaseKey      string                     `json:"releaseKey"`
	Artist          string                     `json:"artist"`
	CanonicalArtist string                     `json:"canonicalArtist"`
	Title           string                     `json:"title"`
	ReleaseType     string                     `json:"releaseType"`
	ReleaseDate     string                     `json:"releaseDate"`
	Source          string                     `json:"source"` // auto, manual
	ExternalID      string                     `json:"externalId"`
	CoverURL        string                     `json:"coverUrl"`
	ListenLinks     []DailyDiscoveryListenLink `json:"listenLinks"`
	ExcludedSingles []string                   `json:"excludedSingles"`
	Note            string                     `json:"note"`
	Status          string                     `json:"status"` // pending, reported, listened, dismissed
	CreatedAt       string                     `json:"createdAt"`
	UpdatedAt       string                     `json:"updatedAt"`
}

type DailyDiscoveryArtistCheck struct {
	CanonicalArtist string
	ArtistName      string
	LastCheckedAt   string
	LastPlayCount   int
}

type DailyDiscoveryCounts struct {
	Active    int `json:"active"`
	Watchlist int `json:"watchlist"`
	Handled   int `json:"handled"`
}

// NormalizeDailyDiscoveryKey normalizes an artist or title string for alias/dedupe lookups.
func NormalizeDailyDiscoveryKey(raw string) string {
	s := cases.Fold().String(norm.NFKC.String(strings.TrimSpace(raw)))
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			return -1
		}
		return r
	}, s)
}

func (s *Store) DailyDiscoverySettings(ctx context.Context) (DailyDiscoverySettings, error) {
	var v DailyDiscoverySettings
	var enabled, feedSet int
	var tzOffset sql.NullInt64
	var gapsJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT enabled, lb_username, lb_server_url, musicbutler_feed_url<>'',
		       schedule_hour_utc, tz_offset_minutes, timezone_name, daily_quota,
		       COALESCE(last_run_at,''), last_status, last_gaps_json, updated_at
		FROM daily_discovery_settings WHERE id=1`).Scan(
		&enabled, &v.LBUsername, &v.LBServerURL, &feedSet,
		&v.ScheduleHourUTC, &tzOffset, &v.TimezoneName, &v.DailyQuota,
		&v.LastRunAt, &v.LastStatus, &gapsJSON, &v.UpdatedAt,
	)
	if err != nil {
		return v, err
	}
	v.Enabled = enabled != 0
	v.FeedSet = feedSet != 0
	if tzOffset.Valid {
		off := int(tzOffset.Int64)
		v.TZOffsetMinutes = &off
	}
	v.LastGaps = []string{}
	_ = json.Unmarshal([]byte(gapsJSON), &v.LastGaps)
	return v, nil
}

func (s *Store) DailyDiscoveryCredentials(ctx context.Context) (DailyDiscoveryCredentials, error) {
	var v DailyDiscoveryCredentials
	err := s.db.QueryRowContext(ctx, `SELECT musicbutler_feed_url FROM daily_discovery_settings WHERE id=1`).Scan(&v.MusicButlerFeedURL)
	return v, err
}

func validDailyDiscoveryTimezoneName(tz string) bool {
	if tz == "" {
		return true
	}
	if len(tz) > 64 || strings.Contains(tz, "..") {
		return false
	}
	for i := 0; i < len(tz); i++ {
		c := tz[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '/' || c == '-' || c == '+' || c == '.') {
			return false
		}
	}
	return true
}

func (s *Store) UpdateDailyDiscoverySettings(ctx context.Context, v DailyDiscoverySettingsUpdate) error {
	if v.ScheduleHourUTC < -1 || v.ScheduleHourUTC > 23 || v.DailyQuota < 0 || v.DailyQuota > 20 {
		return ErrInvalidDailyDiscoverySettings
	}
	tzName := strings.TrimSpace(v.TimezoneName)
	if !validDailyDiscoveryTimezoneName(tzName) {
		return ErrInvalidDailyDiscoverySettings
	}
	var tzOffsetArg any
	updateTZ := false
	if v.TZOffsetMinutes != nil {
		if *v.TZOffsetMinutes < -720 || *v.TZOffsetMinutes > 840 {
			return ErrInvalidDailyDiscoverySettings
		}
		tzOffsetArg = *v.TZOffsetMinutes
		updateTZ = true
	}
	updateTZName := updateTZ || tzName != ""
	lbUser := strings.TrimSpace(v.LBUsername)
	lbURL := strings.TrimRight(strings.TrimSpace(v.LBServerURL), "/")
	feedURL := strings.TrimSpace(v.MusicButlerFeedURL)
	_, err := s.db.ExecContext(ctx, `
		UPDATE daily_discovery_settings
		SET enabled=?,
		    lb_username=?,
		    lb_server_url=?,
		    musicbutler_feed_url=CASE WHEN ? THEN '' WHEN ?<>'' THEN ? ELSE musicbutler_feed_url END,
		    schedule_hour_utc=?,
		    tz_offset_minutes=CASE WHEN ? THEN ? ELSE tz_offset_minutes END,
		    timezone_name=CASE WHEN ? THEN ? ELSE timezone_name END,
		    daily_quota=?,
		    updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		WHERE id=1`,
		boolInt(v.Enabled), lbUser, lbURL,
		boolInt(v.ClearFeed), feedURL, feedURL,
		v.ScheduleHourUTC,
		boolInt(updateTZ), tzOffsetArg,
		boolInt(updateTZName), tzName,
		v.DailyQuota,
	)
	return err
}

// BackfillDailyDiscoveryTimezone records the browser timezone only when no timezone
// has been stored yet, preserving any explicitly saved preference.
func (s *Store) BackfillDailyDiscoveryTimezone(ctx context.Context, tzOffsetMinutes *int, timezoneName string) error {
	tzName := strings.TrimSpace(timezoneName)
	if !validDailyDiscoveryTimezoneName(tzName) {
		return ErrInvalidDailyDiscoverySettings
	}
	if tzOffsetMinutes == nil && tzName == "" {
		return nil
	}
	var tzOffsetArg any
	if tzOffsetMinutes != nil {
		if *tzOffsetMinutes < -720 || *tzOffsetMinutes > 840 {
			return ErrInvalidDailyDiscoverySettings
		}
		tzOffsetArg = *tzOffsetMinutes
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE daily_discovery_settings
		SET tz_offset_minutes=COALESCE(tz_offset_minutes, ?),
		    timezone_name=CASE WHEN timezone_name='' THEN ? ELSE timezone_name END,
		    updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		WHERE id=1 AND tz_offset_minutes IS NULL AND timezone_name=''`,
		tzOffsetArg, tzName,
	)
	return err
}

func (s *Store) UpdateDailyDiscoveryRunSummary(ctx context.Context, at time.Time, status string, gaps []string) error {
	if gaps == nil {
		gaps = []string{}
	}
	raw, _ := json.Marshal(gaps)
	_, err := s.db.ExecContext(ctx, `
		UPDATE daily_discovery_settings
		SET last_run_at=?, last_status=?, last_gaps_json=?, updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		WHERE id=1`,
		at.UTC().Format("2006-01-02T15:04:05.000Z"), status, string(raw),
	)
	return err
}

// ListDailyDiscoveryAliasGroups returns user-maintained external artist alias equivalence groups.
func (s *Store) ListDailyDiscoveryAliasGroups(ctx context.Context) ([]DailyDiscoveryAliasGroup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT group_id, artist_name FROM daily_discovery_artist_aliases ORDER BY group_id, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DailyDiscoveryAliasGroup{}
	byID := map[int64]int{}
	for rows.Next() {
		var gid int64
		var name string
		if err := rows.Scan(&gid, &name); err != nil {
			return nil, err
		}
		idx, ok := byID[gid]
		if !ok {
			idx = len(out)
			byID[gid] = idx
			out = append(out, DailyDiscoveryAliasGroup{GroupID: gid, Names: []string{}})
		}
		out[idx].Names = append(out[idx].Names, name)
	}
	return out, rows.Err()
}

func (s *Store) AddDailyDiscoveryAliasGroup(ctx context.Context, rawNames []string) (DailyDiscoveryAliasGroup, error) {
	seen := map[string]bool{}
	cleaned := []struct{ name, norm string }{}
	for _, raw := range rawNames {
		name := strings.TrimSpace(raw)
		normKey := NormalizeDailyDiscoveryKey(name)
		if name == "" || normKey == "" || seen[normKey] {
			continue
		}
		seen[normKey] = true
		cleaned = append(cleaned, struct{ name, norm string }{name, normKey})
	}
	if len(cleaned) < 2 {
		return DailyDiscoveryAliasGroup{}, ErrInvalidAliasGroup
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return DailyDiscoveryAliasGroup{}, err
	}
	defer tx.Rollback()
	var nextID int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(group_id), 0) + 1 FROM daily_discovery_artist_aliases`).Scan(&nextID); err != nil {
		return DailyDiscoveryAliasGroup{}, err
	}
	names := make([]string, 0, len(cleaned))
	for _, item := range cleaned {
		if _, err := tx.ExecContext(ctx, `INSERT INTO daily_discovery_artist_aliases(group_id, artist_name, normalized_name) VALUES(?,?,?)`, nextID, item.name, item.norm); err != nil {
			return DailyDiscoveryAliasGroup{}, err
		}
		names = append(names, item.name)
	}
	if err := tx.Commit(); err != nil {
		return DailyDiscoveryAliasGroup{}, err
	}
	return DailyDiscoveryAliasGroup{GroupID: nextID, Names: names}, nil
}

func (s *Store) DeleteDailyDiscoveryAliasGroup(ctx context.Context, groupID int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM daily_discovery_artist_aliases WHERE group_id=?`, groupID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// LocalArtistAliasGroups returns artist name equivalence groups derived from the
// local library's artist merge chains, user display names, sort names, and search aliases.
func (s *Store) LocalArtistAliasGroups(ctx context.Context) ([][]string, error) {
	rows, err := s.db.QueryContext(ctx, artistMergeChainSQL+`
		SELECT c.root, a.display_name, COALESCE(a.user_display_name,''), COALESCE(a.sort_name,'')
		FROM chain c JOIN artists a ON a.id=c.id
		ORDER BY c.root, (a.id=c.root) DESC, a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byRoot := map[int64][]string{}
	seen := map[int64]map[string]bool{}
	add := func(root int64, name string) {
		name = strings.TrimSpace(name)
		normKey := NormalizeDailyDiscoveryKey(name)
		if name == "" || normKey == "" {
			return
		}
		if seen[root] == nil {
			seen[root] = map[string]bool{}
		}
		if seen[root][normKey] {
			return
		}
		seen[root][normKey] = true
		byRoot[root] = append(byRoot[root], name)
	}
	for rows.Next() {
		var root int64
		var display, userDisplay, sortName string
		if err := rows.Scan(&root, &display, &userDisplay, &sortName); err != nil {
			return nil, err
		}
		add(root, userDisplay)
		add(root, display)
		// Only include sort_name when it's not a pure reading inversion with comma.
		if sortName != "" && !strings.Contains(sortName, ",") {
			add(root, sortName)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	aliasRows, err := s.db.QueryContext(ctx, artistMergeChainSQL+`
		SELECT c.root, sa.value
		FROM artist_search_aliases sa JOIN chain c ON c.id=sa.artist_id`)
	if err != nil {
		return nil, err
	}
	defer aliasRows.Close()
	for aliasRows.Next() {
		var root int64
		var val string
		if err := aliasRows.Scan(&root, &val); err != nil {
			return nil, err
		}
		add(root, val)
	}
	if err := aliasRows.Err(); err != nil {
		return nil, err
	}
	roots := make([]int64, 0, len(byRoot))
	for root := range byRoot {
		roots = append(roots, root)
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i] < roots[j] })
	out := make([][]string, 0, len(roots))
	for _, root := range roots {
		if names := byRoot[root]; len(names) >= 2 {
			out = append(out, names)
		}
	}
	return out, nil
}

// LocalArtistMBIDMap returns a map of normalized artist name -> MusicBrainz artist MBID from local library.
func (s *Store) LocalArtistMBIDMap(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, artistMergeChainSQL+`
		SELECT COALESCE(a.user_display_name, a.display_name), a.display_name, p.external_id
		FROM chain c
		JOIN artists a ON a.id=c.id
		JOIN artist_external_profiles p ON p.artist_id=c.root AND p.source='musicbrainz'
		WHERE p.external_id <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var primary, raw, mbid string
		if err := rows.Scan(&primary, &raw, &mbid); err != nil {
			return nil, err
		}
		for _, n := range []string{primary, raw} {
			if k := NormalizeDailyDiscoveryKey(n); k != "" && out[k] == "" {
				out[k] = mbid
			}
		}
	}
	return out, rows.Err()
}

// LocalLibraryInventory returns normalized local artist names and normalized album titles
// (plus artist::title pairs) for lightweight "本地已有" badges and new-artist filtering
// without requiring RG identity readiness.
func (s *Store) LocalLibraryInventory(ctx context.Context) (artists map[string]bool, albumKeys map[string]bool, err error) {
	artists = map[string]bool{}
	albumKeys = map[string]bool{}
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(al.user_title, al.title), COALESCE(ar.user_display_name, ar.display_name), ar.display_name
		FROM albums al
		JOIN album_artists aa ON aa.album_id=al.id
		JOIN artists ar ON ar.id=aa.artist_id
		WHERE `+albumVisibleSQL("al.id"))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var title, a1, a2 string
		if err := rows.Scan(&title, &a1, &a2); err != nil {
			return nil, nil, err
		}
		tn := NormalizeDailyDiscoveryKey(title)
		for _, a := range []string{a1, a2} {
			an := NormalizeDailyDiscoveryKey(a)
			if an != "" {
				artists[an] = true
				if tn != "" {
					albumKeys[an+"::"+tn] = true
				}
			}
		}
	}
	return artists, albumKeys, rows.Err()
}

func (s *Store) BeginDailyDiscoveryRun(ctx context.Context, runDate, triggerKind string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO daily_discovery_runs(run_date, trigger_kind, status) VALUES(?, ?, 'running')`,
		runDate, triggerKind,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) FinishDailyDiscoveryRun(ctx context.Context, runID int64, status string, newCount int, gaps []string, errMsg string) error {
	if gaps == nil {
		gaps = []string{}
	}
	raw, _ := json.Marshal(gaps)
	_, err := s.db.ExecContext(ctx, `
		UPDATE daily_discovery_runs
		SET status=?, new_count=?, gaps_json=?, error_message=?, finished_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		WHERE id=?`,
		status, newCount, string(raw), errMsg, runID,
	)
	return err
}

func (s *Store) LatestDailyDiscoveryRun(ctx context.Context) (DailyDiscoveryRun, error) {
	var r DailyDiscoveryRun
	var gapsJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, run_date, trigger_kind, status, new_count, gaps_json, error_message, started_at, COALESCE(finished_at,'')
		FROM daily_discovery_runs ORDER BY id DESC LIMIT 1`).Scan(
		&r.ID, &r.RunDate, &r.TriggerKind, &r.Status, &r.NewCount, &gapsJSON, &r.ErrorMessage, &r.StartedAt, &r.FinishedAt,
	)
	if err != nil {
		return r, err
	}
	r.Gaps = []string{}
	_ = json.Unmarshal([]byte(gapsJSON), &r.Gaps)
	return r, nil
}

// HasCompletedScheduledDailyRun reports whether a scheduled run already succeeded (or partially succeeded) for runDate.
func (s *Store) HasCompletedScheduledDailyRun(ctx context.Context, runDate string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM daily_discovery_runs
			WHERE run_date=? AND trigger_kind='scheduled' AND status IN ('completed','partial')
		)`, runDate).Scan(&exists)
	return exists, err
}

// RecoverStaleDailyDiscoveryRuns marks any interrupted 'running' runs from a prior process as 'failed'.
func (s *Store) RecoverStaleDailyDiscoveryRuns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE daily_discovery_runs
		SET status='failed', error_message=CASE WHEN error_message='' THEN 'interrupted by server restart' ELSE error_message END,
		    finished_at=COALESCE(finished_at, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		WHERE status='running'`)
	return err
}

// CountDailyDiscoveryEditionQuotaItems returns how many backlog+explore items already exist for editionDate.
func (s *Store) CountDailyDiscoveryEditionQuotaItems(ctx context.Context, editionDate string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM daily_discovery_items i
		JOIN daily_discovery_editions e ON e.id=i.edition_id
		WHERE e.edition_date=? AND i.lane IN ('backlog','explore')`, editionDate).Scan(&n)
	return n, err
}

// UpsertDailyDiscoveryEdition ensures an edition exists for editionDate and updates its gaps.
func (s *Store) UpsertDailyDiscoveryEdition(ctx context.Context, editionDate string, gaps []string) (int64, error) {
	if gaps == nil {
		gaps = []string{}
	}
	raw, _ := json.Marshal(gaps)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO daily_discovery_editions(edition_date, gaps_json)
		VALUES(?, ?)
		ON CONFLICT(edition_date) DO UPDATE SET
			gaps_json=excluded.gaps_json,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		editionDate, string(raw),
	)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `SELECT id FROM daily_discovery_editions WHERE edition_date=?`, editionDate).Scan(&id)
	return id, err
}

func (s *Store) InsertDailyDiscoveryItem(ctx context.Context, item DailyDiscoveryItem) (DailyDiscoveryItem, error) {
	return s.InsertDailyDiscoveryItemAtomic(ctx, item, 0)
}

// InsertDailyDiscoveryItemAtomic atomically verifies permanent dedupe (both release_key and external_id),
// inserts the briefing item, records it in seen_releases without clobbering existing dispositions,
// and optionally marks a graduating watchlist row as 'reported' in the same transaction.
func (s *Store) InsertDailyDiscoveryItemAtomic(ctx context.Context, item DailyDiscoveryItem, watchID int64) (DailyDiscoveryItem, error) {
	if item.Status == "" {
		item.Status = "active"
	}
	if item.ListenLinks == nil {
		item.ListenLinks = []DailyDiscoveryListenLink{}
	}
	if item.Badges == nil {
		item.Badges = []DailyDiscoveryBadge{}
	}
	linksJSON, _ := json.Marshal(item.ListenLinks)
	badgesJSON, _ := json.Marshal(item.Badges)
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return item, err
	}
	defer tx.Rollback()
	if watchID > 0 {
		var wStatus string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM daily_discovery_watchlist WHERE id=?`, watchID).Scan(&wStatus); err != nil {
			return item, err
		}
		if wStatus != "pending" {
			return item, ErrDailyDiscoveryAlreadySeen
		}
	}
	var alreadySeen bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM daily_discovery_seen_releases
			WHERE release_key=? OR (?<>'' AND external_id=?)
		)`, item.ReleaseKey, item.ExternalID, item.ExternalID).Scan(&alreadySeen); err != nil {
		return item, err
	}
	if alreadySeen {
		if watchID > 0 {
			_, _ = tx.ExecContext(ctx, `UPDATE daily_discovery_watchlist SET status='reported', updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=? AND status='pending'`, watchID)
			_ = tx.Commit()
		}
		return item, ErrDailyDiscoveryAlreadySeen
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO daily_discovery_items(
			edition_id, lane, release_key, external_id, artist, canonical_artist, title,
			release_type, release_date, cover_url, cover_ext, listen_links_json, reason,
			badges_json, play_count, new_track_count, excluded_single_count, local_owned, status
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.EditionID, item.Lane, item.ReleaseKey, item.ExternalID, item.Artist, item.CanonicalArtist, item.Title,
		item.ReleaseType, item.ReleaseDate, item.CoverURL, item.CoverExt, string(linksJSON), item.Reason,
		string(badgesJSON), item.PlayCount, item.NewTrackCount, item.ExcludedSingleCount, boolInt(item.LocalOwned), item.Status,
	)
	if err != nil {
		return item, err
	}
	item.ID, err = res.LastInsertId()
	if err != nil {
		return item, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO daily_discovery_seen_releases(
			release_key, artist, canonical_artist, title, release_type, release_date, external_id, disposition
		) VALUES(?,?,?,?,?,?,?,'reported')`,
		item.ReleaseKey, item.Artist, item.CanonicalArtist, item.Title, item.ReleaseType, item.ReleaseDate, item.ExternalID,
	); err != nil {
		return item, err
	}
	if watchID > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE daily_discovery_watchlist SET status='reported', updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
			WHERE id=? AND status='pending'`, watchID); err != nil {
			return item, err
		}
	}
	if err := tx.Commit(); err != nil {
		return item, err
	}
	return s.DailyDiscoveryItemByID(ctx, item.ID)
}

func scanDailyDiscoveryItem(row interface{ Scan(...any) error }) (DailyDiscoveryItem, error) {
	var it DailyDiscoveryItem
	var linksJSON, badgesJSON string
	var localOwned int
	err := row.Scan(
		&it.ID, &it.EditionID, &it.EditionDate, &it.Lane, &it.ReleaseKey, &it.ExternalID,
		&it.Artist, &it.CanonicalArtist, &it.Title, &it.ReleaseType, &it.ReleaseDate,
		&it.CoverURL, &it.CoverExt, &linksJSON, &it.Reason, &badgesJSON,
		&it.PlayCount, &it.NewTrackCount, &it.ExcludedSingleCount, &localOwned,
		&it.Status, &it.CreatedAt, &it.UpdatedAt,
	)
	if err != nil {
		return it, err
	}
	it.LocalOwned = localOwned != 0
	it.ListenLinks = []DailyDiscoveryListenLink{}
	it.Badges = []DailyDiscoveryBadge{}
	_ = json.Unmarshal([]byte(linksJSON), &it.ListenLinks)
	_ = json.Unmarshal([]byte(badgesJSON), &it.Badges)
	return it, nil
}

const dailyItemSelectCols = `
	i.id, i.edition_id, e.edition_date, i.lane, i.release_key, i.external_id,
	i.artist, i.canonical_artist, i.title, i.release_type, i.release_date,
	i.cover_url, i.cover_ext, i.listen_links_json, i.reason, i.badges_json,
	i.play_count, i.new_track_count, i.excluded_single_count, i.local_owned,
	i.status, i.created_at, i.updated_at`

func (s *Store) DailyDiscoveryItemByID(ctx context.Context, id int64) (DailyDiscoveryItem, error) {
	return scanDailyDiscoveryItem(s.db.QueryRowContext(ctx, `
		SELECT `+dailyItemSelectCols+`
		FROM daily_discovery_items i
		JOIN daily_discovery_editions e ON e.id=i.edition_id
		WHERE i.id=?`, id))
}

func (s *Store) UpdateDailyDiscoveryItemCover(ctx context.Context, itemID int64, ext string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE daily_discovery_items SET cover_ext=?, updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, ext, itemID)
	return err
}

func (s *Store) UpdateDailyDiscoveryItemStatus(ctx context.Context, itemID int64, status string) (DailyDiscoveryItem, error) {
	if status != "active" && status != "listened" && status != "ignored" && status != "acquired" {
		return DailyDiscoveryItem{}, fmt.Errorf("invalid daily discovery item status %q", status)
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return DailyDiscoveryItem{}, err
	}
	defer tx.Rollback()
	var curStatus, releaseKey, artist, canonical, title, relType, relDate, extID string
	err = tx.QueryRowContext(ctx, `
		SELECT status, release_key, artist, canonical_artist, title, release_type, release_date, external_id
		FROM daily_discovery_items WHERE id=?`, itemID).Scan(&curStatus, &releaseKey, &artist, &canonical, &title, &relType, &relDate, &extID)
	if err != nil {
		return DailyDiscoveryItem{}, err
	}
	// Do not allow stale tabs or direct item mutations to override an active acquisition.
	if curStatus == "acquired" && status != "acquired" {
		var hasActive bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM acquisition_tasks WHERE daily_item_id=? AND state IN (`+AcquisitionActiveStates+`))`, itemID).Scan(&hasActive); err != nil {
			return DailyDiscoveryItem{}, err
		}
		if hasActive {
			return DailyDiscoveryItem{}, ErrAcquisitionTargetActive
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE daily_discovery_items SET status=?, updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, status, itemID); err != nil {
		return DailyDiscoveryItem{}, err
	}
	disposition := status
	if disposition == "active" {
		disposition = "reported"
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO daily_discovery_seen_releases(release_key, artist, canonical_artist, title, release_type, release_date, external_id, disposition)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(release_key) DO UPDATE SET disposition=excluded.disposition, updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		releaseKey, artist, canonical, title, relType, relDate, extID, disposition,
	); err != nil {
		return DailyDiscoveryItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return DailyDiscoveryItem{}, err
	}
	return s.DailyDiscoveryItemByID(ctx, itemID)
}

func (s *Store) ListDailyDiscoveryEditions(ctx context.Context, lane string, limit, offset int) ([]DailyDiscoveryEdition, error) {
	if limit <= 0 || limit > 60 {
		limit = 14
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT e.id, e.edition_date, e.gaps_json, e.created_at, e.updated_at
		FROM daily_discovery_editions e
		WHERE EXISTS(
			SELECT 1 FROM daily_discovery_items i
			WHERE i.edition_id=e.id AND i.status='active' AND (?='all' OR i.lane=?)
		) OR e.gaps_json <> '[]'
		ORDER BY e.edition_date DESC, e.id DESC
		LIMIT ? OFFSET ?`, lane, lane, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	editions := []DailyDiscoveryEdition{}
	idList := []int64{}
	byID := map[int64]int{}
	for rows.Next() {
		var e DailyDiscoveryEdition
		var gapsJSON string
		if err := rows.Scan(&e.ID, &e.EditionDate, &gapsJSON, &e.CreatedAt, &e.UpdatedAt); err != nil {
			return nil, err
		}
		e.Gaps = []string{}
		_ = json.Unmarshal([]byte(gapsJSON), &e.Gaps)
		e.Items = []DailyDiscoveryItem{}
		byID[e.ID] = len(editions)
		editions = append(editions, e)
		idList = append(idList, e.ID)
	}
	if err := rows.Err(); err != nil || len(idList) == 0 {
		return editions, err
	}
	placeholders, args := inClause(idList)
	args = append(args, lane, lane)
	itemRows, err := s.db.QueryContext(ctx, `
		SELECT `+dailyItemSelectCols+`
		FROM daily_discovery_items i
		JOIN daily_discovery_editions e ON e.id=i.edition_id
		WHERE i.edition_id IN (`+placeholders+`) AND i.status='active' AND (?='all' OR i.lane=?)
		ORDER BY CASE i.lane WHEN 'new_release' THEN 0 WHEN 'backlog' THEN 1 ELSE 2 END, i.id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer itemRows.Close()
	for itemRows.Next() {
		it, err := scanDailyDiscoveryItem(itemRows)
		if err != nil {
			return nil, err
		}
		if idx, ok := byID[it.EditionID]; ok {
			editions[idx].Items = append(editions[idx].Items, it)
		}
	}
	return editions, itemRows.Err()
}

func (s *Store) ListDailyDiscoveryHandled(ctx context.Context, limit, offset int) ([]DailyDiscoveryItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+dailyItemSelectCols+`
		FROM daily_discovery_items i
		JOIN daily_discovery_editions e ON e.id=i.edition_id
		WHERE i.status IN ('listened','ignored')
		ORDER BY i.updated_at DESC, i.id DESC
		LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DailyDiscoveryItem{}
	for rows.Next() {
		it, err := scanDailyDiscoveryItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) DailyDiscoveryCounts(ctx context.Context) (DailyDiscoveryCounts, error) {
	var c DailyDiscoveryCounts
	err := s.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM daily_discovery_items WHERE status='active'),
			(SELECT COUNT(*) FROM daily_discovery_watchlist WHERE status='pending'),
			(SELECT COUNT(*) FROM daily_discovery_items WHERE status IN ('listened','ignored'))`).Scan(
		&c.Active, &c.Watchlist, &c.Handled,
	)
	return c, err
}

func (s *Store) DailyDiscoverySeenKeys(ctx context.Context) (keys map[string]string, extIDs map[string]string, err error) {
	keys = map[string]string{}
	extIDs = map[string]string{}
	rows, err := s.db.QueryContext(ctx, `SELECT release_key, external_id, disposition FROM daily_discovery_seen_releases`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, ext, disp string
		if err := rows.Scan(&k, &ext, &disp); err != nil {
			return nil, nil, err
		}
		keys[k] = disp
		if ext != "" {
			extIDs[ext] = disp
		}
	}
	return keys, extIDs, rows.Err()
}

func (s *Store) DailyDiscoverySeenByArtist(ctx context.Context, canonicalArtist string) ([]DailyDiscoverySeenRelease, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT release_key, artist, canonical_artist, title, release_type, release_date, external_id, disposition, note, first_seen_at, updated_at
		FROM daily_discovery_seen_releases
		WHERE canonical_artist=?`, canonicalArtist)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DailyDiscoverySeenRelease{}
	for rows.Next() {
		var v DailyDiscoverySeenRelease
		if err := rows.Scan(&v.ReleaseKey, &v.Artist, &v.CanonicalArtist, &v.Title, &v.ReleaseType, &v.ReleaseDate, &v.ExternalID, &v.Disposition, &v.Note, &v.FirstSeenAt, &v.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) UpsertDailyDiscoverySeen(ctx context.Context, v DailyDiscoverySeenRelease) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO daily_discovery_seen_releases(release_key, artist, canonical_artist, title, release_type, release_date, external_id, disposition, note)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(release_key) DO UPDATE SET
			disposition=excluded.disposition,
			note=CASE WHEN excluded.note<>'' THEN excluded.note ELSE daily_discovery_seen_releases.note END,
			external_id=CASE WHEN excluded.external_id<>'' THEN excluded.external_id ELSE daily_discovery_seen_releases.external_id END,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		v.ReleaseKey, v.Artist, v.CanonicalArtist, v.Title, v.ReleaseType, v.ReleaseDate, v.ExternalID, v.Disposition, v.Note,
	)
	return err
}

func scanWatchItem(row interface{ Scan(...any) error }) (DailyDiscoveryWatchItem, error) {
	var w DailyDiscoveryWatchItem
	var linksJSON, exclJSON string
	err := row.Scan(
		&w.ID, &w.ReleaseKey, &w.Artist, &w.CanonicalArtist, &w.Title, &w.ReleaseType,
		&w.ReleaseDate, &w.Source, &w.ExternalID, &w.CoverURL, &linksJSON, &exclJSON,
		&w.Note, &w.Status, &w.CreatedAt, &w.UpdatedAt,
	)
	if err != nil {
		return w, err
	}
	w.ListenLinks = []DailyDiscoveryListenLink{}
	w.ExcludedSingles = []string{}
	_ = json.Unmarshal([]byte(linksJSON), &w.ListenLinks)
	_ = json.Unmarshal([]byte(exclJSON), &w.ExcludedSingles)
	return w, nil
}

const watchSelectCols = `id, release_key, artist, canonical_artist, title, release_type, release_date, source, external_id, cover_url, listen_links_json, excluded_singles_json, note, status, created_at, updated_at`

func (s *Store) UpsertDailyDiscoveryWatchlist(ctx context.Context, w DailyDiscoveryWatchItem) (DailyDiscoveryWatchItem, error) {
	if w.Source == "" {
		w.Source = "manual"
	}
	if w.Status == "" {
		w.Status = "pending"
	}
	if w.ReleaseType == "" {
		w.ReleaseType = "Album"
	}
	if w.ListenLinks == nil {
		w.ListenLinks = []DailyDiscoveryListenLink{}
	}
	if w.ExcludedSingles == nil {
		w.ExcludedSingles = []string{}
	}
	linksJSON, _ := json.Marshal(w.ListenLinks)
	exclJSON, _ := json.Marshal(w.ExcludedSingles)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO daily_discovery_watchlist(
			release_key, artist, canonical_artist, title, release_type, release_date,
			source, external_id, cover_url, listen_links_json, excluded_singles_json, note, status
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(release_key) DO UPDATE SET
			release_date=excluded.release_date,
			release_type=excluded.release_type,
			external_id=CASE WHEN excluded.external_id<>'' THEN excluded.external_id ELSE daily_discovery_watchlist.external_id END,
			cover_url=CASE WHEN excluded.cover_url<>'' THEN excluded.cover_url ELSE daily_discovery_watchlist.cover_url END,
			listen_links_json=CASE WHEN excluded.listen_links_json<>'[]' THEN excluded.listen_links_json ELSE daily_discovery_watchlist.listen_links_json END,
			excluded_singles_json=CASE WHEN excluded.excluded_singles_json<>'[]' THEN excluded.excluded_singles_json ELSE daily_discovery_watchlist.excluded_singles_json END,
			note=CASE WHEN excluded.note<>'' THEN excluded.note ELSE daily_discovery_watchlist.note END,
			status=CASE WHEN daily_discovery_watchlist.status='dismissed' AND excluded.source='auto' THEN 'dismissed' ELSE excluded.status END,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		w.ReleaseKey, w.Artist, w.CanonicalArtist, w.Title, w.ReleaseType, w.ReleaseDate,
		w.Source, w.ExternalID, w.CoverURL, string(linksJSON), string(exclJSON), w.Note, w.Status,
	)
	if err != nil {
		return w, err
	}
	return scanWatchItem(s.db.QueryRowContext(ctx, `SELECT `+watchSelectCols+` FROM daily_discovery_watchlist WHERE release_key=?`, w.ReleaseKey))
}

func (s *Store) ListDailyDiscoveryWatchlist(ctx context.Context, status string) ([]DailyDiscoveryWatchItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+watchSelectCols+`
		FROM daily_discovery_watchlist
		WHERE (?='' OR status=?)
		ORDER BY release_date ASC, id DESC`, status, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DailyDiscoveryWatchItem{}
	for rows.Next() {
		w, err := scanWatchItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) DueDailyDiscoveryWatchlist(ctx context.Context, today string) ([]DailyDiscoveryWatchItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+watchSelectCols+`
		FROM daily_discovery_watchlist
		WHERE status='pending' AND release_date<>'' AND release_date<=?
		ORDER BY release_date ASC, id ASC`, today)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DailyDiscoveryWatchItem{}
	for rows.Next() {
		w, err := scanWatchItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) UpdateDailyDiscoveryWatchlistStatus(ctx context.Context, id int64, status string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE daily_discovery_watchlist SET status=?, updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, status, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteDailyDiscoveryWatchlist removes a manual watchlist item or soft-dismisses an
// automatically captured item so subsequent runs do not re-create it.
func (s *Store) DeleteDailyDiscoveryWatchlist(ctx context.Context, id int64) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var source string
	if err := tx.QueryRowContext(ctx, `SELECT source FROM daily_discovery_watchlist WHERE id=?`, id).Scan(&source); err != nil {
		return err
	}
	if source == "auto" {
		if _, err := tx.ExecContext(ctx, `UPDATE daily_discovery_watchlist SET status='dismissed', updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, id); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `DELETE FROM daily_discovery_watchlist WHERE id=?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DailyDiscoveryArtistChecks(ctx context.Context) (map[string]DailyDiscoveryArtistCheck, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT canonical_artist, artist_name, last_checked_at, last_play_count FROM daily_discovery_artist_checks`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DailyDiscoveryArtistCheck{}
	for rows.Next() {
		var c DailyDiscoveryArtistCheck
		if err := rows.Scan(&c.CanonicalArtist, &c.ArtistName, &c.LastCheckedAt, &c.LastPlayCount); err != nil {
			return nil, err
		}
		out[c.CanonicalArtist] = c
	}
	return out, rows.Err()
}

func (s *Store) TouchDailyDiscoveryArtistCheck(ctx context.Context, canonicalArtist, artistName string, playCount int, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO daily_discovery_artist_checks(canonical_artist, artist_name, last_checked_at, last_play_count)
		VALUES(?,?,?,?)
		ON CONFLICT(canonical_artist) DO UPDATE SET
			artist_name=excluded.artist_name,
			last_checked_at=excluded.last_checked_at,
			last_play_count=excluded.last_play_count`,
		canonicalArtist, artistName, at.UTC().Format("2006-01-02T15:04:05.000Z"), playCount,
	)
	return err
}
