//go:build ignore

// seed_credit_biography_e2e.go seeds isolated backstage credit artists across
// all 4 biography search states (found with multiple versions, web_not_found,
// structured_not_found, never) for tests/e2e/credit-biography-visibility.spec.js.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "seed_credit_biography_e2e: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	if len(os.Args) < 2 {
		fail("usage: seed_credit_biography_e2e.go <db-path>")
	}
	ctx := context.Background()
	s, err := storage.Open(os.Args[1])
	if err != nil {
		fail("open db: %v", err)
	}
	defer s.Close()
	if err := s.MarkSetupWizardCompleted(ctx); err != nil {
		fail("mark setup wizard completed: %v", err)
	}
	if err := s.EnsureLibrary(ctx, "CreditBioE2ELib", "/credit-bio-e2e"); err != nil {
		fail("ensure library: %v", err)
	}
	lib, err := s.LibraryByRoot(ctx, "/credit-bio-e2e")
	if err != nil {
		fail("library by root: %v", err)
	}

	tracks := []struct {
		path     string
		title    string
		composer string
		arranger string
	}{
		{"bio/01.flac", "Starlight Overture", "BioFoundComposer", "BioFoundComposer"},
		{"bio/02.flac", "Midnight Sketch", "BioWebMissComposer", ""},
		{"bio/03.flac", "Dawn Prelude", "BioWikiMissComposer", ""},
		{"bio/04.flac", "Twilight Study", "BioNeverComposer", ""},
	}
	for i, tr := range tracks {
		if err := s.ImportTrack(ctx, storage.ImportInput{
			LibraryID: lib.ID, RelativePath: tr.path, FileSize: 100, ModifiedAtNS: 1,
			Metadata: metadata.AudioMetadata{
				Title: tr.title, Album: "Credit Bio OST", Year: 2025,
				Artists: []string{"BioE2ESinger"}, AlbumArtists: []string{"BioE2ESinger"},
				Composer: tr.composer, Arranger: tr.arranger,
				DiscNumber: 1, TrackNumber: i + 1,
			},
		}); err != nil {
			fail("import %s: %v", tr.path, err)
		}
	}

	artists, err := s.ArtistsForMatching(ctx)
	if err != nil {
		fail("artists: %v", err)
	}
	ids := map[string]int64{}
	for _, a := range artists {
		ids[a.Name] = a.ID
	}
	foundID := ids["BioFoundComposer"]
	webMissID := ids["BioWebMissComposer"]
	wikiMissID := ids["BioWikiMissComposer"]
	neverID := ids["BioNeverComposer"]
	singerID := ids["BioE2ESinger"]
	if foundID == 0 || webMissID == 0 || wikiMissID == 0 || neverID == 0 || singerID == 0 {
		fail("missing seeded artist IDs: %+v", ids)
	}

	// 1. Found with 2 versions (wikipedia/ja + ai_web/zh-Hans)
	if err := s.UpsertArtistBiography(ctx, foundID, storage.ArtistBiography{
		Source: "wikipedia", Language: "ja",
		Biography: "日本の作曲家・編曲家。アニメやゲームの劇伴音楽を中心に多数の楽曲を手掛けている。",
		PageURL:   "https://ja.wikipedia.org/wiki/BioFoundComposer",
		Status:    "found",
	}); err != nil {
		fail("upsert found ja: %v", err)
	}
	if err := s.UpsertArtistBiography(ctx, foundID, storage.ArtistBiography{
		Source: "ai_web", Language: "zh-Hans",
		Biography:    "BioFoundComposer 是一位活跃于动画与游戏原声带领域的作曲家与编曲家，擅长管弦乐与流行融合编曲，代表作包括《Starlight Overture》。",
		PageURL:      "https://example.com/bio-found-composer",
		OriginSource: "web",
		Model:        "test-model",
		Status:       "found",
	}); err != nil {
		fail("upsert found ai_web: %v", err)
	}

	// 2. Web search missed (wikipedia missing + ai_web missing)
	if err := s.UpsertArtistBiography(ctx, webMissID, storage.ArtistBiography{
		Source: "wikipedia", Language: "zh", Status: "missing",
	}); err != nil {
		fail("upsert webMiss wiki: %v", err)
	}
	if err := s.UpsertArtistBiography(ctx, webMissID, storage.ArtistBiography{
		Source: "ai_web", Language: "zh-Hans", Status: "missing",
	}); err != nil {
		fail("upsert webMiss ai_web: %v", err)
	}

	// 3. Structured source missed only (wikipedia missing, no ai_web)
	if err := s.UpsertArtistBiography(ctx, wikiMissID, storage.ArtistBiography{
		Source: "wikipedia", Language: "zh", Status: "missing",
	}); err != nil {
		fail("upsert wikiMiss: %v", err)
	}

	out, _ := json.Marshal(map[string]int64{
		"found":    foundID,
		"webMiss":  webMissID,
		"wikiMiss": wikiMissID,
		"never":    neverID,
		"singer":   singerID,
	})
	fmt.Println(string(out))
}
