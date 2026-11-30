package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
)

func TestOverviewPerfIndexesAndPlans(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "overview_perf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Replay Migrate to ensure migration 100 is idempotent.
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("replay migrate: %v", err)
	}

	missingPlan := explainQueryPlan(t, s, `SELECT COUNT(*) FROM audio_files WHERE status='missing'`)
	if !strings.Contains(missingPlan, "idx_audio_files_missing") {
		t.Fatalf("missing audio_files count did not use idx_audio_files_missing:\n%s", missingPlan)
	}

	aliasPlan := explainQueryPlan(t, s, `SELECT COUNT(*) FROM artist_alias_candidates WHERE status='pending'`)
	if !strings.Contains(aliasPlan, "idx_artist_alias_candidates_status") {
		t.Fatalf("pending artist_alias_candidates count did not use idx_artist_alias_candidates_status:\n%s", aliasPlan)
	}
}

func TestCountConvergeableArtistConflictsBoundaryParity(t *testing.T) {
	ctx := context.Background()
	s, libID := openReviewHubTestStore(t)

	// Seed artists covering:
	// - Canonical owner A (owns mbidA) + transitive merged alias A_old -> A
	// - Path 1 valid high-confidence candidate srcCand (targets A_old -> resolves to A)
	// - Path 1 composite non-exempt srcComp (must be excluded)
	// - Path 1 rolled-back pair srcRolled (must be excluded)
	// - Path 2 post-074 tagged MBID srcTagged (matches alias on A -> included)
	// - Path 2 post-074 tagged MBID srcWrongName (does not match profile name -> excluded)
	// - Path 2 legacy pre-074 tag srcLegacy (no identity_checks row -> included)
	// - Unrelated unbound artist with unowned MBID (must be skipped cleanly)
	imports := []ImportInput{
		{LibraryID: libID, RelativePath: "01.flac", FileSize: 100, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: "T1", Album: "Al1", Artists: []string{"Owner Canon"}, AlbumArtists: []string{"Owner Canon"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "02.flac", FileSize: 100, ModifiedAtNS: 2, Metadata: metadata.AudioMetadata{Title: "T2", Album: "Al2", Artists: []string{"Owner Old"}, AlbumArtists: []string{"Owner Old"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "03.flac", FileSize: 100, ModifiedAtNS: 3, Metadata: metadata.AudioMetadata{Title: "T3", Album: "Al3", Artists: []string{"Cand Dup"}, AlbumArtists: []string{"Cand Dup"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "04.flac", FileSize: 100, ModifiedAtNS: 4, Metadata: metadata.AudioMetadata{Title: "T4", Album: "Al4", Artists: []string{"Foo feat. Bar"}, AlbumArtists: []string{"Foo feat. Bar"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "05.flac", FileSize: 100, ModifiedAtNS: 5, Metadata: metadata.AudioMetadata{Title: "T5", Album: "Al5", Artists: []string{"Rolled Dup"}, AlbumArtists: []string{"Rolled Dup"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "06.flac", FileSize: 100, ModifiedAtNS: 6, Metadata: metadata.AudioMetadata{Title: "T6", Album: "Al6", Artists: []string{"Owner Alias"}, AlbumArtists: []string{"Owner Alias"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "07.flac", FileSize: 100, ModifiedAtNS: 7, Metadata: metadata.AudioMetadata{Title: "T7", Album: "Al7", Artists: []string{"Wrong Name"}, AlbumArtists: []string{"Wrong Name"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "08.flac", FileSize: 100, ModifiedAtNS: 8, Metadata: metadata.AudioMetadata{Title: "T8", Album: "Al8", Artists: []string{"Owner Canon Legacy"}, AlbumArtists: []string{"Owner Canon Legacy"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "09.flac", FileSize: 100, ModifiedAtNS: 9, Metadata: metadata.AudioMetadata{Title: "T9", Album: "Al9", Artists: []string{"Unowned Tag Artist"}, AlbumArtists: []string{"Unowned Tag Artist"}, DiscNumber: 1, TrackNumber: 1}},
	}
	for _, in := range imports {
		if err := s.ImportTrack(ctx, in); err != nil {
			t.Fatalf("import %s: %v", in.RelativePath, err)
		}
	}

	aid := func(name string) int64 {
		t.Helper()
		var id int64
		if err := s.db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name=?`, name).Scan(&id); err != nil {
			t.Fatalf("artist %q: %v", name, err)
		}
		return id
	}
	fid := func(path string) int64 {
		t.Helper()
		var id int64
		if err := s.db.QueryRowContext(ctx, `SELECT id FROM audio_files WHERE relative_path=?`, path).Scan(&id); err != nil {
			t.Fatalf("file %q: %v", path, err)
		}
		return id
	}

	ownerCanon := aid("Owner Canon")
	ownerOld := aid("Owner Old")
	candDup := aid("Cand Dup")
	compDup := aid("Foo feat. Bar")
	rolledDup := aid("Rolled Dup")
	taggedDup := aid("Owner Alias")
	wrongName := aid("Wrong Name")
	legacyDup := aid("Owner Canon Legacy")
	unownedArtist := aid("Unowned Tag Artist")

	const mbidA = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	const mbidUnowned = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"

	// Owner Old holds the MB profile and was merged into Owner Canon (transitive target resolution).
	if _, err := s.db.ExecContext(ctx, `UPDATE artists SET merged_into_artist_id=? WHERE id=?`, ownerCanon, ownerOld); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id,source,external_id,display_name,aliases_json,raw_json,fetched_at) VALUES(?,?,?,?,?,?,?)`,
		ownerOld, "musicbrainz", mbidA, "Owner Canon", `["Owner Alias","Owner Canon Legacy"]`, `{}`, "2026-11-30T00:00:00Z"); err != nil {
		t.Fatal(err)
	}

	// Path 1 candidates.
	for _, id := range []int64{candDup, compDup, rolledDup} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO artist_match_candidates(artist_id,source,external_id,display_name,score,requires_manual_review,evidence_json,payload_json,status) VALUES(?,'musicbrainz',?,?,96,0,'[]','{}','candidate')`,
			id, mbidA, "Owner Canon"); err != nil {
			t.Fatal(err)
		}
	}
	// Mark rolledDup <-> ownerCanon as previously rolled back.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO artist_merge_operations(source_artist_id,target_artist_id,source_name,target_name,status) VALUES(?,?,?,?,'rolled_back')`,
		rolledDup, ownerCanon, "Rolled Dup", "Owner Canon"); err != nil {
		t.Fatal(err)
	}

	// Path 2 post-074 identities (verified tag present).
	for _, pair := range []struct {
		file, artist int64
		mbid         string
	}{
		{fid("06.flac"), taggedDup, mbidA},
		{fid("07.flac"), wrongName, mbidA},
		{fid("09.flac"), unownedArtist, mbidUnowned},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO audio_file_tags(audio_file_id,field_name,value) VALUES(?,'MUSICBRAINZ_ARTISTID',?)`, pair.file, pair.mbid); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO audio_file_artist_identities(audio_file_id,artist_id,role,mbid,status) VALUES(?,?,'primary',?,'valid')`, pair.file, pair.artist, pair.mbid); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO audio_file_identity_checks(audio_file_id,role,status) VALUES(?,'primary','verified')`, pair.file); err != nil {
			t.Fatal(err)
		}
	}

	// Path 2 legacy pre-074 tag (remove identity_checks row to simulate pre-074 data).
	if _, err := s.db.ExecContext(ctx, `DELETE FROM audio_file_identity_checks WHERE audio_file_id=?`, fid("08.flac")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audio_file_tags(audio_file_id,field_name,value) VALUES(?,'MUSICBRAINZ_ARTISTID',?)`, fid("08.flac"), mbidA); err != nil {
		t.Fatal(err)
	}

	// Must not deadlock under single-connection SQLite pool.
	s.db.SetMaxOpenConns(1)
	count, err := s.CountConvergeableArtistConflicts(ctx)
	if err != nil {
		t.Fatalf("CountConvergeableArtistConflicts: %v", err)
	}
	// Expected: candDup (Path 1), taggedDup (Path 2a), legacyDup (Path 2b) => 3.
	if count != 3 {
		t.Fatalf("CountConvergeableArtistConflicts = %d, want 3", count)
	}

	res, err := s.ConvergeDeterministicArtistConflicts(ctx)
	if err != nil {
		t.Fatalf("ConvergeDeterministicArtistConflicts: %v", err)
	}
	if res.Merged != 3 || res.Failed != 0 {
		t.Fatalf("ConvergeDeterministicArtistConflicts = %+v, want Merged=3 Failed=0", res)
	}

	after, err := s.CountConvergeableArtistConflicts(ctx)
	if err != nil {
		t.Fatalf("after CountConvergeableArtistConflicts: %v", err)
	}
	if after != 0 {
		t.Fatalf("after CountConvergeableArtistConflicts = %d, want 0", after)
	}
	for _, mergedID := range []int64{candDup, taggedDup, legacyDup} {
		var into int64
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(merged_into_artist_id, 0) FROM artists WHERE id=?`, mergedID).Scan(&into); err != nil || into != ownerCanon {
			t.Fatalf("artist %d merged_into=%d err=%v, want %d", mergedID, into, err, ownerCanon)
		}
	}
}

func TestDiscoveryReviewCountsMatchListDiscovery(t *testing.T) {
	ctx := context.Background()
	s, libID := openReviewHubTestStore(t)

	// Import 2 local albums: album1 visible, album2 visible (will be confirmed for a bangumi subject).
	for _, in := range []ImportInput{
		{LibraryID: libID, RelativePath: "d1/01.flac", FileSize: 100, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: "D1", Album: "Local One", Artists: []string{"DiscArt"}, AlbumArtists: []string{"DiscArt"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "d2/01.flac", FileSize: 100, ModifiedAtNS: 2, Metadata: metadata.AudioMetadata{Title: "D2", Album: "Local Two", Artists: []string{"DiscArt"}, AlbumArtists: []string{"DiscArt"}, DiscNumber: 1, TrackNumber: 1}},
	} {
		if err := s.ImportTrack(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	var artistID, album1, album2 int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name='DiscArt'`).Scan(&artistID); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM albums WHERE title='Local One'`).Scan(&album1); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM albums WHERE title='Local Two'`).Scan(&album2); err != nil {
		t.Fatal(err)
	}
	work, err := s.CreateWork(ctx, WorkInput{Title: "Test Anime", Type: "anime"})
	if err != nil {
		t.Fatal(err)
	}

	// Mark RG identity ready.
	if _, err := s.db.ExecContext(ctx, `UPDATE release_group_rebuild SET status='ready' WHERE id=1`); err != nil {
		t.Fatal(err)
	}

	// Create 10 discovery release groups covering all edge cases.
	rgs := []string{
		"11111111-1111-1111-1111-111111111101", // artist seed -> recommended (no possible)
		"11111111-1111-1111-1111-111111111102", // artist seed -> valid possible
		"11111111-1111-1111-1111-111111111103", // artist seed -> possible but rejected -> NOT possible
		"11111111-1111-1111-1111-111111111104", // artist seed -> possible but ignored -> NOT possible
		"11111111-1111-1111-1111-111111111105", // work seed (auto mapping) -> valid possible
		"11111111-1111-1111-1111-111111111106", // work seed (suggested mapping) -> NOT possible, counts in mapping (subj 2001)
		"11111111-1111-1111-1111-111111111107", // second suggested RG for subj 2001 (must still count subj 2001 once)
		"11111111-1111-1111-1111-111111111108", // suggested mapping for subj 2002, but subj 2002 also has confirmed rg 1109 -> excluded
		"11111111-1111-1111-1111-111111111109", // confirmed mapping for subj 2002
		"11111111-1111-1111-1111-111111111110", // suggested mapping for subj 2003, but album2 has confirmed album_subject_candidates -> excluded
	}
	for i, rg := range rgs {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO discovery_release_groups(rgid,title,primary_type,secondary_types_json,kind,artist_credit,first_release_date,disambiguation,fetched_at) VALUES(?,?,'Album','[]','Album','DiscArt','2025-01-01','','2026-11-30T00:00:00Z')`, rg, "RG "+string(rune('A'+i))); err != nil {
			t.Fatal(err)
		}
	}

	// Seed bangumi music & work music for subjects 2000 (auto), 2001 (suggested), 2002 (confirmed), 2003 (owned album).
	for idx, subj := range []int64{2000, 2001, 2002, 2003} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO discovery_bangumi_music(subject_id,name,name_cn,search_status,fetched_at) VALUES(?,?,?,'hits','2026-11-30T00:00:00Z')`, subj, "Subj", "作品音乐"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO discovery_work_music(work_id,subject_id,relation,ordinal) VALUES(?,?,'ost',?)`, work.ID, subj, idx); err != nil {
			t.Fatal(err)
		}
	}

	// Seed mappings.
	mappings := []struct {
		subj   int64
		rgid   string
		status string
	}{
		{2000, rgs[4], "auto"},
		{2001, rgs[5], "suggested"},
		{2001, rgs[6], "suggested"},
		{2002, rgs[7], "suggested"},
		{2002, rgs[8], "confirmed"},
		{2003, rgs[9], "suggested"},
	}
	for _, m := range mappings {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO discovery_bangumi_mappings(subject_id,rgid,status,score,evidence_json) VALUES(?,?,?,0.9,'[]')`, m.subj, m.rgid, m.status); err != nil {
			t.Fatal(err)
		}
	}
	// Album2 confirmed for bangumi subject 2003 -> excludes subj 2003 from mapping count.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO album_subject_candidates(album_id,source,external_id,title,score,status,evidence_json,payload_json) VALUES(?,'bangumi','2003','Subj',95,'confirmed','[]','{}')`, album2); err != nil {
		t.Fatal(err)
	}

	// Seed discovery_candidates.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO discovery_candidates(rgid,seed_kind,seed_artist_id,generation,score,lane,rank,reasons_json) VALUES
		(?,'artist',?,1,0.9,'exploit',1,'[]'),
		(?,'artist',?,1,0.8,'exploit',2,'[]'),
		(?,'artist',?,1,0.7,'exploit',3,'[]'),
		(?,'artist',?,1,0.6,'exploit',4,'[]')`,
		rgs[0], artistID, rgs[1], artistID, rgs[2], artistID, rgs[3], artistID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO discovery_candidates(rgid,seed_kind,seed_work_id,bangumi_subject_id,generation,score,lane,rank,reasons_json) VALUES
		(?,'work',?,2000,1,0.85,'exploit',5,'[]'),
		(?,'work',?,2001,1,0.75,'exploit',6,'[]')`,
		rgs[4], work.ID, rgs[5], work.ID); err != nil {
		t.Fatal(err)
	}

	// Seed possible matches + 1 rejection + 1 ignore decision.
	for _, rg := range []string{rgs[1], rgs[2], rgs[3], rgs[4], rgs[5]} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO discovery_possible_matches(rgid,album_id,reason) VALUES(?,?,'title_artist')`, rg, album1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO discovery_match_rejections(rgid,album_id) VALUES(?,?)`, rgs[2], album1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO release_groups(rgid) VALUES(?)`, rgs[3]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO release_group_decisions(rgid,decision) VALUES(?,'ignore')`, rgs[3]); err != nil {
		t.Fatal(err)
	}

	_, listCounts, err := s.ListDiscovery(ctx, "recommended", "all", 1, 0)
	if err != nil {
		t.Fatalf("ListDiscovery: %v", err)
	}
	mappingCount, possibleCount, err := s.DiscoveryReviewCounts(ctx)
	if err != nil {
		t.Fatalf("DiscoveryReviewCounts: %v", err)
	}
	// Expected: Mapping=1 (only subj 2001), Possible=2 (rgs[1] and rgs[4]).
	if mappingCount != listCounts.Mapping || possibleCount != listCounts.Possible {
		t.Fatalf("DiscoveryReviewCounts = (mapping=%d, possible=%d), want ListDiscovery (%d, %d)",
			mappingCount, possibleCount, listCounts.Mapping, listCounts.Possible)
	}
	if mappingCount != 1 || possibleCount != 2 {
		t.Fatalf("unexpected absolute counts mapping=%d possible=%d, want 1, 2", mappingCount, possibleCount)
	}
}

func TestFailureCountsParityAndPlans(t *testing.T) {
	ctx := context.Background()
	s, libID := openReviewHubTestStore(t)

	for _, in := range []ImportInput{
		{LibraryID: libID, RelativePath: "f1.flac", FileSize: 100, ModifiedAtNS: 10, Metadata: metadata.AudioMetadata{Title: "F1", Album: "AF", Artists: []string{"ArtF"}, AlbumArtists: []string{"ArtF"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "f2.flac", FileSize: 200, ModifiedAtNS: 20, Metadata: metadata.AudioMetadata{Title: "F2", Album: "AF", Artists: []string{"ArtF"}, AlbumArtists: []string{"ArtF"}, DiscNumber: 1, TrackNumber: 2}},
		{LibraryID: libID, RelativePath: "f3.flac", FileSize: 300, ModifiedAtNS: 30, Metadata: metadata.AudioMetadata{Title: "F3", Album: "AF", Artists: []string{"ArtF"}, AlbumArtists: []string{"ArtF"}, DiscNumber: 1, TrackNumber: 3}},
	} {
		if err := s.ImportTrack(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	type trackFile struct {
		trackID, fileID, size, mtime int64
	}
	var tf []trackFile
	rows, err := s.db.QueryContext(ctx, `SELECT track_id, id, file_size, modified_at_ns FROM audio_files ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var r trackFile
		if err := rows.Scan(&r.trackID, &r.fileID, &r.size, &r.mtime); err != nil {
			t.Fatal(err)
		}
		tf = append(tf, r)
	}
	rows.Close()

	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	future := AnalysisTimestamp(now.Add(10 * time.Minute))
	past := AnalysisTimestamp(now.Add(-10 * time.Minute))

	// 1. Audio analysis failures: f1 permanent, f2 retry pending, f3 retry expired (excluded).
	const ver = "v1"
	fp := func(r trackFile) string {
		return strings.Join([]string{strconvFormatInt(r.fileID), strconvFormatInt(r.size), strconvFormatInt(r.mtime)}, ":")
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audio_analysis_failures(track_id,file_fingerprint,analysis_version,attempts,permanent,last_error,next_retry_at) VALUES
		(?,?,?,3,1,'corrupt',?),
		(?,?,?,1,0,'timeout',?),
		(?,?,?,1,0,'old',?)`,
		tf[0].trackID, fp(tf[0]), ver, future,
		tf[1].trackID, fp(tf[1]), ver, future,
		tf[2].trackID, fp(tf[2]), ver, past); err != nil {
		t.Fatal(err)
	}
	fullAA, err := s.AudioAnalysisStats(ctx, ver, now)
	if err != nil {
		t.Fatal(err)
	}
	aaPerm, aaRetry, err := s.AudioAnalysisFailureCounts(ctx, ver, now)
	if err != nil {
		t.Fatal(err)
	}
	if aaPerm != fullAA.PermanentFailures || aaRetry != fullAA.RetryPending || aaPerm != 1 || aaRetry != 1 {
		t.Fatalf("AudioAnalysisFailureCounts=(%d,%d), want full (%d,%d) == (1,1)", aaPerm, aaRetry, fullAA.PermanentFailures, fullAA.RetryPending)
	}
	aaPlan := explainQueryPlan(t, s, audioAnalysisFailureCountsSQL, AnalysisTimestamp(now), ver)
	if !strings.Contains(aaPlan, "SCAN x") || strings.Contains(aaPlan, "SCAN tracks") || strings.Contains(aaPlan, "SCAN af") {
		t.Fatalf("audioAnalysisFailureCountsSQL unexpected plan:\n%s", aaPlan)
	}

	// 2. AI tagging failures: f1 permanent (matching stamp), f2 retry pending (matching stamp), f3 stale stamp (excluded).
	stamp1, ok1, err := s.TrackTaggingStamp(ctx, tf[0].trackID)
	if err != nil || !ok1 {
		t.Fatalf("stamp1 ok=%v err=%v", ok1, err)
	}
	stamp2, ok2, err := s.TrackTaggingStamp(ctx, tf[1].trackID)
	if err != nil || !ok2 {
		t.Fatalf("stamp2 ok=%v err=%v", ok2, err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO ai_tagging_failures(track_id,source_stamp,attempts,permanent,last_error,next_retry_at) VALUES
		(?,?,3,1,'bad',?),
		(?,?,1,0,'rate',?),
		(?,'stale-stamp',3,1,'old',?)`,
		tf[0].trackID, stamp1, future,
		tf[1].trackID, stamp2, future,
		tf[2].trackID, future); err != nil {
		t.Fatal(err)
	}
	fullTag, err := s.TaggingStats(ctx, false, 1, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	tagPerm, tagRetry, err := s.AITaggingFailureCounts(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if tagPerm != fullTag.Permanent || tagRetry != fullTag.RetryPending || tagPerm != 1 || tagRetry != 1 {
		t.Fatalf("AITaggingFailureCounts=(%d,%d), want full (%d,%d) == (1,1)", tagPerm, tagRetry, fullTag.Permanent, fullTag.RetryPending)
	}
	tagPlan := explainQueryPlan(t, s, aiTaggingFailureCountsSQL, AnalysisTimestamp(now), AnalysisTimestamp(now))
	if !strings.Contains(tagPlan, "SCAN x") || strings.Contains(tagPlan, "SCAN t") {
		t.Fatalf("aiTaggingFailureCountsSQL unexpected plan:\n%s", tagPlan)
	}

	// 3. Loudness failures: f1 permanent, f2 retry pending, f3 stale file_size (excluded).
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audio_loudness_failures(audio_file_id,file_size,modified_at_ns,analyzer_version,permanent,attempts,next_retry_at,last_error) VALUES
		(?,?,?,?,1,3,?,'bad'),
		(?,?,?,?,0,1,?,'tmp'),
		(?,?,?,?,1,3,?,'stale')`,
		tf[0].fileID, tf[0].size, tf[0].mtime, LoudnessAnalyzerVersion, future,
		tf[1].fileID, tf[1].size, tf[1].mtime, LoudnessAnalyzerVersion, future,
		tf[2].fileID, tf[2].size+99, tf[2].mtime, LoudnessAnalyzerVersion, future); err != nil {
		t.Fatal(err)
	}
	fullLn, err := s.AudioLoudnessStats(ctx, LoudnessAnalyzerVersion, now)
	if err != nil {
		t.Fatal(err)
	}
	lnPerm, lnRetry, err := s.AudioLoudnessFailureCounts(ctx, LoudnessAnalyzerVersion, now)
	if err != nil {
		t.Fatal(err)
	}
	if lnPerm != fullLn.PermanentFailures || lnRetry != fullLn.RetryPending || lnPerm != 1 || lnRetry != 1 {
		t.Fatalf("AudioLoudnessFailureCounts=(%d,%d), want full (%d,%d) == (1,1)", lnPerm, lnRetry, fullLn.PermanentFailures, fullLn.RetryPending)
	}
	lnPlan := explainQueryPlan(t, s, audioLoudnessFailureCountsSQL, AnalysisTimestamp(now), LoudnessAnalyzerVersion)
	if !strings.Contains(lnPlan, "idx_audio_loudness_failures_retry") {
		t.Fatalf("audioLoudnessFailureCountsSQL did not drive from idx_audio_loudness_failures_retry:\n%s", lnPlan)
	}

	// 4. CountLyricsTranslations matches ListLyricsTranslations total.
	if _, err := s.SaveLyricsTranslation(ctx, LyricsTranslation{
		TrackID: tf[0].trackID, SourceHash: "h1", TargetLanguage: "zh-Hans", Model: "m",
		SourceLines: []string{"hello"}, TranslatedLines: []string{"你好"},
	}); err != nil {
		t.Fatal(err)
	}
	_, listTotal, err := s.ListLyricsTranslations(ctx, LyricsTranslationFilter{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	fastTotal, err := s.CountLyricsTranslations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fastTotal != listTotal || fastTotal != 1 {
		t.Fatalf("CountLyricsTranslations=%d, ListLyricsTranslations=%d, want 1", fastTotal, listTotal)
	}
}

func strconvFormatInt(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func TestStatisticsSetBasedParityAndPlan(t *testing.T) {
	ctx := context.Background()
	s, libID := openReviewHubTestStore(t)

	for _, in := range []ImportInput{
		{LibraryID: libID, RelativePath: "s1/01.flac", FileSize: 100, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: "S1", Album: "Alb1", Artists: []string{"Art1"}, AlbumArtists: []string{"Art1"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "s2/01.flac", FileSize: 100, ModifiedAtNS: 2, Metadata: metadata.AudioMetadata{Title: "S2", Album: "Alb2", Artists: []string{"Art2"}, AlbumArtists: []string{"Art2"}, DiscNumber: 1, TrackNumber: 1}},
		{LibraryID: libID, RelativePath: "s3/01.flac", FileSize: 100, ModifiedAtNS: 3, Metadata: metadata.AudioMetadata{Title: "S3", Album: "Alb3", Artists: []string{"Art3"}, AlbumArtists: []string{"Art3"}, DiscNumber: 1, TrackNumber: 1}},
	} {
		if err := s.ImportTrack(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	// Favorite Alb1 & S1; mark s3/01.flac missing (hides Alb3, S3, Art3); merge Art2 into Art1 (hides merged artist).
	if _, err := s.db.ExecContext(ctx, `UPDATE albums SET is_favorite=1 WHERE title='Alb1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tracks SET is_favorite=1 WHERE title='S1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE audio_files SET status='missing' WHERE relative_path='s3/01.flac'`); err != nil {
		t.Fatal(err)
	}
	var art1, art2 int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name='Art1'`).Scan(&art1); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name='Art2'`).Scan(&art2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE artists SET merged_into_artist_id=? WHERE id=?`, art1, art2); err != nil {
		t.Fatal(err)
	}

	got, err := s.Statistics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Reference legacy Statistics query for strict parity.
	var want Statistics
	if err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM libraries),
		(SELECT COUNT(*) FROM artists ar WHERE ar.merged_into_artist_id IS NULL AND `+artistVisibleSQL("ar.id")+`),
		(SELECT COUNT(*) FROM albums a WHERE `+albumVisibleSQL("a.id")+`),
		(SELECT COUNT(*) FROM tracks t WHERE `+trackVisibleSQL("t.id")+`),
		(SELECT COUNT(*) FROM audio_files WHERE status='available'),
		(SELECT COUNT(*) FROM scan_jobs),
		(SELECT COUNT(*) FROM playlists),
		(SELECT COUNT(*) FROM albums a WHERE a.is_favorite=1 AND `+albumVisibleSQL("a.id")+`),
		(SELECT COUNT(*) FROM tracks t WHERE t.is_favorite=1 AND `+trackVisibleSQL("t.id")+`),
		(SELECT COUNT(*) FROM audio_files WHERE status='missing')`).Scan(
		&want.Libraries, &want.Artists, &want.Albums, &want.Tracks,
		&want.AudioFiles, &want.ScanJobs, &want.Playlists,
		&want.FavoriteAlbums, &want.FavoriteTracks, &want.MissingFiles); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Statistics = %+v, want %+v", got, want)
	}
	if got.Artists != 1 || got.Albums != 2 || got.Tracks != 2 || got.AudioFiles != 2 || got.MissingFiles != 1 || got.FavoriteAlbums != 1 || got.FavoriteTracks != 1 {
		t.Fatalf("unexpected absolute Statistics = %+v", got)
	}

	plan := explainQueryPlan(t, s, statisticsQuerySQL)
	if strings.Contains(plan, "SCAN ar") || !strings.Contains(plan, "idx_audio_files_available_track") || !strings.Contains(plan, "idx_audio_files_missing") {
		t.Fatalf("statisticsQuerySQL unexpected plan:\n%s", plan)
	}
}
