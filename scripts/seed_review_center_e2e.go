//go:build ignore

// seed_review_center_e2e.go seeds an isolated SQLite database for
// tests/e2e/review-center.spec.js without touching any shared fixture.
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func makePNG(r, g, b uint8) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 128; y++ {
		for x := 0; x < 128; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "seed_review_center_e2e: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	if len(os.Args) < 3 {
		fail("usage: seed_review_center_e2e.go <db-path> <data-dir>")
	}
	dbPath := os.Args[1]
	dataDir := os.Args[2]
	ctx := context.Background()

	s, err := storage.Open(dbPath)
	if err != nil {
		fail("open db: %v", err)
	}
	defer s.Close()

	if err := s.MarkSetupWizardCompleted(ctx); err != nil {
		fail("mark setup wizard completed: %v", err)
	}
	if err := s.SaveArtistImageSettings(ctx, storage.ArtistImageSettings{
		NegativeCacheDays:   30,
		AuditAutoConfidence: 85,
	}); err != nil {
		fail("save artist image settings: %v", err)
	}
	if err := s.EnsureLibrary(ctx, "ReviewHubE2E", "/review-hub-e2e"); err != nil {
		fail("ensure library: %v", err)
	}
	lib, err := s.LibraryByRoot(ctx, "/review-hub-e2e")
	if err != nil {
		fail("library by root: %v", err)
	}

	tracks := []struct {
		rel    string
		artist string
		album  string
		title  string
	}{
		{"s1/01.flac", "SawanoCanonical", "Sawano Canon", "Track C1"},
		{"s2/01.flac", "SawanoConflict", "Sawano Dup", "Track D1"},
		{"s3/01.flac", "AimerAccept", "Walpurgis", "Wonderland"},
		{"s4/01.flac", "LiSA feat. Uru", "Collab Single", "Reunion"},
		{"s5/01.flac", "AvatarReplaceArtist", "Rep Album", "Rep Track"},
		{"s6/01.flac", "AvatarFailedArtist", "Fail Album", "Fail Track"},
		{"s7/01.flac", "AliasPendingArtist", "Alias Album", "Alias Track"},
	}
	for _, tr := range tracks {
		if err := s.ImportTrack(ctx, storage.ImportInput{
			LibraryID:    lib.ID,
			RelativePath: tr.rel,
			FileSize:     100,
			ModifiedAtNS: 1,
			Metadata: metadata.AudioMetadata{
				Title:        tr.title,
				Album:        tr.album,
				Artists:      []string{tr.artist},
				AlbumArtists: []string{tr.artist},
				DiscNumber:   1,
				TrackNumber:  1,
			},
		}); err != nil {
			fail("import %s: %v", tr.artist, err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		fail("open raw sqlite: %v", err)
	}
	defer db.Close()

	artistID := func(name string) int64 {
		var id int64
		if err := db.QueryRowContext(ctx, `SELECT id FROM artists WHERE display_name=?`, name).Scan(&id); err != nil {
			fail("lookup artist %s: %v", name, err)
		}
		return id
	}
	albumID := func(title string) int64 {
		var id int64
		if err := db.QueryRowContext(ctx, `SELECT id FROM albums WHERE title=?`, title).Scan(&id); err != nil {
			fail("lookup album %s: %v", title, err)
		}
		return id
	}

	canonID := artistID("SawanoCanonical")
	conflictID := artistID("SawanoConflict")
	acceptID := artistID("AimerAccept")
	compID := artistID("LiSA feat. Uru")
	avRepID := artistID("AvatarReplaceArtist")
	avFailID := artistID("AvatarFailedArtist")
	aliasID := artistID("AliasPendingArtist")
	walpAlbID := albumID("Walpurgis")

	// Ring 1: Artist identity (1 conflict + 1 AI accept)
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id, source, external_id, display_name, raw_json, fetched_at) VALUES (?, 'musicbrainz', 'mbid-sawano-e2e', 'SawanoCanonical', '{}', '2026-11-28T00:00:00Z')`, canonID); err != nil {
		fail("insert external profile: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_match_candidates(artist_id, source, external_id, display_name, mbid, score, evidence_json, payload_json, status) VALUES
		(?, 'musicbrainz', 'mbid-sawano-e2e', 'SawanoCanonical', 'mbid-sawano-e2e', 96, '[]', '{}', 'candidate'),
		(?, 'musicbrainz', 'mbid-aimer-e2e', 'Aimer', 'mbid-aimer-e2e', 92, '[]', '{}', 'candidate'),
		(?, 'musicbrainz', 'mbid-comp-e2e', 'LiSA', 'mbid-comp-e2e', 75, '[]', '{}', 'candidate')`, conflictID, acceptID, compID); err != nil {
		fail("insert artist match candidates: %v", err)
	}
	if _, err := s.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetArtistMatch, TargetID: acceptID,
		Action: storage.AIActionRecommendAccept, Confidence: 91, Reason: "发行年份与曲目完全匹配", Model: "e2e",
	}); err != nil {
		fail("save artist ai decision: %v", err)
	}

	// Ring 1: High-confidence composite credit split (>=92%)
	if _, err := s.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetCreditSplit, TargetID: compID,
		Action: storage.AIActionRecommendAccept, Confidence: 97, Reason: "明确 feat. 合作署名", Model: "e2e",
		Payload: json.RawMessage(`{"isComposite":true,"parts":["LiSA","Uru"]}`),
	}); err != nil {
		fail("save credit split ai decision: %v", err)
	}

	// Ring 1: Pending avatars (1 replacement with cached current image, 1 audit_review failed)
	imgDir := filepath.Join(dataDir, "e2e-review-avatars")
	if err := os.MkdirAll(imgDir, 0o700); err != nil {
		fail("mkdir img dir: %v", err)
	}
	repOld := filepath.Join(imgDir, "rep-old.png")
	failOld := filepath.Join(imgDir, "fail-old.png")
	repBytes := makePNG(90, 70, 210)
	failBytes := makePNG(200, 90, 90)
	if err := os.WriteFile(repOld, repBytes, 0o600); err != nil {
		fail("write rep old png: %v", err)
	}
	if err := os.WriteFile(failOld, failBytes, 0o600); err != nil {
		fail("write fail old png: %v", err)
	}
	if err := s.SaveArtistImage(ctx, storage.ArtistImageInput{
		ArtistID: avRepID, Source: "deezer", RemoteURL: "https://example.invalid/old1.png",
		Hash: "e2erephash01", MIMEType: "image/png", CachePath: repOld, ByteSize: int64(len(repBytes)),
	}); err != nil {
		fail("save rep artist image: %v", err)
	}
	if err := s.SaveArtistImage(ctx, storage.ArtistImageInput{
		ArtistID: avFailID, Source: "deezer", RemoteURL: "https://example.invalid/old2.png",
		Hash: "e2efailhash02", MIMEType: "image/png", CachePath: failOld, ByteSize: int64(len(failBytes)),
	}); err != nil {
		fail("save fail artist image: %v", err)
	}
	if _, err := s.UpsertArtistImageCandidate(ctx, storage.ArtistImageCandidate{
		ArtistID: avRepID, Source: "deezer", ImageURL: "https://example.invalid/new1.png", PageURL: "https://example.invalid/p1",
		Title: "Portrait", Confidence: "high", ConfidenceScore: 91, Width: 800, Height: 800,
		Kind: "replacement", IssueType: "low_quality", Reason: "更高清正面人像",
	}); err != nil {
		fail("upsert rep candidate: %v", err)
	}
	if _, err := s.UpsertArtistImageCandidate(ctx, storage.ArtistImageCandidate{
		ArtistID: avFailID, Source: "ai_audit", ImageURL: "https://example.invalid/old2.png", Confidence: "medium", ConfidenceScore: 72, Width: 128, Height: 128,
		Kind: "audit_review", IssueType: "low_quality", Reason: "AI 审查疑点", WebSearchState: "failed", WebSearchNote: "联网搜图超时",
	}); err != nil {
		fail("upsert fail candidate: %v", err)
	}

	// Ring 1: Pending Chinese alias (1 item — we'll resolve it in E2E to test PJAX badge decrement + relay!)
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_external_profiles(artist_id, source, external_id, display_name, raw_json, fetched_at) VALUES (?, 'musicbrainz', 'mbid-alias-e2e', 'AliasPendingArtist', '{}', '2026-11-28T00:00:00Z')`, aliasID); err != nil {
		fail("insert alias external profile: %v", err)
	}
	jobRes, err := db.ExecContext(ctx, `INSERT INTO artist_alias_jobs(artist_id, owner_id, mbid, origin) VALUES (?, ?, 'mbid-alias-e2e', 'manual')`, aliasID, aliasID)
	if err != nil {
		fail("insert alias job: %v", err)
	}
	jobID, _ := jobRes.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO artist_alias_candidates(job_id, artist_id, owner_id, mbid, value, original_value, language, reason, evidence_json, status) VALUES (?, ?, ?, 'mbid-alias-e2e', '测试中文名', 'AliasPendingArtist', 'zh-Hans', '多译名冲突', '[]', 'pending')`, jobID, aliasID, aliasID); err != nil {
		fail("insert alias candidate: %v", err)
	}

	// Unified undo history: 1 applied AI decision
	if _, err := s.SaveAIReviewDecision(ctx, storage.AIReviewDecision{
		TargetKind: storage.AITargetAlbumSubject, TargetID: walpAlbID,
		Action: storage.AIActionAutoConfirm, Confidence: 98, Reason: "AI 高置信自动确认", Model: "e2e", Applied: true,
	}); err != nil {
		fail("save applied undo decision: %v", err)
	}

	// Ring 2: 1 ATTENTION acquisition task (RG stays unready to verify fallback!)
	if _, err := db.ExecContext(ctx, `INSERT INTO acquisition_tasks(public_id, idempotency_key, target_kind, target_key, rgid, title, artist, kind, torrent_title, torrent_size, download_ref, state, attention_reason) VALUES ('aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb', 'idem-e2e-1', 'rg', 'rg:cccccccc-1111-2222-3333-dddddddddddd', 'cccccccc-1111-2222-3333-dddddddddddd', 'Walpurgis', 'Aimer', 'Album', 'Aimer.flac', 100, 'ref', 'ATTENTION', 'library_timeout')`); err != nil {
		fail("insert attention task: %v", err)
	}

	// Ring 3: 1 unreferenced protected work + 1 missing audio file
	if _, err := s.CreateWork(ctx, storage.WorkInput{Title: "E2E Unreferenced Work", Type: "anime"}); err != nil {
		fail("create unreferenced work: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE audio_files SET status='missing' WHERE relative_path='s7/01.flac'`); err != nil {
		fail("mark missing file: %v", err)
	}
}
