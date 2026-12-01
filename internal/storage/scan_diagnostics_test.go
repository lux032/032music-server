package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func openScanDiagTestStore(t *testing.T) (*Store, int64) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "scan_diag.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err = s.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err = s.EnsureLibrary(ctx, "Music", "/music"); err != nil {
		t.Fatalf("EnsureLibrary: %v", err)
	}
	lib, err := s.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatalf("LibraryByRoot: %v", err)
	}
	return s, lib.ID
}

func TestScanErrorCodeLabelCoversScannerCodes(t *testing.T) {
	codes := []string{
		"metadata_failed",
		"import_failed",
		"stat_failed",
		"probe_failed",
		"permission_denied",
		"read_failed",
		"read_error",
		"tag_read",
		"audio_probe",
		"artwork_failed",
		"",
		"some_future_code",
	}
	for _, code := range codes {
		label := ScanErrorCodeLabel(code)
		if label == "" || label == code {
			t.Errorf("ScanErrorCodeLabel(%q) = %q; want non-empty Chinese label", code, label)
		}
		if !containsHan(label) {
			t.Errorf("ScanErrorCodeLabel(%q) = %q; want Chinese label", code, label)
		}
	}
}

func TestListScanErrorsPagePaginationOver100AndSanitization(t *testing.T) {
	ctx := context.Background()
	s, libID := openScanDiagTestStore(t)

	jobID, err := s.CreateScanJob(ctx, libID, "full")
	if err != nil {
		t.Fatalf("CreateScanJob: %v", err)
	}
	if err = s.StartScanJob(ctx, jobID, 135); err != nil {
		t.Fatalf("StartScanJob: %v", err)
	}

	codes := []string{"metadata_failed", "import_failed", "stat_failed", "probe_failed"}
	for i := 1; i <= 135; i++ {
		rel := fmt.Sprintf("Album/%03d.flac", i)
		code := codes[(i-1)%len(codes)]
		msg := fmt.Sprintf("broken file %03d", i)
		if code == "stat_failed" {
			msg = fmt.Sprintf("open /music/%s: permission denied", rel)
		}
		if err = s.AddScanError(ctx, jobID, rel, code, msg); err != nil {
			t.Fatalf("AddScanError %d: %v", i, err)
		}
	}
	// Inject one raw unsanitized error directly to verify read-boundary redaction.
	if _, err = s.db.ExecContext(ctx, `UPDATE scan_errors SET message='mount https://nas.local/music?token=secret-nas-token failed' WHERE scan_job_id=? AND relative_path='Album/135.flac'`, jobID); err != nil {
		t.Fatalf("inject raw scan error: %v", err)
	}
	if err = s.UpdateScanJob(ctx, jobID, 0, 0, 135, ""); err != nil {
		t.Fatalf("UpdateScanJob: %v", err)
	}
	if err = s.FinishScanJob(ctx, jobID, "completed", 0, ""); err != nil {
		t.Fatalf("FinishScanJob: %v", err)
	}

	// Page 1: 1..50
	p1, err := s.ListScanErrorsPage(ctx, jobID, 50, 0)
	if err != nil {
		t.Fatalf("ListScanErrorsPage p1: %v", err)
	}
	if p1.Total != 135 || p1.RecordedTotal != 135 || p1.RunFailedCount != 135 || !p1.DetailAvailable {
		t.Fatalf("p1 metadata unexpected: total=%d recorded=%d runFailed=%d detailAvail=%v", p1.Total, p1.RecordedTotal, p1.RunFailedCount, p1.DetailAvailable)
	}
	if len(p1.Items) != 50 || p1.Items[0].FilePath != "Album/001.flac" || p1.Items[49].FilePath != "Album/050.flac" {
		t.Fatalf("p1 slice unexpected: len=%d first=%+v last=%+v", len(p1.Items), p1.Items[0], p1.Items[len(p1.Items)-1])
	}
	if p1.Items[0].ErrorCodeLabel != "元数据读取失败" {
		t.Fatalf("expected Chinese ErrorCodeLabel for metadata_failed, got %q", p1.Items[0].ErrorCodeLabel)
	}
	sumTotal := 0
	for _, rc := range p1.ReasonSummary {
		sumTotal += rc.Count
	}
	if sumTotal != 135 {
		t.Fatalf("ReasonSummary should cover all 135 errors, got %d (%+v)", sumTotal, p1.ReasonSummary)
	}

	// Page 2: 51..100
	p2, err := s.ListScanErrorsPage(ctx, jobID, 50, 50)
	if err != nil {
		t.Fatalf("ListScanErrorsPage p2: %v", err)
	}
	if len(p2.Items) != 50 || p2.Items[0].FilePath != "Album/051.flac" || p2.Items[49].FilePath != "Album/100.flac" {
		t.Fatalf("p2 slice unexpected: len=%d first=%s last=%s", len(p2.Items), p2.Items[0].FilePath, p2.Items[len(p2.Items)-1].FilePath)
	}

	// Page 3: 101..135 (explicitly verifying items #131-#135 are reachable!)
	p3, err := s.ListScanErrorsPage(ctx, jobID, 50, 100)
	if err != nil {
		t.Fatalf("ListScanErrorsPage p3: %v", err)
	}
	if p3.Total != 135 || len(p3.Items) != 35 || p3.Items[0].FilePath != "Album/101.flac" || p3.Items[30].FilePath != "Album/131.flac" || p3.Items[34].FilePath != "Album/135.flac" {
		t.Fatalf("p3 slice unexpected: total=%d len=%d first=%s last=%s", p3.Total, len(p3.Items), p3.Items[0].FilePath, p3.Items[len(p3.Items)-1].FilePath)
	}
	lastItem := p3.Items[34]
	if strings.Contains(lastItem.ErrorMessage, "secret-nas-token") || !strings.Contains(lastItem.ErrorMessage, "[REDACTED]") {
		t.Fatalf("expected read-boundary redaction on scan error, got %q", lastItem.ErrorMessage)
	}

	// Limit > 100 must be clamped to 100.
	clamped, err := s.ListScanErrorsPage(ctx, jobID, 500, 0)
	if err != nil {
		t.Fatalf("ListScanErrorsPage clamped: %v", err)
	}
	if clamped.Limit != 100 || len(clamped.Items) != 100 || clamped.Total != 135 {
		t.Fatalf("expected limit clamped to 100, got limit=%d len=%d total=%d", clamped.Limit, len(clamped.Items), clamped.Total)
	}

	// Non-existent job returns sql.ErrNoRows.
	if _, err = s.ListScanErrorsPage(ctx, 999999, 50, 0); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows for unknown scan_job_id, got %v", err)
	}
}

func TestRegularScanVsReleaseGroupRebuildDeduplicationAndPagination(t *testing.T) {
	ctx := context.Background()
	s, libID := openScanDiagTestStore(t)

	// 1. Clean regular full scan with 0 failed files.
	regJob, err := s.CreateScanJob(ctx, libID, "full")
	if err != nil {
		t.Fatalf("CreateScanJob(regular): %v", err)
	}
	if err = s.StartScanJob(ctx, regJob, 200); err != nil {
		t.Fatalf("StartScanJob(regular): %v", err)
	}
	if err = s.UpdateScanJob(ctx, regJob, 200, 0, 0, ""); err != nil {
		t.Fatalf("UpdateScanJob(regular): %v", err)
	}
	if err = s.FinishScanJob(ctx, regJob, "completed", 0, ""); err != nil {
		t.Fatalf("FinishScanJob(regular): %v", err)
	}

	// 2. Release group rebuild scan (also scan_type='full'!) with 135 failed files.
	rgJob, err := s.CreateScanJob(ctx, libID, "full")
	if err != nil {
		t.Fatalf("CreateScanJob(rg): %v", err)
	}
	if err = s.BeginReleaseGroupRebuild(ctx, rgJob); err != nil {
		t.Fatalf("BeginReleaseGroupRebuild: %v", err)
	}
	if err = s.StartScanJob(ctx, rgJob, 200); err != nil {
		t.Fatalf("StartScanJob(rg): %v", err)
	}
	for i := 1; i <= 135; i++ {
		if err = s.AddScanError(ctx, rgJob, fmt.Sprintf("RG/%03d.flac", i), "metadata_failed", "corrupt tag"); err != nil {
			t.Fatalf("AddScanError(rg %d): %v", i, err)
		}
	}
	if err = s.UpdateScanJob(ctx, rgJob, 65, 0, 135, ""); err != nil {
		t.Fatalf("UpdateScanJob(rg): %v", err)
	}
	if err = s.FinishScanJob(ctx, rgJob, "completed", 0, ""); err != nil {
		t.Fatalf("FinishScanJob(rg): %v", err)
	}
	if err = s.CompleteReleaseGroupRebuild(ctx); err != nil {
		t.Fatalf("CompleteReleaseGroupRebuild: %v", err)
	}

	// LatestScanJob remains backwards-compatible (returns the latest job overall, tagged as RG rebuild).
	latestAny, err := s.LatestScanJob(ctx)
	if err != nil {
		t.Fatalf("LatestScanJob: %v", err)
	}
	if latestAny.ID != rgJob || !latestAny.IsReleaseGroupRebuild || latestAny.ScanTypeLabel != "发行组身份重建" || latestAny.FailedFiles != 135 || latestAny.RecordedErrorCount != 135 {
		t.Fatalf("LatestScanJob unexpected: %+v", latestAny)
	}

	// LatestRegularScanJob & LatestFinishedRegularScanJob MUST exclude the RG rebuild and report 0 failed files!
	latestReg, err := s.LatestRegularScanJob(ctx)
	if err != nil {
		t.Fatalf("LatestRegularScanJob: %v", err)
	}
	if latestReg.ID != regJob || latestReg.IsReleaseGroupRebuild || latestReg.ScanTypeLabel != "全量扫描" || latestReg.FailedFiles != 0 || latestReg.RecordedErrorCount != 0 {
		t.Fatalf("LatestRegularScanJob should skip RG rebuild: %+v", latestReg)
	}
	latestFinReg, err := s.LatestFinishedRegularScanJob(ctx)
	if err != nil {
		t.Fatalf("LatestFinishedRegularScanJob: %v", err)
	}
	if latestFinReg.ID != regJob || latestFinReg.FailedFiles != 0 || latestFinReg.RecordedErrorCount != 0 {
		t.Fatalf("LatestFinishedRegularScanJob should report 0 failed files, got %+v", latestFinReg)
	}

	// ReleaseGroupRebuildState must report true total (135) without silent truncation at 100!
	rgState, err := s.ReleaseGroupRebuildState(ctx)
	if err != nil {
		t.Fatalf("ReleaseGroupRebuildState: %v", err)
	}
	if rgState.ScanJobID != rgJob || rgState.FailedFilesTotal != 135 || rgState.Status != "ready" {
		t.Fatalf("ReleaseGroupRebuildState unexpected: %+v", rgState)
	}
	rgCount, err := s.ReleaseGroupRebuildFailuresCount(ctx)
	if err != nil || rgCount != 135 {
		t.Fatalf("ReleaseGroupRebuildFailuresCount = %d, err = %v; want 135", rgCount, err)
	}

	// ReleaseGroupRebuildFailuresPage paginates all the way to items #131-#135!
	rgTail, err := s.ReleaseGroupRebuildFailuresPage(ctx, 50, 100)
	if err != nil {
		t.Fatalf("ReleaseGroupRebuildFailuresPage tail: %v", err)
	}
	if rgTail.Total != 135 || len(rgTail.Items) != 35 || rgTail.Items[30].FilePath != "RG/131.flac" || rgTail.Items[34].FilePath != "RG/135.flac" {
		t.Fatalf("rgTail unexpected: total=%d len=%d", rgTail.Total, len(rgTail.Items))
	}

	// ListRecentScanJobs includes both jobs clearly tagged.
	history, err := s.ListRecentScanJobs(ctx, 10, 0)
	if err != nil {
		t.Fatalf("ListRecentScanJobs: %v", err)
	}
	if history.Total != 2 || len(history.Items) != 2 {
		t.Fatalf("history unexpected: %+v", history)
	}
	if history.Items[0].ID != rgJob || !history.Items[0].IsReleaseGroupRebuild {
		t.Fatalf("history[0] should be RG rebuild: %+v", history.Items[0])
	}
	if history.Items[1].ID != regJob || history.Items[1].IsReleaseGroupRebuild {
		t.Fatalf("history[1] should be regular scan: %+v", history.Items[1])
	}
}

func TestCleanRegularScanSupersedesEarlierFailedRegularScan(t *testing.T) {
	ctx := context.Background()
	s, libID := openScanDiagTestStore(t)

	// Scan 1: regular incremental scan with 3 failed files.
	scan1, err := s.CreateScanJob(ctx, libID, "incremental")
	if err != nil {
		t.Fatalf("CreateScanJob scan1: %v", err)
	}
	if err = s.StartScanJob(ctx, scan1, 10); err != nil {
		t.Fatalf("StartScanJob scan1: %v", err)
	}
	for i := 1; i <= 3; i++ {
		if err = s.AddScanError(ctx, scan1, fmt.Sprintf("Bad/%d.flac", i), "import_failed", "sqlite constraint failed"); err != nil {
			t.Fatalf("AddScanError scan1/%d: %v", i, err)
		}
	}
	if err = s.UpdateScanJob(ctx, scan1, 7, 0, 3, ""); err != nil {
		t.Fatalf("UpdateScanJob scan1: %v", err)
	}
	if err = s.FinishScanJob(ctx, scan1, "completed", 0, ""); err != nil {
		t.Fatalf("FinishScanJob scan1: %v", err)
	}

	cur, err := s.LatestFinishedRegularScanJob(ctx)
	if err != nil || cur.ID != scan1 || cur.FailedFiles != 3 || cur.RecordedErrorCount != 3 {
		t.Fatalf("expected scan1 as current finished scan with 3 failures, got %+v err=%v", cur, err)
	}

	// Scan 2 starts running: LatestRegularScanJob is scan2 (running), but LatestFinishedRegularScanJob stays scan1!
	scan2, err := s.CreateScanJob(ctx, libID, "incremental")
	if err != nil {
		t.Fatalf("CreateScanJob scan2: %v", err)
	}
	if err = s.StartScanJob(ctx, scan2, 10); err != nil {
		t.Fatalf("StartScanJob scan2: %v", err)
	}
	latestReg, err := s.LatestRegularScanJob(ctx)
	if err != nil || latestReg.ID != scan2 || latestReg.Status != "running" {
		t.Fatalf("LatestRegularScanJob while scan2 running unexpected: %+v err=%v", latestReg, err)
	}
	finWhileRunning, err := s.LatestFinishedRegularScanJob(ctx)
	if err != nil || finWhileRunning.ID != scan1 || finWhileRunning.FailedFiles != 3 {
		t.Fatalf("LatestFinishedRegularScanJob should remain scan1 while scan2 runs, got %+v err=%v", finWhileRunning, err)
	}

	// Scan 2 finishes cleanly with 0 failures -> supersedes scan1 as current!
	if err = s.UpdateScanJob(ctx, scan2, 10, 0, 0, ""); err != nil {
		t.Fatalf("UpdateScanJob scan2: %v", err)
	}
	if err = s.FinishScanJob(ctx, scan2, "completed", 0, ""); err != nil {
		t.Fatalf("FinishScanJob scan2: %v", err)
	}

	finAfterClean, err := s.LatestFinishedRegularScanJob(ctx)
	if err != nil || finAfterClean.ID != scan2 || finAfterClean.FailedFiles != 0 || finAfterClean.RecordedErrorCount != 0 {
		t.Fatalf("clean scan2 should supersede scan1, got %+v err=%v", finAfterClean, err)
	}

	// Older scan1 remains accessible in ListRecentScanJobs and ListScanErrorsPage.
	hist, err := s.ListRecentScanJobs(ctx, 10, 0)
	if err != nil || hist.Total != 2 || len(hist.Items) != 2 {
		t.Fatalf("ListRecentScanJobs unexpected: %+v err=%v", hist, err)
	}
	if hist.Items[1].ID != scan1 || hist.Items[1].FailedFiles != 3 || hist.Items[1].RecordedErrorCount != 3 || hist.Items[1].ScanTypeLabel != "增量扫描" {
		t.Fatalf("older scan1 missing from history: %+v", hist.Items[1])
	}
	oldErrors, err := s.ListScanErrorsPage(ctx, scan1, 50, 0)
	if err != nil || oldErrors.Total != 3 || len(oldErrors.Items) != 3 {
		t.Fatalf("ListScanErrorsPage(scan1) unexpected: %+v err=%v", oldErrors, err)
	}

	// Scan 3: job-level S1 mount protection failure (status='failed') becomes current finished regular scan with sanitized ErrorMessage.
	scan3, err := s.CreateScanJob(ctx, libID, "incremental")
	if err != nil {
		t.Fatalf("CreateScanJob scan3: %v", err)
	}
	if err = s.FinishScanJob(ctx, scan3, "failed", 0, "scan discovered 0 files; refusing reconciliation (mount https://nas?api_key=secret-mount)"); err != nil {
		t.Fatalf("FinishScanJob scan3: %v", err)
	}
	finS1, err := s.LatestFinishedRegularScanJob(ctx)
	if err != nil || finS1.ID != scan3 || finS1.Status != "failed" || finS1.FailedFiles != 0 {
		t.Fatalf("S1 failed scan3 should be current finished regular scan, got %+v err=%v", finS1, err)
	}
	if strings.Contains(finS1.ErrorMessage, "secret-mount") || !strings.Contains(finS1.ErrorMessage, "[REDACTED]") {
		t.Fatalf("expected sanitized scan_jobs.error_message, got %q", finS1.ErrorMessage)
	}
}

func TestConsecutiveReleaseGroupRebuildsNeverPolluteRegularScans(t *testing.T) {
	ctx := context.Background()
	s, libID := openScanDiagTestStore(t)

	// 1. Clean regular full scan (0 failures).
	regJob, err := s.CreateScanJob(ctx, libID, "full")
	if err != nil {
		t.Fatalf("CreateScanJob regular: %v", err)
	}
	if err = s.StartScanJob(ctx, regJob, 100); err != nil {
		t.Fatalf("StartScanJob regular: %v", err)
	}
	if err = s.UpdateScanJob(ctx, regJob, 100, 0, 0, ""); err != nil {
		t.Fatalf("UpdateScanJob regular: %v", err)
	}
	if err = s.FinishScanJob(ctx, regJob, "completed", 0, ""); err != nil {
		t.Fatalf("FinishScanJob regular: %v", err)
	}

	// 2. First RG rebuild fails on 12 files and finishes.
	rgJob1, err := s.CreateScanJob(ctx, libID, "full")
	if err != nil {
		t.Fatalf("CreateScanJob rg1: %v", err)
	}
	if err = s.BeginReleaseGroupRebuild(ctx, rgJob1); err != nil {
		t.Fatalf("BeginReleaseGroupRebuild rg1: %v", err)
	}
	if err = s.StartScanJob(ctx, rgJob1, 100); err != nil {
		t.Fatalf("StartScanJob rg1: %v", err)
	}
	for i := 1; i <= 12; i++ {
		if err = s.AddScanError(ctx, rgJob1, fmt.Sprintf("RG1/%02d.flac", i), "metadata_failed", "bad tag"); err != nil {
			t.Fatalf("AddScanError rg1/%d: %v", i, err)
		}
	}
	if err = s.UpdateScanJob(ctx, rgJob1, 88, 0, 12, ""); err != nil {
		t.Fatalf("UpdateScanJob rg1: %v", err)
	}
	if err = s.FinishScanJob(ctx, rgJob1, "completed", 0, ""); err != nil {
		t.Fatalf("FinishScanJob rg1: %v", err)
	}
	if err = s.CompleteReleaseGroupRebuild(ctx); err != nil {
		t.Fatalf("CompleteReleaseGroupRebuild rg1: %v", err)
	}

	// 3. Second RG rebuild starts & finishes (overwriting singleton release_group_rebuild.scan_job_id!).
	rgJob2, err := s.CreateScanJob(ctx, libID, "full")
	if err != nil {
		t.Fatalf("CreateScanJob rg2: %v", err)
	}
	if err = s.BeginReleaseGroupRebuild(ctx, rgJob2); err != nil {
		t.Fatalf("BeginReleaseGroupRebuild rg2: %v", err)
	}
	if err = s.StartScanJob(ctx, rgJob2, 100); err != nil {
		t.Fatalf("StartScanJob rg2: %v", err)
	}
	if err = s.UpdateScanJob(ctx, rgJob2, 100, 0, 0, ""); err != nil {
		t.Fatalf("UpdateScanJob rg2: %v", err)
	}
	if err = s.FinishScanJob(ctx, rgJob2, "completed", 0, ""); err != nil {
		t.Fatalf("FinishScanJob rg2: %v", err)
	}
	if err = s.CompleteReleaseGroupRebuild(ctx); err != nil {
		t.Fatalf("CompleteReleaseGroupRebuild rg2: %v", err)
	}

	// First RG rebuild MUST still be recognized as IsReleaseGroupRebuild=true even though
	// release_group_rebuild.scan_job_id now points to rgJob2!
	gotRG1, err := s.ScanJobByID(ctx, rgJob1)
	if err != nil {
		t.Fatalf("ScanJobByID(rg1): %v", err)
	}
	if !gotRG1.IsReleaseGroupRebuild || gotRG1.ScanTypeLabel != "发行组身份重建" {
		t.Fatalf("first RG rebuild lost RG flag after second RG rebuild: %+v", gotRG1)
	}

	// LatestRegularScanJob & LatestFinishedRegularScanJob MUST still point to regJob (0 failures),
	// NOT rgJob1 with its 12 failed files!
	latestReg, err := s.LatestRegularScanJob(ctx)
	if err != nil {
		t.Fatalf("LatestRegularScanJob: %v", err)
	}
	if latestReg.ID != regJob || latestReg.IsReleaseGroupRebuild || latestReg.FailedFiles != 0 {
		t.Fatalf("LatestRegularScanJob polluted by earlier RG rebuild: %+v", latestReg)
	}
	latestFinReg, err := s.LatestFinishedRegularScanJob(ctx)
	if err != nil {
		t.Fatalf("LatestFinishedRegularScanJob: %v", err)
	}
	if latestFinReg.ID != regJob || latestFinReg.IsReleaseGroupRebuild || latestFinReg.FailedFiles != 0 || latestFinReg.RecordedErrorCount != 0 {
		t.Fatalf("LatestFinishedRegularScanJob polluted by earlier RG rebuild: %+v", latestFinReg)
	}

	// Recent scan history preserves RG labels on BOTH rgJob2 and rgJob1.
	history, err := s.ListRecentScanJobs(ctx, 10, 0)
	if err != nil {
		t.Fatalf("ListRecentScanJobs: %v", err)
	}
	if history.Total != 3 || len(history.Items) != 3 {
		t.Fatalf("history unexpected: %+v", history)
	}
	if history.Items[0].ID != rgJob2 || !history.Items[0].IsReleaseGroupRebuild {
		t.Fatalf("history[0] should be rgJob2: %+v", history.Items[0])
	}
	if history.Items[1].ID != rgJob1 || !history.Items[1].IsReleaseGroupRebuild {
		t.Fatalf("history[1] should remain tagged as RG rebuild: %+v", history.Items[1])
	}
	if history.Items[2].ID != regJob || history.Items[2].IsReleaseGroupRebuild {
		t.Fatalf("history[2] should be regular scan: %+v", history.Items[2])
	}
}

