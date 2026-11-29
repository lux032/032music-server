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
