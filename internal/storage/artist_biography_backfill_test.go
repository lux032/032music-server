package storage

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
)

// 候选口径（H2/M4）：未合并歌手（专辑歌手或曲目 primary）、本行无人工
// 简介、本人与合并来源均无 found 版本行；纯幕后不纳入，歌手兼幕后纳入；
// 无 MBID 者仍是 SQL 候选（逐项计 skipped_no_mbid）。
func TestArtistBiographyBackfillCandidates(t *testing.T) {
	f := newBackfillFixture(t)
	f.importArtistTrack(t, "A/01.flac", "Alpha")
	f.importArtistTrack(t, "B/01.flac", "Beta")
	f.importArtistTrack(t, "C/01.flac", "Gamma")
	f.importArtistTrack(t, "D/01.flac", "Delta")
	// Epsilon 纯幕后（Eta 演唱、Epsilon 仅作曲）；Zeta 歌手兼幕后（演唱+作曲）。
	importWithComposer := func(path, performer, composer string) {
		t.Helper()
		input := ImportInput{LibraryID: f.library, RelativePath: path, FileSize: 100, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: "Song", Album: "Album-" + performer, Artists: []string{performer}, AlbumArtists: []string{performer}, Composer: composer, DiscNumber: 1, TrackNumber: 1}}
		if err := f.store.ImportTrack(f.ctx, input); err != nil {
			t.Fatal(err)
		}
	}
	importWithComposer("E/01.flac", "Eta", "Epsilon")
	importWithComposer("Z/01.flac", "Zeta", "Zeta")
	alpha := f.artistID(t, "Alpha")
	beta := f.artistID(t, "Beta")
	gamma := f.artistID(t, "Gamma")
	delta := f.artistID(t, "Delta")
	epsilon := f.artistID(t, "Epsilon")
	zeta := f.artistID(t, "Zeta")

	// Beta：本行有人工简介 → 排除。
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE artists SET user_biography='人工简介' WHERE id=?`, beta); err != nil {
		t.Fatal(err)
	}
	// Gamma：本行已有 found 版本行 → 排除。
	if err := f.store.UpsertArtistBiography(f.ctx, gamma, ArtistBiography{Source: "wikipedia", Language: "zh", Biography: "已有"}); err != nil {
		t.Fatal(err)
	}
	// Delta：本人无 found 行，但合并来源 Alpha 有 found 行（继承口径）→ 排除；
	// Alpha 已有 found 行，本身也不再是候选。
	if _, err := f.store.MergeArtists(f.ctx, alpha, delta); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertArtistBiography(f.ctx, alpha, ArtistBiography{Source: "lastfm", Language: "en", Biography: "inherited"}); err != nil {
		t.Fatal(err)
	}

	candidates, err := f.store.ArtistBiographyBackfillCandidates(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int64]bool{}
	for _, c := range candidates {
		ids[c.ID] = true
	}
	// 候选：Zeta（歌手兼幕后）与 Eta（演唱者，无简介）。
	if !ids[zeta] || !ids[f.artistID(t, "Eta")] {
		t.Fatalf("zeta/eta 必须是候选: %v", ids)
	}
	for _, excluded := range []int64{alpha, beta, gamma, delta, epsilon} {
		if ids[excluded] {
			t.Fatalf("artist %d 不应是候选: %v", excluded, ids)
		}
	}
	total, err := f.store.ArtistBiographyPerformerCount(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 歌手总数：Beta/Gamma/Delta/Zeta/Eta（Alpha 已并入 Delta 不计；
	// Epsilon 纯幕后不计）。
	if total != 5 {
		t.Fatalf("performer total=%d, want 5", total)
	}
	if _, err = f.store.ArtistBiographyBackfillSubject(f.ctx, zeta); err != nil {
		t.Fatalf("zeta subject: %v", err)
	}
	for _, excluded := range []int64{alpha, beta, gamma, delta, epsilon} {
		if _, err = f.store.ArtistBiographyBackfillSubject(f.ctx, excluded); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("subject %d must be ineligible, got %v", excluded, err)
		}
	}
}

// 身份快照（分叉 C1）：本行优先；沿合并链（含多跳）读取来源行上的已确认
// MBID；链上没有身份时返回 sql.ErrNoRows。
func TestArtistBiographyIdentityMergeChain(t *testing.T) {
	f := newBackfillFixture(t)
	f.importArtistTrack(t, "A/01.flac", "Alpha")
	f.importArtistTrack(t, "B/01.flac", "Beta")
	f.importArtistTrack(t, "C/01.flac", "Gamma")
	f.importArtistTrack(t, "D/01.flac", "Delta")
	alpha := f.artistID(t, "Alpha")
	beta := f.artistID(t, "Beta")
	gamma := f.artistID(t, "Gamma")
	delta := f.artistID(t, "Delta")

	// 身份确认在 Gamma（将并入 Beta，Beta 再并入 Alpha）上：多跳继承。
	f.confirmIdentity(t, gamma, "musicbrainz", "mbid-gamma", "")
	if _, err := f.store.MergeArtists(f.ctx, gamma, beta); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MergeArtists(f.ctx, beta, alpha); err != nil {
		t.Fatal(err)
	}
	identity, err := f.store.ArtistBiographyIdentity(f.ctx, alpha)
	if err != nil {
		t.Fatal(err)
	}
	if identity.MBID != "mbid-gamma" || identity.OwnerID != gamma {
		t.Fatalf("identity=%+v, want owner=%d mbid-gamma", identity, gamma)
	}
	// 本行身份优先于合并来源身份。
	f.confirmIdentity(t, alpha, "musicbrainz", "mbid-alpha", "")
	identity, err = f.store.ArtistBiographyIdentity(f.ctx, alpha)
	if err != nil {
		t.Fatal(err)
	}
	if identity.MBID != "mbid-alpha" || identity.OwnerID != alpha {
		t.Fatalf("identity=%+v, want own row first", identity)
	}
	// 无身份链 → ErrNoRows。
	if _, err = f.store.ArtistBiographyIdentity(f.ctx, delta); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delta identity: %v", err)
	}
}

// P2-1 放宽复查：已有 found 行的歌手全口径复查失败但放宽复查通过（限流
// 重试续补剩余语言）；人工简介/纯幕后/已合并仍双双拒绝。
func TestArtistBiographyBackfillRetrySubject(t *testing.T) {
	f := newBackfillFixture(t)
	f.importArtistTrack(t, "A/01.flac", "Alpha")
	alpha := f.artistID(t, "Alpha")
	f.store.ImportTrack(f.ctx, ImportInput{LibraryID: f.library, RelativePath: "E/01.flac", FileSize: 100, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: "Song", Album: "Album-Eta", Artists: []string{"Eta"}, AlbumArtists: []string{"Eta"}, Composer: "Epsilon", DiscNumber: 1, TrackNumber: 1}})
	epsilon := f.artistID(t, "Epsilon")

	// Alpha 写入一条 found 行：全口径 subject 拒绝，放宽 subject 放行。
	if err := f.store.UpsertArtistBiography(f.ctx, alpha, ArtistBiography{Source: "wikipedia", Language: "zh", Biography: "已有"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ArtistBiographyBackfillSubject(f.ctx, alpha); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("full subject must reject artist with found rows: %v", err)
	}
	if _, err := f.store.ArtistBiographyBackfillRetrySubject(f.ctx, alpha); err != nil {
		t.Fatalf("retry subject must allow partial-filled artist: %v", err)
	}
	// 人工简介：放宽复查同样拒绝。
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE artists SET user_biography='人工简介' WHERE id=?`, alpha); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ArtistBiographyBackfillRetrySubject(f.ctx, alpha); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("retry subject must reject user_biography: %v", err)
	}
	// 纯幕后：双双拒绝。
	if _, err := f.store.ArtistBiographyBackfillRetrySubject(f.ctx, epsilon); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("retry subject must reject credit-only artist: %v", err)
	}
}

// P2-3：守卫在事务内重解生效身份——以继承身份（owner=X）快照写入期间，
// 规范歌手本行出现优先级更高的本行身份后，旧快照写入被拒；新快照放行。
func TestUpsertArtistBiographyGuardedResolutionPrecedence(t *testing.T) {
	f := newBackfillFixture(t)
	f.importArtistTrack(t, "A/01.flac", "Alpha")
	f.importArtistTrack(t, "B/01.flac", "Beta")
	alpha := f.artistID(t, "Alpha")
	beta := f.artistID(t, "Beta")
	f.confirmIdentity(t, beta, "musicbrainz", "mbid-beta", "")
	if _, err := f.store.MergeArtists(f.ctx, beta, alpha); err != nil {
		t.Fatal(err)
	}
	bio := ArtistBiography{Source: "wikipedia", Language: "zh", Biography: "继承身份简介"}
	if err := f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, beta, "mbid-beta", bio, nil); err != nil {
		t.Fatal(err)
	}
	// 本行确认新身份后：旧快照 (beta, mbid-beta) 拒绝，新快照 (alpha, mbid-alpha) 放行。
	f.confirmIdentity(t, alpha, "musicbrainz", "mbid-alpha", "")
	if err := f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, beta, "mbid-beta", bio, nil); !errors.Is(err, ErrArtistBiographyBackfillState) {
		t.Fatalf("stale inherited snapshot must be refused: %v", err)
	}
	if err := f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, alpha, "mbid-alpha", ArtistBiography{Source: "wikipedia", Language: "en", Biography: "本行身份简介"}, nil); err != nil {
		t.Fatalf("fresh own-row snapshot must pass: %v", err)
	}
}

func bioBackfillCheckpoint(t *testing.T, f backfillFixture, artistID int64) (int64, ArtistBiographyBackfillCheckpoint) {
	t.Helper()
	runID, err := f.store.CreateArtistBiographyBackfillRun(f.ctx, []ArtistBiographyBackfillCandidate{{ID: artistID, Name: "Artist"}})
	if err != nil {
		t.Fatal(err)
	}
	item, err := f.store.ClaimArtistBiographyBackfillItem(f.ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	return runID, ArtistBiographyBackfillCheckpoint{RunID: runID, ItemID: item.ID, ClaimToken: item.ClaimToken}
}

// H1 事务围栏：网络窗口后的写必须在同一事务内校验 checkpoint、规范歌手
// 未合并、身份属主仍持有快照 MBID 且仍沿合并链归属规范歌手。
func TestUpsertArtistBiographyGuarded(t *testing.T) {
	f := newBackfillFixture(t)
	f.importArtistTrack(t, "A/01.flac", "Alpha")
	f.importArtistTrack(t, "B/01.flac", "Beta")
	alpha := f.artistID(t, "Alpha")
	beta := f.artistID(t, "Beta")
	f.confirmIdentity(t, alpha, "musicbrainz", "mbid-alpha", "")
	runID, cp := bioBackfillCheckpoint(t, f, alpha)

	// 正常路径：checkpoint 有效 + 身份未变 → 写入规范歌手行。
	bio := ArtistBiography{Source: "wikipedia", Language: "zh", Biography: "简介"}
	if err := f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, alpha, "mbid-alpha", bio, &cp); err != nil {
		t.Fatal(err)
	}
	values, err := f.store.ArtistBiographies(f.ctx, alpha)
	if err != nil || len(values) != 1 || values[0].Biography != "简介" {
		t.Fatalf("biographies=%+v err=%v", values, err)
	}

	// 空简介自动落 missing 行。
	if err = f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, alpha, "mbid-alpha", ArtistBiography{Source: "wikipedia", Language: "en"}, &cp); err != nil {
		t.Fatal(err)
	}
	var status string
	if err = f.store.db.QueryRowContext(f.ctx, `SELECT status FROM artist_biographies WHERE artist_id=? AND source='wikipedia' AND language='en'`, alpha).Scan(&status); err != nil || status != "missing" {
		t.Fatalf("status=%q err=%v", status, err)
	}

	// checkpoint 失配（claim token 过期）→ 拒绝。
	stale := cp
	stale.ClaimToken++
	if err = f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, alpha, "mbid-alpha", bio, &stale); !errors.Is(err, ErrArtistBiographyBackfillState) {
		t.Fatalf("stale token: %v", err)
	}
	// 任务暂停后（checkpoint 失效）→ 拒绝。
	if err = f.store.TransitionArtistBiographyBackfillRun(f.ctx, runID, "pause", "manual"); err != nil {
		t.Fatal(err)
	}
	if err = f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, alpha, "mbid-alpha", bio, &cp); !errors.Is(err, ErrArtistBiographyBackfillState) {
		t.Fatalf("paused run: %v", err)
	}
	// 无 checkpoint（交互路径）仍校验身份。
	if err = f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, alpha, "mbid-alpha", bio, nil); err != nil {
		t.Fatalf("nil checkpoint with intact identity: %v", err)
	}

	// 身份被改认为其他 MBID → 拒绝（旧简介不写新身份）。
	f.confirmIdentity(t, alpha, "musicbrainz", "mbid-NEW", "")
	if err = f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, alpha, "mbid-alpha", bio, nil); !errors.Is(err, ErrArtistBiographyBackfillState) {
		t.Fatalf("identity drift: %v", err)
	}
	// 身份被解除 → 拒绝（不复活）。
	if err = f.store.ResetArtistIdentity(f.ctx, alpha, "musicbrainz", "mbid-NEW"); err != nil {
		t.Fatal(err)
	}
	if err = f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, alpha, "mbid-NEW", bio, nil); !errors.Is(err, ErrArtistBiographyBackfillState) {
		t.Fatalf("identity reset: %v", err)
	}

	// 继承身份（owner 为合并来源）写入规范歌手行。
	f.confirmIdentity(t, beta, "musicbrainz", "mbid-beta", "")
	if _, err = f.store.MergeArtists(f.ctx, beta, alpha); err != nil {
		t.Fatal(err)
	}
	if err = f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, beta, "mbid-beta", bio, nil); err != nil {
		t.Fatalf("inherited identity write: %v", err)
	}
	var count int
	if err = f.store.db.QueryRowContext(f.ctx, `SELECT count(*) FROM artist_biographies WHERE artist_id=? AND source='wikipedia' AND language='zh' AND biography='简介'`, alpha).Scan(&count); err != nil || count != 1 {
		t.Fatalf("canonical row count=%d err=%v", count, err)
	}

	// 合并被回滚（owner 脱离规范歌手链）→ 拒绝。
	operations, err := f.store.MergeOperations(f.ctx)
	if err != nil || len(operations) == 0 {
		t.Fatalf("operations=%v err=%v", operations, err)
	}
	if err = f.store.RollbackArtistMerge(f.ctx, operations[0].ID); err != nil {
		t.Fatal(err)
	}
	if err = f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, beta, "mbid-beta", bio, nil); !errors.Is(err, ErrArtistBiographyBackfillState) {
		t.Fatalf("owner detached: %v", err)
	}
	// 规范歌手被合并 → 拒绝。
	if _, err = f.store.MergeArtists(f.ctx, alpha, beta); err != nil {
		t.Fatal(err)
	}
	if err = f.store.UpsertArtistBiographyGuarded(f.ctx, alpha, alpha, "mbid-alpha", bio, nil); !errors.Is(err, ErrArtistBiographyBackfillState) {
		t.Fatalf("canonical merged: %v", err)
	}
}

// run 状态机：claim/complete 计数（含全部 skipped_* 归类）、幂等重放、
// resume 递增 token、恢复与限流等待预算。
func TestArtistBiographyBackfillRunStateMachine(t *testing.T) {
	f := newBackfillFixture(t)
	f.importArtistTrack(t, "A/01.flac", "Alpha")
	f.importArtistTrack(t, "B/01.flac", "Beta")
	f.importArtistTrack(t, "C/01.flac", "Gamma")
	f.importArtistTrack(t, "D/01.flac", "Delta")
	alpha := f.artistID(t, "Alpha")
	beta := f.artistID(t, "Beta")
	gamma := f.artistID(t, "Gamma")
	delta := f.artistID(t, "Delta")

	runID, err := f.store.CreateArtistBiographyBackfillRun(f.ctx, []ArtistBiographyBackfillCandidate{{ID: alpha, Name: "Alpha"}, {ID: beta, Name: "Beta"}, {ID: gamma, Name: "Gamma"}, {ID: delta, Name: "Delta"}})
	if err != nil {
		t.Fatal(err)
	}
	// 活动任务存在时禁止并发创建。
	if _, err = f.store.CreateArtistBiographyBackfillRun(f.ctx, []ArtistBiographyBackfillCandidate{{ID: alpha, Name: "Alpha"}}); !errors.Is(err, ErrArtistBiographyBackfillState) {
		t.Fatalf("duplicate run: %v", err)
	}
	outcomes := []string{"filled", "missing", "skipped_no_mbid", "skipped_fresh"}
	for _, outcome := range outcomes {
		item, e := f.store.ClaimArtistBiographyBackfillItem(f.ctx, runID)
		if e != nil {
			t.Fatal(e)
		}
		cp := ArtistBiographyBackfillCheckpoint{RunID: runID, ItemID: item.ID, ClaimToken: item.ClaimToken}
		if e = f.store.CompleteArtistBiographyBackfillItem(f.ctx, cp, outcome, ""); e != nil {
			t.Fatalf("complete %s: %v", outcome, e)
		}
		// 幂等：重放完成不报错、计数不错位。
		if e = f.store.CompleteArtistBiographyBackfillItem(f.ctx, cp, outcome, ""); e != nil {
			t.Fatalf("replay %s: %v", outcome, e)
		}
	}
	if _, err = f.store.ClaimArtistBiographyBackfillItem(f.ctx, runID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("no pending: %v", err)
	}
	if err = f.store.TransitionArtistBiographyBackfillRun(f.ctx, runID, "complete", ""); err != nil {
		t.Fatal(err)
	}
	run, err := f.store.DurableArtistBiographyBackfillRun(f.ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "completed" || run.Processed != 4 || run.Filled != 1 || run.Missing != 1 || run.Skipped != 2 || run.Failed != 0 {
		t.Fatalf("run=%+v", run)
	}
	if _, err = f.store.UnfinishedArtistBiographyBackfillRun(f.ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unfinished after complete: %v", err)
	}

	// 暂停/恢复：in_progress 项回炉且 claim_token 递增，旧 worker 写入被拒。
	runID2, err := f.store.CreateArtistBiographyBackfillRun(f.ctx, []ArtistBiographyBackfillCandidate{{ID: alpha, Name: "Alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	item, err := f.store.ClaimArtistBiographyBackfillItem(f.ctx, runID2)
	if err != nil {
		t.Fatal(err)
	}
	cp := ArtistBiographyBackfillCheckpoint{RunID: runID2, ItemID: item.ID, ClaimToken: item.ClaimToken}
	if err = f.store.TransitionArtistBiographyBackfillRun(f.ctx, runID2, "pause", "manual"); err != nil {
		t.Fatal(err)
	}
	if err = f.store.TransitionArtistBiographyBackfillRun(f.ctx, runID2, "resume", ""); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CompleteArtistBiographyBackfillItem(f.ctx, cp, "filled", ""); !errors.Is(err, ErrArtistBiographyBackfillState) {
		t.Fatalf("old worker token must be refused: %v", err)
	}
	reclaimed, err := f.store.ClaimArtistBiographyBackfillItem(f.ctx, runID2)
	if err != nil {
		t.Fatal(err)
	}
	if reclaimed.ClaimToken <= cp.ClaimToken {
		t.Fatalf("token must increase: %d -> %d", cp.ClaimToken, reclaimed.ClaimToken)
	}

	// 限流等待预算：连续 3 次即暂停并给自动恢复资格；轮次用尽后标记
	// rate_limit_exhausted 且不再具备自动恢复资格。
	cp2 := ArtistBiographyBackfillCheckpoint{RunID: runID2, ItemID: reclaimed.ID, ClaimToken: reclaimed.ClaimToken}
	deadline := time.Now().Add(time.Minute).UTC()
	for i := 0; i < 3; i++ {
		err = f.store.RecordArtistBiographyBackfillWait(f.ctx, cp2, "wikipedia", deadline, 0, true)
		if i < 2 && err != nil {
			t.Fatal(err)
		}
	}
	if !errors.Is(err, ErrArtistBiographyBackfillBudget) {
		t.Fatalf("third response must exhaust budget: %v", err)
	}
	run, _ = f.store.DurableArtistBiographyBackfillRun(f.ctx, runID2)
	if run.Status != "paused" || run.PauseReason != "rate_limit_count" || !ArtistBiographyBackfillAutoResumeEligible(run) {
		t.Fatalf("run=%+v", run)
	}
	awaiting, err := f.store.ArtistBiographyBackfillRunsAwaitingAutoResume(f.ctx)
	if err != nil || len(awaiting) != 1 || awaiting[0].ID != runID2 {
		t.Fatalf("awaiting=%+v err=%v", awaiting, err)
	}
	if _, err = f.store.db.ExecContext(f.ctx, `UPDATE artist_biography_backfill_runs SET auto_resume_count=? WHERE id=?`, MaxArtistBiographyBackfillAutoResumeRounds, runID2); err != nil {
		t.Fatal(err)
	}
	run, _ = f.store.DurableArtistBiographyBackfillRun(f.ctx, runID2)
	if ArtistBiographyBackfillAutoResumeEligible(run) {
		t.Fatalf("exhausted run must not auto resume: %+v", run)
	}

	// 启动恢复：无等待截止时间的 running 任务 → paused(server_restart)。
	if err = f.store.TransitionArtistBiographyBackfillRun(f.ctx, runID2, "cancel", "manual"); err != nil {
		t.Fatal(err)
	}
	runID3, err := f.store.CreateArtistBiographyBackfillRun(f.ctx, []ArtistBiographyBackfillCandidate{{ID: beta, Name: "Beta"}})
	if err != nil {
		t.Fatal(err)
	}
	if recovered, e := f.store.RecoverArtistBiographyBackfillRuns(f.ctx); e != nil || recovered != 1 {
		t.Fatalf("recovered=%d err=%v", recovered, e)
	}
	run, _ = f.store.DurableArtistBiographyBackfillRun(f.ctx, runID3)
	if run.Status != "paused" || run.PauseReason != "server_restart" {
		t.Fatalf("run=%+v", run)
	}
}

func TestArtistBiographyBackfillScopesAndTranslatable(t *testing.T) {
	f := newBackfillFixture(t)
	importTrack := func(path string, meta metadata.AudioMetadata) {
		t.Helper()
		meta.DiscNumber = 1
		if meta.TrackNumber == 0 {
			meta.TrackNumber = 1
		}
		if err := f.store.ImportTrack(f.ctx, ImportInput{
			LibraryID: f.library, RelativePath: path, FileSize: 100, ModifiedAtNS: 1, Metadata: meta,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Performers: SingerOnly (missing), DualRole (singer + composer, missing), SingerWithBio (found)
	importTrack("s/1.flac", metadata.AudioMetadata{
		Title: "S1", Album: "A1", Artists: []string{"SingerOnly"}, AlbumArtists: []string{"SingerOnly"},
		Composer: "CreditMissing", Lyricist: "CreditWithBio",
	})
	importTrack("s/2.flac", metadata.AudioMetadata{
		Title: "S2", Album: "A2", Artists: []string{"DualRole"}, AlbumArtists: []string{"DualRole"},
		Composer: "DualRole", Arranger: "CreditUserBio", Producer: "CreditForeignBio",
	})
	importTrack("s/3.flac", metadata.AudioMetadata{
		Title: "S3", Album: "A3", Artists: []string{"SingerWithBio"}, AlbumArtists: []string{"SingerWithBio"},
	})

	singerOnly := f.artistID(t, "SingerOnly")
	dualRole := f.artistID(t, "DualRole")
	singerWithBio := f.artistID(t, "SingerWithBio")
	creditMissing := f.artistID(t, "CreditMissing")
	creditWithBio := f.artistID(t, "CreditWithBio")
	creditUserBio := f.artistID(t, "CreditUserBio")
	creditForeignBio := f.artistID(t, "CreditForeignBio")

	if err := f.store.UpsertArtistBiography(f.ctx, singerWithBio, ArtistBiography{Source: "wikipedia", Language: "zh", Biography: "歌手中文简介"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertArtistBiography(f.ctx, creditWithBio, ArtistBiography{Source: "wikipedia", Language: "zh", Biography: "幕后中文简介"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE artists SET user_biography='手动幕后简介' WHERE id=?`, creditUserBio); err != nil {
		t.Fatal(err)
	}
	// CreditForeignBio has a Japanese wiki bio (displayable under default zh,ja,en, and translatable).
	if err := f.store.UpsertArtistBiography(f.ctx, creditForeignBio, ArtistBiography{Source: "wikipedia", Language: "ja", Biography: "日本の作曲家として多数の楽曲を手掛ける。"}); err != nil {
		t.Fatal(err)
	}
	// CreditMissing only has fresh missing rows (not displayable, not translatable).
	if err := f.store.UpsertArtistBiography(f.ctx, creditMissing, ArtistBiography{Source: "wikipedia", Language: "zh", Status: "missing"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertArtistBiography(f.ctx, creditMissing, ArtistBiography{Source: "ai_web", Language: "zh-Hans", Status: "missing"}); err != nil {
		t.Fatal(err)
	}

	// Counts by scope must strictly partition performers (3 total, 2 missing) vs pure credits (4 total, 1 missing).
	counts, err := f.store.ArtistBiographyBackfillCountsByScope(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counts.PerformerTotal != 3 || counts.PerformerMissing != 2 || counts.CreditTotal != 4 || counts.CreditMissing != 1 {
		t.Fatalf("unexpected scope counts: %+v", counts)
	}
	if counts.AllTotal() != 7 || counts.AllMissing() != 3 {
		t.Fatalf("unexpected combined counts: total=%d missing=%d", counts.AllTotal(), counts.AllMissing())
	}

	toSet := func(list []ArtistBiographyBackfillCandidate) map[int64]bool {
		m := map[int64]bool{}
		for _, c := range list {
			m[c.ID] = true
		}
		return m
	}

	// missing mode across scopes
	perfMissing, err := f.store.ArtistBiographyBackfillCandidatesForModeAndScope(f.ctx, "missing", "performers", "zh-Hans")
	if err != nil {
		t.Fatal(err)
	}
	pm := toSet(perfMissing)
	if len(pm) != 2 || !pm[singerOnly] || !pm[dualRole] {
		t.Fatalf("performers missing = %v", pm)
	}

	credMissing, err := f.store.ArtistBiographyBackfillCandidatesForModeAndScope(f.ctx, "missing", "credits", "zh-Hans")
	if err != nil {
		t.Fatal(err)
	}
	cm := toSet(credMissing)
	if len(cm) != 1 || !cm[creditMissing] {
		t.Fatalf("credits missing = %v", cm)
	}

	allMissing, err := f.store.ArtistBiographyBackfillCandidatesForModeAndScope(f.ctx, "missing", "all", "zh-Hans")
	if err != nil {
		t.Fatal(err)
	}
	am := toSet(allMissing)
	if len(am) != 3 || !am[singerOnly] || !am[dualRole] || !am[creditMissing] {
		t.Fatalf("all missing = %v", am)
	}

	// retranslate mode for credits picks CreditForeignBio (ja bio, needs zh-Hans translation) and skips CreditWithBio (already zh) and CreditUserBio (user_biography).
	credRetranslate, err := f.store.ArtistBiographyBackfillCandidatesForModeAndScope(f.ctx, "retranslate", "credits", "zh-Hans")
	if err != nil {
		t.Fatal(err)
	}
	rm := toSet(credRetranslate)
	if len(rm) != 1 || !rm[creditForeignBio] {
		t.Fatalf("credits retranslate = %v, want only CreditForeignBio(%d)", rm, creditForeignBio)
	}

	// rescan_all mode for credits picks all non-user-bio pure credits (3: CreditMissing, CreditWithBio, CreditForeignBio).
	credRescan, err := f.store.ArtistBiographyBackfillCandidatesForModeAndScope(f.ctx, "rescan_all", "credits", "zh-Hans")
	if err != nil {
		t.Fatal(err)
	}
	rsm := toSet(credRescan)
	if len(rsm) != 3 || !rsm[creditMissing] || !rsm[creditWithBio] || !rsm[creditForeignBio] || rsm[creditUserBio] {
		t.Fatalf("credits rescan_all = %v", rsm)
	}

	// Subject checks honor scope boundaries.
	if _, err := f.store.ArtistBiographyBackfillSubjectForScope(f.ctx, creditMissing, "performers"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("performers scope must reject pure credit: %v", err)
	}
	if _, err := f.store.ArtistBiographyBackfillSubjectForScope(f.ctx, creditMissing, "credits"); err != nil {
		t.Fatalf("credits scope must accept pure credit: %v", err)
	}
	if _, err := f.store.ArtistBiographyBackfillSubjectForScope(f.ctx, creditMissing, "all"); err != nil {
		t.Fatalf("all scope must accept pure credit: %v", err)
	}
	if _, err := f.store.ArtistBiographyBackfillRetrySubjectForScope(f.ctx, creditWithBio, "credits"); err != nil {
		t.Fatalf("credits retry subject must accept pure credit without user_biography: %v", err)
	}
	if _, err := f.store.ArtistBiographyBackfillRetrySubjectForScope(f.ctx, dualRole, "credits"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("credits retry subject must reject dual-role performer: %v", err)
	}

	// Run persistence preserves scope.
	runID, err := f.store.CreateArtistBiographyBackfillRunWithOptions(f.ctx, "missing", "credits", credMissing)
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.store.DurableArtistBiographyBackfillRun(f.ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Scope != "credits" || run.Mode != "missing" {
		t.Fatalf("durable run scope/mode = %q/%q, want credits/missing", run.Scope, run.Mode)
	}

	// ArtistHasTranslatableBiography checks found wikipedia/lastfm across merge chain.
	hasTrans, err := f.store.ArtistHasTranslatableBiography(f.ctx, creditMissing)
	if err != nil || hasTrans {
		t.Fatalf("missing rows must not be translatable: (%v, %v)", hasTrans, err)
	}
	hasTrans, err = f.store.ArtistHasTranslatableBiography(f.ctx, creditForeignBio)
	if err != nil || !hasTrans {
		t.Fatalf("ja wikipedia row must be translatable: (%v, %v)", hasTrans, err)
	}
	// Merge creditForeignBio -> creditMissing so creditMissing inherits translatable bio.
	if _, err := f.store.MergeArtists(f.ctx, creditForeignBio, creditMissing); err != nil {
		t.Fatal(err)
	}
	hasTrans, err = f.store.ArtistHasTranslatableBiography(f.ctx, creditMissing)
	if err != nil || !hasTrans {
		t.Fatalf("merged source wikipedia row must be translatable: (%v, %v)", hasTrans, err)
	}
}

func TestArtistBiographyBackfillRunHistoryDeadErrorAndFailedItems(t *testing.T) {
	f := newBackfillFixture(t)
	ctx := f.ctx
	s := f.store

	if err := s.ImportTrack(ctx, ImportInput{
		LibraryID: f.library, RelativePath: "bio_diag/1.flac", FileSize: 100, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title: "T1", Album: "A1", Artists: []string{"BioPerf"}, AlbumArtists: []string{"BioPerf"},
			Composer: "BioCredit", DiscNumber: 1, TrackNumber: 1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	perfID := f.artistID(t, "BioPerf")
	creditID := f.artistID(t, "BioCredit")

	// Legacy run with failed=2 and 0 items -> DetailAvailable=false.
	legacyRes, err := s.db.ExecContext(ctx, `INSERT INTO artist_biography_backfill_runs(status,mode,scope,total_items,processed_items,failed_items,finished_at) VALUES('completed','missing','all',2,2,2,'2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	legacyRunID, _ := legacyRes.LastInsertId()

	runID, err := s.CreateArtistBiographyBackfillRunWithOptions(ctx, "missing", "all", []ArtistBiographyBackfillCandidate{
		{ID: perfID, Name: "BioPerf"},
		{ID: creditID, Name: "BioCredit"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Dead error_message fix: pause with storage_or_runtime_error writes sanitized error_message, resume clears it.
	if err := s.TransitionArtistBiographyBackfillRunWithError(ctx, runID, "pause", "storage_or_runtime_error", "sqlite busy api_key=bio-run-secret"); err != nil {
		t.Fatal(err)
	}
	paused, err := s.DurableArtistBiographyBackfillRun(ctx, runID)
	if err != nil || paused.Status != "paused" || paused.PauseReason != "storage_or_runtime_error" || strings.Contains(paused.ErrorMessage, "bio-run-secret") || !strings.Contains(paused.ErrorMessage, "[REDACTED]") {
		t.Fatalf("paused bio run = (%+v, %v)", paused, err)
	}
	if err := s.TransitionArtistBiographyBackfillRun(ctx, runID, "resume", ""); err != nil {
		t.Fatal(err)
	}

	it1, err := s.ClaimArtistBiographyBackfillItem(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteArtistBiographyBackfillItem(ctx, ArtistBiographyBackfillCheckpoint{RunID: runID, ItemID: it1.ID, ClaimToken: it1.ClaimToken}, "failed", `Get "https://ws.audioscrobbler.com/?api_key=bio-item-secret": context deadline exceeded after 60s`); err != nil {
		t.Fatal(err)
	}
	it2, err := s.ClaimArtistBiographyBackfillItem(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteArtistBiographyBackfillItem(ctx, ArtistBiographyBackfillCheckpoint{RunID: runID, ItemID: it2.ID, ClaimToken: it2.ClaimToken}, "failed", "HTTP 401 Unauthorized from AI service"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionArtistBiographyBackfillRun(ctx, runID, "complete", ""); err != nil {
		t.Fatal(err)
	}

	// Fill biography for perfID after run -> Resolved=true for perfID, false for creditID.
	if err := s.UpsertArtistBiography(ctx, perfID, ArtistBiography{Source: "wikipedia", Language: "zh", Biography: "补全成功", Status: "found"}); err != nil {
		t.Fatal(err)
	}

	runs, err := s.ListArtistBiographyBackfillRuns(ctx, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("ListArtistBiographyBackfillRuns = (%+v, %v)", runs, err)
	}
	if runs[0].ID != runID || runs[0].RecordedFailedCount != 2 || !runs[0].DetailAvailable || runs[0].CreatedAt == "" || runs[0].FinishedAt == "" {
		t.Fatalf("runs[0] = %+v", runs[0])
	}
	if runs[1].ID != legacyRunID || runs[1].DetailAvailable || runs[1].RecordedFailedCount != 0 {
		t.Fatalf("runs[1] = %+v", runs[1])
	}

	page, err := s.ListArtistBiographyBackfillFailedItems(ctx, runID, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !page.DetailAvailable || page.Total != 2 || page.RecordedTotal != 2 || page.RunFailedCount != 2 || len(page.Items) != 2 || len(page.ReasonSummary) != 2 {
		t.Fatalf("page = %+v", page)
	}
	if page.Items[0].EntityID != perfID || !page.Items[0].IsPerformer || !page.Items[0].Resolved || strings.Contains(page.Items[0].Error, "bio-item-secret") {
		t.Fatalf("item0 = %+v", page.Items[0])
	}
	if page.Items[1].EntityID != creditID || page.Items[1].IsPerformer || page.Items[1].Resolved {
		t.Fatalf("item1 = %+v", page.Items[1])
	}

	if _, err := s.ListArtistBiographyBackfillFailedItems(ctx, 999999, 20, 0); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing run err = %v", err)
	}
}

func TestArtistBiographyRetranslateCandidatesIncludesTraditionalChinese(t *testing.T) {
	f := newBackfillFixture(t)
	f.importArtistTrack(t, "Trad/01.flac", "美波")
	f.importArtistTrack(t, "Simp/01.flac", "米津玄师")
	f.importArtistTrack(t, "Mixed/01.flac", "双源艺人")
	tradID := f.artistID(t, "美波")
	simpID := f.artistID(t, "米津玄师")
	mixedID := f.artistID(t, "双源艺人")

	const tradBio = "美波，日本女性創作歌手，以演唱2019年春季動畫《家有女友》片頭曲《聲嘶力竭》正式主流出道，並以此曲知名於動畫圈。出道前以TwitCasting為主要活動平台，出道後仍有數次在TwitCasting上直播自彈自唱，惟次數已不如以往。其作品《聲嘶力竭》目前在YouTube平台上點閱次數已突破2億次，多數作品在YouTube平台上點閱次數亦達到三千萬次以上。"
	const simpBio = "米津玄师（日语：米津 玄師），日本创作歌手、音乐制作人及插画家，早期以ハチ名义在网络发表作品，代表作包括《紅蓮華》《蒼藍》等。其后以本名正式主流出道，推出多张广受好评的个人专辑，在亚洲乐坛拥有极高影响力与广泛受众群体，作品风格融合摇滚与电子流行。"
	const longerSimpLastFM = "双源艺人是一位活跃于日本乐坛的女性创作歌手，早期在网络直播平台弹唱原创曲目并积累大量关注，随后凭借热门动画主题曲正式主流出道，发行了多张单曲与个人迷你专辑，作品在流媒体与视频网站均获得极高播放量与良好口碑，演出足迹遍及海内外多个城市，持续推出风格鲜明的新作。"

	if err := f.store.UpsertArtistBiography(f.ctx, tradID, ArtistBiography{Source: "wikipedia", Language: "zh", Biography: tradBio}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertArtistBiography(f.ctx, simpID, ArtistBiography{Source: "wikipedia", Language: "zh", Biography: simpBio}); err != nil {
		t.Fatal(err)
	}
	// Traditional wikipedia/zh + higher-scoring Simplified lastfm/zh: must still be included in retranslate.
	if err := f.store.UpsertArtistBiography(f.ctx, mixedID, ArtistBiography{Source: "wikipedia", Language: "zh", Biography: tradBio}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertArtistBiography(f.ctx, mixedID, ArtistBiography{Source: "lastfm", Language: "zh", Biography: longerSimpLastFM}); err != nil {
		t.Fatal(err)
	}

	cands, err := f.store.ArtistBiographyBackfillCandidatesForModeAndScope(f.ctx, "retranslate", "performers", "zh-Hans")
	if err != nil {
		t.Fatal(err)
	}
	found := map[int64]bool{}
	for _, c := range cands {
		found[c.ID] = true
	}
	if !found[tradID] {
		t.Fatalf("expected traditional zh artist (%d) included in zh-Hans retranslate candidates, got %+v", tradID, cands)
	}
	if !found[mixedID] {
		t.Fatalf("expected artist with traditional wikipedia/zh + longer simplified lastfm/zh (%d) included in retranslate candidates, got %+v", mixedID, cands)
	}
	if found[simpID] {
		t.Fatalf("expected simplified zh artist (%d) skipped in zh-Hans retranslate candidates, got %+v", simpID, cands)
	}
}
