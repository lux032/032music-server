package httpapi

import (
	"strings"

	"github.com/lux032/032music-server/internal/storage"
)

// artistBiographyCardView is the context for the shared "artist-biography"
// card rendered on both artist detail pages and backstage credit detail pages.
type artistBiographyCardView struct {
	Artist       storage.ArtistDetail
	Title        string
	CSRFToken    string
	ReturnTo     string
	StatusState  string
	StatusLabel  string
	StatusClass  string
	StatusTime   string
	EmptyHint    string
	IsCreditPage bool
}

func artistBiographyCardContext(artist storage.ArtistDetail, title, csrfToken, returnTo string, isCreditPage bool) artistBiographyCardView {
	if strings.TrimSpace(title) == "" {
		title = "歌手简介"
	}
	v := artistBiographyCardView{
		Artist:       artist,
		Title:        title,
		CSRFToken:    csrfToken,
		ReturnTo:     returnTo,
		IsCreditPage: isCreditPage,
	}
	st := artist.BiographySearchStatus
	state := strings.TrimSpace(st.State)
	if artist.Biography != "" {
		state = "found"
	}
	switch state {
	case "found":
		v.StatusState = "found"
		v.StatusLabel = "已有简介"
		v.StatusClass = "success"
		if strings.TrimSpace(st.LastSearchedAt) != "" {
			v.StatusTime = strings.TrimSpace(st.LastSearchedAt)
		} else {
			v.StatusTime = strings.TrimSpace(artist.BiographyFetchedAt)
		}
	case "found_other_language":
		v.StatusState = "found_other_language"
		v.StatusLabel = "已有其他版本"
		v.StatusClass = "neutral"
		v.StatusTime = strings.TrimSpace(st.LastSearchedAt)
		v.EmptyHint = "已获取到其他语言或来源的简介，未匹配当前展示语言策略。可在下方直接切换可用版本，或点击「刷新简介 / AI 联网生成」。"
	case "web_not_found":
		v.StatusState = "web_not_found"
		v.StatusLabel = "已 AI 联网检索 · 未找到"
		v.StatusClass = "warning"
		if strings.TrimSpace(st.WebSearchedAt) != "" {
			v.StatusTime = strings.TrimSpace(st.WebSearchedAt)
		} else {
			v.StatusTime = strings.TrimSpace(st.LastSearchedAt)
		}
		if isCreditPage {
			v.EmptyHint = "此前已执行 AI 联网搜索，未确认到可靠公开资料。可稍后重试「AI 联网生成」，或前往「资料与身份管理」手动编辑简介。"
		} else {
			v.EmptyHint = "此前已执行 AI 联网搜索，未确认到可靠公开资料。可稍后重试「AI 联网生成」，或点击「编辑歌手」手动填写简介。"
		}
	case "structured_not_found":
		v.StatusState = "structured_not_found"
		sourceText := biographyStructuredSourcesLabel(st.StructuredSources)
		v.StatusLabel = "已查" + sourceText + " · 未收录"
		v.StatusClass = "neutral"
		v.StatusTime = strings.TrimSpace(st.LastSearchedAt)
		v.EmptyHint = "已检索" + sourceText + "但未收录可用词条，尚未执行 AI 联网搜索。可点击「AI 联网生成」尝试基于公开资料整理。"
	default:
		v.StatusState = "never"
		v.StatusLabel = "未搜索"
		v.StatusClass = "neutral"
		v.EmptyHint = "尚无简介，尚未执行简介检索。确认 MusicBrainz 身份后可点击「刷新简介」，或直接点击「AI 联网生成」尝试基于公开资料整理。"
	}
	return v
}

func biographyStructuredSourcesLabel(sources []string) string {
	var labels []string
	for _, s := range sources {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "wikipedia":
			labels = append(labels, "百科")
		case "lastfm":
			labels = append(labels, "Last.fm")
		}
	}
	if len(labels) == 0 {
		return "百科"
	}
	return strings.Join(labels, "/")
}
