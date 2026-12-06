package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/lux032/032music-server/internal/storage"
)

var trackDeleteAlbumDetailPath = regexp.MustCompile(`^/admin/albums/(\d+)$`)

// selectedTrackIDs returns the posted track ids in submission order from an
// already-parsed request form.
func selectedTrackIDs(r *http.Request) []int64 {
	values := r.PostForm["track"]
	ids := make([]int64, 0, len(values))
	for _, value := range values {
		ids = append(ids, parseInt64(value))
	}
	return ids
}

// handleDeleteTracks removes one or more tracks from the library while leaving
// source audio files untouched on disk and recording file-level delete rules
// so rescans do not re-import them.
func (a *App) handleDeleteTracks(w http.ResponseWriter, r *http.Request) {
	// ParseForm MUST run before validCSRF (which calls FormValue and would
	// otherwise swallow malformed-body parse errors and expose partial fields).
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	back := safeAdminReturnTo(r.PostForm.Get("returnTo"), "/admin/tracks")
	ids := selectedTrackIDs(r)
	if len(ids) == 0 {
		redirectWithNotice(w, r, a.trackDeleteReturn(r.Context(), back, nil), "请先选择要移除的歌曲")
		return
	}
	res, err := a.store.DeleteTracks(r.Context(), ids)
	if err != nil {
		if errors.Is(err, storage.ErrTrackSelection) {
			redirectWithNotice(w, r, a.trackDeleteReturn(r.Context(), back, nil), "所选歌曲已变化，请刷新后重试")
			return
		}
		a.logger.Error("delete tracks", "error", err)
		http.Error(w, "操作失败", http.StatusInternalServerError)
		return
	}
	a.markPipelineStatsDirty()
	a.logger.Info("tracks deleted", "tracks", ids, "deletedTracks", res.DeletedTracks, "deletedAlbums", res.DeletedAlbumIDs)
	notice := "已从曲库移除 " + strconv.Itoa(res.DeletedTracks) + " 首歌曲（磁盘源文件未删除，可在规则页恢复）"
	if len(res.DeletedAlbumIDs) > 0 {
		notice += "；所属空专辑已一并移除"
	}
	redirectWithNotice(w, r, a.trackDeleteReturn(r.Context(), back, res.DeletedAlbumIDs), notice)
}

// trackDeleteReturn downgrades a detail-page redirect when removing tracks
// caused that album or artist to be removed by orphan cleanup.
func (a *App) trackDeleteReturn(ctx context.Context, back string, deletedAlbumIDs []int64) string {
	parsed, err := url.Parse(back)
	if err != nil {
		return back
	}
	if m := trackDeleteAlbumDetailPath.FindStringSubmatch(parsed.Path); m != nil {
		albumID := parseInt64(m[1])
		for _, deletedID := range deletedAlbumIDs {
			if deletedID == albumID {
				return "/admin/albums"
			}
		}
		if _, err := a.store.AlbumTitleByID(ctx, albumID); errors.Is(err, sql.ErrNoRows) {
			return "/admin/albums"
		}
		return back
	}
	return a.albumBulkReturn(ctx, back)
}
