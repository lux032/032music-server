package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	TelegramDefaultBatchCollapseThreshold = 5
	TelegramMinBatchCollapseThreshold     = 1
	TelegramMaxBatchCollapseThreshold     = 50
	telegramTimeLayout                    = "2006-01-02T15:04:05.000Z"
	telegramSummaryChunkSize              = 400
)

// ErrTelegramIncompleteCredentials is returned when enabling Telegram
// notifications without an effective bot token or target chat ID.
var ErrTelegramIncompleteCredentials = errors.New("telegram notifications require bot token and chat id when enabled")

// TelegramNotificationSettings is safe for presentation: bot_token is write-only.
type TelegramNotificationSettings struct {
	Enabled                bool   `json:"enabled"`
	BotTokenSet            bool   `json:"botTokenSet"`
	ChatID                 string `json:"chatId"`
	MessageThreadID        int64  `json:"messageThreadId"`
	APIBaseURL             string `json:"apiBaseUrl"`
	BatchCollapseThreshold int    `json:"batchCollapseThreshold"`
	LastSentAt             string `json:"lastSentAt"`
	LastError              string `json:"lastError"`
	LastErrorAt            string `json:"lastErrorAt"`
	UpdatedAt              string `json:"updatedAt"`
}

// TelegramNotificationCredentials is only for constructing backend clients.
// JSON and fmt formatting intentionally omit the secret token.
type TelegramNotificationCredentials struct {
	BotToken string `json:"-"`
}

func (TelegramNotificationCredentials) String() string   { return "[telegram credentials]" }
func (TelegramNotificationCredentials) GoString() string { return "[telegram credentials]" }

// TelegramDeliveryConfig is a single-query atomic snapshot used by backend
// delivery code so token, destination, relay URL, and cooldown never mix across
// concurrent settings saves.
type TelegramDeliveryConfig struct {
	Enabled                bool
	BotToken               string `json:"-"`
	ChatID                 string
	MessageThreadID        int64
	APIBaseURL             string
	BatchCollapseThreshold int
	CooldownUntil          time.Time
	UpdatedAt              string
}

func (TelegramDeliveryConfig) String() string   { return "[telegram delivery config]" }
func (TelegramDeliveryConfig) GoString() string { return "[telegram delivery config]" }

// TelegramNotificationSettingsUpdate carries write-only credentials; never use it as a response DTO.
type TelegramNotificationSettingsUpdate struct {
	Enabled                bool
	BotToken               string `json:"-"`
	ClearToken             bool
	ChatID                 string
	MessageThreadID        int64
	APIBaseURL             string
	BatchCollapseThreshold int
}

func (TelegramNotificationSettingsUpdate) String() string   { return "[telegram settings update]" }
func (TelegramNotificationSettingsUpdate) GoString() string { return "[telegram settings update]" }

type TelegramOutboxInput struct {
	ScanJobID   int64
	Kind        string
	AlbumID     int64
	MessageText string
}

type TelegramOutboxItem struct {
	ID            int64  `json:"id"`
	ScanJobID     int64  `json:"scanJobId"`
	Kind          string `json:"kind"`
	AlbumID       int64  `json:"albumId,omitempty"`
	MessageText   string `json:"messageText"`
	Status        string `json:"status"`
	Attempts      int    `json:"attempts"`
	NextAttemptAt string `json:"nextAttemptAt"`
	LastError     string `json:"lastError"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`
}

type TelegramOutboxStats struct {
	Pending int64 `json:"pending"`
	Failed  int64 `json:"failed"`
}

type TelegramAlbumSummary struct {
	AlbumID        int64
	Title          string
	Artist         string
	Year           int
	TotalTracks    int64
	Formats        string
	MaxSampleRate  int
	MaxBitDepth    int
	MaxBitrateKbps int
}

func formatTelegramTime(t time.Time) string {
	if t.IsZero() {
		t = time.Now()
	}
	return t.UTC().Format(telegramTimeLayout)
}

func parseTelegramTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{telegramTimeLayout, time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

func (s *Store) TelegramNotificationSettings(ctx context.Context) (TelegramNotificationSettings, error) {
	var v TelegramNotificationSettings
	var enabled int
	var threadID sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT enabled, bot_token<>'', chat_id, message_thread_id, api_base_url,
		       batch_collapse_threshold, last_sent_at, last_error, last_error_at, updated_at
		FROM telegram_notification_settings WHERE id=1`,
	).Scan(
		&enabled, &v.BotTokenSet, &v.ChatID, &threadID, &v.APIBaseURL,
		&v.BatchCollapseThreshold, &v.LastSentAt, &v.LastError, &v.LastErrorAt, &v.UpdatedAt,
	)
	if err != nil {
		return v, err
	}
	v.Enabled = enabled != 0
	if threadID.Valid && threadID.Int64 > 0 {
		v.MessageThreadID = threadID.Int64
	}
	return v, nil
}

func (s *Store) TelegramNotificationCredentials(ctx context.Context) (TelegramNotificationCredentials, error) {
	var v TelegramNotificationCredentials
	err := s.db.QueryRowContext(ctx, `SELECT bot_token FROM telegram_notification_settings WHERE id=1`).Scan(&v.BotToken)
	return v, err
}

func (s *Store) TelegramDeliveryConfig(ctx context.Context) (TelegramDeliveryConfig, error) {
	var v TelegramDeliveryConfig
	var enabled int
	var threadID sql.NullInt64
	var cooldownRaw string
	err := s.db.QueryRowContext(ctx, `
		SELECT enabled, bot_token, chat_id, message_thread_id, api_base_url,
		       batch_collapse_threshold, cooldown_until, updated_at
		FROM telegram_notification_settings WHERE id=1`,
	).Scan(
		&enabled, &v.BotToken, &v.ChatID, &threadID, &v.APIBaseURL,
		&v.BatchCollapseThreshold, &cooldownRaw, &v.UpdatedAt,
	)
	if err != nil {
		return v, err
	}
	v.Enabled = enabled != 0
	v.BotToken = strings.TrimSpace(v.BotToken)
	v.ChatID = strings.TrimSpace(v.ChatID)
	if threadID.Valid && threadID.Int64 > 0 {
		v.MessageThreadID = threadID.Int64
	}
	if parsed, ok := parseTelegramTime(cooldownRaw); ok {
		v.CooldownUntil = parsed
	}
	return v, nil
}

func (s *Store) UpdateTelegramNotificationSettings(ctx context.Context, v TelegramNotificationSettingsUpdate) error {
	if v.BatchCollapseThreshold == 0 {
		v.BatchCollapseThreshold = TelegramDefaultBatchCollapseThreshold
	}
	if v.BatchCollapseThreshold < TelegramMinBatchCollapseThreshold || v.BatchCollapseThreshold > TelegramMaxBatchCollapseThreshold {
		return fmt.Errorf("batch collapse threshold must be between %d and %d", TelegramMinBatchCollapseThreshold, TelegramMaxBatchCollapseThreshold)
	}
	if v.MessageThreadID < 0 {
		return errors.New("message thread id must be positive")
	}

	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var curToken, curChatID, curBaseURL string
	if err = tx.QueryRowContext(ctx, `SELECT bot_token, chat_id, api_base_url FROM telegram_notification_settings WHERE id=1`).Scan(&curToken, &curChatID, &curBaseURL); err != nil {
		return err
	}

	enabled := v.Enabled
	nextToken := strings.TrimSpace(v.BotToken)
	if v.ClearToken {
		enabled = false
		nextToken = ""
	} else if nextToken == "" {
		nextToken = strings.TrimSpace(curToken)
	}

	chatID := strings.TrimSpace(v.ChatID)
	if enabled && (nextToken == "" || chatID == "") {
		return ErrTelegramIncompleteCredentials
	}

	var threadID any
	if v.MessageThreadID > 0 {
		threadID = v.MessageThreadID
	}
	baseURL := strings.TrimRight(strings.TrimSpace(v.APIBaseURL), "/")
	resetCooldown := nextToken != strings.TrimSpace(curToken) || chatID != strings.TrimSpace(curChatID) || baseURL != strings.TrimRight(strings.TrimSpace(curBaseURL), "/") || !enabled

	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_settings
		SET enabled=?,
		    bot_token=?,
		    chat_id=?,
		    message_thread_id=?,
		    api_base_url=?,
		    batch_collapse_threshold=?,
		    cooldown_until=CASE WHEN ? THEN '' ELSE cooldown_until END,
		    updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		WHERE id=1`,
		boolInt(enabled),
		nextToken,
		chatID,
		threadID,
		baseURL,
		v.BatchCollapseThreshold,
		boolInt(resetCooldown),
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) EnqueueTelegramNotifications(ctx context.Context, items []TelegramOutboxInput, now time.Time) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := enqueueTelegramNotificationsTx(ctx, tx, items, now); err != nil {
		return err
	}
	return tx.Commit()
}

// EnqueueTelegramNotificationsIfEnabled atomically verifies that Telegram
// notifications remain enabled, configured, and on the expected settings
// revision before inserting outbox rows.
func (s *Store) EnqueueTelegramNotificationsIfEnabled(ctx context.Context, expectedUpdatedAt string, items []TelegramOutboxInput, now time.Time) (bool, error) {
	if len(items) == 0 {
		return false, nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var enabled int
	var token, chatID, updatedAt string
	if err = tx.QueryRowContext(ctx, `SELECT enabled, bot_token, chat_id, updated_at FROM telegram_notification_settings WHERE id=1`).Scan(&enabled, &token, &chatID, &updatedAt); err != nil {
		return false, err
	}
	if enabled == 0 || strings.TrimSpace(token) == "" || strings.TrimSpace(chatID) == "" {
		return false, nil
	}
	if expectedUpdatedAt != "" && updatedAt != expectedUpdatedAt {
		return false, nil
	}
	if err = enqueueTelegramNotificationsTx(ctx, tx, items, now); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func enqueueTelegramNotificationsTx(ctx context.Context, tx *sql.Tx, items []TelegramOutboxInput, now time.Time) error {
	ts := formatTelegramTime(now)
	for _, item := range items {
		text := strings.TrimSpace(item.MessageText)
		if text == "" {
			continue
		}
		kind := item.Kind
		if kind != "summary" {
			kind = "album"
		}
		var albumID any
		if item.AlbumID > 0 {
			albumID = item.AlbumID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO telegram_notification_outbox(scan_job_id, kind, album_id, message_text, status, attempts, next_attempt_at, last_error, created_at, updated_at)
			VALUES(?, ?, ?, ?, 'pending', 0, ?, '', ?, ?)`,
			item.ScanJobID, kind, albumID, text, ts, ts, ts,
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) NextDueTelegramNotification(ctx context.Context, now time.Time) (TelegramOutboxItem, bool, error) {
	var item TelegramOutboxItem
	var albumID sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, scan_job_id, kind, album_id, message_text, status, attempts, next_attempt_at, last_error, created_at, updated_at
		FROM telegram_notification_outbox
		WHERE status='pending' AND next_attempt_at <= ?
		ORDER BY next_attempt_at ASC, id ASC
		LIMIT 1`,
		formatTelegramTime(now),
	).Scan(
		&item.ID, &item.ScanJobID, &item.Kind, &albumID, &item.MessageText,
		&item.Status, &item.Attempts, &item.NextAttemptAt, &item.LastError, &item.CreatedAt, &item.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return TelegramOutboxItem{}, false, nil
	}
	if err != nil {
		return TelegramOutboxItem{}, false, err
	}
	if albumID.Valid {
		item.AlbumID = albumID.Int64
	}
	return item, true, nil
}

func (s *Store) NextTelegramAttemptAt(ctx context.Context) (time.Time, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `
		SELECT next_attempt_at
		FROM telegram_notification_outbox
		WHERE status='pending'
		ORDER BY next_attempt_at ASC, id ASC
		LIMIT 1`,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	parsed, ok := parseTelegramTime(raw)
	return parsed, ok, nil
}

func (s *Store) CompleteTelegramNotification(ctx context.Context, id int64, sentAt time.Time) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE id=?`, id); err != nil {
		return err
	}
	ts := formatTelegramTime(sentAt)
	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_settings
		SET last_sent_at=?, last_error='', last_error_at='', cooldown_until='', updated_at=?
		WHERE id=1`,
		ts, ts,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RecordTelegramSendSuccess(ctx context.Context, sentAt time.Time) error {
	ts := formatTelegramTime(sentAt)
	_, err := s.db.ExecContext(ctx, `
		UPDATE telegram_notification_settings
		SET last_sent_at=?, last_error='', last_error_at='', cooldown_until='', updated_at=?
		WHERE id=1`,
		ts, ts,
	)
	return err
}

func (s *Store) RecordTelegramError(ctx context.Context, errMsg string, at time.Time) error {
	ts := formatTelegramTime(at)
	_, err := s.db.ExecContext(ctx, `
		UPDATE telegram_notification_settings
		SET last_error=?, last_error_at=?, updated_at=?
		WHERE id=1`,
		errMsg, ts, ts,
	)
	return err
}

func (s *Store) RescheduleTelegramNotification(ctx context.Context, id int64, attempts int, nextAttemptAt time.Time, errMsg string, at time.Time) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ts := formatTelegramTime(at)
	nextTS := formatTelegramTime(nextAttemptAt)
	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_outbox
		SET attempts=?, next_attempt_at=?, last_error=?, updated_at=?
		WHERE id=?`,
		attempts, nextTS, errMsg, ts, id,
	); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_settings
		SET last_error=?, last_error_at=?, updated_at=?
		WHERE id=1`,
		errMsg, ts, ts,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// RescheduleTelegramRateLimited defers a rate-limited row without consuming
// its transient failure attempt budget, and persists a destination-wide
// cooldown deadline so subsequent worker wakeups also honor retry_after.
func (s *Store) RescheduleTelegramRateLimited(ctx context.Context, id int64, nextAttemptAt, cooldownUntil time.Time, errMsg string, at time.Time) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ts := formatTelegramTime(at)
	nextTS := formatTelegramTime(nextAttemptAt)
	coolTS := formatTelegramTime(cooldownUntil)
	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_outbox
		SET next_attempt_at=?, last_error=?, updated_at=?
		WHERE id=?`,
		nextTS, errMsg, ts, id,
	); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_settings
		SET cooldown_until=CASE WHEN cooldown_until='' OR cooldown_until < ? THEN ? ELSE cooldown_until END,
		    last_error=?, last_error_at=?, updated_at=?
		WHERE id=1`,
		coolTS, coolTS, errMsg, ts, ts,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) FailTelegramNotification(ctx context.Context, id int64, attempts int, errMsg string, at time.Time) error {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ts := formatTelegramTime(at)
	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_outbox
		SET status='failed', attempts=?, last_error=?, updated_at=?
		WHERE id=?`,
		attempts, errMsg, ts, id,
	); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_settings
		SET last_error=?, last_error_at=?, updated_at=?
		WHERE id=1`,
		errMsg, ts, ts,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) TelegramOutboxStats(ctx context.Context) (TelegramOutboxStats, error) {
	var stats TelegramOutboxStats
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN status='pending' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status='failed' THEN 1 ELSE 0 END), 0)
		FROM telegram_notification_outbox`,
	).Scan(&stats.Pending, &stats.Failed)
	return stats, err
}

func (s *Store) ListFailedTelegramNotifications(ctx context.Context, limit int) ([]TelegramOutboxItem, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, scan_job_id, kind, album_id, message_text, status, attempts, next_attempt_at, last_error, created_at, updated_at
		FROM telegram_notification_outbox
		WHERE status='failed'
		ORDER BY updated_at DESC, id DESC
		LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []TelegramOutboxItem
	for rows.Next() {
		var item TelegramOutboxItem
		var albumID sql.NullInt64
		if err = rows.Scan(
			&item.ID, &item.ScanJobID, &item.Kind, &albumID, &item.MessageText,
			&item.Status, &item.Attempts, &item.NextAttemptAt, &item.LastError, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if albumID.Valid {
			item.AlbumID = albumID.Int64
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) RetryFailedTelegramNotifications(ctx context.Context, now time.Time) (int64, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	ts := formatTelegramTime(now)
	res, err := tx.ExecContext(ctx, `
		UPDATE telegram_notification_outbox
		SET status='pending', attempts=0, next_attempt_at=?, last_error='', updated_at=?
		WHERE status='failed'`,
		ts, ts,
	)
	if err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_settings
		SET last_error='', last_error_at='', updated_at=?
		WHERE id=1`,
		ts,
	); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return affected, nil
}

func (s *Store) ClearFailedTelegramNotifications(ctx context.Context, now time.Time) (int64, error) {
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE status='failed'`)
	if err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	ts := formatTelegramTime(now)
	if _, err = tx.ExecContext(ctx, `
		UPDATE telegram_notification_settings
		SET last_error='', last_error_at='', updated_at=?
		WHERE id=1`,
		ts,
	); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return affected, nil
}

// TelegramAlbumSummariesByIDs loads album summaries in bounded SQLite parameter
// chunks. When includeAudioSpec is true, the advertised sample rate, bit depth,
// and bitrate are all derived from a single representative highest-quality
// available audio file per album rather than independent column maxima.
func (s *Store) TelegramAlbumSummariesByIDs(ctx context.Context, albumIDs []int64, includeAudioSpec bool) (map[int64]TelegramAlbumSummary, error) {
	out := make(map[int64]TelegramAlbumSummary, len(albumIDs))
	if len(albumIDs) == 0 {
		return out, nil
	}
	unique := make([]int64, 0, len(albumIDs))
	seen := make(map[int64]struct{}, len(albumIDs))
	for _, id := range albumIDs {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return out, nil
	}

	for start := 0; start < len(unique); start += telegramSummaryChunkSize {
		end := start + telegramSummaryChunkSize
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		if err := s.loadTelegramAlbumSummaryChunk(ctx, chunk, includeAudioSpec, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) loadTelegramAlbumSummaryChunk(ctx context.Context, chunk []int64, includeAudioSpec bool, out map[int64]TelegramAlbumSummary) error {
	placeholders := make([]string, len(chunk))
	args := make([]any, len(chunk))
	for i, id := range chunk {
		placeholders[i] = "?"
		args[i] = id
	}
	inClause := strings.Join(placeholders, ",")

	var query string
	if includeAudioSpec {
		query = `SELECT
			a.id,
			COALESCE(a.user_title, a.title),
			` + albumArtistSQL + `,
			COALESCE(a.user_release_year, a.release_year, 0),
			(SELECT COUNT(*) FROM tracks t WHERE t.album_id=a.id AND ` + trackVisibleSQL("t.id") + `),
			COALESCE((SELECT GROUP_CONCAT(DISTINCT UPPER(af.container)) FROM tracks t JOIN audio_files af ON af.track_id=t.id AND af.status='available' WHERE t.album_id=a.id), ''),
			COALESCE(best.sample_rate, 0),
			COALESCE(best.bit_depth, 0),
			COALESCE(best.bitrate, 0)
			FROM albums a
			LEFT JOIN (
				SELECT album_id, sample_rate, bit_depth, bitrate
				FROM (
					SELECT
						t.album_id AS album_id,
						af.sample_rate AS sample_rate,
						af.bit_depth AS bit_depth,
						af.bitrate AS bitrate,
						ROW_NUMBER() OVER (
							PARTITION BY t.album_id
							ORDER BY COALESCE(af.bit_depth, 0) DESC, COALESCE(af.sample_rate, 0) DESC, COALESCE(af.bitrate, 0) DESC, af.id ASC
						) AS rn
					FROM tracks t
					JOIN audio_files af ON af.track_id=t.id AND af.status='available'
					WHERE t.album_id IN (` + inClause + `)
				)
				WHERE rn = 1
			) best ON best.album_id = a.id
			WHERE a.id IN (` + inClause + `)`
		doubleArgs := make([]any, 0, len(args)*2)
		doubleArgs = append(doubleArgs, args...)
		doubleArgs = append(doubleArgs, args...)
		args = doubleArgs
	} else {
		query = `SELECT
			a.id,
			COALESCE(a.user_title, a.title),
			` + albumArtistSQL + `,
			COALESCE(a.user_release_year, a.release_year, 0),
			(SELECT COUNT(*) FROM tracks t WHERE t.album_id=a.id AND ` + trackVisibleSQL("t.id") + `),
			'', 0, 0, 0
			FROM albums a
			WHERE a.id IN (` + inClause + `)`
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item TelegramAlbumSummary
		if err = rows.Scan(
			&item.AlbumID, &item.Title, &item.Artist, &item.Year,
			&item.TotalTracks, &item.Formats, &item.MaxSampleRate, &item.MaxBitDepth, &item.MaxBitrateKbps,
		); err != nil {
			return err
		}
		out[item.AlbumID] = item
	}
	return rows.Err()
}
