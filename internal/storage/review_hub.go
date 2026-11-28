package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// CoreReviewCounts holds lightweight counts for all Ring 1 core metadata
// review queues, shared by global navigation badges, home summary, and the
// Review Center hub.
type CoreReviewCounts struct {
	AlbumSubjects     int `json:"albumSubjects"`
	TrackSubjects     int `json:"trackSubjects"`
	WorkMatches       int `json:"workMatches"`
	SeriesSuggestions int `json:"seriesSuggestions"`
	ArtistIdentity    int `json:"artistIdentity"`
	CreditSplits      int `json:"creditSplits"`
	ArtistAvatars     int `json:"artistAvatars"`
	ArtistAliases     int `json:"artistAliases"`
}

func (c CoreReviewCounts) WorkTotal() int {
	return c.AlbumSubjects + c.TrackSubjects + c.WorkMatches + c.SeriesSuggestions
}

func (c CoreReviewCounts) ArtistMatchesTotal() int {
	return c.ArtistIdentity + c.CreditSplits + c.ArtistAvatars
}

func (c CoreReviewCounts) ArtistDomainTotal() int {
	return c.ArtistMatchesTotal() + c.ArtistAliases
}

func (c CoreReviewCounts) Total() int {
	return c.WorkTotal() + c.ArtistMatchesTotal() + c.ArtistAliases
}

// WorkReviewAIBreakdown stores per-tab counts of pending work-review targets
// whose AI decision recommends accept or reject, so hub shortcut links always
// target a tab that actually contains those items.
type WorkReviewAIBreakdown struct {
	AlbumsRec int
	AlbumsRej int
	TracksRec int
	TracksRej int
	WorksRec  int
	WorksRej  int
	SeriesRec int
	SeriesRej int
}

func (w WorkReviewAIBreakdown) TotalRecommended() int {
	return w.AlbumsRec + w.TracksRec + w.WorksRec + w.SeriesRec
}

func (w WorkReviewAIBreakdown) TotalReject() int {
	return w.AlbumsRej + w.TracksRej + w.WorksRej + w.SeriesRej
}

// BestRecommendedTab returns the work-review tab with the highest count of
// AI recommend_accept targets (tie-broken in albums -> tracks -> works -> series order).
func (w WorkReviewAIBreakdown) BestRecommendedTab() (tab string, label string, count int) {
	candidates := []struct {
		tab, label string
		count      int
	}{
		{"albums", "专辑", w.AlbumsRec},
		{"tracks", "曲目", w.TracksRec},
		{"works", "作品对齐", w.WorksRec},
		{"series", "系列", w.SeriesRec},
	}
	for _, c := range candidates {
		if c.count > count {
			tab, label, count = c.tab, c.label, c.count
		}
	}
	return tab, label, count
}

// BestRejectTab returns the work-review tab with the highest count of
// AI recommend_reject targets (tie-broken in albums -> tracks -> works -> series order).
func (w WorkReviewAIBreakdown) BestRejectTab() (tab string, label string, count int) {
	candidates := []struct {
		tab, label string
		count      int
	}{
		{"albums", "专辑", w.AlbumsRej},
		{"tracks", "曲目", w.TracksRej},
		{"works", "作品对齐", w.WorksRej},
		{"series", "系列", w.SeriesRej},
	}
	for _, c := range candidates {
		if c.count > count {
			tab, label, count = c.tab, c.label, c.count
		}
	}
	return tab, label, count
}

// PendingCoreReviewCounts runs lightweight, index-backed counts for all Ring 1
// review queues with exact semantic parity to each dedicated review workbench.
func (s *Store) PendingCoreReviewCounts(ctx context.Context) (CoreReviewCounts, error) {
	var out CoreReviewCounts
	var err error
	out.AlbumSubjects, out.TrackSubjects, out.WorkMatches, out.SeriesSuggestions, err = s.PendingWorkReviewCounts(ctx)
	if err != nil {
		return CoreReviewCounts{}, err
	}
	out.ArtistIdentity, out.CreditSplits, err = s.pendingArtistReviewSplitCounts(ctx)
	if err != nil {
		return CoreReviewCounts{}, err
	}
	if out.ArtistAvatars, err = s.PendingArtistImageCandidateCount(ctx); err != nil {
		return CoreReviewCounts{}, err
	}
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artist_alias_candidates WHERE status='pending'`).Scan(&out.ArtistAliases); err != nil {
		return CoreReviewCounts{}, err
	}
	return out, nil
}

// ReviewHubSummary carries the full three-ring summary snapshot needed to
// render /admin/review without hydrating full item lists for every workbench.
type ReviewHubSummary struct {
	Core CoreReviewCounts

	// Ring 1 breakdowns & quick-win counts
	WorkAI                    WorkReviewAIBreakdown
	WorkAIRecommended         int
	WorkAIReject              int
	IdentityConflictCount     int
	IdentityAIAcceptCount     int
	IdentityAIRejectCount     int
	ConvergeableConflictCount int
	CreditHighConfidenceCount int
	CreditSingleUnitCount     int
	AvatarReplacementCount    int
	AvatarAuditReviewCount    int
	AvatarFailedSearchCount   int
	AvatarPreviewCandidates   []ArtistImageCandidate

	// Ring 2: Discovery & Acquisition (outside core badge)
	DiscoveryRGReady           bool
	DiscoveryMappingCount      int
	DiscoveryPossibleCount     int
	AcquisitionAttentionCount  int
	AcquisitionAttentionSample string

	// Ring 3: Library Hygiene & Operational Warnings (storage portion)
	UnreferencedWorksCount int64
	MissingFilesCount      int64
}

// ReviewHubSummary aggregates all three rings for the unified Review Center page.
func (s *Store) ReviewHubSummary(ctx context.Context) (ReviewHubSummary, error) {
	var out ReviewHubSummary
	var err error

	out.Core.AlbumSubjects, out.Core.TrackSubjects, out.Core.WorkMatches, out.Core.SeriesSuggestions, err = s.PendingWorkReviewCounts(ctx)
	if err != nil {
		return out, err
	}
	identityIDs, creditIDs, err := s.pendingArtistReviewSplitIDs(ctx, "", "", false)
	if err != nil {
		return out, err
	}
	out.Core.ArtistIdentity = len(identityIDs)
	out.Core.CreditSplits = len(creditIDs)

	if err = s.db.QueryRowContext(ctx, `SELECT
		COUNT(*),
		COALESCE(SUM(CASE WHEN c.kind='audit_review' THEN 0 ELSE 1 END), 0),
		COALESCE(SUM(CASE WHEN c.kind='audit_review' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN c.kind='audit_review' AND c.web_search_state='failed' THEN 1 ELSE 0 END), 0)`+
		pendingArtistImageCandidates).Scan(
		&out.Core.ArtistAvatars,
		&out.AvatarReplacementCount,
		&out.AvatarAuditReviewCount,
		&out.AvatarFailedSearchCount,
	); err != nil {
		return out, err
	}
	if out.Core.ArtistAvatars > 0 {
		out.AvatarPreviewCandidates, err = s.pendingAvatarHubPreviews(ctx, 3)
		if err != nil {
			return out, err
		}
	}

	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artist_alias_candidates WHERE status='pending'`).Scan(&out.Core.ArtistAliases); err != nil {
		return out, err
	}

	// Work review AI recommendation breakdown per tab over active pending targets.
	if out.Core.WorkTotal() > 0 {
		out.WorkAI, err = s.pendingWorkReviewAIBreakdown(ctx)
		if err != nil {
			return out, err
		}
		out.WorkAIRecommended = out.WorkAI.TotalRecommended()
		out.WorkAIReject = out.WorkAI.TotalReject()
	}

	// Artist identity conflict & AI recommendation breakdown (reusing filterIdentityReviewIDs).
	if len(identityIDs) > 0 {
		_, buckets, bErr := s.filterIdentityReviewIDs(ctx, identityIDs, "", "all")
		if bErr != nil {
			return out, bErr
		}
		out.IdentityConflictCount = buckets.Conflict
		out.IdentityAIAcceptCount = buckets.Accept
		out.IdentityAIRejectCount = buckets.Reject
	}
	if out.ConvergeableConflictCount, err = s.CountConvergeableArtistConflicts(ctx); err != nil {
		return out, err
	}

	// Credit split quick-win & single-unit breakdown.
	if len(creditIDs) > 0 {
		if highCands, hErr := s.HighConfidencePendingCreditSplits(ctx, 92); hErr == nil {
			out.CreditHighConfidenceCount = len(highCands)
		} else {
			return out, hErr
		}
		if out.CreditSingleUnitCount, err = s.pendingCreditSingleUnitCount(ctx, creditIDs); err != nil {
			return out, err
		}
	}

	// Ring 2: Discovery Mapping / Possible (graceful fallback when RG identity is not ready)
	// and Acquisition ATTENTION tasks (always queried independently).
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM acquisition_tasks WHERE state='ATTENTION'`).Scan(&out.AcquisitionAttentionCount); err != nil {
		return out, err
	}
	if out.AcquisitionAttentionCount > 0 {
		var artist, title string
		qErr := s.db.QueryRowContext(ctx, `SELECT artist, title FROM acquisition_tasks WHERE state='ATTENTION' ORDER BY updated_at DESC, id DESC LIMIT 1`).Scan(&artist, &title)
		if qErr == nil {
			parts := []string{}
			if strings.TrimSpace(artist) != "" {
				parts = append(parts, strings.TrimSpace(artist))
			}
			if strings.TrimSpace(title) != "" {
				parts = append(parts, strings.TrimSpace(title))
			}
			out.AcquisitionAttentionSample = strings.Join(parts, " - ")
		} else if !errors.Is(qErr, sql.ErrNoRows) {
			return out, qErr
		}
	}

	if err = s.IdentityReady(ctx); err == nil {
		if _, discCounts, dErr := s.ListDiscovery(ctx, "recommended", "all", 1, 0); dErr == nil {
			out.DiscoveryRGReady = true
			out.DiscoveryMappingCount = discCounts.Mapping
			out.DiscoveryPossibleCount = discCounts.Possible
		} else if !errors.Is(dErr, ErrIdentityNotReady) {
			return out, dErr
		}
	} else if !errors.Is(err, ErrIdentityNotReady) {
		return out, err
	}

	// Ring 3: Unreferenced protected works & missing audio files.
	if out.UnreferencedWorksCount, err = s.UnreferencedProtectedWorksCount(ctx); err != nil {
		return out, err
	}
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audio_files WHERE status='missing'`).Scan(&out.MissingFilesCount); err != nil {
		return out, err
	}

	return out, nil
}

// PendingArtistImageCandidatesFiltered loads up to limit pending artist image
// candidates, optionally narrowing by an initial workbench filter before LIMIT
// so direct links like ?tab=avatars&filter=replacement, failed, or queued never
// drop matching items past the default 30-item cap.
func (s *Store) PendingArtistImageCandidatesFiltered(ctx context.Context, filter string, queuedIDs []int64, limit int) ([]ArtistImageCandidate, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	extraWhere := ""
	args := []any{}
	switch filter {
	case "replacement":
		extraWhere = ` AND (c.kind<>'audit_review' OR c.web_search_state='found')`
	case "failed":
		extraWhere = ` AND c.kind='audit_review' AND c.web_search_state='failed'`
	case "not_found":
		extraWhere = ` AND c.kind='audit_review' AND c.web_search_state IN ('not_found_auto','not_found_manual')`
	case "unsearched":
		extraWhere = ` AND c.kind='audit_review' AND (c.web_search_state='' OR c.web_search_state='idle')`
	case "queued":
		if len(queuedIDs) == 0 {
			return nil, nil
		}
		encoded, err := json.Marshal(queuedIDs)
		if err != nil {
			return nil, err
		}
		extraWhere = ` AND c.kind='audit_review' AND c.id IN (SELECT value FROM json_each(?))`
		args = append(args, string(encoded))
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.artist_id,COALESCE(a.user_display_name,a.display_name),c.source,c.image_url,c.page_url,c.title,c.confidence,c.reason,c.width,c.height,c.status,c.kind,c.issue_type,c.confidence_score,c.web_search_state,c.web_search_note,COALESCE(c.web_searched_at,''),`+artistImageURLSQL("a")+`,c.created_at,COALESCE(c.reviewed_at,'')`+pendingArtistImageCandidates+extraWhere+` ORDER BY c.id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArtistImageCandidate
	for rows.Next() {
		var item ArtistImageCandidate
		if err = rows.Scan(&item.ID, &item.ArtistID, &item.ArtistName, &item.Source, &item.ImageURL, &item.PageURL, &item.Title, &item.Confidence, &item.Reason, &item.Width, &item.Height, &item.Status, &item.Kind, &item.IssueType, &item.ConfidenceScore, &item.WebSearchState, &item.WebSearchNote, &item.WebSearchedAt, &item.CurrentImageURL, &item.CreatedAt, &item.ReviewedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) pendingAvatarHubPreviews(ctx context.Context, limit int) ([]ArtistImageCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.artist_id,COALESCE(a.user_display_name,a.display_name),c.source,c.image_url,c.page_url,c.title,c.confidence,c.reason,c.width,c.height,c.status,c.kind,c.issue_type,c.confidence_score,c.web_search_state,c.web_search_note,COALESCE(c.web_searched_at,''),`+artistImageURLSQL("a")+`,c.created_at,COALESCE(c.reviewed_at,'')`+pendingArtistImageCandidates+` ORDER BY CASE WHEN c.kind='audit_review' THEN 1 ELSE 0 END, c.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArtistImageCandidate
	for rows.Next() {
		var item ArtistImageCandidate
		if err = rows.Scan(&item.ID, &item.ArtistID, &item.ArtistName, &item.Source, &item.ImageURL, &item.PageURL, &item.Title, &item.Confidence, &item.Reason, &item.Width, &item.Height, &item.Status, &item.Kind, &item.IssueType, &item.ConfidenceScore, &item.WebSearchState, &item.WebSearchNote, &item.WebSearchedAt, &item.CurrentImageURL, &item.CreatedAt, &item.ReviewedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) pendingWorkReviewAIBreakdown(ctx context.Context) (WorkReviewAIBreakdown, error) {
	var out WorkReviewAIBreakdown
	// ai_review_decisions enforces UNIQUE(target_kind, target_id), so each
	// active target matches at most one unapplied, non-reverted decision.
	// Active target sets match PendingWorkReviewCounts verbatim.
	err := s.db.QueryRowContext(ctx, `WITH active_targets(target_kind, target_id) AS (
		SELECT 'album_subject', DISTINCT_ID FROM (SELECT DISTINCT album_id AS DISTINCT_ID FROM album_subject_candidates WHERE status='candidate')
		UNION ALL
		SELECT 'track_subject', DISTINCT_ID FROM (SELECT DISTINCT track_id AS DISTINCT_ID FROM track_subject_candidates WHERE status='candidate')
		UNION ALL
		SELECT 'work_match', DISTINCT_ID FROM (SELECT DISTINCT work_id AS DISTINCT_ID FROM work_match_candidates WHERE status='candidate')
		UNION ALL
		SELECT 'series_suggestion', sg.id FROM work_series_suggestions sg WHERE NOT EXISTS(SELECT 1 FROM work_series_locks l WHERE l.work_id=sg.work_a OR l.work_id=sg.work_b)
	)
	SELECT
		COALESCE(SUM(CASE WHEN t.target_kind='album_subject' AND d.action='recommend_accept' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN t.target_kind='album_subject' AND d.action='recommend_reject' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN t.target_kind='track_subject' AND d.action='recommend_accept' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN t.target_kind='track_subject' AND d.action='recommend_reject' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN t.target_kind='work_match' AND d.action='recommend_accept' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN t.target_kind='work_match' AND d.action='recommend_reject' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN t.target_kind='series_suggestion' AND d.action='recommend_accept' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN t.target_kind='series_suggestion' AND d.action='recommend_reject' THEN 1 ELSE 0 END), 0)
	FROM active_targets t
	JOIN ai_review_decisions d ON d.target_kind=t.target_kind AND d.target_id=t.target_id AND d.applied=0 AND d.reverted=0`).Scan(
		&out.AlbumsRec, &out.AlbumsRej,
		&out.TracksRec, &out.TracksRej,
		&out.WorksRec, &out.WorksRej,
		&out.SeriesRec, &out.SeriesRej,
	)
	return out, err
}

func (s *Store) pendingCreditSingleUnitCount(ctx context.Context, creditIDs []int64) (int, error) {
	encoded, err := json.Marshal(creditIDs)
	if err != nil {
		return 0, err
	}
	var n int
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*)
		FROM ai_review_decisions d
		WHERE d.target_kind='credit_split'
		  AND d.applied=0 AND d.reverted=0
		  AND d.action='recommend_reject'
		  AND d.target_id IN (SELECT value FROM json_each(?))`, string(encoded)).Scan(&n)
	return n, err
}
