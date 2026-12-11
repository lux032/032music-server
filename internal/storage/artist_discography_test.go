package storage

import (
	"reflect"
	"testing"

	"github.com/lux032/032music-server/internal/metadata"
)

func TestArtistDiscographyRelationsAndDateOrder(t *testing.T) {
	f := newAlbumMergeFixture(t)
	add := func(title, date string, year int, albumArtists, artists []string, raw map[string][]string) {
		t.Helper()
		if raw == nil {
			raw = map[string][]string{}
		}
		if date != "" {
			raw["DATE"] = []string{date}
		}
		if err := f.store.ImportTrack(f.ctx, ImportInput{LibraryID: f.library, RelativePath: title + "/01.flac", FileSize: 1, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: title, Album: title, Year: year, Artists: artists, AlbumArtists: albumArtists, DiscNumber: 1, TrackNumber: 1, Raw: raw}}); err != nil {
			t.Fatal(err)
		}
	}
	add("Older personal", "2021-01-01", 2021, []string{"Singer"}, []string{"Singer"}, map[string][]string{"ORIGINALDATE": {"2020-06-15"}})
	add("Joint", "2024/05/01", 2024, []string{"Singer", "Other"}, []string{"Singer"}, nil)
	add("Duet", "2024-11-01", 2024, []string{"Other"}, []string{"Singer", "Other"}, nil)
	add("Duet compilation", "2023-03-01", 2023, []string{"Various Artists"}, []string{"Singer", "Other"}, map[string][]string{"COMPILATION": {"1"}})
	add("Guest", "2024.12.01", 2024, []string{"Other"}, []string{"Singer"}, nil)
	add("Various", "2023-01-01", 2023, []string{"Various Artists"}, []string{"Singer"}, nil)
	add("Multi compilation", "2023-02-01", 2023, []string{"Singer", "Other"}, []string{"Singer"}, map[string][]string{"COMPILATION": {"1"}})
	add("Solo best", "2022-01-01", 2022, []string{"Singer"}, []string{"Singer"}, map[string][]string{"RELEASETYPE": {"compilation"}})
	add("Year only", "", 2024, []string{"Singer"}, []string{"Singer"}, nil)
	add("Undated", "", 0, []string{"Singer"}, []string{"Singer"}, nil)
	add("Edited", "2000-01-01", 2000, []string{"Singer"}, []string{"Singer"}, map[string][]string{"ORIGINALDATE": {"1998-01-01"}})
	add("Composer only", "2026-01-01", 2026, []string{"Other"}, []string{"Other"}, nil)
	add("Unrelated", "2027-01-01", 2027, []string{"Other"}, []string{"Other"}, nil)
	var singer int64
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT id FROM artists WHERE display_name='Singer'`).Scan(&singer); err != nil {
		t.Fatal(err)
	}
	composer := f.albumID(t, "Composer only")
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO track_artists(track_id,artist_id,position,role) SELECT id,?,0,'composer' FROM tracks WHERE album_id=?`, singer, composer); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateAlbum(f.ctx, f.albumID(t, "Edited"), AlbumEdit{Title: "Edited", ReleaseDate: "2025-01-01", OriginalReleaseDate: "1999-12-31"}); err != nil {
		t.Fatal(err)
	}
	releases, err := f.store.ArtistDiscography(f.ctx, singer)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	gotDates := map[string][2]string{}
	for _, r := range releases {
		got = append(got, r.Title+":"+r.Relation)
		gotDates[r.Title] = [2]string{r.ReleaseDate, r.OriginalReleaseDate}
	}
	want := []string{"Edited:personal", "Guest:appearance", "Duet:appearance", "Joint:collaboration", "Year only:personal", "Duet compilation:appearance", "Multi compilation:appearance", "Various:appearance", "Solo best:personal", "Older personal:personal", "Undated:personal"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("releases = %v, want %v", got, want)
	}
	wantDates := map[string][2]string{
		"Edited":         {"2025-01-01", "1999-12-31"},
		"Guest":          {"2024.12.01", ""},
		"Duet":           {"2024-11-01", ""},
		"Joint":          {"2024/05/01", ""},
		"Year only":      {"", ""},
		"Older personal": {"2021-01-01", "2020-06-15"},
		"Undated":        {"", ""},
	}
	for title, wantPair := range wantDates {
		if gotDates[title] != wantPair {
			t.Fatalf("dates[%s] = %v, want %v", title, gotDates[title], wantPair)
		}
	}
	var other int64
	if err := f.store.db.QueryRowContext(f.ctx, `SELECT id FROM artists WHERE display_name='Other'`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	otherReleases, err := f.store.ArtistDiscography(f.ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	for title, relation := range map[string]string{"Duet": "personal", "Duet compilation": "appearance", "Joint": "collaboration"} {
		found := false
		for _, release := range otherReleases {
			if release.Title == title && release.Relation == relation {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s must appear as %s for Other: %+v", title, relation, otherReleases)
		}
	}
	// The existing API keeps its album-credit-only contract, but shares date ordering.
	albums, err := f.store.ArtistAlbums(f.ctx, singer)
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, a := range albums {
		got = append(got, a.Title)
	}
	if want := []string{"Edited", "Joint", "Year only", "Multi compilation", "Solo best", "Older personal", "Undated"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("API albums = %v, want %v", got, want)
	}
	empty, err := f.store.ArtistDiscography(f.ctx, 999999)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty = %v, err = %v", empty, err)
	}
}
