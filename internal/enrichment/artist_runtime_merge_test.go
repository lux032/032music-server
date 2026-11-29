package enrichment

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

// 截图场景：「Keisuke Yamasaki」文件标签带 MBID，该 MBID 已绑定到库内
// 「山崎佳祐」，MB 排序名为 "Yamasaki, Keisuke"。反转排序名应通过名称核验，
// 让耐久匹配任务直接确定性自动合并，且合并后任务不因源艺人已被并走而暂停。
func TestArtistRunAutoMergesReversedSortNameTaggedIdentity(t *testing.T) {
	const mbid = "22222222-2222-4222-8222-222222222222"
	manager := transportManager(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("network forbidden")
	}))
	s := manager.store
	ctx := context.Background()
	if err := s.SaveArtistImageSettings(ctx, storage.ArtistImageSettings{}); err != nil {
		t.Fatal(err)
	}
	_ = s.EnsureLibrary(ctx, "Test", "/music")
	library, _ := s.LibraryByRoot(ctx, "/music")
	if err := s.ImportTrack(ctx, storage.ImportInput{LibraryID: library.ID, RelativePath: "Owner/01.flac", FileSize: 1, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: "S1", Album: "A1", Artists: []string{"山崎佳祐"}, AlbumArtists: []string{"山崎佳祐"}, DiscNumber: 1, TrackNumber: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.ImportTrack(ctx, storage.ImportInput{LibraryID: library.ID, RelativePath: "Romaji/01.flac", FileSize: 1, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: "S2", Album: "A2", Artists: []string{"Keisuke Yamasaki"}, AlbumArtists: []string{"Keisuke Yamasaki"}, DiscNumber: 1, TrackNumber: 1, Raw: map[string][]string{"MUSICBRAINZ_ARTISTID": {mbid}}}}); err != nil {
		t.Fatal(err)
	}
	artists, _ := s.ArtistsForMatching(ctx)
	var ownerID, sourceID int64
	for _, a := range artists {
		switch a.Name {
		case "山崎佳祐":
			ownerID = a.ID
		case "Keisuke Yamasaki":
			sourceID = a.ID
		}
	}
	if ownerID == 0 || sourceID == 0 {
		t.Fatalf("artists=%+v", artists)
	}
	if err := s.UpsertExternalArtistProfile(ctx, ownerID, storage.ExternalArtistProfile{Source: "musicbrainz", ExternalID: mbid, DisplayName: "山崎佳祐", SortName: "Yamasaki, Keisuke", Country: "JP"}); err != nil {
		t.Fatal(err)
	}
	setting, _ := s.MetadataSourceSetting(ctx, "musicbrainz")
	setting.Enabled, setting.AutoMatch = true, true
	if err := s.SaveMetadataSourceSetting(ctx, setting); err != nil {
		t.Fatal(err)
	}
	run, err := manager.StartAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	manager.Wait()
	state, err := s.DurableArtistRun(ctx, run)
	if err != nil || state.Status != "completed" || state.PauseReason != "" || state.Matched < 1 {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if target, err := s.CanonicalArtistID(ctx, sourceID); err != nil || target != ownerID {
		t.Fatalf("expected auto merge into owner, target=%d err=%v", target, err)
	}
}
