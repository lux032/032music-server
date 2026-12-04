package enrichment

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
	"github.com/lux032/032music-server/internal/websearch"
)

type fakeBioChat struct {
	fn func(ctx context.Context, req tagging.ChatRequest) (tagging.ChatResult, error)
}

func (f fakeBioChat) Complete(ctx context.Context, req tagging.ChatRequest) (tagging.ChatResult, error) {
	return f.fn(ctx, req)
}

type fakeBioWeb struct {
	results     []websearch.SearchResult
	pages       map[string]string
	lastQueryFn func(string)
}

func (f fakeBioWeb) Search(_ context.Context, query string) ([]websearch.SearchResult, error) {
	if f.lastQueryFn != nil {
		f.lastQueryFn(query)
	}
	return f.results, nil
}

func (f fakeBioWeb) Fetch(_ context.Context, pageURL string) (string, error) {
	return f.pages[pageURL], nil
}

func TestBiographyInfoScoreAndSkipDecision(t *testing.T) {
	zhStub := biographyCandidate{
		Source:   "wikipedia",
		Language: "zh",
		Text:     "米津玄师是一位日本歌手。",
	}
	zhStub.Score = biographyInfoScore(zhStub.Source, zhStub.Text)

	jaFull := biographyCandidate{
		Source:   "wikipedia",
		Language: "ja",
		Text:     strings.Repeat("米津玄師は日本のシンガーソングライター、音楽プロデューサー、イラストレーターである。", 6),
	}
	jaFull.Score = biographyInfoScore(jaFull.Source, jaFull.Text)

	if shouldSkipAITranslation(zhStub, jaFull) {
		t.Fatalf("expected short zh stub (score %.1f) not to skip translation of rich ja bio (score %.1f)", zhStub.Score, jaFull.Score)
	}

	zhComplete := biographyCandidate{
		Source:   "wikipedia",
		Language: "zh",
		Text:     strings.Repeat("米津玄师是日本创作歌手、音乐制作人及插画家，早期以ハチ名义在网络发表作品。", 6),
	}
	zhComplete.Score = biographyInfoScore(zhComplete.Source, zhComplete.Text)
	if !shouldSkipAITranslation(zhComplete, jaFull) {
		t.Fatalf("expected complete zh bio (score %.1f) to skip translation against ja bio (score %.1f)", zhComplete.Score, jaFull.Score)
	}

	zhSimplifiedWithJapanese := biographyCandidate{
		Source:   "wikipedia",
		Language: "zh",
		Text:     strings.Repeat("米津玄师（日语：米津 玄師），日本创作歌手、音乐制作人及插画家，代表作《紅蓮華》《蒼藍》。", 6),
	}
	zhSimplifiedWithJapanese.Score = biographyInfoScore(zhSimplifiedWithJapanese.Source, zhSimplifiedWithJapanese.Text)
	if !shouldSkipAITranslationForTarget(zhSimplifiedWithJapanese, jaFull, "zh-Hans") {
		t.Fatalf("expected simplified zh bio with parenthetical Japanese/work titles to skip AI translation")
	}

	zhTraditional := biographyCandidate{
		Source:   "wikipedia",
		Language: "zh",
		Text:     "美波，日本女性創作歌手，以演唱2019年春季動畫《家有女友》片頭曲《聲嘶力竭》正式主流出道，並以此曲知名於動畫圈。出道前以TwitCasting為主要活動平台，出道後仍有數次在TwitCasting上直播自彈自唱，惟次數已不如以往。其作品《聲嘶力竭》目前在YouTube平台上點閱次數已突破2億次，多數作品在YouTube平台上點閱次數亦達到三千萬次以上。",
	}
	zhTraditional.Score = biographyInfoScore(zhTraditional.Source, zhTraditional.Text)
	if shouldSkipAITranslationForTarget(zhTraditional, zhTraditional, "zh-Hans") {
		t.Fatalf("expected traditional zh bio to NOT skip AI translation for zh-Hans")
	}
	if shouldSkipAITranslationForTarget(zhTraditional, jaFull, "zh-Hans") {
		t.Fatalf("expected traditional zh bio to NOT skip AI translation against ja bio for zh-Hans")
	}
}

func TestBiographyCandidateLanguages(t *testing.T) {
	sitelinks := map[string]string{
		"ja": "米津玄師",
		"en": "Kenshi Yonezu",
		"zh": "米津玄師",
		"fr": "Kenshi Yonezu",
		"de": "Kenshi Yonezu",
	}
	got := biographyCandidateLanguages(sitelinks, "JP", "zh", []string{"zh", "ja", "en"})
	want := []string{"zh", "ja", "en"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("index %d: got %q, want %q", i, got[i], want[i])
		}
	}
}

func TestCleanBiographyForScoringStripsLastFMBanner(t *testing.T) {
	raw := `Aimer is a Japanese pop singer. <a href="https://www.last.fm/music/Aimer">Read more on Last.fm</a>.`
	got := cleanBiographyForScoring("lastfm", raw)
	if strings.Contains(got, "Read more on Last.fm") {
		t.Fatalf("expected Last.fm boilerplate stripped, got %q", got)
	}
}

func TestParseJSONObjectStripsThinkBlock(t *testing.T) {
	raw := "<think>internal reasoning</think>\n```json\n{\"biography\":\"测试简介\"}\n```"
	var out struct {
		Biography string `json:"biography"`
	}
	if err := parseJSONObject(raw, &out); err != nil {
		t.Fatalf("parseJSONObject failed: %v", err)
	}
	if out.Biography != "测试简介" {
		t.Fatalf("got %q, want 测试简介", out.Biography)
	}
}

func TestContainsWebMetaPhrase(t *testing.T) {
	if !containsWebMetaPhrase("根据搜索结果，该歌手是一位日本作曲家。") {
		t.Fatalf("expected Chinese meta phrase to be rejected")
	}
	if containsWebMetaPhrase("该歌手出生于日本东京，主要活跃于独立摇滚领域。") {
		t.Fatalf("unexpected rejection of clean encyclopedic biography")
	}
}

func TestBiographyBackfillRetranslateUsesCachedSources(t *testing.T) {
	ctx := context.Background()
	bt := newBioTransport()
	manager, artist := bioBackfillManager(t, bt, "Bio Artist")
	confirmBioIdentity(t, manager.store, artist, "mbid-bio-1")
	configureBiographyAI(t, manager, true)
	enableBackfillSource(t, manager.store, "lastfm", true)
	const original = "A cached Japanese artist biography."
	if err := manager.store.UpsertArtistBiography(ctx, artist, storage.ArtistBiography{Source: "wikipedia", Language: "ja", Biography: original}); err != nil {
		t.Fatal(err)
	}
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return fakeBioChat{fn: func(_ context.Context, req tagging.ChatRequest) (tagging.ChatResult, error) {
			if !strings.Contains(req.User, original) {
				return tagging.ChatResult{}, fmt.Errorf("translation input missing cached text: %s", req.User)
			}
			return tagging.ChatResult{Content: `{"biography":"这是一位日本歌手。"}`}, nil
		}}, nil
	})
	runID, err := manager.StartArtistBiographyBackfillWithMode(ctx, "retranslate")
	if err != nil {
		t.Fatal(err)
	}
	finished := waitBioBackfillRun(t, manager.store, runID)
	manager.Wait()
	if finished.Filled != 1 || bt.mbReqs.Load()+bt.wikidataReqs.Load()+bt.wikiReqs.Load()+bt.lastfmReqs.Load() != 0 {
		t.Fatalf("expected one translation with no source requests, run=%+v", finished)
	}
	detail, err := manager.store.ArtistDetail(ctx, artist)
	if err != nil || detail.BiographySource != "ai_translated" || detail.BiographyOriginLanguage != "ja" || detail.BiographyLanguage != "zh-Hans" {
		t.Fatalf("biography source=%q language=%q origin language=%q err=%v", detail.BiographySource, detail.BiographyLanguage, detail.BiographyOriginLanguage, err)
	}
}

func TestManualWebBiographyWithBatchDisabled(t *testing.T) {
	const pageURL = "https://example.com/bio-artist"
	for _, sameArtist := range []bool{false, true} {
		t.Run(fmt.Sprintf("sameArtist=%t", sameArtist), func(t *testing.T) {
			ctx := context.Background()
			bt := newBioTransport()
			bt.mbBody = `{"id":"mbid-bio-1","name":"Bio Artist"}`
			manager, artist := bioBackfillManager(t, bt, "Bio Artist")
			confirmBioIdentity(t, manager.store, artist, "mbid-bio-1")
			configureBiographyAI(t, manager, false)
			manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
				return fakeBioWeb{results: []websearch.SearchResult{{URL: pageURL, Content: strings.Repeat("Bio Artist recorded music in Japan. ", 4)}}}, nil
			})
			manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
				return fakeBioChat{fn: func(_ context.Context, _ tagging.ChatRequest) (tagging.ChatResult, error) {
					return tagging.ChatResult{Content: fmt.Sprintf(`{"sameArtist":%t,"confidence":"high","evidencePages":[0],"biography":"这是一位活跃于日本独立音乐界的歌手，创作并录制了多首歌曲，其作品涵盖流行和摇滚风格。"}`, sameArtist)}, nil
				}}, nil
			})
			if err := manager.RefreshArtistBiographiesWithOptions(ctx, artist, true, BiographyRefreshOptions{AllowWebFallback: true}); err != nil {
				t.Fatal(err)
			}
			detail, err := manager.store.ArtistDetail(ctx, artist)
			if err != nil {
				t.Fatal(err)
			}
			if sameArtist && (detail.BiographySource != "ai_web" || detail.BiographyURL != pageURL) {
				t.Fatalf("expected visible generated biography, source=%q url=%q", detail.BiographySource, detail.BiographyURL)
			}
			if !sameArtist && detail.Biography != "" {
				t.Fatalf("unexpected biography for mismatched artist: %q", detail.Biography)
			}
		})
	}
}

func configureBiographyAI(t *testing.T, manager *Manager, translate bool) {
	t.Helper()
	ctx := context.Background()
	if err := manager.store.SaveBiographySettings(ctx, storage.BiographySettings{WikipediaEnabled: true, TargetLanguage: "zh-Hans", AITranslateEnabled: translate}); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.SaveAISettings(ctx, storage.AISettings{BaseURL: "https://example.com", APIKey: "test", Model: "test-model", RequestsPerMinute: 60, Concurrency: 1}); err != nil {
		t.Fatal(err)
	}
}

func TestManualWebBiographyWorksForUnmatchedArtist(t *testing.T) {
	ctx := context.Background()
	bt := newBioTransport()
	manager, artist := bioBackfillManager(t, bt, "Unmatched Indie Singer")
	configureBiographyAI(t, manager, false)
	const pageURL = "https://example.com/unmatched-singer"
	manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
		return fakeBioWeb{results: []websearch.SearchResult{{URL: pageURL, Content: strings.Repeat("Unmatched Indie Singer released Album-Unmatched Indie Singer in 2024. ", 4)}}}, nil
	})
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return fakeBioChat{fn: func(_ context.Context, _ tagging.ChatRequest) (tagging.ChatResult, error) {
			return tagging.ChatResult{Content: `{"sameArtist":true,"confidence":"high","evidencePages":[0],"reason":"matched album","biography":"这是一位独立创作歌手，于 2024 年发行了代表作品，活跃于独立流行与电子音乐领域。"}`}, nil
		}}, nil
	})
	if err := manager.RefreshArtistBiographiesWithOptions(ctx, artist, true, BiographyRefreshOptions{AllowWebFallback: true}); err != nil {
		t.Fatalf("unmatched web biography failed: %v", err)
	}
	detail, err := manager.store.ArtistDetail(ctx, artist)
	if err != nil || detail.BiographySource != "ai_web" || detail.Biography == "" {
		t.Fatalf("expected unmatched ai_web biography, got source=%q bio=%q err=%v", detail.BiographySource, detail.Biography, err)
	}
}

func TestBiographyRetranslateModeReplacesExistingTranslationAndForeignMissStaysMissing(t *testing.T) {
	ctx := context.Background()
	bt := newBioTransport()
	manager, artist := bioBackfillManager(t, bt, "Retranslate Artist")
	confirmBioIdentity(t, manager.store, artist, "mbid-retrans-1")
	configureBiographyAI(t, manager, true)

	// Foreign sitelink row alone is not displayable and must not mark artist as having a displayable bio.
	if err := manager.store.UpsertArtistBiography(ctx, artist, storage.ArtistBiography{
		Source: "wikipedia", Language: "ko", Biography: strings.Repeat("한국의 가수이며 다양한 앨범을 발표했다. ", 20), PageURL: "https://ko.wikipedia.org/wiki/A",
	}); err != nil {
		t.Fatal(err)
	}
	found, err := manager.store.ArtistBiographyFoundExists(ctx, artist)
	if err != nil || found {
		t.Fatalf("untranslated foreign row must not count as displayable found: found=%v err=%v", found, err)
	}

	// Seed an older AI translation and verify retranslate mode still selects and updates it.
	if err := manager.store.UpsertArtistBiography(ctx, artist, storage.ArtistBiography{
		Source: "ai_translated", Language: "zh-Hans", Biography: "旧模型翻译文本", OriginSource: "wikipedia", OriginLanguage: "ko", Model: "old-model",
	}); err != nil {
		t.Fatal(err)
	}
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return fakeBioChat{fn: func(_ context.Context, _ tagging.ChatRequest) (tagging.ChatResult, error) {
			return tagging.ChatResult{Content: `{"biography":"新模型重新翻译的完整歌手简介。"}`}, nil
		}}, nil
	})
	runID, err := manager.StartArtistBiographyBackfillWithMode(ctx, "retranslate")
	if err != nil {
		t.Fatalf("StartArtistBiographyBackfillWithMode(retranslate): %v", err)
	}
	finished := waitBioBackfillRun(t, manager.store, runID)
	manager.Wait()
	if finished.Filled != 1 {
		t.Fatalf("expected retranslate to fill 1 artist, got %+v", finished)
	}
	detail, err := manager.store.ArtistDetail(ctx, artist)
	if err != nil || detail.Biography != "新模型重新翻译的完整歌手简介。" {
		t.Fatalf("expected updated translation, got %q err=%v", detail.Biography, err)
	}
}

func TestSynthesizeArtistBiographyFromWebCreditAndPerformerQueries(t *testing.T) {
	ctx := context.Background()
	bt := newBioTransport()
	manager, singerID := bioBackfillManager(t, bt, "Main Singer")
	configureBiographyAI(t, manager, false)

	// Import a track with a pure behind-the-scenes composer/arranger.
	library, err := manager.store.LibraryByRoot(ctx, "/music")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.store.ImportTrack(ctx, storage.ImportInput{
		LibraryID:    library.ID,
		RelativePath: "credit/theme.flac",
		FileSize:     128,
		ModifiedAtNS: 1,
		Metadata: metadata.AudioMetadata{
			Title:        "Celestial Aria",
			Album:        "Fantasy OST",
			Artists:      []string{"Main Singer"},
			AlbumArtists: []string{"Main Singer"},
			Composer:     "Kajiura Credit",
			Arranger:     "Kajiura Credit",
			DiscNumber:   1,
			TrackNumber:  1,
		},
	}); err != nil {
		t.Fatal(err)
	}
	artists, err := manager.store.ArtistsForMatching(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var creditID int64
	for _, a := range artists {
		if a.Name == "Kajiura Credit" {
			creditID = a.ID
			break
		}
	}
	if creditID == 0 {
		t.Fatal("credit artist not found after import")
	}

	const pageURL = "https://example.com/kajiura-credit"
	var creditQuery string
	var creditPayload map[string]any
	manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
		return fakeBioWeb{
			results:     []websearch.SearchResult{{URL: pageURL, Content: strings.Repeat("Kajiura Credit composed Celestial Aria for Fantasy OST. ", 4)}},
			lastQueryFn: func(q string) { creditQuery = q },
		}, nil
	})
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return fakeBioChat{fn: func(_ context.Context, req tagging.ChatRequest) (tagging.ChatResult, error) {
			if err := json.Unmarshal([]byte(req.User), &creditPayload); err != nil {
				return tagging.ChatResult{}, err
			}
			return tagging.ChatResult{Content: `{"sameArtist":true,"confidence":"high","evidencePages":[0],"reason":"credit match","biography":"Kajiura Credit 是一位活跃于动画与原声带领域的作曲家与编曲家，代表作包括《Celestial Aria》。"}`}, nil
		}}, nil
	})

	if err := manager.RefreshArtistBiographiesWithOptions(ctx, creditID, true, BiographyRefreshOptions{AllowWebFallback: true}); err != nil {
		t.Fatalf("credit web bio failed: %v", err)
	}
	if !strings.Contains(creditQuery, `"Kajiura Credit"`) || !strings.Contains(creditQuery, `"Celestial Aria"`) || !strings.Contains(creditQuery, "music composer bio") {
		t.Fatalf("unexpected credit search query: %q", creditQuery)
	}
	if len([]rune(creditQuery)) > 128 {
		t.Fatalf("credit query exceeded 128 runes: %d (%q)", len([]rune(creditQuery)), creditQuery)
	}
	artistMap, _ := creditPayload["artist"].(map[string]any)
	roles, _ := artistMap["creditRoles"].([]any)
	tracks, _ := artistMap["knownTracks"].([]any)
	albums, _ := artistMap["knownAlbums"].([]any)
	if len(roles) != 2 || roles[0] != "composer" || len(tracks) == 0 || tracks[0] != "Celestial Aria" || len(albums) == 0 || albums[0] != "Fantasy OST" {
		t.Fatalf("unexpected credit LLM anchor payload: %#v", artistMap)
	}

	// Performer should keep album-first + "music artist bio" search query.
	var singerQuery string
	manager.SetBiographyWebFactory(func(storage.ArtistAliasSettings, storage.AISettings) (websearch.Client, error) {
		return fakeBioWeb{
			results:     []websearch.SearchResult{{URL: "https://example.com/main-singer", Content: strings.Repeat("Main Singer is a Japanese vocalist who sang Fantasy OST. ", 4)}},
			lastQueryFn: func(q string) { singerQuery = q },
		}, nil
	})
	if err := manager.RefreshArtistBiographiesWithOptions(ctx, singerID, true, BiographyRefreshOptions{AllowWebFallback: true}); err != nil {
		t.Fatalf("performer web bio failed: %v", err)
	}
	if !strings.Contains(singerQuery, `"Main Singer"`) || !strings.Contains(singerQuery, "music artist bio") {
		t.Fatalf("unexpected performer search query: %q", singerQuery)
	}
}

func TestArtistBiographyAITranslateCachedForeignBioStillRuns(t *testing.T) {
	bt := newBioTransport()
	bt.mbBody = bioMBBody
	bt.wikidataBody = bioWikidataBody
	manager, artistID := bioBackfillManager(t, bt, "CachedForeignArtist")
	ctx := context.Background()

	if err := manager.store.UpsertExternalArtistProfile(ctx, artistID, storage.ExternalArtistProfile{
		Source: "musicbrainz", ExternalID: "mbid-cached-ja",
	}); err != nil {
		t.Fatal(err)
	}
	configureBiographyAI(t, manager, true)
	if err := manager.store.SaveBiographySettings(ctx, storage.BiographySettings{
		PreferredLanguages:   "zh,ja,en",
		SourcePriority:       "wikipedia,lastfm",
		WikipediaEnabled:     true,
		EnglishFallback:      true,
		CacheDays:            30,
		TargetLanguage:       "zh-Hans",
		AITranslateEnabled:   true,
		AIWebFallbackEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// All wikipedia preferred languages and ai_web are fresh; ja has a found bio while ai_translated is absent.
	if err := manager.store.UpsertArtistBiography(ctx, artistID, storage.ArtistBiography{Source: "wikipedia", Language: "zh", Status: "missing"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.UpsertArtistBiography(ctx, artistID, storage.ArtistBiography{Source: "wikipedia", Language: "en", Status: "missing"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.UpsertArtistBiography(ctx, artistID, storage.ArtistBiography{
		Source: "wikipedia", Language: "ja",
		Biography: "日本の作曲家・編曲家。数多くのアニメ・ゲーム音楽を手掛け、高い評価を得ている。",
		PageURL:   "https://ja.wikipedia.org/wiki/CachedForeignArtist",
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.UpsertArtistBiography(ctx, artistID, storage.ArtistBiography{Source: "ai_web", Language: "zh-Hans", Status: "missing"}); err != nil {
		t.Fatal(err)
	}

	translatedCalls := 0
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return fakeBioChat{fn: func(_ context.Context, _ tagging.ChatRequest) (tagging.ChatResult, error) {
			translatedCalls++
			return tagging.ChatResult{Content: `{"biography":"日本作曲家、编曲家，创作过多部动漫与游戏音乐作品。"}`}, nil
		}}, nil
	})

	if err := manager.RefreshArtistBiographies(ctx, artistID, false); err != nil {
		t.Fatalf("RefreshArtistBiographies(false) = %v, want nil", err)
	}
	if translatedCalls != 1 {
		t.Fatalf("expected 1 AI translation call for cached ja bio, got %d", translatedCalls)
	}
	if bt.mbReqs.Load()+bt.wikidataReqs.Load()+bt.wikiReqs.Load() != 0 {
		t.Fatalf("expected zero Wikipedia/MB requests when wikipedia cache is fresh")
	}
	detail, err := manager.store.ArtistDetail(ctx, artistID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.BiographySource != "ai_translated" || !strings.Contains(detail.Biography, "日本作曲家") {
		t.Fatalf("expected ai_translated bio stored, got source=%q bio=%q", detail.BiographySource, detail.Biography)
	}
}

func TestBiographyRetranslatePolishesCachedTraditionalChinese(t *testing.T) {
	ctx := context.Background()
	bt := newBioTransport()
	manager, artist := bioBackfillManager(t, bt, "美波")
	confirmBioIdentity(t, manager.store, artist, "mbid-minami-1")
	configureBiographyAI(t, manager, true)

	const tradWiki = "美波，日本女性創作歌手，以演唱2019年春季動畫《家有女友》片頭曲《聲嘶力竭》正式主流出道，並以此曲知名於動畫圈。出道前以TwitCasting為主要活動平台，出道後仍有數次在TwitCasting上直播自彈自唱，惟次數已不如以往。其作品《聲嘶力竭》目前在YouTube平台上點閱次數已突破2億次，多數作品在YouTube平台上點閱次數亦達到三千萬次以上。"
	if err := manager.store.UpsertArtistBiography(ctx, artist, storage.ArtistBiography{
		Source: "wikipedia", Language: "zh", Biography: tradWiki, PageURL: "https://zh.wikipedia.org/wiki/美波",
	}); err != nil {
		t.Fatal(err)
	}

	var gotReq tagging.ChatRequest
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return fakeBioChat{fn: func(_ context.Context, req tagging.ChatRequest) (tagging.ChatResult, error) {
			gotReq = req
			return tagging.ChatResult{Content: `{"biography":"美波是日本女性创作歌手，2019年凭借春季动画《家有女友》片头曲《声嘶力竭》正式主流出道，并以此在动画圈走红。其代表作在YouTube上的播放量已突破2亿次。"}`}, nil
		}}, nil
	})

	runID, err := manager.StartArtistBiographyBackfillWithMode(ctx, "retranslate")
	if err != nil {
		t.Fatalf("StartArtistBiographyBackfillWithMode(retranslate): %v", err)
	}
	finished := waitBioBackfillRun(t, manager.store, runID)
	manager.Wait()
	if finished.Filled != 1 || bt.mbReqs.Load()+bt.wikidataReqs.Load()+bt.wikiReqs.Load()+bt.lastfmReqs.Load() != 0 {
		t.Fatalf("expected 1 AI polish with zero external source requests, run=%+v", finished)
	}
	if !strings.Contains(gotReq.System, "regional phrasing") || !strings.Contains(gotReq.User, "點閱次數") {
		t.Fatalf("expected localized variant prompt and traditional source text, got system=%q user=%q", gotReq.System, gotReq.User)
	}
	detail, err := manager.store.ArtistDetail(ctx, artist)
	if err != nil {
		t.Fatal(err)
	}
	if detail.BiographySource != "ai_translated" || detail.BiographyLanguage != "zh-Hans" || !strings.Contains(detail.Biography, "播放量已突破2亿次") {
		t.Fatalf("expected ai_translated zh-Hans biography, got source=%q lang=%q bio=%q", detail.BiographySource, detail.BiographyLanguage, detail.Biography)
	}
}

func TestBiographyRetranslateTraditionalWikiNotMaskedByLongerSimplifiedLastFM(t *testing.T) {
	ctx := context.Background()
	bt := newBioTransport()
	manager, artist := bioBackfillManager(t, bt, "双源美波")
	confirmBioIdentity(t, manager.store, artist, "mbid-dual-1")
	configureBiographyAI(t, manager, true)

	const tradWiki = "美波，日本女性創作歌手，以演唱2019年春季動畫《家有女友》片頭曲《聲嘶力竭》正式主流出道，並以此曲知名於動畫圈。"
	const longerSimpLastFM = "双源美波是一位活跃于日本乐坛的女性创作歌手，早期在网络直播平台弹唱原创曲目并积累大量关注，随后凭借热门动画主题曲正式主流出道，发行了多张单曲与个人迷你专辑，作品在流媒体与视频网站均获得极高播放量与良好口碑，演出足迹遍及海内外多个城市。"
	if err := manager.store.UpsertArtistBiography(ctx, artist, storage.ArtistBiography{
		Source: "wikipedia", Language: "zh", Biography: tradWiki, PageURL: "https://zh.wikipedia.org/wiki/美波",
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.UpsertArtistBiography(ctx, artist, storage.ArtistBiography{
		Source: "lastfm", Language: "zh", Biography: longerSimpLastFM, PageURL: "https://www.last.fm/music/Minami",
	}); err != nil {
		t.Fatal(err)
	}

	called := 0
	manager.SetAIChatFactory(func(storage.AISettings) (tagging.Chat, error) {
		return fakeBioChat{fn: func(_ context.Context, req tagging.ChatRequest) (tagging.ChatResult, error) {
			called++
			if !strings.Contains(req.User, "双源美波是一位活跃于日本乐坛") {
				return tagging.ChatResult{}, fmt.Errorf("expected highest-scoring source sent to AI, got %s", req.User)
			}
			return tagging.ChatResult{Content: `{"biography":"双源美波是日本女性创作歌手，以动画主题曲正式主流出道，多部代表作在流媒体平台获得高播放量。"}`}, nil
		}}, nil
	})

	runID, err := manager.StartArtistBiographyBackfillWithMode(ctx, "retranslate")
	if err != nil {
		t.Fatalf("StartArtistBiographyBackfillWithMode(retranslate): %v", err)
	}
	finished := waitBioBackfillRun(t, manager.store, runID)
	manager.Wait()
	if finished.Filled != 1 || called != 1 {
		t.Fatalf("expected 1 AI translation call and filled=1, run=%+v called=%d", finished, called)
	}
	detail, err := manager.store.ArtistDetail(ctx, artist)
	if err != nil {
		t.Fatal(err)
	}
	if detail.BiographySource != "ai_translated" || detail.BiographyLanguage != "zh-Hans" {
		t.Fatalf("expected ai_translated zh-Hans displayed over traditional wikipedia/zh, got source=%q lang=%q", detail.BiographySource, detail.BiographyLanguage)
	}
}
