package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/enrichment"
	"github.com/lux032/032music-server/internal/storage"
)

const (
	diagDefaultPageLimit     = 20
	diagDefaultScanPageLimit = 50
	diagDefaultJobsLimit     = 15
	diagMaxPageLimit         = 100
)

// diagResponse is the unified failure-diagnostics JSON contract consumed by
// the frontend .diag-rail across auto-queues, batch pipelines, work posters,
// regular library scans, and Release Group rebuilds (design.md Decision 1).
type diagResponse struct {
	Total           int                             `json:"total"`
	RecordedTotal   int                             `json:"recordedTotal"`
	RunFailedCount  int                             `json:"runFailedCount"`
	DetailAvailable bool                            `json:"detailAvailable"`
	ReasonSummary   []storage.DiagnosticReasonCount `json:"reasonSummary"`
	Limit           int                             `json:"limit"`
	Offset          int                             `json:"offset"`
	Items           []diagItem                      `json:"items"`
	RunStatus       string                          `json:"runStatus,omitempty"`
	RunErrorMessage string                          `json:"runErrorMessage,omitempty"`
}

// diagItem is one failure row inside diagResponse.
type diagItem struct {
	ID           int64  `json:"id"`
	EntityKind   string `json:"entityKind"`
	EntityID     int64  `json:"entityId"`
	Title        string `json:"title"`
	Subtitle     string `json:"subtitle"`
	URL          string `json:"url"`
	Status       string `json:"status"`
	Outcome      string `json:"outcome"`
	OutcomeLabel string `json:"outcomeLabel"`
	ReasonKind   string `json:"reasonKind"`
	Error        string `json:"error"`
	RawError     string `json:"rawError"`
	Attempts     int    `json:"attempts"`
	MaxAttempts  int    `json:"maxAttempts"`
	UpdatedAt    string `json:"updatedAt"`
	NextRetryAt  string `json:"nextRetryAt"`
	RetryURL     string `json:"retryUrl"`
	DismissURL   string `json:"dismissUrl"`
	RepairURL    string `json:"repairUrl"`
	RepairLabel  string `json:"repairLabel"`
}

// autoQueueSingleFailure carries the inline preview for the single-failure
// .issue-strip state (when combined bio + image auto-queue failed count == 1).
type autoQueueSingleFailure struct {
	QueueKind   string `json:"queueKind"` // "bio" | "image"
	QueueLabel  string `json:"queueLabel"`
	DiagKey     string `json:"diagKey"` // "auto:bio" | "auto:image"
	ArtistID    int64  `json:"artistId"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	ReasonKind  string `json:"reasonKind"`
	Error       string `json:"error"`
	RawError    string `json:"rawError"`
	Attempts    int    `json:"attempts"`
	MaxAttempts int    `json:"maxAttempts"`
	RetryURL    string `json:"retryUrl"`
	DismissURL  string `json:"dismissUrl"`
	RepairURL   string `json:"repairUrl,omitempty"`
	RepairLabel string `json:"repairLabel,omitempty"`
}

// autoQueueCombinedStatus powers both SSR .issue-strip rendering on /admin/matches
// and lightweight polling via GET /admin/matches/auto-queues/status.json.
type autoQueueCombinedStatus struct {
	Bio           enrichment.ArtistBiographyAutoQueueStatus `json:"bio"`
	Image         enrichment.ArtistImageAutoQueueStatus     `json:"image"`
	TotalActive   int                                       `json:"totalActive"`
	TotalFailed   int                                       `json:"totalFailed"`
	SingleFailure *autoQueueSingleFailure                   `json:"singleFailure,omitempty"`
}

// scanJobHistoryItem is one row in dashboard SSR RecentScanJobs and
// GET /admin/scan/jobs.json.
type scanJobHistoryItem struct {
	ID                    int64  `json:"id"`
	LibraryID             int64  `json:"libraryId"`
	ScanType              string `json:"scanType"`
	ScanTypeLabel         string `json:"scanTypeLabel"`
	IsReleaseGroupRebuild bool   `json:"isReleaseGroupRebuild"`
	Status                string `json:"status"`
	StatusLabel           string `json:"statusLabel"`
	DiscoveredFiles       int64  `json:"discoveredFiles"`
	ProcessedFiles        int64  `json:"processedFiles"`
	SkippedFiles          int64  `json:"skippedFiles"`
	RuleSkippedFiles      int64  `json:"ruleSkippedFiles"`
	FailedFiles           int64  `json:"failedFiles"`
	RecordedErrorCount    int64  `json:"recordedErrorCount"`
	DetailAvailable       bool   `json:"detailAvailable"`
	MissingFiles          int64  `json:"missingFiles"`
	ErrorMessage          string `json:"errorMessage"`
	CreatedAt             string `json:"createdAt"`
	StartedAt             string `json:"startedAt"`
	FinishedAt            string `json:"finishedAt"`
	Duration              string `json:"duration"`
	DiagKey               string `json:"diagKey,omitempty"`
}

// aiReviewRunView wraps storage.AIReviewRun with a precomputed Chinese duration
// string for history lists on /admin/matches and /admin/work-review.
type aiReviewRunView struct {
	storage.AIReviewRun
	Duration string `json:"duration"`
}

func aiReviewRunViewFrom(r storage.AIReviewRun) aiReviewRunView {
	r.ErrorMessage = storage.SanitizeAndTruncateError(r.ErrorMessage, storage.DefaultDiagnosticErrorMaxRunes)
	return aiReviewRunView{
		AIReviewRun: r,
		Duration:    formatRunDuration(r.CreatedAt, r.FinishedAt),
	}
}

func nonNilReasons(in []storage.DiagnosticReasonCount) []storage.DiagnosticReasonCount {
	if len(in) == 0 {
		return []storage.DiagnosticReasonCount{}
	}
	return in
}

func nonNilDiagItems(in []diagItem) []diagItem {
	if len(in) == 0 {
		return []diagItem{}
	}
	return in
}

// parseDiagPagination parses offset pagination parameters for diagnostic read
// endpoints. Non-integer values, limit <= 0, or offset < 0 are rejected with
// an error (HTTP 400); limit > 100 is clamped safely to 100.
func parseDiagPagination(r *http.Request, defaultLimit int) (limit, offset int, err error) {
	if defaultLimit <= 0 || defaultLimit > diagMaxPageLimit {
		defaultLimit = diagDefaultPageLimit
	}
	limit = defaultLimit
	offset = 0
	q := r.URL.Query()
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, parseErr := strconv.Atoi(raw)
		if parseErr != nil || n <= 0 {
			return 0, 0, errors.New("limit must be a positive integer")
		}
		if n > diagMaxPageLimit {
			n = diagMaxPageLimit
		}
		limit = n
	}
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		n, parseErr := strconv.Atoi(raw)
		if parseErr != nil || n < 0 {
			return 0, 0, errors.New("offset must be a non-negative integer")
		}
		offset = n
	}
	return limit, offset, nil
}

func parsePositivePathID(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.PathValue(name))
	if raw == "" {
		return 0, errors.New("missing path id")
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("id must be a positive integer")
	}
	return id, nil
}

// validDiagCSRF validates the session CSRF token from X-CSRF-Token header
// (preferred for JSON/fetch writes) or form fields csrfToken / csrf_token,
// without consuming application/json request bodies.
func (a *App) validDiagCSRF(r *http.Request) bool {
	session, ok := a.sessions.get(r)
	if !ok {
		return false
	}
	if tok := r.Header.Get("X-CSRF-Token"); tok != "" {
		return secureEqual(tok, session.CSRFToken)
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		return false
	}
	if err := r.ParseForm(); err != nil {
		return false
	}
	if tok := r.FormValue("csrfToken"); tok != "" && secureEqual(tok, session.CSRFToken) {
		return true
	}
	if tok := r.FormValue("csrf_token"); tok != "" && secureEqual(tok, session.CSRFToken) {
		return true
	}
	return false
}

// parseAutoQueueBatchIDs parses explicit artistIds from either JSON
// ({"artistIds":[...]}) or form-encoded (artistIds / artistIds[]) bodies and
// enforces storage.NormalizeAutoQueueBatchIDs (1..100 positive IDs).
func parseAutoQueueBatchIDs(w http.ResponseWriter, r *http.Request) ([]int64, error) {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var rawIDs []int64
	if strings.HasPrefix(ct, "application/json") {
		var body struct {
			ArtistIDs []int64 `json:"artistIds"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		if err := dec.Decode(&body); err != nil {
			if errors.Is(err, io.EOF) {
				return nil, storage.ErrAutoQueueInvalidBatch
			}
			return nil, fmt.Errorf("invalid json payload: %w", err)
		}
		rawIDs = body.ArtistIDs
	} else {
		if err := r.ParseForm(); err != nil {
			return nil, fmt.Errorf("invalid form payload: %w", err)
		}
		collect := func(vals []string) error {
			for _, raw := range vals {
				for _, part := range strings.Split(raw, ",") {
					part = strings.TrimSpace(part)
					if part == "" {
						continue
					}
					id, err := strconv.ParseInt(part, 10, 64)
					if err != nil {
						return storage.ErrAutoQueueInvalidBatch
					}
					rawIDs = append(rawIDs, id)
				}
			}
			return nil
		}
		if err := collect(r.Form["artistIds"]); err != nil {
			return nil, err
		}
		if err := collect(r.Form["artistIds[]"]); err != nil {
			return nil, err
		}
	}
	return storage.NormalizeAutoQueueBatchIDs(rawIDs)
}

// diagEntityURL resolves the real admin web URL for a diagnostic entity.
func diagEntityURL(entityKind string, entityID, parentID int64, isPerformer bool) string {
	switch entityKind {
	case "artist":
		if entityID <= 0 {
			return ""
		}
		if isPerformer {
			return artistProfilePath(entityID)
		}
		return "/admin/credits/" + strconv.FormatInt(entityID, 10)
	case "work":
		if entityID <= 0 {
			return ""
		}
		return "/admin/works/" + strconv.FormatInt(entityID, 10)
	case "album":
		if entityID <= 0 {
			return ""
		}
		return "/admin/albums/" + strconv.FormatInt(entityID, 10)
	case "track":
		if parentID > 0 {
			return "/admin/albums/" + strconv.FormatInt(parentID, 10)
		}
		return "/admin/tracks"
	case "series":
		return "/admin/series"
	case "series_suggestion":
		return "/admin/work-review?tab=series"
	default:
		return ""
	}
}

// formatRunDuration returns a concise Chinese elapsed duration string between
// two timestamps (or "" when either timestamp is missing/invalid).
func formatRunDuration(startRaw, endRaw string) string {
	start := parseReviewTimestamp(startRaw)
	end := parseReviewTimestamp(endRaw)
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return ""
	}
	d := end.Sub(start)
	if d < time.Second {
		return "<1秒"
	}
	totalSec := int64(d / time.Second)
	if totalSec < 60 {
		return fmt.Sprintf("%d秒", totalSec)
	}
	if totalSec < 3600 {
		m := totalSec / 60
		s := totalSec % 60
		if s == 0 {
			return fmt.Sprintf("%d分", m)
		}
		return fmt.Sprintf("%d分%d秒", m, s)
	}
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	if m == 0 {
		return fmt.Sprintf("%d小时", h)
	}
	return fmt.Sprintf("%d小时%d分", h, m)
}

func isMountProtectedScanError(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "refusing to mark the library missing") ||
		strings.Contains(lower, "refusing reconciliation") ||
		strings.Contains(lower, "fully mounted?") ||
		strings.Contains(lower, "mounted?") ||
		strings.Contains(msg, "挂载保护") ||
		strings.Contains(msg, "空目录") ||
		strings.Contains(msg, "拒绝标记缺失")
}

func scanJobHistoryItemFrom(j storage.ScanJob) scanJobHistoryItem {
	sanErr := storage.SanitizeAndTruncateError(j.ErrorMessage, storage.DefaultDiagnosticErrorMaxRunes)
	start := j.StartedAt
	if strings.TrimSpace(start) == "" {
		start = j.CreatedAt
	}
	diagKey := ""
	if j.ID > 0 && (j.Status == "failed" || j.FailedFiles > 0 || j.RecordedErrorCount > 0) {
		diagKey = fmt.Sprintf("scan:%d", j.ID)
	}
	typeLabel := j.ScanTypeLabel
	if typeLabel == "" {
		typeLabel = storage.ScanJobTypeLabel(j.ScanType, j.IsReleaseGroupRebuild)
	}
	return scanJobHistoryItem{
		ID:                    j.ID,
		LibraryID:             j.LibraryID,
		ScanType:              j.ScanType,
		ScanTypeLabel:         typeLabel,
		IsReleaseGroupRebuild: j.IsReleaseGroupRebuild,
		Status:                j.Status,
		StatusLabel:           scanStatusLabel(j.Status),
		DiscoveredFiles:       j.DiscoveredFiles,
		ProcessedFiles:        j.ProcessedFiles,
		SkippedFiles:          j.SkippedFiles,
		RuleSkippedFiles:      j.RuleSkippedFiles,
		FailedFiles:           j.FailedFiles,
		RecordedErrorCount:    j.RecordedErrorCount,
		DetailAvailable:       j.DetailAvailable,
		MissingFiles:          j.MissingFiles,
		ErrorMessage:          sanErr,
		CreatedAt:             j.CreatedAt,
		StartedAt:             j.StartedAt,
		FinishedAt:            j.FinishedAt,
		Duration:              formatRunDuration(start, j.FinishedAt),
		DiagKey:               diagKey,
	}
}

func artistRoleLabel(isPerformer bool) string {
	if isPerformer {
		return "歌手"
	}
	return "幕后人员"
}

func diagOutcomeLabel(outcome string) string {
	switch strings.TrimSpace(outcome) {
	case "", "failed":
		return "失败"
	default:
		return outcome
	}
}

func buildRunFailedItemsDiagResponse(page storage.RunFailedItemPage, pipelineLabel string) diagResponse {
	items := make([]diagItem, 0, len(page.Items))
	for _, it := range page.Items {
		rawErr := storage.SanitizeAndTruncateError(it.Error, storage.DefaultDiagnosticErrorMaxRunes)
		reason := storage.ClassifyDiagnosticError(rawErr)
		title := strings.TrimSpace(it.Title)
		if title == "" {
			switch it.EntityKind {
			case "artist":
				title = fmt.Sprintf("艺术家 #%d", it.EntityID)
			case "album":
				title = fmt.Sprintf("专辑 #%d", it.EntityID)
			case "track":
				title = fmt.Sprintf("曲目 #%d", it.EntityID)
			case "work":
				title = fmt.Sprintf("作品 #%d", it.EntityID)
			case "series":
				title = "作品系列归组"
			default:
				title = fmt.Sprintf("#%d", it.EntityID)
			}
		}
		subtitle := strings.TrimSpace(it.Subtitle)
		switch it.EntityKind {
		case "artist":
			if subtitle == "" {
				subtitle = artistRoleLabel(it.IsPerformer) + " · " + pipelineLabel
			}
		case "album":
			if subtitle == "" {
				subtitle = "专辑 · " + pipelineLabel
			}
		case "track":
			if subtitle != "" {
				subtitle = "曲目 · " + subtitle
			} else {
				subtitle = "曲目 · " + pipelineLabel
			}
		case "work":
			if subtitle == "" {
				subtitle = "作品 · " + pipelineLabel
			}
		case "series":
			if subtitle == "" {
				subtitle = "作品系列 · " + pipelineLabel
			}
		default:
			if subtitle == "" {
				subtitle = pipelineLabel
			}
		}
		status := "failed"
		if it.Resolved {
			status = "resolved"
		}
		outcome := strings.TrimSpace(it.Outcome)
		if outcome == "" {
			outcome = "failed"
		}
		items = append(items, diagItem{
			ID:           it.ID,
			EntityKind:   it.EntityKind,
			EntityID:     it.EntityID,
			Title:        title,
			Subtitle:     subtitle,
			URL:          diagEntityURL(it.EntityKind, it.EntityID, it.ParentID, it.IsPerformer),
			Status:       status,
			Outcome:      outcome,
			OutcomeLabel: diagOutcomeLabel(outcome),
			ReasonKind:   reason.Kind,
			Error:        reason.Summary,
			RawError:     rawErr,
			UpdatedAt:    it.UpdatedAt,
			RepairURL:    reason.RepairURL,
			RepairLabel:  reason.RepairLabel,
		})
	}
	return diagResponse{
		Total:           page.Total,
		RecordedTotal:   page.RecordedTotal,
		RunFailedCount:  page.RunFailedCount,
		DetailAvailable: page.DetailAvailable,
		ReasonSummary:   nonNilReasons(page.ReasonSummary),
		Limit:           page.Limit,
		Offset:          page.Offset,
		Items:           nonNilDiagItems(items),
		RunStatus:       page.RunStatus,
		RunErrorMessage: storage.SanitizeAndTruncateError(page.RunErrorMessage, storage.DefaultDiagnosticErrorMaxRunes),
	}
}

func buildAIReviewFailedItemsDiagResponse(run storage.AIReviewRun, page storage.AIReviewRunFailedItemsPage) diagResponse {
	items := make([]diagItem, 0, len(page.Items))
	for _, it := range page.Items {
		rawErr := storage.SanitizeAndTruncateError(it.Error, storage.DefaultDiagnosticErrorMaxRunes)
		reason := storage.ClassifyDiagnosticError(rawErr)
		status := "failed"
		if it.Resolved {
			status = "resolved"
		}
		urlStr := strings.TrimSpace(it.URL)
		if urlStr == "" {
			urlStr = diagEntityURL(it.EntityKind, it.EntityID, 0, it.IsPerformer)
		}
		items = append(items, diagItem{
			ID:           it.ID,
			EntityKind:   it.EntityKind,
			EntityID:     it.EntityID,
			Title:        it.Title,
			Subtitle:     it.Subtitle,
			URL:          urlStr,
			Status:       status,
			Outcome:      "failed",
			OutcomeLabel: "失败",
			ReasonKind:   reason.Kind,
			Error:        reason.Summary,
			RawError:     rawErr,
			UpdatedAt:    it.UpdatedAt,
			RepairURL:    reason.RepairURL,
			RepairLabel:  reason.RepairLabel,
		})
	}
	return diagResponse{
		Total:           page.Total,
		RecordedTotal:   page.RecordedTotal,
		RunFailedCount:  page.RunFailedCount,
		DetailAvailable: page.DetailAvailable,
		ReasonSummary:   nonNilReasons(page.ReasonSummary),
		Limit:           page.Limit,
		Offset:          page.Offset,
		Items:           nonNilDiagItems(items),
		RunStatus:       run.Status,
		RunErrorMessage: storage.SanitizeAndTruncateError(run.ErrorMessage, storage.DefaultDiagnosticErrorMaxRunes),
	}
}

func buildScanErrorsDiagResponse(page storage.ScanErrorsPage) diagResponse {
	items := make([]diagItem, 0, len(page.Items))
	for _, e := range page.Items {
		rawErr := storage.SanitizeAndTruncateError(e.ErrorMessage, storage.DefaultDiagnosticErrorMaxRunes)
		reason := storage.ClassifyDiagnosticError(rawErr)
		reasonKind := strings.TrimSpace(e.ReasonKind)
		if reasonKind == "" {
			reasonKind = reason.Kind
		}
		summary := storage.SanitizeError(strings.TrimSpace(e.Summary))
		if summary == "" {
			summary = reason.Summary
		}
		code := strings.TrimSpace(e.ErrorCode)
		if code == "" {
			code = "failed"
		}
		codeLabel := strings.TrimSpace(e.ErrorCodeLabel)
		if codeLabel == "" {
			codeLabel = storage.ScanErrorCodeLabel(code)
		}
		items = append(items, diagItem{
			ID:           e.ID,
			EntityKind:   "file",
			EntityID:     0,
			Title:        e.FilePath,
			Subtitle:     codeLabel,
			URL:          "",
			Status:       "failed",
			Outcome:      code,
			OutcomeLabel: codeLabel,
			ReasonKind:   reasonKind,
			Error:        summary,
			RawError:     rawErr,
			UpdatedAt:    e.CreatedAt,
			RepairURL:    reason.RepairURL,
			RepairLabel:  reason.RepairLabel,
		})
	}
	return diagResponse{
		Total:           page.Total,
		RecordedTotal:   page.RecordedTotal,
		RunFailedCount:  page.RunFailedCount,
		DetailAvailable: page.DetailAvailable,
		ReasonSummary:   nonNilReasons(page.ReasonSummary),
		Limit:           page.Limit,
		Offset:          page.Offset,
		Items:           nonNilDiagItems(items),
		RunStatus:       page.Job.Status,
		RunErrorMessage: storage.SanitizeAndTruncateError(page.Job.ErrorMessage, storage.DefaultDiagnosticErrorMaxRunes),
	}
}

// ------------------------------------------------------------ Auto-Queue APIs

func (a *App) loadAutoQueueCombinedStatus(ctx context.Context) autoQueueCombinedStatus {
	var out autoQueueCombinedStatus
	if a.enrichment != nil {
		out.Bio = a.enrichment.ArtistBiographyAutoQueueStatus(ctx)
		out.Image = a.enrichment.ArtistImageAutoQueueStatus(ctx)
	} else {
		if st, err := a.store.ArtistBiographyAutoQueueStats(ctx); err == nil {
			out.Bio = enrichment.ArtistBiographyAutoQueueStatus{
				Pending: st.Pending,
				Running: st.Running,
				Failed:  st.Failed,
			}
		}
		if st, err := a.store.ArtistImageAutoQueueStats(ctx); err == nil {
			out.Image = enrichment.ArtistImageAutoQueueStatus{
				Pending: st.Pending,
				Running: st.Running,
				Failed:  st.Failed,
			}
		}
	}
	out.TotalActive = out.Bio.Pending + out.Bio.Running + out.Image.Pending + out.Image.Running
	out.TotalFailed = out.Bio.Failed + out.Image.Failed
	if out.TotalFailed == 1 {
		if out.Bio.Failed == 1 {
			out.SingleFailure = a.loadSingleBioAutoQueueFailure(ctx)
		} else if out.Image.Failed == 1 {
			out.SingleFailure = a.loadSingleImageAutoQueueFailure(ctx)
		}
	}
	return out
}

func (a *App) loadSingleBioAutoQueueFailure(ctx context.Context) *autoQueueSingleFailure {
	page, err := a.store.ListFailedArtistBiographyAutoQueueItems(ctx, 1, 0)
	if err != nil || len(page.Items) == 0 {
		return nil
	}
	it := page.Items[0]
	rawErr := storage.SanitizeAndTruncateError(it.LastError, storage.DefaultDiagnosticErrorMaxRunes)
	reason := storage.ClassifyDiagnosticError(rawErr)
	return &autoQueueSingleFailure{
		QueueKind:   "bio",
		QueueLabel:  "自动补简介",
		DiagKey:     "auto:bio",
		ArtistID:    it.ArtistID,
		Title:       it.ArtistName,
		URL:         diagEntityURL("artist", it.ArtistID, 0, it.IsPerformer),
		ReasonKind:  reason.Kind,
		Error:       reason.Summary,
		RawError:    rawErr,
		Attempts:    it.Attempts,
		MaxAttempts: it.MaxAttempts,
		RetryURL:    fmt.Sprintf("/admin/matches/biographies/auto-queue/%d/retry", it.ArtistID),
		DismissURL:  fmt.Sprintf("/admin/matches/biographies/auto-queue/%d/dismiss", it.ArtistID),
		RepairURL:   reason.RepairURL,
		RepairLabel: reason.RepairLabel,
	}
}

func (a *App) loadSingleImageAutoQueueFailure(ctx context.Context) *autoQueueSingleFailure {
	page, err := a.store.ListFailedArtistImageAutoQueueItems(ctx, 1, 0)
	if err != nil || len(page.Items) == 0 {
		return nil
	}
	it := page.Items[0]
	rawErr := storage.SanitizeAndTruncateError(it.LastError, storage.DefaultDiagnosticErrorMaxRunes)
	reason := storage.ClassifyDiagnosticError(rawErr)
	return &autoQueueSingleFailure{
		QueueKind:   "image",
		QueueLabel:  "自动补图",
		DiagKey:     "auto:image",
		ArtistID:    it.ArtistID,
		Title:       it.ArtistName,
		URL:         diagEntityURL("artist", it.ArtistID, 0, it.IsPerformer),
		ReasonKind:  reason.Kind,
		Error:       reason.Summary,
		RawError:    rawErr,
		Attempts:    it.Attempts,
		MaxAttempts: it.MaxAttempts,
		RetryURL:    fmt.Sprintf("/admin/matches/images/auto-queue/%d/retry", it.ArtistID),
		DismissURL:  fmt.Sprintf("/admin/matches/images/auto-queue/%d/dismiss", it.ArtistID),
		RepairURL:   reason.RepairURL,
		RepairLabel: reason.RepairLabel,
	}
}

func (a *App) handleAutoQueuesCombinedStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.loadAutoQueueCombinedStatus(r.Context()))
}

func (a *App) handleListBioAutoQueueItems(w http.ResponseWriter, r *http.Request) {
	if status := strings.TrimSpace(r.URL.Query().Get("status")); status != "" && status != "failed" {
		writeAPIError(w, http.StatusBadRequest, "invalid_status", "仅支持 status=failed 查询")
		return
	}
	limit, offset, err := parseDiagPagination(r, diagDefaultPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	page, err := a.store.ListFailedArtistBiographyAutoQueueItems(r.Context(), limit, offset)
	if err != nil {
		a.logger.Error("list failed biography auto-queue items", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载自动补简介失败明细失败")
		return
	}
	items := make([]diagItem, 0, len(page.Items))
	for _, it := range page.Items {
		rawErr := storage.SanitizeAndTruncateError(it.LastError, storage.DefaultDiagnosticErrorMaxRunes)
		reason := storage.ClassifyDiagnosticError(rawErr)
		items = append(items, diagItem{
			ID:           it.ArtistID,
			EntityKind:   "artist",
			EntityID:     it.ArtistID,
			Title:        it.ArtistName,
			Subtitle:     artistRoleLabel(it.IsPerformer) + " · 自动补简介",
			URL:          diagEntityURL("artist", it.ArtistID, 0, it.IsPerformer),
			Status:       "failed",
			Outcome:      "failed",
			OutcomeLabel: "失败",
			ReasonKind:   reason.Kind,
			Error:        reason.Summary,
			RawError:     rawErr,
			Attempts:     it.Attempts,
			MaxAttempts:  it.MaxAttempts,
			UpdatedAt:    it.UpdatedAt,
			NextRetryAt:  it.NextRetryAt,
			RetryURL:     fmt.Sprintf("/admin/matches/biographies/auto-queue/%d/retry", it.ArtistID),
			DismissURL:   fmt.Sprintf("/admin/matches/biographies/auto-queue/%d/dismiss", it.ArtistID),
			RepairURL:    reason.RepairURL,
			RepairLabel:  reason.RepairLabel,
		})
	}
	writeJSON(w, http.StatusOK, diagResponse{
		Total:           page.Total,
		RecordedTotal:   page.Total,
		RunFailedCount:  page.Total,
		DetailAvailable: true,
		ReasonSummary:   nonNilReasons(page.ReasonSummary),
		Limit:           page.Limit,
		Offset:          page.Offset,
		Items:           nonNilDiagItems(items),
	})
}

func (a *App) handleRetryBioAutoQueueItem(w http.ResponseWriter, r *http.Request) {
	if !a.validDiagCSRF(r) {
		writeAPIError(w, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}
	artistID, err := parsePositivePathID(r, "artistId")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_artist_id", err.Error())
		return
	}
	var res storage.AutoQueueActionResult
	if a.enrichment != nil {
		res, err = a.enrichment.RetryFailedArtistBiographyAutoQueueItem(r.Context(), artistID)
	} else {
		res, err = a.store.RetryFailedArtistBiographyAutoQueueItem(r.Context(), artistID)
	}
	if err != nil {
		a.logger.Error("retry failed biography auto-queue item", "artistId", artistID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "action_failed", "重试自动补简介失败")
		return
	}
	msg := "已重新加入自动补简介队列"
	if !res.Matched {
		msg = "该项状态已更新，无需重复重试"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"artistId": res.ArtistID,
		"matched":  res.Matched,
		"status":   res.Status,
		"message":  msg,
	})
}

func (a *App) handleDismissBioAutoQueueItem(w http.ResponseWriter, r *http.Request) {
	if !a.validDiagCSRF(r) {
		writeAPIError(w, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}
	artistID, err := parsePositivePathID(r, "artistId")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_artist_id", err.Error())
		return
	}
	var res storage.AutoQueueActionResult
	if a.enrichment != nil {
		res, err = a.enrichment.DismissFailedArtistBiographyAutoQueueItem(r.Context(), artistID)
	} else {
		res, err = a.store.DismissFailedArtistBiographyAutoQueueItem(r.Context(), artistID)
	}
	if err != nil {
		a.logger.Error("dismiss failed biography auto-queue item", "artistId", artistID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "action_failed", "忽略自动补简介失败项失败")
		return
	}
	msg := "已忽略该失败记录"
	if !res.Matched {
		msg = "该项状态已更新，无需重复忽略"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"artistId": res.ArtistID,
		"matched":  res.Matched,
		"status":   res.Status,
		"message":  msg,
	})
}

func (a *App) handleRetryFailedBioAutoQueueBatch(w http.ResponseWriter, r *http.Request) {
	if !a.validDiagCSRF(r) {
		writeAPIError(w, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}
	ids, err := parseAutoQueueBatchIDs(w, r)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_batch", "请提供 1 至 100 个有效的艺术家 ID")
		return
	}
	var retried int64
	if a.enrichment != nil {
		retried, err = a.enrichment.RetryFailedArtistBiographyAutoQueueItems(r.Context(), ids)
	} else {
		retried, err = a.store.RetryFailedArtistBiographyAutoQueueItems(r.Context(), ids)
	}
	if err != nil {
		if errors.Is(err, storage.ErrAutoQueueInvalidBatch) {
			writeAPIError(w, http.StatusBadRequest, "invalid_batch", err.Error())
			return
		}
		a.logger.Error("batch retry failed biography auto-queue items", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "action_failed", "批量重试自动补简介失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"retried":   retried,
		"requested": len(ids),
		"message":   fmt.Sprintf("已重新排队 %d 项自动补简介任务", retried),
	})
}

func (a *App) handleClearFailedBioAutoQueueBatch(w http.ResponseWriter, r *http.Request) {
	if !a.validDiagCSRF(r) {
		writeAPIError(w, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}
	ids, err := parseAutoQueueBatchIDs(w, r)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_batch", "请提供 1 至 100 个有效的艺术家 ID")
		return
	}
	var cleared int64
	if a.enrichment != nil {
		cleared, err = a.enrichment.ClearFailedArtistBiographyAutoQueueItems(r.Context(), ids)
	} else {
		cleared, err = a.store.ClearFailedArtistBiographyAutoQueueItems(r.Context(), ids)
	}
	if err != nil {
		if errors.Is(err, storage.ErrAutoQueueInvalidBatch) {
			writeAPIError(w, http.StatusBadRequest, "invalid_batch", err.Error())
			return
		}
		a.logger.Error("batch clear failed biography auto-queue items", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "action_failed", "批量忽略自动补简介失败项失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"cleared":   cleared,
		"requested": len(ids),
		"message":   fmt.Sprintf("已忽略 %d 项自动补简介失败记录", cleared),
	})
}

func (a *App) handleListImageAutoQueueItems(w http.ResponseWriter, r *http.Request) {
	if status := strings.TrimSpace(r.URL.Query().Get("status")); status != "" && status != "failed" {
		writeAPIError(w, http.StatusBadRequest, "invalid_status", "仅支持 status=failed 查询")
		return
	}
	limit, offset, err := parseDiagPagination(r, diagDefaultPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	page, err := a.store.ListFailedArtistImageAutoQueueItems(r.Context(), limit, offset)
	if err != nil {
		a.logger.Error("list failed image auto-queue items", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载自动补图失败明细失败")
		return
	}
	items := make([]diagItem, 0, len(page.Items))
	for _, it := range page.Items {
		rawErr := storage.SanitizeAndTruncateError(it.LastError, storage.DefaultDiagnosticErrorMaxRunes)
		reason := storage.ClassifyDiagnosticError(rawErr)
		items = append(items, diagItem{
			ID:           it.ArtistID,
			EntityKind:   "artist",
			EntityID:     it.ArtistID,
			Title:        it.ArtistName,
			Subtitle:     artistRoleLabel(it.IsPerformer) + " · 自动补图",
			URL:          diagEntityURL("artist", it.ArtistID, 0, it.IsPerformer),
			Status:       "failed",
			Outcome:      "failed",
			OutcomeLabel: "失败",
			ReasonKind:   reason.Kind,
			Error:        reason.Summary,
			RawError:     rawErr,
			Attempts:     it.Attempts,
			MaxAttempts:  it.MaxAttempts,
			UpdatedAt:    it.UpdatedAt,
			NextRetryAt:  it.NextRetryAt,
			RetryURL:     fmt.Sprintf("/admin/matches/images/auto-queue/%d/retry", it.ArtistID),
			DismissURL:   fmt.Sprintf("/admin/matches/images/auto-queue/%d/dismiss", it.ArtistID),
			RepairURL:    reason.RepairURL,
			RepairLabel:  reason.RepairLabel,
		})
	}
	writeJSON(w, http.StatusOK, diagResponse{
		Total:           page.Total,
		RecordedTotal:   page.Total,
		RunFailedCount:  page.Total,
		DetailAvailable: true,
		ReasonSummary:   nonNilReasons(page.ReasonSummary),
		Limit:           page.Limit,
		Offset:          page.Offset,
		Items:           nonNilDiagItems(items),
	})
}

func (a *App) handleRetryImageAutoQueueItem(w http.ResponseWriter, r *http.Request) {
	if !a.validDiagCSRF(r) {
		writeAPIError(w, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}
	artistID, err := parsePositivePathID(r, "artistId")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_artist_id", err.Error())
		return
	}
	if a.enrichment == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "service_unavailable", "任务服务不可用")
		return
	}
	res, err := a.enrichment.RetryFailedArtistImageAutoQueueItem(r.Context(), artistID)
	if err != nil {
		a.logger.Error("retry failed image auto-queue item", "artistId", artistID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "action_failed", "重试自动补图失败")
		return
	}
	msg := res.Message
	if msg == "" {
		switch {
		case res.Retried:
			msg = "已重新加入自动补图队列"
		case !res.Matched:
			msg = "该项状态已更新，无需重复重试"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"artistId":              res.ArtistID,
		"matched":               res.Matched,
		"retried":               res.Retried,
		"clearedNoLongerNeeded": res.ClearedNoLongerNeeded,
		"status":                res.Status,
		"message":               msg,
	})
}

func (a *App) handleDismissImageAutoQueueItem(w http.ResponseWriter, r *http.Request) {
	if !a.validDiagCSRF(r) {
		writeAPIError(w, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}
	artistID, err := parsePositivePathID(r, "artistId")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_artist_id", err.Error())
		return
	}
	var res storage.AutoQueueActionResult
	if a.enrichment != nil {
		res, err = a.enrichment.DismissFailedArtistImageAutoQueueItem(r.Context(), artistID)
	} else {
		res, err = a.store.DismissFailedArtistImageAutoQueueItem(r.Context(), artistID)
	}
	if err != nil {
		a.logger.Error("dismiss failed image auto-queue item", "artistId", artistID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "action_failed", "忽略自动补图失败项失败")
		return
	}
	msg := "已忽略该失败记录"
	if !res.Matched {
		msg = "该项状态已更新，无需重复忽略"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"artistId": res.ArtistID,
		"matched":  res.Matched,
		"status":   res.Status,
		"message":  msg,
	})
}

func (a *App) handleRetryFailedImageAutoQueueBatch(w http.ResponseWriter, r *http.Request) {
	if !a.validDiagCSRF(r) {
		writeAPIError(w, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}
	ids, err := parseAutoQueueBatchIDs(w, r)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_batch", "请提供 1 至 100 个有效的艺术家 ID")
		return
	}
	if a.enrichment == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "service_unavailable", "任务服务不可用")
		return
	}
	res, err := a.enrichment.RetryFailedArtistImageAutoQueueItems(r.Context(), ids)
	if err != nil {
		if errors.Is(err, storage.ErrAutoQueueInvalidBatch) {
			writeAPIError(w, http.StatusBadRequest, "invalid_batch", err.Error())
			return
		}
		a.logger.Error("batch retry failed image auto-queue items", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "action_failed", "批量重试自动补图失败")
		return
	}
	msg := res.Message
	if msg == "" {
		msg = fmt.Sprintf("已重新排队 %d 项自动补图任务", res.Retried)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"retried":               res.Retried,
		"clearedNoLongerNeeded": res.ClearedNoLongerNeeded,
		"skipped":               res.Skipped,
		"requested":             len(ids),
		"message":               msg,
	})
}

func (a *App) handleClearFailedImageAutoQueueBatch(w http.ResponseWriter, r *http.Request) {
	if !a.validDiagCSRF(r) {
		writeAPIError(w, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}
	ids, err := parseAutoQueueBatchIDs(w, r)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_batch", "请提供 1 至 100 个有效的艺术家 ID")
		return
	}
	var cleared int64
	if a.enrichment != nil {
		cleared, err = a.enrichment.ClearFailedArtistImageAutoQueueItems(r.Context(), ids)
	} else {
		cleared, err = a.store.ClearFailedArtistImageAutoQueueItems(r.Context(), ids)
	}
	if err != nil {
		if errors.Is(err, storage.ErrAutoQueueInvalidBatch) {
			writeAPIError(w, http.StatusBadRequest, "invalid_batch", err.Error())
			return
		}
		a.logger.Error("batch clear failed image auto-queue items", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "action_failed", "批量忽略自动补图失败项失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"cleared":   cleared,
		"requested": len(ids),
		"message":   fmt.Sprintf("已忽略 %d 项自动补图失败记录", cleared),
	})
}

// ------------------------------------------------- Core Batch Run Items APIs

func validateDiagOutcomeParam(r *http.Request) error {
	if outcome := strings.TrimSpace(r.URL.Query().Get("outcome")); outcome != "" && outcome != "failed" {
		return errors.New("仅支持 outcome=failed 查询")
	}
	return nil
}

func (a *App) handleArtistMatchRunItems(w http.ResponseWriter, r *http.Request) {
	if err := validateDiagOutcomeParam(r); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_outcome", err.Error())
		return
	}
	runID, err := parsePositivePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_run_id", err.Error())
		return
	}
	limit, offset, err := parseDiagPagination(r, diagDefaultPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	page, err := a.store.ListArtistMatchRunFailedItems(r.Context(), runID, limit, offset)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "任务不存在")
		return
	}
	if err != nil {
		a.logger.Error("list artist match run failed items", "runId", runID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载身份匹配失败明细失败")
		return
	}
	writeJSON(w, http.StatusOK, buildRunFailedItemsDiagResponse(page, "身份匹配"))
}

func (a *App) handleArtistImageRunItems(w http.ResponseWriter, r *http.Request) {
	if err := validateDiagOutcomeParam(r); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_outcome", err.Error())
		return
	}
	runID, err := parsePositivePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_run_id", err.Error())
		return
	}
	limit, offset, err := parseDiagPagination(r, diagDefaultPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	page, err := a.store.ListArtistImageBackfillFailedItems(r.Context(), runID, limit, offset)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "任务不存在")
		return
	}
	if err != nil {
		a.logger.Error("list artist image backfill failed items", "runId", runID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载头像补全失败明细失败")
		return
	}
	writeJSON(w, http.StatusOK, buildRunFailedItemsDiagResponse(page, "头像补全"))
}

func (a *App) handleArtistBioRunItems(w http.ResponseWriter, r *http.Request) {
	if err := validateDiagOutcomeParam(r); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_outcome", err.Error())
		return
	}
	runID, err := parsePositivePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_run_id", err.Error())
		return
	}
	limit, offset, err := parseDiagPagination(r, diagDefaultPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	page, err := a.store.ListArtistBiographyBackfillFailedItems(r.Context(), runID, limit, offset)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "任务不存在")
		return
	}
	if err != nil {
		a.logger.Error("list artist biography backfill failed items", "runId", runID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载简介补全失败明细失败")
		return
	}
	writeJSON(w, http.StatusOK, buildRunFailedItemsDiagResponse(page, "简介补全"))
}

func (a *App) handleAIReviewRunItems(w http.ResponseWriter, r *http.Request) {
	if err := validateDiagOutcomeParam(r); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_outcome", err.Error())
		return
	}
	runID, err := parsePositivePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_run_id", err.Error())
		return
	}
	limit, offset, err := parseDiagPagination(r, diagDefaultPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	run, err := a.store.AIReviewRunByID(r.Context(), runID)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "任务不存在")
		return
	}
	if err != nil {
		a.logger.Error("load ai review run", "runId", runID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载 AI 预审任务失败")
		return
	}
	page, err := a.store.ListAIReviewRunFailedItems(r.Context(), runID, limit, offset)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "任务不存在")
		return
	}
	if err != nil {
		a.logger.Error("list ai review run failed items", "runId", runID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载 AI 预审失败明细失败")
		return
	}
	writeJSON(w, http.StatusOK, buildAIReviewFailedItemsDiagResponse(run, page))
}

func (a *App) handleEnrichmentRunItems(w http.ResponseWriter, r *http.Request) {
	if err := validateDiagOutcomeParam(r); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_outcome", err.Error())
		return
	}
	runID, err := parsePositivePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_run_id", err.Error())
		return
	}
	limit, offset, err := parseDiagPagination(r, diagDefaultPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	page, err := a.store.ListEnrichmentRunFailedItems(r.Context(), runID, limit, offset)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "任务不存在")
		return
	}
	if err != nil {
		a.logger.Error("list enrichment run failed items", "runId", runID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载元数据增强失败明细失败")
		return
	}
	writeJSON(w, http.StatusOK, buildRunFailedItemsDiagResponse(page, "元数据增强"))
}

// -------------------------------------------------- Work Poster Failure APIs

func (a *App) handleWorkPosterStatus(w http.ResponseWriter, r *http.Request) {
	cached, total, failCount := 0, -1, 0
	running := false
	var last *enrichment.PosterBackfillResult
	if a.enrichment != nil {
		if c, t, err := a.enrichment.WorkPosterCacheStats(r.Context()); err == nil {
			cached, total = c, t
		}
		if f, err := a.enrichment.CountWorkPosterFailures(r.Context()); err == nil {
			failCount = f
		}
		running = a.enrichment.PosterBackfillRunning()
		last = a.enrichment.LastPosterBackfill()
	} else if f, err := a.store.CountWorkPosterFailures(r.Context()); err == nil {
		failCount = f
	}
	missing := 0
	if total >= cached {
		missing = total - cached
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cached":       cached,
		"total":        total,
		"missing":      missing,
		"failureCount": failCount,
		"running":      running,
		"last":         last,
	})
}

func (a *App) handleWorkPosterFailures(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := parseDiagPagination(r, diagDefaultPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	var page storage.WorkPosterFailurePage
	if a.enrichment != nil {
		page, err = a.enrichment.ListWorkPosterFailures(r.Context(), limit, offset)
	} else {
		page, err = a.store.ListWorkPosterFailures(r.Context(), limit, offset)
	}
	if err != nil {
		a.logger.Error("list work poster failures", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载作品海报失败列表失败")
		return
	}
	items := make([]diagItem, 0, len(page.Items))
	for _, it := range page.Items {
		rawErr := storage.SanitizeAndTruncateError(it.Error, storage.DefaultDiagnosticErrorMaxRunes)
		reason := storage.ClassifyDiagnosticError(rawErr)
		title := strings.TrimSpace(it.WorkTitle)
		if title == "" {
			title = fmt.Sprintf("作品 #%d", it.WorkID)
		}
		items = append(items, diagItem{
			ID:           it.WorkID,
			EntityKind:   "work",
			EntityID:     it.WorkID,
			Title:        title,
			Subtitle:     "作品海报",
			URL:          diagEntityURL("work", it.WorkID, 0, false),
			Status:       "failed",
			Outcome:      "failed",
			OutcomeLabel: "失败",
			ReasonKind:   reason.Kind,
			Error:        reason.Summary,
			RawError:     rawErr,
			UpdatedAt:    it.FailedAt,
			RetryURL:     fmt.Sprintf("/admin/enrichment/posters/%d/retry", it.WorkID),
			RepairURL:    reason.RepairURL,
			RepairLabel:  reason.RepairLabel,
		})
	}
	writeJSON(w, http.StatusOK, diagResponse{
		Total:           page.Total,
		RecordedTotal:   page.Total,
		RunFailedCount:  page.Total,
		DetailAvailable: true,
		ReasonSummary:   nonNilReasons(page.ReasonSummary),
		Limit:           page.Limit,
		Offset:          page.Offset,
		Items:           nonNilDiagItems(items),
	})
}

func (a *App) handleRetryWorkPoster(w http.ResponseWriter, r *http.Request) {
	if !a.validDiagCSRF(r) {
		writeAPIError(w, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}
	workID, err := parsePositivePathID(r, "workId")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_work_id", err.Error())
		return
	}
	if a.enrichment == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "service_unavailable", "任务服务不可用")
		return
	}
	if err = a.enrichment.RetryWorkPoster(r.Context(), workID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeAPIError(w, http.StatusNotFound, "not_found", "作品不存在")
			return
		}
		sanitized := storage.SanitizeAndTruncateError(err.Error(), storage.DefaultDiagnosticErrorMaxRunes)
		reason := storage.ClassifyDiagnosticError(sanitized)
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":       false,
			"workId":   workID,
			"message":  reason.Summary,
			"rawError": sanitized,
			"error": map[string]string{
				"code":    "poster_retry_failed",
				"message": reason.Summary,
			},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"workId":  workID,
		"message": "作品海报已重新缓存",
	})
}

// -------------------------------------------------- Scanner & RG Errors APIs

func (a *App) handleScanJobErrors(w http.ResponseWriter, r *http.Request) {
	jobID, err := parsePositivePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_job_id", err.Error())
		return
	}
	limit, offset, err := parseDiagPagination(r, diagDefaultScanPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	page, err := a.store.ListScanErrorsPage(r.Context(), jobID, limit, offset)
	if errors.Is(err, sql.ErrNoRows) {
		writeAPIError(w, http.StatusNotFound, "not_found", "扫描任务不存在")
		return
	}
	if err != nil {
		a.logger.Error("list scan job errors", "jobId", jobID, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载扫描失败文件明细失败")
		return
	}
	writeJSON(w, http.StatusOK, buildScanErrorsDiagResponse(page))
}

func (a *App) handleReleaseGroupRebuildErrors(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := parseDiagPagination(r, diagDefaultScanPageLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	page, err := a.store.ReleaseGroupRebuildFailuresPage(r.Context(), limit, offset)
	if err != nil {
		a.logger.Error("list release group rebuild errors", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载发行组身份重建失败文件失败")
		return
	}
	writeJSON(w, http.StatusOK, buildScanErrorsDiagResponse(page))
}

func (a *App) handleScanJobsHistory(w http.ResponseWriter, r *http.Request) {
	limit, offset, err := parseDiagPagination(r, diagDefaultJobsLimit)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	page, err := a.store.ListRecentScanJobs(r.Context(), limit, offset)
	if err != nil {
		a.logger.Error("list recent scan jobs", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "query_failed", "加载扫描历史失败")
		return
	}
	items := make([]scanJobHistoryItem, 0, len(page.Items))
	for _, j := range page.Items {
		items = append(items, scanJobHistoryItemFrom(j))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total":  page.Total,
		"limit":  page.Limit,
		"offset": page.Offset,
		"items":  items,
	})
}
