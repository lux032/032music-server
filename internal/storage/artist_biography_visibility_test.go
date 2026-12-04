package storage

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lux032/032music-server/internal/metadata"
)

func TestArtistBiographySearchStatusAndDetail(t *testing.T) {
	f := newBackfillFixture(t)
	f.importArtistTrack(t, "A/01.flac", "NeverArtist")
	f.importArtistTrack(t, "B/01.flac", "WikiOnlyArtist")
	f.importArtistTrack(t, "C/01.flac", "WebMissArtist")
	f.importArtistTrack(t, "D/01.flac", "FoundArtist")
	f.importArtistTrack(t, "E/01.flac", "LocalBioArtist")
	f.importArtistTrack(t, "F/01.flac", "MergedSource")
	f.importArtistTrack(t, "G/01.flac", "MergedTarget")

	neverID := f.artistID(t, "NeverArtist")
	wikiID := f.artistID(t, "WikiOnlyArtist")
	webMissID := f.artistID(t, "WebMissArtist")
	foundID := f.artistID(t, "FoundArtist")
	localID := f.artistID(t, "LocalBioArtist")
	srcID := f.artistID(t, "MergedSource")
	dstID := f.artistID(t, "MergedTarget")

	// 1. never searched
	detail, err := f.store.ArtistDetail(f.ctx, neverID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.BiographySearchStatus.State != "never" || detail.BiographySearchStatus.LastSearchedAt != "" {
		t.Fatalf("never status = %+v, want state=never empty timestamp", detail.BiographySearchStatus)
	}

	// 2. structured_not_found (wikipedia + lastfm missing)
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,status,fetched_at) VALUES(?,'wikipedia','zh','','missing','2026-11-20T10:00:00.000Z'),(?, 'lastfm', 'en', '', 'missing', '2026-11-22T12:30:00.000Z')`, wikiID, wikiID); err != nil {
		t.Fatal(err)
	}
	detail, err = f.store.ArtistDetail(f.ctx, wikiID)
	if err != nil {
		t.Fatal(err)
	}
	st := detail.BiographySearchStatus
	if st.State != "structured_not_found" || st.LastSearchedAt != "2026-11-22T12:30:00.000Z" || !reflect.DeepEqual(st.StructuredSources, []string{"wikipedia", "lastfm"}) {
		t.Fatalf("structured_not_found status = %+v", st)
	}

	// 3. web_not_found (wikipedia missing + ai_web missing)
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,status,fetched_at) VALUES(?,'wikipedia','zh','','missing','2026-11-20T10:00:00.000Z'),(?, 'ai_web', 'zh-Hans', '', 'missing', '2026-11-25T08:15:00.000Z')`, webMissID, webMissID); err != nil {
		t.Fatal(err)
	}
	detail, err = f.store.ArtistDetail(f.ctx, webMissID)
	if err != nil {
		t.Fatal(err)
	}
	st = detail.BiographySearchStatus
	if st.State != "web_not_found" || st.WebSearchedAt != "2026-11-25T08:15:00.000Z" || st.LastSearchedAt != "2026-11-25T08:15:00.000Z" {
		t.Fatalf("web_not_found status = %+v", st)
	}

	// 4. found from artist_biographies
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,status,fetched_at) VALUES(?,'wikipedia','zh','这是一段测试简介。','found','2026-11-26T09:00:00.000Z')`, foundID); err != nil {
		t.Fatal(err)
	}
	detail, err = f.store.ArtistDetail(f.ctx, foundID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.BiographySearchStatus.State != "found" || detail.BiographySearchStatus.LastSearchedAt != "2026-11-26T09:00:00.000Z" {
		t.Fatalf("found status = %+v", detail.BiographySearchStatus)
	}

	// 5. user_biography local override counts as found even without artist_biographies rows
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE artists SET user_biography='手动填写的人物简介' WHERE id=?`, localID); err != nil {
		t.Fatal(err)
	}
	detail, err = f.store.ArtistDetail(f.ctx, localID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.BiographySource != "local" || detail.BiographySearchStatus.State != "found" {
		t.Fatalf("local bio status = source=%q status=%+v", detail.BiographySource, detail.BiographySearchStatus)
	}

	// 6. merged-source inheritance for missing search records and found biographies
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,status,fetched_at) VALUES(?,'ai_web','zh-Hans','','missing','2026-11-27T06:00:00.000Z')`, srcID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MergeArtists(f.ctx, srcID, dstID); err != nil {
		t.Fatal(err)
	}
	detail, err = f.store.ArtistDetail(f.ctx, dstID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.BiographySearchStatus.State != "web_not_found" || detail.BiographySearchStatus.WebSearchedAt != "2026-11-27T06:00:00.000Z" {
		t.Fatalf("inherited web_not_found status = %+v", detail.BiographySearchStatus)
	}
	summary, err := f.store.ArtistBiographySearchSummary(f.ctx, dstID)
	if err != nil || summary.State != "web_not_found" {
		t.Fatalf("ArtistBiographySearchSummary = %+v err=%v", summary, err)
	}

	// 7. Two-hop merge chain (A -> B -> C): C must load and select A's found biography.
	f.importArtistTrack(t, "H/01.flac", "ChainA")
	f.importArtistTrack(t, "I/01.flac", "ChainB")
	f.importArtistTrack(t, "J/01.flac", "ChainC")
	chainA := f.artistID(t, "ChainA")
	chainB := f.artistID(t, "ChainB")
	chainC := f.artistID(t, "ChainC")
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,status,fetched_at) VALUES(?,'wikipedia','zh','来自两跳合并源的简介。','found','2026-11-28T07:00:00.000Z')`, chainA); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MergeArtists(f.ctx, chainA, chainB); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MergeArtists(f.ctx, chainB, chainC); err != nil {
		t.Fatal(err)
	}
	detail, err = f.store.ArtistDetail(f.ctx, chainC)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Biography != "来自两跳合并源的简介。" || detail.BiographySearchStatus.State != "found" {
		t.Fatalf("two-hop merged bio = %q status=%+v", detail.Biography, detail.BiographySearchStatus)
	}
	// Duplicate (source, language) across merge chain must deduplicate to the newest version.
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,status,fetched_at) VALUES(?,'wikipedia','zh','目标行较新简介。','found','2026-11-29T07:00:00.000Z')`, chainC); err != nil {
		t.Fatal(err)
	}
	detail, err = f.store.ArtistDetail(f.ctx, chainC)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Biographies) != 1 || detail.Biography != "目标行较新简介。" {
		t.Fatalf("expected deduplicated newest (wikipedia,zh), got count=%d bio=%q", len(detail.Biographies), detail.Biography)
	}

	// 8. Unselected found biography (language mismatch) must NOT be reported as web_not_found or structured_not_found,
	//    and its timestamp must reflect the successful fetch rather than a later miss in another language.
	f.importArtistTrack(t, "K/01.flac", "OtherLangWeb")
	f.importArtistTrack(t, "L/01.flac", "OtherLangWiki")
	otherWebID := f.artistID(t, "OtherLangWeb")
	otherWikiID := f.artistID(t, "OtherLangWiki")
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,status,fetched_at) VALUES(?,'ai_web','zh-Hant','繁體中文網路整理簡介。','found','2026-11-28T09:00:00.000Z')`, otherWebID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,status,fetched_at) VALUES(?,'wikipedia','ko','한국어 위키백과 소개입니다.','found','2026-11-28T10:00:00.000Z'),(?,'wikipedia','zh','','missing','2026-11-29T12:00:00.000Z')`, otherWikiID, otherWikiID); err != nil {
		t.Fatal(err)
	}
	detail, err = f.store.ArtistDetail(f.ctx, otherWebID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Biography != "" || len(detail.Biographies) != 1 || detail.BiographySearchStatus.State != "found_other_language" {
		t.Fatalf("unselected ai_web should report found_other_language: bio=%q count=%d status=%+v", detail.Biography, len(detail.Biographies), detail.BiographySearchStatus)
	}
	detail, err = f.store.ArtistDetail(f.ctx, otherWikiID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Biography != "" || len(detail.Biographies) != 1 || detail.BiographySearchStatus.State != "found_other_language" || detail.BiographySearchStatus.LastSearchedAt != "2026-11-28T10:00:00.000Z" {
		t.Fatalf("unselected wikipedia should report found_other_language with found timestamp: bio=%q count=%d status=%+v", detail.Biography, len(detail.Biographies), detail.BiographySearchStatus)
	}

	// 9. Undated ai_web miss (fetched_at = '') still resolves to web_not_found rather than never.
	f.importArtistTrack(t, "M/01.flac", "UndatedWebMiss")
	undatedID := f.artistID(t, "UndatedWebMiss")
	if _, err := f.store.db.ExecContext(f.ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,status,fetched_at) VALUES(?,'ai_web','zh-Hans','','missing','')`, undatedID); err != nil {
		t.Fatal(err)
	}
	detail, err = f.store.ArtistDetail(f.ctx, undatedID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.BiographySearchStatus.State != "web_not_found" || detail.BiographySearchStatus.WebSearchedAt != "" || detail.BiographySearchStatus.LastSearchedAt != "" {
		t.Fatalf("undated ai_web miss = %+v, want state=web_not_found empty dates", detail.BiographySearchStatus)
	}
}

func TestArtistBiographyAnchorCreditsAndPerformers(t *testing.T) {
	f := newBackfillFixture(t)
	importTrack := func(path string, meta metadata.AudioMetadata) {
		t.Helper()
		meta.DiscNumber = 1
		if meta.TrackNumber == 0 {
			meta.TrackNumber = 1
		}
		if err := f.store.ImportTrack(f.ctx, ImportInput{
			LibraryID: f.library, RelativePath: path, FileSize: 100, ModifiedAtNS: 1, Metadata: meta,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Pure behind-the-scenes creator: 2 composer tracks + 1 arranger track across 2 albums.
	importTrack("credit/01.flac", metadata.AudioMetadata{
		Title: "Starlight Theme", Album: "Anime OST Vol.1", Year: 2024,
		Artists: []string{"LeadSingerA"}, AlbumArtists: []string{"LeadSingerA"},
		Composer: "PureCreator", Arranger: "PureCreator", TrackNumber: 1,
	})
	importTrack("credit/02.flac", metadata.AudioMetadata{
		Title: "Moonlight Overture", Album: "Game Soundtrack", Year: 2023,
		Artists: []string{"LeadSingerB"}, AlbumArtists: []string{"LeadSingerB"},
		Composer: "PureCreator", TrackNumber: 2,
	})
	// Missing/hidden track should not leak into anchor works.
	importTrack("credit/03.flac", metadata.AudioMetadata{
		Title: "Deleted Song", Album: "Deleted Album", Year: 2025,
		Artists: []string{"LeadSingerC"}, AlbumArtists: []string{"LeadSingerC"},
		Lyricist: "PureCreator", TrackNumber: 3,
	})
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE audio_files SET status='missing' WHERE relative_path='credit/03.flac'`); err != nil {
		t.Fatal(err)
	}

	pureID := f.artistID(t, "PureCreator")
	anchor, err := f.store.ArtistBiographyAnchor(f.ctx, pureID)
	if err != nil {
		t.Fatal(err)
	}
	if anchor.HasPerformerWorks {
		t.Fatalf("pure credit artist must have HasPerformerWorks=false, got %+v", anchor)
	}
	wantRoles := []string{"composer", "arranger"}
	if !reflect.DeepEqual(anchor.CreditRoles, wantRoles) {
		t.Fatalf("CreditRoles = %v, want %v", anchor.CreditRoles, wantRoles)
	}
	wantAlbums := []string{"Anime OST Vol.1", "Game Soundtrack"}
	if !reflect.DeepEqual(anchor.KnownAlbums, wantAlbums) {
		t.Fatalf("KnownAlbums = %v, want %v", anchor.KnownAlbums, wantAlbums)
	}
	wantTracks := []string{"Moonlight Overture", "Starlight Theme"}
	if !reflect.DeepEqual(anchor.KnownTracks, wantTracks) {
		t.Fatalf("KnownTracks = %v, want %v", anchor.KnownTracks, wantTracks)
	}

	// Mixed performer + credit artist: performer works MUST precede credit-only works.
	importTrack("mixed/01.flac", metadata.AudioMetadata{
		Title: "Solo Single", Album: "Own Album", Year: 2022,
		Artists: []string{"MixedArtist"}, AlbumArtists: []string{"MixedArtist"},
		TrackNumber: 1,
	})
	importTrack("mixed/02.flac", metadata.AudioMetadata{
		Title: "Provided Track", Album: "Other Singer Album", Year: 2025,
		Artists: []string{"OtherSinger"}, AlbumArtists: []string{"OtherSinger"},
		Composer: "MixedArtist", Producer: "MixedArtist", TrackNumber: 2,
	})
	mixedID := f.artistID(t, "MixedArtist")
	mixedAnchor, err := f.store.ArtistBiographyAnchor(f.ctx, mixedID)
	if err != nil {
		t.Fatal(err)
	}
	if !mixedAnchor.HasPerformerWorks {
		t.Fatalf("mixed artist must have HasPerformerWorks=true")
	}
	if len(mixedAnchor.KnownAlbums) < 2 || mixedAnchor.KnownAlbums[0] != "Own Album" {
		t.Fatalf("expected performer album first, got %v", mixedAnchor.KnownAlbums)
	}
	if len(mixedAnchor.KnownTracks) < 2 || mixedAnchor.KnownTracks[0] != "Solo Single" {
		t.Fatalf("expected performer track first, got %v", mixedAnchor.KnownTracks)
	}
	if !reflect.DeepEqual(mixedAnchor.CreditRoles, []string{"composer", "producer"}) {
		t.Fatalf("mixed CreditRoles = %v, want [composer producer]", mixedAnchor.CreditRoles)
	}

	// Merged source credit artist inherits credit roles/works onto canonical artist.
	importTrack("merged/01.flac", metadata.AudioMetadata{
		Title: "Alias Composed Song", Album: "Alias Album", Year: 2021,
		Artists: []string{"LeadSingerA"}, AlbumArtists: []string{"LeadSingerA"},
		Lyricist: "PureCreatorAlias", TrackNumber: 1,
	})
	aliasID := f.artistID(t, "PureCreatorAlias")
	if _, err := f.store.MergeArtists(f.ctx, aliasID, pureID); err != nil {
		t.Fatal(err)
	}
	mergedAnchor, err := f.store.ArtistBiographyAnchor(f.ctx, pureID)
	if err != nil {
		t.Fatal(err)
	}
	foundLyricist := false
	for _, r := range mergedAnchor.CreditRoles {
		if r == "lyricist" {
			foundLyricist = true
		}
	}
	foundAliasTrack := false
	for _, tr := range mergedAnchor.KnownTracks {
		if tr == "Alias Composed Song" {
			foundAliasTrack = true
		}
	}
	if !foundLyricist || !foundAliasTrack {
		t.Fatalf("expected merged credit role/track inherited, got %+v", mergedAnchor)
	}

	// Deduplication must happen BEFORE applying the anchor cap (including Unicode case & whitespace)
	// so repeated editions with the same title do not crowd out older distinct works.
	for i, dupAlbum := range []string{"Écho OST", "écho ost", "\u3000Écho OST\u3000", "ÉCHO OST", "écho OST", "Écho Ost"} {
		importTrack("dedup/a"+string(rune('0'+i))+".flac", metadata.AudioMetadata{
			Title: "Same Track", Album: dupAlbum, Year: 2025 - i,
			Artists: []string{"LeadSingerA"}, AlbumArtists: []string{"LeadSingerA"},
			Composer: "DedupCreator", TrackNumber: i + 1,
		})
	}
	importTrack("dedup/distinct.flac", metadata.AudioMetadata{
		Title: "Distinct Earlier Track", Album: "Distinct Earlier OST", Year: 2018,
		Artists: []string{"LeadSingerA"}, AlbumArtists: []string{"LeadSingerA"},
		Composer: "DedupCreator", TrackNumber: 9,
	})
	dedupID := f.artistID(t, "DedupCreator")
	dedupAnchor, err := f.store.ArtistBiographyAnchor(f.ctx, dedupID)
	if err != nil {
		t.Fatal(err)
	}
	if len(dedupAnchor.KnownAlbums) != 2 {
		t.Fatalf("expected 2 distinct albums after Unicode dedup before limit, got %v", dedupAnchor.KnownAlbums)
	}
	hasDistinctAlbum := false
	for _, a := range dedupAnchor.KnownAlbums {
		if a == "Distinct Earlier OST" {
			hasDistinctAlbum = true
		}
	}
	if !hasDistinctAlbum {
		t.Fatalf("older distinct album crowded out by duplicate titles: %v", dedupAnchor.KnownAlbums)
	}
	if len(dedupAnchor.KnownTracks) != 2 {
		t.Fatalf("expected 2 distinct tracks after dedup before limit, got %v", dedupAnchor.KnownTracks)
	}

	// Single-edition ranking: a directly credited 1990 album sharing a title with a 2025 featured
	// compilation must NOT combine direct-credit + 2025 to outrank a directly credited 2020 album.
	importTrack("rank/1990.flac", metadata.AudioMetadata{
		Title: "Old Song", Album: "Shared Title", Year: 1990,
		Artists: []string{"RankSinger"}, AlbumArtists: []string{"RankSinger"},
		TrackNumber: 1,
	})
	importTrack("rank/2020.flac", metadata.AudioMetadata{
		Title: "Mid Song", Album: "Direct 2020 Album", Year: 2020,
		Artists: []string{"RankSinger"}, AlbumArtists: []string{"RankSinger"},
		TrackNumber: 1,
	})
	importTrack("rank/2025.flac", metadata.AudioMetadata{
		Title: "Guest Song", Album: "Shared Title", Year: 2025,
		Artists: []string{"RankSinger"}, AlbumArtists: []string{"Various Artists"},
		TrackNumber: 1,
	})
	rankID := f.artistID(t, "RankSinger")
	rankAnchor, err := f.store.ArtistBiographyAnchor(f.ctx, rankID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rankAnchor.KnownAlbums) < 2 || rankAnchor.KnownAlbums[0] != "Direct 2020 Album" {
		t.Fatalf("expected Direct 2020 Album to rank ahead of 1990 direct / 2025 non-album-artist Shared Title, got %v", rankAnchor.KnownAlbums)
	}
}

func TestArtistBiographyDisplaySimplifiedFallback(t *testing.T) {
	f := newBackfillFixture(t)
	f.importArtistTrack(t, "A/01.flac", "美波")
	f.importArtistTrack(t, "B/01.flac", "手写繁体艺人")
	f.importArtistTrack(t, "C/01.flac", "ProfileTrad")
	f.importArtistTrack(t, "D/01.flac", "ProfileJapanese")
	f.importArtistTrack(t, "E/01.flac", "ProfileKanaParen")
	f.importArtistTrack(t, "F/01.flac", "ProfileEnglishWithHan")
	f.importArtistTrack(t, "G/01.flac", "ProfileNonLastFM")
	minamiID := f.artistID(t, "美波")
	localID := f.artistID(t, "手写繁体艺人")
	profileTradID := f.artistID(t, "ProfileTrad")
	profileJaID := f.artistID(t, "ProfileJapanese")
	profileKanaParenID := f.artistID(t, "ProfileKanaParen")
	profileEnHanID := f.artistID(t, "ProfileEnglishWithHan")
	profileNonLastFMID := f.artistID(t, "ProfileNonLastFM")

	const tradWiki = "美波，日本女性創作歌手，以演唱2019年春季動畫《家有女友》片頭曲《聲嘶力竭》正式主流出道，並以此曲知名於動畫圈。"
	if err := f.store.UpsertArtistBiography(f.ctx, minamiID, ArtistBiography{
		Source: "wikipedia", Language: "zh", Biography: tradWiki, PageURL: "https://zh.wikipedia.org/wiki/美波",
	}); err != nil {
		t.Fatal(err)
	}

	const localTrad = "這是管理員手動填寫的繁體中文簡介，不應被自動改寫。"
	if _, err := f.store.db.ExecContext(f.ctx, `UPDATE artists SET user_biography=? WHERE id=?`, localTrad, localID); err != nil {
		t.Fatal(err)
	}

	if err := f.store.UpsertExternalArtistProfile(f.ctx, profileTradID, ExternalArtistProfile{
		Source: "lastfm", ExternalID: "lfm-trad", DisplayName: "ProfileTrad", Biography: "台灣獨立樂團，發表多張熱門專輯。",
	}); err != nil {
		t.Fatal(err)
	}
	const jaProfileBio = "米津玄師は日本のシンガーソングライター、音楽プロデューサーである。"
	if err := f.store.UpsertExternalArtistProfile(f.ctx, profileJaID, ExternalArtistProfile{
		Source: "lastfm", ExternalID: "lfm-ja", DisplayName: "ProfileJapanese", Biography: jaProfileBio,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertExternalArtistProfile(f.ctx, profileKanaParenID, ExternalArtistProfile{
		Source: "lastfm", ExternalID: "lfm-kana-paren", DisplayName: "ProfileKanaParen", Biography: "美波（みなみ）是日本創作歌手。",
	}); err != nil {
		t.Fatal(err)
	}
	const enHanBio = "張學友 (Jacky Cheung) is a Hong Kong singer."
	if err := f.store.UpsertExternalArtistProfile(f.ctx, profileEnHanID, ExternalArtistProfile{
		Source: "lastfm", ExternalID: "lfm-en-han", DisplayName: "ProfileEnglishWithHan", Biography: enHanBio,
	}); err != nil {
		t.Fatal(err)
	}
	const nonLastFMTrad = "台灣獨立樂團，發表多張熱門專輯。"
	if err := f.store.UpsertExternalArtistProfile(f.ctx, profileNonLastFMID, ExternalArtistProfile{
		Source: "musicbrainz", ExternalID: "mb-trad", DisplayName: "ProfileNonLastFM", Biography: nonLastFMTrad,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. TargetLanguage = zh-Hans: main display converts native zh to Simplified,
	//    while preserving stored DB row and preview Biographies slice as original Traditional.
	if err := f.store.SaveBiographySettings(f.ctx, BiographySettings{
		PreferredLanguages: "zh,ja,en",
		SourcePriority:     "wikipedia,lastfm",
		WikipediaEnabled:   true,
		EnglishFallback:    true,
		CacheDays:          30,
		TargetLanguage:     "zh-Hans",
		AITranslateEnabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	detail, err := f.store.ArtistDetail(f.ctx, minamiID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail.Biography, "创作歌手") || !strings.Contains(detail.Biography, "动画") || strings.Contains(detail.Biography, "創作") {
		t.Fatalf("expected Simplified Chinese display fallback, got %q", detail.Biography)
	}
	if len(detail.Biographies) != 1 || detail.Biographies[0].Biography != tradWiki {
		t.Fatalf("expected preview Biographies to preserve original Traditional text, got %+v", detail.Biographies)
	}
	stored, err := f.store.ArtistBiographies(f.ctx, minamiID)
	if err != nil || len(stored) != 1 || stored[0].Biography != tradWiki {
		t.Fatalf("expected persisted DB row untouched, got %+v err=%v", stored, err)
	}

	// 2. Local hand-written biography must never be converted.
	localDetail, err := f.store.ArtistDetail(f.ctx, localID)
	if err != nil {
		t.Fatal(err)
	}
	if localDetail.BiographySource != "local" || localDetail.Biography != localTrad {
		t.Fatalf("expected local hand-written biography untouched, got source=%q bio=%q", localDetail.BiographySource, localDetail.Biography)
	}

	// 3. Profile fallback converts Chinese text to Simplified, but leaves Japanese text untouched.
	profTradDetail, err := f.store.ArtistDetail(f.ctx, profileTradID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(profTradDetail.Biography, "台湾独立乐团") || strings.Contains(profTradDetail.Biography, "樂團") {
		t.Fatalf("expected Chinese profile fallback converted to Simplified, got %q", profTradDetail.Biography)
	}
	profJaDetail, err := f.store.ArtistDetail(f.ctx, profileJaID)
	if err != nil {
		t.Fatal(err)
	}
	if profJaDetail.Biography != jaProfileBio {
		t.Fatalf("expected Japanese profile fallback untouched, got %q", profJaDetail.Biography)
	}
	profKanaParenDetail, err := f.store.ArtistDetail(f.ctx, profileKanaParenID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(profKanaParenDetail.Biography, "创作歌手") || strings.Contains(profKanaParenDetail.Biography, "創作") {
		t.Fatalf("expected Chinese Last.fm profile with parenthetical kana converted, got %q", profKanaParenDetail.Biography)
	}
	profEnHanDetail, err := f.store.ArtistDetail(f.ctx, profileEnHanID)
	if err != nil {
		t.Fatal(err)
	}
	if profEnHanDetail.Biography != enHanBio {
		t.Fatalf("expected English profile with Han name untouched, got %q", profEnHanDetail.Biography)
	}
	profNonLastFMDetail, err := f.store.ArtistDetail(f.ctx, profileNonLastFMID)
	if err != nil {
		t.Fatal(err)
	}
	if profNonLastFMDetail.Biography != nonLastFMTrad {
		t.Fatalf("expected non-Last.fm profile fallback untouched, got %q", profNonLastFMDetail.Biography)
	}

	// 4. TargetLanguage = zh-Hant: native zh must NOT be converted to Simplified.
	if err := f.store.SaveBiographySettings(f.ctx, BiographySettings{
		PreferredLanguages: "zh,ja,en",
		SourcePriority:     "wikipedia,lastfm",
		WikipediaEnabled:   true,
		EnglishFallback:    true,
		CacheDays:          30,
		TargetLanguage:     "zh-Hant",
		AITranslateEnabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	hantDetail, err := f.store.ArtistDetail(f.ctx, minamiID)
	if err != nil {
		t.Fatal(err)
	}
	if hantDetail.Biography != tradWiki {
		t.Fatalf("expected zh-Hant target to preserve Traditional biography, got %q", hantDetail.Biography)
	}
}
