package storage

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
)

func durableArtistFixture(t *testing.T) (*Store, int64, int64) {
	t.Helper()
	s, ctx := openEnrichmentTestStore(t)
	_, _, _, artist := seedEnrichmentEntities(t, s, ctx)
	input, err := s.ArtistForMatching(ctx, artist)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.CreateDurableArtistRun(ctx, []ArtistRunItemInput{{Artist: input}, {Artist: ArtistMatchInput{ID: 999999, Name: "Deleted"}}})
	if err != nil {
		t.Fatal(err)
	}
	return s, run, artist
}
func TestDurableArtistItemsRecoveryAndIdempotentCounters(t *testing.T) {
	s, run, artist := durableArtistFixture(t)
	ctx := t.Context()
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil || item.ObjectID != artist {
		t.Fatal(item, err)
	}
	c := ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	if err = s.ReplaceArtistCandidates(ctx, artist, []ArtistCandidate{{Source: "musicbrainz", ExternalID: "safe", DisplayName: "Artist", Score: 100}}); err != nil {
		t.Fatal(err)
	}
	if bound, err := s.AutoBindArtistRunCandidate(ctx, artist, ExternalArtistProfile{Source: "musicbrainz", ExternalID: "safe", DisplayName: "Artist"}, c); err != nil || !bound {
		t.Fatal(bound, err)
	}
	// Crash after identity commit but before item completion: matched fact survives.
	n, err := s.RecoverDurableArtistRuns(ctx)
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	legacyClosed, err := s.FailRunningArtistMatchRuns(ctx, "legacy interruption")
	if err != nil || legacyClosed != 0 {
		t.Fatal(legacyClosed, err)
	}
	r, err := s.DurableArtistRun(ctx, run)
	if err != nil || r.Status != "paused" || r.Processed != 0 {
		t.Fatal(r, err)
	}
	if _, err = s.ClaimArtistRunItem(ctx, run); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
	if err = s.TransitionArtistRun(ctx, run, "resume", ""); err != nil {
		t.Fatal(err)
	}
	item, err = s.ClaimArtistRunItem(ctx, run)
	if err != nil || !item.MatchedFact || item.ID != c.ItemID {
		t.Fatal(item, err)
	}
	c.ClaimToken = item.ClaimToken
	if err = s.CompleteArtistRunItem(ctx, c, "skipped"); err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteArtistRunItem(ctx, c, "failed"); err != nil {
		t.Fatal(err)
	}
	next, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil || next.ObjectID != 999999 {
		t.Fatal(next, err)
	}
	if err = s.CompleteArtistRunItem(ctx, ArtistRunCheckpoint{RunID: run, ItemID: next.ID, ClaimToken: next.ClaimToken}, "skipped"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimArtistRunItem(ctx, run); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if err = s.TransitionArtistRun(ctx, run, "complete", ""); err != nil {
		t.Fatal(err)
	}
	r, err = s.DurableArtistRun(ctx, run)
	if err != nil || r.Status != "completed" || r.Processed != 2 || r.Matched != 1 || r.Skipped != 1 {
		t.Fatal(r, err)
	}
}
func TestDurableArtistWaitBudgetResumeAndCancel(t *testing.T) {
	s, run, _ := durableArtistFixture(t)
	ctx := t.Context()
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	c := ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	deadline := time.Now().Add(time.Hour)
	for i := 0; i < 2; i++ {
		if err = s.RecordArtistRunWait(ctx, c, "lastfm", deadline, time.Minute, true); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.RecordArtistRunWait(ctx, c, "lastfm", deadline.Add(time.Minute), time.Minute, false); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordArtistRunWait(ctx, c, "lastfm", deadline, time.Minute, true); !errors.Is(err, ErrArtistWaitBudget) {
		t.Fatal(err)
	}
	r, err := s.DurableArtistRun(ctx, run)
	if err != nil || r.Status != "paused" || r.PauseReason != "rate_limit_count" || r.WaitTotalMS != int64((4*time.Minute)/time.Millisecond) {
		t.Fatal(r, err)
	}
	if err = s.TransitionArtistRun(ctx, run, "resume", ""); err != nil {
		t.Fatal(err)
	}
	r, err = s.DurableArtistRun(ctx, run)
	if err != nil || r.BudgetBaselineMS != r.WaitTotalMS || r.WaitingUntil != deadline.Add(time.Minute).UTC().Format(time.RFC3339Nano) {
		t.Fatal(r, err)
	}
	item, err = s.ClaimArtistRunItem(ctx, run)
	if err != nil || item.RateLimitCount != 0 {
		t.Fatal(item, err)
	}
	c.ClaimToken = item.ClaimToken
	if err = s.RecordArtistRunWait(ctx, c, "lastfm", deadline, 30*time.Minute, false); !errors.Is(err, ErrArtistWaitBudget) {
		t.Fatal(err)
	}
	r, _ = s.DurableArtistRun(ctx, run)
	if r.Status != "paused" || r.PauseReason != "rate_limit_wait_budget" || r.WaitTotalMS != int64((34*time.Minute)/time.Millisecond) {
		t.Fatal(r)
	}
	if err = s.TransitionArtistRun(ctx, run, "cancel", "manual"); err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionArtistRun(ctx, run, "resume", ""); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
	if err = s.RecordArtistRunWait(ctx, c, "lastfm", deadline, time.Minute, true); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
}
func TestDurableArtistSourceCheckpointAndBindingRollback(t *testing.T) {
	s, run, artist := durableArtistFixture(t)
	ctx := t.Context()
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	c := ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	input, _ := s.ArtistForMatching(ctx, artist)
	setting, _ := s.MetadataSourceSetting(ctx, "musicbrainz")
	v := ArtistSourceSnapshot{Candidates: []ArtistCandidate{{Source: "musicbrainz", ExternalID: "safe", DisplayName: "Artist", Score: 100}}}
	if _, err = s.db.ExecContext(ctx, `CREATE TRIGGER fail_item_source BEFORE INSERT ON artist_match_item_sources BEGIN SELECT RAISE(ABORT,'source checkpoint failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveArtistRunSourceCheck(ctx, input, setting, v, c); err == nil {
		t.Fatal("missing checkpoint error")
	}
	candidates, _ := s.ArtistCandidates(ctx, artist)
	if len(candidates) != 0 {
		t.Fatal("candidate escaped source checkpoint rollback")
	}
	if _, err = s.db.ExecContext(ctx, `DROP TRIGGER fail_item_source`); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveArtistRunSourceCheck(ctx, input, setting, v, c); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM artist_match_item_sources WHERE item_id=?`, item.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if _, err = s.db.ExecContext(ctx, `CREATE TRIGGER fail_matched_fact BEFORE UPDATE OF matched_fact ON artist_match_run_items BEGIN SELECT RAISE(ABORT,'matched fact failed'); END`); err != nil {
		t.Fatal(err)
	}
	if bound, err := s.AutoBindArtistRunCandidate(ctx, artist, ExternalArtistProfile{Source: "musicbrainz", ExternalID: "safe", DisplayName: "Artist"}, c); err == nil || bound {
		t.Fatal(bound, err)
	}
	if _, err = s.ArtistExternalID(ctx, artist, "musicbrainz"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("profile escaped rollback", err)
	}
	if err = s.TransitionArtistRun(ctx, run, "pause", "manual"); err != nil {
		t.Fatal(err)
	}
	if err = s.SaveArtistRunSourceCheck(ctx, input, setting, v, c); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
}
func TestDurableArtistRunAtomicCreateConflictAndLegacyRecovery(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	_, _, _, artist := seedEnrichmentEntities(t, s, ctx)
	input, _ := s.ArtistForMatching(ctx, artist)
	if _, err := s.CreateDurableArtistRun(ctx, []ArtistRunItemInput{{Artist: input}, {Artist: input}}); err == nil {
		t.Fatal("duplicate item accepted")
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM artist_match_runs`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	legacy, err := s.CreateArtistMatchRun(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateDurableArtistRun(ctx, []ArtistRunItemInput{{Artist: input}}); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
	if _, err = s.RecoverDurableArtistRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := s.FailRunningArtistMatchRuns(ctx, "legacy cannot resume precisely"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	r, err := s.DurableArtistRun(ctx, legacy)
	if err != nil || r.DurableVersion != 0 || r.Status != "failed" {
		t.Fatal(r, err)
	}
}

func TestDurableArtistStaleClaimCannotWriteAfterResume(t *testing.T) {
	s, run, artist := durableArtistFixture(t)
	ctx := t.Context()
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	old := ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	if err = s.TransitionArtistRun(ctx, run, "pause", "manual"); err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionArtistRun(ctx, run, "resume", ""); err != nil {
		t.Fatal(err)
	}
	next, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil || next.ID != item.ID || next.ClaimToken == item.ClaimToken {
		t.Fatal(next, err)
	}
	input, _ := s.ArtistForMatching(ctx, artist)
	setting, _ := s.MetadataSourceSetting(ctx, "musicbrainz")
	if err = s.SaveArtistRunSourceCheck(ctx, input, setting, ArtistSourceSnapshot{}, old); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
	if err = s.CompleteArtistRunItem(ctx, old, "skipped"); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
	if err = s.RecordArtistRunWait(ctx, old, "musicbrainz", time.Now(), time.Second, true); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
}

func TestMigration037PreservesLegacyRowsAndForeignKeys(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	if _, err := s.db.ExecContext(ctx, `DROP TABLE artist_match_item_sources; DROP TABLE artist_match_run_items; DROP TABLE artist_match_runs; CREATE TABLE artist_match_runs(id INTEGER PRIMARY KEY,status TEXT NOT NULL,total_artists INTEGER NOT NULL DEFAULT 0,processed_artists INTEGER NOT NULL DEFAULT 0,matched_artists INTEGER NOT NULL DEFAULT 0,review_artists INTEGER NOT NULL DEFAULT 0,failed_artists INTEGER NOT NULL DEFAULT 0,current_artist TEXT,error_message TEXT,created_at TEXT NOT NULL DEFAULT 'legacy',finished_at TEXT,skipped_artists INTEGER NOT NULL DEFAULT 0,no_result_artists INTEGER NOT NULL DEFAULT 0) STRICT; INSERT INTO artist_match_runs(status,total_artists,processed_artists,matched_artists,skipped_artists,no_result_artists) VALUES('completed',4,3,1,1,1)`); err != nil {
		t.Fatal(err)
	}
	script, err := migrationFiles.ReadFile("migrations/037_artist_durable_runs.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(ctx, string(script)); err != nil {
		t.Fatal(err)
	}
	// 039 在 037 重建后的表上补列：旧数据保留，计数默认为 0。直接执行时
	// 只应用本表语句（迁移 runner 的逐行探测在生产中保证幂等）。
	autoScript, err := migrationFiles.ReadFile("migrations/039_run_auto_resume.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(autoScript), "\n") {
		if !strings.Contains(line, "artist_match_runs") {
			continue
		}
		if _, err = s.db.ExecContext(ctx, line); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := s.ListArtistMatchRuns(ctx, 1)
	if err != nil || len(runs) != 1 || runs[0].Processed != 3 || runs[0].Matched != 1 || runs[0].Skipped != 1 || runs[0].NoResult != 1 {
		t.Fatal(runs, err)
	}
	r, err := s.DurableArtistRun(ctx, runs[0].ID)
	if err != nil || r.DurableVersion != 0 || r.AutoResumeCount != 0 {
		t.Fatal(r, err)
	}
	if _, err = s.db.ExecContext(ctx, `INSERT INTO artist_match_run_items(run_id,object_id,input_json) VALUES(999999,1,'{}')`); err == nil {
		t.Fatal("run FK missing")
	}
}

func TestDurableArtistCompleteFailureRollsBackCounters(t *testing.T) {
	s, run, _ := durableArtistFixture(t)
	ctx := t.Context()
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	c := ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	if _, err = s.db.ExecContext(ctx, `CREATE TRIGGER fail_counter BEFORE UPDATE OF processed_artists ON artist_match_runs BEGIN SELECT RAISE(ABORT,'counter failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteArtistRunItem(ctx, c, "review"); err == nil {
		t.Fatal("missing counter error")
	}
	var status string
	if err = s.db.QueryRowContext(ctx, `SELECT status FROM artist_match_run_items WHERE id=?`, item.ID).Scan(&status); err != nil || status != "in_progress" {
		t.Fatal(status, err)
	}
	r, err := s.DurableArtistRun(ctx, run)
	if err != nil || r.Processed != 0 || r.Review != 0 {
		t.Fatal(r, err)
	}
}

func TestDurableArtistResumeConflictAndMissingQueryContext(t *testing.T) {
	s, run, artist := durableArtistFixture(t)
	ctx := t.Context()
	if err := s.TransitionArtistRun(ctx, run, "pause", "manual"); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateArtistMatchRun(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionArtistRun(ctx, run, "resume", ""); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
	if err = s.FinishArtistMatchRun(ctx, other, "cancelled", "manual"); err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionArtistRun(ctx, run, "resume", ""); err != nil {
		t.Fatal(err)
	}
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	input, _ := s.ArtistForMatching(ctx, artist)
	setting, _ := s.MetadataSourceSetting(ctx, "lastfm")
	if err = s.SaveArtistRunSourceCheck(ctx, input, setting, ArtistSourceSnapshot{}, ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}); err == nil {
		t.Fatal("uncaptured Last.fm query accepted")
	}
	var count int
	if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM artist_match_item_sources WHERE item_id=?`, item.ID).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestArtistDurableRunnerIndexesTTLAndDeadlineSource(t *testing.T) {
	s, run, artist := durableArtistFixture(t)
	ctx := t.Context()
	for _, index := range []string{"idx_artist_match_runs_status_id", "idx_artist_run_items_pending"} {
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?`, index).Scan(&count); err != nil || count != 1 {
			t.Fatal(index, count, err)
		}
	}
	rows, err := s.db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Fatal("FK violation")
	}
	rows.Close()
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	c := ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	input, _ := s.ArtistForMatching(ctx, artist)
	setting, _ := s.MetadataSourceSetting(ctx, "musicbrainz")
	if err = s.SaveArtistRunSourceCheck(ctx, input, setting, ArtistSourceSnapshot{}, c); err != nil {
		t.Fatal(err)
	}
	ik, ck := ArtistMatchKeys(input, setting)
	if _, err = s.ArtistRunItemSource(ctx, item.ID, "musicbrainz", ik, ck, 30); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE artist_match_item_sources SET checked_at='2000-01-01T00:00:00Z' WHERE item_id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ArtistRunItemSource(ctx, item.ID, "musicbrainz", ik, ck, 30); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	far := time.Now().Add(time.Hour)
	if err = s.RecordArtistRunWait(ctx, c, "musicbrainz", far, 0, true); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordArtistRunWait(ctx, c, "lastfm", far.Add(-time.Minute), 0, true); err != nil {
		t.Fatal(err)
	}
	r, _ := s.DurableArtistRun(ctx, run)
	if r.WaitSource != "musicbrainz" || r.WaitingUntil != far.UTC().Format(time.RFC3339Nano) {
		t.Fatal(r)
	}
}

func TestArtistDurableConcurrentClaimsAndPause(t *testing.T) {
	s, run, _ := durableArtistFixture(t)
	ctx := t.Context()
	start := make(chan struct{})
	items := make(chan ArtistRunItem, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { <-start; item, err := s.ClaimArtistRunItem(ctx, run); items <- item; errs <- err }()
	}
	close(start)
	first, second := <-items, <-items
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if first.ID == second.ID {
		t.Fatal("duplicate concurrent claim", first, second)
	}
	if err := s.TransitionArtistRun(ctx, run, "pause", "manual"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimArtistRunItem(ctx, run); !errors.Is(err, ErrArtistRunState) {
		t.Fatal(err)
	}
}

// 限流预算耗尽后自动恢复：auto_resume 增加轮次计数；轮次用尽后预算再次
// 耗尽标记 rate_limit_exhausted，不再允许自动恢复，但手动继续始终可用。
func TestDurableArtistAutoResumeRoundsAndExhausted(t *testing.T) {
	s, run, _ := durableArtistFixture(t)
	ctx := t.Context()
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	c := ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	deadline := time.Now().Add(time.Hour).UTC()
	pauseOnce := func() {
		t.Helper()
		for {
			err = s.RecordArtistRunWait(ctx, c, "musicbrainz", deadline, time.Minute, true)
			if errors.Is(err, ErrArtistWaitBudget) {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	pauseOnce()
	r, err := s.DurableArtistRun(ctx, run)
	if err != nil || r.Status != "paused" || r.PauseReason != "rate_limit_count" || !ArtistRunAutoResumeEligible(r) {
		t.Fatal(r, err)
	}
	// 手动 resume 不消耗自动轮次。
	if err = s.TransitionArtistRun(ctx, run, "resume", ""); err != nil {
		t.Fatal(err)
	}
	r, _ = s.DurableArtistRun(ctx, run)
	if r.AutoResumeCount != 0 {
		t.Fatal("manual resume must not consume auto rounds", r.AutoResumeCount)
	}
	item, err = s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	c.ClaimToken = item.ClaimToken
	// 三轮自动恢复后，第四次预算耗尽进入 rate_limit_exhausted。
	for round := 1; round <= MaxArtistAutoResumeRounds; round++ {
		pauseOnce()
		if err = s.TransitionArtistRun(ctx, run, "auto_resume", ""); err != nil {
			t.Fatal(round, err)
		}
		r, _ = s.DurableArtistRun(ctx, run)
		if r.Status != "running" || r.AutoResumeCount != round {
			t.Fatal(round, r)
		}
		item, err = s.ClaimArtistRunItem(ctx, run)
		if err != nil {
			t.Fatal(err)
		}
		c.ClaimToken = item.ClaimToken
	}
	pauseOnce()
	r, _ = s.DurableArtistRun(ctx, run)
	if r.Status != "paused" || r.PauseReason != "rate_limit_exhausted" || ArtistRunAutoResumeEligible(r) {
		t.Fatal(r)
	}
	if err = s.TransitionArtistRun(ctx, run, "auto_resume", ""); !errors.Is(err, ErrArtistRunState) {
		t.Fatal("exhausted run must not auto resume", err)
	}
	if err = s.TransitionArtistRun(ctx, run, "resume", ""); err != nil {
		t.Fatal("manual resume stays available after exhaustion", err)
	}
}

// 自动恢复扫描只拾起限流等待的暂停任务；手动暂停、轮次用尽与存储错误都
// 不在其列，Recover 也不得覆盖已有暂停原因。
func TestDurableArtistAutoResumeScanAndRecoverPreserve(t *testing.T) {
	s, run, _ := durableArtistFixture(t)
	ctx := t.Context()
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	c := ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	deadline := time.Now().Add(time.Hour).UTC()
	if err = s.RecordArtistRunWait(ctx, c, "musicbrainz", deadline, 0, true); err != nil {
		t.Fatal(err)
	}
	// 运行中带 waiting_until 被 Recover：原因记为 server_restart，可自动恢复。
	if n, err := s.RecoverDurableArtistRuns(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	r, _ := s.DurableArtistRun(ctx, run)
	if r.PauseReason != "server_restart" || !ArtistRunAutoResumeEligible(r) {
		t.Fatal(r)
	}
	runs, err := s.ArtistRunsAwaitingAutoResume(ctx)
	if err != nil || len(runs) != 1 || runs[0].ID != run {
		t.Fatal(runs, err)
	}
	// 手动暂停同一条 run：即使有 waiting_until 也不得被扫描拾起。
	if err = s.TransitionArtistRun(ctx, run, "resume", ""); err != nil {
		t.Fatal(err)
	}
	if err = s.TransitionArtistRun(ctx, run, "pause", "manual"); err != nil {
		t.Fatal(err)
	}
	r, _ = s.DurableArtistRun(ctx, run)
	if r.PauseReason != "manual" || r.WaitingUntil == "" || ArtistRunAutoResumeEligible(r) {
		t.Fatal(r)
	}
	if runs, err = s.ArtistRunsAwaitingAutoResume(ctx); err != nil || len(runs) != 0 {
		t.Fatal(runs, err)
	}
	// 已有非空 pause_reason 的 run 再次被 Recover 时原因保留（running 状态
	// 下才会被 Recover，这里直接验证 CASE 保护不覆盖 manual）。
	if _, err = s.db.ExecContext(ctx, `UPDATE artist_match_runs SET status='running' WHERE id=?`, run); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RecoverDurableArtistRuns(ctx); err != nil {
		t.Fatal(err)
	}
	r, _ = s.DurableArtistRun(ctx, run)
	if r.PauseReason != "manual" {
		t.Fatal("recover must not overwrite an existing pause reason", r.PauseReason)
	}
}

// M-1 回归：轮次已尽的限流等待任务经 Recover 后必须标记 rate_limit_exhausted
// （前端因此不再宣称自动继续，与后端永不恢复一致）；轮次未尽仍是
// server_restart 并可被扫描拾起。
func TestDurableArtistRecoverMarksExhaustedWaitingRun(t *testing.T) {
	s, run, _ := durableArtistFixture(t)
	ctx := t.Context()
	item, err := s.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	c := ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken}
	deadline := time.Now().Add(time.Hour).UTC()
	if err = s.RecordArtistRunWait(ctx, c, "musicbrainz", deadline, 0, true); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE artist_match_runs SET auto_resume_count=? WHERE id=?`, MaxArtistAutoResumeRounds, run); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RecoverDurableArtistRuns(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	r, _ := s.DurableArtistRun(ctx, run)
	if r.Status != "paused" || r.PauseReason != "rate_limit_exhausted" || ArtistRunAutoResumeEligible(r) {
		t.Fatal(r)
	}
	runs, err := s.ArtistRunsAwaitingAutoResume(ctx)
	if err != nil || len(runs) != 0 {
		t.Fatal("exhausted run must not be picked by the auto-resume scan", runs, err)
	}
	// 轮次未尽：仍为 server_restart 且可自动恢复。
	if _, err = s.db.ExecContext(ctx, `UPDATE artist_match_runs SET status='running',pause_reason='',auto_resume_count=1 WHERE id=?`, run); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RecoverDurableArtistRuns(ctx); err != nil {
		t.Fatal(err)
	}
	r, _ = s.DurableArtistRun(ctx, run)
	if r.PauseReason != "server_restart" || !ArtistRunAutoResumeEligible(r) {
		t.Fatal(r)
	}
}

func TestDurableArtistRunDiagnosticsHistoryAndFailedItems(t *testing.T) {
	f := newBackfillFixture(t)
	ctx := f.ctx
	s := f.store

	if err := s.ImportTrack(ctx, ImportInput{
		LibraryID: f.library, RelativePath: "run_diag/1.flac", FileSize: 100, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title: "T1", Album: "A1", Artists: []string{"PerfA"}, AlbumArtists: []string{"PerfA"},
			Composer: "CreditB", DiscNumber: 1, TrackNumber: 1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	f.importArtistTrack(t, "run_diag/2.flac", "PerfC")
	perfA := f.artistID(t, "PerfA")
	creditB := f.artistID(t, "CreditB")
	perfC := f.artistID(t, "PerfC")

	// 1. Legacy run with failed=4 and 0 persisted items -> DetailAvailable=false.
	legacyRes, err := s.db.ExecContext(ctx, `INSERT INTO artist_match_runs(status,total_artists,processed_artists,failed_artists,durable_version,error_message,finished_at) VALUES('completed',4,4,4,0,'legacy error api_key=old-secret','2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	legacyRunID, _ := legacyRes.LastInsertId()

	// 2. Durable run with per-item sanitized errors and storage_or_runtime_error pause error_message.
	runID, err := s.CreateDurableArtistRun(ctx, []ArtistRunItemInput{
		{Artist: ArtistMatchInput{ID: perfA, Name: "PerfA"}},
		{Artist: ArtistMatchInput{ID: creditB, Name: "CreditB"}},
		{Artist: ArtistMatchInput{ID: perfC, Name: "PerfC"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify TransitionArtistRunWithError writes sanitized error_message on storage_or_runtime_error pause & clears on resume.
	if err := s.TransitionArtistRunWithError(ctx, runID, "pause", "storage_or_runtime_error", `sqlite readonly database token=secret-db-tok`); err != nil {
		t.Fatal(err)
	}
	pausedRun, err := s.DurableArtistRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if pausedRun.Status != "paused" || pausedRun.PauseReason != "storage_or_runtime_error" || !strings.Contains(pausedRun.ErrorMessage, "[REDACTED]") || strings.Contains(pausedRun.ErrorMessage, "secret-db-tok") {
		t.Fatalf("pausedRun error_message not sanitized: %+v", pausedRun)
	}
	if err := s.TransitionArtistRun(ctx, runID, "resume", ""); err != nil {
		t.Fatal(err)
	}
	resumedRun, err := s.DurableArtistRun(ctx, runID)
	if err != nil || resumedRun.ErrorMessage != "" {
		t.Fatalf("resume must clear error_message, got %+v err=%v", resumedRun, err)
	}

	// Complete items: perfA failed (with secret), creditB failed (rate limit), perfC matched.
	for _, tc := range []struct {
		wantID  int64
		outcome string
		errText string
	}{
		{perfA, "failed", `Get "https://ws.audioscrobbler.com/2.0/?api_key=lfm-secret-1": context deadline exceeded after 30s`},
		{creditB, "failed", "HTTP 429 Too Many Requests"},
		{perfC, "matched", ""},
	} {
		it, err := s.ClaimArtistRunItem(ctx, runID)
		if err != nil || it.ObjectID != tc.wantID {
			t.Fatalf("claim = (%+v, %v), want object %d", it, err, tc.wantID)
		}
		if err := s.CompleteArtistRunItemWithError(ctx, ArtistRunCheckpoint{RunID: runID, ItemID: it.ID, ClaimToken: it.ClaimToken}, tc.outcome, tc.errText); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.TransitionArtistRun(ctx, runID, "complete", ""); err != nil {
		t.Fatal(err)
	}

	// Confirm identity on perfA AFTER run finished -> perfA should report Resolved=true, creditB Resolved=false.
	f.confirmIdentity(t, perfA, "musicbrainz", "mbid-perfa-resolved", "")

	// History query verifies timestamps, RecordedFailedCount, DetailAvailable, and read-boundary sanitization.
	runs, total, err := s.ListDurableArtistRuns(ctx, 10, 0)
	if err != nil || total != 2 || len(runs) != 2 {
		t.Fatalf("ListDurableArtistRuns = (%+v, %d, %v)", runs, total, err)
	}
	if runs[0].ID != runID || runs[0].RecordedFailedCount != 2 || !runs[0].DetailAvailable || runs[0].CreatedAt == "" || runs[0].FinishedAt == "" {
		t.Fatalf("new run history row = %+v", runs[0])
	}
	if runs[1].ID != legacyRunID || runs[1].Failed != 4 || runs[1].RecordedFailedCount != 0 || runs[1].DetailAvailable || strings.Contains(runs[1].ErrorMessage, "old-secret") {
		t.Fatalf("legacy run history row = %+v", runs[1])
	}

	// Legacy run failed items page reports DetailAvailable=false.
	legacyPage, err := s.ListArtistMatchRunFailedItems(ctx, legacyRunID, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if legacyPage.DetailAvailable || legacyPage.RunFailedCount != 4 || legacyPage.RecordedTotal != 0 || len(legacyPage.Items) != 0 {
		t.Fatalf("legacyPage = %+v", legacyPage)
	}

	// Durable run failed items page with pagination (limit=1).
	p1, err := s.ListArtistMatchRunFailedItems(ctx, runID, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !p1.DetailAvailable || p1.Total != 2 || p1.RecordedTotal != 2 || p1.RunFailedCount != 2 || len(p1.Items) != 1 || len(p1.ReasonSummary) != 2 {
		t.Fatalf("p1 = %+v", p1)
	}
	if p1.Items[0].EntityID != perfA || !p1.Items[0].IsPerformer || !p1.Items[0].Resolved || strings.Contains(p1.Items[0].Error, "lfm-secret-1") || !strings.Contains(p1.Items[0].Error, "[REDACTED]") {
		t.Fatalf("p1 item0 = %+v", p1.Items[0])
	}
	p2, err := s.ListArtistMatchRunFailedItems(ctx, runID, 1, 1)
	if err != nil || len(p2.Items) != 1 {
		t.Fatalf("p2 = (%+v, %v)", p2, err)
	}
	if p2.Items[0].EntityID != creditB || p2.Items[0].IsPerformer || p2.Items[0].Resolved {
		t.Fatalf("p2 item0 = %+v, want creditB IsPerformer=false Resolved=false", p2.Items[0])
	}

	if _, err := s.ListArtistMatchRunFailedItems(ctx, 999999, 20, 0); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing run err = %v, want ErrNoRows", err)
	}
}
