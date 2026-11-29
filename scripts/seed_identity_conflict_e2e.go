//go:build ignore

// seed_identity_conflict_e2e.go seeds an isolated manual-review identity
// conflict ("Keisuke Yamasaki" tagged with the MBID already bound to
// "山崎佳祐") for tests/e2e/identity-conflict-merge.spec.js without touching
// shared fixtures.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "seed_identity_conflict_e2e: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	if len(os.Args) < 2 {
		fail("usage: seed_identity_conflict_e2e.go <db-path>")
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
	if err := s.EnsureLibrary(ctx, "ConflictE2ELib", "/conflict-e2e"); err != nil {
		fail("ensure library: %v", err)
	}
	lib, err := s.LibraryByRoot(ctx, "/conflict-e2e")
	if err != nil {
		fail("library by root: %v", err)
	}
	for i, name := range []string{"山崎佳祐", "Keisuke Yamasaki"} {
		if err := s.ImportTrack(ctx, storage.ImportInput{LibraryID: lib.ID, RelativePath: fmt.Sprintf("conflict/%02d.flac", i+1), FileSize: 1, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: fmt.Sprintf("Conflict Song %d", i+1), Album: fmt.Sprintf("Conflict Album %d", i+1), Artists: []string{name}, AlbumArtists: []string{name}, DiscNumber: 1, TrackNumber: 1}}); err != nil {
			fail("import %s: %v", name, err)
		}
	}
	artists, err := s.ArtistsForMatching(ctx)
	if err != nil {
		fail("artists: %v", err)
	}
	var owner, source int64
	for _, a := range artists {
		switch a.Name {
		case "山崎佳祐":
			owner = a.ID
		case "Keisuke Yamasaki":
			source = a.ID
		}
	}
	if owner == 0 || source == 0 {
		fail("seeded artists not found: %+v", artists)
	}
	const mbid = "33333333-3333-4333-8333-333333333333"
	if err := s.UpsertExternalArtistProfile(ctx, owner, storage.ExternalArtistProfile{Source: "musicbrainz", ExternalID: mbid, DisplayName: "山崎佳祐", Disambiguation: "J-pop composer/arranger", Country: "JP"}); err != nil {
		fail("owner profile: %v", err)
	}
	if err := s.ReplaceArtistCandidates(ctx, source, []storage.ArtistCandidate{{Source: "musicbrainz", ExternalID: mbid, MBID: mbid, DisplayName: "山崎佳祐", Disambiguation: "J-pop composer/arranger", Country: "JP", ArtistType: "Person", Score: 85, RequiresManualReview: true, Evidence: []string{"文件标签包含 MusicBrainz ID", "标签身份与歌手名称不一致，需要人工核对"}}}); err != nil {
		fail("candidates: %v", err)
	}
	fmt.Printf("source=%d owner=%d\n", source, owner)
}
