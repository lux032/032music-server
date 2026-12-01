package storage

import (
	"context"
	"strings"
)

// WorkPosterFailure represents a single current-state failure entry in
// work_poster_failures. By design poster_url is never stored or serialized.
type WorkPosterFailure struct {
	WorkID    int64  `json:"workId"`
	WorkTitle string `json:"workTitle"`
	Error     string `json:"error"`
	FailedAt  string `json:"failedAt"`
}

// WorkPosterFailurePage holds a paginated slice of current work poster
// failures together with total count and full-table diagnostic reason summary.
type WorkPosterFailurePage struct {
	Items         []WorkPosterFailure     `json:"items"`
	Total         int                     `json:"total"`
	Limit         int                     `json:"limit"`
	Offset        int                     `json:"offset"`
	ReasonSummary []DiagnosticReasonCount `json:"reasonSummary"`
}

// UpsertWorkPosterFailure records or updates the current-state failure entry
// for workID with sanitized, rune-safely truncated diagnostic error text.
func (s *Store) UpsertWorkPosterFailure(ctx context.Context, workID int64, workTitle, errText string) error {
	if workID <= 0 {
		return nil
	}
	workTitle = strings.TrimSpace(workTitle)
	errText = SanitizeAndTruncateError(errText, DefaultDiagnosticErrorMaxRunes)
	return withBusyRetry(ctx, func() error {
		_, err := s.db.ExecContext(ctx, `INSERT INTO work_poster_failures(work_id, work_title, error, failed_at)
			VALUES(?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
			ON CONFLICT(work_id) DO UPDATE SET
				work_title=excluded.work_title,
				error=excluded.error,
				failed_at=excluded.failed_at`, workID, workTitle, errText)
		return err
	})
}

// UpsertWorkPosterFailureGuarded records or updates work_poster_failures ONLY
// when works.id=workID still exists and TRIM(COALESCE(works.poster_url,''))
// matches expectedPosterURL. poster_url is never stored in work_poster_failures.
func (s *Store) UpsertWorkPosterFailureGuarded(ctx context.Context, workID int64, workTitle, expectedPosterURL, errText string) (bool, error) {
	expectedPosterURL = strings.TrimSpace(expectedPosterURL)
	if workID <= 0 || expectedPosterURL == "" {
		return false, nil
	}
	workTitle = strings.TrimSpace(workTitle)
	errText = SanitizeAndTruncateError(errText, DefaultDiagnosticErrorMaxRunes)
	var affected int64
	err := withBusyRetry(ctx, func() error {
		res, execErr := s.db.ExecContext(ctx, `INSERT INTO work_poster_failures(work_id, work_title, error, failed_at)
			SELECT w.id, COALESCE(NULLIF(?, ''), w.title), ?, strftime('%Y-%m-%dT%H:%M:%fZ','now')
			FROM works w
			WHERE w.id=? AND TRIM(COALESCE(w.poster_url,''))=?
			ON CONFLICT(work_id) DO UPDATE SET
				work_title=excluded.work_title,
				error=excluded.error,
				failed_at=excluded.failed_at`, workTitle, errText, workID, expectedPosterURL)
		if execErr != nil {
			return execErr
		}
		affected, execErr = res.RowsAffected()
		return execErr
	})
	return affected > 0, err
}

// DeleteWorkPosterFailure removes the current-state failure row for workID
// (e.g. after poster caching succeeds or the work no longer has a poster URL).
func (s *Store) DeleteWorkPosterFailure(ctx context.Context, workID int64) error {
	if workID <= 0 {
		return nil
	}
	return withBusyRetry(ctx, func() error {
		_, err := s.db.ExecContext(ctx, `DELETE FROM work_poster_failures WHERE work_id=?`, workID)
		return err
	})
}

// DeleteWorkPosterFailureGuarded deletes the work_poster_failures row for
// workID ONLY when works.poster_url still matches expectedPosterURL (or when
// expectedPosterURL=="" and the work is deleted or still has an empty
// poster_url). This prevents a stale download/prune from clearing diagnostics
// after a work's poster_url has been concurrently updated.
func (s *Store) DeleteWorkPosterFailureGuarded(ctx context.Context, workID int64, expectedPosterURL string) (bool, error) {
	if workID <= 0 {
		return false, nil
	}
	expectedPosterURL = strings.TrimSpace(expectedPosterURL)
	var affected int64
	err := withBusyRetry(ctx, func() error {
		var (
			res interface{ RowsAffected() (int64, error) }
			e   error
		)
		if expectedPosterURL == "" {
			res, e = s.db.ExecContext(ctx, `DELETE FROM work_poster_failures
				WHERE work_id=?
				  AND NOT EXISTS(SELECT 1 FROM works w WHERE w.id=? AND TRIM(COALESCE(w.poster_url,''))<>'')`, workID, workID)
		} else {
			res, e = s.db.ExecContext(ctx, `DELETE FROM work_poster_failures
				WHERE work_id=?
				  AND EXISTS(SELECT 1 FROM works w WHERE w.id=? AND TRIM(COALESCE(w.poster_url,''))=?)`, workID, workID, expectedPosterURL)
		}
		if e != nil {
			return e
		}
		affected, e = res.RowsAffected()
		return e
	})
	return affected > 0, err
}

// PruneStaleWorkPosterFailures atomically deletes work_poster_failures rows
// whose work has been deleted or no longer has a non-empty poster_url.
func (s *Store) PruneStaleWorkPosterFailures(ctx context.Context) (int64, error) {
	var deleted int64
	err := withBusyRetry(ctx, func() error {
		res, execErr := s.db.ExecContext(ctx, `DELETE FROM work_poster_failures
			WHERE NOT EXISTS(
				SELECT 1 FROM works w
				WHERE w.id=work_poster_failures.work_id AND TRIM(COALESCE(w.poster_url,''))<>''
			)`)
		if execErr != nil {
			return execErr
		}
		deleted, execErr = res.RowsAffected()
		return execErr
	})
	return deleted, err
}

// CountWorkPosterFailures returns the current number of active work poster
// failures, lazily cleaning rows whose work no longer has a poster_url.
func (s *Store) CountWorkPosterFailures(ctx context.Context) (int, error) {
	var active, stale int
	err := s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN w.id IS NOT NULL AND TRIM(COALESCE(w.poster_url,''))<>'' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN w.id IS NULL OR TRIM(COALESCE(w.poster_url,''))='' THEN 1 ELSE 0 END), 0)
		FROM work_poster_failures f
		LEFT JOIN works w ON w.id=f.work_id`).Scan(&active, &stale)
	if err != nil {
		return 0, err
	}
	if stale > 0 {
		_, _ = s.PruneStaleWorkPosterFailures(ctx)
	}
	return active, nil
}

// ListWorkPosterFailures returns a paginated list of active current-state work
// poster failures ordered newest failure first, along with total count and
// full-table diagnostic reason summary.
func (s *Store) ListWorkPosterFailures(ctx context.Context, limit, offset int) (WorkPosterFailurePage, error) {
	limit, offset = clampDiagnosticPage(limit, offset, 20)
	_, _ = s.PruneStaleWorkPosterFailures(ctx)

	errRows, err := s.db.QueryContext(ctx, `SELECT f.error
		FROM work_poster_failures f
		JOIN works w ON w.id=f.work_id
		WHERE TRIM(COALESCE(w.poster_url,''))<>''`)
	if err != nil {
		return WorkPosterFailurePage{}, err
	}
	var allErrors []string
	for errRows.Next() {
		var raw string
		if scanErr := errRows.Scan(&raw); scanErr != nil {
			errRows.Close()
			return WorkPosterFailurePage{}, scanErr
		}
		allErrors = append(allErrors, SanitizeAndTruncateError(raw, DefaultDiagnosticErrorMaxRunes))
	}
	if err := errRows.Err(); err != nil {
		errRows.Close()
		return WorkPosterFailurePage{}, err
	}
	errRows.Close()

	page := WorkPosterFailurePage{
		Items:         []WorkPosterFailure{},
		Total:         len(allErrors),
		Limit:         limit,
		Offset:        offset,
		ReasonSummary: SummarizeDiagnosticReasons(allErrors),
	}
	if page.Total == 0 || offset >= page.Total {
		return page, nil
	}

	rows, err := s.db.QueryContext(ctx, `SELECT
			f.work_id,
			COALESCE(NULLIF(w.title, ''), f.work_title),
			f.error,
			f.failed_at
		FROM work_poster_failures f
		JOIN works w ON w.id=f.work_id
		WHERE TRIM(COALESCE(w.poster_url,''))<>''
		ORDER BY f.failed_at DESC, f.work_id ASC
		LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return WorkPosterFailurePage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var item WorkPosterFailure
		if scanErr := rows.Scan(&item.WorkID, &item.WorkTitle, &item.Error, &item.FailedAt); scanErr != nil {
			return WorkPosterFailurePage{}, scanErr
		}
		item.Error = SanitizeAndTruncateError(item.Error, DefaultDiagnosticErrorMaxRunes)
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return WorkPosterFailurePage{}, err
	}
	return page, nil
}

// WorkPosterFailureURLs returns the current live poster URLs (from works) for
// works present in work_poster_failures so enrichment can lazily reconcile
// posters that are already cached on disk.
func (s *Store) WorkPosterFailureURLs(ctx context.Context) ([]WorkPosterURL, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.work_id, COALESCE(w.poster_url, '')
		FROM work_poster_failures f
		LEFT JOIN works w ON w.id=f.work_id
		ORDER BY f.work_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []WorkPosterURL
	for rows.Next() {
		var item WorkPosterURL
		if scanErr := rows.Scan(&item.WorkID, &item.URL); scanErr != nil {
			return nil, scanErr
		}
		list = append(list, item)
	}
	return list, rows.Err()
}
