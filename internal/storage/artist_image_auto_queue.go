package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ArtistImageAutoQueueMaxAttempts is the maximum retry attempts before an
// artist image auto-queue row enters terminal status='failed'.
const ArtistImageAutoQueueMaxAttempts = 3

// ArtistImageAutoQueueFailedItem is one active (non-stale) failed entry in
// artist_image_auto_queue enriched with performer classification and
// double-boundary sanitized error text.
type ArtistImageAutoQueueFailedItem struct {
	ArtistID      int64  `json:"artistId"`
	ArtistName    string `json:"artistName"`
	IsPerformer   bool   `json:"isPerformer"`
	TriggerSource string `json:"triggerSource"`
	Status        string `json:"status"`
	Attempts      int    `json:"attempts"`
	MaxAttempts   int    `json:"maxAttempts"`
	LastError     string `json:"lastError"`
	NextRetryAt   string `json:"nextRetryAt,omitempty"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`
}

// ArtistImageAutoQueueFailurePage is a paginated snapshot of active failed
// image auto-queue rows plus a reason summary aggregated across all matching
// failed items.
type ArtistImageAutoQueueFailurePage struct {
	Items         []ArtistImageAutoQueueFailedItem `json:"items"`
	Total         int                              `json:"total"`
	Limit         int                              `json:"limit"`
	Offset        int                              `json:"offset"`
	ReasonSummary []DiagnosticReasonCount          `json:"reasonSummary"`
}

// ArtistImageAutoQueueRetryTxResult reports the atomic outcome of a
// retry-only state-guarded transition on artist_image_auto_queue.
type ArtistImageAutoQueueRetryTxResult struct {
	ArtistID              int64
	Matched               bool
	Retried               bool
	ClearedNoLongerNeeded bool
	Status                string
}

// ArtistImageAutoQueueItem represents a newly MusicBrainz-confirmed artist
// queued for background AI-gated avatar acquisition or unaudited-avatar audit.
type ArtistImageAutoQueueItem struct {
	ArtistID      int64  `json:"artistId"`
	ArtistName    string `json:"artistName"`
	TriggerSource string `json:"triggerSource"`
	Status        string `json:"status"`
	Attempts      int    `json:"attempts"`
	NextRetryAt   string `json:"nextRetryAt,omitempty"`
	LastError     string `json:"lastError,omitempty"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`
}

// ArtistImageAutoQueueStats summarizes persistent queue backlog for worker
// wake scheduling and admin status display.
type ArtistImageAutoQueueStats struct {
	Pending     int    `json:"pending"`
	Running     int    `json:"running"`
	Failed      int    `json:"failed"`
	NextRetryAt string `json:"nextRetryAt,omitempty"`
}

// ArtistHasConfirmedMusicBrainz reports whether artistID (or a merged-in
// source artist) currently holds a confirmed MusicBrainz external profile.
func (s *Store) ArtistHasConfirmedMusicBrainz(ctx context.Context, artistID int64) (bool, error) {
	canonicalID, err := s.CanonicalArtistID(ctx, artistID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	var has bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM artist_external_profiles p
		WHERE p.source='musicbrainz'
		  AND (p.artist_id=? OR p.artist_id IN (SELECT ma.id FROM artists ma WHERE ma.merged_into_artist_id=?))
	)`, canonicalID, canonicalID).Scan(&has)
	return has, err
}

// HasPendingArtistImageCandidate reports whether artistID currently has any
// unresolved review card in artist_image_candidates.
func (s *Store) HasPendingArtistImageCandidate(ctx context.Context, artistID int64) (bool, error) {
	var has bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artist_image_candidates WHERE artist_id=? AND status='pending')`, artistID).Scan(&has)
	return has, err
}

// EnqueueArtistImageAutoQueue idempotently inserts or re-arms a canonical
// unmerged artist in artist_image_auto_queue only when the artist has no
// custom avatar and holds a confirmed MusicBrainz identity.
func (s *Store) EnqueueArtistImageAutoQueue(ctx context.Context, artistID int64, triggerSource string) (bool, error) {
	if artistID <= 0 {
		return false, nil
	}
	triggerSource = strings.TrimSpace(triggerSource)
	if triggerSource == "" {
		triggerSource = "auto_match"
	}
	canonicalID, err := s.CanonicalArtistID(ctx, artistID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_image_auto_queue SET artist_id=artist_id WHERE 0`); err != nil {
		return false, err
	}
	var eligible bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM artists a
		WHERE a.id=? AND a.merged_into_artist_id IS NULL
		  AND EXISTS(
		      SELECT 1 FROM artist_external_profiles p
		      WHERE p.source='musicbrainz'
		        AND (p.artist_id=a.id OR p.artist_id IN (SELECT ma.id FROM artists ma WHERE ma.merged_into_artist_id=a.id))
		  )
		  AND NOT EXISTS(SELECT 1 FROM artist_custom_images ci WHERE ci.artist_id=a.id)
		  AND NOT EXISTS(SELECT 1 FROM artist_custom_images ci JOIN artists ma ON ma.id=ci.artist_id WHERE ma.merged_into_artist_id=a.id)
	)`, canonicalID).Scan(&eligible); err != nil {
		return false, err
	}
	if !eligible {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO artist_image_auto_queue(artist_id,trigger_source,status,attempts,next_retry_at,last_error)
		VALUES(?,?,'pending',0,NULL,'')
		ON CONFLICT(artist_id) DO UPDATE SET
			trigger_source=excluded.trigger_source,
			status='pending',
			attempts=0,
			next_retry_at=NULL,
			last_error='',
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		WHERE artist_image_auto_queue.status<>'running'`, canonicalID, triggerSource)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

// ClaimNextArtistImageAutoQueueItem claims the oldest ready pending item in
// artist_image_auto_queue and marks it running. Returns sql.ErrNoRows when no
// ready item is currently due.
func (s *Store) ClaimNextArtistImageAutoQueueItem(ctx context.Context) (ArtistImageAutoQueueItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ArtistImageAutoQueueItem{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_image_auto_queue SET artist_id=artist_id WHERE 0`); err != nil {
		return ArtistImageAutoQueueItem{}, err
	}
	var item ArtistImageAutoQueueItem
	err = tx.QueryRowContext(ctx, `SELECT q.artist_id,COALESCE(a.user_display_name,a.display_name),q.trigger_source,q.status,q.attempts,COALESCE(q.next_retry_at,''),q.last_error,q.created_at,q.updated_at
		FROM artist_image_auto_queue q
		JOIN artists a ON a.id=q.artist_id
		WHERE q.status='pending'
		  AND (q.next_retry_at IS NULL OR q.next_retry_at<=strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		ORDER BY COALESCE(q.next_retry_at,q.created_at) ASC, q.created_at ASC
		LIMIT 1`).Scan(
		&item.ArtistID, &item.ArtistName, &item.TriggerSource, &item.Status,
		&item.Attempts, &item.NextRetryAt, &item.LastError, &item.CreatedAt, &item.UpdatedAt,
	)
	if err != nil {
		return ArtistImageAutoQueueItem{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_image_auto_queue SET status='running',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`, item.ArtistID); err != nil {
		return ArtistImageAutoQueueItem{}, err
	}
	if err = tx.Commit(); err != nil {
		return ArtistImageAutoQueueItem{}, err
	}
	item.Status = "running"
	return item, nil
}

// CompleteArtistImageAutoQueueItem removes a finished item from the persistent
// auto-ingest queue.
func (s *Store) CompleteArtistImageAutoQueueItem(ctx context.Context, artistID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM artist_image_auto_queue WHERE artist_id=?`, artistID)
	return err
}

// RetryArtistImageAutoQueueItem increments attempts for a transiently failed
// item and schedules a future retry until maxAttempts is reached, after which
// the row transitions to failed.
func (s *Store) RetryArtistImageAutoQueueItem(ctx context.Context, artistID int64, backoff time.Duration, maxAttempts int, errText string) (bool, error) {
	if maxAttempts < 1 {
		maxAttempts = ArtistImageAutoQueueMaxAttempts
	}
	errText = SanitizeAndTruncateError(errText, DefaultDiagnosticErrorMaxRunes)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_image_auto_queue SET artist_id=artist_id WHERE 0`); err != nil {
		return false, err
	}
	var attempts int
	if err = tx.QueryRowContext(ctx, `SELECT attempts FROM artist_image_auto_queue WHERE artist_id=?`, artistID).Scan(&attempts); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	attempts++
	if attempts >= maxAttempts {
		if _, err = tx.ExecContext(ctx, `UPDATE artist_image_auto_queue SET status='failed',attempts=?,next_retry_at=NULL,last_error=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`, attempts, errText, artistID); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	secs := int(backoff / time.Second)
	if secs < 1 {
		secs = 1
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_image_auto_queue SET status='pending',attempts=?,next_retry_at=strftime('%Y-%m-%dT%H:%M:%fZ','now',?),last_error=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`,
		attempts, fmt.Sprintf("+%d seconds", secs), errText, artistID); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// RecoverArtistImageAutoQueue resets any rows left in running state by a prior
// server restart back to pending so the worker resumes cleanly.
func (s *Store) RecoverArtistImageAutoQueue(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE artist_image_auto_queue SET status='pending',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE status='running'`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// artistImageAutoQueueActiveFailedPredicate mirrors processAutoQueuedArtistImage:
// a failed image auto-queue row stays active unless the artist is missing/merged,
// lacks a confirmed MusicBrainz profile, has a custom avatar, or already has a
// cached avatar that either passed VLM audit (verdict='keep' matching content_hash)
// or was fetched after this queue row's failure timestamp. Unaudited legacy cached
// avatars that failed VLM audit remain visible and retryable.
const artistImageAutoQueueActiveFailedPredicate = `(
	a.id IS NOT NULL
	AND a.merged_into_artist_id IS NULL
	AND EXISTS(
		SELECT 1 FROM artist_external_profiles p
		WHERE p.source='musicbrainz'
		  AND (p.artist_id=a.id OR p.artist_id IN (SELECT ma.id FROM artists ma WHERE ma.merged_into_artist_id=a.id))
	)
	AND NOT EXISTS(SELECT 1 FROM artist_custom_images ci WHERE ci.artist_id=a.id)
	AND NOT EXISTS(SELECT 1 FROM artist_custom_images ci JOIN artists ma ON ma.id=ci.artist_id WHERE ma.merged_into_artist_id=a.id)
	AND NOT EXISTS(
		SELECT 1 FROM artist_image_cache c
		WHERE (c.artist_id=a.id OR c.artist_id IN (SELECT ma.id FROM artists ma WHERE ma.merged_into_artist_id=a.id))
		  AND COALESCE(c.cache_path,'')<>''
		  AND (
			c.fetched_at > q.updated_at
			OR EXISTS(
				SELECT 1 FROM artist_image_reviews r
				WHERE r.artist_id=a.id AND r.verdict='keep' AND r.image_hash<>'' AND r.image_hash=c.content_hash
			)
		  )
	)
)`

// ArtistImageAutoQueueStats reports current pending/running and non-stale
// failed counts plus the earliest scheduled retry timestamp among future
// pending rows. Stale failed rows (merged/deleted artists, custom avatars,
// keep-reviewed or post-failure cached avatars, or artists without confirmed
// MusicBrainz identity) are excluded and lazily removed.
func (s *Store) ArtistImageAutoQueueStats(ctx context.Context) (ArtistImageAutoQueueStats, error) {
	var stats ArtistImageAutoQueueStats
	var staleFailed int
	err := s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN q.status='pending' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN q.status='running' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN q.status='failed' AND `+artistImageAutoQueueActiveFailedPredicate+` THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN q.status='failed' AND NOT `+artistImageAutoQueueActiveFailedPredicate+` THEN 1 ELSE 0 END), 0),
		COALESCE(MIN(CASE WHEN q.status='pending' AND q.next_retry_at IS NOT NULL AND q.next_retry_at>strftime('%Y-%m-%dT%H:%M:%fZ','now') THEN q.next_retry_at END), '')
	FROM artist_image_auto_queue q
	LEFT JOIN artists a ON a.id=q.artist_id`).Scan(&stats.Pending, &stats.Running, &stats.Failed, &staleFailed, &stats.NextRetryAt)
	if err != nil {
		return stats, err
	}
	if staleFailed > 0 {
		_, _ = s.PruneStaleFailedArtistImageAutoQueue(ctx)
	}
	return stats, nil
}

// PruneStaleFailedArtistImageAutoQueue atomically deletes status='failed' rows
// that are no longer active inside a single guarded DELETE statement
// (eliminating TOCTOU between read and delete).
func (s *Store) PruneStaleFailedArtistImageAutoQueue(ctx context.Context) (int64, error) {
	const query = `DELETE FROM artist_image_auto_queue
		WHERE status='failed'
		  AND NOT EXISTS(
			SELECT 1 FROM artists a
			WHERE a.id=artist_image_auto_queue.artist_id
			  AND a.merged_into_artist_id IS NULL
			  AND EXISTS(
				SELECT 1 FROM artist_external_profiles p
				WHERE p.source='musicbrainz'
				  AND (p.artist_id=a.id OR p.artist_id IN (SELECT ma.id FROM artists ma WHERE ma.merged_into_artist_id=a.id))
			  )
			  AND NOT EXISTS(SELECT 1 FROM artist_custom_images ci WHERE ci.artist_id=a.id)
			  AND NOT EXISTS(SELECT 1 FROM artist_custom_images ci JOIN artists ma ON ma.id=ci.artist_id WHERE ma.merged_into_artist_id=a.id)
			  AND NOT EXISTS(
				SELECT 1 FROM artist_image_cache c
				WHERE (c.artist_id=a.id OR c.artist_id IN (SELECT ma.id FROM artists ma WHERE ma.merged_into_artist_id=a.id))
				  AND COALESCE(c.cache_path,'')<>''
				  AND (
					c.fetched_at > artist_image_auto_queue.updated_at
					OR EXISTS(
						SELECT 1 FROM artist_image_reviews r
						WHERE r.artist_id=a.id AND r.verdict='keep' AND r.image_hash<>'' AND r.image_hash=c.content_hash
					)
				  )
			  )
		  )`
	var deleted int64
	err := withBusyRetry(ctx, func() error {
		res, execErr := s.db.ExecContext(ctx, query)
		if execErr != nil {
			return execErr
		}
		deleted, execErr = res.RowsAffected()
		return execErr
	})
	return deleted, err
}

// RetryFailedArtistImageAutoQueueItem atomically retries a single failed
// artist_image_auto_queue row inside one write transaction without ever
// inserting a missing/dismissed row or clobbering pending/running rows.
// When verifiedDiskHash is non-empty (caller verified the cached file exists on
// disk), an artist whose artist_image_reviews has verdict='keep' for that hash
// is treated as no longer needing backfill and its failed row is deleted.
// Unaudited cached avatars or missing disk files remain eligible for retry.
func (s *Store) RetryFailedArtistImageAutoQueueItem(ctx context.Context, artistID int64, verifiedDiskHash string) (ArtistImageAutoQueueRetryTxResult, error) {
	out := ArtistImageAutoQueueRetryTxResult{ArtistID: artistID}
	if artistID <= 0 {
		return out, nil
	}
	verifiedDiskHash = strings.TrimSpace(verifiedDiskHash)
	err := withBusyRetry(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, `UPDATE artist_image_auto_queue SET artist_id=artist_id WHERE 0`); err != nil {
			return err
		}

		var curStatus string
		if err = tx.QueryRowContext(ctx, `SELECT status FROM artist_image_auto_queue WHERE artist_id=?`, artistID).Scan(&curStatus); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				out = ArtistImageAutoQueueRetryTxResult{ArtistID: artistID, Matched: false, Status: ""}
				return tx.Commit()
			}
			return err
		}
		if curStatus != "failed" {
			out = ArtistImageAutoQueueRetryTxResult{ArtistID: artistID, Matched: false, Status: curStatus}
			return tx.Commit()
		}

		// Verify the exact same eligibility rules as EnqueueArtistImageAutoQueue
		// on artistID itself (never silently following a merge chain onto another
		// artist row).
		var eligible bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM artists a
			WHERE a.id=? AND a.merged_into_artist_id IS NULL
			  AND EXISTS(
				SELECT 1 FROM artist_external_profiles p
				WHERE p.source='musicbrainz'
				  AND (p.artist_id=a.id OR p.artist_id IN (SELECT ma.id FROM artists ma WHERE ma.merged_into_artist_id=a.id))
			  )
			  AND NOT EXISTS(SELECT 1 FROM artist_custom_images ci WHERE ci.artist_id=a.id)
			  AND NOT EXISTS(SELECT 1 FROM artist_custom_images ci JOIN artists ma ON ma.id=ci.artist_id WHERE ma.merged_into_artist_id=a.id)
		)`, artistID).Scan(&eligible); err != nil {
			return err
		}

		// If the caller verified a valid cached file on disk AND that exact hash
		// already passed VLM review with verdict='keep', no further work is needed.
		if eligible && verifiedDiskHash != "" {
			var alreadyKept bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM artist_image_reviews r
				WHERE r.artist_id=? AND r.verdict='keep' AND r.image_hash<>'' AND r.image_hash=?
			)`, artistID, verifiedDiskHash).Scan(&alreadyKept); err != nil {
				return err
			}
			if alreadyKept {
				eligible = false
			}
		}

		if !eligible {
			res, delErr := tx.ExecContext(ctx, `DELETE FROM artist_image_auto_queue WHERE artist_id=? AND status='failed'`, artistID)
			if delErr != nil {
				return delErr
			}
			n, affErr := res.RowsAffected()
			if affErr != nil {
				return affErr
			}
			if err = tx.Commit(); err != nil {
				return err
			}
			if n > 0 {
				out = ArtistImageAutoQueueRetryTxResult{
					ArtistID:              artistID,
					Matched:               true,
					ClearedNoLongerNeeded: true,
					Status:                "",
				}
			} else {
				out = ArtistImageAutoQueueRetryTxResult{ArtistID: artistID, Matched: false, Status: ""}
			}
			return nil
		}

		res, updErr := tx.ExecContext(ctx, `UPDATE artist_image_auto_queue
			SET trigger_source='manual_retry',
			    status='pending',
			    attempts=0,
			    next_retry_at=NULL,
			    last_error='',
			    updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
			WHERE artist_id=? AND status='failed'`, artistID)
		if updErr != nil {
			return updErr
		}
		n, affErr := res.RowsAffected()
		if affErr != nil {
			return affErr
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		if n > 0 {
			out = ArtistImageAutoQueueRetryTxResult{
				ArtistID: artistID,
				Matched:  true,
				Retried:  true,
				Status:   "pending",
			}
		} else {
			out = ArtistImageAutoQueueRetryTxResult{ArtistID: artistID, Matched: false, Status: curStatus}
		}
		return nil
	})
	return out, err
}

// ListFailedArtistImageAutoQueueItems returns a paginated list of active failed
// image auto-queue rows, lazily pruning stale failed rows first and aggregating
// diagnostic reason counts over all matching failed items.
func (s *Store) ListFailedArtistImageAutoQueueItems(ctx context.Context, limit, offset int) (ArtistImageAutoQueueFailurePage, error) {
	limit, offset = clampDiagnosticPage(limit, offset, 20)
	_, _ = s.PruneStaleFailedArtistImageAutoQueue(ctx)

	errRows, err := s.db.QueryContext(ctx, `SELECT q.last_error
		FROM artist_image_auto_queue q
		JOIN artists a ON a.id=q.artist_id
		WHERE q.status='failed' AND `+artistImageAutoQueueActiveFailedPredicate)
	if err != nil {
		return ArtistImageAutoQueueFailurePage{}, err
	}
	var allErrors []string
	for errRows.Next() {
		var raw string
		if scanErr := errRows.Scan(&raw); scanErr != nil {
			errRows.Close()
			return ArtistImageAutoQueueFailurePage{}, scanErr
		}
		allErrors = append(allErrors, SanitizeAndTruncateError(raw, DefaultDiagnosticErrorMaxRunes))
	}
	if err := errRows.Err(); err != nil {
		errRows.Close()
		return ArtistImageAutoQueueFailurePage{}, err
	}
	errRows.Close()

	page := ArtistImageAutoQueueFailurePage{
		Items:         []ArtistImageAutoQueueFailedItem{},
		Total:         len(allErrors),
		Limit:         limit,
		Offset:        offset,
		ReasonSummary: SummarizeDiagnosticReasons(allErrors),
	}
	if page.Total == 0 || offset >= page.Total {
		return page, nil
	}

	rows, err := s.db.QueryContext(ctx, `SELECT q.artist_id,
			COALESCE(a.user_display_name, a.display_name),
			CASE WHEN `+artistBiographyPerformerPredicate+` THEN 1 ELSE 0 END,
			q.trigger_source,
			q.status,
			q.attempts,
			q.last_error,
			COALESCE(q.next_retry_at, ''),
			q.created_at,
			q.updated_at
		FROM artist_image_auto_queue q
		JOIN artists a ON a.id=q.artist_id
		WHERE q.status='failed' AND `+artistImageAutoQueueActiveFailedPredicate+`
		ORDER BY q.updated_at DESC, q.artist_id DESC
		LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return ArtistImageAutoQueueFailurePage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ArtistImageAutoQueueFailedItem
		var isPerf int
		if scanErr := rows.Scan(
			&item.ArtistID, &item.ArtistName, &isPerf, &item.TriggerSource, &item.Status,
			&item.Attempts, &item.LastError, &item.NextRetryAt, &item.CreatedAt, &item.UpdatedAt,
		); scanErr != nil {
			return ArtistImageAutoQueueFailurePage{}, scanErr
		}
		item.IsPerformer = isPerf != 0
		item.MaxAttempts = ArtistImageAutoQueueMaxAttempts
		item.LastError = SanitizeAndTruncateError(item.LastError, DefaultDiagnosticErrorMaxRunes)
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return ArtistImageAutoQueueFailurePage{}, err
	}
	return page, nil
}

// ArtistImageAutoQueueItemStatus reports the current queue status for artistID.
func (s *Store) ArtistImageAutoQueueItemStatus(ctx context.Context, artistID int64) (status string, exists bool, err error) {
	if artistID <= 0 {
		return "", false, nil
	}
	err = s.db.QueryRowContext(ctx, `SELECT status FROM artist_image_auto_queue WHERE artist_id=?`, artistID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return status, true, nil
}

// ClearFailedArtistImageAutoQueueItem removes a terminal failed queue entry for
// artistID when recovered by another workflow.
func (s *Store) ClearFailedArtistImageAutoQueueItem(ctx context.Context, artistID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM artist_image_auto_queue WHERE artist_id=? AND status='failed'`, artistID)
	return err
}

// DismissFailedArtistImageAutoQueueItem deletes a single failed image
// auto-queue row using a strict status='failed' state guard. If the row is not
// currently failed, it returns Matched=false along with the current row status.
func (s *Store) DismissFailedArtistImageAutoQueueItem(ctx context.Context, artistID int64) (AutoQueueActionResult, error) {
	out := AutoQueueActionResult{ArtistID: artistID}
	if artistID <= 0 {
		return out, nil
	}
	err := withBusyRetry(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		res, err := tx.ExecContext(ctx, `DELETE FROM artist_image_auto_queue WHERE artist_id=? AND status='failed'`, artistID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			if err := tx.Commit(); err != nil {
				return err
			}
			out.Matched = true
			out.Status = ""
			return nil
		}
		var curStatus string
		if scanErr := tx.QueryRowContext(ctx, `SELECT status FROM artist_image_auto_queue WHERE artist_id=?`, artistID).Scan(&curStatus); scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		out.Matched = false
		out.Status = curStatus
		return nil
	})
	return out, err
}

// ClearFailedArtistImageAutoQueueItems deletes the explicitly specified failed
// image auto-queue rows (1..100 deduplicated positive IDs) with an AND
// status='failed' guard so newly arrived or running rows are untouched.
func (s *Store) ClearFailedArtistImageAutoQueueItems(ctx context.Context, artistIDs []int64) (int64, error) {
	ids, err := NormalizeAutoQueueBatchIDs(artistIDs)
	if err != nil {
		return 0, err
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	var affected int64
	err = withBusyRetry(ctx, func() error {
		res, execErr := s.db.ExecContext(ctx, `DELETE FROM artist_image_auto_queue WHERE status='failed' AND artist_id IN (`+sqlPlaceholders(len(ids))+`)`, args...)
		if execErr != nil {
			return execErr
		}
		affected, execErr = res.RowsAffected()
		return execErr
	})
	return affected, err
}
