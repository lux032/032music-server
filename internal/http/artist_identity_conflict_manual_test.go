package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

// requires_manual_review 只阻断自动/AI 合并：审核卡片与歌手页都必须给管理员
// 提供二次确认的合并入口与核验提示，提交后真实完成合并。
func TestManualReviewIdentityConflictOffersExplicitMerge(t *testing.T) {
	_, s, handler, _, cookie, csrf := rateLimitTestApp(t)
	ctx := context.Background()
	library, err := s.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ImportTrack(ctx, storage.ImportInput{LibraryID: library.ID, RelativePath: "Owner/01.flac", FileSize: 1, ModifiedAtNS: 1, Metadata: metadata.AudioMetadata{Title: "Owner Song", Album: "Owner Album", Artists: []string{"山崎佳祐"}, AlbumArtists: []string{"山崎佳祐"}, DiscNumber: 1, TrackNumber: 1}}); err != nil {
		t.Fatal(err)
	}
	artists, err := s.ArtistsForMatching(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var source, owner int64
	for _, artist := range artists {
		switch artist.Name {
		case "Artist":
			source = artist.ID
		case "山崎佳祐":
			owner = artist.ID
		}
	}
	if source == 0 || owner == 0 {
		t.Fatalf("artists=%+v", artists)
	}
	if err = s.UpsertExternalArtistProfile(ctx, owner, storage.ExternalArtistProfile{Source: "musicbrainz", ExternalID: "shared-y", DisplayName: "山崎佳祐"}); err != nil {
		t.Fatal(err)
	}
	if err = s.ReplaceArtistCandidates(ctx, source, []storage.ArtistCandidate{{Source: "musicbrainz", ExternalID: "shared-y", DisplayName: "山崎佳祐", Score: 85, RequiresManualReview: true}}); err != nil {
		t.Fatal(err)
	}
	candidates, _ := s.ArtistCandidates(ctx, source)
	candidate := candidates[0].ID
	render := func(path string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("GET %s %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	mergeAction := fmt.Sprintf(`/admin/artists/%d/identity-conflict/%d/merge`, source, candidate)
	review := render("/admin/matches?tab=identity&ai=conflict")
	for _, part := range []string{mergeAction, `data-inline-confirm="确认并入对方"`, "未能自动核验一致"} {
		if !strings.Contains(review, part) {
			t.Fatalf("review card missing %q", part)
		}
	}
	if strings.Contains(review, "当前状态不支持直接合并") {
		t.Fatal("manual-review conflict must not be presented as unmergeable")
	}
	profile := render(fmt.Sprintf("/admin/artists/%d?view=profile&identityConflict=%d", source, candidate))
	for _, part := range []string{`id="identity-merge-dialog"`, mergeAction, "未能自动核验一致"} {
		if !strings.Contains(profile, part) {
			t.Fatalf("artist page missing %q", part)
		}
	}
	rec := postAdminForm(t, handler, cookie, csrf, mergeAction, url.Values{"confirm": {"1"}, "expectedTarget": {fmt.Sprint(owner)}})
	if rec.Code != 303 || !strings.HasPrefix(rec.Header().Get("Location"), fmt.Sprintf("/admin/artists/%d?", owner)) {
		t.Fatalf("merge %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if detail, _ := s.ArtistDetail(ctx, source); detail.MergedIntoID != owner {
		t.Fatalf("expected merge into %d, got %+v", owner, detail.MergedIntoID)
	}
}
