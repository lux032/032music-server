package storage

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/lux032/032music-server/internal/metadata"
)

func openReviewHubTestStore(t *testing.T) (*Store, int64) {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "review_hub.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate store: %v", err)
	}
	if err := store.EnsureLibrary(context.Background(), "TestLib", "/music"); err != nil {
		t.Fatalf("ensure library: %v", err)
	}
	var libID int64
	if err := store.db.QueryRowContext(context.Background(), `SELECT id FROM libraries LIMIT 1`).Scan(&libID); err != nil {
		t.Fatalf("query library id: %v", err)
	}
	return store, libID
}

func TestReviewHubCountsMatchDedicatedWorkbenches(t *testing.T) {
	ctx := context.Background()
	store, libID := openReviewHubTestStore(t)

	// Import tracks creating regular artists + composite artist + albums.
	tracks := []ImportInput{
		{
			LibraryID: libID, RelativePath: "A/01.flac", FileSize: 100, ModifiedAtNS: 1,
			Metadata: metadata.AudioMetadata{Title: "Song A", Album: "Album A", Artists: []string{"Regular One"}, AlbumArtists: []string{"Regular One"}, TrackNumber: 1, DiscNumber: 1},
		},
		{
			LibraryID: libID, RelativePath: "B/01.flac", FileSize: 100, ModifiedAtNS: 2,
			Metadata: metadata.AudioMetadata{Title: "Song B", Album: "Album B", Artists: []string{"Owner Artist"}, AlbumArtists: []string{"Owner Artist"}, TrackNumber: 1, DiscNumber: 1},
		},
		{
			LibraryID: libID, RelativePath: "C/01.flac", FileSize: 100, ModifiedAtNS: 3,
			Metadata: metadata.AudioMetadata{Title: "Song C", Album: "Album C", Artists: []string{"Alpha feat. Beta"}, AlbumArtists: []string{"Alpha feat. Beta"}, TrackNumber: 1, DiscNumber: 1},
		},
		{
			LibraryID: libID, RelativePath: "D/01.flac", FileSize: 100, ModifiedAtNS: 4,
			Metadata: metadata.AudioMetadata{Title: "Song D", Album: "Album D", Artists: []string{"Every Little Thing"}, AlbumArtists: []string{"Every Little Thing"}, TrackNumber: 1, DiscNumber: 1},
		},
		{
			LibraryID: libID, RelativePath: "E/01.flac", FileSize: 100, ModifiedAtNS: 5,
			Metadata: metadata.AudioMetadata{Title: "Song E", Album: "Album E", Artists: []string{"Merged Alias"}, AlbumArtists: []string{"Merged Alias"}, TrackNumber: 1, DiscNumber: 1},
		},
	}
	for _, in := range tracks {
		if err := store.ImportTrack(ctx, in); err != nil {
			t.Fatalf("import %s: %v", in.RelativePath, err)
		}
	}

	artistID := func(name string) int64 {
		t.Helper()
		var id int64
		if err := store.db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name=?`, name).Scan(&id); err != nil {
			t.Fatalf("artist %q: %v", name, err)
		}
		return id
	}
	albumID := func(title string) int64 {
		t.Helper()
		var id int64
		if err := store.db.QueryRowContext(ctx, `SELECT id FROM albums WHERE title=?`, title).Scan(&id); err != nil {
			t.Fatalf("album %q: %v", title, err)
		}
		return id
	}
	trackID := func(title string) int64 {
		t.Helper()
		var id int64
		if err := store.db.QueryRowContext(ctx, `SELECT id FROM tracks WHERE title=?`, title).Scan(&id); err != nil {
			t.Fatalf("track %q: %v", title, err)
		}
		return id
	}

	regID := artistID("Regular One")
	ownerID := artistID("Owner Artist")
	compID := artistID("Alpha feat. Beta")
	exemptID := artistID("Every Little Thing")
	mergedID := artistID("Merged Alias")

	// Exempt "Every Little Thing" as a single artist so it stays in identity review, not composite.
	if err := store.ExemptCompositeArtist(ctx, exemptID, "unit"); err != nil {
		t.Fatalf("exempt composite: %v", err)
	}
	// Mark Merged Alias as merged into Owner Artist; its candidates MUST NOT count.
	if _, err := store.db.ExecContext(ctx, `UPDATE artists SET merged_into_artist_id=? WHERE id=?`, ownerID, mergedID); err != nil {
		t.Fatalf("merge artist: %v", err)
	}
	// Bind Owner Artist to mbid-owner so Regular One's candidate creates a real conflict.
	if _, err := store.db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id,source,external_id,display_name,raw_json,fetched_at) VALUES(?,?,?,?, '{}', '2026-11-28T00:00:00Z')`, ownerID, "musicbrainz", "mbid-owner", "Owner Artist"); err != nil {
		t.Fatalf("insert external profile: %v", err)
	}

	// Add artist match candidates:
	// - Regular One -> conflicts with Owner Artist (counts in ArtistIdentity + IdentityConflictCount)
	// - Every Little Thing -> exempted single artist (counts in ArtistIdentity)
	// - Alpha feat. Beta -> composite credit (counts in CreditSplits)
	// - Merged Alias -> merged away (MUST NOT count)
	for _, row := range []struct {
		aid   int64
		extID string
		name  string
	}{
		{regID, "mbid-owner", "Owner Artist"},
		{exemptID, "mbid-elt", "Every Little Thing"},
		{compID, "mbid-comp", "Alpha"},
		{mergedID, "mbid-merged", "Merged Alias"},
	} {
		if _, err := store.db.ExecContext(ctx, `INSERT INTO artist_match_candidates(artist_id,source,external_id,display_name,mbid,score,evidence_json,payload_json,status) VALUES(?,?,?,?,?,80,'[]','{}','candidate')`, row.aid, "musicbrainz", row.extID, row.name, row.extID); err != nil {
			t.Fatalf("insert artist candidate %d: %v", row.aid, err)
		}
	}

	// Add AI review decisions on pending artists:
	// - exemptID: recommend_accept
	// - compID: high-confidence split (>=92%)
	if _, err := store.SaveAIReviewDecision(ctx, AIReviewDecision{
		TargetKind: AITargetArtistMatch, TargetID: exemptID, Action: AIActionRecommendAccept, Confidence: 90, Reason: "match", Model: "test",
	}); err != nil {
		t.Fatalf("save artist AI decision: %v", err)
	}
	if _, err := store.SaveAIReviewDecision(ctx, AIReviewDecision{
		TargetKind: AITargetCreditSplit, TargetID: compID, Action: AIActionRecommendAccept, Confidence: 96, Reason: "split", Model: "test",
		Payload: []byte(`{"isComposite":true,"parts":["Alpha","Beta"]}`),
	}); err != nil {
		t.Fatalf("save credit AI decision: %v", err)
	}

	// Add pending Work Review candidates across all 4 tabs:
	// 1 album subject candidate, 1 track subject candidate, 1 work match candidate, 2 series suggestions (1 locked -> excluded!).
	albA := albumID("Album A")
	trkA := trackID("Song A")
	if err := store.SaveAlbumSubjectCandidates(ctx, albA, []AlbumSubjectCandidate{{ExternalID: "1001", Title: "BGM Album", Score: 80}}); err != nil {
		t.Fatalf("save album candidate: %v", err)
	}
	if err := store.SaveTrackSubjectCandidates(ctx, trkA, []TrackSubjectCandidate{{ExternalID: "2001", Title: "BGM Track", MatchKind: "exact"}}); err != nil {
		t.Fatalf("save track candidate: %v", err)
	}
	if _, err := store.SaveAIReviewDecision(ctx, AIReviewDecision{
		TargetKind: AITargetAlbumSubject, TargetID: albA, Action: AIActionRecommendAccept, Confidence: 92, Reason: "tieup match", Model: "test",
	}); err != nil {
		t.Fatalf("save album AI decision: %v", err)
	}
	if _, err := store.SaveAIReviewDecision(ctx, AIReviewDecision{
		TargetKind: AITargetTrackSubject, TargetID: trkA, Action: AIActionRecommendReject, Confidence: 85, Reason: "wrong track", Model: "test",
	}); err != nil {
		t.Fatalf("save track AI decision: %v", err)
	}

	w1, err := store.CreateWork(ctx, WorkInput{Title: "Work One", Type: "anime"})
	if err != nil {
		t.Fatalf("create w1: %v", err)
	}
	w2, err := store.CreateWork(ctx, WorkInput{Title: "Work Two", Type: "anime"})
	if err != nil {
		t.Fatalf("create w2: %v", err)
	}
	w3, err := store.CreateWork(ctx, WorkInput{Title: "Work Locked", Type: "anime"})
	if err != nil {
		t.Fatalf("create w3: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO work_match_candidates(work_id,source,external_id,title,type,score,evidence_json,payload_json,status) VALUES(?, 'bangumi', '3001', 'Work One BGM', 'anime', 80, '[]', '{}', 'candidate')`, w1.ID); err != nil {
		t.Fatalf("insert work match candidate: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO work_series_suggestions(work_a,work_b,subject_a,subject_b,relation_ab,relation_ba,kind) VALUES(?,?,11,22,'续集','前传','cross'), (?,?,11,33,'续集','前传','cross')`, w1.ID, w2.ID, w1.ID, w3.ID); err != nil {
		t.Fatalf("insert series suggestions: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO work_series_locks(work_id) VALUES(?)`, w3.ID); err != nil {
		t.Fatalf("insert series lock: %v", err)
	}

	// Add 2 pending artist image candidates (1 replacement, 1 audit_review with failed web search)
	// plus 1 on merged artist (MUST NOT count).
	if _, err := store.db.ExecContext(ctx, `INSERT INTO artist_image_candidates(artist_id,source,image_url,confidence,status,kind,web_search_state) VALUES
		(?, 'deezer', 'https://example.com/a.jpg', 'high', 'pending', 'replacement', ''),
		(?, 'audit', '', 'medium', 'pending', 'audit_review', 'failed'),
		(?, 'deezer', 'https://example.com/m.jpg', 'high', 'pending', 'replacement', '')`, regID, ownerID, mergedID); err != nil {
		t.Fatalf("insert image candidates: %v", err)
	}

	// Add 1 pending Chinese alias candidate + 1 accepted (only pending counts).
	resJob1, err := store.db.ExecContext(ctx, `INSERT INTO artist_alias_jobs(artist_id,owner_id,mbid,origin) VALUES(?,?,'mbid-reg','manual')`, regID, regID)
	if err != nil {
		t.Fatalf("insert alias job 1: %v", err)
	}
	job1ID, _ := resJob1.LastInsertId()
	resJob2, err := store.db.ExecContext(ctx, `INSERT INTO artist_alias_jobs(artist_id,owner_id,mbid,origin) VALUES(?,?,'mbid-owner','manual')`, ownerID, ownerID)
	if err != nil {
		t.Fatalf("insert alias job 2: %v", err)
	}
	job2ID, _ := resJob2.LastInsertId()
	if _, err := store.db.ExecContext(ctx, `INSERT INTO artist_alias_candidates(job_id,artist_id,owner_id,mbid,value,original_value,language,reason,evidence_json,status) VALUES
		(?, ?, ?, 'mbid-reg', '常规一', 'Regular One', 'zh', 'conflict', '[]', 'pending'),
		(?, ?, ?, 'mbid-owner', '拥有者', 'Owner Artist', 'zh', 'ok', '[]', 'accepted')`, job1ID, regID, regID, job2ID, ownerID, ownerID); err != nil {
		t.Fatalf("insert alias candidates: %v", err)
	}

	// Ring 2: Add 1 ATTENTION acquisition task (even while RG identity is NOT ready!).
	if _, err := store.db.ExecContext(ctx, `INSERT INTO acquisition_tasks(public_id,idempotency_key,target_kind,target_key,rgid,title,artist,kind,torrent_title,torrent_size,download_ref,state,attention_reason) VALUES('11111111-2222-3333-4444-555555555555','idem-1','rg','rg:aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee','aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee','Walpurgis','Aimer','Album','Aimer.flac',100,'ref','ATTENTION','library_timeout')`); err != nil {
		t.Fatalf("insert attention task: %v", err)
	}

	// Ring 3: Mark 1 audio file missing.
	if _, err := store.db.ExecContext(ctx, `UPDATE audio_files SET status='missing' WHERE relative_path='E/01.flac'`); err != nil {
		t.Fatalf("mark missing file: %v", err)
	}

	// 1. Verify PendingCoreReviewCounts matches every individual workbench counter.
	core, err := store.PendingCoreReviewCounts(ctx)
	if err != nil {
		t.Fatalf("PendingCoreReviewCounts: %v", err)
	}
	albCnt, trkCnt, wrkCnt, serCnt, err := store.PendingWorkReviewCounts(ctx)
	if err != nil {
		t.Fatalf("PendingWorkReviewCounts: %v", err)
	}
	idPage, crPage, err := store.PendingArtistReviewSplitPages(ctx, ArtistReviewFilter{Limit: 50}, 50, 0)
	if err != nil {
		t.Fatalf("PendingArtistReviewSplitPages: %v", err)
	}
	imgCnt, err := store.PendingArtistImageCandidateCount(ctx)
	if err != nil {
		t.Fatalf("PendingArtistImageCandidateCount: %v", err)
	}
	aliasStats, err := store.ArtistAliasStats(ctx)
	if err != nil {
		t.Fatalf("ArtistAliasStats: %v", err)
	}

	if core.AlbumSubjects != albCnt || core.TrackSubjects != trkCnt || core.WorkMatches != wrkCnt || core.SeriesSuggestions != serCnt {
		t.Fatalf("work counts mismatch: got (%d,%d,%d,%d) want (%d,%d,%d,%d)",
			core.AlbumSubjects, core.TrackSubjects, core.WorkMatches, core.SeriesSuggestions, albCnt, trkCnt, wrkCnt, serCnt)
	}
	if core.ArtistIdentity != idPage.Total || core.CreditSplits != crPage.Total {
		t.Fatalf("artist split mismatch: got (%d,%d) want (%d,%d)", core.ArtistIdentity, core.CreditSplits, idPage.Total, crPage.Total)
	}
	if core.ArtistAvatars != imgCnt {
		t.Fatalf("avatar count mismatch: got %d want %d", core.ArtistAvatars, imgCnt)
	}
	if core.ArtistAliases != int(aliasStats.Pending) {
		t.Fatalf("alias count mismatch: got %d want %d", core.ArtistAliases, aliasStats.Pending)
	}

	// Expected exact numbers: work=4 (1+1+1+1), identity=2, credits=1, avatars=2, aliases=1 => Total=10
	if core.WorkTotal() != 4 || core.ArtistIdentity != 2 || core.CreditSplits != 1 || core.ArtistAvatars != 2 || core.ArtistAliases != 1 || core.Total() != 10 {
		t.Fatalf("unexpected core counts: %+v (total=%d)", core, core.Total())
	}

	// 2. Verify ReviewHubSummary full three-ring breakdown & RG-unready graceful fallback.
	summary, err := store.ReviewHubSummary(ctx)
	if err != nil {
		t.Fatalf("ReviewHubSummary: %v", err)
	}
	if summary.Core != core {
		t.Fatalf("summary.Core = %+v, want %+v", summary.Core, core)
	}
	if summary.WorkAIRecommended != 1 || summary.WorkAIReject != 1 {
		t.Fatalf("work AI counts = (%d,%d), want (1,1)", summary.WorkAIRecommended, summary.WorkAIReject)
	}
	if summary.IdentityConflictCount != 1 || summary.IdentityAIAcceptCount != 1 {
		t.Fatalf("identity breakdown = (conflict=%d, accept=%d), want (1,1)", summary.IdentityConflictCount, summary.IdentityAIAcceptCount)
	}
	if summary.CreditHighConfidenceCount != 1 {
		t.Fatalf("CreditHighConfidenceCount = %d, want 1", summary.CreditHighConfidenceCount)
	}
	if summary.AvatarReplacementCount != 1 || summary.AvatarAuditReviewCount != 1 || summary.AvatarFailedSearchCount != 1 {
		t.Fatalf("avatar breakdown = (rep=%d, audit=%d, fail=%d), want (1,1,1)", summary.AvatarReplacementCount, summary.AvatarAuditReviewCount, summary.AvatarFailedSearchCount)
	}
	if summary.DiscoveryRGReady {
		t.Fatalf("expected DiscoveryRGReady=false before rebuild")
	}
	if summary.AcquisitionAttentionCount != 1 || summary.AcquisitionAttentionSample != "Aimer - Walpurgis" {
		t.Fatalf("acquisition attention = (%d, %q), want (1, %q)", summary.AcquisitionAttentionCount, summary.AcquisitionAttentionSample, "Aimer - Walpurgis")
	}
	// All 3 manually created works (w1, w2, w3) are protected (source='manual') and unreferenced.
	if summary.UnreferencedWorksCount != 3 {
		t.Fatalf("UnreferencedWorksCount = %d, want 3", summary.UnreferencedWorksCount)
	}
	if summary.MissingFilesCount != 1 {
		t.Fatalf("MissingFilesCount = %d, want 1", summary.MissingFilesCount)
	}
	if summary.WorkAI.AlbumsRec != 1 || summary.WorkAI.TracksRej != 1 || summary.WorkAI.TotalRecommended() != 1 || summary.WorkAI.TotalReject() != 1 {
		t.Fatalf("WorkAI breakdown = %+v, want AlbumsRec=1 TracksRej=1", summary.WorkAI)
	}
	if tab, _, cnt := summary.WorkAI.BestRejectTab(); tab != "tracks" || cnt != 1 {
		t.Fatalf("BestRejectTab = (%q, %d), want (tracks, 1)", tab, cnt)
	}
}

func TestReviewHubSingleConnectionNoDeadlock(t *testing.T) {
	ctx := context.Background()
	store, libID := openReviewHubTestStore(t)
	store.db.SetMaxOpenConns(1)

	if err := store.ImportTrack(ctx, ImportInput{
		LibraryID: libID, RelativePath: "single/01.flac", FileSize: 100, ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{Title: "S1", Album: "A1", Artists: []string{"Solo Artist"}, AlbumArtists: []string{"Solo Artist"}, TrackNumber: 1, DiscNumber: 1},
	}); err != nil {
		t.Fatal(err)
	}
	var aid int64
	if err := store.db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name='Solo Artist'`).Scan(&aid); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO artist_match_candidates(artist_id,source,external_id,display_name,mbid,score,evidence_json,payload_json,status) VALUES(?,'musicbrainz','mbid-solo','Solo Artist','mbid-solo',82,'[]','{}','candidate')`, aid); err != nil {
		t.Fatal(err)
	}

	core, err := store.PendingCoreReviewCounts(ctx)
	if err != nil {
		t.Fatalf("PendingCoreReviewCounts with MaxOpenConns=1: %v", err)
	}
	if core.ArtistIdentity != 1 || core.Total() != 1 {
		t.Fatalf("core = %+v, want ArtistIdentity=1 Total=1", core)
	}
	hub, err := store.ReviewHubSummary(ctx)
	if err != nil {
		t.Fatalf("ReviewHubSummary with MaxOpenConns=1: %v", err)
	}
	if hub.Core != core {
		t.Fatalf("hub.Core=%+v != core=%+v", hub.Core, core)
	}
}

func TestReviewHubAppliedDecisionExclusionAndPrePaginationFilter(t *testing.T) {
	ctx := context.Background()
	store, libID := openReviewHubTestStore(t)

	for i, name := range []string{"Alpha Artist", "Beta Artist", "Gamma Conflict", "Owner Target"} {
		if err := store.ImportTrack(ctx, ImportInput{
			LibraryID: libID, RelativePath: name + "/01.flac", FileSize: 100, ModifiedAtNS: int64(i + 1),
			Metadata: metadata.AudioMetadata{Title: "T " + name, Album: "A " + name, Artists: []string{name}, AlbumArtists: []string{name}, TrackNumber: 1, DiscNumber: 1},
		}); err != nil {
			t.Fatal(err)
		}
	}
	idOf := func(name string) int64 {
		var id int64
		if err := store.db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name=?`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	alphaID, betaID, gammaID, ownerID := idOf("Alpha Artist"), idOf("Beta Artist"), idOf("Gamma Conflict"), idOf("Owner Target")
	if _, err := store.db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id,source,external_id,display_name,raw_json,fetched_at) VALUES(?,'musicbrainz','mbid-owner-x','Owner Target','{}','2026-11-28T00:00:00Z')`, ownerID); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		aid   int64
		extID string
	}{
		{alphaID, "mbid-a"},
		{betaID, "mbid-b"},
		{gammaID, "mbid-owner-x"}, // alphabetically 3rd -> would be past Limit=1 if filtered post-pagination!
	} {
		if _, err := store.db.ExecContext(ctx, `INSERT INTO artist_match_candidates(artist_id,source,external_id,display_name,mbid,score,evidence_json,payload_json,status) VALUES(?,'musicbrainz',?,'Cand',?,85,'[]','{}','candidate')`, row.aid, row.extID, row.extID); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-pagination conflict filter with Limit=1 must return Gamma Conflict on page 1 while preserving UnfilteredTotal=3.
	idPage, _, err := store.PendingArtistReviewSplitPages(ctx, ArtistReviewFilter{AIFilter: "conflict", Limit: 1, Offset: 0}, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if idPage.UnfilteredTotal != 3 || idPage.Total != 1 || idPage.Buckets.Conflict != 1 || len(idPage.Items) != 1 || idPage.Items[0].Artist.ID != gammaID {
		t.Fatalf("pre-pagination conflict page = %+v, want UnfilteredTotal=3 Total=1 Items=[Gamma]", idPage)
	}

	// Applied & non-reverted AI decision excludes Alpha Artist even while its candidate row still exists.
	if _, err := store.SaveAIReviewDecision(ctx, AIReviewDecision{
		TargetKind: AITargetArtistMatch, TargetID: alphaID, Action: AIActionAutoConfirm, Confidence: 97, Applied: true, Reverted: false, Model: "test",
	}); err != nil {
		t.Fatal(err)
	}
	core, err := store.PendingCoreReviewCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if core.ArtistIdentity != 2 {
		t.Fatalf("ArtistIdentity with applied decision = %d, want 2", core.ArtistIdentity)
	}
	// Once reverted, Alpha Artist re-enters pending counts cleanly.
	if _, err := store.db.ExecContext(ctx, `UPDATE ai_review_decisions SET reverted=1 WHERE target_kind=? AND target_id=?`, AITargetArtistMatch, alphaID); err != nil {
		t.Fatal(err)
	}
	core, err = store.PendingCoreReviewCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if core.ArtistIdentity != 3 {
		t.Fatalf("ArtistIdentity after revert = %d, want 3", core.ArtistIdentity)
	}

	// PendingArtistImageCandidatesFiltered must find older replacement candidate past LIMIT 1.
	if _, err := store.db.ExecContext(ctx, `INSERT INTO artist_image_candidates(artist_id,source,image_url,confidence,status,kind,web_search_state) VALUES
		(?,'deezer','https://example.com/rep.jpg','high','pending','replacement',''),
		(?,'audit','https://example.com/a1.jpg','medium','pending','audit_review',''),
		(?,'audit','https://example.com/a2.jpg','medium','pending','audit_review','failed')`, alphaID, betaID, gammaID); err != nil {
		t.Fatal(err)
	}
	repOnly, err := store.PendingArtistImageCandidatesFiltered(ctx, "replacement", nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(repOnly) != 1 || repOnly[0].ArtistID != alphaID {
		t.Fatalf("PendingArtistImageCandidatesFiltered(replacement, 1) = %+v, want [alphaID]", repOnly)
	}
	queuedOnly, err := store.PendingArtistImageCandidatesFiltered(ctx, "queued", []int64{repOnly[0].ID + 2}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(queuedOnly) != 1 || queuedOnly[0].ArtistID != gammaID {
		t.Fatalf("PendingArtistImageCandidatesFiltered(queued, 1) = %+v, want [gammaID]", queuedOnly)
	}
}
