package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ArtistBiographyAutoQueueMaxAttempts is the maximum retry attempts before a
// biography auto-queue row enters terminal status='failed'.
const ArtistBiographyAutoQueueMaxAttempts = 3

// ErrAutoQueueInvalidBatch indicates an invalid explicit artistIDs batch for
// auto-queue bulk retry/clear operations (must contain 1..100 positive IDs).
var ErrAutoQueueInvalidBatch = errors.New("auto queue batch requires 1 to 100 positive artist IDs")

// AutoQueueActionResult reports the state-guarded outcome of a single-item
// auto-queue retry or dismiss write so HTTP handlers can respond idempotently
// without clobbering running/pending rows.
type AutoQueueActionResult struct {
	ArtistID int64  `json:"artistId"`
	Matched  bool   `json:"matched"`
	Status   string `json:"status"`
}

// ArtistBiographyAutoQueueFailedItem is one active (non-stale) failed entry in
// artist_biography_auto_queue enriched with performer classification and
// double-boundary sanitized error text.
type ArtistBiographyAutoQueueFailedItem struct {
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

// ArtistBiographyAutoQueueFailurePage is a paginated snapshot of active failed
// biography auto-queue rows plus a reason summary aggregated across all
// matching failed items.
type ArtistBiographyAutoQueueFailurePage struct {
	Items         []ArtistBiographyAutoQueueFailedItem `json:"items"`
	Total         int                                  `json:"total"`
	Limit         int                                  `json:"limit"`
	Offset        int                                  `json:"offset"`
	ReasonSummary []DiagnosticReasonCount              `json:"reasonSummary"`
}

// ArtistBiographyAutoQueueItem represents a newly confirmed-identity artist
// (performer or backstage credit) queued for background biography enrichment
// with persistent exponential-backoff retries.
type ArtistBiographyAutoQueueItem struct {
	ArtistID      int64  `json:"artistId"`
	ArtistName    string `json:"artistName"`
	TriggerSource string `json:"triggerSource"`
	ForceRefresh  bool   `json:"forceRefresh"`
	Revision      int64  `json:"revision"`
	Status        string `json:"status"`
	Attempts      int    `json:"attempts"`
	NextRetryAt   string `json:"nextRetryAt,omitempty"`
	LastError     string `json:"lastError,omitempty"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`
}

// ArtistBiographyAutoQueueStats summarizes persistent queue backlog for worker
// wake scheduling and admin status display.
type ArtistBiographyAutoQueueStats struct {
	Pending      int    `json:"pending"`
	ReadyPending int    `json:"readyPending"`
	Running      int    `json:"running"`
	Failed       int    `json:"failed"`
	NextRetryAt  string `json:"nextRetryAt,omitempty"`
}

// ArtistBiographyAutoQueueSubject checks whether artistID is still a canonical
// unmerged artist without a manually authored user_biography (all roles allowed).
// Returns sql.ErrNoRows if ineligible.
func (s *Store) ArtistBiographyAutoQueueSubject(ctx context.Context, artistID int64) (ArtistBiographyBackfillCandidate, error) {
	var v ArtistBiographyBackfillCandidate
	err := s.db.QueryRowContext(ctx, `SELECT a.id,COALESCE(a.user_display_name,a.display_name) FROM artists a WHERE a.id=? AND a.merged_into_artist_id IS NULL AND COALESCE(a.user_biography,'')=''`, artistID).Scan(&v.ID, &v.Name)
	return v, err
}

func canonicalArtistIDTx(ctx context.Context, tx *sql.Tx, artistID int64) (int64, error) {
	current := artistID
	for hops := 0; hops < 32; hops++ {
		var merged sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT merged_into_artist_id FROM artists WHERE id=?`, current).Scan(&merged); err != nil {
			return 0, err
		}
		if !merged.Valid || merged.Int64 == current {
			return current, nil
		}
		current = merged.Int64
	}
	return current, nil
}

func enqueueArtistBiographyAutoQueueTx(ctx context.Context, tx *sql.Tx, artistID int64, triggerSource string, forceRefresh bool) (bool, error) {
	if artistID <= 0 {
		return false, nil
	}
	triggerSource = strings.TrimSpace(triggerSource)
	if triggerSource == "" {
		triggerSource = "auto_match"
	}
	canonicalID, err := canonicalArtistIDTx(ctx, tx, artistID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET artist_id=artist_id WHERE 0`); err != nil {
		return false, err
	}
	var eligible bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM artists a
		WHERE a.id=? AND a.merged_into_artist_id IS NULL AND COALESCE(a.user_biography,'')=''
	)`, canonicalID).Scan(&eligible); err != nil {
		return false, err
	}
	if !eligible {
		return false, nil
	}
	if _, idErr := resolveArtistBiographySource(ctx, tx, canonicalID); errors.Is(idErr, sql.ErrNoRows) {
		return false, nil
	} else if idErr != nil {
		return false, idErr
	}

	// If an enqueue arrives while the row is running (a newer identity update),
	// set force_refresh=1 and bump revision so the requeued pass bypasses any
	// stale/missing caches written by the older in-flight identity snapshot.
	res, err := tx.ExecContext(ctx, `INSERT INTO artist_biography_auto_queue(artist_id,trigger_source,force_refresh,revision,status,attempts,next_retry_at,last_error)
		VALUES(?,?,?,1,'pending',0,strftime('%Y-%m-%dT%H:%M:%fZ','now'),'')
		ON CONFLICT(artist_id) DO UPDATE SET
			trigger_source=excluded.trigger_source,
			force_refresh=CASE WHEN excluded.force_refresh=1 OR artist_biography_auto_queue.force_refresh=1 OR artist_biography_auto_queue.status='running' THEN 1 ELSE 0 END,
			revision=artist_biography_auto_queue.revision+1,
			status=CASE WHEN artist_biography_auto_queue.status='running' THEN 'running' ELSE 'pending' END,
			attempts=CASE WHEN artist_biography_auto_queue.status='running' THEN artist_biography_auto_queue.attempts ELSE 0 END,
			next_retry_at=CASE WHEN artist_biography_auto_queue.status='running' THEN artist_biography_auto_queue.next_retry_at ELSE strftime('%Y-%m-%dT%H:%M:%fZ','now') END,
			last_error=CASE WHEN artist_biography_auto_queue.status='running' THEN artist_biography_auto_queue.last_error ELSE '' END,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`, canonicalID, triggerSource, boolInt(forceRefresh))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// EnqueueArtistBiographyAutoQueue idempotently inserts or re-arms a canonical
// unmerged artist (any role: performer or pure backstage credit) in
// artist_biography_auto_queue when the artist has no user_biography and holds
// a confirmed MusicBrainz or Last.fm identity along its merge chain.
// Manual confirmations automatically set force_refresh=1 so pre-confirmation
// stale/missing biography caches do not suppress a lookup for the new identity.
func (s *Store) EnqueueArtistBiographyAutoQueue(ctx context.Context, artistID int64, triggerSource string) (bool, error) {
	return s.EnqueueArtistBiographyAutoQueueWithOptions(ctx, artistID, triggerSource, strings.TrimSpace(triggerSource) == "manual_confirm")
}

// EnqueueArtistBiographyAutoQueueWithOptions inserts or updates a queue entry
// with explicit forceRefresh control, bumping revision so in-flight workers
// re-run whenever an identity changes mid-flight.
func (s *Store) EnqueueArtistBiographyAutoQueueWithOptions(ctx context.Context, artistID int64, triggerSource string, forceRefresh bool) (bool, error) {
	if artistID <= 0 {
		return false, nil
	}
	var queued bool
	err := withBusyRetry(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		ok, err := enqueueArtistBiographyAutoQueueTx(ctx, tx, artistID, triggerSource, forceRefresh)
		if err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		queued = ok
		return nil
	})
	return queued, err
}

// Both first attempts and retries carry a non-null next_retry_at eligibility
// timestamp so idx_artist_biography_auto_queue_claim(status, next_retry_at,
// created_at) satisfies both the range check and exact FIFO ordering in O(1),
// and overdue retries strictly outrank newly arrived items.
const artistBiographyAutoQueueClaimSQL = `SELECT q.artist_id,COALESCE(a.user_display_name,a.display_name),q.trigger_source,q.force_refresh,q.revision,q.status,q.attempts,q.next_retry_at,q.last_error,q.created_at,q.updated_at
	FROM artist_biography_auto_queue q
	JOIN artists a ON a.id=q.artist_id
	WHERE q.status='pending'
	  AND q.next_retry_at<=strftime('%Y-%m-%dT%H:%M:%fZ','now')
	ORDER BY q.next_retry_at ASC, q.created_at ASC
	LIMIT 1`

// ClaimNextArtistBiographyAutoQueueItem claims the oldest ready pending item in
// artist_biography_auto_queue and marks it running. Returns sql.ErrNoRows when
// no ready item is currently due.
func (s *Store) ClaimNextArtistBiographyAutoQueueItem(ctx context.Context) (ArtistBiographyAutoQueueItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ArtistBiographyAutoQueueItem{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET artist_id=artist_id WHERE 0`); err != nil {
		return ArtistBiographyAutoQueueItem{}, err
	}
	var item ArtistBiographyAutoQueueItem
	var forceInt int
	err = tx.QueryRowContext(ctx, artistBiographyAutoQueueClaimSQL).Scan(
		&item.ArtistID, &item.ArtistName, &item.TriggerSource, &forceInt, &item.Revision, &item.Status,
		&item.Attempts, &item.NextRetryAt, &item.LastError, &item.CreatedAt, &item.UpdatedAt,
	)
	if err != nil {
		return ArtistBiographyAutoQueueItem{}, err
	}
	item.ForceRefresh = forceInt != 0
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='running',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`, item.ArtistID); err != nil {
		return ArtistBiographyAutoQueueItem{}, err
	}
	if err = tx.Commit(); err != nil {
		return ArtistBiographyAutoQueueItem{}, err
	}
	item.Status = "running"
	return item, nil
}

// CompleteArtistBiographyAutoQueueItem deletes a finished item when its
// revision still matches expectedRevision. If a newer identity confirmation
// bumped revision while the item was running, the row is instead reset to
// immediate pending so the worker runs another pass and returns requeued=true.
func (s *Store) CompleteArtistBiographyAutoQueueItem(ctx context.Context, artistID, expectedRevision int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET artist_id=artist_id WHERE 0`); err != nil {
		return false, err
	}
	var currentRev int64
	if err = tx.QueryRowContext(ctx, `SELECT revision FROM artist_biography_auto_queue WHERE artist_id=?`, artistID).Scan(&currentRev); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if expectedRevision > 0 && currentRev != expectedRevision {
		if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='pending',attempts=0,next_retry_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),last_error='',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`, artistID); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM artist_biography_auto_queue WHERE artist_id=?`, artistID); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// DeferArtistBiographyAutoQueueItem reschedules an item deferred solely by an
// existing shared source cooldown WITHOUT incrementing attempts. If a newer
// revision arrived while running, it resets immediately to ready pending.
func (s *Store) DeferArtistBiographyAutoQueueItem(ctx context.Context, artistID, expectedRevision int64, backoff time.Duration, errText string) (bool, error) {
	errText = trimAutoQueueErr(errText)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET artist_id=artist_id WHERE 0`); err != nil {
		return false, err
	}
	var currentRev int64
	if err = tx.QueryRowContext(ctx, `SELECT revision FROM artist_biography_auto_queue WHERE artist_id=?`, artistID).Scan(&currentRev); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if expectedRevision > 0 && currentRev != expectedRevision {
		if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='pending',attempts=0,next_retry_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),last_error='',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`, artistID); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	secs := backoffSecondsCeil(backoff)
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='pending',next_retry_at=strftime('%Y-%m-%dT%H:%M:%fZ','now',?),last_error=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`,
		fmt.Sprintf("+%d seconds", secs), errText, artistID); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// RetryArtistBiographyAutoQueueItem increments attempts for a transiently
// failed or rate-limited item and schedules a future retry until maxAttempts is
// reached, after which the row transitions to failed. If a newer identity
// confirmation bumped revision mid-flight, the row resets to ready pending
// immediately without consuming attempts or failing.
func (s *Store) RetryArtistBiographyAutoQueueItem(ctx context.Context, artistID, expectedRevision int64, backoff time.Duration, maxAttempts int, errText string) (bool, error) {
	if maxAttempts < 1 {
		maxAttempts = 3
	}
	errText = trimAutoQueueErr(errText)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET artist_id=artist_id WHERE 0`); err != nil {
		return false, err
	}
	var attempts int
	var currentRev int64
	if err = tx.QueryRowContext(ctx, `SELECT attempts,revision FROM artist_biography_auto_queue WHERE artist_id=?`, artistID).Scan(&attempts, &currentRev); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if expectedRevision > 0 && currentRev != expectedRevision {
		if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='pending',attempts=0,next_retry_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),last_error='',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`, artistID); err != nil {
			return false, err
		}
		return false, tx.Commit()
	}
	attempts++
	if attempts >= maxAttempts {
		if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='failed',attempts=?,next_retry_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),last_error=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`, attempts, errText, artistID); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	secs := backoffSecondsCeil(backoff)
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='pending',attempts=?,next_retry_at=strftime('%Y-%m-%dT%H:%M:%fZ','now',?),last_error=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=?`,
		attempts, fmt.Sprintf("+%d seconds", secs), errText, artistID); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// ReleaseArtistBiographyAutoQueueItem safely returns a claimed running row back
// to pending if a completion or retry transition fails unexpectedly, preventing
// the row from stranding in running state until server restart.
func (s *Store) ReleaseArtistBiographyAutoQueueItem(ctx context.Context, artistID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='pending',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE artist_id=? AND status='running'`, artistID)
	return err
}

// ClearFailedArtistBiographyAutoQueueItem removes a terminal failed queue entry
// after a subsequent manual refresh or batch backfill succeeds for artistID so
// the admin banner no longer asks to retry recovered artists.
func (s *Store) ClearFailedArtistBiographyAutoQueueItem(ctx context.Context, artistID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM artist_biography_auto_queue WHERE artist_id=? AND status='failed'`, artistID)
	return err
}

// RecoverArtistBiographyAutoQueue resets any rows left in running state by a
// prior server restart back to pending so the worker resumes cleanly.
func (s *Store) RecoverArtistBiographyAutoQueue(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='pending',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE status='running'`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ArtistBiographyAutoQueueStats reports current pending, immediately-ready
// pending, running, and non-stale failed counts plus the earliest future retry
// timestamp. Stale failed entries (merged/deleted artists or artists that
// already have a biography) are excluded and lazily removed.
func (s *Store) ArtistBiographyAutoQueueStats(ctx context.Context) (ArtistBiographyAutoQueueStats, error) {
	var stats ArtistBiographyAutoQueueStats
	var staleFailed int
	activePred, activeArgs := s.artistBiographyAutoQueueActiveFailedSQL(ctx, "a")
	args := make([]any, 0, len(activeArgs)*2)
	args = append(args, activeArgs...)
	args = append(args, activeArgs...)
	err := s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN q.status='pending' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN q.status='pending' AND q.next_retry_at<=strftime('%Y-%m-%dT%H:%M:%fZ','now') THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN q.status='running' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN q.status='failed' AND `+activePred+` THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN q.status='failed' AND NOT `+activePred+` THEN 1 ELSE 0 END), 0),
		COALESCE(MIN(CASE WHEN q.status='pending' AND q.next_retry_at>strftime('%Y-%m-%dT%H:%M:%fZ','now') THEN q.next_retry_at END), '')
	FROM artist_biography_auto_queue q
	LEFT JOIN artists a ON a.id=q.artist_id`, args...).Scan(&stats.Pending, &stats.ReadyPending, &stats.Running, &stats.Failed, &staleFailed, &stats.NextRetryAt)
	if err != nil {
		return stats, err
	}
	if staleFailed > 0 {
		_, _ = s.PruneStaleFailedArtistBiographyAutoQueue(ctx)
	}
	return stats, nil
}

func (s *Store) artistBiographyAutoQueueActiveFailedSQL(ctx context.Context, alias string) (string, []any) {
	dispSQL, dispArgs := artistBiographyDisplayableSQL(alias, s.biographySettingsOrDefault(ctx))
	pred := `(` + alias + `.id IS NOT NULL AND ` + alias + `.merged_into_artist_id IS NULL AND COALESCE(` + alias + `.user_biography,'')='' AND NOT ` + dispSQL + `)`
	return pred, dispArgs
}

// PruneStaleFailedArtistBiographyAutoQueue atomically deletes status='failed'
// rows whose artist is missing, merged, or already has a manual/displayable
// biography inside a single guarded DELETE statement (eliminating TOCTOU).
func (s *Store) PruneStaleFailedArtistBiographyAutoQueue(ctx context.Context) (int64, error) {
	dispSQL, dispArgs := artistBiographyDisplayableSQL("a", s.biographySettingsOrDefault(ctx))
	query := `DELETE FROM artist_biography_auto_queue
		WHERE status='failed'
		  AND NOT EXISTS(
			SELECT 1 FROM artists a
			WHERE a.id=artist_biography_auto_queue.artist_id
			  AND a.merged_into_artist_id IS NULL
			  AND COALESCE(a.user_biography,'')=''
			  AND NOT ` + dispSQL + `
		  )`
	var deleted int64
	err := withBusyRetry(ctx, func() error {
		res, execErr := s.db.ExecContext(ctx, query, dispArgs...)
		if execErr != nil {
			return execErr
		}
		deleted, execErr = res.RowsAffected()
		return execErr
	})
	return deleted, err
}

// ListFailedArtistBiographyAutoQueueItems returns a paginated list of active
// failed biography auto-queue rows, lazily pruning stale failed rows first and
// aggregating diagnostic reason counts over all matching failed items.
func (s *Store) ListFailedArtistBiographyAutoQueueItems(ctx context.Context, limit, offset int) (ArtistBiographyAutoQueueFailurePage, error) {
	limit, offset = clampDiagnosticPage(limit, offset, 20)
	_, _ = s.PruneStaleFailedArtistBiographyAutoQueue(ctx)

	activePred, activeArgs := s.artistBiographyAutoQueueActiveFailedSQL(ctx, "a")
	errRows, err := s.db.QueryContext(ctx, `SELECT q.last_error
		FROM artist_biography_auto_queue q
		JOIN artists a ON a.id=q.artist_id
		WHERE q.status='failed' AND `+activePred, activeArgs...)
	if err != nil {
		return ArtistBiographyAutoQueueFailurePage{}, err
	}
	var allErrors []string
	for errRows.Next() {
		var raw string
		if scanErr := errRows.Scan(&raw); scanErr != nil {
			errRows.Close()
			return ArtistBiographyAutoQueueFailurePage{}, scanErr
		}
		allErrors = append(allErrors, SanitizeAndTruncateError(raw, DefaultDiagnosticErrorMaxRunes))
	}
	if err := errRows.Err(); err != nil {
		errRows.Close()
		return ArtistBiographyAutoQueueFailurePage{}, err
	}
	errRows.Close()

	page := ArtistBiographyAutoQueueFailurePage{
		Items:         []ArtistBiographyAutoQueueFailedItem{},
		Total:         len(allErrors),
		Limit:         limit,
		Offset:        offset,
		ReasonSummary: SummarizeDiagnosticReasons(allErrors),
	}
	if page.Total == 0 || offset >= page.Total {
		return page, nil
	}

	queryArgs := make([]any, 0, len(activeArgs)+2)
	queryArgs = append(queryArgs, activeArgs...)
	queryArgs = append(queryArgs, limit, offset)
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
		FROM artist_biography_auto_queue q
		JOIN artists a ON a.id=q.artist_id
		WHERE q.status='failed' AND `+activePred+`
		ORDER BY q.updated_at DESC, q.artist_id DESC
		LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return ArtistBiographyAutoQueueFailurePage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ArtistBiographyAutoQueueFailedItem
		var isPerf int
		if scanErr := rows.Scan(
			&item.ArtistID, &item.ArtistName, &isPerf, &item.TriggerSource, &item.Status,
			&item.Attempts, &item.LastError, &item.NextRetryAt, &item.CreatedAt, &item.UpdatedAt,
		); scanErr != nil {
			return ArtistBiographyAutoQueueFailurePage{}, scanErr
		}
		item.IsPerformer = isPerf != 0
		item.MaxAttempts = ArtistBiographyAutoQueueMaxAttempts
		item.LastError = SanitizeAndTruncateError(item.LastError, DefaultDiagnosticErrorMaxRunes)
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return ArtistBiographyAutoQueueFailurePage{}, err
	}
	return page, nil
}

// RetryFailedArtistBiographyAutoQueueItem resets a single failed biography
// auto-queue row back to immediately-ready pending using a strict status='failed'
// state guard. If the row is no longer failed (e.g. running, pending, or absent),
// it returns Matched=false along with the current row status without modifying it.
func (s *Store) RetryFailedArtistBiographyAutoQueueItem(ctx context.Context, artistID int64) (AutoQueueActionResult, error) {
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
		res, err := tx.ExecContext(ctx, `UPDATE artist_biography_auto_queue
			SET status='pending',
			    attempts=0,
			    next_retry_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),
			    last_error='',
			    revision=revision+1,
			    updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
			WHERE artist_id=? AND status='failed'`, artistID)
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
			out.Status = "pending"
			return nil
		}
		var curStatus string
		if scanErr := tx.QueryRowContext(ctx, `SELECT status FROM artist_biography_auto_queue WHERE artist_id=?`, artistID).Scan(&curStatus); scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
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

// DismissFailedArtistBiographyAutoQueueItem deletes a single failed biography
// auto-queue row using a strict status='failed' state guard. If the row is not
// currently failed, it returns Matched=false and the current row status.
func (s *Store) DismissFailedArtistBiographyAutoQueueItem(ctx context.Context, artistID int64) (AutoQueueActionResult, error) {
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
		res, err := tx.ExecContext(ctx, `DELETE FROM artist_biography_auto_queue WHERE artist_id=? AND status='failed'`, artistID)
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
		if scanErr := tx.QueryRowContext(ctx, `SELECT status FROM artist_biography_auto_queue WHERE artist_id=?`, artistID).Scan(&curStatus); scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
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

// RetryFailedArtistBiographyAutoQueueItems resets the explicitly specified
// failed biography auto-queue rows (1..100 deduplicated positive IDs) back to
// ready pending with an AND status='failed' guard.
func (s *Store) RetryFailedArtistBiographyAutoQueueItems(ctx context.Context, artistIDs []int64) (int64, error) {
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
		res, execErr := s.db.ExecContext(ctx, `UPDATE artist_biography_auto_queue
			SET status='pending',
			    attempts=0,
			    next_retry_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),
			    last_error='',
			    revision=revision+1,
			    updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
			WHERE status='failed' AND artist_id IN (`+sqlPlaceholders(len(ids))+`)`, args...)
		if execErr != nil {
			return execErr
		}
		affected, execErr = res.RowsAffected()
		return execErr
	})
	return affected, err
}

// ClearFailedArtistBiographyAutoQueueItems deletes the explicitly specified
// failed biography auto-queue rows (1..100 deduplicated positive IDs) with an
// AND status='failed' guard so newly arrived or running rows are untouched.
func (s *Store) ClearFailedArtistBiographyAutoQueueItems(ctx context.Context, artistIDs []int64) (int64, error) {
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
		res, execErr := s.db.ExecContext(ctx, `DELETE FROM artist_biography_auto_queue WHERE status='failed' AND artist_id IN (`+sqlPlaceholders(len(ids))+`)`, args...)
		if execErr != nil {
			return execErr
		}
		affected, execErr = res.RowsAffected()
		return execErr
	})
	return affected, err
}

// NormalizeAutoQueueBatchIDs validates that an explicit bulk batch contains
// between 1 and 100 positive artist IDs and returns a deduplicated slice
// preserving input order.
func NormalizeAutoQueueBatchIDs(raw []int64) ([]int64, error) {
	if len(raw) == 0 || len(raw) > 100 {
		return nil, ErrAutoQueueInvalidBatch
	}
	seen := make(map[int64]struct{}, len(raw))
	out := make([]int64, 0, len(raw))
	for _, id := range raw {
		if id <= 0 {
			return nil, ErrAutoQueueInvalidBatch
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, ErrAutoQueueInvalidBatch
	}
	return out, nil
}

func clampDiagnosticPage(limit, offset, defaultLimit int) (int, int) {
	if defaultLimit <= 0 {
		defaultLimit = 20
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func trimAutoQueueErr(errText string) string {
	return SanitizeAndTruncateError(errText, DefaultDiagnosticErrorMaxRunes)
}

func backoffSecondsCeil(backoff time.Duration) int {
	secs := int((backoff + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	return secs
}
