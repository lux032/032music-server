package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lux032/032music-server/internal/metadata"
)

func openAIReviewDiagTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "aireview_diag.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err = s.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return s
}

func TestAIReviewRunFailedItemsUpsertDeleteCountAndResume(t *testing.T) {
	ctx := context.Background()
	s := openAIReviewDiagTestStore(t)

	run, err := s.CreateAIReviewRun(ctx, "works_all", false, 3)
	if err != nil {
		t.Fatalf("CreateAIReviewRun: %v", err)
	}
	if run.Failed != 0 || run.RecordedFailedCount != 0 || !run.DetailAvailable {
		t.Fatalf("initial run unexpected: %+v", run)
	}

	// Upsert 2 failed items with sensitive credentials in raw errors.
	if err = s.UpsertAIReviewRunFailedItem(ctx, run.ID, AITargetWorkMatch, 101, "POST https://api.example/v1?api_key=sk-secret-111 failed: context deadline exceeded after 30s"); err != nil {
		t.Fatalf("Upsert 1: %v", err)
	}
	if err = s.UpsertAIReviewRunFailedItem(ctx, run.ID, AITargetWorkMatch, 102, "Authorization: Bearer super-secret-tok HTTP 429 too many requests"); err != nil {
		t.Fatalf("Upsert 2: %v", err)
	}

	cnt, err := s.CountAIReviewRunFailedItems(ctx, run.ID)
	if err != nil || cnt != 2 {
		t.Fatalf("CountAIReviewRunFailedItems = %d, err = %v; want 2", cnt, err)
	}
	gotRun, err := s.AIReviewRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("AIReviewRunByID: %v", err)
	}
	if gotRun.Failed != 2 || gotRun.RecordedFailedCount != 2 || !gotRun.DetailAvailable {
		t.Fatalf("gotRun after 2 upserts = %+v", gotRun)
	}

	// Upsert same (run_id, target_kind, target_id) updates error in place without duplicating.
	if err = s.UpsertAIReviewRunFailedItem(ctx, run.ID, AITargetWorkMatch, 101, "HTTP 502 bad gateway"); err != nil {
		t.Fatalf("Upsert duplicate: %v", err)
	}
	cnt, err = s.CountAIReviewRunFailedItems(ctx, run.ID)
	if err != nil || cnt != 2 {
		t.Fatalf("count after upsert conflict = %d, err = %v; want 2", cnt, err)
	}

	// Verify credentials were sanitized on write.
	var storedErr string
	if err = s.db.QueryRowContext(ctx, `SELECT error FROM ai_review_run_items WHERE run_id=? AND target_kind=? AND target_id=?`, run.ID, AITargetWorkMatch, 102).Scan(&storedErr); err != nil {
		t.Fatalf("query stored error: %v", err)
	}
	if strings.Contains(storedErr, "super-secret-tok") || !strings.Contains(storedErr, "[REDACTED]") {
		t.Fatalf("expected credential redacted on write, got %q", storedErr)
	}

	// Pause + Resume must preserve Failed == COUNT(ai_review_run_items) and return the updated run atomically.
	if err = s.PauseAIReviewRun(ctx, run.ID); err != nil {
		t.Fatalf("PauseAIReviewRun: %v", err)
	}
	resumed, affected, err := s.ResumeAIReviewRun(ctx, run.ID, 3)
	if err != nil || affected != 1 {
		t.Fatalf("ResumeAIReviewRun = %+v, %d, %v; want affected=1, nil", resumed, affected, err)
	}
	if resumed.Status != "running" || resumed.Failed != 2 || resumed.RecordedFailedCount != 2 || !resumed.DetailAvailable {
		t.Fatalf("resumed run returned from transaction unexpected: %+v", resumed)
	}
	// Second resume while already running must report affected=0 cleanly.
	if _, affected2, err2 := s.ResumeAIReviewRun(ctx, run.ID, 3); err2 != nil || affected2 != 0 {
		t.Fatalf("ResumeAIReviewRun(already running) = %d, %v; want 0, nil", affected2, err2)
	}
	gotRun, err = s.AIReviewRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("AIReviewRunByID after resume: %v", err)
	}
	if gotRun.Status != "running" || gotRun.Failed != 2 || gotRun.RecordedFailedCount != 2 || !gotRun.DetailAvailable {
		t.Fatalf("resumed run in DB lost failed count: %+v", gotRun)
	}

	// Verify O(1) delta helpers: duplicate upsert returns inserted=false, clear returns deleted=true then false.
	insertedDup, err := s.RecordAIReviewRunFailedItem(ctx, run.ID, AITargetWorkMatch, 101, "HTTP 503 service unavailable")
	if err != nil || insertedDup {
		t.Fatalf("RecordAIReviewRunFailedItem(dup) = %v, %v; want false, nil", insertedDup, err)
	}
	insertedNew, err := s.RecordAIReviewRunFailedItem(ctx, run.ID, AITargetWorkMatch, 103, "HTTP 504 gateway timeout")
	if err != nil || !insertedNew {
		t.Fatalf("RecordAIReviewRunFailedItem(new) = %v, %v; want true, nil", insertedNew, err)
	}
	deletedNew, err := s.ClearAIReviewRunFailedItem(ctx, run.ID, AITargetWorkMatch, 103)
	if err != nil || !deletedNew {
		t.Fatalf("ClearAIReviewRunFailedItem(existing) = %v, %v; want true, nil", deletedNew, err)
	}
	deletedAgain, err := s.ClearAIReviewRunFailedItem(ctx, run.ID, AITargetWorkMatch, 103)
	if err != nil || deletedAgain {
		t.Fatalf("ClearAIReviewRunFailedItem(absent) = %v, %v; want false, nil", deletedAgain, err)
	}

	// Delete 1 failed item (as on retry success): count drops to 1 and syncs run.Failed.
	if err = s.DeleteAIReviewRunFailedItem(ctx, run.ID, AITargetWorkMatch, 101); err != nil {
		t.Fatalf("DeleteAIReviewRunFailedItem: %v", err)
	}
	// Deleting a non-existent item is a safe no-op.
	if err = s.DeleteAIReviewRunFailedItem(ctx, run.ID, AITargetWorkMatch, 999); err != nil {
		t.Fatalf("DeleteAIReviewRunFailedItem(non-existent): %v", err)
	}
	gotRun, err = s.AIReviewRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("AIReviewRunByID after delete: %v", err)
	}
	if gotRun.Failed != 1 || gotRun.RecordedFailedCount != 1 {
		t.Fatalf("expected Failed=1, RecordedFailedCount=1 after delete, got %+v", gotRun)
	}

	// Finish with sensitive error_message must sanitize both on write and read.
	if err = s.FinishAIReviewRun(ctx, run.ID, "failed", "OpenAI HTTP 401 https://api.openai.com/v1?api_key=sk-fatal-999"); err != nil {
		t.Fatalf("FinishAIReviewRun: %v", err)
	}
	finished, err := s.AIReviewRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("AIReviewRunByID after finish: %v", err)
	}
	if strings.Contains(finished.ErrorMessage, "sk-fatal-999") || !strings.Contains(finished.ErrorMessage, "[REDACTED]") {
		t.Fatalf("expected sanitized fatal ErrorMessage, got %q", finished.ErrorMessage)
	}
	if finished.FinishedAt == "" {
		t.Fatalf("expected non-empty FinishedAt")
	}
}

func TestListAIReviewRunsAndLegacyDetailAvailable(t *testing.T) {
	ctx := context.Background()
	s := openAIReviewDiagTestStore(t)

	// Run 1: legacy pre-101 run with failed=4 and 0 persisted items.
	legacyRun, err := s.CreateAIReviewRun(ctx, "artists_all", false, 10)
	if err != nil {
		t.Fatalf("create legacy run: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE ai_review_runs SET status='completed',processed=10,skipped=2,failed=4,finished_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, legacyRun.ID); err != nil {
		t.Fatalf("simulate legacy run: %v", err)
	}

	// Run 2: modern run with 1 failed item recorded.
	modernRun, err := s.CreateAIReviewRun(ctx, "artist_matches", false, 5)
	if err != nil {
		t.Fatalf("create modern run: %v", err)
	}
	if err = s.UpsertAIReviewRunFailedItem(ctx, modernRun.ID, AITargetArtistMatch, 1, "timeout after 30s"); err != nil {
		t.Fatalf("upsert failed item: %v", err)
	}
	if err = s.FinishAIReviewRun(ctx, modernRun.ID, "completed", ""); err != nil {
		t.Fatalf("finish modern run: %v", err)
	}

	// Run 3: clean works run with 0 failures.
	worksRun, err := s.CreateAIReviewRun(ctx, "works_all", false, 4)
	if err != nil {
		t.Fatalf("create works run: %v", err)
	}
	if err = s.FinishAIReviewRun(ctx, worksRun.ID, "completed", ""); err != nil {
		t.Fatalf("finish works run: %v", err)
	}

	// Scope-filtered list for artist scopes returns [modernRun, legacyRun].
	artistRuns, err := s.ListAIReviewRuns(ctx, []string{"artists_all", "artist_matches"}, 10)
	if err != nil {
		t.Fatalf("ListAIReviewRuns(artist): %v", err)
	}
	if len(artistRuns) != 2 {
		t.Fatalf("expected 2 artist runs, got %d: %+v", len(artistRuns), artistRuns)
	}
	if artistRuns[0].ID != modernRun.ID || artistRuns[0].Failed != 1 || artistRuns[0].RecordedFailedCount != 1 || !artistRuns[0].DetailAvailable {
		t.Fatalf("artistRuns[0] unexpected: %+v", artistRuns[0])
	}
	if artistRuns[1].ID != legacyRun.ID || artistRuns[1].Failed != 4 || artistRuns[1].RecordedFailedCount != 0 || artistRuns[1].DetailAvailable {
		t.Fatalf("artistRuns[1] legacy run must have DetailAvailable=false: %+v", artistRuns[1])
	}
	if artistRuns[1].Skipped != 2 || artistRuns[1].CreatedAt == "" || artistRuns[1].FinishedAt == "" {
		t.Fatalf("artistRuns[1] missing metadata: %+v", artistRuns[1])
	}

	// Legacy run failed items page explicitly reports DetailAvailable=false and RunFailedCount=4.
	legacyPage, err := s.ListAIReviewRunFailedItems(ctx, legacyRun.ID, 20, 0)
	if err != nil {
		t.Fatalf("ListAIReviewRunFailedItems(legacy): %v", err)
	}
	if legacyPage.DetailAvailable || legacyPage.RunFailedCount != 4 || legacyPage.RecordedTotal != 0 || legacyPage.Total != 0 || len(legacyPage.Items) != 0 {
		t.Fatalf("legacyPage unexpected: %+v", legacyPage)
	}

	// Empty scopes returns all runs newest-first.
	allRuns, err := s.ListAIReviewRuns(ctx, nil, 10)
	if err != nil {
		t.Fatalf("ListAIReviewRuns(all): %v", err)
	}
	if len(allRuns) != 3 || allRuns[0].ID != worksRun.ID || !allRuns[0].DetailAvailable {
		t.Fatalf("allRuns unexpected: %+v", allRuns)
	}

	// Non-existent run returns sql.ErrNoRows.
	if _, err = s.ListAIReviewRunFailedItems(ctx, 999999, 20, 0); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows for unknown run, got %v", err)
	}
}

func TestAIReviewRunFailedItemsEntityJoinResolutionAndLiveStatus(t *testing.T) {
	ctx := context.Background()
	s := openAIReviewDiagTestStore(t)

	if err := s.EnsureLibrary(ctx, "Music", "/music"); err != nil {
		t.Fatalf("EnsureLibrary: %v", err)
	}
	lib, err := s.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatalf("LibraryByRoot: %v", err)
	}
	if err = s.ImportTrack(ctx, ImportInput{
		LibraryID:    lib.ID,
		RelativePath: "A/01.flac",
		FileSize:     100,
		ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title:        "残響散歌",
			Album:        "Amore (初回盤)",
			Artists:      []string{"ReoNa"},
			AlbumArtists: []string{"ReoNa"},
			Composer:     "澤野弘之",
			Lyricist:     "Alice, Lorien",
			DiscNumber:   1,
			TrackNumber:  1,
		},
	}); err != nil {
		t.Fatalf("ImportTrack: %v", err)
	}

	albums, err := s.ListAlbums(ctx, Filters{})
	if err != nil || len(albums) != 1 {
		t.Fatalf("ListAlbums: %v %+v", err, albums)
	}
	albumID := albums[0].ID

	tracks, err := s.ListTracks(ctx, Filters{})
	if err != nil || len(tracks) != 1 {
		t.Fatalf("ListTracks: %v %+v", err, tracks)
	}
	trackID := tracks[0].ID

	var performerID, composerID, compositeID int64
	artists, err := s.ArtistsForMatching(ctx)
	if err != nil {
		t.Fatalf("ArtistsForMatching: %v", err)
	}
	for _, a := range artists {
		switch a.Name {
		case "ReoNa":
			performerID = a.ID
		case "澤野弘之":
			composerID = a.ID
		case "Alice, Lorien":
			compositeID = a.ID
		}
	}
	if performerID == 0 || composerID == 0 || compositeID == 0 {
		t.Fatalf("missing expected artists: performer=%d composer=%d composite=%d", performerID, composerID, compositeID)
	}

	// Seed pending candidates for album, track, work, performer, composer, and series suggestion.
	if err = s.SaveAlbumSubjectCandidates(ctx, albumID, []AlbumSubjectCandidate{{
		ExternalID: "1001", Title: "Amore", Artist: "ReoNa", Score: 80,
		Tieups: []BangumiTieup{{SubjectID: 9001, Title: "Work Anime", Type: "anime", Role: "op"}},
	}}); err != nil {
		t.Fatalf("SaveAlbumSubjectCandidates: %v", err)
	}
	if err = s.SaveTrackSubjectCandidates(ctx, trackID, []TrackSubjectCandidate{{
		ExternalID: "2001", Title: "残響散歌", Artist: "ReoNa", MatchKind: "exact",
		Tieups: []BangumiTieup{{SubjectID: 9002, Title: "鬼滅の刃", Type: "anime", Role: "op"}},
	}}); err != nil {
		t.Fatalf("SaveTrackSubjectCandidates: %v", err)
	}

	workA, err := s.CreateWork(ctx, WorkInput{Title: "轻音少女", Type: "anime", Year: 2009})
	if err != nil {
		t.Fatalf("CreateWork A: %v", err)
	}
	workB, err := s.CreateWork(ctx, WorkInput{Title: "轻音少女 第二季", Type: "anime", Year: 2010})
	if err != nil {
		t.Fatalf("CreateWork B: %v", err)
	}
	if err = s.ReplaceWorkMatchCandidates(ctx, workA.ID, []WorkMatchCandidate{{
		WorkID: workA.ID, Source: "bangumi", ExternalID: "1424", Title: "けいおん！", Type: "anime", Score: 78,
	}}); err != nil {
		t.Fatalf("ReplaceWorkMatchCandidates: %v", err)
	}
	if err = s.ReplaceArtistCandidatesForSources(ctx, performerID, []ArtistCandidate{{
		Source: "musicbrainz", ExternalID: "mb-reona", DisplayName: "ReoNa", Score: 90,
	}}, []string{"musicbrainz"}); err != nil {
		t.Fatalf("ReplaceArtistCandidates performer: %v", err)
	}
	if err = s.ReplaceArtistCandidatesForSources(ctx, composerID, []ArtistCandidate{{
		Source: "musicbrainz", ExternalID: "mb-sawano", DisplayName: "澤野弘之", Score: 90,
	}}, []string{"musicbrainz"}); err != nil {
		t.Fatalf("ReplaceArtistCandidates composer: %v", err)
	}
	if err = s.ReplaceSeriesSuggestions(ctx, 0, []SeriesSuggestionInput{{
		WorkA: workA.ID, WorkB: workB.ID, SubjectA: 1424, SubjectB: 3774, RelationAB: "续集", RelationBA: "前传", Kind: "sequel",
	}}, []int64{workA.ID, workB.ID}); err != nil {
		t.Fatalf("ReplaceSeriesSuggestions: %v", err)
	}
	suggIDs, err := s.PendingSeriesSuggestionIDs(ctx)
	if err != nil || len(suggIDs) != 1 {
		t.Fatalf("PendingSeriesSuggestionIDs: %v %+v", err, suggIDs)
	}
	suggID := suggIDs[0]

	run, err := s.CreateAIReviewRun(ctx, "works_all", false, 7)
	if err != nil {
		t.Fatalf("CreateAIReviewRun: %v", err)
	}

	// Insert failures for all 6 target kinds (including both performer & backstage artist_match).
	seedFailures := []struct {
		kind string
		id   int64
		err  string
	}{
		{AITargetAlbumSubject, albumID, "context deadline exceeded after 60s while querying websearch"},
		{AITargetTrackSubject, trackID, "HTTP 429 too many requests"},
		{AITargetWorkMatch, workA.ID, "OpenAI HTTP 401 unauthorized"},
		{AITargetArtistMatch, performerID, "context deadline exceeded after 30s"},
		{AITargetArtistMatch, composerID, "invalid character '<' looking for beginning of value"},
		{AITargetCreditSplit, compositeID, "HTTP 429 rate limit exceeded"},
		{AITargetSeriesSuggestion, suggID, "timeout while calling model"},
	}
	for _, sf := range seedFailures {
		if err = s.UpsertAIReviewRunFailedItem(ctx, run.ID, sf.kind, sf.id, sf.err); err != nil {
			t.Fatalf("Upsert %s/%d: %v", sf.kind, sf.id, err)
		}
	}
	// Simulate an unsanitized legacy/direct row to verify DTO read-boundary redaction too.
	if _, err = s.db.ExecContext(ctx, `UPDATE ai_review_run_items SET error='https://api.example/v1?api_key=leak-read-999 timeout after 15s' WHERE run_id=? AND target_kind=? AND target_id=?`, run.ID, AITargetSeriesSuggestion, suggID); err != nil {
		t.Fatalf("inject raw error: %v", err)
	}

	// Fetch page 1 (limit=3, offset=0) and verify ReasonSummary covers ALL 7 items.
	page1, err := s.ListAIReviewRunFailedItems(ctx, run.ID, 3, 0)
	if err != nil {
		t.Fatalf("ListAIReviewRunFailedItems page1: %v", err)
	}
	if page1.Total != 7 || page1.RecordedTotal != 7 || page1.RunFailedCount != 7 || !page1.DetailAvailable {
		t.Fatalf("page1 metadata unexpected: %+v", page1)
	}
	if len(page1.Items) != 3 {
		t.Fatalf("expected 3 items on page1, got %d", len(page1.Items))
	}
	summarySum := 0
	for _, rc := range page1.ReasonSummary {
		summarySum += rc.Count
	}
	if summarySum != 7 {
		t.Fatalf("ReasonSummary should sum across all 7 items, got %d (%+v)", summarySum, page1.ReasonSummary)
	}

	// Fetch full list (limit=50, offset=0) and verify real JOIN titles, URLs, IsPerformer, and Resolved=false.
	full, err := s.ListAIReviewRunFailedItems(ctx, run.ID, 50, 0)
	if err != nil {
		t.Fatalf("ListAIReviewRunFailedItems full: %v", err)
	}
	if len(full.Items) != 7 {
		t.Fatalf("expected 7 items, got %d", len(full.Items))
	}

	byKey := map[string]AIReviewRunFailedItem{}
	for _, it := range full.Items {
		byKey[fmt.Sprintf("%s:%d", it.TargetKind, it.TargetID)] = it
	}

	albIt := byKey[fmt.Sprintf("%s:%d", AITargetAlbumSubject, albumID)]
	if albIt.Title != "Amore (初回盤)" || albIt.EntityKind != "album" || albIt.URL != fmt.Sprintf("/admin/albums/%d", albumID) || albIt.Resolved {
		t.Fatalf("album item unexpected: %+v", albIt)
	}

	trkIt := byKey[fmt.Sprintf("%s:%d", AITargetTrackSubject, trackID)]
	if trkIt.Title != "残響散歌" || trkIt.EntityKind != "track" || trkIt.URL != fmt.Sprintf("/admin/albums/%d", albumID) || trkIt.Resolved {
		t.Fatalf("track item unexpected: %+v", trkIt)
	}

	wrkIt := byKey[fmt.Sprintf("%s:%d", AITargetWorkMatch, workA.ID)]
	if wrkIt.Title != "轻音少女" || wrkIt.EntityKind != "work" || wrkIt.URL != fmt.Sprintf("/admin/works/%d", workA.ID) || wrkIt.Resolved || wrkIt.ReasonKind != DiagnosticReasonAuth401 || wrkIt.RepairURL != "/admin/settings/ai" {
		t.Fatalf("work item unexpected: %+v", wrkIt)
	}

	perfIt := byKey[fmt.Sprintf("%s:%d", AITargetArtistMatch, performerID)]
	if perfIt.Title != "ReoNa" || perfIt.EntityKind != "artist" || !perfIt.IsPerformer || perfIt.URL != fmt.Sprintf("/admin/artists/%d?view=profile", performerID) || perfIt.Resolved {
		t.Fatalf("performer artist item unexpected: %+v", perfIt)
	}

	compIt := byKey[fmt.Sprintf("%s:%d", AITargetArtistMatch, composerID)]
	if compIt.Title != "澤野弘之" || compIt.EntityKind != "artist" || compIt.IsPerformer || compIt.URL != fmt.Sprintf("/admin/credits/%d", composerID) || compIt.Resolved {
		t.Fatalf("backstage composer item unexpected: %+v", compIt)
	}

	splitIt := byKey[fmt.Sprintf("%s:%d", AITargetCreditSplit, compositeID)]
	if splitIt.Title != "Alice, Lorien" || splitIt.EntityKind != "artist" || splitIt.IsPerformer || splitIt.URL != fmt.Sprintf("/admin/credits/%d", compositeID) || splitIt.Resolved {
		t.Fatalf("credit split item unexpected: %+v", splitIt)
	}

	suggIt := byKey[fmt.Sprintf("%s:%d", AITargetSeriesSuggestion, suggID)]
	if suggIt.Title != "轻音少女 ↔ 轻音少女 第二季" || suggIt.EntityKind != "series_suggestion" || suggIt.URL != "/admin/work-review?tab=series" || suggIt.Resolved {
		t.Fatalf("series suggestion item unexpected: %+v", suggIt)
	}
	if strings.Contains(suggIt.Error, "leak-read-999") || !strings.Contains(suggIt.Error, "[REDACTED]") {
		t.Fatalf("read-boundary sanitization failed: %q", suggIt.Error)
	}

	// Now resolve items in DB and verify live Resolved=true detection!
	if _, err = s.db.ExecContext(ctx, `UPDATE album_subject_candidates SET status='confirmed' WHERE album_id=?`, albumID); err != nil {
		t.Fatalf("resolve album candidate: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE track_subject_candidates SET status='rejected' WHERE track_id=?`, trackID); err != nil {
		t.Fatalf("resolve track candidate: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE work_match_candidates SET status='confirmed' WHERE work_id=?`, workA.ID); err != nil {
		t.Fatalf("resolve work candidate: %v", err)
	}
	perfCands, _ := s.ArtistCandidates(ctx, performerID)
	if _, _, err = s.ConfirmArtistCandidateByAI(ctx, performerID, perfCands[0].ID); err != nil {
		t.Fatalf("confirm performer candidate: %v", err)
	}
	if err = s.ExemptCompositeArtist(ctx, compositeID, "single unit"); err != nil {
		t.Fatalf("exempt composite artist: %v", err)
	}
	if _, err = s.db.ExecContext(ctx, `DELETE FROM work_series_suggestions WHERE id=?`, suggID); err != nil {
		t.Fatalf("resolve series suggestion: %v", err)
	}

	after, err := s.ListAIReviewRunFailedItems(ctx, run.ID, 50, 0)
	if err != nil {
		t.Fatalf("ListAIReviewRunFailedItems after resolve: %v", err)
	}
	afterByKey := map[string]AIReviewRunFailedItem{}
	for _, it := range after.Items {
		afterByKey[fmt.Sprintf("%s:%d", it.TargetKind, it.TargetID)] = it
	}
	if !afterByKey[fmt.Sprintf("%s:%d", AITargetAlbumSubject, albumID)].Resolved {
		t.Fatalf("expected album_subject resolved=true")
	}
	if !afterByKey[fmt.Sprintf("%s:%d", AITargetTrackSubject, trackID)].Resolved {
		t.Fatalf("expected track_subject resolved=true")
	}
	if !afterByKey[fmt.Sprintf("%s:%d", AITargetWorkMatch, workA.ID)].Resolved {
		t.Fatalf("expected work_match resolved=true")
	}
	if !afterByKey[fmt.Sprintf("%s:%d", AITargetArtistMatch, performerID)].Resolved {
		t.Fatalf("expected confirmed artist_match resolved=true")
	}
	if afterByKey[fmt.Sprintf("%s:%d", AITargetArtistMatch, composerID)].Resolved {
		t.Fatalf("expected still-pending composer artist_match resolved=false")
	}
	if !afterByKey[fmt.Sprintf("%s:%d", AITargetCreditSplit, compositeID)].Resolved {
		t.Fatalf("expected exempted credit_split resolved=true")
	}
	if !afterByKey[fmt.Sprintf("%s:%d", AITargetSeriesSuggestion, suggID)].Resolved {
		t.Fatalf("expected deleted series_suggestion resolved=true")
	}
}
