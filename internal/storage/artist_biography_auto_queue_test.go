package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
)

func TestMigration099ArtistBiographyScopeAndAutoQueue(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "upgrade099.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.MigrateUpTo(ctx, 98); err != nil {
		t.Fatalf("migrate up to 98: %v", err)
	}
	// Pre-populate a legacy run before migration 099 and verify default scope='performers'.
	res, err := s.db.ExecContext(ctx, `INSERT INTO artist_biography_backfill_runs(status,mode,total_items) VALUES('completed','missing',2)`)
	if err != nil {
		t.Fatal(err)
	}
	legacyRunID, _ := res.LastInsertId()

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("upgrade 098 -> 099: %v", err)
	}
	run, err := s.DurableArtistBiographyBackfillRun(ctx, legacyRunID)
	if err != nil {
		t.Fatalf("DurableArtistBiographyBackfillRun: %v", err)
	}
	if run.Scope != "performers" {
		t.Fatalf("legacy run scope = %q, want performers", run.Scope)
	}
	stats, err := s.ArtistBiographyAutoQueueStats(ctx)
	if err != nil || stats.Pending != 0 || stats.Running != 0 || stats.Failed != 0 {
		t.Fatalf("initial auto queue stats = %+v err=%v", stats, err)
	}
}

func TestArtistBiographyAutoQueueLifecycleAndGuards(t *testing.T) {
	f := newBackfillFixture(t)
	ctx := f.ctx

	if err := f.store.ImportTrack(ctx, ImportInput{
		LibraryID: f.library, RelativePath: "baq/1.flac", FileSize: 100, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title: "T1", Album: "A1", Artists: []string{"NoIDArtist"}, AlbumArtists: []string{"NoIDArtist"},
			Composer: "PureCreditMB", Lyricist: "LastFMCredit", Arranger: "UserBioCredit",
			DiscNumber: 1, TrackNumber: 1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	f.importArtistTrack(t, "baq/2.flac", "MergedSourceMB")
	f.importArtistTrack(t, "baq/3.flac", "MergedTargetNoOwnID")

	noID := f.artistID(t, "NoIDArtist")
	creditMB := f.artistID(t, "PureCreditMB")
	lastFMCredit := f.artistID(t, "LastFMCredit")
	userBioCredit := f.artistID(t, "UserBioCredit")
	srcMB := f.artistID(t, "MergedSourceMB")
	dstInherited := f.artistID(t, "MergedTargetNoOwnID")

	f.confirmIdentity(t, creditMB, "musicbrainz", "mbid-credit-1", "")
	f.confirmIdentity(t, lastFMCredit, "lastfm", "lfm-credit-2", "LastFMCredit")
	f.confirmIdentity(t, userBioCredit, "musicbrainz", "mbid-userbio-3", "")
	f.confirmIdentity(t, srcMB, "musicbrainz", "mbid-merged-4", "")

	if _, err := f.store.db.ExecContext(ctx, `UPDATE artists SET user_biography='人工简介不可覆盖' WHERE id=?`, userBioCredit); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MergeArtists(ctx, srcMB, dstInherited); err != nil {
		t.Fatal(err)
	}

	// Verify claim query uses idx_artist_biography_auto_queue_claim without temp B-tree sort.
	plan := explainQueryPlan(t, f.store, artistBiographyAutoQueueClaimSQL)
	if !strings.Contains(plan, "idx_artist_biography_auto_queue_claim") || strings.Contains(strings.ToUpper(plan), "TEMP B-TREE") {
		t.Fatalf("claim query plan must use idx_artist_biography_auto_queue_claim without temp B-tree:\n%s", plan)
	}

	// Unconfirmed artist & artist with user_biography are rejected.
	if ok, err := f.store.EnqueueArtistBiographyAutoQueue(ctx, noID, "auto_match"); err != nil || ok {
		t.Fatalf("unconfirmed artist must be rejected, got (%v, %v)", ok, err)
	}
	if ok, err := f.store.EnqueueArtistBiographyAutoQueue(ctx, userBioCredit, "auto_match"); err != nil || ok {
		t.Fatalf("user_biography artist must be rejected, got (%v, %v)", ok, err)
	}

	// Pure backstage credit with MBID enqueues cleanly.
	if ok, err := f.store.EnqueueArtistBiographyAutoQueue(ctx, creditMB, "auto_match"); err != nil || !ok {
		t.Fatalf("pure credit MB artist must enqueue, got (%v, %v)", ok, err)
	}
	// Pure backstage credit with Last.fm identity via manual_confirm sets ForceRefresh=true.
	if ok, err := f.store.EnqueueArtistBiographyAutoQueue(ctx, lastFMCredit, "manual_confirm"); err != nil || !ok {
		t.Fatalf("pure credit Last.fm artist must enqueue, got (%v, %v)", ok, err)
	}
	// Passing merged source ID canonicalizes to target and inherits merged MBID.
	if ok, err := f.store.EnqueueArtistBiographyAutoQueue(ctx, srcMB, "inline_ai"); err != nil || !ok {
		t.Fatalf("merged source inheriting MBID must enqueue under canonical target, got (%v, %v)", ok, err)
	}

	stats, err := f.store.ArtistBiographyAutoQueueStats(ctx)
	if err != nil || stats.Pending != 3 || stats.ReadyPending != 3 || stats.Running != 0 || stats.Failed != 0 {
		t.Fatalf("stats after 3 enqueues = %+v err=%v", stats, err)
	}

	// Claim FIFO order: creditMB first.
	claimed, err := f.store.ClaimNextArtistBiographyAutoQueueItem(ctx)
	if err != nil || claimed.ArtistID != creditMB || claimed.Status != "running" || claimed.TriggerSource != "auto_match" || claimed.ForceRefresh || claimed.Revision != 1 {
		t.Fatalf("first claim = (%+v, %v)", claimed, err)
	}
	// Mid-flight manual confirmation bumps revision and sets force_refresh=1 without clobbering status='running'.
	if ok, err := f.store.EnqueueArtistBiographyAutoQueue(ctx, creditMB, "manual_confirm"); err != nil || !ok {
		t.Fatalf("mid-flight re-enqueue must bump revision, got (%v, %v)", ok, err)
	}
	// Completing with old revision=1 must NOT delete the row; instead it requeues as pending with ForceRefresh=true.
	requeued, err := f.store.CompleteArtistBiographyAutoQueueItem(ctx, creditMB, claimed.Revision)
	if err != nil || !requeued {
		t.Fatalf("complete with stale revision = (%v, %v), want requeued=true", requeued, err)
	}

	// Fair FIFO order by eligibility timestamp: earlier-enqueued lastFMCredit & dstInherited
	// precede newly requeued creditMB (ForceRefresh=true, Revision=2).
	claimedLFM, err := f.store.ClaimNextArtistBiographyAutoQueueItem(ctx)
	if err != nil || claimedLFM.ArtistID != lastFMCredit || !claimedLFM.ForceRefresh {
		t.Fatalf("second claim = (%+v, %v)", claimedLFM, err)
	}
	claimedDst, err := f.store.ClaimNextArtistBiographyAutoQueueItem(ctx)
	if err != nil || claimedDst.ArtistID != dstInherited {
		t.Fatalf("third claim should canonicalize to dstInherited(%d), got (%+v, %v)", dstInherited, claimedDst, err)
	}
	claimed2, err := f.store.ClaimNextArtistBiographyAutoQueueItem(ctx)
	if err != nil || claimed2.ArtistID != creditMB || !claimed2.ForceRefresh || claimed2.Revision != 2 {
		t.Fatalf("re-claimed creditMB = (%+v, %v), want ForceRefresh=true rev=2", claimed2, err)
	}
	if req, err := f.store.CompleteArtistBiographyAutoQueueItem(ctx, lastFMCredit, claimedLFM.Revision); err != nil || req {
		t.Fatalf("complete lastFMCredit: (%v, %v)", req, err)
	}
	if req, err := f.store.CompleteArtistBiographyAutoQueueItem(ctx, dstInherited, claimedDst.Revision); err != nil || req {
		t.Fatalf("complete dstInherited: (%v, %v)", req, err)
	}

	// Crash recovery resets running -> pending.
	recovered, err := f.store.RecoverArtistBiographyAutoQueue(ctx)
	if err != nil || recovered != 1 {
		t.Fatalf("RecoverArtistBiographyAutoQueue = (%d, %v)", recovered, err)
	}
	claimed2, err = f.store.ClaimNextArtistBiographyAutoQueueItem(ctx)
	if err != nil || claimed2.ArtistID != creditMB {
		t.Fatalf("re-claim after recover = (%+v, %v)", claimed2, err)
	}

	// Cooldown deferral does NOT increment attempts.
	if req, err := f.store.DeferArtistBiographyAutoQueueItem(ctx, creditMB, claimed2.Revision, 60*time.Second, "shared cooldown"); err != nil || req {
		t.Fatalf("defer = (%v, %v)", req, err)
	}
	stats, _ = f.store.ArtistBiographyAutoQueueStats(ctx)
	if stats.Pending != 1 || stats.ReadyPending != 0 || stats.NextRetryAt == "" {
		t.Fatalf("stats after defer = %+v", stats)
	}
	if _, err := f.store.ClaimNextArtistBiographyAutoQueueItem(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("future next_retry_at must prevent immediate claim, got %v", err)
	}

	// Retry backoff: attempts 1 and 2 reschedule future retry; attempt 3 marks failed.
	failed, err := f.store.RetryArtistBiographyAutoQueueItem(ctx, creditMB, claimed2.Revision, 60*time.Second, 3, "rate limited 1")
	if err != nil || failed {
		t.Fatalf("retry #1 = (%v, %v)", failed, err)
	}
	failed, err = f.store.RetryArtistBiographyAutoQueueItem(ctx, creditMB, claimed2.Revision, time.Second, 3, "rate limited 2")
	if err != nil || failed {
		t.Fatalf("retry #2 = (%v, %v)", failed, err)
	}
	failed, err = f.store.RetryArtistBiographyAutoQueueItem(ctx, creditMB, claimed2.Revision, time.Second, 3, "rate limited 3")
	if err != nil || !failed {
		t.Fatalf("retry #3 must transition to failed, got (%v, %v)", failed, err)
	}
	stats, _ = f.store.ArtistBiographyAutoQueueStats(ctx)
	if stats.Failed != 1 || stats.Pending != 0 || stats.Running != 0 {
		t.Fatalf("stats after 3rd failure = %+v", stats)
	}

	// Re-enqueue resets failed row back to pending, Release resets running->pending, Complete deletes it.
	if ok, err := f.store.EnqueueArtistBiographyAutoQueue(ctx, creditMB, "manual_confirm"); err != nil || !ok {
		t.Fatalf("re-enqueue failed row = (%v, %v)", ok, err)
	}
	claimed3, err := f.store.ClaimNextArtistBiographyAutoQueueItem(ctx)
	if err != nil || claimed3.ArtistID != creditMB {
		t.Fatalf("claim3 = (%+v, %v)", claimed3, err)
	}
	if err := f.store.ReleaseArtistBiographyAutoQueueItem(ctx, creditMB); err != nil {
		t.Fatal(err)
	}
	claimed4, err := f.store.ClaimNextArtistBiographyAutoQueueItem(ctx)
	if err != nil || claimed4.ArtistID != creditMB {
		t.Fatalf("claim4 after release = (%+v, %v)", claimed4, err)
	}
	if req, err := f.store.CompleteArtistBiographyAutoQueueItem(ctx, creditMB, claimed4.Revision); err != nil || req {
		t.Fatalf("final complete = (%v, %v)", req, err)
	}
	stats, _ = f.store.ArtistBiographyAutoQueueStats(ctx)
	if stats.Pending != 0 || stats.Running != 0 || stats.Failed != 0 {
		t.Fatalf("stats after complete = %+v", stats)
	}

	// Atomic confirmation + queue insert persists identity and force_refresh=1 together.
	if err := f.store.ReplaceArtistCandidates(ctx, noID, []ArtistCandidate{{
		Source: "musicbrainz", ExternalID: "mbid-atomic-confirm", DisplayName: "NoIDArtist", MBID: "mbid-atomic-confirm", Score: 95,
	}}); err != nil {
		t.Fatal(err)
	}
	cands, err := f.store.ArtistCandidates(ctx, noID)
	if err != nil || len(cands) != 1 {
		t.Fatalf("cands = (%+v, %v)", cands, err)
	}
	queued, err := f.store.ConfirmArtistCandidateAndQueueBiography(ctx, noID, cands[0].ID)
	if err != nil || !queued {
		t.Fatalf("ConfirmArtistCandidateAndQueueBiography = (%v, %v)", queued, err)
	}
	atomicItem, err := f.store.ClaimNextArtistBiographyAutoQueueItem(ctx)
	if err != nil || atomicItem.ArtistID != noID || !atomicItem.ForceRefresh || atomicItem.TriggerSource != "manual_confirm" {
		t.Fatalf("atomic claimed item = (%+v, %v)", atomicItem, err)
	}
	// Verify overdue retry strictly outranks a newly enqueued first-attempt item (no starvation).
	if _, err := f.store.db.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='pending',attempts=1,next_retry_at='2020-01-01T00:00:00.000Z' WHERE artist_id=?`, noID); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.store.EnqueueArtistBiographyAutoQueue(ctx, creditMB, "auto_match"); err != nil || !ok {
		t.Fatalf("enqueue newcomer: (%v, %v)", ok, err)
	}
	fairClaim, err := f.store.ClaimNextArtistBiographyAutoQueueItem(ctx)
	if err != nil || fairClaim.ArtistID != noID {
		t.Fatalf("overdue retry must outrank newly arrived item, claimed %+v err=%v", fairClaim, err)
	}
}

func TestArtistBiographyAutoQueueFailedListStalePruningAndGuards(t *testing.T) {
	f := newBackfillFixture(t)
	ctx := f.ctx

	if err := f.store.ImportTrack(ctx, ImportInput{
		LibraryID: f.library, RelativePath: "baq_diag/1.flac", FileSize: 100, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title: "S1", Album: "A1", Artists: []string{"PerfFail1"}, AlbumArtists: []string{"PerfFail1"},
			Composer: "CreditFail2", Lyricist: "CreditRunning", Arranger: "StaleUserBio",
			DiscNumber: 1, TrackNumber: 1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	f.importArtistTrack(t, "baq_diag/2.flac", "StaleFoundBio")
	f.importArtistTrack(t, "baq_diag/3.flac", "StaleMergedSrc")
	f.importArtistTrack(t, "baq_diag/4.flac", "StaleMergedDst")
	f.importArtistTrack(t, "baq_diag/5.flac", "PerfFail3")

	perf1 := f.artistID(t, "PerfFail1")
	credit2 := f.artistID(t, "CreditFail2")
	creditRunning := f.artistID(t, "CreditRunning")
	staleUserBio := f.artistID(t, "StaleUserBio")
	staleFoundBio := f.artistID(t, "StaleFoundBio")
	staleMergedSrc := f.artistID(t, "StaleMergedSrc")
	staleMergedDst := f.artistID(t, "StaleMergedDst")
	perf3 := f.artistID(t, "PerfFail3")

	for i, aid := range []int64{perf1, credit2, creditRunning, staleUserBio, staleFoundBio, staleMergedSrc, perf3} {
		f.confirmIdentity(t, aid, "musicbrainz", "mbid-diag-"+string(rune('a'+i)), "")
		if ok, err := f.store.EnqueueArtistBiographyAutoQueue(ctx, aid, "auto_match"); err != nil || !ok {
			t.Fatalf("enqueue %d: (%v, %v)", aid, ok, err)
		}
	}

	// Mark creditRunning as running.
	if _, err := f.store.db.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET status='running' WHERE artist_id=?`, creditRunning); err != nil {
		t.Fatal(err)
	}

	// Fail active & soon-to-be-stale items via RetryArtistBiographyAutoQueueItem (also verifying write sanitization).
	markFailed := func(aid int64, errText string) {
		for attempt := 0; attempt < 3; attempt++ {
			_, err := f.store.RetryArtistBiographyAutoQueueItem(ctx, aid, 1, time.Second, 3, errText)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	markFailed(perf1, `Get "https://ws.audioscrobbler.com/2.0/?api_key=bio-secret-1": context deadline exceeded after 60s`)
	markFailed(credit2, "HTTP 429 Too Many Requests from wikipedia")
	markFailed(perf3, "context deadline exceeded after 30s")
	markFailed(staleUserBio, "timeout")
	markFailed(staleFoundBio, "timeout")
	markFailed(staleMergedSrc, "timeout")

	// Make 3 rows stale AFTER failing: manual user_biography, found biography, and merged artist.
	if _, err := f.store.db.ExecContext(ctx, `UPDATE artists SET user_biography='手动简介' WHERE id=?`, staleUserBio); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertArtistBiography(ctx, staleFoundBio, ArtistBiography{
		Source: "wikipedia", Language: "zh", Biography: "已补全的维基百科简介", Status: "found",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MergeArtists(ctx, staleMergedSrc, staleMergedDst); err != nil {
		t.Fatal(err)
	}

	// Stats must report ONLY the 3 active failed items and lazily delete the 3 stale failed rows.
	stats, err := f.store.ArtistBiographyAutoQueueStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Failed != 3 || stats.Running != 1 || stats.Pending != 0 {
		t.Fatalf("stats after stale pruning = %+v, want failed=3 running=1 pending=0", stats)
	}
	var rawFailed int
	if err := f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM artist_biography_auto_queue WHERE status='failed'`).Scan(&rawFailed); err != nil || rawFailed != 3 {
		t.Fatalf("raw failed count after lazy prune = (%d, %v), want 3", rawFailed, err)
	}

	// Inject a legacy unsanitized error directly to test read-boundary sanitization too.
	if _, err := f.store.db.ExecContext(ctx, `UPDATE artist_biography_auto_queue SET last_error=? WHERE artist_id=?`, "Bearer legacy-token-xyz HTTP 429 Too Many Requests", credit2); err != nil {
		t.Fatal(err)
	}

	// List pagination: limit=2 offset=0 and offset=2.
	page1, err := f.store.ListFailedArtistBiographyAutoQueueItems(ctx, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page1.Total != 3 || page1.Limit != 2 || page1.Offset != 0 || len(page1.Items) != 2 {
		t.Fatalf("page1 = %+v", page1)
	}
	// ReasonSummary must aggregate across ALL 3 items (2 timeout + 1 rate_limit).
	if len(page1.ReasonSummary) != 2 || page1.ReasonSummary[0].Kind != DiagnosticReasonTimeout || page1.ReasonSummary[0].Count != 2 || page1.ReasonSummary[1].Kind != DiagnosticReasonRateLimit || page1.ReasonSummary[1].Count != 1 {
		t.Fatalf("unexpected reasonSummary = %+v", page1.ReasonSummary)
	}
	page2, err := f.store.ListFailedArtistBiographyAutoQueueItems(ctx, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if page2.Total != 3 || len(page2.Items) != 1 {
		t.Fatalf("page2 = %+v", page2)
	}
	byID := map[int64]ArtistBiographyAutoQueueFailedItem{}
	for _, it := range append(page1.Items, page2.Items...) {
		byID[it.ArtistID] = it
		if strings.Contains(it.LastError, "bio-secret-1") || strings.Contains(it.LastError, "legacy-token-xyz") {
			t.Fatalf("leaked credential in LastError: %+v", it)
		}
		if it.MaxAttempts != ArtistBiographyAutoQueueMaxAttempts || it.Attempts != 3 || it.Status != "failed" {
			t.Fatalf("unexpected item metadata: %+v", it)
		}
	}
	if !byID[perf1].IsPerformer || byID[credit2].IsPerformer || !byID[perf3].IsPerformer {
		t.Fatalf("performer classification mismatch: perf1=%v credit2=%v perf3=%v", byID[perf1].IsPerformer, byID[credit2].IsPerformer, byID[perf3].IsPerformer)
	}

	// State-guarded single retry/dismiss must NOT clobber running row or absent row.
	resRunning, err := f.store.RetryFailedArtistBiographyAutoQueueItem(ctx, creditRunning)
	if err != nil || resRunning.Matched || resRunning.Status != "running" {
		t.Fatalf("retry on running row = (%+v, %v), want matched=false status=running", resRunning, err)
	}
	resDismissRunning, err := f.store.DismissFailedArtistBiographyAutoQueueItem(ctx, creditRunning)
	if err != nil || resDismissRunning.Matched || resDismissRunning.Status != "running" {
		t.Fatalf("dismiss on running row = (%+v, %v), want matched=false status=running", resDismissRunning, err)
	}
	resAbsent, err := f.store.RetryFailedArtistBiographyAutoQueueItem(ctx, 999999)
	if err != nil || resAbsent.Matched || resAbsent.Status != "" {
		t.Fatalf("retry on absent row = (%+v, %v)", resAbsent, err)
	}

	// Single retry on failed row transitions it to pending & bumps revision.
	resRetry, err := f.store.RetryFailedArtistBiographyAutoQueueItem(ctx, perf1)
	if err != nil || !resRetry.Matched || resRetry.Status != "pending" {
		t.Fatalf("single retry perf1 = (%+v, %v)", resRetry, err)
	}
	// Repeating retry on already-pending row is idempotent and does not match.
	resRetryAgain, err := f.store.RetryFailedArtistBiographyAutoQueueItem(ctx, perf1)
	if err != nil || resRetryAgain.Matched || resRetryAgain.Status != "pending" {
		t.Fatalf("idempotent retry perf1 = (%+v, %v)", resRetryAgain, err)
	}

	// Bulk validation: empty, >100, non-positive IDs rejected.
	if _, err := f.store.RetryFailedArtistBiographyAutoQueueItems(ctx, nil); !errors.Is(err, ErrAutoQueueInvalidBatch) {
		t.Fatalf("empty batch err = %v, want ErrAutoQueueInvalidBatch", err)
	}
	tooMany := make([]int64, 101)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	if _, err := f.store.ClearFailedArtistBiographyAutoQueueItems(ctx, tooMany); !errors.Is(err, ErrAutoQueueInvalidBatch) {
		t.Fatalf(">100 batch err = %v, want ErrAutoQueueInvalidBatch", err)
	}
	if _, err := f.store.RetryFailedArtistBiographyAutoQueueItems(ctx, []int64{0, credit2}); !errors.Is(err, ErrAutoQueueInvalidBatch) {
		t.Fatalf("non-positive ID batch err = %v, want ErrAutoQueueInvalidBatch", err)
	}

	// Explicit-ID bulk clear affects only listed failed rows (not running creditRunning, not unlisted perf3).
	cleared, err := f.store.ClearFailedArtistBiographyAutoQueueItems(ctx, []int64{credit2, credit2, creditRunning})
	if err != nil || cleared != 1 {
		t.Fatalf("bulk clear = (%d, %v), want 1", cleared, err)
	}
	// perf3 is still failed; single dismiss removes it.
	dismissed, err := f.store.DismissFailedArtistBiographyAutoQueueItem(ctx, perf3)
	if err != nil || !dismissed.Matched || dismissed.Status != "" {
		t.Fatalf("single dismiss perf3 = (%+v, %v)", dismissed, err)
	}
	finalStats, err := f.store.ArtistBiographyAutoQueueStats(ctx)
	if err != nil || finalStats.Failed != 0 || finalStats.Pending != 1 || finalStats.Running != 1 {
		t.Fatalf("finalStats = (%+v, %v), want failed=0 pending=1 running=1", finalStats, err)
	}

	// Finding #4: verify atomic single-statement PruneStaleFailedArtistBiographyAutoQueue
	// removes stale failed rows while preserving failed rows whose biography was cleared.
	if _, err := f.store.db.ExecContext(ctx, `UPDATE artists SET user_biography='' WHERE id=?`, staleUserBio); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{staleUserBio, staleFoundBio} {
		if _, err := f.store.db.ExecContext(ctx, `INSERT INTO artist_biography_auto_queue(artist_id,status,attempts,last_error) VALUES(?,'failed',3,'timeout')`, id); err != nil {
			t.Fatal(err)
		}
	}
	pruned, err := f.store.PruneStaleFailedArtistBiographyAutoQueue(ctx)
	if err != nil || pruned != 1 {
		t.Fatalf("atomic bio prune = (%d, %v), want 1 (staleFoundBio only)", pruned, err)
	}
	bioPage, err := f.store.ListFailedArtistBiographyAutoQueueItems(ctx, 10, 0)
	if err != nil || bioPage.Total != 1 || bioPage.Items[0].ArtistID != staleUserBio {
		t.Fatalf("expected staleUserBio preserved after user_biography cleared, got (%+v, %v)", bioPage, err)
	}
}
