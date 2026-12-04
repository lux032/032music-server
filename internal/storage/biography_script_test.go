package storage

import (
	"strings"
	"testing"
)

func TestTraditionalChineseDetectionAndConversion(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{
			name: "traditional zh wiki biography (Minami)",
			text: "美波，日本女性創作歌手，以演唱2019年春季動畫《家有女友》片頭曲《聲嘶力竭》正式主流出道，並以此曲知名於動畫圈。出道前以TwitCasting為主要活動平台，出道後仍有數次在TwitCasting上直播自彈自唱，惟次數已不如以往。其作品《聲嘶力竭》目前在YouTube平台上點閱次數已突破2億次，多數作品在YouTube平台上點閱次數亦達到三千萬次以上。",
			want: true,
		},
		{
			name: "mixed simplified and traditional prose",
			text: "某位日本创作歌手长期活跃于独立摇滚与动画音乐领域，早年在网络平台发布多首原创作品并受到年轻听众喜爱，代表作包括多部热播动画的主题曲与插曲。其後於2021年正式發行首張個人專輯，並展開全國巡迴演出。",
			want: true,
		},
		{
			name: "simplified prose with parenthetical japanese name and traditional work titles",
			text: "米津玄师（日语：米津 玄師／よねづ けんし，1991年3月10日—，别名ハチ（Hachi）），日本创作歌手、音乐制作人及插画家。早年在网络发表多首作品，代表作包括《紅蓮華》《蒼藍》以及「幽靈東京」「感電」等热门歌曲，在亚洲拥有广泛影响力。",
			want: false,
		},
		{
			name: "simplified prose with occasional proper noun traditional char",
			text: "泽野弘之是日本知名作曲家与编曲家，长期为动画与电视剧创作配乐，其作品以宏大的管弦乐与电子摇滚融合风格著称，并曾与澤野工作室团队合作推出多张精选专辑。",
			want: false,
		},
		{
			name: "unmatched opening parenthesis does not swallow traditional prose",
			text: "美波（日本女性創作歌手，以演唱2019年春季動畫片頭曲正式主流出道，並以此曲知名於動畫圈。",
			want: true,
		},
		{
			name: "pure english text",
			text: "Minami is a Japanese singer-songwriter who debuted with Crying for Rain.",
			want: false,
		},
		{
			name: "pure kana text",
			text: "みなみは日本のシンガーソングライター。",
			want: false,
		},
		{
			name: "empty text",
			text: "   ",
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasTraditionalChineseBody(tc.text); got != tc.want {
				t.Fatalf("HasTraditionalChineseBody(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}

	converted := ToSimplifiedChinese("日本女性創作歌手，演唱動畫片頭曲《聲嘶力竭》，點閱次數突破2億次。")
	for _, wantSub := range []string{"创作歌手", "动画片头曲", "声嘶力竭", "点阅次数", "2亿次"} {
		if !strings.Contains(converted, wantSub) {
			t.Fatalf("ToSimplifiedChinese() = %q, missing %q", converted, wantSub)
		}
	}
	if ToSimplifiedChinese("") != "" {
		t.Fatalf("expected empty input unchanged")
	}

	chineseCases := []struct {
		name string
		text string
		want bool
	}{
		{"chinese prose with parenthetical kana", "美波（みなみ）是日本創作歌手。", true},
		{"english prose with han artist name", "張學友 (Jacky Cheung) is a Hong Kong singer.", false},
		{"japanese prose", "米津玄師は日本のシンガーソングライターである。", false},
		{"chinese prose with incidental katakana alias", "早期以ハチ名义在网络发表多首原创音乐作品。", true},
		{"short traditional chinese bio", "台灣獨立樂團", true},
		{"katakana heavy japanese title", "シンガーソングライター美波", false},
	}
	for _, tc := range chineseCases {
		t.Run("isLikelyChineseText/"+tc.name, func(t *testing.T) {
			if got := isLikelyChineseText(tc.text); got != tc.want {
				t.Fatalf("isLikelyChineseText(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}

	// Ensure linear-time delimiter stripping handles nested spans and many unmatched openers cleanly.
	manyUnmatched := strings.Repeat("（", 2000) + "美波，日本女性創作歌手，活躍於動畫圈。"
	if !HasTraditionalChineseBody(manyUnmatched) {
		t.Fatalf("expected unmatched openers followed by traditional prose to detect traditional Chinese")
	}
	nested := "简体正文" + strings.Repeat("（外层", 100) + "創作動畫" + strings.Repeat("）", 100) + "依然简体。"
	if HasTraditionalChineseBody(nested) {
		t.Fatalf("expected deeply nested parenthetical traditional text to be stripped cleanly")
	}
}
