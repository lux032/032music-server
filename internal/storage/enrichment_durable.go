package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

var ErrEnrichmentRunState = errors.New("enrichment run state conflict")
var ErrEnrichmentWaitBudget = errors.New("enrichment rate limit budget exhausted")

type EnrichmentCheckpoint struct{ RunID, ItemID, Epoch, Token int64 }
type EnrichmentItemInput struct {
	ObjectID   int64
	Parameters json.RawMessage
}
type DurableEnrichmentItem struct {
	ID, ObjectID, Token int64
	Stage               string
	Parameters          json.RawMessage
}
type DurableEnrichmentRun struct {
	EnrichmentRun
	Version                               int
	Epoch                                 int64
	PauseReason, WaitSource, WaitingUntil string
	WaitTotalMS, BudgetBaselineMS         int64
	AutoResumeCount                       int
	RecordedFailedCount                   int
	DetailAvailable                       bool
}

// MaxEnrichmentAutoResumeRounds caps automatic rate-limit recovery per run.
const MaxEnrichmentAutoResumeRounds = 3

// EnrichmentRunAutoResumeEligible reports whether a paused run may be resumed
// by the automatic rate-limit scheduler. Manual pauses, storage errors and
// exhausted rounds always wait for the user.
func EnrichmentRunAutoResumeEligible(r DurableEnrichmentRun) bool {
	if r.Status != "paused" || r.WaitingUntil == "" || r.AutoResumeCount >= MaxEnrichmentAutoResumeRounds {
		return false
	}
	switch r.PauseReason {
	case "rate_limit_count", "rate_limit_wait_budget", "server_restart":
		return true
	}
	return false
}

func enrichmentWriteLock(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE enrichment_runs SET status=status WHERE 0`)
	return err
}
func requireEnrichmentEpoch(ctx context.Context, tx *sql.Tx, id, epoch int64) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM enrichment_runs WHERE id=? AND epoch=? AND durable_version=1 AND status='running'`, id, epoch).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return ErrEnrichmentRunState
	}
	return nil
}
func requireEnrichmentCheckpoint(ctx context.Context, tx *sql.Tx, c EnrichmentCheckpoint) error {
	if err := requireEnrichmentEpoch(ctx, tx, c.RunID, c.Epoch); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM enrichment_run_items WHERE id=? AND run_id=? AND claim_token=? AND status='in_progress'`, c.ItemID, c.RunID, c.Token).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return ErrEnrichmentRunState
	}
	return nil
}
func (s *Store) CreateDurableEnrichmentRun(ctx context.Context, scope string, target int64, force bool, stages []string) (DurableEnrichmentRun, error) {
	var run DurableEnrichmentRun
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return run, err
	}
	defer tx.Rollback()
	if err = enrichmentWriteLock(ctx, tx); err != nil {
		return run, err
	}
	var active int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM enrichment_runs WHERE status IN ('queued','running','paused')`).Scan(&active); err != nil {
		return run, err
	}
	if active > 0 || len(stages) == 0 {
		return run, ErrEnrichmentRunState
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO enrichment_runs(status,scope,target_id,force,durable_version,started_at) VALUES('running',?,NULLIF(?,0),?,1,strftime('%Y-%m-%dT%H:%M:%fZ','now'))`, scope, target, boolInt(force))
	if err != nil {
		return run, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return run, err
	}
	for _, stage := range stages {
		if _, err = tx.ExecContext(ctx, `INSERT INTO enrichment_run_stages(run_id,stage) VALUES(?,?)`, id, stage); err != nil {
			return run, err
		}
	}
	if err = tx.Commit(); err != nil {
		return run, err
	}
	return s.DurableEnrichmentRun(ctx, id)
}

// PrepareEnrichmentStage freezes the complete object snapshot exactly once.
// Tracks retain their original sequence independently of later tie-up sorting.
func (s *Store) PrepareEnrichmentStage(ctx context.Context, runID, epoch int64, stage string, items []EnrichmentItemInput) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = enrichmentWriteLock(ctx, tx); err != nil {
		return err
	}
	if err = requireEnrichmentEpoch(ctx, tx, runID, epoch); err != nil {
		return err
	}
	var prepared bool
	if err = tx.QueryRowContext(ctx, `SELECT prepared FROM enrichment_run_stages WHERE run_id=? AND stage=?`, runID, stage).Scan(&prepared); err != nil {
		return err
	}
	if prepared {
		return nil
	}
	for _, item := range items {
		if !json.Valid(item.Parameters) {
			return ErrEnrichmentRunState
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO enrichment_run_items(run_id,stage,object_id,parameters_json) VALUES(?,?,?,?)`, runID, stage, item.ObjectID, string(item.Parameters)); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE enrichment_run_stages SET prepared=1 WHERE run_id=? AND stage=?`, runID, stage); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE enrichment_runs SET total=(SELECT count(*) FROM enrichment_run_items WHERE run_id=?),stage=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, runID, stage, runID); err != nil {
		return err
	}
	column := ""
	switch stage {
	case "albums":
		column = "stage_albums"
	case "tracks":
		column = "stage_tracks"
	case "works":
		column = "stage_works"
	}
	if column != "" {
		if _, err = tx.ExecContext(ctx, "UPDATE enrichment_runs SET "+column+"=? WHERE id=?", len(items), runID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *Store) EnrichmentStagePrepared(ctx context.Context, runID int64, stage string) (bool, error) {
	var value bool
	err := s.db.QueryRowContext(ctx, `SELECT prepared FROM enrichment_run_stages WHERE run_id=? AND stage=?`, runID, stage).Scan(&value)
	return value, err
}
func (s *Store) ClaimEnrichmentItem(ctx context.Context, runID, epoch int64, stage string) (DurableEnrichmentItem, error) {
	var item DurableEnrichmentItem
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return item, err
	}
	defer tx.Rollback()
	if err = enrichmentWriteLock(ctx, tx); err != nil {
		return item, err
	}
	if err = requireEnrichmentEpoch(ctx, tx, runID, epoch); err != nil {
		return item, err
	}
	var prepared bool
	if err = tx.QueryRowContext(ctx, `SELECT prepared FROM enrichment_run_stages WHERE run_id=? AND stage=?`, runID, stage).Scan(&prepared); err != nil {
		return item, err
	}
	if !prepared {
		return item, ErrEnrichmentRunState
	}
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT id,object_id,claim_token,parameters_json FROM enrichment_run_items WHERE run_id=? AND stage=? AND status='pending' ORDER BY id LIMIT 1`, runID, stage).Scan(&item.ID, &item.ObjectID, &item.Token, &raw)
	if err != nil {
		return item, err
	}
	item.Stage = stage
	item.Token++
	item.Parameters = json.RawMessage(raw)
	if _, err = tx.ExecContext(ctx, `UPDATE enrichment_run_items SET status='in_progress',claim_token=claim_token+1 WHERE id=?`, item.ID); err != nil {
		return item, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE enrichment_runs SET stage=? WHERE id=?`, stage, runID); err != nil {
		return item, err
	}
	return item, tx.Commit()
}

// CompleteEnrichmentItemTx is the seam for committing SQLite side effects and
// durable outcomes together. It does not make remote HTTP exactly-once.
func CompleteEnrichmentItemTx(ctx context.Context, tx *sql.Tx, c EnrichmentCheckpoint, outcome string) error {
	return CompleteEnrichmentItemTxWithError(ctx, tx, c, outcome, "")
}

// CompleteEnrichmentItemTxWithError atomically records a durable enrichment
// item's terminal outcome together with sanitized error text and updated_at.
func CompleteEnrichmentItemTxWithError(ctx context.Context, tx *sql.Tx, c EnrichmentCheckpoint, outcome, errText string) error {
	if err := enrichmentWriteLock(ctx, tx); err != nil {
		return err
	}
	var outcomeCol string
	switch outcome {
	case "matched":
		outcomeCol = "succeeded"
	case "skipped":
		outcomeCol = "skipped"
	case "review":
		outcomeCol = "review"
	case "failed":
		outcomeCol = "failed"
	default:
		return ErrEnrichmentRunState
	}
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM enrichment_run_items WHERE id=? AND run_id=?`, c.ItemID, c.RunID).Scan(&status); err != nil {
		return err
	}
	if status == "completed" {
		return nil
	}
	if err := requireEnrichmentCheckpoint(ctx, tx, c); err != nil {
		return err
	}
	errText = SanitizeAndTruncateError(errText, DefaultDiagnosticErrorMaxRunes)
	res, err := tx.ExecContext(ctx, `UPDATE enrichment_run_items SET status='completed',outcome=?,error=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=? AND status<>'completed'`, outcome, errText, c.ItemID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE enrichment_runs SET processed=processed+1,`+outcomeCol+`=`+outcomeCol+`+1,current=NULL,waiting_until=NULL,wait_source='',updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, c.RunID)
	return err
}
func (s *Store) CompleteEnrichmentItem(ctx context.Context, c EnrichmentCheckpoint, outcome string) error {
	return s.CompleteEnrichmentItemWithError(ctx, c, outcome, "")
}
func (s *Store) CompleteEnrichmentItemWithError(ctx context.Context, c EnrichmentCheckpoint, outcome, errText string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = enrichmentWriteLock(ctx, tx); err != nil {
		return err
	}
	if err = CompleteEnrichmentItemTxWithError(ctx, tx, c, outcome, errText); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) DurableEnrichmentRun(ctx context.Context, id int64) (DurableEnrichmentRun, error) {
	var r DurableEnrichmentRun
	base, err := s.EnrichmentRun(ctx, id)
	if err != nil {
		return r, err
	}
	r.EnrichmentRun = base
	r.ErrorMessage = SanitizeAndTruncateError(r.ErrorMessage, DefaultDiagnosticErrorMaxRunes)
	err = s.db.QueryRowContext(ctx, `SELECT durable_version,epoch,pause_reason,wait_source,COALESCE(waiting_until,''),wait_total_ms,budget_baseline_ms,auto_resume_count,(SELECT count(*) FROM enrichment_run_items i WHERE i.run_id=enrichment_runs.id AND i.outcome='failed') FROM enrichment_runs WHERE id=?`, id).Scan(&r.Version, &r.Epoch, &r.PauseReason, &r.WaitSource, &r.WaitingUntil, &r.WaitTotalMS, &r.BudgetBaselineMS, &r.AutoResumeCount, &r.RecordedFailedCount)
	if err != nil {
		return r, err
	}
	r.DetailAvailable = r.Failed == 0 || r.RecordedFailedCount > 0
	return r, nil
}
func (s *Store) TransitionEnrichmentRun(ctx context.Context, id int64, action, reason string) error {
	return s.transitionEnrichmentRun(ctx, id, 0, action, reason, "")
}

// TransitionEnrichmentRunWithError transitions a durable enrichment run and
// persists a sanitized error_message when provided.
func (s *Store) TransitionEnrichmentRunWithError(ctx context.Context, id int64, action, reason, errMessage string) error {
	return s.transitionEnrichmentRun(ctx, id, 0, action, reason, errMessage)
}

// TransitionEnrichmentWorker rejects a stale worker before any state change.
func (s *Store) TransitionEnrichmentWorker(ctx context.Context, id, epoch int64, action, reason string) error {
	return s.TransitionEnrichmentWorkerWithError(ctx, id, epoch, action, reason, "")
}

// TransitionEnrichmentWorkerWithError rejects a stale worker before any state
// change and persists a sanitized error_message on failure, error pause, or
// completion with partial errors.
func (s *Store) TransitionEnrichmentWorkerWithError(ctx context.Context, id, epoch int64, action, reason, errMessage string) error {
	if action != "complete" && action != "pause" && action != "fail" {
		return ErrEnrichmentRunState
	}
	return s.transitionEnrichmentRun(ctx, id, epoch, action, reason, errMessage)
}
func (s *Store) transitionEnrichmentRun(ctx context.Context, id, epoch int64, action, reason, errMessage string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = enrichmentWriteLock(ctx, tx); err != nil {
		return err
	}
	if epoch != 0 {
		if err = requireEnrichmentEpoch(ctx, tx, id, epoch); err != nil {
			return err
		}
	}
	var status string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM enrichment_runs WHERE id=? AND durable_version=1`, id).Scan(&status); err != nil {
		return err
	}
	sanitizedErr := SanitizeAndTruncateError(errMessage, DefaultDiagnosticErrorMaxRunes)
	next := ""
	switch action {
	case "resume":
		if status != "paused" {
			return ErrEnrichmentRunState
		}
		var active int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM enrichment_runs WHERE id<>? AND status IN ('queued','running')`, id).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return ErrEnrichmentRunState
		}
		if _, err = tx.ExecContext(ctx, `UPDATE enrichment_run_items SET status='pending',claim_token=claim_token+1,rate_limit_count=0 WHERE run_id=? AND status<>'completed'`, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE enrichment_runs SET status='running',epoch=epoch+1,pause_reason='',error_message=NULL,budget_baseline_ms=wait_total_ms WHERE id=?`, id)
	case "auto_resume":
		// Automatic recovery re-validates the persisted state instead of
		// trusting the scheduler: a user pause/cancel that landed first wins.
		if status != "paused" {
			return ErrEnrichmentRunState
		}
		var pauseReason, waiting string
		var autoCount int
		if err = tx.QueryRowContext(ctx, `SELECT pause_reason,COALESCE(waiting_until,''),auto_resume_count FROM enrichment_runs WHERE id=?`, id).Scan(&pauseReason, &waiting, &autoCount); err != nil {
			return err
		}
		eligible := DurableEnrichmentRun{EnrichmentRun: EnrichmentRun{Status: status}, PauseReason: pauseReason, WaitingUntil: waiting, AutoResumeCount: autoCount}
		if !EnrichmentRunAutoResumeEligible(eligible) {
			return ErrEnrichmentRunState
		}
		var active int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM enrichment_runs WHERE id<>? AND status IN ('queued','running')`, id).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return ErrEnrichmentRunState
		}
		if _, err = tx.ExecContext(ctx, `UPDATE enrichment_run_items SET status='pending',claim_token=claim_token+1,rate_limit_count=0 WHERE run_id=? AND status<>'completed'`, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE enrichment_runs SET status='running',epoch=epoch+1,pause_reason='',error_message=NULL,budget_baseline_ms=wait_total_ms,auto_resume_count=auto_resume_count+1 WHERE id=?`, id)
	case "pause", "cancel", "fail":
		if status != "running" && !(action == "cancel" && status == "paused") {
			return ErrEnrichmentRunState
		}
		next = "paused"
		if action == "cancel" {
			next = "cancelled"
		}
		if action == "fail" {
			next = "failed"
			if sanitizedErr == "" {
				sanitizedErr = SanitizeAndTruncateError(reason, DefaultDiagnosticErrorMaxRunes)
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE enrichment_runs SET status=?,pause_reason=?,error_message=CASE WHEN ?<>'' THEN ? ELSE error_message END,finished_at=CASE WHEN ? IN ('failed','cancelled') THEN strftime('%Y-%m-%dT%H:%M:%fZ','now') ELSE NULL END WHERE id=?`, next, reason, sanitizedErr, sanitizedErr, next, id)
	case "complete":
		if status != "running" {
			return ErrEnrichmentRunState
		}
		var pending int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM enrichment_run_stages WHERE run_id=? AND prepared=0`, id).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			return ErrEnrichmentRunState
		}
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM enrichment_run_items WHERE run_id=? AND status<>'completed'`, id).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			return ErrEnrichmentRunState
		}
		if sanitizedErr == "" {
			sanitizedErr = SanitizeAndTruncateError(reason, DefaultDiagnosticErrorMaxRunes)
		}
		_, err = tx.ExecContext(ctx, `UPDATE enrichment_runs SET status='completed',error_message=NULLIF(?,''),finished_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),waiting_until=NULL,wait_source='' WHERE id=?`, sanitizedErr, id)
	default:
		return ErrEnrichmentRunState
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) RecoverDurableEnrichmentRuns(ctx context.Context) (int64, error) {
	// 与 RecoverDurableArtistRuns 同一规则：轮次已尽的限流等待任务标记为
	// rate_limit_exhausted，页面与后端对“是否自动继续”保持一致。
	r, err := s.db.ExecContext(ctx, `UPDATE enrichment_runs SET status='paused',pause_reason=CASE WHEN pause_reason='' AND waiting_until IS NOT NULL AND waiting_until<>'' AND auto_resume_count>=? THEN 'rate_limit_exhausted' WHEN pause_reason='' THEN 'server_restart' ELSE pause_reason END WHERE durable_version=1 AND status IN ('queued','running')`, MaxEnrichmentAutoResumeRounds)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// SaveEnrichmentRequest checkpoints a validated response under the active
// generation. Successful responses reset consecutive response limits.
// SaveEnrichmentRequest preserves the compatibility API for non-secret keys.
func (s *Store) SaveEnrichmentRequest(ctx context.Context, c EnrichmentCheckpoint, source, key, endpoint string, status int, body []byte) error {
	return s.SaveEnrichmentRequestChecked(ctx, c, source, key, endpoint, "", "", status, body)
}
func (s *Store) SaveEnrichmentRequestChecked(ctx context.Context, c EnrichmentCheckpoint, source, key, endpoint, inputKey, configKey string, status int, body []byte) error {
	if err := validateEnrichmentRequestURL(endpoint); err != nil {
		return err
	}
	if status < 100 || status > 599 {
		return ErrEnrichmentRunState
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = enrichmentWriteLock(ctx, tx); err != nil {
		return err
	}
	if err = requireEnrichmentEpoch(ctx, tx, c.RunID, c.Epoch); err != nil {
		return err
	}
	if c.ItemID != 0 {
		if err = requireEnrichmentCheckpoint(ctx, tx, c); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO enrichment_run_requests(run_id,source,request_key,request_url,input_key,config_key,status_code,body,checked_at) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id,source,request_key,request_url) DO UPDATE SET input_key=excluded.input_key,config_key=excluded.config_key,status_code=excluded.status_code,body=excluded.body,checked_at=excluded.checked_at`, c.RunID, source, key, endpoint, inputKey, configKey, status, body, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if c.ItemID != 0 {
		if _, err = tx.ExecContext(ctx, `UPDATE enrichment_run_items SET rate_limit_count=0 WHERE id=?`, c.ItemID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *Store) EnrichmentRequest(ctx context.Context, runID int64, source, key, endpoint string) (int, []byte, error) {
	return s.EnrichmentRequestChecked(ctx, runID, source, key, endpoint, "", "", 30)
}
func (s *Store) EnrichmentRequestChecked(ctx context.Context, runID int64, source, key, endpoint, inputKey, configKey string, cacheDays int) (int, []byte, error) {
	var status int
	var body []byte
	var checked string
	err := s.db.QueryRowContext(ctx, `SELECT status_code,body,checked_at FROM enrichment_run_requests WHERE run_id=? AND source=? AND request_key=? AND request_url=? AND input_key=? AND config_key=?`, runID, source, key, endpoint, inputKey, configKey).Scan(&status, &body, &checked)
	if err != nil {
		return 0, nil, err
	}
	at, err := time.Parse(time.RFC3339Nano, checked)
	if err != nil {
		return 0, nil, err
	}
	if !time.Now().Before(at.Add(time.Duration(cacheDays) * 24 * time.Hour)) {
		return 0, nil, sql.ErrNoRows
	}
	return status, body, nil
}
func (s *Store) RecordEnrichmentWait(ctx context.Context, c EnrichmentCheckpoint, source string, until time.Time, elapsed time.Duration, response bool) error {
	if elapsed < 0 {
		return ErrEnrichmentRunState
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = enrichmentWriteLock(ctx, tx); err != nil {
		return err
	}
	if err = requireEnrichmentCheckpoint(ctx, tx, c); err != nil {
		if !response {
			tx.Rollback()
			return s.RecordInterruptedEnrichmentWait(ctx, c.RunID, c.Epoch, elapsed)
		}
		return err
	}
	increment := 0
	if response {
		increment = 1
	}
	if _, err = tx.ExecContext(ctx, `UPDATE enrichment_run_items SET rate_limit_count=rate_limit_count+? WHERE id=?`, increment, c.ItemID); err != nil {
		return err
	}
	var previous, previousSource string
	var total, baseline int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(waiting_until,''),wait_source,wait_total_ms,budget_baseline_ms FROM enrichment_runs WHERE id=?`, c.RunID).Scan(&previous, &previousSource, &total, &baseline); err != nil {
		return err
	}
	if previous != "" {
		old, e := time.Parse(time.RFC3339Nano, previous)
		if e != nil {
			return e
		}
		if old.After(until) {
			until = old
			source = previousSource
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE enrichment_runs SET waiting_until=?,wait_source=?,wait_total_ms=wait_total_ms+? WHERE id=?`, until.UTC().Format(time.RFC3339Nano), source, elapsed.Milliseconds(), c.RunID); err != nil {
		return err
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT rate_limit_count FROM enrichment_run_items WHERE id=?`, c.ItemID).Scan(&count); err != nil {
		return err
	}
	reason := ""
	if count >= 3 {
		reason = "rate_limit_count"
	}
	if total+elapsed.Milliseconds()-baseline >= int64(30*time.Minute/time.Millisecond) {
		reason = "rate_limit_wait_budget"
	}
	if reason != "" {
		var autoCount int
		if err = tx.QueryRowContext(ctx, `SELECT auto_resume_count FROM enrichment_runs WHERE id=?`, c.RunID).Scan(&autoCount); err != nil {
			return err
		}
		if autoCount >= MaxEnrichmentAutoResumeRounds {
			// 自动恢复轮次用尽：标记为需人工处理，绝不无限自动重试。
			reason = "rate_limit_exhausted"
		}
		if _, err = tx.ExecContext(ctx, `UPDATE enrichment_runs SET status='paused',pause_reason=? WHERE id=?`, reason, c.RunID); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if reason != "" {
		return ErrEnrichmentWaitBudget
	}
	return nil
}

// ApplyEnrichmentItem commits the caller's SQLite side effect and its completed
// outcome together. A completed item never re-enters apply. Callbacks must use
// the supplied tx, not Store methods that open a second transaction.
func (s *Store) ApplyEnrichmentItem(ctx context.Context, c EnrichmentCheckpoint, outcome string, apply func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = enrichmentWriteLock(ctx, tx); err != nil {
		return err
	}
	var status string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM enrichment_run_items WHERE id=? AND run_id=?`, c.ItemID, c.RunID).Scan(&status); err != nil {
		return err
	}
	if status == "completed" {
		return nil
	}
	if err = requireEnrichmentCheckpoint(ctx, tx, c); err != nil {
		return err
	}
	if apply != nil {
		if err = apply(tx); err != nil {
			return err
		}
	}
	if err = CompleteEnrichmentItemTx(ctx, tx, c, outcome); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordInterruptedEnrichmentWait records actual elapsed after user pause or
// cancel, but never changes terminal state or grants a new budget. The epoch
// is retained until resume, so an older generation cannot charge its successor.
func (s *Store) RecordInterruptedEnrichmentWait(ctx context.Context, runID, epoch int64, elapsed time.Duration) error {
	if elapsed < 0 {
		return ErrEnrichmentRunState
	}
	result, err := s.db.ExecContext(ctx, `UPDATE enrichment_runs SET wait_total_ms=wait_total_ms+? WHERE id=? AND epoch=? AND durable_version=1 AND status IN ('paused','cancelled')`, elapsed.Milliseconds(), runID, epoch)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrEnrichmentRunState
	}
	return nil
}
func (s *Store) SetEnrichmentCurrent(ctx context.Context, runID, epoch int64, stage, current string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE enrichment_runs SET stage=?,current=NULLIF(?,''),updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=? AND epoch=? AND durable_version=1 AND status='running'`, stage, current, runID, epoch)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrEnrichmentRunState
	}
	return nil
}

// URLs in durable checkpoints must never persist credentials, even hashed.
func validateEnrichmentRequestURL(endpoint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	if parsed.User != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" {
		return ErrEnrichmentRunState
	}
	for key := range parsed.Query() {
		normalized := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
		if strings.Contains(normalized, "token") || strings.Contains(normalized, "secret") || strings.Contains(normalized, "password") || strings.Contains(normalized, "api_key") || normalized == "apikey" || normalized == "key" {
			return ErrEnrichmentRunState
		}
	}
	return nil
}

type enrichmentCheckpointContextKey struct{}

func WithEnrichmentCheckpoint(ctx context.Context, c EnrichmentCheckpoint) context.Context {
	return context.WithValue(ctx, enrichmentCheckpointContextKey{}, c)
}
func EnrichmentCheckpointFromContext(ctx context.Context) (EnrichmentCheckpoint, bool) {
	c, ok := ctx.Value(enrichmentCheckpointContextKey{}).(EnrichmentCheckpoint)
	return c, ok
}

// RecordEnrichmentEffectTx records an idempotent phase or final outcome in the
// SAME transaction as the underlying mutation. It never marks work complete.
func RecordEnrichmentEffectTx(ctx context.Context, tx *sql.Tx, name, outcome string) error {
	c, ok := EnrichmentCheckpointFromContext(ctx)
	if !ok {
		return nil
	}
	if err := requireEnrichmentCheckpoint(ctx, tx, c); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO enrichment_item_effects(item_id,name,outcome) VALUES(?,?,?) ON CONFLICT(item_id,name) DO UPDATE SET outcome=excluded.outcome`, c.ItemID, name, outcome)
	return err
}
func (s *Store) EnrichmentEffect(ctx context.Context, c EnrichmentCheckpoint, name string) (string, error) {
	var outcome string
	err := s.db.QueryRowContext(ctx, `SELECT outcome FROM enrichment_item_effects WHERE item_id=? AND name=?`, c.ItemID, name).Scan(&outcome)
	return outcome, err
}
func (s *Store) UnfinishedDurableEnrichmentRun(ctx context.Context) (DurableEnrichmentRun, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM enrichment_runs WHERE durable_version=1 AND status IN ('running','queued','paused') ORDER BY id DESC LIMIT 1`).Scan(&id)
	if err != nil {
		return DurableEnrichmentRun{}, err
	}
	return s.DurableEnrichmentRun(ctx, id)
}

// EnrichmentRunsAwaitingAutoResume lists paused rate-limit runs the automatic
// scheduler should arm a timer for, including runs recovered after a restart.
func (s *Store) EnrichmentRunsAwaitingAutoResume(ctx context.Context) ([]DurableEnrichmentRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM enrichment_runs WHERE durable_version=1 AND status='paused' AND waiting_until IS NOT NULL AND waiting_until<>'' AND pause_reason IN ('rate_limit_count','rate_limit_wait_budget','server_restart') AND auto_resume_count<? ORDER BY id`, MaxEnrichmentAutoResumeRounds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	var runs []DurableEnrichmentRun
	for _, id := range ids {
		run, e := s.DurableEnrichmentRun(ctx, id)
		if e != nil {
			return nil, e
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func (s *Store) CountEnrichmentRuns(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM enrichment_runs`).Scan(&count)
	return count, err
}

// ListDurableEnrichmentRuns returns paginated Bangumi enrichment run history
// ordered newest first, enriched with RecordedFailedCount, DetailAvailable,
// sanitized ErrorMessage, and full timestamps.
func (s *Store) ListDurableEnrichmentRuns(ctx context.Context, limit, offset int) ([]DurableEnrichmentRun, int, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	total, err := s.CountEnrichmentRuns(ctx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+enrichmentRunColumns+`,
			durable_version,epoch,pause_reason,wait_source,COALESCE(waiting_until,''),wait_total_ms,budget_baseline_ms,auto_resume_count,
			(SELECT count(*) FROM enrichment_run_items i WHERE i.run_id=enrichment_runs.id AND i.outcome='failed')
		FROM enrichment_runs
		ORDER BY id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	runs := make([]DurableEnrichmentRun, 0, limit)
	for rows.Next() {
		var r DurableEnrichmentRun
		var target sql.NullInt64
		var force int
		if scanErr := rows.Scan(
			&r.ID, &r.Status, &r.Scope, &target, &force, &r.Total, &r.Processed, &r.Succeeded, &r.Skipped, &r.Review, &r.Failed,
			&r.Current, &r.ErrorMessage, &r.Stage, &r.StageAlbums, &r.StageTracks, &r.StageWorks,
			&r.CreatedAt, &r.StartedAt, &r.UpdatedAt, &r.FinishedAt,
			&r.Version, &r.Epoch, &r.PauseReason, &r.WaitSource, &r.WaitingUntil, &r.WaitTotalMS, &r.BudgetBaselineMS, &r.AutoResumeCount,
			&r.RecordedFailedCount,
		); scanErr != nil {
			return nil, 0, scanErr
		}
		r.TargetID, r.Force = target.Int64, force != 0
		r.ErrorMessage = SanitizeAndTruncateError(r.ErrorMessage, DefaultDiagnosticErrorMaxRunes)
		r.DetailAvailable = r.Failed == 0 || r.RecordedFailedCount > 0
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return runs, total, nil
}

// ListEnrichmentRunFailedItems returns a paginated failure diagnostic slice for
// a single Bangumi enrichment run, including pre-migration detail availability,
// full-run reason summary, entity kind/title/parent metadata, and live resolved
// state per stage (albums/tracks/works/series).
func (s *Store) ListEnrichmentRunFailedItems(ctx context.Context, runID int64, limit, offset int) (RunFailedItemPage, error) {
	limit, offset = clampDiagnosticPage(limit, offset, 20)
	var page RunFailedItemPage
	page.RunID = runID
	page.Limit = limit
	page.Offset = offset
	page.Items = []RunFailedItem{}
	page.ReasonSummary = []DiagnosticReasonCount{}

	if err := s.db.QueryRowContext(ctx, `SELECT status, failed, COALESCE(error_message,'') FROM enrichment_runs WHERE id=?`, runID).Scan(&page.RunStatus, &page.RunFailedCount, &page.RunErrorMessage); err != nil {
		return RunFailedItemPage{}, err
	}
	page.RunErrorMessage = SanitizeAndTruncateError(page.RunErrorMessage, DefaultDiagnosticErrorMaxRunes)

	errRows, err := s.db.QueryContext(ctx, `SELECT error FROM enrichment_run_items WHERE run_id=? AND outcome='failed' ORDER BY id ASC`, runID)
	if err != nil {
		return RunFailedItemPage{}, err
	}
	var allErrors []string
	for errRows.Next() {
		var raw string
		if scanErr := errRows.Scan(&raw); scanErr != nil {
			errRows.Close()
			return RunFailedItemPage{}, scanErr
		}
		allErrors = append(allErrors, SanitizeAndTruncateError(raw, DefaultDiagnosticErrorMaxRunes))
	}
	if err := errRows.Err(); err != nil {
		errRows.Close()
		return RunFailedItemPage{}, err
	}
	errRows.Close()

	page.RecordedTotal = len(allErrors)
	page.Total = page.RecordedTotal
	page.DetailAvailable = page.RunFailedCount == 0 || page.RecordedTotal > 0
	page.ReasonSummary = SummarizeDiagnosticReasons(allErrors)
	if page.RecordedTotal == 0 || offset >= page.RecordedTotal {
		return page, nil
	}

	rows, err := s.db.QueryContext(ctx, `SELECT
			i.id,
			i.run_id,
			i.stage,
			i.object_id,
			CASE i.stage
				WHEN 'tracks' THEN COALESCE(tr.album_id, CASE WHEN json_valid(i.parameters_json) THEN COALESCE(CAST(json_extract(i.parameters_json, '$.Track.AlbumID') AS INTEGER), 0) ELSE 0 END, 0)
				ELSE 0
			END,
			CASE i.stage
				WHEN 'albums' THEN COALESCE(NULLIF(al.title, ''), CASE WHEN json_valid(i.parameters_json) THEN COALESCE(json_extract(i.parameters_json, '$.Album.Title'), '') ELSE '' END, '')
				WHEN 'tracks' THEN COALESCE(NULLIF(tr.title, ''), CASE WHEN json_valid(i.parameters_json) THEN COALESCE(json_extract(i.parameters_json, '$.Track.Title'), '') ELSE '' END, '')
				WHEN 'works' THEN COALESCE(NULLIF(w.title, ''), CASE WHEN json_valid(i.parameters_json) THEN COALESCE(json_extract(i.parameters_json, '$.Work.Title'), '') ELSE '' END, '')
				WHEN 'series' THEN '作品系列归组'
				ELSE ''
			END,
			CASE i.stage
				WHEN 'tracks' THEN COALESCE(NULLIF(tal.title, ''), CASE WHEN json_valid(i.parameters_json) THEN COALESCE(json_extract(i.parameters_json, '$.Track.AlbumTitle'), '') ELSE '' END, '')
				ELSE ''
			END,
			COALESCE(i.outcome, 'failed'),
			i.error,
			i.updated_at,
			CASE i.stage
				WHEN 'albums' THEN CASE WHEN al.id IS NULL
					OR EXISTS(SELECT 1 FROM album_works aw WHERE aw.album_id=al.id)
					OR EXISTS(SELECT 1 FROM album_external_profiles aep WHERE aep.album_id=al.id)
					THEN 1 ELSE 0 END
				WHEN 'tracks' THEN CASE WHEN tr.id IS NULL
					OR EXISTS(SELECT 1 FROM work_tracks wt WHERE wt.track_id=tr.id)
					OR EXISTS(SELECT 1 FROM album_works aw WHERE aw.album_id=tr.album_id)
					THEN 1 ELSE 0 END
				WHEN 'works' THEN CASE
					WHEN w.id IS NULL THEN 1
					WHEN json_valid(i.parameters_json) AND COALESCE(json_extract(i.parameters_json, '$.Work.BangumiExternalID'), '') <> '' THEN
						CASE WHEN (
								COALESCE(json_extract(i.parameters_json, '$.Work.Type'), '') <> ''
								AND w.type <> json_extract(i.parameters_json, '$.Work.Type')
							)
							OR EXISTS(
								SELECT 1 FROM work_external_profiles wep
								WHERE wep.work_id=w.id AND wep.source='bangumi'
								  AND (
									(i.updated_at <> '' AND wep.fetched_at > i.updated_at)
									OR (
										COALESCE(json_extract(i.parameters_json, '$.Work.BangumiProfileType'), '') <> ''
										AND COALESCE(wep.type, '') <> json_extract(i.parameters_json, '$.Work.BangumiProfileType')
									)
									OR (
										json_type(i.parameters_json, '$.Work.BangumiRaw') = 'object'
										AND json_valid(wep.raw_json)
										AND json(wep.raw_json) <> json(json_extract(i.parameters_json, '$.Work.BangumiRaw'))
									)
								  )
							)
						THEN 1 ELSE 0 END
					ELSE
						CASE WHEN EXISTS(SELECT 1 FROM work_external_profiles wep WHERE wep.work_id=w.id AND wep.source='bangumi')
							OR COALESCE(w.external_id, '') <> ''
						THEN 1 ELSE 0 END
				END
				ELSE 0
			END
		FROM enrichment_run_items i
		LEFT JOIN albums al ON i.stage='albums' AND al.id=i.object_id
		LEFT JOIN tracks tr ON i.stage='tracks' AND tr.id=i.object_id
		LEFT JOIN albums tal ON i.stage='tracks' AND tal.id=tr.album_id
		LEFT JOIN works w ON i.stage='works' AND w.id=i.object_id
		WHERE i.run_id=? AND i.outcome='failed'
		ORDER BY i.id ASC
		LIMIT ? OFFSET ?`, runID, limit, offset)
	if err != nil {
		return RunFailedItemPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var item RunFailedItem
		var resolved int
		if scanErr := rows.Scan(
			&item.ID, &item.RunID, &item.Stage, &item.EntityID, &item.ParentID,
			&item.Title, &item.Subtitle, &item.Outcome, &item.Error, &item.UpdatedAt, &resolved,
		); scanErr != nil {
			return RunFailedItemPage{}, scanErr
		}
		switch item.Stage {
		case "albums":
			item.EntityKind = "album"
		case "tracks":
			item.EntityKind = "track"
		case "works":
			item.EntityKind = "work"
		case "series":
			item.EntityKind = "series"
		default:
			item.EntityKind = item.Stage
		}
		item.Resolved = resolved != 0
		item.Error = SanitizeAndTruncateError(item.Error, DefaultDiagnosticErrorMaxRunes)
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return RunFailedItemPage{}, err
	}
	return page, nil
}
