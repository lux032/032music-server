package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDurableEnrichmentPreparationRecoveryAndForceItems(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	run, err := s.CreateDurableEnrichmentRun(ctx, "all", 0, true, []string{"albums", "tracks", "works", "series"})
	if err != nil {
		t.Fatal(err)
	}
	first := []EnrichmentItemInput{{ObjectID: 3, Parameters: json.RawMessage(`{"title":"third"}`)}, {ObjectID: 1, Parameters: json.RawMessage(`{"title":"first"}`)}}
	if err = s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "tracks", first); err != nil {
		t.Fatal(err)
	}
	// Re-preparation cannot replace the sequence with changed database sorting.
	if err = s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "tracks", []EnrichmentItemInput{{ObjectID: 99, Parameters: json.RawMessage(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	item, err := s.ClaimEnrichmentItem(ctx, run.ID, run.Epoch, "tracks")
	if err != nil || item.ObjectID != 3 {
		t.Fatal(item, err)
	}
	c := EnrichmentCheckpoint{RunID: run.ID, ItemID: item.ID, Epoch: run.Epoch, Token: item.Token}
	if err = s.CompleteEnrichmentItem(ctx, c, "matched"); err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteEnrichmentItem(ctx, c, "failed"); err != nil {
		t.Fatal(err)
	}
	next, err := s.ClaimEnrichmentItem(ctx, run.ID, run.Epoch, "tracks")
	if err != nil || next.ObjectID != 1 {
		t.Fatal(next, err)
	}
	old := EnrichmentCheckpoint{RunID: run.ID, ItemID: next.ID, Epoch: run.Epoch, Token: next.Token}
	if n, err := s.RecoverDurableEnrichmentRuns(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err = s.TransitionEnrichmentRun(ctx, run.ID, "resume", ""); err != nil {
		t.Fatal(err)
	}
	resumed, _ := s.DurableEnrichmentRun(ctx, run.ID)
	if !resumed.Force || resumed.ID != run.ID || resumed.Processed != 1 || resumed.Succeeded != 1 || resumed.Epoch == run.Epoch {
		t.Fatal(resumed)
	}
	if _, err = s.ClaimEnrichmentItem(ctx, run.ID, run.Epoch, "tracks"); !errors.Is(err, ErrEnrichmentRunState) {
		t.Fatal("old worker epoch accepted", err)
	}
	next, err = s.ClaimEnrichmentItem(ctx, run.ID, resumed.Epoch, "tracks")
	if err != nil || next.ObjectID != 1 {
		t.Fatal(next, err)
	}
	if err = s.CompleteEnrichmentItem(ctx, old, "failed"); !errors.Is(err, ErrEnrichmentRunState) {
		t.Fatal(err)
	}
	if err = s.CompleteEnrichmentItem(ctx, EnrichmentCheckpoint{run.ID, next.ID, resumed.Epoch, next.Token}, "skipped"); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"albums", "works", "series"} {
		if err = s.PrepareEnrichmentStage(ctx, run.ID, resumed.Epoch, stage, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.TransitionEnrichmentRun(ctx, run.ID, "complete", ""); err != nil {
		t.Fatal(err)
	}
	finished, _ := s.DurableEnrichmentRun(ctx, run.ID)
	if finished.Status != "completed" || finished.Processed != 2 || finished.Succeeded != 1 || finished.Skipped != 1 {
		t.Fatal(finished)
	}
}

func TestDurableEnrichmentAtomicPreparationAndCompletion(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	run, err := s.CreateDurableEnrichmentRun(ctx, "tracks", 0, true, []string{"tracks"})
	if err != nil {
		t.Fatal(err)
	}
	duplicate := []EnrichmentItemInput{{ObjectID: 1, Parameters: json.RawMessage(`{}`)}, {ObjectID: 1, Parameters: json.RawMessage(`{}`)}}
	if err = s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "tracks", duplicate); err == nil {
		t.Fatal("duplicate snapshot accepted")
	}
	prepared, err := s.EnrichmentStagePrepared(ctx, run.ID, "tracks")
	if err != nil || prepared {
		t.Fatal(prepared, err)
	}
	current, _ := s.DurableEnrichmentRun(ctx, run.ID)
	if current.Total != 0 {
		t.Fatal("partial prepare", current)
	}
	if err = s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "tracks", duplicate[:1]); err != nil {
		t.Fatal(err)
	}
	item, err := s.ClaimEnrichmentItem(ctx, run.ID, run.Epoch, "tracks")
	if err != nil {
		t.Fatal(err)
	}
	c := EnrichmentCheckpoint{run.ID, item.ID, run.Epoch, item.Token}
	if _, err = s.db.ExecContext(ctx, `CREATE TABLE durable_side_effect(value INTEGER NOT NULL) STRICT; CREATE TRIGGER fail_enrichment_count BEFORE UPDATE OF processed ON enrichment_runs BEGIN SELECT RAISE(ABORT,'checkpoint failed'); END`); err != nil {
		t.Fatal(err)
	}
	writes := 0
	apply := func(tx *sql.Tx) error {
		writes++
		_, err := tx.ExecContext(ctx, `INSERT INTO durable_side_effect(value) VALUES(1)`)
		return err
	}
	if err = s.ApplyEnrichmentItem(ctx, c, "matched", apply); err == nil {
		t.Fatal("missing injected error")
	}
	var count int
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM durable_side_effect`).Scan(&count); err != nil || count != 0 {
		t.Fatal("side effect escaped failed completion", count, err)
	}
	if _, err = s.db.ExecContext(ctx, `DROP TRIGGER fail_enrichment_count`); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyEnrichmentItem(ctx, c, "matched", apply); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyEnrichmentItem(ctx, c, "matched", apply); err != nil {
		t.Fatal(err)
	}
	if writes != 2 {
		t.Fatal("completed item reexecuted callback", writes)
	}
}

func TestDurableEnrichmentWaitBudgetAndRequestCheckpoint(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	run, err := s.CreateDurableEnrichmentRun(ctx, "works", 0, true, []string{"works"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "works", []EnrichmentItemInput{{ObjectID: 1, Parameters: json.RawMessage(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	item, err := s.ClaimEnrichmentItem(ctx, run.ID, run.Epoch, "works")
	if err != nil {
		t.Fatal(err)
	}
	c := EnrichmentCheckpoint{run.ID, item.ID, run.Epoch, item.Token}
	deadline := time.Now().Add(time.Hour)
	if err = s.RecordEnrichmentWait(ctx, c, "bangumi", deadline, time.Minute, true); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveEnrichmentRequest(ctx, c, "bangumi", "subject:1", "https://example.test/1", 200, []byte(`{"id":1}`)); err != nil {
		t.Fatal(err)
	}
	var responses int
	if err = s.db.QueryRowContext(ctx, `SELECT rate_limit_count FROM enrichment_run_items WHERE id=?`, item.ID).Scan(&responses); err != nil || responses != 0 {
		t.Fatal(responses, err)
	}
	status, body, err := s.EnrichmentRequest(ctx, run.ID, "bangumi", "subject:1", "https://example.test/1")
	if err != nil || status != 200 || string(body) != `{"id":1}` {
		t.Fatal(status, string(body), err)
	}
	for i := 0; i < 3; i++ {
		err = s.RecordEnrichmentWait(ctx, c, "bangumi", deadline, time.Minute, true)
		if i < 2 && err != nil || i == 2 && !errors.Is(err, ErrEnrichmentWaitBudget) {
			t.Fatal(i, err)
		}
	}
	paused, _ := s.DurableEnrichmentRun(ctx, run.ID)
	if paused.Status != "paused" || paused.WaitTotalMS != 240000 {
		t.Fatal(paused)
	}
	if err = s.TransitionEnrichmentRun(ctx, run.ID, "resume", ""); err != nil {
		t.Fatal(err)
	}
	resumed, _ := s.DurableEnrichmentRun(ctx, run.ID)
	if resumed.BudgetBaselineMS != 240000 || resumed.WaitingUntil != deadline.UTC().Format(time.RFC3339Nano) {
		t.Fatal(resumed)
	}
	item, err = s.ClaimEnrichmentItem(ctx, run.ID, resumed.Epoch, "works")
	if err != nil {
		t.Fatal(err)
	}
	c = EnrichmentCheckpoint{run.ID, item.ID, resumed.Epoch, item.Token}
	if err = s.RecordEnrichmentWait(ctx, c, "bangumi", deadline, 30*time.Minute, false); !errors.Is(err, ErrEnrichmentWaitBudget) {
		t.Fatal(err)
	}
	if err = s.TransitionEnrichmentRun(ctx, run.ID, "cancel", "manual"); err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionEnrichmentRun(ctx, run.ID, "resume", ""); !errors.Is(err, ErrEnrichmentRunState) {
		t.Fatal(err)
	}
}

func TestMigration038RunnerForeignKeysAndLegacyRows(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	legacy, err := s.CreateEnrichmentRun(ctx, "tracks", 0, true, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishEnrichmentRun(ctx, legacy.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	row, err := s.DurableEnrichmentRun(ctx, legacy.ID)
	if err != nil || row.Version != 0 || !row.Force || row.Status != "completed" || row.AutoResumeCount != 0 {
		t.Fatal(row, err)
	}
	for _, index := range []string{"idx_enrichment_runs_status", "idx_enrichment_items_pending"} {
		var count int
		if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?`, index).Scan(&count); err != nil || count != 1 {
			t.Fatal(index, count, err)
		}
	}
	rows, err := s.db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign key violation")
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO enrichment_run_items(run_id,stage,object_id,parameters_json) VALUES(999999,'tracks',1,'{}')`); err == nil {
		t.Fatal("run FK not enforced")
	}
}

// 限流预算耗尽后自动恢复：auto_resume 增加轮次计数；轮次用尽后进入
// rate_limit_exhausted，不再允许自动恢复，但手动继续始终可用。
func TestDurableEnrichmentAutoResumeRoundsAndExhausted(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	run, err := s.CreateDurableEnrichmentRun(ctx, "works", 0, true, []string{"works"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "works", []EnrichmentItemInput{{ObjectID: 1, Parameters: json.RawMessage(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Hour).UTC()
	claim := func() EnrichmentCheckpoint {
		t.Helper()
		current, err := s.DurableEnrichmentRun(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		item, err := s.ClaimEnrichmentItem(ctx, run.ID, current.Epoch, "works")
		if err != nil {
			t.Fatal(err)
		}
		return EnrichmentCheckpoint{run.ID, item.ID, current.Epoch, item.Token}
	}
	pauseOnce := func(c EnrichmentCheckpoint) {
		t.Helper()
		for {
			err = s.RecordEnrichmentWait(ctx, c, "bangumi", deadline, time.Minute, true)
			if errors.Is(err, ErrEnrichmentWaitBudget) {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	c := claim()
	pauseOnce(c)
	paused, _ := s.DurableEnrichmentRun(ctx, run.ID)
	if paused.Status != "paused" || paused.PauseReason != "rate_limit_count" || !EnrichmentRunAutoResumeEligible(paused) {
		t.Fatal(paused)
	}
	for round := 1; round <= MaxEnrichmentAutoResumeRounds; round++ {
		if err = s.TransitionEnrichmentRun(ctx, run.ID, "auto_resume", ""); err != nil {
			t.Fatal(round, err)
		}
		resumed, _ := s.DurableEnrichmentRun(ctx, run.ID)
		if resumed.Status != "running" || resumed.AutoResumeCount != round {
			t.Fatal(round, resumed)
		}
		c = claim()
		pauseOnce(c)
	}
	paused, _ = s.DurableEnrichmentRun(ctx, run.ID)
	if paused.Status != "paused" || paused.PauseReason != "rate_limit_exhausted" || EnrichmentRunAutoResumeEligible(paused) {
		t.Fatal(paused)
	}
	if err = s.TransitionEnrichmentRun(ctx, run.ID, "auto_resume", ""); !errors.Is(err, ErrEnrichmentRunState) {
		t.Fatal("exhausted run must not auto resume", err)
	}
	if err = s.TransitionEnrichmentRun(ctx, run.ID, "resume", ""); err != nil {
		t.Fatal("manual resume stays available after exhaustion", err)
	}
	// 扫描过滤：手动暂停（即使有 waiting_until）与轮次用尽都不被拾起。
	if err = s.TransitionEnrichmentRun(ctx, run.ID, "pause", "manual"); err != nil {
		t.Fatal(err)
	}
	runs, err := s.EnrichmentRunsAwaitingAutoResume(ctx)
	if err != nil || len(runs) != 0 {
		t.Fatal(runs, err)
	}
	// Recover 不覆盖已有暂停原因。
	if _, err = s.db.ExecContext(ctx, `UPDATE enrichment_runs SET status='running' WHERE id=?`, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RecoverDurableEnrichmentRuns(ctx); err != nil {
		t.Fatal(err)
	}
	recovered, _ := s.DurableEnrichmentRun(ctx, run.ID)
	if recovered.PauseReason != "manual" {
		t.Fatal("recover must not overwrite an existing pause reason", recovered.PauseReason)
	}
}

// M-1 回归（增强侧镜像）：轮次已尽的限流等待任务经 Recover 后标记
// rate_limit_exhausted，不再被扫描选中；轮次未尽仍为 server_restart。
func TestDurableEnrichmentRecoverMarksExhaustedWaitingRun(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	run, err := s.CreateDurableEnrichmentRun(ctx, "works", 0, true, []string{"works"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "works", []EnrichmentItemInput{{ObjectID: 1, Parameters: json.RawMessage(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	item, err := s.ClaimEnrichmentItem(ctx, run.ID, run.Epoch, "works")
	if err != nil {
		t.Fatal(err)
	}
	c := EnrichmentCheckpoint{run.ID, item.ID, run.Epoch, item.Token}
	deadline := time.Now().Add(time.Hour).UTC()
	if err = s.RecordEnrichmentWait(ctx, c, "bangumi", deadline, 0, true); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE enrichment_runs SET auto_resume_count=? WHERE id=?`, MaxEnrichmentAutoResumeRounds, run.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RecoverDurableEnrichmentRuns(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	r, _ := s.DurableEnrichmentRun(ctx, run.ID)
	if r.Status != "paused" || r.PauseReason != "rate_limit_exhausted" || EnrichmentRunAutoResumeEligible(r) {
		t.Fatal(r)
	}
	runs, err := s.EnrichmentRunsAwaitingAutoResume(ctx)
	if err != nil || len(runs) != 0 {
		t.Fatal("exhausted run must not be picked by the auto-resume scan", runs, err)
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE enrichment_runs SET status='running',pause_reason='',auto_resume_count=1 WHERE id=?`, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RecoverDurableEnrichmentRuns(ctx); err != nil {
		t.Fatal(err)
	}
	r, _ = s.DurableEnrichmentRun(ctx, run.ID)
	if r.PauseReason != "server_restart" || !EnrichmentRunAutoResumeEligible(r) {
		t.Fatal(r)
	}
}

func TestDurableEnrichmentRunHistoryErrorPersistenceAndFailedItems(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	albumID, trackID, workID, _ := seedEnrichmentEntities(t, s, ctx)

	// 1. Legacy run with failed=3 and 0 persisted items -> DetailAvailable=false.
	legacyRes, err := s.db.ExecContext(ctx, `INSERT INTO enrichment_runs(status,scope,total,processed,failed,durable_version,error_message,finished_at) VALUES('completed','all',3,3,3,0,'Authorization: Bearer legacy-enr-secret','2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	legacyID, _ := legacyRes.LastInsertId()

	// 2. Durable run with albums, tracks, works, series failures.
	run, err := s.CreateDurableEnrichmentRun(ctx, "all", 0, true, []string{"albums", "tracks", "works", "series"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionEnrichmentWorkerWithError(ctx, run.ID, run.Epoch, "pause", "storage_or_runtime_error", "sqlite locked api_key=enr-pause-secret"); err != nil {
		t.Fatal(err)
	}
	paused, err := s.DurableEnrichmentRun(ctx, run.ID)
	if err != nil || paused.Status != "paused" || strings.Contains(paused.ErrorMessage, "enr-pause-secret") || !strings.Contains(paused.ErrorMessage, "[REDACTED]") {
		t.Fatalf("paused enrichment run = (%+v, %v)", paused, err)
	}
	if err := s.TransitionEnrichmentRun(ctx, run.ID, "resume", ""); err != nil {
		t.Fatal(err)
	}
	run, err = s.DurableEnrichmentRun(ctx, run.ID)
	if err != nil || run.ErrorMessage != "" {
		t.Fatalf("resumed enrichment run = (%+v, %v)", run, err)
	}

	// Prepare and fail 1 item in each stage.
	if err := s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "albums", []EnrichmentItemInput{{ObjectID: albumID, Parameters: json.RawMessage(`{"Album":{"Title":"AlbumSnap"}}`)}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "tracks", []EnrichmentItemInput{{ObjectID: trackID, Parameters: json.RawMessage(`{"Track":{"Title":"TrackSnap","AlbumTitle":"AlbSnap"}}`)}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "works", []EnrichmentItemInput{{ObjectID: workID, Parameters: json.RawMessage(`{"Work":{"Title":"WorkSnap"}}`)}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "series", []EnrichmentItemInput{{ObjectID: 0, Parameters: json.RawMessage(`{}`)}}); err != nil {
		t.Fatal(err)
	}

	failStage := func(stage, errText string) {
		it, err := s.ClaimEnrichmentItem(ctx, run.ID, run.Epoch, stage)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CompleteEnrichmentItemWithError(ctx, EnrichmentCheckpoint{RunID: run.ID, ItemID: it.ID, Epoch: run.Epoch, Token: it.Token}, "failed", errText); err != nil {
			t.Fatal(err)
		}
	}
	failStage("albums", `Get "https://api.bgm.tv/v0/search?access_token=bgm-secret-1": context deadline exceeded after 10s`)
	failStage("tracks", "Bangumi HTTP 429 Too Many Requests")
	failStage("works", "Bangumi HTTP 503 Service Unavailable")
	failStage("series", "Bangumi HTTP 500 Internal Server Error")

	if err := s.TransitionEnrichmentWorkerWithError(ctx, run.ID, run.Epoch, "fail", "consecutive_failures", "连续五次来源失败，任务已结束：Bangumi HTTP 500 access_token=bgm-abort-secret"); err != nil {
		t.Fatal(err)
	}

	// Resolve album & work after run -> albums item and tracks item (via album_works!) and works item (via work_external_profiles) become Resolved=true!
	if err := s.AddWorkAlbum(ctx, workID, albumID, "op"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE works SET external_id='bgm-123' WHERE id=?`, workID); err != nil {
		t.Fatal(err)
	}

	runs, total, err := s.ListDurableEnrichmentRuns(ctx, 10, 0)
	if err != nil || total != 2 || len(runs) != 2 {
		t.Fatalf("ListDurableEnrichmentRuns = (%+v, %d, %v)", runs, total, err)
	}
	if runs[0].ID != run.ID || runs[0].RecordedFailedCount != 4 || !runs[0].DetailAvailable || strings.Contains(runs[0].ErrorMessage, "bgm-abort-secret") || !strings.Contains(runs[0].ErrorMessage, "连续五次来源失败") {
		t.Fatalf("runs[0] = %+v", runs[0])
	}
	if runs[1].ID != legacyID || runs[1].DetailAvailable || runs[1].RecordedFailedCount != 0 || strings.Contains(runs[1].ErrorMessage, "legacy-enr-secret") {
		t.Fatalf("runs[1] = %+v", runs[1])
	}

	// Paginate failed items (limit=2).
	p1, err := s.ListEnrichmentRunFailedItems(ctx, run.ID, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !p1.DetailAvailable || p1.Total != 4 || p1.RecordedTotal != 4 || p1.RunFailedCount != 4 || len(p1.Items) != 2 {
		t.Fatalf("p1 = %+v", p1)
	}
	p2, err := s.ListEnrichmentRunFailedItems(ctx, run.ID, 2, 2)
	if err != nil || len(p2.Items) != 2 {
		t.Fatalf("p2 = (%+v, %v)", p2, err)
	}
	all := append(p1.Items, p2.Items...)
	if all[0].EntityKind != "album" || all[0].EntityID != albumID || !all[0].Resolved || strings.Contains(all[0].Error, "bgm-secret-1") || all[0].UpdatedAt == "" {
		t.Fatalf("album failed item = %+v", all[0])
	}
	if all[1].EntityKind != "track" || all[1].EntityID != trackID || all[1].ParentID != albumID || !all[1].Resolved || all[1].UpdatedAt == "" {
		t.Fatalf("track failed item = %+v", all[1])
	}
	if all[2].EntityKind != "work" || all[2].EntityID != workID || !all[2].Resolved {
		t.Fatalf("work failed item = %+v", all[2])
	}
	if all[3].EntityKind != "series" || all[3].Title != "作品系列归组" || all[3].Resolved {
		t.Fatalf("series failed item = %+v", all[3])
	}
	if _, err := s.ListEnrichmentRunFailedItems(ctx, 999999, 20, 0); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing run err = %v", err)
	}
}

func TestEnrichmentRunFailedWorkTypeCorrectionNotFalselyResolved(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)

	// Work 1: already bound to Bangumi, enqueued for type correction (BangumiExternalID != "").
	wBound, err := s.CreateWork(ctx, WorkInput{Title: "AlreadyBoundAnime", Type: "anime"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO work_external_profiles(work_id,source,external_id,title,type,raw_json,fetched_at) VALUES(?,'bangumi','555','AlreadyBoundAnime','anime','{"type":2}','2026-01-01T00:00:00.000Z')`, wBound.ID); err != nil {
		t.Fatal(err)
	}

	// Work 2: unmatched work (BangumiExternalID == "").
	wUnmatched, err := s.CreateWork(ctx, WorkInput{Title: "UnmatchedAnime", Type: "anime"})
	if err != nil {
		t.Fatal(err)
	}

	run, err := s.CreateDurableEnrichmentRun(ctx, "works", 0, true, []string{"works"})
	if err != nil {
		t.Fatal(err)
	}
	boundParams, _ := json.Marshal(struct {
		Work WorkEnrichmentTarget
	}{
		Work: WorkEnrichmentTarget{
			ID:                 wBound.ID,
			Title:              wBound.Title,
			Type:               "anime",
			BangumiExternalID:  "555",
			BangumiProfileType: "anime",
			BangumiRaw:         json.RawMessage(`{"type":2}`),
		},
	})
	unmatchedParams, _ := json.Marshal(struct {
		Work WorkEnrichmentTarget
	}{
		Work: WorkEnrichmentTarget{
			ID:    wUnmatched.ID,
			Title: wUnmatched.Title,
			Type:  "anime",
		},
	})
	if err := s.PrepareEnrichmentStage(ctx, run.ID, run.Epoch, "works", []EnrichmentItemInput{
		{ObjectID: wBound.ID, Parameters: boundParams},
		{ObjectID: wUnmatched.ID, Parameters: unmatchedParams},
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		it, err := s.ClaimEnrichmentItem(ctx, run.ID, run.Epoch, "works")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CompleteEnrichmentItemWithError(ctx, EnrichmentCheckpoint{RunID: run.ID, ItemID: it.ID, Epoch: run.Epoch, Token: it.Token}, "failed", "Bangumi HTTP 503 Service Unavailable"); err != nil {
			t.Fatal(err)
		}
	}

	// Immediately after failure: NEITHER wBound (already had Bangumi profile!) NOR wUnmatched is resolved!
	page, err := s.ListEnrichmentRunFailedItems(ctx, run.ID, 20, 0)
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("page = (%+v, %v)", page, err)
	}
	if page.Items[0].EntityID != wBound.ID || page.Items[0].Resolved {
		t.Fatalf("already-bound type-correction failure must NOT be falsely marked resolved: %+v", page.Items[0])
	}
	if page.Items[1].EntityID != wUnmatched.ID || page.Items[1].Resolved {
		t.Fatalf("unmatched work failure must not be resolved yet: %+v", page.Items[1])
	}

	// Resolution path A: works.type corrected -> Resolved=true!
	if _, err := s.db.ExecContext(ctx, `UPDATE works SET type='movie' WHERE id=?`, wBound.ID); err != nil {
		t.Fatal(err)
	}
	page, err = s.ListEnrichmentRunFailedItems(ctx, run.ID, 20, 0)
	if err != nil || !page.Items[0].Resolved {
		t.Fatalf("type-corrected work should be resolved: %+v err=%v", page.Items[0], err)
	}

	// Reset type -> unresolved again; Resolution path B: raw_json detail fetched -> Resolved=true!
	if _, err := s.db.ExecContext(ctx, `UPDATE works SET type='anime' WHERE id=?`, wBound.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateBangumiWorkProfileRaw(ctx, wBound.ID, json.RawMessage(`{"type":2,"platform":"TV"}`)); err != nil {
		t.Fatal(err)
	}
	page, err = s.ListEnrichmentRunFailedItems(ctx, run.ID, 20, 0)
	if err != nil || !page.Items[0].Resolved {
		t.Fatalf("raw_json updated work should be resolved: %+v err=%v", page.Items[0], err)
	}

	// Reset raw_json -> unresolved again; Resolution path C: profile re-fetched after item updated_at -> Resolved=true!
	if _, err := s.db.ExecContext(ctx, `UPDATE work_external_profiles SET raw_json='{"type":2}', fetched_at='2099-01-01T00:00:00.000Z' WHERE work_id=?`, wBound.ID); err != nil {
		t.Fatal(err)
	}
	page, err = s.ListEnrichmentRunFailedItems(ctx, run.ID, 20, 0)
	if err != nil || !page.Items[0].Resolved {
		t.Fatalf("re-fetched profile work should be resolved: %+v err=%v", page.Items[0], err)
	}

	// Unmatched work resolves once a Bangumi profile is attached.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO work_external_profiles(work_id,source,external_id,title,type,raw_json,fetched_at) VALUES(?,'bangumi','777','UnmatchedAnime','anime','{}','2026-01-01T00:00:00.000Z')`, wUnmatched.ID); err != nil {
		t.Fatal(err)
	}
	page, err = s.ListEnrichmentRunFailedItems(ctx, run.ID, 20, 0)
	if err != nil || !page.Items[1].Resolved {
		t.Fatalf("newly matched work should be resolved: %+v err=%v", page.Items[1], err)
	}
}
