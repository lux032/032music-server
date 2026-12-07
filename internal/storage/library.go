package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/tagclean"
)

type Library struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	RootPath string `json:"rootPath"`
}

type ArtworkInput struct {
	Hash, MIMEType, CachePath, SourceType, SourcePath string
	ByteSize                                          int64
}

type ImportInput struct {
	LibraryID               int64
	RelativePath            string
	FileSize, ModifiedAtNS  int64
	Metadata                metadata.AudioMetadata
	Artwork                 *ArtworkInput
	AudioProps              metadata.AudioProps
	HasExternalLRC          bool
	LegacyCreatorConversion bool
}

type ScanJob struct {
	ID                    int64  `json:"id"`
	LibraryID             int64  `json:"libraryId"`
	ScanType              string `json:"scanType"`
	ScanTypeLabel         string `json:"scanTypeLabel"`
	IsReleaseGroupRebuild bool   `json:"isReleaseGroupRebuild"`
	Status                string `json:"status"`
	DiscoveredFiles       int64  `json:"discoveredFiles"`
	ProcessedFiles        int64  `json:"processedFiles"`
	SkippedFiles          int64  `json:"skippedFiles"`
	RuleSkippedFiles      int64  `json:"ruleSkippedFiles"`
	FailedFiles           int64  `json:"failedFiles"`
	RecordedErrorCount    int64  `json:"recordedErrorCount"`
	DetailAvailable       bool   `json:"detailAvailable"`
	MissingFiles          int64  `json:"missingFiles"`
	CurrentRelativePath   string `json:"currentRelativePath"`
	ErrorMessage          string `json:"errorMessage"`
	CreatedAt             string `json:"createdAt"`
	StartedAt             string `json:"startedAt"`
	FinishedAt            string `json:"finishedAt"`
}

// ScanJobsPage holds one paginated slice of recent scan jobs (including both
// regular scans and release group rebuilds, distinguished by IsReleaseGroupRebuild).
type ScanJobsPage struct {
	Items  []ScanJob `json:"items"`
	Total  int       `json:"total"`
	Limit  int       `json:"limit"`
	Offset int       `json:"offset"`
}

// ScanErrorItem is one persisted file-level error from scan_errors enriched
// with Chinese error classification and sanitized diagnostic fields.
type ScanErrorItem struct {
	ID             int64  `json:"id"`
	ScanJobID      int64  `json:"scanJobId"`
	FilePath       string `json:"filePath"`
	ErrorCode      string `json:"errorCode"`
	ErrorCodeLabel string `json:"errorCodeLabel"`
	ErrorMessage   string `json:"errorMessage"`
	ReasonKind     string `json:"reasonKind"`
	ReasonLabel    string `json:"reasonLabel"`
	Summary        string `json:"summary"`
	CreatedAt      string `json:"createdAt"`
}

// ScanErrorsPage holds one paginated slice of scan_errors for a scan job,
// along with exact total count and aggregated reason summary across all errors
// of that scan job.
type ScanErrorsPage struct {
	Job             ScanJob                 `json:"job"`
	Items           []ScanErrorItem         `json:"items"`
	Total           int                     `json:"total"`
	RecordedTotal   int                     `json:"recordedTotal"`
	RunFailedCount  int                     `json:"runFailedCount"`
	DetailAvailable bool                    `json:"detailAvailable"`
	ReasonSummary   []DiagnosticReasonCount `json:"reasonSummary"`
	Limit           int                     `json:"limit"`
	Offset          int                     `json:"offset"`
}

type Artist struct {
	JoinPhrase *string `json:"joinPhrase,omitempty"`
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	ImageURL   string  `json:"imageUrl"`
	AlbumCount int64   `json:"albumCount"`
	TrackCount int64   `json:"trackCount"`
	IsFavorite bool    `json:"isFavorite"`
}

type Album struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	Genres      string `json:"genres"`
	ArtworkURL  string `json:"artworkUrl"`
	Year        int    `json:"year"`
	DiscCount   int    `json:"discCount"`
	TrackCount  int64  `json:"trackCount"`
	PerformedBy string `json:"performedBy"`
	AlbumType   string `json:"albumType"`
	// ReleaseKind 是生效发行类型：手动纠正 > 标签/外部补全 > 本地推断（见
	// release_kind.go）。AlbumType 保持原语义，不含推断。
	ReleaseKind string `json:"releaseKind"`
	// UserAlbumType 是手动纠正值（空 = 自动），只有专辑详情查询填充。
	UserAlbumType       string `json:"userAlbumType,omitempty"`
	Version             string `json:"version"`
	ReleaseDate         string `json:"releaseDate"`
	OriginalReleaseDate string `json:"originalReleaseDate"`
	Label               string `json:"label"`
	CatalogNumber       string `json:"catalogNumber"`
	Country             string `json:"country"`
	Review              string `json:"review"`
	Compilation         bool   `json:"compilation"`
	Live                bool   `json:"live"`
	Bootleg             bool   `json:"bootleg"`
	Formats             string `json:"formats"`
	TotalBytes          int64  `json:"totalBytes"`
	TotalSize           string `json:"totalSize"`
	AddedAt             string `json:"addedAt"`
	UpdatedAt           string `json:"updatedAt"`
	LastPlayedAt        string `json:"lastPlayedAt,omitempty"`
	IsFavorite          bool   `json:"isFavorite"`
	// HasCustomArtwork reports a user-uploaded custom cover (4.5.7); only the
	// album detail select fills it.
	HasCustomArtwork bool `json:"hasCustomArtwork,omitempty"`
	// AlbumArtists provides local browse links in display order.
	AlbumArtists []Artist `json:"-"`
	// Artists contains the credited album artists for API clients.
	Artists []ArtistRef `json:"artists,omitempty"`
}

type AlbumEdit struct {
	Title, PerformedBy, AlbumType, Version, ReleaseDate, OriginalReleaseDate string
	Label, CatalogNumber, Country, Review                                    string
	Year                                                                     int
	Compilation, Live, Bootleg                                               bool
	Genres                                                                   []string
}

type Track struct {
	Missing        bool   `json:"missing,omitempty"`
	ID             int64  `json:"id"`
	AlbumID        int64  `json:"albumId"`
	Title          string `json:"title"`
	Album          string `json:"album"`
	Artist         string `json:"artist"`
	Genres         string `json:"genres"`
	Composer       string `json:"composer"`
	Lyricist       string `json:"lyricist"`
	Arranger       string `json:"arranger"`
	TrackType      string `json:"trackType"`
	Container      string `json:"container"`
	MIMEType       string `json:"mimeType"`
	RelativePath   string `json:"relativePath"`
	ArtworkURL     string `json:"artworkUrl"`
	Year           int    `json:"year"`
	DiscNumber     int    `json:"discNumber"`
	TrackNumber    int    `json:"trackNumber"`
	FileSize       int64  `json:"fileSize"`
	DurationMillis int64  `json:"durationMillis"`
	StreamURL      string `json:"streamUrl"`
	AddedAt        string `json:"addedAt"`
	UpdatedAt      string `json:"updatedAt"`
	LastPlayedAt   string `json:"lastPlayedAt,omitempty"`
	PositionMillis int64  `json:"positionMillis"`
	PlayCount      int64  `json:"playCount"`
	IsFavorite     bool   `json:"isFavorite"`
	VersionCount   int    `json:"versionCount,omitempty"`
	TrackExtras
	Artists []Artist      `json:"artists,omitempty"`
	Credits []TrackCredit `json:"credits,omitempty"`
	// AlbumArtists are the credited artists of the track's album; only the
	// browse API fills them (AttachTrackAlbumArtistRefs).
	AlbumArtists []ArtistRef `json:"albumArtists,omitempty"`
}

type Filters struct {
	// PerformerOnly: 仅网页 handler 设置，永不从 query 解析。
	PerformerOnly                         bool
	Focus                                 TrackFocus
	Query, Genre, Sort, ArtistRole, Index string
	ArtistID, AlbumID                     int64
	Year, Limit, Offset                   int
	HideInstrumental, Favorite            bool
	favoriteOrder                         bool
	// Order overrides the natural direction of Sort ("asc"/"desc"; empty
	// keeps the historical order). Seed fixes the permutation of
	// Sort=="random". YearFrom/YearTo bound the album release year (tracks
	// use Focus.YearFrom/YearTo). Only the browse API and the web lists set
	// these; the legacy JSON list endpoints never parse them.
	Order            string
	Seed             int64
	YearFrom, YearTo int
}

func (s *Store) LibraryByRoot(ctx context.Context, root string) (Library, error) {
	var value Library
	err := s.db.QueryRowContext(ctx, `SELECT id, name, root_path FROM libraries WHERE root_path = ?`, root).Scan(&value.ID, &value.Name, &value.RootPath)
	if err != nil {
		return Library{}, fmt.Errorf("query library: %w", err)
	}
	return value, nil
}

type ScanFileSnapshot struct {
	AudioFileID       int64
	FileSize          int64
	ModifiedAtNS      int64
	AudioProbeVersion int
	HasExternalLRC    bool
	Status            string
	HasDuration       bool
}

type ExternalLRCUpdate struct {
	AudioFileID    int64
	HasExternalLRC bool
}

// LoadScanFileSnapshot loads all existing audio file metadata for a library in
// one query so incremental scans classify unchanged files in memory instead of
// issuing per-file SELECT/UPDATE round-trips.
func (s *Store) LoadScanFileSnapshot(ctx context.Context, libraryID int64) (map[string]ScanFileSnapshot, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT af.id,af.relative_path,af.file_size,af.modified_at_ns,af.audio_probe_version,af.has_external_lrc,af.status,(t.duration_ms IS NOT NULL) FROM audio_files af LEFT JOIN tracks t ON t.id=af.track_id WHERE af.library_id=?`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]ScanFileSnapshot)
	for rows.Next() {
		var rel string
		var snap ScanFileSnapshot
		var hasLRC, hasDur int
		if err = rows.Scan(&snap.AudioFileID, &rel, &snap.FileSize, &snap.ModifiedAtNS, &snap.AudioProbeVersion, &hasLRC, &snap.Status, &hasDur); err != nil {
			return nil, err
		}
		snap.HasExternalLRC = hasLRC != 0
		snap.HasDuration = hasDur != 0
		out[rel] = snap
	}
	return out, rows.Err()
}

// BatchUpdateExternalLRC updates has_external_lrc in bounded chunks for
// unchanged audio files whose sibling .lrc state changed.
func (s *Store) BatchUpdateExternalLRC(ctx context.Context, updates []ExternalLRCUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	var enableIDs, disableIDs []int64
	for _, u := range updates {
		if u.HasExternalLRC {
			enableIDs = append(enableIDs, u.AudioFileID)
		} else {
			disableIDs = append(disableIDs, u.AudioFileID)
		}
	}
	apply := func(ids []int64, val int) error {
		for start := 0; start < len(ids); start += purgeChunk {
			chunk := ids[start:min(start+purgeChunk, len(ids))]
			tx, err := s.beginWrite(ctx)
			if err != nil {
				return err
			}
			placeholders, args := inClause(chunk)
			execArgs := append([]any{val}, args...)
			if _, err = tx.ExecContext(ctx, `UPDATE audio_files SET has_external_lrc=? WHERE id IN (`+placeholders+`)`, execArgs...); err != nil {
				tx.Rollback()
				return err
			}
			if err = tx.Commit(); err != nil {
				return err
			}
		}
		return nil
	}
	if err := apply(enableIDs, 1); err != nil {
		return err
	}
	return apply(disableIDs, 0)
}

func (s *Store) AudioFileUnchanged(ctx context.Context, libraryID int64, relativePath string, size, modified int64) (bool, error) {
	var unchanged bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audio_files af JOIN tracks t ON t.id=af.track_id WHERE af.library_id=? AND af.relative_path=? AND af.file_size=? AND af.modified_at_ns=? AND af.status='available' AND t.duration_ms IS NOT NULL)`, libraryID, relativePath, size, modified).Scan(&unchanged)
	return unchanged, err
}

const AudioProbeVersion = 1

func (s *Store) AudioProbeNeeded(ctx context.Context, libraryID int64, relativePath string) (bool, error) {
	var needed bool
	err := s.db.QueryRowContext(ctx, `SELECT audio_probe_version < ? FROM audio_files WHERE library_id=? AND relative_path=?`, AudioProbeVersion, libraryID, relativePath).Scan(&needed)
	return needed, err
}
func (s *Store) UpdateAudioProbe(ctx context.Context, libraryID int64, relativePath string, props metadata.AudioProps, lrc bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE audio_files SET codec=?,sample_rate=?,bit_depth=?,bitrate=?,channels=?,audio_probe_version=?,has_external_lrc=? WHERE library_id=? AND relative_path=?`, nullableString(props.Codec), nullableInt(props.SampleRate), nullableInt(props.BitDepth), nullableInt(props.BitrateKbps), nullableInt(props.Channels), AudioProbeVersion, boolInt(lrc), libraryID, relativePath)
	return err
}
func nullableInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}
func nullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}
func (s *Store) TouchAudioFile(ctx context.Context, libraryID int64, relativePath string, lrc bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE audio_files SET status='available', has_external_lrc=?,last_scanned_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE library_id=? AND relative_path=?`, boolInt(lrc), libraryID, relativePath)
	return err
}

func (s *Store) CreateScanJob(ctx context.Context, libraryID int64, scanType string) (int64, error) {
	result, err := s.db.ExecContext(ctx, `INSERT INTO scan_jobs(library_id,scan_type,status) VALUES(?,?,'queued')`, libraryID, scanType)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func (s *Store) StartScanJob(ctx context.Context, id, discovered int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE scan_jobs SET status='running', discovered_files=?, started_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, discovered, id)
	return err
}

func (s *Store) UpdateScanJob(ctx context.Context, id, processed, skipped, failed int64, current string) error {
	return s.UpdateScanJobProgress(ctx, id, processed, skipped, 0, failed, current)
}

func (s *Store) UpdateScanJobProgress(ctx context.Context, id, processed, skipped, ruleSkipped, failed int64, current string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE scan_jobs SET processed_files=?,skipped_files=?,rule_skipped_files=?,failed_files=?,current_relative_path=? WHERE id=?`, processed, skipped, ruleSkipped, failed, current, id)
	return err
}

// ScanJobTypeLabel returns a concise Chinese display label for a scan job,
// distinguishing release group rebuild scans from regular full/incremental scans.
func ScanJobTypeLabel(scanType string, isReleaseGroupRebuild bool) string {
	if isReleaseGroupRebuild {
		return "发行组身份重建"
	}
	switch strings.ToLower(strings.TrimSpace(scanType)) {
	case "full":
		return "全量扫描"
	case "incremental":
		return "增量扫描"
	default:
		return "曲库扫描"
	}
}

// ScanErrorCodeLabel maps scanner error codes into natural Chinese labels.
func ScanErrorCodeLabel(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "metadata_failed":
		return "元数据读取失败"
	case "import_failed":
		return "曲目入库失败"
	case "stat_failed":
		return "文件信息读取失败"
	case "probe_failed", "audio_probe":
		return "音频属性探测失败"
	case "permission_denied":
		return "无访问权限"
	case "read_failed", "read_error":
		return "文件读取失败"
	case "tag_read", "tag_failed":
		return "音频标签读取失败"
	case "artwork_failed":
		return "封面缓存失败"
	case "":
		return "未知错误"
	default:
		return "文件扫描失败"
	}
}

func classifyScanError(code, sanitizedMsg string) DiagnosticReason {
	reason := ClassifyDiagnosticError(sanitizedMsg)
	if reason.Kind != DiagnosticReasonUnknown {
		return reason
	}
	label := ScanErrorCodeLabel(code)
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "import_failed":
		reason.Kind = DiagnosticReasonStorageError
		reason.Label = "存储异常"
		if sanitizedMsg != "" {
			reason.Summary = label + "：" + SanitizeAndTruncateError(sanitizedMsg, 80)
		} else {
			reason.Summary = label
		}
	case "metadata_failed", "stat_failed", "probe_failed", "audio_probe", "permission_denied", "read_failed", "read_error", "tag_read", "tag_failed", "artwork_failed":
		reason.Kind = DiagnosticReasonFileRead
		reason.Label = "文件读取失败"
		if sanitizedMsg != "" {
			reason.Summary = label + "：" + SanitizeAndTruncateError(sanitizedMsg, 80)
		} else {
			reason.Summary = label
		}
	}
	return reason
}

const scanJobSelectSQL = `SELECT j.id,j.library_id,j.scan_type,j.status,j.discovered_files,j.processed_files,j.skipped_files,j.rule_skipped_files,j.failed_files,j.missing_files,j.current_relative_path,j.error_message,j.created_at,j.started_at,j.finished_at,CASE WHEN j.is_release_group_rebuild=1 OR rgr.scan_job_id IS NOT NULL THEN 1 ELSE 0 END,(SELECT COUNT(*) FROM scan_errors e WHERE e.scan_job_id=j.id) FROM scan_jobs j LEFT JOIN release_group_rebuild rgr ON rgr.scan_job_id=j.id`

func scanScanJob(scanner interface{ Scan(...any) error }) (ScanJob, error) {
	var j ScanJob
	var current, message, created, started, finished sql.NullString
	var isRG int
	err := scanner.Scan(
		&j.ID, &j.LibraryID, &j.ScanType, &j.Status,
		&j.DiscoveredFiles, &j.ProcessedFiles, &j.SkippedFiles, &j.RuleSkippedFiles,
		&j.FailedFiles, &j.MissingFiles,
		&current, &message, &created, &started, &finished,
		&isRG, &j.RecordedErrorCount,
	)
	if err != nil {
		return j, err
	}
	j.IsReleaseGroupRebuild = isRG != 0
	j.ScanTypeLabel = ScanJobTypeLabel(j.ScanType, j.IsReleaseGroupRebuild)
	j.DetailAvailable = j.FailedFiles == 0 || j.RecordedErrorCount > 0
	j.CurrentRelativePath = current.String
	j.ErrorMessage = SanitizeAndTruncateError(message.String, DefaultDiagnosticErrorMaxRunes)
	j.CreatedAt = created.String
	j.StartedAt = started.String
	j.FinishedAt = finished.String
	return j, nil
}

func (s *Store) AddScanError(ctx context.Context, id int64, relative, code, message string) error {
	sanitized := SanitizeAndTruncateError(message, DefaultDiagnosticErrorMaxRunes)
	_, err := s.db.ExecContext(ctx, `INSERT INTO scan_errors(scan_job_id,relative_path,error_code,message) VALUES(?,?,?,?)`, id, relative, code, sanitized)
	return err
}

func (s *Store) FinishScanJob(ctx context.Context, id int64, status string, missing int64, message string) error {
	sanitized := SanitizeAndTruncateError(message, DefaultDiagnosticErrorMaxRunes)
	_, err := s.db.ExecContext(ctx, `UPDATE scan_jobs SET status=?,missing_files=?,error_message=NULLIF(?,''),current_relative_path=NULL,finished_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, status, missing, sanitized, id)
	return err
}

func (s *Store) ScanJobByID(ctx context.Context, id int64) (ScanJob, error) {
	return scanScanJob(s.db.QueryRowContext(ctx, scanJobSelectSQL+` WHERE j.id=?`, id))
}

func (s *Store) LatestScanJob(ctx context.Context) (ScanJob, error) {
	return scanScanJob(s.db.QueryRowContext(ctx, scanJobSelectSQL+` ORDER BY j.id DESC LIMIT 1`))
}

// LatestRegularScanJob returns the most recent scan job excluding release group
// identity rebuilds (persisted scan_jobs.is_release_group_rebuild or active
// release_group_rebuild.scan_job_id link).
func (s *Store) LatestRegularScanJob(ctx context.Context) (ScanJob, error) {
	return scanScanJob(s.db.QueryRowContext(ctx, scanJobSelectSQL+` WHERE j.is_release_group_rebuild=0 AND rgr.scan_job_id IS NULL ORDER BY j.id DESC LIMIT 1`))
}

// LatestFinishedRegularScanJob returns the most recent terminal regular scan job
// (completed, failed, or cancelled) excluding release group identity rebuilds.
func (s *Store) LatestFinishedRegularScanJob(ctx context.Context) (ScanJob, error) {
	return scanScanJob(s.db.QueryRowContext(ctx, scanJobSelectSQL+` WHERE j.is_release_group_rebuild=0 AND rgr.scan_job_id IS NULL AND j.status IN ('completed','failed','cancelled') ORDER BY j.id DESC LIMIT 1`))
}

// ListRecentScanJobs returns paginated recent scan jobs (both regular scans and
// release group rebuilds, clearly tagged via IsReleaseGroupRebuild & ScanTypeLabel).
func (s *Store) ListRecentScanJobs(ctx context.Context, limit, offset int) (ScanJobsPage, error) {
	if limit <= 0 {
		limit = 15
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	page := ScanJobsPage{
		Items:  make([]ScanJob, 0),
		Limit:  limit,
		Offset: offset,
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scan_jobs`).Scan(&page.Total); err != nil {
		return page, err
	}
	if page.Total == 0 {
		return page, nil
	}
	rows, err := s.db.QueryContext(ctx, scanJobSelectSQL+` ORDER BY j.id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		job, scanErr := scanScanJob(rows)
		if scanErr != nil {
			return page, scanErr
		}
		page.Items = append(page.Items, job)
	}
	return page, rows.Err()
}

// ListScanErrorsPage returns one paginated slice of scan_errors for scanJobID
// (using idx_scan_errors_job(scan_job_id, id)), exact total count, Chinese
// error code labels, double-boundary sanitized error messages, and reason summary
// grouped across all errors of that scan job.
func (s *Store) ListScanErrorsPage(ctx context.Context, scanJobID int64, limit, offset int) (ScanErrorsPage, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	job, err := s.ScanJobByID(ctx, scanJobID)
	if err != nil {
		return ScanErrorsPage{}, err
	}
	var total int
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scan_errors WHERE scan_job_id=?`, scanJobID).Scan(&total); err != nil {
		return ScanErrorsPage{}, err
	}
	page := ScanErrorsPage{
		Job:             job,
		Items:           make([]ScanErrorItem, 0),
		Total:           total,
		RecordedTotal:   total,
		RunFailedCount:  int(job.FailedFiles),
		DetailAvailable: job.FailedFiles == 0 || total > 0,
		ReasonSummary:   make([]DiagnosticReasonCount, 0),
		Limit:           limit,
		Offset:          offset,
	}
	if total == 0 {
		return page, nil
	}

	// Build ReasonSummary across all errors of this scan_job_id.
	sumRows, err := s.db.QueryContext(ctx, `SELECT error_code,message FROM scan_errors WHERE scan_job_id=? ORDER BY id ASC`, scanJobID)
	if err != nil {
		return page, err
	}
	counts := make(map[string]*DiagnosticReasonCount)
	for sumRows.Next() {
		var code, rawMsg string
		if scanErr := sumRows.Scan(&code, &rawMsg); scanErr != nil {
			sumRows.Close()
			return page, scanErr
		}
		sanitized := SanitizeAndTruncateError(rawMsg, DefaultDiagnosticErrorMaxRunes)
		reason := classifyScanError(code, sanitized)
		entry, ok := counts[reason.Kind]
		if !ok {
			entry = &DiagnosticReasonCount{Kind: reason.Kind, Label: reason.Label}
			counts[reason.Kind] = entry
		}
		entry.Count++
	}
	if err = sumRows.Err(); err != nil {
		sumRows.Close()
		return page, err
	}
	sumRows.Close()

	summary := make([]DiagnosticReasonCount, 0, len(counts))
	for _, entry := range counts {
		summary = append(summary, *entry)
	}
	sort.Slice(summary, func(i, j int) bool {
		if summary[i].Count != summary[j].Count {
			return summary[i].Count > summary[j].Count
		}
		pi, pj := diagReasonPriority[summary[i].Kind], diagReasonPriority[summary[j].Kind]
		if pi != pj {
			return pi < pj
		}
		return summary[i].Kind < summary[j].Kind
	})
	page.ReasonSummary = summary

	rows, err := s.db.QueryContext(ctx, `SELECT id,scan_job_id,relative_path,error_code,message,created_at FROM scan_errors WHERE scan_job_id=? ORDER BY id ASC LIMIT ? OFFSET ?`, scanJobID, limit, offset)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ScanErrorItem
		var rawMsg string
		if scanErr := rows.Scan(&item.ID, &item.ScanJobID, &item.FilePath, &item.ErrorCode, &rawMsg, &item.CreatedAt); scanErr != nil {
			return page, scanErr
		}
		item.ErrorCodeLabel = ScanErrorCodeLabel(item.ErrorCode)
		item.ErrorMessage = SanitizeAndTruncateError(rawMsg, DefaultDiagnosticErrorMaxRunes)
		reason := classifyScanError(item.ErrorCode, item.ErrorMessage)
		item.ReasonKind = reason.Kind
		item.ReasonLabel = reason.Label
		item.Summary = reason.Summary
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

// ImportResult reports the per-track outcome of ImportTrackBatchDetailed.
// RuleSkipped is true when an active album_key_rules(action='delete') or
// track_delete_rules rule suppressed importing the track (with Err == nil).
// AlbumID, NewTrack, and NewAlbum identify newly created rows for ingest
// delta consumers without miscounting rescans, tag updates, or recoveries.
type ImportResult struct {
	RuleSkipped bool
	AlbumID     int64
	NewTrack    bool
	NewAlbum    bool
	Err         error
}

type importBatchState struct {
	artists       map[string]int64
	touchedAlbums map[int64]struct{}
}

func (s *Store) ImportTrack(ctx context.Context, input ImportInput) error {
	results, err := s.ImportTrackBatchDetailed(ctx, []ImportInput{input})
	if err != nil {
		return err
	}
	if len(results) > 0 {
		return results[0].Err
	}
	return nil
}

// ImportTrackBatch imports a batch of scanned tracks in one write transaction
// and returns per-item errors (compatible wrapper over ImportTrackBatchDetailed).
func (s *Store) ImportTrackBatch(ctx context.Context, inputs []ImportInput) ([]error, error) {
	results, err := s.ImportTrackBatchDetailed(ctx, inputs)
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, nil
	}
	errs := make([]error, len(results))
	for i, r := range results {
		errs[i] = r.Err
	}
	return errs, nil
}

// ImportTrackBatchDetailed imports a batch of scanned tracks in one write
// transaction acquired upfront via beginWrite. Each track is isolated with a
// SAVEPOINT so a single failure rolls back only that track; canonical artist
// lookups are cached across successful tracks in the batch, and file-sourced
// album release group refreshes run once per affected album at the end of the
// batch. Tracks suppressed by an active album delete rule return
// ImportResult{RuleSkipped: true} without modifying any library rows.
func (s *Store) ImportTrackBatchDetailed(ctx context.Context, inputs []ImportInput) ([]ImportResult, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	batch := &importBatchState{
		artists:       make(map[string]int64, len(inputs)*2),
		touchedAlbums: make(map[int64]struct{}, len(inputs)),
	}
	results := make([]ImportResult, len(inputs))
	for i, input := range inputs {
		if _, err = tx.ExecContext(ctx, `SAVEPOINT import_track`); err != nil {
			return nil, err
		}
		trackArtists := make(map[string]int64)
		trackAlbums := make(map[int64]struct{}, 2)
		res, trackErr := importTrackTx(ctx, tx, input, batch.artists, trackArtists, trackAlbums)
		if trackErr != nil {
			if _, rbErr := tx.ExecContext(ctx, `ROLLBACK TO import_track`); rbErr != nil {
				return nil, rbErr
			}
			if _, relErr := tx.ExecContext(ctx, `RELEASE import_track`); relErr != nil {
				return nil, relErr
			}
			results[i] = ImportResult{Err: trackErr}
			continue
		}
		if _, err = tx.ExecContext(ctx, `RELEASE import_track`); err != nil {
			return nil, err
		}
		results[i] = res
		for k, id := range trackArtists {
			batch.artists[k] = id
		}
		for albumID := range trackAlbums {
			batch.touchedAlbums[albumID] = struct{}{}
		}
	}

	if len(batch.touchedAlbums) > 0 {
		albumIDs := make([]int64, 0, len(batch.touchedAlbums))
		for albumID := range batch.touchedAlbums {
			albumIDs = append(albumIDs, albumID)
		}
		if err = refreshAlbumFileReleaseGroupsByIDs(ctx, tx, albumIDs); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return results, nil
}

func importTrackTx(ctx context.Context, tx *sql.Tx, input ImportInput, batchArtists, trackArtists map[string]int64, trackAlbums map[int64]struct{}) (ImportResult, error) {
	// File-level single-track delete rules take effect even when callers invoke
	// ImportTrack directly or concurrently with a track deletion.
	trackBlocked, err := hasTrackDeleteRule(ctx, tx, input.LibraryID, input.RelativePath)
	if err != nil {
		return ImportResult{}, fmt.Errorf("track delete rule: %w", err)
	}
	if trackBlocked {
		return ImportResult{RuleSkipped: true}, nil
	}
	input.Metadata.Artists = metadata.ArtistNames(input.Metadata.Raw, input.Metadata.Artists)
	input.Metadata.AlbumArtists = metadata.AlbumArtistNames(input.Metadata.Raw, input.Metadata.AlbumArtists)
	m := input.Metadata
	groupDir := AlbumFolder(input.RelativePath)
	groupKey := metadata.Normalize(groupDir) + "|" + metadata.Normalize(m.Album) + "|" + strconv.Itoa(m.Year)
	discCount := m.DiscTotal
	if discCount < m.DiscNumber {
		discCount = m.DiscNumber
	}
	if discCount < 1 {
		discCount = 1
	}
	performedBy := strings.Join(m.AlbumArtists, ", ")
	label := rawFirst(m.Raw, "LABEL", "ORGANIZATION", "PUBLISHER")
	catalog := rawFirst(m.Raw, "CATALOGNUMBER", "CATALOG NUMBER", "CATALOGID")
	version := rawFirst(m.Raw, "VERSION", "ALBUMVERSION", "EDITION")
	country := rawFirst(m.Raw, "RELEASECOUNTRY", "COUNTRY")
	releaseDate := rawFirst(m.Raw, "DATE", "RELEASEDATE")
	originalDate := rawFirst(m.Raw, "ORIGINALDATE", "ORIGINALYEAR")
	albumType, albumTypeTagged := inferAlbumType(m.Raw)
	albumTypeSource := ""
	if albumTypeTagged {
		albumTypeSource = albumTypeSourceTag
	}
	// A merge/delete made in the library outlives rescans: the grouping key
	// either points at the merged album or marks the files as removed.
	rule, hasRule, err := lookupAlbumKeyRule(ctx, tx, input.LibraryID, groupKey)
	if err != nil {
		return ImportResult{}, fmt.Errorf("album key rule: %w", err)
	}
	if hasRule && rule.action == "delete" {
		return ImportResult{RuleSkipped: true}, nil
	}
	var albumID int64
	var newAlbum bool
	if hasRule && rule.action == "merge" {
		if err = tx.QueryRowContext(ctx, `SELECT id FROM albums WHERE id=?`, rule.target).Scan(&albumID); err != nil {
			return ImportResult{}, fmt.Errorf("merged album %d: %w", rule.target, err)
		}
	} else if albumID, newAlbum, err = upsertScannedAlbum(ctx, tx, input.LibraryID, groupKey, m, discCount, performedBy, albumType, albumTypeSource, version, releaseDate, originalDate, label, catalog, country, batchArtists, trackArtists); err != nil {
		return ImportResult{}, err
	}

	// Set artist reading_name from sort tags (only when single artist to avoid misattribution)
	if m.AlbumArtistSort != "" && len(m.AlbumArtists) == 1 {
		ids, idErr := ensureArtistsCached(ctx, tx, m.AlbumArtists, batchArtists, trackArtists)
		if idErr != nil {
			return ImportResult{}, idErr
		}
		if len(ids) == 1 {
			if _, err = tx.ExecContext(ctx, `UPDATE artists SET reading_name=? WHERE id=? AND reading_name IS NULL`, m.AlbumArtistSort, ids[0]); err != nil {
				return ImportResult{}, err
			}
		}
	}
	if m.ArtistSort != "" && len(m.Artists) == 1 {
		trackArtistIDs, taErr := ensureArtistsCached(ctx, tx, m.Artists, batchArtists, trackArtists)
		if taErr == nil && len(trackArtistIDs) == 1 {
			if _, err = tx.ExecContext(ctx, `UPDATE artists SET reading_name=? WHERE id=? AND reading_name IS NULL`, m.ArtistSort, trackArtistIDs[0]); err != nil {
				return ImportResult{}, err
			}
		}
	}
	var newTrack bool
	if err = importTrackIntoAlbum(ctx, tx, input, albumID, batchArtists, trackArtists, trackAlbums, &newTrack); err != nil {
		return ImportResult{}, err
	}
	return ImportResult{
		AlbumID:  albumID,
		NewTrack: newTrack,
		NewAlbum: newAlbum,
	}, nil
}

// upsertScannedAlbum creates or refreshes the album for a grouping key and
// rewrites its album artists from the file tags.
func upsertScannedAlbum(ctx context.Context, tx *sql.Tx, libraryID int64, groupKey string, m metadata.AudioMetadata, discCount int, performedBy, albumType, albumTypeSource, version, releaseDate, originalDate, label, catalog, country string, batchArtists, trackArtists map[string]int64) (int64, bool, error) {
	var existingID int64
	checkErr := tx.QueryRowContext(ctx, `SELECT id FROM albums WHERE library_id=? AND grouping_key=?`, libraryID, groupKey).Scan(&existingID)
	if checkErr != nil && !errors.Is(checkErr, sql.ErrNoRows) {
		return 0, false, checkErr
	}
	isNewAlbum := errors.Is(checkErr, sql.ErrNoRows)

	// Tag-missing values normally keep the previously stored one (COALESCE),
	// but a stored value still containing NUL/C0 control characters (D-9) is
	// known-dirty and is replaced even by NULL: keeping it would pin the
	// dirty value forever because the cleaned tag now reads empty.
	tagColumnUpdate := func(column string) string {
		return column + `=CASE WHEN excluded.` + column + ` IS NOT NULL OR ` + tagValueDirtySQL(`albums.`+column) + ` THEN excluded.` + column + ` ELSE albums.` + column + ` END`
	}
	// 发行类型：文件没有类型标签时不覆盖外部补全写入的类型。
	keepEnrichedType := `excluded.album_type_source IS NULL AND albums.album_type_source='` + albumTypeSourceEnrichment + `'`
	_, err := tx.ExecContext(ctx, `INSERT INTO albums(library_id,title,sort_title,grouping_key,release_year,disc_count,performed_by,album_type,album_type_source,version,release_date,original_release_date,label,catalog_number,country,is_compilation,is_live,is_bootleg) VALUES(?,?,?,?,NULLIF(?,0),?,?,?,NULLIF(?,''),?,NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),?,?,?) ON CONFLICT(library_id,grouping_key) DO UPDATE SET title=excluded.title,sort_title=excluded.sort_title,release_year=excluded.release_year,disc_count=MAX(albums.disc_count,excluded.disc_count),performed_by=excluded.performed_by,album_type=CASE WHEN `+keepEnrichedType+` THEN albums.album_type ELSE excluded.album_type END,album_type_source=CASE WHEN `+keepEnrichedType+` THEN albums.album_type_source ELSE excluded.album_type_source END,`+tagColumnUpdate("version")+`,`+tagColumnUpdate("release_date")+`,`+tagColumnUpdate("original_release_date")+`,`+tagColumnUpdate("label")+`,`+tagColumnUpdate("catalog_number")+`,`+tagColumnUpdate("country")+`,is_compilation=excluded.is_compilation,is_live=excluded.is_live,is_bootleg=excluded.is_bootleg,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`, libraryID, m.Album, metadata.Normalize(m.Album), groupKey, m.Year, discCount, performedBy, albumType, albumTypeSource, version, releaseDate, originalDate, label, catalog, country, boolInt(albumType == "compilation"), boolInt(albumType == "live"), boolInt(albumType == "bootleg"))
	if err != nil {
		return 0, false, fmt.Errorf("upsert album: %w", err)
	}
	var albumID int64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM albums WHERE library_id=? AND grouping_key=?`, libraryID, groupKey).Scan(&albumID); err != nil {
		return 0, false, err
	}
	albumArtistIDs, err := ensureArtistsCached(ctx, tx, m.AlbumArtists, batchArtists, trackArtists)
	if err != nil {
		return 0, false, err
	}
	albumArtistIDs, albumExpanded, err := expandActiveCreditSplitsTx(ctx, tx, albumArtistIDs)
	if err != nil {
		return 0, false, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM album_artists WHERE album_id=?`, albumID); err != nil {
		return 0, false, err
	}
	for i, id := range albumArtistIDs {
		if _, err = tx.ExecContext(ctx, `INSERT INTO album_artists(album_id,artist_id,position) VALUES(?,?,?)`, albumID, id, i); err != nil {
			return 0, false, err
		}
	}
	var credit any
	if !albumExpanded {
		credit = scannedArtistCredit(m.Raw, m.AlbumArtists, albumArtistIDs, true)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE albums SET artist_credit=? WHERE id=? AND artist_credit IS NOT ?`, credit, albumID, credit); err != nil {
		return 0, false, err
	}
	return albumID, isNewAlbum, nil
}

// importTrackIntoAlbum writes the track, its file row and its relations into
// the resolved album within the caller's transaction (without committing tx).
func importTrackIntoAlbum(ctx context.Context, tx *sql.Tx, input ImportInput, albumID int64, batchArtists, trackArtists map[string]int64, trackAlbums map[int64]struct{}, newTrack *bool) error {
	m := input.Metadata
	var err error

	// Derive sort/reading keys
	trackSortTitle := metadata.Normalize(m.Title)
	trackReadingTitle := m.TitleSort // from TITLESORT tag (furigana/romaji)
	albumReadingTitle := m.AlbumSort // from ALBUMSORT tag

	var trackID, previousAlbumID int64
	err = tx.QueryRowContext(ctx, `SELECT af.track_id,t.album_id FROM audio_files af JOIN tracks t ON t.id=af.track_id WHERE af.library_id=? AND af.relative_path=?`, input.LibraryID, input.RelativePath).Scan(&trackID, &previousAlbumID)
	if err == sql.ErrNoRows || trackID == 0 {
		if newTrack != nil {
			*newTrack = true
		}
		result, e := tx.ExecContext(ctx, `INSERT INTO tracks(album_id,title,sort_title,reading_title,disc_number,track_number,duration_ms,release_date,composer,lyricist,arranger,track_type,lyrics) VALUES(?,?,?,NULLIF(?,''),?,?,?,NULLIF(?,''),?,?,?,?,?)`, albumID, m.Title, trackSortTitle, trackReadingTitle, m.DiscNumber, m.TrackNumber, m.DurationMillis, yearDate(m.Year), m.Composer, m.Lyricist, m.Arranger, m.TrackType, m.Lyrics)
		if e != nil {
			return e
		}
		trackID, _ = result.LastInsertId()
	} else if err != nil {
		return err
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE tracks SET album_id=?,title=?,sort_title=?,reading_title=NULLIF(?,''),disc_number=?,track_number=?,duration_ms=?,release_date=NULLIF(?,''),composer=?,lyricist=?,arranger=?,track_type=?,lyrics=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, albumID, m.Title, trackSortTitle, trackReadingTitle, m.DiscNumber, m.TrackNumber, m.DurationMillis, yearDate(m.Year), m.Composer, m.Lyricist, m.Arranger, m.TrackType, m.Lyrics, trackID)
		if err != nil {
			return err
		}
	}

	// Update album reading_title from sort tags
	if albumReadingTitle != "" {
		if _, err = tx.ExecContext(ctx, `UPDATE albums SET reading_title=? WHERE id=? AND reading_title IS NULL`, albumReadingTitle, albumID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audio_files(library_id,track_id,relative_path,file_size,modified_at_ns,container,mime_type,codec,sample_rate,bit_depth,bitrate,channels,audio_probe_version,has_external_lrc,status,last_scanned_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,'available',strftime('%Y-%m-%dT%H:%M:%fZ','now')) ON CONFLICT(library_id,relative_path) DO UPDATE SET track_id=excluded.track_id,file_size=excluded.file_size,modified_at_ns=excluded.modified_at_ns,container=excluded.container,mime_type=excluded.mime_type,codec=excluded.codec,sample_rate=excluded.sample_rate,bit_depth=excluded.bit_depth,bitrate=excluded.bitrate,channels=excluded.channels,audio_probe_version=excluded.audio_probe_version,has_external_lrc=excluded.has_external_lrc,status='available',last_scanned_at=excluded.last_scanned_at,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`, input.LibraryID, trackID, input.RelativePath, input.FileSize, input.ModifiedAtNS, m.Container, m.MIMEType, nullableString(input.AudioProps.Codec), nullableInt(input.AudioProps.SampleRate), nullableInt(input.AudioProps.BitDepth), nullableInt(input.AudioProps.BitrateKbps), nullableInt(input.AudioProps.Channels), AudioProbeVersion, boolInt(input.HasExternalLRC))
	if err != nil {
		return err
	}
	var audioID int64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM audio_files WHERE library_id=? AND relative_path=?`, input.LibraryID, input.RelativePath).Scan(&audioID); err != nil {
		return err
	}

	if _, err = tx.ExecContext(ctx, `DELETE FROM track_artists WHERE track_id=?`, trackID); err != nil {
		return err
	}
	// Primary performing artists
	artistIDs, err := ensureArtistsCached(ctx, tx, m.Artists, batchArtists, trackArtists)
	if err != nil {
		return err
	}
	for i, id := range artistIDs {
		if _, err = tx.ExecContext(ctx, `INSERT INTO track_artists(track_id,artist_id,position,role) VALUES(?,?,?,?)`, trackID, id, i, "primary"); err != nil {
			return err
		}
	}
	credit := scannedArtistCredit(m.Raw, m.Artists, artistIDs, false)
	if _, err = tx.ExecContext(ctx, `UPDATE tracks SET artist_credit=? WHERE id=? AND artist_credit IS NOT ?`, credit, trackID, credit); err != nil {
		return err
	}
	if err = capturePrimaryArtistBase(ctx, tx, trackID); err != nil {
		return err
	}
	if expandedPrimary, changed, expErr := expandActiveCreditSplitsTx(ctx, tx, artistIDs); expErr != nil {
		return expErr
	} else if changed {
		if _, err = tx.ExecContext(ctx, `DELETE FROM track_artists WHERE track_id=? AND role='primary'`, trackID); err != nil {
			return err
		}
		for i, id := range expandedPrimary {
			if _, err = tx.ExecContext(ctx, `INSERT INTO track_artists(track_id,artist_id,position,role) VALUES(?,?,?,?)`, trackID, id, i, "primary"); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE tracks SET artist_credit=NULL WHERE id=? AND artist_credit IS NOT NULL`, trackID); err != nil {
			return err
		}
		artistIDs = expandedPrimary
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM audio_file_artist_identities WHERE audio_file_id=?`, audioID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM audio_file_identity_checks WHERE audio_file_id=?`, audioID); err != nil {
		return err
	}
	if !m.UnsafeIdentity {
		if _, err = tx.ExecContext(ctx, `DELETE FROM audio_file_artist_reverify WHERE audio_file_id=?`, audioID); err != nil {
			return err
		}
	}
	type fileRoleIdentity struct {
		artistID int64
		role     string
		mbid     string
		status   string
	}
	var identityRows []fileRoleIdentity
	var identityChecksDDL string
	_ = tx.QueryRowContext(ctx, `SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='table' AND name='audio_file_identity_checks'`).Scan(&identityChecksDDL)
	supportsAlbumArtistIdentity := strings.Contains(identityChecksDDL, "'album_artist'")

	roleCheckStatus := map[string]string{
		"primary":  "verified",
		"composer": "verified",
		"lyricist": "verified",
		"arranger": "verified",
		"producer": "verified",
	}
	if supportsAlbumArtistIdentity {
		roleCheckStatus["album_artist"] = "verified"
	}
	recordRoleIdentities := func(role string, roleIDs []int64, rawNames []string, rawProven bool, mbids []string, hasTag bool) error {
		if !m.UnsafeIdentity && len(roleIDs) > 0 && rawProven && len(mbids) > 0 && len(rawNames) == len(mbids) {
			rawIDs, rErr := ensureArtistsCached(ctx, tx, rawNames, batchArtists, trackArtists)
			if rErr != nil {
				return rErr
			}
			if len(rawIDs) == len(mbids) && sameUniqueArtistSet(roleIDs, rawIDs) {
				for i, id := range rawIDs {
					identityRows = append(identityRows, fileRoleIdentity{artistID: id, role: role, mbid: mbids[i], status: "valid"})
				}
				return nil
			}
		}
		if hasTag || m.UnsafeIdentity {
			roleCheckStatus[role] = "blocked"
			seen := map[int64]bool{}
			for _, id := range roleIDs {
				if seen[id] {
					continue
				}
				seen[id] = true
				identityRows = append(identityRows, fileRoleIdentity{artistID: id, role: role, mbid: "", status: "conflict"})
			}
		}
		return nil
	}
	allowFallback := m.Container == ""
	primaryRawNames, primaryProven := metadata.RawPrimaryArtistNamesForIdentity(m.Raw, m.Artists, allowFallback)
	primaryMBIDs := metadata.ArtistMusicBrainzIDs(m.Raw, "MUSICBRAINZ_ARTISTID", "MUSICBRAINZ ARTIST ID")
	if err = recordRoleIdentities("primary", artistIDs, primaryRawNames, primaryProven, primaryMBIDs, metadata.HasTagKey(m.Raw, "MUSICBRAINZ_ARTISTID", "MUSICBRAINZ ARTIST ID")); err != nil {
		return err
	}
	if supportsAlbumArtistIdentity {
		albumArtistIDs, aErr := ensureArtistsCached(ctx, tx, m.AlbumArtists, batchArtists, trackArtists)
		if aErr != nil {
			return aErr
		}
		albumArtistIDs, _, aErr = expandActiveCreditSplitsTx(ctx, tx, albumArtistIDs)
		if aErr != nil {
			return aErr
		}
		albumRawNames, albumProven := metadata.RawAlbumArtistNamesForIdentity(m.Raw, m.AlbumArtists, allowFallback)
		albumMBIDs := metadata.ArtistMusicBrainzIDs(m.Raw, "MUSICBRAINZ_ALBUMARTISTID", "MUSICBRAINZ ALBUM ARTIST ID")
		if err = recordRoleIdentities("album_artist", albumArtistIDs, albumRawNames, albumProven, albumMBIDs, metadata.HasTagKey(m.Raw, "MUSICBRAINZ_ALBUMARTISTID", "MUSICBRAINZ ALBUM ARTIST ID")); err != nil {
			return err
		}
	}
	// Credits: lyricist, composer, arranger, producer (each as separate roles)
	type creditEntry struct {
		role  string
		names string
	}
	credits := []creditEntry{
		{"composer", m.Composer},
		{"lyricist", m.Lyricist},
		{"arranger", m.Arranger},
		{"producer", m.Producer},
	}
	for _, credit := range credits {
		creditNames, namesErr := creatorNamesForImport(ctx, tx, trackID, credit.role, credit.names, m.Raw, input.LegacyCreatorConversion)
		if namesErr != nil {
			return namesErr
		}
		creditIDs, cErr := ensureArtistsCached(ctx, tx, creditNames, batchArtists, trackArtists)
		if cErr != nil {
			return cErr
		}
		creditIDs, _, cErr = expandActiveCreditSplitsTx(ctx, tx, creditIDs)
		if cErr != nil {
			return cErr
		}
		for i, id := range creditIDs {
			// Use INSERT OR IGNORE to handle same artist appearing in multiple credit roles.
			if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO track_artists(track_id,artist_id,position,role) VALUES(?,?,?,?)`, trackID, id, i, credit.role); err != nil {
				return err
			}
		}
		rawCreditNames, rawCreditProven := metadata.RawCreatorNamesForIdentity(m.Raw, credit.role, credit.names, allowFallback)
		creditMBIDs := metadata.CreatorMusicBrainzIDs(m.Raw, credit.role)
		if err = recordRoleIdentities(credit.role, creditIDs, rawCreditNames, rawCreditProven, creditMBIDs, metadata.HasCreatorMusicBrainzTag(m.Raw, credit.role)); err != nil {
			return err
		}
	}
	for _, row := range identityRows {
		if _, err = tx.ExecContext(ctx, `INSERT INTO audio_file_artist_identities(audio_file_id,artist_id,role,mbid,status) VALUES(?,?,?,?,?)`, audioID, row.artistID, row.role, row.mbid, row.status); err != nil {
			return err
		}
	}
	for role, status := range roleCheckStatus {
		if _, err = tx.ExecContext(ctx, `INSERT INTO audio_file_identity_checks(audio_file_id,role,status) VALUES(?,?,?)`, audioID, role, status); err != nil {
			return err
		}
	}
	// Replace scanner-owned structured involved-people credits while retaining
	// remote/manual source rows. Rematerializing all sources after the scanner's
	// track_artists rebuild keeps VGMdb/MusicBrainz credits across rescans.
	if _, err = tx.ExecContext(ctx, `DELETE FROM track_artist_sources WHERE track_id=? AND source='file_tag'`, trackID); err != nil {
		return err
	}
	involvedPositions := make(map[string]int)
	involvedSeen := make(map[string]struct{})
	involvedSeenIDs := make(map[string]map[int64]struct{})
	for _, person := range m.InvolvedPeople {
		name := strings.TrimSpace(person.Name)
		role := NormalizeTrackArtistRole(person.Role)
		key := metadata.Normalize(name)
		if name == "" || role == "" || key == "" {
			continue
		}
		duplicateKey := role + "\x00" + key
		if _, ok := involvedSeen[duplicateKey]; ok {
			continue
		}
		involvedSeen[duplicateKey] = struct{}{}
		ids, involvedErr := ensureArtistsCached(ctx, tx, []string{name}, batchArtists, trackArtists)
		if involvedErr != nil {
			return involvedErr
		}
		ids, _, involvedErr = expandActiveCreditSplitsTx(ctx, tx, ids)
		if involvedErr != nil {
			return involvedErr
		}
		if len(ids) == 0 {
			continue
		}
		if involvedSeenIDs[role] == nil {
			involvedSeenIDs[role] = make(map[int64]struct{})
		}
		for _, id := range ids {
			if _, dup := involvedSeenIDs[role][id]; dup {
				continue
			}
			involvedSeenIDs[role][id] = struct{}{}
			position := involvedPositions[role]
			involvedPositions[role]++
			if err = ensureTrackArtistSource(ctx, tx, trackID, id, position, role, "", "file_tag", "", 0); err != nil {
				return err
			}
		}
	}
	if err = materializeTrackArtistSources(ctx, tx, trackID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM track_genres WHERE track_id=?`, trackID); err != nil {
		return err
	}
	for i, name := range m.Genres {
		if _, err = tx.ExecContext(ctx, `INSERT INTO genres(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, name); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO track_genres(track_id,genre_id,position) SELECT ?,id,? FROM genres WHERE name=? COLLATE NOCASE`, trackID, i, name); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM audio_file_tags WHERE audio_file_id=?`, audioID); err != nil {
		return err
	}
	for field, values := range m.Raw {
		for i, value := range values {
			if value == "" {
				continue
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO audio_file_tags(audio_file_id,field_name,value,position) VALUES(?,?,?,?)`, audioID, field, value, i); err != nil {
				return err
			}
		}
	}
	if err = replaceFileReleaseGroupsDeferred(ctx, tx, audioID, m.Raw); err != nil {
		return err
	}
	trackAlbums[albumID] = struct{}{}
	if previousAlbumID != 0 && previousAlbumID != albumID {
		trackAlbums[previousAlbumID] = struct{}{}
	}

	if input.Artwork != nil {
		a := input.Artwork
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO artworks(album_id,track_id,source_type,source_path,content_hash,mime_type,byte_size,is_primary) VALUES(?,NULL,?,?,?,?,?,CASE WHEN EXISTS(SELECT 1 FROM artworks WHERE album_id=? AND (is_primary=1 OR source_type='custom')) THEN 0 ELSE 1 END)`, albumID, a.SourceType, a.CachePath, a.Hash, a.MIMEType, a.ByteSize, albumID); err != nil {
			return err
		}
	}
	// A changed track may change its role independently of the album title.
	if _, err = tx.ExecContext(ctx, `UPDATE albums SET work_fingerprint=NULL WHERE id=?`, albumID); err != nil {
		return err
	}
	// Rebuild only scanner-created associations. Manual links are preserved.
	// D71: the same v5→v6 carryover RefreshAlbumWorks performs, for this one
	// track, before its auto rows are dropped and rebuilt.
	if oldList, newList := metadata.InferTrackWorkFromTagsV5(m.Raw, m.Title), metadata.InferTrackWorkFromTags(m.Raw, m.Title); len(oldList) > 0 && len(newList) > 0 {
		if oldKey, newKey := inferredWorkKey(oldList[0]), inferredWorkKey(newList[0]); oldKey != newKey {
			if err = carryOverInferredKey(ctx, tx, oldList[0], newList[0], oldKey, newKey,
				`SELECT inferred_key FROM track_work_suppressions WHERE track_id=?`,
				`INSERT OR IGNORE INTO track_work_suppressions(track_id,inferred_key) VALUES(?,?)`,
				`DELETE FROM track_work_suppressions WHERE track_id=? AND inferred_key=?`,
				`SELECT wt.work_id FROM work_tracks wt WHERE wt.track_id=? AND wt.inferred_key=?`,
				`UPDATE work_tracks SET inferred_key=? WHERE track_id=? AND inferred_key=? AND work_id=?`,
				trackID); err != nil {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM work_tracks WHERE track_id=? AND source='auto'`, trackID); err != nil {
		return err
	}
	for _, association := range metadata.InferTrackWorkFromTags(m.Raw, m.Title) {
		if _, err = tx.ExecContext(ctx, `SAVEPOINT infer_work`); err != nil {
			return err
		}
		_, inferErr := ensureAutoWorkAssociation(ctx, tx, trackID, albumID, association)
		if inferErr != nil {
			if _, err = tx.ExecContext(ctx, `ROLLBACK TO infer_work`); err != nil {
				return err
			}
			slog.Error("infer work association", "trackId", trackID, "error", inferErr)
		}
		if _, err = tx.ExecContext(ctx, `RELEASE infer_work`); err != nil {
			return err
		}
	}
	return nil
}

func ensureArtists(ctx context.Context, tx *sql.Tx, names []string) ([]int64, error) {
	return ensureArtistsCached(ctx, tx, names, nil, nil)
}

func ensureArtistsCached(ctx context.Context, tx *sql.Tx, names []string, batchArtists, trackArtists map[string]int64) ([]int64, error) {
	ids := make([]int64, 0, len(names))
	for _, name := range names {
		key := metadata.Normalize(name)
		if key == "" {
			continue
		}
		if batchArtists != nil {
			if id, ok := batchArtists[key]; ok {
				ids = append(ids, id)
				continue
			}
		}
		if trackArtists != nil {
			if id, ok := trackArtists[key]; ok {
				ids = append(ids, id)
				continue
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO artists(display_name,sort_name,identity_key) VALUES(?,?,?) ON CONFLICT(identity_key) DO NOTHING`, name, key, key)
		if err != nil {
			return nil, err
		}
		var id int64
		if err = tx.QueryRowContext(ctx, `SELECT id FROM artists WHERE identity_key=?`, key).Scan(&id); err != nil {
			return nil, err
		}
		id, err = canonicalArtistID(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if trackArtists != nil {
			trackArtists[key] = id
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// sameUniqueArtistSet checks that rawIDs are distinct canonical artists matching
// the materialized creditIDs set (preventing legacy comma-guessed splits from
// inheriting raw MBID alignment).
func sameUniqueArtistSet(creditIDs, rawIDs []int64) bool {
	if len(creditIDs) != len(rawIDs) {
		return false
	}
	rawSet := make(map[int64]bool, len(rawIDs))
	for _, id := range rawIDs {
		if rawSet[id] {
			return false
		}
		rawSet[id] = true
	}
	creditSet := make(map[int64]bool, len(creditIDs))
	for _, id := range creditIDs {
		if creditSet[id] || !rawSet[id] {
			return false
		}
		creditSet[id] = true
	}
	return len(creditSet) == len(rawSet)
}

func (s *Store) CountAvailableAudioFiles(ctx context.Context, libraryID int64) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audio_files WHERE library_id=? AND status='available'`, libraryID).Scan(&count)
	return count, err
}

func (s *Store) MarkMissing(ctx context.Context, libraryID int64, scanStarted string) (int64, error) {
	var hasStale bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audio_files WHERE library_id=? AND (last_scanned_at IS NULL OR last_scanned_at < ?) AND status='available')`, libraryID, scanStarted).Scan(&hasStale); err != nil {
		return 0, err
	}
	if !hasStale {
		return 0, nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	affectedAlbums, err := queryTxIDs(ctx, tx, `SELECT DISTINCT t.album_id FROM audio_files af JOIN tracks t ON t.id=af.track_id WHERE af.library_id=? AND (af.last_scanned_at IS NULL OR af.last_scanned_at < ?) AND af.status='available'`, libraryID, scanStarted)
	if err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE audio_files SET status='missing',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE library_id=? AND (last_scanned_at IS NULL OR last_scanned_at < ?) AND status='available'`, libraryID, scanStarted)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n > 0 && len(affectedAlbums) > 0 {
		if err = refreshAlbumFileReleaseGroupsByIDs(ctx, tx, affectedAlbums); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

// MarkMissingByIDs marks the specified available audio_files rows missing in
// bounded chunks and refreshes file-sourced album_release_groups only for the
// owning albums. An empty id list returns (0, nil) without acquiring a write
// lock.
func (s *Store) MarkMissingByIDs(ctx context.Context, libraryID int64, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	seen := make(map[int64]struct{}, len(ids))
	unique := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return 0, nil
	}
	sort.Slice(unique, func(i, j int) bool { return unique[i] < unique[j] })

	tx, err := s.beginWrite(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var total int64
	affectedAlbums := make([]int64, 0)
	for start := 0; start < len(unique); start += purgeChunk {
		chunk := unique[start:min(start+purgeChunk, len(unique))]
		placeholders, chunkArgs := inClause(chunk)
		args := append([]any{libraryID}, chunkArgs...)
		albums, qErr := queryTxIDs(ctx, tx, `SELECT DISTINCT t.album_id FROM audio_files af JOIN tracks t ON t.id=af.track_id WHERE af.library_id=? AND af.status='available' AND af.id IN (`+placeholders+`)`, args...)
		if qErr != nil {
			return 0, qErr
		}
		affectedAlbums = append(affectedAlbums, albums...)
		res, execErr := tx.ExecContext(ctx, `UPDATE audio_files SET status='missing',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE library_id=? AND status='available' AND id IN (`+placeholders+`)`, args...)
		if execErr != nil {
			return 0, execErr
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return 0, raErr
		}
		total += n
	}
	if total > 0 && len(affectedAlbums) > 0 {
		if err = refreshAlbumFileReleaseGroupsByIDs(ctx, tx, affectedAlbums); err != nil {
			return 0, err
		}
	}
	return total, tx.Commit()
}

// CleanupOrphans removes albums/artists/genres that lost all references.
// Tracks are deliberately NEVER deleted here: a track whose files are all
// 'missing' still carries client data (favorites, play counts, playlist
// memberships, playback progress) that must survive remounts and file
// reorganisation; browse queries hide it instead (visibility.go). Only
// PurgeMissing deletes such tracks, per the configured policy or on an
// explicit admin action. The scanner guards reconciliation with
// plausibility thresholds before MarkMissing runs.
func (s *Store) CleanupOrphans(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, cleanupOrphansSQL)
	return err
}

func (s *Store) ListArtists(ctx context.Context, f Filters) ([]Artist, error) {
	limit, offset := page(f)
	role := normalizeArtistRole(f.ArtistRole)
	where, args := artistWhere(f, role)
	args = append(args, limit, offset)
	var idQuery string
	switch f.Sort {
	case "albums":
		idQuery = `SELECT ar.id FROM (SELECT ar.id,COALESCE(ar.user_display_name,ar.display_name) name,(SELECT COUNT(DISTINCT aa.album_id) FROM album_artists aa WHERE aa.artist_id=ar.id AND ` + albumVisibleSQL("aa.album_id") + `) album_count FROM artists ar WHERE ` + where + `) ar ORDER BY ` + artistOrder(f) + ` LIMIT ? OFFSET ?`
	case "tracks":
		trackCount := "(SELECT COUNT(DISTINCT ta.track_id) FROM track_artists ta WHERE ta.artist_id=ar.id AND " + trackVisibleSQL("ta.track_id") + ")"
		if f.PerformerOnly {
			trackCount = "(SELECT COUNT(*) FROM (SELECT track_id FROM track_artists WHERE role='primary' AND artist_id=ar.id UNION SELECT t.id FROM album_artists aa JOIN tracks t ON t.album_id=aa.album_id WHERE aa.artist_id=ar.id) pt WHERE " + trackVisibleSQL("pt.track_id") + ")"
		}
		idQuery = `SELECT ar.id FROM (SELECT ar.id,COALESCE(ar.user_display_name,ar.display_name) name,` + trackCount + ` track_count FROM artists ar WHERE ` + where + `) ar ORDER BY ` + artistOrder(f) + ` LIMIT ? OFFSET ?`
	default:
		idQuery = `SELECT ar.id FROM artists ar WHERE ` + where + ` ORDER BY ` + artistStage1Order(f) + ` LIMIT ? OFFSET ?`
	}
	idRows, err := s.db.QueryContext(ctx, idQuery, args...)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, limit)
	for idRows.Next() {
		var id int64
		if err = idRows.Scan(&id); err != nil {
			idRows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err = idRows.Err(); err != nil {
		idRows.Close()
		return nil, err
	}
	idRows.Close()
	if len(ids) == 0 {
		return []Artist{}, nil
	}
	return s.hydrateArtists(ctx, ids, f.PerformerOnly)
}

func (s *Store) hydrateArtists(ctx context.Context, ids []int64, performerOnly bool) ([]Artist, error) {
	placeholders, args := inClause(ids)
	trackCount := "(SELECT COUNT(DISTINCT ta.track_id) FROM track_artists ta WHERE ta.artist_id=ar.id AND " + trackVisibleSQL("ta.track_id") + ")"
	if performerOnly {
		trackCount = "(SELECT COUNT(*) FROM (SELECT track_id FROM track_artists WHERE role='primary' AND artist_id=ar.id UNION SELECT t.id FROM album_artists aa JOIN tracks t ON t.album_id=aa.album_id WHERE aa.artist_id=ar.id) pt WHERE " + trackVisibleSQL("pt.track_id") + ")"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ar.id,COALESCE(ar.user_display_name,ar.display_name),`+artistImageURLSQL("ar")+`,(SELECT COUNT(DISTINCT aa.album_id) FROM album_artists aa WHERE aa.artist_id=ar.id AND `+albumVisibleSQL("aa.album_id")+`),`+trackCount+`,ar.is_favorite FROM artists ar WHERE ar.id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[int64]Artist, len(ids))
	for rows.Next() {
		var v Artist
		var favorite int
		if err = rows.Scan(&v.ID, &v.Name, &v.ImageURL, &v.AlbumCount, &v.TrackCount, &favorite); err != nil {
			return nil, err
		}
		v.IsFavorite = favorite != 0
		byID[v.ID] = v
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	list := make([]Artist, 0, len(ids))
	for _, id := range ids {
		if v, ok := byID[id]; ok {
			list = append(list, v)
		}
	}
	return list, nil
}

// ListAlbums runs a two-stage paginated browse: stage one resolves the page
// of album ids with the shared albumWhere predicate and a stable ORDER BY,
// stage two hydrates display fields in batch. This keeps list and count
// semantics identical and avoids per-row correlated subqueries over the
// whole table before pagination.
func (s *Store) ListAlbums(ctx context.Context, f Filters) ([]Album, error) {
	limit, offset := page(f)
	where, args := albumWhere(f)
	args = append(args, limit, offset)
	var query string
	if f.Sort == "recentlyPlayed" {
		dir := browseDirection(f.Order, true)
		query = `WITH album_lp AS MATERIALIZED (SELECT pt.album_id,MAX(pp.last_played_at) AS lp FROM playback_progress pp JOIN tracks pt ON pt.id=pp.track_id WHERE pp.last_played_at IS NOT NULL GROUP BY pt.album_id) SELECT a.id FROM albums a LEFT JOIN album_lp al ON al.album_id=a.id WHERE ` + where + ` ORDER BY COALESCE(al.lp,'')='' ASC,COALESCE(al.lp,'') ` + dir + `,a.sort_title,a.id LIMIT ? OFFSET ?`
	} else {
		query = `SELECT a.id FROM albums a WHERE ` + where + ` ORDER BY ` + albumOrder(f) + ` LIMIT ? OFFSET ?`
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(ids) == 0 {
		return []Album{}, nil
	}
	return s.hydrateAlbums(ctx, ids)
}

func (s *Store) CountArtists(ctx context.Context, f Filters) (int64, error) {
	var total int64
	role := normalizeArtistRole(f.ArtistRole)
	where, args := artistWhere(f, role)
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artists ar WHERE `+where, args...).Scan(&total)
	return total, err
}

func artistWhere(f Filters, role string) (string, []any) {
	// 已无可用文件的歌手不出现在任何浏览结果中；按角色筛选时也只看可见专辑/歌曲。
	clauses := []string{"ar.merged_into_artist_id IS NULL"}
	var args []any
	switch role {
	case "album":
		clauses = append(clauses, "EXISTS(SELECT 1 FROM album_artists aa WHERE aa.artist_id=ar.id AND "+albumVisibleSQL("aa.album_id")+")")
	case "track":
		roleCond := ""
		if f.PerformerOnly {
			roleCond = " AND ta.role='primary'"
		}
		clauses = append(clauses, "EXISTS(SELECT 1 FROM track_artists ta WHERE ta.artist_id=ar.id"+roleCond+" AND "+trackVisibleSQL("ta.track_id")+")")
	default:
		clauses = append(clauses, artistVisibleSQL("ar.id"))
	}
	if f.Favorite {
		clauses = append(clauses, "ar.is_favorite=1")
	}
	if strings.TrimSpace(f.Query) != "" {
		condition, queryArgs := artistSearchCondition("ar.id", f.Query)
		clauses = append(clauses, condition)
		args = append(args, queryArgs...)
	}
	if condition, indexArgs := IndexCondition("COALESCE(NULLIF(ar.reading_name,''),ar.sort_name,COALESCE(ar.user_display_name,ar.display_name))", f.Index); condition != "" {
		clauses = append(clauses, condition)
		args = append(args, indexArgs...)
	}
	return strings.Join(clauses, " AND "), args
}

func normalizeArtistRole(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "album":
		return "album"
	case "track":
		return "track"
	default:
		return "all"
	}
}

// YearCount is one release-year facet of an album listing.
type YearCount struct {
	Year  int
	Count int64
}

// AlbumYearFacets returns the release years present in the album listing
// described by f, ignoring f.Year itself so the facet still offers the other
// years of the current result set. Years are newest first.
func (s *Store) AlbumYearFacets(ctx context.Context, f Filters) ([]YearCount, error) {
	f.Year = 0
	where, args := albumWhere(f)
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(a.user_release_year,a.release_year) AS y, COUNT(*) FROM albums a WHERE `+where+` AND COALESCE(a.user_release_year,a.release_year) IS NOT NULL GROUP BY y ORDER BY y DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []YearCount
	for rows.Next() {
		var v YearCount
		if err = rows.Scan(&v.Year, &v.Count); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}

func (s *Store) CountAlbums(ctx context.Context, f Filters) (int64, error) {
	var total int64
	where, args := albumWhere(f)
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM albums a WHERE `+where, args...).Scan(&total)
	return total, err
}

func (s *Store) CountTracks(ctx context.Context, f Filters) (int64, error) {
	var err error
	f, err = s.canonicalTrackFocus(ctx, f)
	if err != nil {
		return 0, err
	}
	var total int64
	where, args := trackWhere(f)
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks t JOIN albums a ON a.id=t.album_id WHERE `+where, args...).Scan(&total)
	return total, err
}

// albumArtistSQL prefers the credited identities and their current display names.
const albumArtistSQL = `COALESCE(` + albumCreditDisplaySQL + `,NULLIF(a.user_performed_by,''),NULLIF(a.performed_by,''),'Unknown Artist')`

var albumByIDSelect = `SELECT
	a.id, COALESCE(a.user_title,a.title),
	COALESCE(a.user_performed_by,a.performed_by,(SELECT GROUP_CONCAT(COALESCE(ar.user_display_name,ar.display_name),', ') FROM album_artists aa JOIN artists ar ON ar.id=aa.artist_id WHERE aa.album_id=a.id),'Unknown Artist'),
	` + albumArtistSQL + `,
	COALESCE(a.user_release_year,a.release_year,0), ` + albumDiscCountSQL + `,
	(SELECT COUNT(*) FROM tracks t WHERE t.album_id=a.id AND ` + trackVisibleSQL("t.id") + `),
	COALESCE((SELECT GROUP_CONCAT(g.name,',' ORDER BY ago.position) FROM album_genre_overrides ago JOIN genres g ON g.id=ago.genre_id WHERE ago.album_id=a.id),(SELECT GROUP_CONCAT(name,',' ORDER BY gid) FROM (SELECT t.album_id, g.id AS gid, g.name FROM tracks t JOIN track_genre_overrides ox ON ox.track_id=t.id JOIN genres g ON g.id=ox.genre_id WHERE t.album_id=a.id UNION SELECT t.album_id, g.id, g.name FROM tracks t JOIN track_genres tg ON tg.track_id=t.id JOIN genres g ON g.id=tg.genre_id WHERE t.album_id=a.id AND NOT EXISTS(SELECT 1 FROM track_genre_overrides ox WHERE ox.track_id=t.id))),''),
	` + albumArtworkURLSQL + `,
	COALESCE(a.user_album_type,a.album_type,'album'), COALESCE(a.user_version,a.version,''),
	COALESCE(a.user_release_date,a.release_date,''), COALESCE(a.user_original_release_date,a.original_release_date,''),
	COALESCE(a.user_label,a.label,''), COALESCE(a.user_catalog_number,a.catalog_number,''), COALESCE(a.user_country,a.country,''), COALESCE(a.user_review,a.review,''),
	COALESCE(a.user_is_compilation,a.is_compilation,0), COALESCE(a.user_is_live,a.is_live,0), COALESCE(a.user_is_bootleg,a.is_bootleg,0),
	COALESCE((SELECT GROUP_CONCAT(DISTINCT UPPER(af.container)) FROM tracks t JOIN audio_files af ON af.track_id=t.id AND af.status='available' WHERE t.album_id=a.id),''),
	COALESCE((SELECT SUM(af.file_size) FROM tracks t JOIN audio_files af ON af.track_id=t.id AND af.status='available' WHERE t.album_id=a.id),0),
	a.added_at,a.updated_at,a.is_favorite,COALESCE((SELECT MAX(pp.last_played_at) FROM tracks pt JOIN playback_progress pp ON pp.track_id=pt.id WHERE pt.album_id=a.id),''),
	EXISTS(SELECT 1 FROM artworks caw WHERE caw.album_id=a.id AND caw.source_type='custom'),
	COALESCE(a.user_album_type,''), COALESCE(a.album_type,''), COALESCE(a.album_type_source,''),
	` + releaseKindCoreTracksSQL + `, ` + releaseKindDurationSQL + `
	FROM albums a`

func scanAlbum(row interface{ Scan(...any) error }) (Album, error) {
	var a Album
	var compilation, live, bootleg, favorite int
	var customCover int
	var storedType, typeSource string
	var coreTracks, durationMillis int64
	err := row.Scan(&a.ID, &a.Title, &a.PerformedBy, &a.Artist, &a.Year, &a.DiscCount, &a.TrackCount, &a.Genres, &a.ArtworkURL, &a.AlbumType, &a.Version, &a.ReleaseDate, &a.OriginalReleaseDate, &a.Label, &a.CatalogNumber, &a.Country, &a.Review, &compilation, &live, &bootleg, &a.Formats, &a.TotalBytes, &a.AddedAt, &a.UpdatedAt, &favorite, &a.LastPlayedAt, &customCover, &a.UserAlbumType, &storedType, &typeSource, &coreTracks, &durationMillis)
	a.ReleaseKind = resolveReleaseKind(releaseKindInput{UserType: a.UserAlbumType, StoredType: storedType, Source: typeSource, Title: a.Title, DiscCount: a.DiscCount, CoreTracks: coreTracks, TotalTracks: a.TrackCount, DurationMillis: durationMillis})
	a.HasCustomArtwork = customCover != 0
	a.Compilation = compilation != 0
	a.Live = live != 0
	a.Bootleg = bootleg != 0
	a.IsFavorite = favorite != 0
	a.TotalSize = formatBytes(a.TotalBytes)
	return a, err
}

func (s *Store) AlbumByID(ctx context.Context, id int64) (Album, error) {
	return scanAlbum(s.db.QueryRowContext(ctx, albumByIDSelect+` WHERE a.id=?`, id))
}

// albumsByIDs loads many albums in a single query (N+1 fix) and returns them
// in the order of the given ids. A missing id yields sql.ErrNoRows.
func (s *Store) albumsByIDs(ctx context.Context, ids []int64) ([]Album, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders, args := inClause(ids)
	rows, err := s.db.QueryContext(ctx, albumByIDSelect+` WHERE a.id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[int64]Album{}
	for rows.Next() {
		album, err := scanAlbum(rows)
		if err != nil {
			return nil, err
		}
		byID[album.ID] = album
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make([]Album, 0, len(ids))
	for _, id := range ids {
		album, ok := byID[id]
		if !ok {
			return nil, sql.ErrNoRows
		}
		result = append(result, album)
	}
	return result, nil
}

func inClause(ids []int64) (string, []any) {
	placeholders := make([]byte, 0, len(ids)*2)
	args := make([]any, 0, len(ids))
	for i, id := range ids {
		if i > 0 {
			placeholders = append(placeholders, ',')
		}
		placeholders = append(placeholders, '?')
		args = append(args, id)
	}
	return string(placeholders), args
}

func (s *Store) ArtistsForAlbum(ctx context.Context, albumID int64) ([]Artist, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ar.id,COALESCE(ar.user_display_name,ar.display_name),`+artistImageURLSQL("ar")+`,(SELECT COUNT(DISTINCT album_id) FROM album_artists WHERE artist_id=ar.id AND `+albumVisibleSQL("album_id")+`),(SELECT COUNT(DISTINCT track_id) FROM track_artists WHERE artist_id=ar.id AND `+trackVisibleSQL("track_id")+`) FROM album_artists aa JOIN artists ar ON ar.id=aa.artist_id WHERE aa.album_id=? AND ar.merged_into_artist_id IS NULL ORDER BY aa.position,ar.id`, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	artists := make([]Artist, 0)
	for rows.Next() {
		var artist Artist
		if err = rows.Scan(&artist.ID, &artist.Name, &artist.ImageURL, &artist.AlbumCount, &artist.TrackCount); err != nil {
			return nil, err
		}
		artists = append(artists, artist)
	}
	return artists, rows.Err()
}

func (s *Store) ArtistsForAlbumTracks(ctx context.Context, albumID int64) (map[int64][]Artist, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ta.track_id,ar.id,COALESCE(ar.user_display_name,ar.display_name),`+artistImageURLSQL("ar")+`,(SELECT COUNT(DISTINCT album_id) FROM album_artists WHERE artist_id=ar.id AND `+albumVisibleSQL("album_id")+`),(SELECT COUNT(DISTINCT track_id) FROM track_artists WHERE artist_id=ar.id AND `+trackVisibleSQL("track_id")+`) FROM tracks t JOIN track_artists ta ON ta.track_id=t.id JOIN artists ar ON ar.id=ta.artist_id WHERE t.album_id=? AND ta.role='primary' AND ar.merged_into_artist_id IS NULL ORDER BY ta.track_id,ta.position,ar.id`, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[int64][]Artist{}
	for rows.Next() {
		var trackID int64
		var artist Artist
		if err = rows.Scan(&trackID, &artist.ID, &artist.Name, &artist.ImageURL, &artist.AlbumCount, &artist.TrackCount); err != nil {
			return nil, err
		}
		result[trackID] = append(result[trackID], artist)
	}
	return result, rows.Err()
}

// ListTracks pages tracks in two stages like ListAlbums: stage one resolves
// the page of track ids with the shared trackWhere predicate and a stable
// ORDER BY (only t, a and the 1:1 playback_progress row), stage two loads the
// display columns for those ids only. A single query would evaluate every
// correlated display subquery for all rows before the OFFSET, so deep pages
// grew linearly slower.
func (s *Store) ListTracks(ctx context.Context, f Filters) ([]Track, error) {
	var canonicalErr error
	f, canonicalErr = s.canonicalTrackFocus(ctx, f)
	if canonicalErr != nil {
		return nil, canonicalErr
	}
	limit, offset := page(f)
	order := trackOrder(f)
	where, args := trackWhere(f)
	args = append(args, limit, offset)
	idRows, err := s.db.QueryContext(ctx, `SELECT t.id FROM tracks t JOIN albums a ON a.id=t.album_id LEFT JOIN playback_progress pp ON pp.track_id=t.id WHERE `+where+` ORDER BY `+order+` LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, limit)
	for idRows.Next() {
		var id int64
		if err = idRows.Scan(&id); err != nil {
			idRows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err = idRows.Err(); err != nil {
		idRows.Close()
		return nil, err
	}
	idRows.Close()
	if len(ids) == 0 {
		return []Track{}, nil
	}
	placeholders, idArgs := inClause(ids)
	rows, err := s.db.QueryContext(ctx, `SELECT t.id,a.id,COALESCE(t.user_title,t.title),COALESCE(a.user_title,a.title),`+trackArtistSQL+`,COALESCE(a.user_release_year,a.release_year,0),COALESCE(t.user_disc_number,t.disc_number),COALESCE(t.user_track_number,t.track_number),COALESCE(t.user_composer,t.composer,''),COALESCE(t.lyricist,''),COALESCE(t.arranger,''),`+effectiveTrackTypeSQL+`,COALESCE((SELECT GROUP_CONCAT(gx.name,',' ORDER BY ox.position, gx.id) FROM track_genre_overrides ox JOIN genres gx ON gx.id=ox.genre_id WHERE ox.track_id=t.id),(SELECT GROUP_CONCAT(gx.name,',' ORDER BY rx.position, gx.id) FROM track_genres rx JOIN genres gx ON gx.id=rx.genre_id WHERE rx.track_id=t.id),''),COALESCE(af.container,''),COALESCE(af.mime_type,''),COALESCE(af.relative_path,''),COALESCE(af.file_size,0),`+albumArtworkURLSQL+`,COALESCE(t.duration_ms,0),'/api/v1/tracks/'||t.id||'/stream',t.added_at,t.updated_at,t.is_favorite,COALESCE(pp.last_played_at,''),COALESCE(pp.position_ms,0),COALESCE(pp.play_count,0) FROM tracks t JOIN albums a ON a.id=t.album_id LEFT JOIN audio_files af ON af.track_id=t.id AND af.status='available' LEFT JOIN playback_progress pp ON pp.track_id=t.id WHERE t.id IN (`+placeholders+`) GROUP BY t.id`, idArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[int64]Track, len(ids))
	for rows.Next() {
		var v Track
		var favorite int
		if err = rows.Scan(&v.ID, &v.AlbumID, &v.Title, &v.Album, &v.Artist, &v.Year, &v.DiscNumber, &v.TrackNumber, &v.Composer, &v.Lyricist, &v.Arranger, &v.TrackType, &v.Genres, &v.Container, &v.MIMEType, &v.RelativePath, &v.FileSize, &v.ArtworkURL, &v.DurationMillis, &v.StreamURL, &v.AddedAt, &v.UpdatedAt, &favorite, &v.LastPlayedAt, &v.PositionMillis, &v.PlayCount); err != nil {
			return nil, err
		}
		v.IsFavorite = favorite != 0
		byID[v.ID] = v
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	list := make([]Track, 0, len(ids))
	for _, id := range ids {
		if v, ok := byID[id]; ok {
			list = append(list, v)
		}
	}
	return list, s.hydrateTracks(ctx, list)
}
func (s *Store) Genres(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM genres ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []string
	for rows.Next() {
		var v string
		if err = rows.Scan(&v); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}
func (s *Store) Years(ctx context.Context) ([]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT COALESCE(user_release_year,release_year) FROM albums WHERE COALESCE(user_release_year,release_year) IS NOT NULL ORDER BY 1 DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []int
	for rows.Next() {
		var v int
		if err = rows.Scan(&v); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}

func (s *Store) UpdateArtist(ctx context.Context, id int64, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE artists SET user_display_name=NULLIF(?,''),updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, strings.TrimSpace(name), id)
	return err
}
func (s *Store) UpdateAlbum(ctx context.Context, id int64, edit AlbumEdit) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE albums SET work_fingerprint=NULL,user_title=NULLIF(?,''),user_performed_by=NULLIF(?,''),user_album_type=NULLIF(?,''),user_version=NULLIF(?,''),user_release_year=NULLIF(?,0),user_release_date=NULLIF(?,''),user_original_release_date=NULLIF(?,''),user_label=NULLIF(?,''),user_catalog_number=NULLIF(?,''),user_country=NULLIF(?,''),user_review=NULLIF(?,''),user_is_compilation=?,user_is_live=?,user_is_bootleg=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, strings.TrimSpace(edit.Title), strings.TrimSpace(edit.PerformedBy), strings.TrimSpace(edit.AlbumType), strings.TrimSpace(edit.Version), edit.Year, strings.TrimSpace(edit.ReleaseDate), strings.TrimSpace(edit.OriginalReleaseDate), strings.TrimSpace(edit.Label), strings.TrimSpace(edit.CatalogNumber), strings.TrimSpace(edit.Country), strings.TrimSpace(edit.Review), boolInt(edit.Compilation), boolInt(edit.Live), boolInt(edit.Bootleg), id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM album_genre_overrides WHERE album_id=?`, id); err != nil {
		return err
	}
	for position, name := range edit.Genres {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO genres(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, name); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO album_genre_overrides(album_id,genre_id,position) SELECT ?,id,? FROM genres WHERE name=? COLLATE NOCASE`, id, position, name); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *Store) UpdateTrack(ctx context.Context, id int64, title string, disc, number int, composer, trackType string, genres []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE albums SET work_fingerprint=NULL WHERE id=(SELECT album_id FROM tracks WHERE id=?)`, id); err != nil {
		return err
	}
	if disc < 1 {
		disc = 1
	}
	if number < 0 {
		number = 0
	}
	if _, err = tx.ExecContext(ctx, `UPDATE tracks SET user_title=NULLIF(?,''),user_disc_number=CASE WHEN ?=disc_number THEN NULL ELSE ? END,user_track_number=CASE WHEN ?=track_number THEN NULL ELSE ? END,user_composer=NULLIF(?,''),user_track_type=NULLIF(?,''),updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, strings.TrimSpace(title), disc, disc, number, number, strings.TrimSpace(composer), strings.TrimSpace(trackType), id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM track_genre_overrides WHERE track_id=?`, id); err != nil {
		return err
	}
	for i, name := range genres {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO genres(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, name); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO track_genre_overrides(track_id,genre_id,position) SELECT ?,id,? FROM genres WHERE name=? COLLATE NOCASE`, id, i, name); err != nil {
			return err
		}
	}
	// Orphan cleanup must consider all three genre references: raw track tags,
	// track-level overrides AND album-level overrides. Otherwise editing a
	// track would delete a genre only referenced by an album override and
	// cascade-delete that override.
	if _, err = tx.ExecContext(ctx, `DELETE FROM genres WHERE NOT EXISTS(SELECT 1 FROM track_genres raw WHERE raw.genre_id=genres.id) AND NOT EXISTS(SELECT 1 FROM track_genre_overrides user WHERE user.genre_id=genres.id) AND NOT EXISTS(SELECT 1 FROM album_genre_overrides ago WHERE ago.genre_id=genres.id)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) AudioPath(ctx context.Context, trackID int64) (string, string, error) {
	var root, rel, mime string
	err := s.db.QueryRowContext(ctx, `SELECT l.root_path,af.relative_path,COALESCE(af.mime_type,'application/octet-stream') FROM audio_files af JOIN libraries l ON l.id=af.library_id WHERE af.track_id=? AND af.status='available' ORDER BY af.id LIMIT 1`, trackID).Scan(&root, &rel, &mime)
	return filepath.Join(root, filepath.FromSlash(rel)), mime, err
}

// AudioFilePath returns the full filesystem path of the audio file for a track.
func (s *Store) AudioFilePath(ctx context.Context, trackID int64) (string, error) {
	var root, rel string
	err := s.db.QueryRowContext(ctx, `SELECT l.root_path,af.relative_path FROM audio_files af JOIN libraries l ON l.id=af.library_id WHERE af.track_id=? AND af.status='available' ORDER BY af.id LIMIT 1`, trackID).Scan(&root, &rel)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, filepath.FromSlash(rel)), nil
}

// TrackLyrics returns the embedded lyrics text stored in the tracks table.
func (s *Store) TrackLyrics(ctx context.Context, trackID int64) (string, error) {
	var lyrics sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT lyrics FROM tracks WHERE id=?`, trackID).Scan(&lyrics)
	if err != nil {
		return "", err
	}
	return lyrics.String, nil
}

// ArtworkPath returns the stored path, mime type and source_type of one
// artwork row. Custom covers store only a bare file name (M3) which the
// caller resolves against the custom-images directory — keyed on
// source_type, never on whether the path looks absolute (B1): scanner
// artwork paths may legitimately be relative when the data dir is relative.
func (s *Store) ArtworkPath(ctx context.Context, id int64) (string, string, string, error) {
	var path, mime, sourceType string
	err := s.db.QueryRowContext(ctx, `SELECT source_path,mime_type,source_type FROM artworks WHERE id=?`, id).Scan(&path, &mime, &sourceType)
	return path, mime, sourceType, err
}

func page(f Filters) (int, int) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	return limit, f.Offset
}
func yearDate(year int) string {
	if year <= 0 {
		return ""
	}
	return fmt.Sprintf("%04d-01-01", year)
}
func rawFirst(raw map[string][]string, keys ...string) string {
	// D-9/D62/D-19: tag values may contain NUL separators and other C0
	// control characters (e.g. a catalog number stored as
	// "\x00\x00\x00\x00ARCD0012"). Split on NUL, take the first segment that
	// survives cleaning, strip the remaining control characters (tab becomes
	// a space) and trim; the shared implementation lives in internal/tagclean.
	return tagclean.FirstKey(raw, keys...)
}

// cleanTagValue normalizes one raw tag value (see tagclean.Value).
func cleanTagValue(value string) string {
	return tagclean.Value(value)
}

// tagValueDirtySQL is a SQLite predicate matching values that still carry
// NUL bytes or C0 control characters. NUL cannot be found with instr() on a
// TEXT value (it terminates the string), so the value is cast to BLOB first;
// the GLOB range covers char(1)..char(31) (tab included).
func tagValueDirtySQL(column string) string {
	return `(` + column + ` IS NOT NULL AND (instr(CAST(` + column + ` AS BLOB),x'00')>0 OR ` + column + ` GLOB '*['||char(1)||'-'||char(31)||']*'))`
}

// cleanAlbumTagControlChars is the idempotent repair half of D-9/D62: albums
// imported before rawFirst cleaned tag values may hold NUL/C0 bytes in the
// fields read from tags. The replacement happens in Go because SQL replace()
// cannot remove NUL bytes. Cleaned-empty values become NULL. user_* columns
// are user intent and are never touched.
func (s *Store) cleanAlbumTagControlChars(ctx context.Context) error {
	return s.cleanTagControlCharColumns(ctx, "albums", []string{"label", "catalog_number", "version", "country", "release_date", "original_release_date"})
}

// cleanTrackTagControlChars is the D-19 counterpart of the album repair:
// track-level fields derived from the reader-side rawFirst closure (lyricist,
// arranger, TITLESORT reading) and the artist reading name (from
// ARTISTSORT/ALBUMARTISTSORT tags) may hold NUL/C0 bytes from imports before
// the reader cleaned them. Rescans overwrite the tracks columns, but only
// when a file actually changes, and artists.reading_name is only ever set
// while NULL — neither fixes existing dirty rows, so they are repaired here
// idempotently. Only tag-derived columns are touched (never user_* columns);
// artists.display_name is deliberately excluded because it feeds identity
// matching.
func (s *Store) cleanTrackTagControlChars(ctx context.Context) error {
	if err := s.cleanTagControlCharColumns(ctx, "tracks", []string{"lyricist", "arranger", "reading_title"}); err != nil {
		return err
	}
	return s.cleanTagControlCharColumns(ctx, "artists", []string{"reading_name"})
}

// cleanTagControlCharColumns cleans NUL/C0 bytes from the given tag-derived
// columns of one table (idempotent; cleaned-empty values become NULL).
func (s *Store) cleanTagControlCharColumns(ctx context.Context, table string, columns []string) error {
	for _, column := range columns {
		rows, err := s.db.QueryContext(ctx, `SELECT id,`+column+` FROM `+table+` WHERE `+tagValueDirtySQL(column))
		if err != nil {
			return fmt.Errorf("scan %s.%s: %w", table, column, err)
		}
		type fix struct {
			id    int64
			value string
		}
		var fixes []fix
		for rows.Next() {
			var f fix
			if err = rows.Scan(&f.id, &f.value); err != nil {
				rows.Close()
				return err
			}
			fixes = append(fixes, f)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, f := range fixes {
			cleaned := cleanTagValue(f.value)
			if _, err = s.db.ExecContext(ctx, `UPDATE `+table+` SET `+column+`=NULLIF(?,''),updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, cleaned, f.id); err != nil {
				return fmt.Errorf("clean %s.%s row %d: %w", table, column, f.id, err)
			}
		}
	}
	return nil
}
func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
func formatBytes(value int64) string {
	const unit = 1024
	if value < unit {
		return fmt.Sprintf("%d B", value)
	}
	div, exp := int64(unit), 0
	for n := value / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(value)/float64(div), "KMGTPE"[exp])
}
// AlbumFolder returns the slash-normalized album directory for a relative audio
// file path, collapsing multi-disc leaf folders (CD1, Disc 2, Disk 3, ...) to
// their parent album folder.
func AlbumFolder(relative string) string {
	dir := filepath.ToSlash(filepath.Dir(relative))
	base := strings.ToLower(filepath.Base(dir))
	for _, prefix := range []string{"cd", "disc", "disk"} {
		tail := strings.TrimSpace(strings.TrimPrefix(base, prefix))
		tail = strings.TrimLeft(tail, " _-")
		if tail != "" {
			if _, err := strconv.Atoi(tail); err == nil {
				return filepath.ToSlash(filepath.Dir(dir))
			}
		}
	}
	return dir
}
func albumFolder(relative string) string { return AlbumFolder(relative) }
func ScanTimestamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
