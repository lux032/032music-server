package dailydiscovery

import (
	"testing"

	"github.com/lux032/032music-server/internal/listenbrainz"
	"github.com/lux032/032music-server/internal/storage"
)

func TestAliasResolverMergesLocalAndExternalGroupsAndStats(t *testing.T) {
	localGroups := [][]string{
		{"米津玄師", "Kenshi Yonezu"},
		{"結束バンド", "kessoku band"},
	}
	userGroups := []storage.DailyDiscoveryAliasGroup{
		{GroupID: 1, Names: []string{"宇多田ヒカル", "宇多田光"}},
		{GroupID: 2, Names: []string{"澤野弘之", "SawanoHiroyuki[nZk]"}},
	}
	r := NewAliasResolver(localGroups, userGroups)

	if !r.SameArtist("米津玄師", "Kenshi Yonezu") {
		t.Fatalf("expected 米津玄師 and Kenshi Yonezu to merge")
	}
	if !r.SameArtist("宇多田ヒカル", "宇多田光") {
		t.Fatalf("expected 宇多田ヒカル and 宇多田光 to merge")
	}
	if !r.SameArtist("澤野弘之", "SawanoHiroyuki[nZk]") {
		t.Fatalf("expected Sawano aliases to merge")
	}

	allTime := []listenbrainz.ArtistStat{
		{ArtistName: "米津玄師", ListenCount: 1001},
		{ArtistName: "Kenshi Yonezu", ListenCount: 804},
		{ArtistName: "宇多田ヒカル", ListenCount: 277},
		{ArtistName: "宇多田光", ListenCount: 252},
	}
	// Add 29 more distinct artists so an extra artist sits outside Top 30.
	for i := 0; i < 29; i++ {
		allTime = append(allTime, listenbrainz.ArtistStat{
			ArtistName:  "TopArtist" + string(rune('A'+i)),
			ListenCount: 500 - i,
		})
	}
	quarter := []listenbrainz.ArtistStat{
		{ArtistName: "音乃瀬奏", ListenCount: 116},
	}
	week := []listenbrainz.ArtistStat{
		{ArtistName: "音乃瀬奏", ListenCount: 24},
	}

	merged, byKey := MergeArtistStats(r, allTime, quarter, week, nil)
	yonezu := byKey[r.Canonical("Kenshi Yonezu")]
	if yonezu == nil || yonezu.AllTimePlays != 1805 || !yonezu.IsTop30 {
		t.Fatalf("unexpected merged Yonezu stat: %+v", yonezu)
	}
	utada := byKey[r.Canonical("宇多田光")]
	if utada == nil || utada.AllTimePlays != 529 || !utada.IsTop30 {
		t.Fatalf("unexpected merged Utada stat: %+v", utada)
	}
	kanade := byKey[r.Canonical("音乃瀬奏")]
	if kanade == nil || kanade.IsTop30 || !kanade.IsRising {
		t.Fatalf("expected 音乃瀬奏 to be rising (not Top30), got %+v (total=%d)", kanade, len(merged))
	}
}

func TestDedupeWatchlistAndAlbumTrackAudit(t *testing.T) {
	r := NewAliasResolver([][]string{{"夢限大みゅーたいぷ", "Mugendai Mewtype"}}, nil)

	// Dedupe key normalizes version suffixes and merges aliases.
	k1 := BuildReleaseKey(r, "夢限大みゅーたいぷ", "It's Our Choice (Deluxe Edition)")
	k2 := BuildReleaseKey(r, "Mugendai Mewtype", "It's Our Choice")
	if k1 == "" || k1 != k2 {
		t.Fatalf("expected matching release keys, got %q vs %q", k1, k2)
	}

	// Future date check.
	if !IsFutureRelease("2027-01-27", "2026-11-28") {
		t.Fatalf("expected 2027-01-27 to be future on 2026-11-28")
	}
	if IsFutureRelease("2026-11-25", "2026-11-28") {
		t.Fatalf("expected 2026-11-25 to be due on 2026-11-28")
	}

	// Listen index + Album old-single audit:
	// Album has 3 previously released/listened singles + 2 brand new songs + 1 instrumental.
	listens := NewListenIndex(r, []listenbrainz.Listen{
		{ListenedAt: 1764000000, ArtistName: "夢限大みゅーたいぷ", TrackName: "夢我夢中", ReleaseName: "夢我夢中"},
	})
	seen := []storage.DailyDiscoverySeenRelease{
		{CanonicalArtist: r.Canonical("夢限大みゅーたいぷ"), Title: "in my words", Disposition: "reported"},
	}
	explicit := []string{"愛は衝動"}
	tracks := []string{
		"夢我夢中",
		"in my words",
		"愛は衝動",
		"Brand New Song A",
		"Brand New Song B",
		"夢我夢中 (Instrumental)",
	}
	audit := AuditAlbumTracks(r, "夢限大みゅーたいぷ", tracks, listens, seen, explicit)
	if audit.FullyOld || audit.TotalTracks != 5 || audit.ExcludedSingleCount != 3 || audit.NewTrackCount != 2 {
		t.Fatalf("unexpected partial-new album audit: %+v", audit)
	}

	// If ALL vocal tracks are already heard/seen -> FullyOld = true (must skip).
	allOldAudit := AuditAlbumTracks(r, "夢限大みゅーたいぷ", []string{"夢我夢中", "in my words", "愛は衝動", "in my words - Off Vocal"}, listens, seen, explicit)
	if !allOldAudit.FullyOld || allOldAudit.NewTrackCount != 0 || allOldAudit.ExcludedSingleCount != 3 {
		t.Fatalf("expected FullyOld=true when all tracks old, got %+v", allOldAudit)
	}
}
