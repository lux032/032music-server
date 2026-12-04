package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type MetadataSourceSetting struct {
	Source, APIKey, Language, ApplicationName, ApplicationVersion, Contact string
	Enabled, AutoMatch                                                     bool
	Priority, CacheDays                                                    int
	HasAPIKey                                                              bool
}

type ArtistMatchInput struct {
	ID                  int64
	Name, TaggedMBID    string
	LastFMQueryMBID     string
	LastFMQueryCaptured bool
	LastFMNoAutocorrect bool
}

type ArtistCandidate struct {
	ID, ArtistID                                                                                 int64
	Source, ExternalID, DisplayName, SortName, Disambiguation, Country, ArtistType, MBID, Status string
	Score                                                                                        int
	RequiresManualReview                                                                         bool
	Evidence                                                                                     []string
	Payload                                                                                      json.RawMessage
}

type StructuredArtistAlias struct {
	Name    string `json:"name"`
	Locale  string `json:"locale,omitempty"`
	Primary bool   `json:"primary,omitempty"`
	Type    string `json:"type,omitempty"`
	Ended   bool   `json:"ended,omitempty"`
}

type ExternalArtistProfile struct {
	Source, ExternalID, DisplayName, SortName, PageURL, RemoteImageURL, Biography, Country, ArtistType, Disambiguation string
	Aliases, Tags                                                                                                      []string
	StructuredAliases                                                                                                  []StructuredArtistAlias
	Raw                                                                                                                json.RawMessage
	FetchedAt                                                                                                          string
}

type ArtistImageInput struct {
	ArtistID, ByteSize                           int64
	Source, RemoteURL, Hash, MIMEType, CachePath string
}

type ArtistDetail struct {
	PerformedTrackCount, CreditTrackCount int64
	Artist
	Biography, BiographySource, BiographyLanguage, BiographyURL, BiographyFetchedAt string
	BiographyOriginSource, BiographyOriginLanguage, BiographyModel                  string
	Country, ArtistType                                                             string
	MergedIntoID                                                                    int64
	// HasCustomImage reports a user-uploaded custom image (4.5.7), including
	// one inherited from a merged-in source artist (D50); CustomImageFrom
	// holds that source artist's name when the image is inherited.
	HasCustomImage  bool
	CustomImageFrom string
	Aliases               []string
	Profiles              []ExternalArtistProfile
	Candidates            []ArtistCandidate
	Biographies           []ArtistBiography
	BiographySearchStatus ArtistBiographySearchStatus
}

const (
	MergeTriggerManual    = "manual"
	MergeTriggerAutoMatch = "auto_match"
	MergeTriggerAIReview  = "ai_review"
	MergeTriggerBackfill  = "backfill"
)

type MergeOperation struct {
	ID, SourceArtistID, TargetArtistID                                     int64
	Status, SourceName, TargetName, TriggerSource, CreatedAt, RolledBackAt string
}

type ArtistBindResult struct {
	Bound            bool
	Merged           bool
	TargetArtistID   int64
	MergeOperationID int64
}

type ArtistMatchRun struct {
	ID                                                           int64
	Status, ScanMode                                             string
	Total, Processed, Matched, Review, Failed, Skipped, NoResult int
	Current, ErrorMessage                                        string
}

func (s *Store) ListArtistMatchRuns(ctx context.Context, limit int) ([]ArtistMatchRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.status,COALESCE((SELECT m.scan_mode FROM artist_match_run_modes m WHERE m.run_id=r.id),'incremental'),r.total_artists,r.processed_artists,r.matched_artists,r.review_artists,r.failed_artists,COALESCE(r.current_artist,''),COALESCE(r.error_message,''),r.skipped_artists,r.no_result_artists FROM artist_match_runs r ORDER BY r.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ArtistMatchRun
	for rows.Next() {
		var v ArtistMatchRun
		if err = rows.Scan(&v.ID, &v.Status, &v.ScanMode, &v.Total, &v.Processed, &v.Matched, &v.Review, &v.Failed, &v.Current, &v.ErrorMessage, &v.Skipped, &v.NoResult); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

// FailRunningArtistMatchRuns closes interrupted tasks on server startup.
func (s *Store) FailRunningArtistMatchRuns(ctx context.Context, message string) (int64, error) {
	if strings.TrimSpace(message) == "" {
		message = "artist matching interrupted by process restart"
	}
	result, err := s.db.ExecContext(ctx, `UPDATE artist_match_runs SET status='failed',error_message=?,current_artist=NULL,finished_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE durable_version=0 AND status IN ('running','queued')`, message)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (s *Store) CreateArtistMatchRun(ctx context.Context, total int) (int64, error) {
	result, err := s.db.ExecContext(ctx, `INSERT INTO artist_match_runs(status,total_artists) VALUES('running',?)`, total)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}
func (s *Store) UpdateArtistMatchRun(ctx context.Context, id int64, processed, matched, review, failed int, current string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE artist_match_runs SET processed_artists=?,matched_artists=?,review_artists=?,failed_artists=?,current_artist=? WHERE id=? AND durable_version=0`, processed, matched, review, failed, current, id)
	return err
}
func (s *Store) FinishArtistMatchRun(ctx context.Context, id int64, status, message string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE artist_match_runs SET status=?,error_message=NULLIF(?,''),current_artist=NULL,finished_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=? AND durable_version=0`, status, message, id)
	return err
}

func (s *Store) MetadataSourceSettings(ctx context.Context) ([]MetadataSourceSetting, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT source,enabled,priority,COALESCE(api_key,''),language,application_name,application_version,COALESCE(contact,''),auto_match,cache_days FROM metadata_source_settings ORDER BY priority,source`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []MetadataSourceSetting
	for rows.Next() {
		var v MetadataSourceSetting
		var enabled, auto int
		if err = rows.Scan(&v.Source, &enabled, &v.Priority, &v.APIKey, &v.Language, &v.ApplicationName, &v.ApplicationVersion, &v.Contact, &auto, &v.CacheDays); err != nil {
			return nil, err
		}
		v.Enabled = enabled != 0
		v.AutoMatch = auto != 0
		v.HasAPIKey = v.APIKey != ""
		list = append(list, v)
	}
	return list, rows.Err()
}

func (s *Store) MetadataSourceSetting(ctx context.Context, source string) (MetadataSourceSetting, error) {
	settings, err := s.MetadataSourceSettings(ctx)
	if err != nil {
		return MetadataSourceSetting{}, err
	}
	for _, value := range settings {
		if value.Source == source {
			return value, nil
		}
	}
	return MetadataSourceSetting{}, sql.ErrNoRows
}

func (s *Store) ArtistProfileFresh(ctx context.Context, artistID int64, source string, days int) (bool, error) {
	var fresh bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artist_external_profiles WHERE artist_id=? AND source=? AND fetched_at >= strftime('%Y-%m-%dT%H:%M:%fZ','now',?) AND image_checked_at IS NOT NULL)`, artistID, source, fmt.Sprintf("-%d days", days)).Scan(&fresh)
	return fresh, err
}

func (s *Store) ExternalProfileOwner(ctx context.Context, source, externalID string) (int64, error) {
	var artistID int64
	err := s.db.QueryRowContext(ctx, `SELECT artist_id FROM artist_external_profiles WHERE source=? AND external_id=?`, source, externalID).Scan(&artistID)
	return artistID, err
}

// ExternalArtistProfileByID returns a locally cached external artist profile
// and its owning artist ID when present, allowing TaggedMBID lookups to avoid
// redundant remote MusicBrainz requests when the profile is already in SQLite.
func (s *Store) ExternalArtistProfileByID(ctx context.Context, source, externalID string) (ExternalArtistProfile, int64, error) {
	var p ExternalArtistProfile
	var ownerID int64
	var aliases, tags, raw string
	err := s.db.QueryRowContext(ctx, `SELECT artist_id,source,external_id,display_name,COALESCE(sort_name,''),COALESCE(page_url,''),COALESCE(remote_image_url,''),COALESCE(biography,''),COALESCE(country,''),COALESCE(artist_type,''),COALESCE(disambiguation,''),aliases_json,tags_json,raw_json,fetched_at FROM artist_external_profiles WHERE source=? AND external_id=?`, source, externalID).
		Scan(&ownerID, &p.Source, &p.ExternalID, &p.DisplayName, &p.SortName, &p.PageURL, &p.RemoteImageURL, &p.Biography, &p.Country, &p.ArtistType, &p.Disambiguation, &aliases, &tags, &raw, &p.FetchedAt)
	if err != nil {
		return ExternalArtistProfile{}, 0, err
	}
	_ = json.Unmarshal([]byte(aliases), &p.Aliases)
	_ = json.Unmarshal([]byte(tags), &p.Tags)
	p.Raw = json.RawMessage(raw)
	p.StructuredAliases = parseStructuredAliasesFromRaw(p.Raw)
	return p, ownerID, nil
}

func (s *Store) SaveMetadataSourceSetting(ctx context.Context, value MetadataSourceSetting) error {
	if value.Priority < 1 {
		value.Priority = 100
	}
	if value.CacheDays < 1 {
		value.CacheDays = 30
	}
	if value.Language == "" {
		value.Language = "zh"
	}
	if strings.EqualFold(value.Language, "jp") {
		value.Language = "ja"
	}
	if value.ApplicationName == "" {
		value.ApplicationName = "032 Music Server"
	}
	if value.ApplicationVersion == "" {
		value.ApplicationVersion = "dev"
	}
	if value.APIKey == "" {
		_, err := s.db.ExecContext(ctx, `UPDATE metadata_source_settings SET enabled=?,priority=?,language=?,application_name=?,application_version=?,contact=?,auto_match=?,cache_days=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE source=?`, boolInt(value.Enabled), value.Priority, value.Language, value.ApplicationName, value.ApplicationVersion, value.Contact, boolInt(value.AutoMatch), value.CacheDays, value.Source)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE metadata_source_settings SET enabled=?,priority=?,api_key=?,language=?,application_name=?,application_version=?,contact=?,auto_match=?,cache_days=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE source=?`, boolInt(value.Enabled), value.Priority, value.APIKey, value.Language, value.ApplicationName, value.ApplicationVersion, value.Contact, boolInt(value.AutoMatch), value.CacheDays, value.Source)
	return err
}

func (s *Store) ArtistsForMatching(ctx context.Context) ([]ArtistMatchInput, error) {
	return s.artistsForMatching(ctx, 0)
}

func buildArtistsForMatchingQuery(single bool) string {
	query := `SELECT ar.id,COALESCE(ar.user_display_name,ar.display_name),'' FROM artists ar WHERE ar.merged_into_artist_id IS NULL`
	if single {
		query += ` AND ar.id=?`
	}
	return query + ` ORDER BY ar.id`
}

func (s *Store) artistsForMatching(ctx context.Context, id int64) ([]ArtistMatchInput, error) {
	var rows *sql.Rows
	var err error
	if id > 0 {
		rows, err = s.db.QueryContext(ctx, buildArtistsForMatchingQuery(true), id)
	} else {
		rows, err = s.db.QueryContext(ctx, buildArtistsForMatchingQuery(false))
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []ArtistMatchInput
	for rows.Next() {
		var v ArtistMatchInput
		if err = rows.Scan(&v.ID, &v.Name, &v.TaggedMBID); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	ids, err := s.artistTaggedMBIDs(ctx, id)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].TaggedMBID = ids[list[i].ID]
	}
	return list, nil
}

func (s *Store) ArtistForMatching(ctx context.Context, id int64) (ArtistMatchInput, error) {
	if id <= 0 {
		return ArtistMatchInput{}, sql.ErrNoRows
	}
	values, err := s.artistsForMatching(ctx, id)
	if err != nil {
		return ArtistMatchInput{}, err
	}
	if len(values) == 0 {
		return ArtistMatchInput{}, sql.ErrNoRows
	}
	return values[0], nil
}

func (s *Store) ReplaceArtistCandidates(ctx context.Context, artistID int64, candidates []ArtistCandidate) error {
	sources := map[string]bool{}
	for _, candidate := range candidates {
		sources[candidate.Source] = true
	}
	var refreshed []string
	for source := range sources {
		refreshed = append(refreshed, source)
	}
	return s.ReplaceArtistCandidatesForSources(ctx, artistID, candidates, refreshed)
}

// ReplaceArtistCandidatesForSources only prunes successful source snapshots.
// Failed sources must not appear in refreshedSources; manual states survive.
func (s *Store) ReplaceArtistCandidatesForSources(ctx context.Context, artistID int64, candidates []ArtistCandidate, refreshedSources []string) error {

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_match_candidates SET status=status WHERE 0`); err != nil {
		return err
	}
	if err = replaceArtistCandidatesTx(ctx, tx, artistID, candidates, refreshedSources); err != nil {
		return err
	}
	return tx.Commit()
}
func replaceArtistCandidatesTx(ctx context.Context, tx *sql.Tx, artistID int64, candidates []ArtistCandidate, refreshedSources []string) error {
	var err error
	for _, source := range refreshedSources {
		ids := []string{}
		for _, candidate := range candidates {
			if candidate.Source == source {
				ids = append(ids, candidate.ExternalID)
			}
		}
		encoded, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM artist_match_candidates WHERE artist_id=? AND source=? AND status='candidate' AND external_id NOT IN (SELECT value FROM json_each(?))`, artistID, source, string(encoded)); err != nil {
			return err
		}
	}
	for _, v := range candidates {
		evidence, _ := json.Marshal(v.Evidence)
		if len(v.Payload) == 0 {
			v.Payload = json.RawMessage(`{}`)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO artist_match_candidates(artist_id,source,external_id,display_name,sort_name,disambiguation,country,artist_type,mbid,score,requires_manual_review,evidence_json,payload_json,status) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,'candidate') ON CONFLICT(artist_id,source,external_id) DO UPDATE SET display_name=excluded.display_name,sort_name=excluded.sort_name,disambiguation=excluded.disambiguation,country=excluded.country,artist_type=excluded.artist_type,mbid=excluded.mbid,score=excluded.score,requires_manual_review=excluded.requires_manual_review,evidence_json=excluded.evidence_json,payload_json=excluded.payload_json,status=artist_match_candidates.status`, artistID, v.Source, v.ExternalID, v.DisplayName, v.SortName, v.Disambiguation, v.Country, v.ArtistType, v.MBID, v.Score, boolInt(v.RequiresManualReview), string(evidence), string(v.Payload)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ArtistCandidates(ctx context.Context, artistID int64) ([]ArtistCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,artist_id,source,external_id,display_name,COALESCE(sort_name,''),COALESCE(disambiguation,''),COALESCE(country,''),COALESCE(artist_type,''),COALESCE(mbid,''),score,requires_manual_review,evidence_json,payload_json,status FROM artist_match_candidates WHERE artist_id=? ORDER BY status='confirmed' DESC,score DESC,id`, artistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []ArtistCandidate
	for rows.Next() {
		var v ArtistCandidate
		var evidence, payload string
		var manualOnly int
		if err = rows.Scan(&v.ID, &v.ArtistID, &v.Source, &v.ExternalID, &v.DisplayName, &v.SortName, &v.Disambiguation, &v.Country, &v.ArtistType, &v.MBID, &v.Score, &manualOnly, &evidence, &payload, &v.Status); err != nil {
			return nil, err
		}
		v.RequiresManualReview = manualOnly != 0
		_ = json.Unmarshal([]byte(evidence), &v.Evidence)
		v.Payload = json.RawMessage(payload)
		list = append(list, v)
	}
	return list, rows.Err()
}

// PendingArtistCandidates returns all status='candidate' matches for every
// artist in a single query (N+1 fix for the match-review page).
func (s *Store) PendingArtistCandidates(ctx context.Context) (map[int64][]ArtistCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,artist_id,source,external_id,display_name,COALESCE(sort_name,''),COALESCE(disambiguation,''),COALESCE(country,''),COALESCE(artist_type,''),COALESCE(mbid,''),score,requires_manual_review,evidence_json,payload_json,status FROM artist_match_candidates WHERE status='candidate' ORDER BY score DESC,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[int64][]ArtistCandidate{}
	for rows.Next() {
		var v ArtistCandidate
		var evidence, payload string
		var manualOnly int
		if err = rows.Scan(&v.ID, &v.ArtistID, &v.Source, &v.ExternalID, &v.DisplayName, &v.SortName, &v.Disambiguation, &v.Country, &v.ArtistType, &v.MBID, &v.Score, &manualOnly, &evidence, &payload, &v.Status); err != nil {
			return nil, err
		}
		v.RequiresManualReview = manualOnly != 0
		_ = json.Unmarshal([]byte(evidence), &v.Evidence)
		v.Payload = json.RawMessage(payload)
		result[v.ArtistID] = append(result[v.ArtistID], v)
	}
	return result, rows.Err()
}

func (s *Store) UpsertExternalArtistProfile(ctx context.Context, artistID int64, p ExternalArtistProfile) error {
	return withBusyRetry(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err = upsertExternalArtistProfile(ctx, tx, artistID, p); err != nil {
			return err
		}
		if p.Source == "musicbrainz" {
			if _, err = applyCanonicalDisplayNameTx(ctx, tx, artistID); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
}

func upsertExternalArtistProfile(ctx context.Context, executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, artistID int64, p ExternalArtistProfile) error {
	aliases, _ := json.Marshal(p.Aliases)
	tags, _ := json.Marshal(p.Tags)
	if p.FetchedAt == "" {
		p.FetchedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if len(p.Raw) == 0 {
		if len(p.StructuredAliases) > 0 {
			p.Raw, _ = json.Marshal(map[string]any{"structuredAliases": p.StructuredAliases})
		} else {
			p.Raw = json.RawMessage(`{}`)
		}
	}
	_, err := executor.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id,source,external_id,display_name,sort_name,page_url,remote_image_url,image_checked_at,biography,country,artist_type,disambiguation,aliases_json,tags_json,raw_json,fetched_at) VALUES(?,?,?,?,?,?,?,strftime('%Y-%m-%dT%H:%M:%fZ','now'),?,?,?,?,?,?,?,?) ON CONFLICT(artist_id,source) DO UPDATE SET external_id=excluded.external_id,display_name=excluded.display_name,sort_name=excluded.sort_name,page_url=excluded.page_url,remote_image_url=excluded.remote_image_url,image_checked_at=excluded.image_checked_at,biography=excluded.biography,country=excluded.country,artist_type=excluded.artist_type,disambiguation=excluded.disambiguation,aliases_json=excluded.aliases_json,tags_json=excluded.tags_json,raw_json=excluded.raw_json,fetched_at=excluded.fetched_at`, artistID, p.Source, p.ExternalID, p.DisplayName, p.SortName, p.PageURL, p.RemoteImageURL, p.Biography, p.Country, p.ArtistType, p.Disambiguation, string(aliases), string(tags), string(p.Raw), p.FetchedAt)
	return err
}

func (s *Store) ConfirmArtistCandidate(ctx context.Context, artistID, candidateID int64) error {
	return withBusyRetry(ctx, func() error {
		_, err := s.confirmArtistCandidate(ctx, artistID, candidateID, false)
		return err
	})
}

// ConfirmArtistCandidateAndQueueBiography commits the confirmed external
// identity and atomically persists a force-refresh entry in
// artist_biography_auto_queue in the same SQLite transaction so a client
// disconnect or crash after confirmation cannot lose the biography refresh.
func (s *Store) ConfirmArtistCandidateAndQueueBiography(ctx context.Context, artistID, candidateID int64) (bool, error) {
	var queued bool
	err := withBusyRetry(ctx, func() error {
		ok, err := s.confirmArtistCandidate(ctx, artistID, candidateID, true)
		if err != nil {
			return err
		}
		queued = ok
		return nil
	})
	return queued, err
}

func (s *Store) confirmArtistCandidate(ctx context.Context, artistID, candidateID int64, queueBio bool) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var localName string
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(user_display_name,display_name) FROM artists WHERE id=?`, artistID).Scan(&localName); err != nil {
		return false, err
	}
	var p ExternalArtistProfile
	var aliases, tags, raw string
	err = tx.QueryRowContext(ctx, `SELECT source,external_id,display_name,COALESCE(sort_name,''),COALESCE(json_extract(payload_json,'$.pageUrl'),''),COALESCE(json_extract(payload_json,'$.imageUrl'),''),COALESCE(json_extract(payload_json,'$.biography'),''),COALESCE(country,''),COALESCE(artist_type,''),COALESCE(disambiguation,''),COALESCE(json_extract(payload_json,'$.aliases'),'[]'),COALESCE(json_extract(payload_json,'$.tags'),'[]'),payload_json FROM artist_match_candidates WHERE id=? AND artist_id=? AND status IN ('candidate','confirmed','rejected')`, candidateID, artistID).Scan(&p.Source, &p.ExternalID, &p.DisplayName, &p.SortName, &p.PageURL, &p.RemoteImageURL, &p.Biography, &p.Country, &p.ArtistType, &p.Disambiguation, &aliases, &tags, &raw)
	if err != nil {
		return false, err
	}
	if composite, cErr := isCompositeArtistTx(ctx, tx, artistID, localName); cErr != nil {
		return false, cErr
	} else if composite {
		return false, ErrCompositeArtistIdentity
	}
	if err = artistIdentityOwnerCheck(ctx, tx, artistID, p.Source, p.ExternalID); err != nil {
		return false, err
	}
	_ = json.Unmarshal([]byte(aliases), &p.Aliases)
	_ = json.Unmarshal([]byte(tags), &p.Tags)
	p.Raw = json.RawMessage(raw)
	p.FetchedAt = time.Now().UTC().Format(time.RFC3339)
	aliasesJSON, _ := json.Marshal(p.Aliases)
	tagsJSON, _ := json.Marshal(p.Tags)
	if _, err = tx.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id,source,external_id,display_name,sort_name,page_url,remote_image_url,image_checked_at,biography,country,artist_type,disambiguation,aliases_json,tags_json,raw_json,fetched_at) VALUES(?,?,?,?,?,?,?,strftime('%Y-%m-%dT%H:%M:%fZ','now'),?,?,?,?,?,?,?,?) ON CONFLICT(artist_id,source) DO UPDATE SET external_id=excluded.external_id,display_name=excluded.display_name,sort_name=excluded.sort_name,page_url=excluded.page_url,remote_image_url=excluded.remote_image_url,image_checked_at=excluded.image_checked_at,biography=excluded.biography,country=excluded.country,artist_type=excluded.artist_type,disambiguation=excluded.disambiguation,aliases_json=excluded.aliases_json,tags_json=excluded.tags_json,raw_json=excluded.raw_json,fetched_at=excluded.fetched_at`, artistID, p.Source, p.ExternalID, p.DisplayName, p.SortName, p.PageURL, p.RemoteImageURL, p.Biography, p.Country, p.ArtistType, p.Disambiguation, string(aliasesJSON), string(tagsJSON), raw, p.FetchedAt); err != nil {
		// Preserve BUSY_SNAPSHOT so the entire transaction is retried.
		if !isBusyError(err) {
			if conflictErr := artistIdentityOwnerCheck(ctx, tx, artistID, p.Source, p.ExternalID); conflictErr != nil {
				return false, conflictErr
			}
		}
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_match_candidates SET status=CASE WHEN id=? THEN 'confirmed' ELSE 'rejected' END WHERE artist_id=?`, candidateID, artistID); err != nil {
		return false, err
	}
	if p.Source == "musicbrainz" {
		if _, err = applyCanonicalDisplayNameTx(ctx, tx, artistID); err != nil {
			return false, err
		}
	}
	queuedBio := false
	if queueBio {
		queuedBio, err = enqueueArtistBiographyAutoQueueTx(ctx, tx, artistID, "manual_confirm", true)
		if err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return queuedBio, nil
}

func (s *Store) RejectArtistCandidate(ctx context.Context, artistID, candidateID int64) error {
	input, err := s.ArtistForMatching(ctx, artistID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return withBusyRetry(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var candidateSource string
		if err = tx.QueryRowContext(ctx, `SELECT source FROM artist_match_candidates WHERE id=? AND artist_id=? AND status='candidate'`, candidateID, artistID).Scan(&candidateSource); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE artist_match_candidates SET status='rejected' WHERE id=? AND artist_id=? AND status='candidate'`, candidateID, artistID); err != nil {
			return err
		}
		if input.ID > 0 {
			if err = markArtistSourcesRejectedTx(ctx, tx, input, []string{candidateSource}, false); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
}

// RejectAllArtistCandidates marks all pending match candidates for an artist
// (optionally scoped to source when non-empty) as rejected, and records
// outcome='rejected' so incremental scans skip the artist until manually re-run.
func (s *Store) RejectAllArtistCandidates(ctx context.Context, artistID int64, source string) (int64, error) {
	input, err := s.ArtistForMatching(ctx, artistID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	var changed int64
	err = withBusyRetry(ctx, func() error {
		changed = 0
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT source FROM artist_match_candidates WHERE artist_id=? AND status='candidate' AND (?='' OR source=?)`, artistID, source, source)
		if err != nil {
			return err
		}
		var sources []string
		for rows.Next() {
			var src string
			if err = rows.Scan(&src); err != nil {
				rows.Close()
				return err
			}
			sources = append(sources, src)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		result, err := tx.ExecContext(ctx, `UPDATE artist_match_candidates SET status='rejected' WHERE artist_id=? AND status='candidate' AND (?='' OR source=?)`, artistID, source, source)
		if err != nil {
			return err
		}
		changed, err = result.RowsAffected()
		if err != nil {
			return err
		}
		if changed > 0 && input.ID > 0 {
			if err = markArtistSourcesRejectedTx(ctx, tx, input, sources, strings.TrimSpace(source) == ""); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
	return changed, err
}

func markArtistSourcesRejectedTx(ctx context.Context, tx *sql.Tx, input ArtistMatchInput, sources []string, markAllEnabled bool) error {
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(user_display_name,display_name) FROM artists WHERE id=? AND merged_into_artist_id IS NULL`, input.ID).Scan(&input.Name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	mbid, err := artistEffectiveExternalIDTx(ctx, tx, input.ID, "musicbrainz")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	input.LastFMQueryMBID = mbid
	input.LastFMQueryCaptured = true

	settingsMap := map[string]MetadataSourceSetting{}
	sRows, err := tx.QueryContext(ctx, `SELECT source,enabled,priority,COALESCE(api_key,''),language,application_name,application_version,COALESCE(contact,''),auto_match,cache_days FROM metadata_source_settings`)
	if err != nil {
		return err
	}
	for sRows.Next() {
		var v MetadataSourceSetting
		var enabled, auto int
		if err = sRows.Scan(&v.Source, &enabled, &v.Priority, &v.APIKey, &v.Language, &v.ApplicationName, &v.ApplicationVersion, &v.Contact, &auto, &v.CacheDays); err != nil {
			sRows.Close()
			return err
		}
		v.Enabled = enabled != 0
		v.AutoMatch = auto != 0
		v.HasAPIKey = v.APIKey != ""
		settingsMap[v.Source] = v
	}
	if err = sRows.Err(); err != nil {
		sRows.Close()
		return err
	}
	sRows.Close()

	toMark := map[string]bool{}
	for _, src := range sources {
		var hasPending bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artist_match_candidates WHERE artist_id=? AND source=? AND status='candidate')`, input.ID, src).Scan(&hasPending); err != nil {
			return err
		}
		if hasPending {
			continue
		}
		if _, err = artistEffectiveExternalIDTx(ctx, tx, input.ID, src); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		toMark[src] = true
	}
	if markAllEnabled {
		for _, src := range []string{"musicbrainz", "lastfm"} {
			setting, ok := settingsMap[src]
			if !ok || !setting.Enabled || !setting.AutoMatch || toMark[src] {
				continue
			}
			if _, err = artistEffectiveExternalIDTx(ctx, tx, input.ID, src); err == nil {
				continue
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			var hasPending bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artist_match_candidates WHERE artist_id=? AND source=? AND status='candidate')`, input.ID, src).Scan(&hasPending); err != nil {
				return err
			}
			if hasPending {
				continue
			}
			var outcome string
			err = tx.QueryRowContext(ctx, `SELECT outcome FROM artist_source_match_state WHERE artist_id=? AND source=?`, input.ID, src).Scan(&outcome)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && (outcome == "review" || outcome == "error")) {
				toMark[src] = true
			} else if err != nil {
				return err
			}
		}
	}

	now := time.Now().UTC()
	for src := range toMark {
		setting, ok := settingsMap[src]
		if !ok {
			setting = MetadataSourceSetting{Source: src}
		}
		if err = upsertArtistMatchStateTx(ctx, tx, input, setting, "rejected", now); err != nil {
			return err
		}
	}
	if composite, cErr := isCompositeArtistTx(ctx, tx, input.ID, input.Name); cErr != nil {
		return cErr
	} else if composite {
		var anyPending bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artist_match_candidates WHERE artist_id=? AND status='candidate')`, input.ID).Scan(&anyPending); err != nil {
			return err
		}
		if !anyPending {
			if err = upsertArtistMatchStateTx(ctx, tx, input, MetadataSourceSetting{Source: compositeStateSource}, "rejected", now); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) MarkArtistCandidatesConfirmed(ctx context.Context, artistID int64, externalID, mbid string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE artist_match_candidates SET status=CASE WHEN external_id=? OR (?<>'' AND mbid=?) THEN 'confirmed' ELSE 'rejected' END WHERE artist_id=? AND status='candidate'`, externalID, mbid, mbid, artistID)
	return err
}

func (s *Store) ArtistImageSource(ctx context.Context, artistID int64) (string, string, error) {
	var source, remoteURL string
	err := s.db.QueryRowContext(ctx, `SELECT p.source,p.remote_image_url FROM artist_external_profiles p JOIN metadata_source_settings s ON s.source=p.source WHERE p.artist_id=? AND COALESCE(p.remote_image_url,'')<>'' ORDER BY s.priority LIMIT 1`, artistID).Scan(&source, &remoteURL)
	return source, remoteURL, err
}

func (s *Store) ArtistExternalID(ctx context.Context, artistID int64, source string) (string, error) {
	var externalID string
	err := s.db.QueryRowContext(ctx, `SELECT external_id FROM artist_external_profiles WHERE artist_id=? AND source=?`, artistID, source).Scan(&externalID)
	return externalID, err
}

// ArtistEffectiveExternalID returns the confirmed external ID on the artist
// itself or inherited from any artist recursively merged into it.
func (s *Store) ArtistEffectiveExternalID(ctx context.Context, artistID int64, source string) (string, error) {
	return artistEffectiveExternalIDTx(ctx, s.db, artistID, source)
}

func artistEffectiveExternalIDTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, artistID int64, source string) (string, error) {
	var externalID string
	err := q.QueryRowContext(ctx, `WITH RECURSIVE src(id) AS (SELECT a.id FROM artists a WHERE a.merged_into_artist_id=? UNION SELECT a.id FROM artists a JOIN src s ON a.merged_into_artist_id=s.id) SELECT p.external_id FROM artist_external_profiles p WHERE p.source=? AND (p.artist_id=? OR p.artist_id IN (SELECT id FROM src)) ORDER BY (p.artist_id=?) DESC,p.artist_id LIMIT 1`, artistID, source, artistID, artistID).Scan(&externalID)
	return externalID, err
}

// PendingArtistCandidateCount returns the number of status='candidate' rows
// for artistID whose source does not already have an effective external profile.
func (s *Store) PendingArtistCandidateCount(ctx context.Context, artistID int64) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `WITH RECURSIVE src(id) AS (SELECT a.id FROM artists a WHERE a.merged_into_artist_id=? UNION SELECT a.id FROM artists a JOIN src s ON a.merged_into_artist_id=s.id) SELECT COUNT(*) FROM artist_match_candidates c WHERE c.artist_id=? AND c.status='candidate' AND NOT EXISTS(SELECT 1 FROM artist_external_profiles p WHERE p.source=c.source AND (p.artist_id=? OR p.artist_id IN (SELECT id FROM src)))`, artistID, artistID, artistID).Scan(&count)
	return count, err
}

func (s *Store) ArtistImageCheckNeeded(ctx context.Context, artistID int64) (bool, error) {
	var needed bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artist_external_profiles p WHERE p.artist_id=? AND (p.image_checked_at IS NULL OR p.image_checked_at < strftime('%Y-%m-%dT%H:%M:%fZ','now','-' || COALESCE((SELECT cache_days FROM metadata_source_settings WHERE source=p.source),30) || ' days')) AND NOT EXISTS(SELECT 1 FROM artist_custom_images ci WHERE ci.artist_id=p.artist_id))`, artistID).Scan(&needed)
	return needed, err
}

func (s *Store) SaveArtistImage(ctx context.Context, image ArtistImageInput) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO artist_image_cache(artist_id,source,remote_url,content_hash,mime_type,cache_path,byte_size) VALUES(?,?,?,?,?,?,?) ON CONFLICT(artist_id) DO UPDATE SET source=excluded.source,remote_url=excluded.remote_url,content_hash=excluded.content_hash,mime_type=excluded.mime_type,cache_path=excluded.cache_path,byte_size=excluded.byte_size,fetched_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`, image.ArtistID, image.Source, image.RemoteURL, image.Hash, image.MIMEType, image.CachePath, image.ByteSize)
	return err
}

// ArtistImagePath resolves the effective artist image. D50: the artist's own
// custom image wins; merged-from custom images are inherited with the
// smallest artist id winning; the automatic cache is only a fallback.
// isCustom tells the caller the path is a bare file name under the
// custom-images directory (M3) — the cache lookup below may return relative
// paths when the data dir is relative, so the caller must key on this flag,
// never on whether the path looks absolute (B1).
func (s *Store) ArtistImagePath(ctx context.Context, artistID int64) (string, string, bool, error) {
	var path, mimeType string
	err := s.db.QueryRowContext(ctx, `SELECT file_path,mime_type FROM artist_custom_images WHERE artist_id=? OR artist_id IN (SELECT ma.id FROM artists ma WHERE ma.merged_into_artist_id=?) ORDER BY (artist_id=?) DESC,artist_id ASC LIMIT 1`, artistID, artistID, artistID).Scan(&path, &mimeType)
	if err == nil {
		return path, mimeType, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", false, err
	}
	path, mimeType, err = artistCachedImagePath(ctx, s.db, artistID)
	return path, mimeType, false, err
}

func artistCachedImagePath(ctx context.Context, db queryRower, artistID int64) (path, mimeType string, err error) {
	err = db.QueryRowContext(ctx, `SELECT cache_path,mime_type FROM artist_image_cache WHERE artist_id=? OR artist_id IN (SELECT id FROM artists WHERE merged_into_artist_id=?) ORDER BY artist_id=? DESC,fetched_at DESC LIMIT 1`, artistID, artistID, artistID).Scan(&path, &mimeType)
	return path, mimeType, err
}

func (s *Store) ArtistDetail(ctx context.Context, id int64) (ArtistDetail, error) {
	var d ArtistDetail
	var merged sql.NullInt64
	var hasLocalBiography bool
	var favorite int
	var preferredSource, preferredLanguage string
	err := s.db.QueryRowContext(ctx, `SELECT id,COALESCE(user_display_name,display_name),`+artistImageURLSQL("artists")+`,COALESCE(user_biography,biography,''),COALESCE(TRIM(user_biography),'')<>'',COALESCE(country,''),COALESCE(artist_type,''),merged_into_artist_id,is_favorite,(SELECT COUNT(DISTINCT album_id) FROM album_artists WHERE artist_id=artists.id AND `+albumVisibleSQL("album_id")+`),(SELECT COUNT(DISTINCT track_id) FROM track_artists WHERE artist_id=artists.id AND `+trackVisibleSQL("track_id")+`),COALESCE(preferred_biography_source,''),COALESCE(preferred_biography_language,'') FROM artists WHERE id=?`, id).Scan(&d.ID, &d.Name, &d.ImageURL, &d.Biography, &hasLocalBiography, &d.Country, &d.ArtistType, &merged, &favorite, &d.AlbumCount, &d.TrackCount, &preferredSource, &preferredLanguage)
	if err != nil {
		return d, err
	}
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+artistTrackIDs+`)`, id, id).Scan(&d.PerformedTrackCount); err != nil {
		return d, err
	}
	if err = s.db.QueryRowContext(ctx, `WITH RECURSIVE m(id) AS (SELECT ? UNION SELECT a.id FROM artists a JOIN m ON a.merged_into_artist_id=m.id) SELECT COUNT(DISTINCT track_id) FROM track_artists WHERE role IN ('composer','lyricist','arranger','producer') AND artist_id IN (SELECT id FROM m) AND `+trackVisibleSQL("track_id"), id).Scan(&d.CreditTrackCount); err != nil {
		return d, err
	}
	// D50: HasCustomImage follows the same effective-image rule as the URL
	// (own custom first, then merged-from by smallest artist id); an
	// inherited image reports its owner so the page can note the origin.
	var customOwner sql.NullInt64
	if err = s.db.QueryRowContext(ctx, `SELECT ci.artist_id FROM artist_custom_images ci WHERE ci.artist_id=? OR ci.artist_id IN (SELECT ma.id FROM artists ma WHERE ma.merged_into_artist_id=?) ORDER BY (ci.artist_id=?) DESC,ci.artist_id ASC LIMIT 1`, id, id, id).Scan(&customOwner); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return d, err
	}
	d.HasCustomImage = customOwner.Valid
	if customOwner.Valid && customOwner.Int64 != id {
		_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(user_display_name,display_name) FROM artists WHERE id=?`, customOwner.Int64).Scan(&d.CustomImageFrom)
	}
	d.MergedIntoID = merged.Int64
	d.IsFavorite = favorite != 0
	rows, err := s.db.QueryContext(ctx, `SELECT value FROM artist_names WHERE artist_id=? ORDER BY name_type,value`, id)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var v string
		if err = rows.Scan(&v); err != nil {
			rows.Close()
			return d, err
		}
		d.Aliases = append(d.Aliases, v)
	}
	rows.Close()
	profiles, err := s.db.QueryContext(ctx, `SELECT p.source,p.external_id,p.display_name,COALESCE(p.sort_name,''),COALESCE(p.page_url,''),COALESCE(p.remote_image_url,''),COALESCE(p.biography,''),COALESCE(p.country,''),COALESCE(p.artist_type,''),COALESCE(p.disambiguation,''),p.aliases_json,p.tags_json,p.raw_json,p.fetched_at FROM artist_external_profiles p JOIN metadata_source_settings s ON s.source=p.source WHERE p.artist_id=? OR p.artist_id IN (SELECT id FROM artists WHERE merged_into_artist_id=?) ORDER BY s.priority,p.artist_id=? DESC`, id, id, id)
	if err != nil {
		return d, err
	}
	for profiles.Next() {
		var p ExternalArtistProfile
		var aliases, tags, raw string
		if err = profiles.Scan(&p.Source, &p.ExternalID, &p.DisplayName, &p.SortName, &p.PageURL, &p.RemoteImageURL, &p.Biography, &p.Country, &p.ArtistType, &p.Disambiguation, &aliases, &tags, &raw, &p.FetchedAt); err != nil {
			profiles.Close()
			return d, err
		}
		_ = json.Unmarshal([]byte(aliases), &p.Aliases)
		_ = json.Unmarshal([]byte(tags), &p.Tags)
		p.Raw = json.RawMessage(raw)
		p.StructuredAliases = parseStructuredAliasesFromRaw(p.Raw)
		d.Profiles = append(d.Profiles, p)
	}
	profiles.Close()
	d.Candidates, _ = s.ArtistCandidates(ctx, id)
	d.Biographies, _ = s.ArtistBiographies(ctx, id)
	var bioSettings BiographySettings
	var hasBioSettings bool
	if !hasLocalBiography {
		if settings, settingErr := s.BiographySettings(ctx); settingErr == nil {
			bioSettings = settings
			hasBioSettings = true
		}
	}
	wantSimplifiedDisplay := hasBioSettings && normalizeTargetLanguage(bioSettings.TargetLanguage) == "zh-Hans"
	if hasLocalBiography {
		d.BiographySource = "local"
	} else if hasBioSettings {
		if selected, ok := selectBiography(d.Biographies, preferredSource, preferredLanguage, bioSettings); ok {
			d.Biography = selected.Biography
			if wantSimplifiedDisplay && (selected.Source == "wikipedia" || selected.Source == "lastfm") && normalizeLanguage(selected.Language) == "zh" {
				d.Biography = ToSimplifiedChinese(d.Biography)
			}
			d.BiographySource = selected.Source
			d.BiographyLanguage = selected.Language
			d.BiographyURL = selected.PageURL
			d.BiographyFetchedAt = selected.FetchedAt
			d.BiographyOriginSource = selected.OriginSource
			d.BiographyOriginLanguage = selected.OriginLanguage
			d.BiographyModel = selected.Model
			for index := range d.Biographies {
				d.Biographies[index].Selected = d.Biographies[index].Source == selected.Source && d.Biographies[index].Language == selected.Language
			}
		}
	}
	if d.Biography == "" {
		for _, p := range d.Profiles {
			if p.Biography != "" {
				bio := p.Biography
				if wantSimplifiedDisplay && p.Source == "lastfm" && isLikelyChineseText(bio) {
					bio = ToSimplifiedChinese(bio)
				}
				d.Biography = bio
				d.BiographySource = p.Source
				if d.BiographyFetchedAt == "" {
					d.BiographyFetchedAt = p.FetchedAt
				}
				break
			}
		}
	}
	if bySource, hasAnyFound, sumErr := s.artistBiographySummaryBySource(ctx, id); sumErr == nil {
		d.BiographySearchStatus = buildArtistBiographySearchStatus(d.Biography != "", hasAnyFound || len(d.Biographies) > 0, d.BiographyFetchedAt, bySource)
	} else if d.Biography != "" {
		d.BiographySearchStatus = ArtistBiographySearchStatus{State: "found", LastSearchedAt: d.BiographyFetchedAt}
	} else if len(d.Biographies) > 0 {
		d.BiographySearchStatus = ArtistBiographySearchStatus{State: "found_other_language", LastSearchedAt: d.Biographies[0].FetchedAt}
	} else {
		d.BiographySearchStatus = ArtistBiographySearchStatus{State: "never"}
	}
	return d, nil
}

func (s *Store) MergeArtists(ctx context.Context, sourceID, targetID int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	operation, err := mergeArtistsTx(ctx, tx, sourceID, targetID)
	if err != nil {
		return 0, err
	}
	return operation, tx.Commit()
}

func mergeArtistsTx(ctx context.Context, tx *sql.Tx, sourceID, targetID int64) (int64, error) {
	return mergeArtistsWithTriggerTx(ctx, tx, sourceID, targetID, MergeTriggerManual)
}

func normalizeMergeTriggerSource(trigger string) string {
	switch trigger {
	case MergeTriggerAutoMatch, MergeTriggerAIReview, MergeTriggerBackfill:
		return trigger
	default:
		return MergeTriggerManual
	}
}

func mergeArtistsWithTriggerTx(ctx context.Context, tx *sql.Tx, sourceID, targetID int64, triggerSource string) (int64, error) {
	if sourceID == targetID {
		return 0, errors.New("source and target artist must differ")
	}
	triggerSource = normalizeMergeTriggerSource(triggerSource)
	var err error
	var sourceName, targetName string
	var sourceMerged, targetMerged sql.NullInt64
	var sourceFavorite, targetFavorite int
	var sourceFavoritedAt sql.NullString
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(user_display_name,display_name),merged_into_artist_id,is_favorite,favorited_at FROM artists WHERE id=?`, sourceID).Scan(&sourceName, &sourceMerged, &sourceFavorite, &sourceFavoritedAt); err != nil {
		return 0, err
	}
	if sourceMerged.Valid {
		return 0, errors.New("source artist is already merged")
	}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(user_display_name,display_name),merged_into_artist_id,is_favorite FROM artists WHERE id=?`, targetID).Scan(&targetName, &targetMerged, &targetFavorite); err != nil {
		return 0, err
	}
	if targetMerged.Valid {
		return 0, errors.New("target artist is already merged")
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO artist_merge_operations(source_artist_id,target_artist_id,status,source_name,target_name,trigger_source) VALUES(?,?,'merged',?,?,?)`, sourceID, targetID, sourceName, targetName, triggerSource)
	if err != nil {
		return 0, err
	}
	operationID, _ := result.LastInsertId()
	if sourceFavorite == 1 && targetFavorite == 0 {
		if _, err = tx.ExecContext(ctx, `UPDATE artists SET is_favorite=1,favorited_at=? WHERE id=?`, sourceFavoritedAt, targetID); err != nil {
			return 0, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE artist_merge_operations SET favorite_set_by_merge=1 WHERE id=?`, operationID); err != nil {
			return 0, err
		}
	}
	albumRows, err := tx.QueryContext(ctx, `SELECT album_id,position,join_phrase FROM album_artists WHERE artist_id=?`, sourceID)
	if err != nil {
		return 0, err
	}
	type albumMove struct {
		id       int64
		position int
		join     string
	}
	var albums []albumMove
	for albumRows.Next() {
		var v albumMove
		if err = albumRows.Scan(&v.id, &v.position, &v.join); err != nil {
			albumRows.Close()
			return 0, err
		}
		albums = append(albums, v)
	}
	albumRows.Close()
	for _, v := range albums {
		var exists bool
		_ = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM album_artists WHERE album_id=? AND artist_id=?)`, v.id, targetID).Scan(&exists)
		if _, err = tx.ExecContext(ctx, `INSERT INTO artist_merge_relation_moves(operation_id,relation_type,owner_id,position,join_phrase,target_preexisted) VALUES(?,'album',?,?,?,?)`, operationID, v.id, v.position, v.join, boolInt(exists)); err != nil {
			return 0, err
		}
		if !exists {
			if _, err = tx.ExecContext(ctx, `INSERT INTO album_artists(album_id,artist_id,position,join_phrase) VALUES(?,?,?,?)`, v.id, targetID, v.position, v.join); err != nil {
				return 0, err
			}
		}
	}
	trackRows, err := tx.QueryContext(ctx, `SELECT track_id,position,join_phrase,role FROM track_artists WHERE artist_id=?`, sourceID)
	if err != nil {
		return 0, err
	}
	type trackMove struct {
		id         int64
		position   int
		join, role string
	}
	var tracks []trackMove
	for trackRows.Next() {
		var v trackMove
		if err = trackRows.Scan(&v.id, &v.position, &v.join, &v.role); err != nil {
			trackRows.Close()
			return 0, err
		}
		tracks = append(tracks, v)
	}
	trackRows.Close()
	for _, v := range tracks {
		var exists bool
		_ = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM track_artists WHERE track_id=? AND artist_id=? AND role=?)`, v.id, targetID, v.role).Scan(&exists)
		if _, err = tx.ExecContext(ctx, `INSERT INTO artist_merge_relation_moves(operation_id,relation_type,owner_id,position,join_phrase,role,target_preexisted) VALUES(?,'track',?,?,?,?,?)`, operationID, v.id, v.position, v.join, v.role, boolInt(exists)); err != nil {
			return 0, err
		}
		if !exists {
			if _, err = tx.ExecContext(ctx, `INSERT INTO track_artists(track_id,artist_id,position,join_phrase,role) VALUES(?,?,?,?,?)`, v.id, targetID, v.position, v.join, v.role); err != nil {
				return 0, err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM album_artists WHERE artist_id=?`, sourceID); err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM track_artists WHERE artist_id=?`, sourceID); err != nil {
		return 0, err
	}
	aliasRows, err := tx.QueryContext(ctx, `SELECT value FROM artist_names WHERE artist_id=? UNION SELECT ?`, sourceID, sourceName)
	if err != nil {
		return 0, err
	}
	var aliases []string
	for aliasRows.Next() {
		var alias string
		if err = aliasRows.Scan(&alias); err != nil {
			aliasRows.Close()
			return 0, err
		}
		aliases = append(aliases, alias)
	}
	aliasRows.Close()
	for _, alias := range aliases {
		var exists bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artist_names WHERE artist_id=? AND value=?)`, targetID, alias).Scan(&exists); err != nil {
			return 0, err
		}
		if exists {
			continue
		}
		aliasResult, insertErr := tx.ExecContext(ctx, `INSERT INTO artist_names(artist_id,value,name_type) VALUES(?,?,'merged_alias')`, targetID, alias)
		if insertErr != nil {
			return 0, insertErr
		}
		aliasID, insertErr := aliasResult.LastInsertId()
		if insertErr != nil {
			return 0, insertErr
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO artist_merge_created_aliases(operation_id,artist_name_id) VALUES(?,?)`, operationID, aliasID); err != nil {
			return 0, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artists SET merged_into_artist_id=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, targetID, sourceID); err != nil {
		return 0, err
	}
	if err = reapplyPrimaryArtistCorrections(ctx, tx); err != nil {
		return 0, err
	}
	guard, guardErr := correctionRevisionGuard(ctx, tx)
	if guardErr != nil {
		return 0, guardErr
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_merge_operations SET correction_guard=? WHERE id=?`, guard, operationID); err != nil {
		return 0, err
	}
	if _, err = applyCanonicalDisplayNameTx(ctx, tx, targetID); err != nil {
		return 0, err
	}
	return operationID, nil
}

func (s *Store) RollbackArtistMerge(ctx context.Context, operationID int64) error {
	return withBusyRetry(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, _, err = rollbackArtistMergeTx(ctx, tx, operationID); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func rollbackArtistMergeTx(ctx context.Context, tx *sql.Tx, operationID int64) (int64, int64, error) {
	var err error
	var sourceID, targetID int64
	var status string
	var favoriteSetByMerge int
	if err = tx.QueryRowContext(ctx, `SELECT source_artist_id,target_artist_id,status,favorite_set_by_merge FROM artist_merge_operations WHERE id=?`, operationID).Scan(&sourceID, &targetID, &status, &favoriteSetByMerge); err != nil {
		return 0, 0, err
	}
	if status != "merged" {
		return 0, 0, errors.New("merge operation is not active")
	}
	var savedGuard string
	if err = tx.QueryRowContext(ctx, `SELECT correction_guard FROM artist_merge_operations WHERE id=?`, operationID).Scan(&savedGuard); err != nil {
		return 0, 0, err
	}
	guard, guardErr := correctionRevisionGuard(ctx, tx)
	if guardErr != nil {
		return 0, 0, guardErr
	}
	if savedGuard != "" && guard != savedGuard {
		return 0, 0, errors.New("合并后演唱者修正已变化，不能回退覆盖后续编辑")
	}
	if savedGuard == "" {
		var corrections int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM track_primary_artist_state`).Scan(&corrections); err != nil {
			return 0, 0, err
		}
		if corrections > 0 {
			return 0, 0, errors.New("旧合并没有署名版本记录，请先核对人工修正，不能直接回退")
		}
	}
	var merged sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT merged_into_artist_id FROM artists WHERE id=?`, sourceID).Scan(&merged); err != nil {
		return 0, 0, err
	}
	if !merged.Valid || merged.Int64 != targetID {
		return 0, 0, errors.New("artist merge state has changed")
	}
	rows, err := tx.QueryContext(ctx, `SELECT relation_type,owner_id,position,join_phrase,role,target_preexisted FROM artist_merge_relation_moves WHERE operation_id=? ORDER BY id`, operationID)
	if err != nil {
		return 0, 0, err
	}
	type move struct {
		kind       string
		owner      int64
		position   int
		join, role string
		pre        int
	}
	var moves []move
	for rows.Next() {
		var v move
		if err = rows.Scan(&v.kind, &v.owner, &v.position, &v.join, &v.role, &v.pre); err != nil {
			rows.Close()
			return 0, 0, err
		}
		moves = append(moves, v)
	}
	rows.Close()
	for _, v := range moves {
		if v.kind == "album" {
			if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO album_artists(album_id,artist_id,position,join_phrase) VALUES(?,?,?,?)`, v.owner, sourceID, v.position, v.join); err != nil {
				return 0, 0, err
			}
			if v.pre == 0 {
				_, err = tx.ExecContext(ctx, `DELETE FROM album_artists WHERE album_id=? AND artist_id=? AND position=?`, v.owner, targetID, v.position)
			}
		} else {
			if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO track_artists(track_id,artist_id,position,join_phrase,role) VALUES(?,?,?,?,?)`, v.owner, sourceID, v.position, v.join, v.role); err != nil {
				return 0, 0, err
			}
			if v.pre == 0 {
				_, err = tx.ExecContext(ctx, `DELETE FROM track_artists WHERE track_id=? AND artist_id=? AND position=? AND role=?`, v.owner, targetID, v.position, v.role)
			}
		}
		if err != nil {
			return 0, 0, err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM artist_names WHERE id IN (SELECT artist_name_id FROM artist_merge_created_aliases WHERE operation_id=?)`, operationID); err != nil {
		return 0, 0, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artists SET merged_into_artist_id=NULL,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, sourceID); err != nil {
		return 0, 0, err
	}
	if err = reapplyPrimaryArtistCorrections(ctx, tx); err != nil {
		return 0, 0, err
	}
	if favoriteSetByMerge == 1 {
		var successorID int64
		err = tx.QueryRowContext(ctx, `SELECT mo.id FROM artist_merge_operations mo JOIN artists source ON source.id=mo.source_artist_id WHERE mo.target_artist_id=? AND mo.id<>? AND mo.status='merged' AND source.is_favorite=1 ORDER BY mo.id LIMIT 1`, targetID, operationID).Scan(&successorID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, err
		}
		if successorID != 0 {
			if _, err = tx.ExecContext(ctx, `UPDATE artist_merge_operations SET favorite_set_by_merge=1 WHERE id=?`, successorID); err != nil {
				return 0, 0, err
			}
		} else if _, err = tx.ExecContext(ctx, `UPDATE artists SET is_favorite=0,favorited_at=NULL WHERE id=?`, targetID); err != nil {
			return 0, 0, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_merge_operations SET status='rolled_back',rolled_back_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, operationID); err != nil {
		return 0, 0, err
	}
	// Keep any AI review decision linked to this merge operation synchronized.
	if _, err = tx.ExecContext(ctx, `UPDATE ai_review_decisions SET reverted=1,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE target_kind=? AND target_id=? AND applied=1 AND reverted=0 AND json_extract(applied_snapshot_json,'$.mergeOperationId')=?`, AITargetArtistMatch, sourceID, operationID); err != nil {
		if !strings.Contains(err.Error(), "no such table") {
			return 0, 0, err
		}
	}
	// Restore source artist's merge-confirmed candidates back to 'candidate'
	// when the source artist has no external profile of its own for that source.
	if _, err = tx.ExecContext(ctx, `UPDATE artist_match_candidates SET status='candidate' WHERE artist_id=? AND status='confirmed' AND NOT EXISTS(SELECT 1 FROM artist_external_profiles p WHERE p.artist_id=artist_match_candidates.artist_id AND p.source=artist_match_candidates.source)`, sourceID); err != nil {
		return 0, 0, err
	}
	return sourceID, targetID, nil
}

func (s *Store) MergeOperations(ctx context.Context) ([]MergeOperation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,source_artist_id,target_artist_id,status,source_name,target_name,COALESCE(trigger_source,'manual'),created_at,COALESCE(rolled_back_at,'') FROM artist_merge_operations ORDER BY id DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []MergeOperation
	for rows.Next() {
		var v MergeOperation
		if err = rows.Scan(&v.ID, &v.SourceArtistID, &v.TargetArtistID, &v.Status, &v.SourceName, &v.TargetName, &v.TriggerSource, &v.CreatedAt, &v.RolledBackAt); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}

func canonicalArtistID(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id int64) (int64, error) {
	seen := map[int64]bool{}
	for {
		if seen[id] {
			return 0, fmt.Errorf("artist merge cycle detected")
		}
		seen[id] = true
		var next sql.NullInt64
		if err := db.QueryRowContext(ctx, `SELECT merged_into_artist_id FROM artists WHERE id=?`, id).Scan(&next); err != nil {
			return 0, err
		}
		if !next.Valid {
			return id, nil
		}
		id = next.Int64
	}
}

func normalizeArtistName(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(value)), " "))
}

// AutoBindArtistCandidate rechecks manual decisions and ownership under the
// same write lock as the profile and candidate writes. A confirmed candidate
// may refresh only an existing identical profile. False means no binding was
// performed (manual decision, identity conflict, or a deleted/merged artist).
func (s *Store) AutoBindArtistCandidate(ctx context.Context, artistID int64, p ExternalArtistProfile) (bool, error) {
	res, err := s.bindArtistCandidate(ctx, artistID, p, false, nil)
	return res.Bound || res.Merged, err
}

// AutoBindOrMergeArtistCandidate commits either a direct profile binding or a
// deterministic identity-conflict merge in one transaction and reports details.
func (s *Store) AutoBindOrMergeArtistCandidate(ctx context.Context, artistID int64, p ExternalArtistProfile) (ArtistBindResult, error) {
	return s.bindArtistCandidate(ctx, artistID, p, false, nil)
}

// RefreshArtistCandidate never creates an identity, even if it was reset while
// a remote lookup was in flight. Manual rejection also prohibits refresh.
func (s *Store) RefreshArtistCandidate(ctx context.Context, artistID int64, p ExternalArtistProfile) (bool, error) {
	res, err := s.bindArtistCandidate(ctx, artistID, p, true, nil)
	return res.Bound, err
}

func (s *Store) bindArtistCandidate(ctx context.Context, artistID int64, p ExternalArtistProfile, refreshOnly bool, checkpoint *ArtistRunCheckpoint) (ArtistBindResult, error) {
	var outcome ArtistBindResult
	err := withBusyRetry(ctx, func() error {
		outcome = ArtistBindResult{}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, `UPDATE artist_match_candidates SET status=status WHERE 0`); err != nil {
			return err
		}
		if err = requireArtistCheckpoint(ctx, tx, checkpoint, artistID); err != nil {
			return err
		}
		var name string
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(user_display_name,display_name) FROM artists WHERE id=? AND merged_into_artist_id IS NULL`, artistID).Scan(&name); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if composite, cErr := isCompositeArtistTx(ctx, tx, artistID, name); cErr != nil {
			return cErr
		} else if composite {
			return nil
		}
		var status string
		var manualOnly, score int
		err = tx.QueryRowContext(ctx, `SELECT status,requires_manual_review,score FROM artist_match_candidates WHERE artist_id=? AND source=? AND external_id=?`, artistID, p.Source, p.ExternalID).Scan(&status, &manualOnly, &score)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if (status != "candidate" && status != "confirmed") || (manualOnly != 0 && status != "confirmed") {
			return nil
		}
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT external_id FROM artist_external_profiles WHERE artist_id=? AND source=?`, artistID, p.Source).Scan(&existing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if (refreshOnly || status == "confirmed") && errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if errors.Is(err, sql.ErrNoRows) && !refreshOnly && status == "candidate" {
			if _, effErr := artistEffectiveExternalIDTx(ctx, tx, artistID, p.Source); effErr == nil {
				return nil
			} else if !errors.Is(effErr, sql.ErrNoRows) {
				return effErr
			}
		}
		if err == nil && existing != p.ExternalID {
			return nil
		}
		if err = artistIdentityOwnerCheck(ctx, tx, artistID, p.Source, p.ExternalID); err != nil {
			var conflict *ArtistExternalIDConflictError
			if !errors.As(err, &conflict) {
				return err
			}
			// Deterministic MBID conflict auto-merge: requires MusicBrainz source,
			// high-confidence candidate (>=92), non-refresh, non-manual-review,
			// non-composite on both sides, and no prior manual rollback for this pair.
			if refreshOnly || status != "candidate" || manualOnly != 0 || score < 92 || p.Source != "musicbrainz" {
				return nil
			}
			targetID, targetErr := canonicalArtistID(ctx, tx, conflict.OwnerArtistID)
			if targetErr != nil || targetID == artistID {
				return targetErr
			}
			var targetName string
			if err = tx.QueryRowContext(ctx, `SELECT COALESCE(user_display_name,display_name) FROM artists WHERE id=?`, targetID).Scan(&targetName); err != nil {
				return err
			}
			if targetComp, tcErr := isCompositeArtistTx(ctx, tx, targetID, targetName); tcErr != nil || targetComp {
				return tcErr
			}
			if rolledBack, rbErr := hasRolledBackArtistMergePairTx(ctx, tx, artistID, targetID); rbErr != nil || rolledBack {
				return rbErr
			}
			opID, mergeErr := mergeArtistsWithTriggerTx(ctx, tx, artistID, targetID, MergeTriggerAutoMatch)
			if mergeErr != nil {
				return mergeErr
			}
			if _, err = tx.ExecContext(ctx, `UPDATE artist_match_candidates SET status=CASE WHEN external_id=? THEN 'confirmed' ELSE 'rejected' END WHERE artist_id=? AND source=? AND status='candidate'`, p.ExternalID, artistID, p.Source); err != nil {
				return err
			}
			if checkpoint != nil {
				if _, err = tx.ExecContext(ctx, `UPDATE artist_match_run_items SET matched_fact=1 WHERE id=?`, checkpoint.ItemID); err != nil {
					return err
				}
			}
			if err = tx.Commit(); err != nil {
				return err
			}
			outcome = ArtistBindResult{Merged: true, TargetArtistID: targetID, MergeOperationID: opID}
			return nil
		}
		if err = upsertExternalArtistProfile(ctx, tx, artistID, p); err != nil {
			return err
		}
		if p.Source == "musicbrainz" {
			if _, err = applyCanonicalDisplayNameTx(ctx, tx, artistID); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE artist_match_candidates SET status=CASE WHEN external_id=? THEN 'confirmed' ELSE 'rejected' END WHERE artist_id=? AND source=? AND status='candidate'`, p.ExternalID, artistID, p.Source); err != nil {
			return err
		}
		if checkpoint != nil {
			if _, err = tx.ExecContext(ctx, `UPDATE artist_match_run_items SET matched_fact=1 WHERE id=?`, checkpoint.ItemID); err != nil {
				return err
			}
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		outcome = ArtistBindResult{Bound: true, TargetArtistID: artistID}
		return nil
	})
	return outcome, err
}

func (s *Store) UpdateArtistMatchRunOutcomes(ctx context.Context, id int64, matched, review, noResult, skipped, failed int, current string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE artist_match_runs SET processed_artists=?,matched_artists=?,review_artists=?,failed_artists=?,no_result_artists=?,skipped_artists=?,current_artist=? WHERE id=? AND durable_version=0`, matched+review+noResult+skipped+failed, matched, review, failed, noResult, skipped, current, id)
	return err
}

// AutoBindArtistRunCandidate commits identity and recoverable matched fact in
// one transaction; item completion can follow after secondary sources finish.
func (s *Store) AutoBindArtistRunCandidate(ctx context.Context, artistID int64, p ExternalArtistProfile, c ArtistRunCheckpoint) (bool, error) {
	res, err := s.bindArtistCandidate(ctx, artistID, p, false, &c)
	return res.Bound || res.Merged, err
}

// AutoBindOrMergeArtistRunCandidate commits identity binding or deterministic
// conflict auto-merge with durable run checkpointing in one transaction.
func (s *Store) AutoBindOrMergeArtistRunCandidate(ctx context.Context, artistID int64, p ExternalArtistProfile, c ArtistRunCheckpoint) (ArtistBindResult, error) {
	return s.bindArtistCandidate(ctx, artistID, p, false, &c)
}
