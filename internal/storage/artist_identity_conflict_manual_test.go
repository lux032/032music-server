package storage

import (
	"testing"
)

func TestArtistProfileNameMatchesReversedSortName(t *testing.T) {
	profile := ExternalArtistProfile{Source: "musicbrainz", DisplayName: "山崎佳祐", SortName: "Yamasaki, Keisuke"}
	for _, name := range []string{"Keisuke Yamasaki", "keisuke  yamasaki", "Yamasaki, Keisuke", "山崎佳祐"} {
		if !ArtistProfileNameMatches(name, profile) {
			t.Fatalf("%q should match %+v", name, profile)
		}
	}
	for _, name := range []string{"Yamasaki Keisuke Jr", "Keisuke", "Kei Yamasaki"} {
		if ArtistProfileNameMatches(name, profile) {
			t.Fatalf("%q must not match %+v", name, profile)
		}
	}
	multi := ExternalArtistProfile{Source: "musicbrainz", DisplayName: "X", SortName: "A, B, C"}
	if ArtistProfileNameMatches("B A", multi) || ArtistProfileNameMatches("C, B A", multi) {
		t.Fatal("multi-comma sort names must not be reversed")
	}
}

// A manual-review flag blocks automatic/AI merges but not an administrator's
// explicit, double-confirmed merge from the review card or artist page.
func TestManualReviewConflictAllowsHumanMergeOnly(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)
	_, _, _, source := seedEnrichmentEntities(t, s, ctx)
	result, err := s.db.ExecContext(ctx, `INSERT INTO artists(display_name,sort_name,identity_key) VALUES('山崎佳祐','山崎佳祐','yamasaki')`)
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := result.LastInsertId()
	if err = s.UpsertExternalArtistProfile(ctx, owner, ExternalArtistProfile{Source: "musicbrainz", ExternalID: "mbid-y", DisplayName: "山崎佳祐"}); err != nil {
		t.Fatal(err)
	}
	if err = s.ReplaceArtistCandidates(ctx, source, []ArtistCandidate{{Source: "musicbrainz", ExternalID: "mbid-y", DisplayName: "山崎佳祐", Score: 85, RequiresManualReview: true}}); err != nil {
		t.Fatal(err)
	}
	candidates, _ := s.ArtistCandidates(ctx, source)
	candidate := candidates[0].ID
	conflict, err := s.ArtistIdentityConflict(ctx, source, candidate)
	if err != nil || conflict.CanMerge || !conflict.CanManualMerge || !conflict.RequiresManualReview {
		t.Fatalf("conflict=%+v err=%v", conflict, err)
	}
	if merged, _, err := s.MergeArtistConflictByAI(ctx, source, candidate, owner); err != nil || merged {
		t.Fatalf("AI merge must stay blocked: merged=%v err=%v", merged, err)
	}
	if _, err = s.MergeArtistsForIdentityConflict(ctx, source, candidate, owner); err != nil {
		t.Fatalf("human merge should be allowed: %v", err)
	}
	if target, err := s.CanonicalArtistID(ctx, source); err != nil || target != owner {
		t.Fatalf("target=%d err=%v", target, err)
	}
}
