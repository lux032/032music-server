package acquisition

import (
	"errors"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/storage"
)

func seedDailyItem(t *testing.T, f fixture, key, artist, title string) storage.DailyDiscoveryItem {
	t.Helper()
	edID, err := f.store.UpsertDailyDiscoveryEdition(f.ctx, "2026-11-28", nil)
	if err != nil {
		t.Fatalf("upsert edition: %v", err)
	}
	item, err := f.store.InsertDailyDiscoveryItem(f.ctx, storage.DailyDiscoveryItem{
		EditionID:       edID,
		Lane:            "new_release",
		ReleaseKey:      key,
		Artist:          artist,
		CanonicalArtist: artist,
		Title:           title,
		ReleaseType:     "Single",
		ReleaseDate:     "2026-11-28",
	})
	if err != nil {
		t.Fatalf("insert daily item: %v", err)
	}
	return item
}

func TestDailyAcquisitionWorksWithoutRGIdentityAndEndsDownloaded(t *testing.T) {
	f := setup(t)
	// Explicitly break RG identity readiness to prove daily acquisition is decoupled.
	if _, err := f.db.Exec(`UPDATE release_group_rebuild SET status='not_ready'`); err != nil {
		t.Fatalf("set identity not_ready: %v", err)
	}
	item := seedDailyItem(t, f, "suisei::stellar", "星街すいせい", "Stellar Stellar")

	sr, err := f.s.SearchDaily(f.ctx, item.ID, "", false)
	if err != nil || sr.SearchID == "" || len(sr.Results) != 2 {
		t.Fatalf("SearchDaily: %+v err=%v", sr, err)
	}
	// Cache hit with normalized whitespace/case.
	sr2, err := f.s.SearchDaily(f.ctx, item.ID, " 星街すいせい   stellar   stellar ", false)
	if err != nil || sr2.SearchID != sr.SearchID {
		t.Fatalf("SearchDaily cache miss: %+v vs %+v err=%v", sr2, sr, err)
	}

	task, err := f.s.ConfirmDaily(f.ctx, item.ID, sr.SearchID, 0, "daily-idem-1")
	if err != nil {
		t.Fatalf("ConfirmDaily: %v", err)
	}
	if task.TargetKind != "daily" || task.RGID != "" || task.DailyItemID != item.ID || task.State != "QB_SUBMITTING" {
		t.Fatalf("unexpected daily task: %+v", task)
	}
	// Idempotent replay succeeds.
	replay, err := f.s.ConfirmDaily(f.ctx, item.ID, "expired", 99, "daily-idem-1")
	if err != nil || replay.ID != task.ID {
		t.Fatalf("idempotent replay: %+v err=%v", replay, err)
	}
	// Daily item status moved to acquired.
	updatedItem, err := f.store.DailyDiscoveryItemByID(f.ctx, item.ID)
	if err != nil || updatedItem.Status != "acquired" {
		t.Fatalf("expected daily item acquired, got %+v err=%v", updatedItem, err)
	}

	// Reconcile submits to qB -> DOWNLOADING.
	f.s.reconcile(f.ctx, false, true)
	task = f.task(t, task)
	if task.State != "DOWNLOADING" || task.DownloadRef != "" {
		t.Fatalf("expected DOWNLOADING, got %+v", task)
	}

	// Link / MarkOwned rejected for daily tasks.
	if _, err := f.s.Link(f.ctx, task.PublicID, 1, false); err == nil {
		t.Fatalf("expected Link to reject daily acquisition")
	}

	// Complete in qB -> transitions directly to DOWNLOADED (NOT AWAITING_LIBRARY).
	f.f.complete = true
	*f.now = f.now.Add(time.Minute)
	f.s.reconcile(f.ctx, false, true)
	task = f.task(t, task)
	if task.State != "DOWNLOADED" || task.FinishedAt == "" || task.DownloadCompletedAt == "" {
		t.Fatalf("expected DOWNLOADED terminal state, got %+v", task)
	}

	// Still listed in ListAcquisitionTasks during 7-day retention window.
	list, err := f.store.ListAcquisitionTasks(f.ctx)
	if err != nil || len(list) != 1 || list[0].State != "DOWNLOADED" {
		t.Fatalf("expected DOWNLOADED task retained in list, got %+v err=%v", list, err)
	}
}

func TestDailyAndRGShareGlobalInfoHashLockAndCancelRevertsItem(t *testing.T) {
	f := setup(t)
	item := seedDailyItem(t, f, "reol::sixth", "Reol", "第六感")

	sr, err := f.s.SearchDaily(f.ctx, item.ID, "reol", true)
	if err != nil {
		t.Fatalf("SearchDaily: %v", err)
	}
	dailyTask, err := f.s.ConfirmDaily(f.ctx, item.ID, sr.SearchID, 0, "daily-hash-1")
	if err != nil {
		t.Fatalf("ConfirmDaily: %v", err)
	}

	// RG Confirm with the exact same torrent bytes must hit global info_hash lock.
	rgSearch, err := f.s.Search(f.ctx, testRG, "album", true)
	if err != nil {
		t.Fatalf("RG Search: %v", err)
	}
	bound, err := f.s.Confirm(f.ctx, testRG, rgSearch.SearchID, 0, "rg-hash-1")
	if !errors.Is(err, storage.ErrAcquisitionHashBound) || bound.PublicID != dailyTask.PublicID {
		t.Fatalf("expected ErrAcquisitionHashBound pointing to daily task, got task=%+v err=%v", bound, err)
	}

	// Cancel daily task -> reverts daily item to active and frees hash lock.
	cancelled, err := f.s.Cancel(f.ctx, dailyTask.PublicID)
	if err != nil || cancelled.State != "CANCELLED" {
		t.Fatalf("Cancel daily task: %+v err=%v", cancelled, err)
	}
	gotItem, err := f.store.DailyDiscoveryItemByID(f.ctx, item.ID)
	if err != nil || gotItem.Status != "active" {
		t.Fatalf("expected cancelled daily task to restore item to active, got %+v err=%v", gotItem, err)
	}

	// Now RG Confirm succeeds, and CAS to DOWNLOADED on RG task must be rejected.
	rgTask, err := f.s.Confirm(f.ctx, testRG, rgSearch.SearchID, 0, "rg-hash-2")
	if err != nil {
		t.Fatalf("RG Confirm after daily cancel: %v", err)
	}
	rgTask.State = "DOWNLOADED"
	if _, err := f.store.CASAcquisitionTask(f.ctx, rgTask); err == nil {
		t.Fatalf("expected CASAcquisitionTask to reject DOWNLOADED for RG task")
	}

	// Reverse cross-mode lock: active RG task blocks ConfirmDaily with same info_hash.
	sr2, err := f.s.SearchDaily(f.ctx, item.ID, "reol", true)
	if err != nil {
		t.Fatalf("SearchDaily 2: %v", err)
	}
	bound2, err := f.s.ConfirmDaily(f.ctx, item.ID, sr2.SearchID, 0, "daily-hash-2")
	if !errors.Is(err, storage.ErrAcquisitionHashBound) || bound2.PublicID != rgTask.PublicID {
		t.Fatalf("expected reverse ErrAcquisitionHashBound pointing to RG task, got task=%+v err=%v", bound2, err)
	}

	// Cross-mode idempotency key mismatch returns idempotency_conflict instead of binding wrong bytes.
	_, err = f.s.ConfirmDaily(f.ctx, item.ID, sr2.SearchID, 0, "rg-hash-2")
	var fail *Error
	if !errors.As(err, &fail) || fail.Code != "idempotency_conflict" {
		t.Fatalf("expected idempotency_conflict on cross-mode key reuse, got %v", err)
	}

	// Tampered pending torrent bytes must fail hash verification and fall back cleanly to Jackett redownload.
	_, _ = f.s.Cancel(f.ctx, rgTask.PublicID)
	dailyTask2, err := f.s.ConfirmDaily(f.ctx, item.ID, sr2.SearchID, 0, "daily-hash-tamper")
	if err != nil {
		t.Fatalf("ConfirmDaily tamper setup: %v", err)
	}
	f.s.pendingMu.Lock()
	f.s.pending[dailyTask2.ID] = []byte("d4:infod4:name4:evil6:pieces20:bbbbbbbbbbbbbbbbbbbbee")
	f.s.pendingMu.Unlock()
	f.s.reconcile(f.ctx, false, true)
	dailyTask2 = f.task(t, dailyTask2)
	if dailyTask2.State != "DOWNLOADING" {
		t.Fatalf("expected tampered pending bytes to be rejected and recover via Jackett redownload, got %+v", dailyTask2)
	}
}
