package httpapi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/lux032/032music-server/internal/scanner"
	"github.com/lux032/032music-server/internal/storage"
)

const albumRulesPath = "/admin/library/rules"

type albumRulesSummary struct {
	DeleteCount      int64
	TrackDeleteCount int64
	MergeCount       int64
}

func (s albumRulesSummary) Total() int64 {
	return s.DeleteCount + s.TrackDeleteCount + s.MergeCount
}

type albumRuleRow struct {
	Value            string
	Action           string
	SourceTitle      string
	GroupingKey      string
	TargetAlbumID    int64
	TargetAlbumTitle string
	CreatedAt        string
}

type trackDeleteRuleRow struct {
	Value        string
	TrackTitle   string
	AlbumTitle   string
	RelativePath string
	CreatedAt    string
}

type albumRulesPageData struct {
	Chrome
	Notice           string
	DeleteRules      []albumRuleRow
	TrackDeleteRules []trackDeleteRuleRow
	MergeRules       []albumRuleRow
	Total            int
}

func (a *App) albumRulesSummary(ctx context.Context) albumRulesSummary {
	delCount, mergeCount, err := a.store.CountAlbumKeyRules(ctx)
	if err != nil {
		a.logger.Warn("count album key rules", "error", err)
		return albumRulesSummary{}
	}
	trackDelCount, err := a.store.CountTrackDeleteRules(ctx)
	if err != nil {
		a.logger.Warn("count track delete rules", "error", err)
		return albumRulesSummary{DeleteCount: delCount, MergeCount: mergeCount}
	}
	return albumRulesSummary{DeleteCount: delCount, TrackDeleteCount: trackDelCount, MergeCount: mergeCount}
}

func (a *App) handleAlbumRulesPage(w http.ResponseWriter, r *http.Request) {
	session, _ := a.sessions.get(r)
	rules, err := a.store.ListAlbumKeyRules(r.Context())
	if err != nil {
		a.renderAdminFeatureError(w, "rules", err)
		return
	}
	trackRules, err := a.store.ListTrackDeleteRules(r.Context())
	if err != nil {
		a.renderAdminFeatureError(w, "rules", err)
		return
	}
	data := albumRulesPageData{
		Chrome: a.chromeFor(r.Context(), session, "rules"),
		Notice: r.URL.Query().Get("notice"),
		Total:  len(rules) + len(trackRules),
	}
	for _, rule := range rules {
		row := albumRuleRow{
			Value:            strconv.FormatInt(rule.LibraryID, 10) + ":" + rule.GroupingKey,
			Action:           rule.Action,
			SourceTitle:      rule.SourceTitle,
			GroupingKey:      rule.GroupingKey,
			TargetAlbumID:    rule.TargetAlbumID,
			TargetAlbumTitle: rule.TargetAlbumTitle,
			CreatedAt:        rule.CreatedAt,
		}
		if rule.Action == "delete" {
			data.DeleteRules = append(data.DeleteRules, row)
		} else {
			data.MergeRules = append(data.MergeRules, row)
		}
	}
	for _, tr := range trackRules {
		data.TrackDeleteRules = append(data.TrackDeleteRules, trackDeleteRuleRow{
			Value:        encodeTrackDeleteRuleValue(tr.LibraryID, tr.RelativePath),
			TrackTitle:   tr.TrackTitle,
			AlbumTitle:   tr.AlbumTitle,
			RelativePath: tr.RelativePath,
			CreatedAt:    tr.CreatedAt,
		})
	}
	a.render(w, http.StatusOK, "album-rules.html", data)
}

func parseAlbumRuleKeys(values []string) []storage.AlbumKeyRuleKey {
	keys := make([]storage.AlbumKeyRuleKey, 0, len(values))
	for _, raw := range values {
		libText, groupingKey, ok := strings.Cut(raw, ":")
		if !ok || groupingKey == "" {
			continue
		}
		libID, err := strconv.ParseInt(libText, 10, 64)
		if err != nil || libID <= 0 {
			continue
		}
		keys = append(keys, storage.AlbumKeyRuleKey{LibraryID: libID, GroupingKey: groupingKey})
	}
	return keys
}

func (a *App) handleDeleteAlbumRules(w http.ResponseWriter, r *http.Request) {
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectWithNotice(w, r, albumRulesPath, "请求无效")
		return
	}
	keys := parseAlbumRuleKeys(r.Form["rule"])
	if len(keys) == 0 {
		redirectWithNotice(w, r, albumRulesPath, "请先选择要解除的规则")
		return
	}
	deleted, err := a.store.DeleteAlbumKeyRules(r.Context(), keys)
	if err != nil {
		a.logger.Error("delete album key rules", "error", err)
		http.Error(w, "delete rules failed", http.StatusInternalServerError)
		return
	}
	if deleted == 0 {
		redirectWithNotice(w, r, albumRulesPath, "没有可解除的规则（可能已被清理）")
		return
	}
	if r.FormValue("rescan") == "1" && a.scanner != nil {
		if _, scanErr := a.scanner.Start(r.Context(), "incremental"); scanErr == nil {
			redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条规则，并已启动增量扫描", deleted))
			return
		} else if errors.Is(scanErr, scanner.ErrScanRunning) {
			redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条规则（当前已有扫描在运行，请稍后重扫）", deleted))
			return
		} else {
			a.logger.Warn("start incremental scan after deleting album rules", "error", scanErr)
			redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条规则，但启动增量扫描失败", deleted))
			return
		}
	}
	redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条规则，下次扫描将按磁盘文件正常入库/归组", deleted))
}

func encodeTrackDeleteRuleValue(libraryID int64, relativePath string) string {
	return strconv.FormatInt(libraryID, 10) + ":" + base64.RawURLEncoding.EncodeToString([]byte(relativePath))
}

func parseTrackDeleteRuleKeys(values []string) []storage.TrackDeleteRuleKey {
	keys := make([]storage.TrackDeleteRuleKey, 0, len(values))
	for _, raw := range values {
		libText, encodedPath, ok := strings.Cut(raw, ":")
		if !ok || encodedPath == "" {
			continue
		}
		libID, err := strconv.ParseInt(libText, 10, 64)
		if err != nil || libID <= 0 {
			continue
		}
		decoded, err := base64.RawURLEncoding.DecodeString(encodedPath)
		if err != nil || len(decoded) == 0 {
			continue
		}
		keys = append(keys, storage.TrackDeleteRuleKey{LibraryID: libID, RelativePath: string(decoded)})
	}
	return keys
}

func (a *App) handleDeleteTrackRules(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !a.validCSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	keys := parseTrackDeleteRuleKeys(r.PostForm["trackRule"])
	if len(keys) == 0 {
		redirectWithNotice(w, r, albumRulesPath, "请先选择要解除的单曲屏蔽规则")
		return
	}
	deleted, deletedByLib, err := a.store.DeleteTrackDeleteRulesDetailed(r.Context(), keys)
	if err != nil {
		a.logger.Error("delete track delete rules", "error", err)
		http.Error(w, "delete track rules failed", http.StatusInternalServerError)
		return
	}
	if deleted == 0 {
		redirectWithNotice(w, r, albumRulesPath, "没有可解除的单曲屏蔽规则（可能已被清理）")
		return
	}
	if r.PostForm.Get("rescan") == "1" && a.scanner != nil {
		activeLibID := a.scanner.LibraryID()
		activeDeleted := deletedByLib[activeLibID]
		if activeDeleted == 0 {
			redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条单曲屏蔽规则（所选规则不属于当前活动扫描曲库，未触发扫描）", deleted))
			return
		}
		hasOtherLibs := len(deletedByLib) > 1
		if _, scanErr := a.scanner.Start(r.Context(), "incremental"); scanErr == nil {
			if hasOtherLibs {
				redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条单曲屏蔽规则，已为当前曲库启动增量扫描（其余曲库需在对应曲库扫描恢复）", deleted))
				return
			}
			redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条单曲屏蔽规则，并已启动增量扫描", deleted))
			return
		} else if errors.Is(scanErr, scanner.ErrScanRunning) {
			redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条单曲屏蔽规则（当前已有扫描在运行，请稍后重扫）", deleted))
			return
		} else {
			a.logger.Warn("start incremental scan after deleting track rules", "error", scanErr)
			redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条单曲屏蔽规则，但启动增量扫描失败", deleted))
			return
		}
	}
	redirectWithNotice(w, r, albumRulesPath, fmt.Sprintf("已解除 %d 条单曲屏蔽规则，下次扫描将按磁盘文件正常入库", deleted))
}
