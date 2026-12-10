package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lux032/032music-server/internal/acquisition"
	"github.com/lux032/032music-server/internal/aiclient"
	"github.com/lux032/032music-server/internal/aireview"
	"github.com/lux032/032music-server/internal/analysis"
	"github.com/lux032/032music-server/internal/artistaliases"
	"github.com/lux032/032music-server/internal/config"
	"github.com/lux032/032music-server/internal/dailydiscovery"
	"github.com/lux032/032music-server/internal/dailymix"
	"github.com/lux032/032music-server/internal/discovery"
	"github.com/lux032/032music-server/internal/enrichment"
	"github.com/lux032/032music-server/internal/lastfm"
	"github.com/lux032/032music-server/internal/listenbrainz"
	"github.com/lux032/032music-server/internal/loudness"
	"github.com/lux032/032music-server/internal/lyricsonline"
	"github.com/lux032/032music-server/internal/scanner"
	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
	"github.com/lux032/032music-server/internal/telegram"
	"github.com/lux032/032music-server/internal/websearch"
)

type App struct {
	discovery       *discovery.Service
	dailyDiscovery  *dailydiscovery.Service
	dailyAllowLocal bool
	acquisition     *acquisition.Service
	backups        *storage.Backups
	RequestRestart func()
	// config keeps the raw environment values; effective (possibly
	// admin-overridden) credentials are read from credentials.
	config      config.Config
	credentials *credentialStore
	// afterLoginCredentialsRead is a test hook run by handleLogin right
	// after it read the credentials snapshot; nil in production.
	afterLoginCredentialsRead func()
	store                     *storage.Store
	logger                    *slog.Logger
	version                   string
	startedAt                 time.Time
	templates                 *template.Template
	sessions                  *sessionManager
	loginLimiter              *loginLimiter
	// loginChallenges are password-verified logins waiting for their
	// two-factor code; totpReplay stops a code from being used twice.
	loginChallenges loginChallengeStore
	totpReplay      totpReplayGuard
	// totpNow is an optional test clock for TOTP verification; nil uses time.Now.
	totpNow         func() time.Time
	scanner         *scanner.Manager
	enrichment      *enrichment.Manager
	startEnrichment func(context.Context, enrichmentRunRequest) (storage.EnrichmentRun, error)
	assets          *assetRegistry
	transcoder      *transcodeManager
	thumbnails      *thumbnailManager
	// customImageMu serializes custom-image store file -> DB commit ->
	// cleanup sequences (M4) so GC never races an in-flight upload.
	customImageMu   sync.Mutex
	similaritySlots chan struct{}
	// lastfm is the optional Last.fm scrobbler; nil disables submission
	// (plays are still counted locally).
	lastfm *lastfm.Service
	// listenbrainz is the optional ListenBrainz scrobbler & love sync service.
	listenbrainz *listenbrainz.Service
	// telegram is the optional Telegram Bot ingest notification service.
	telegram *telegram.Service
	// watcher is the optional library watcher (automatic incremental scans);
	// nil hides its controls on the dashboard.
	watcher             *scanner.Watcher
	releaseFirstRunScan func(startScan, autoEnrich bool)
	// cast drives UPnP/Sonos renderers (nil disables /api/v1/cast).
	cast      castRenderers
	castState castState
	// homeRotation freezes the home page's daily works/songs rotation.
	homeRotation *homeRotation
	// audioAnalysis is the optional acoustic analysis worker (nil hides it).
	audioAnalysis *analysis.Service
	// loudness measures per-track EBU R128 loudness and album aggregates in the background.
	loudness *loudness.Service
	// aiTagging is the AI (OpenAI-compatible) mood/style tagging worker.
	aiTagging       *tagging.Service
	aiReview        *aireview.Service
	sharedAILimiter *aiclient.Limiter
	webSearch       *websearch.Registry
	artistAliases   *artistaliases.Service
	// dailyMixes generates the daily recommendation mixes (nil hides them).
	dailyMixes *dailymix.Service
	// newTranslationChat creates the lyrics translation model client (nil: OpenAI-compatible HTTP client).
	newTranslationChat translationChatFactory
	// translationFlights dedupes concurrent translations of the same lyrics.
	translationFlights flightGroup[storage.LyricsTranslation]
	// onlineLyrics fetches lyrics from NetEase / LRCLIB (nil: local lyrics only).
	onlineLyrics *lyricsonline.Client
	// lyricsFlights dedupes concurrent online lookups of the same track.
	lyricsFlights flightGroup[resolvedLyrics]
	// lyricsBackground tracks online lookups started for tracks that already
	// returned unsynced local lyrics (waited for on shutdown).
	lyricsBackground sync.WaitGroup
	// statsCache caches Store.Statistics() across dashboard and status polls.
	statsCache statsCacheState
}

// SetLastFM attaches the Last.fm scrobbling service.
func (a *App) SetLastFM(service *lastfm.Service) { a.lastfm = service }

// SetListenBrainz attaches the ListenBrainz scrobbling service.
func (a *App) SetListenBrainz(service *listenbrainz.Service) { a.listenbrainz = service }

// SetTelegramNotifier attaches the Telegram Bot ingest notification service.
func (a *App) SetTelegramNotifier(service *telegram.Service) { a.telegram = service }

type healthResponse struct {
	Status        string `json:"status"`
	Version       string `json:"version"`
	Time          string `json:"time"`
	UptimeSeconds int64  `json:"uptimeSeconds"`
	Database      string `json:"database"`
}

type statusResponse struct {
	healthResponse
	Statistics storage.Statistics `json:"statistics"`
}

type loginPageData struct {
	Error string
	// TOTP renders the two-factor code step instead of the password form.
	TOTP bool
	// Next is the validated admin page to return to after logging in.
	Next string
}

// loginNext validates the page a login should return to: a same-origin
// admin path (safeAdminReturnTo), never the login/logout endpoints and
// never the dashboard itself, which is the default anyway.
func loginNext(raw string) string {
	next := safeAdminReturnTo(raw, "")
	path := next
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	if path == "" || path == "/admin" || path == "/admin/" || strings.HasPrefix(path, "/admin/login") || strings.HasPrefix(path, "/admin/logout") {
		return ""
	}
	return next
}

// loginPath is the login page URL carrying an optional return target.
func loginPath(next, notice string) string {
	values := url.Values{}
	if notice != "" {
		values.Set("notice", notice)
	}
	if next = loginNext(next); next != "" {
		values.Set("next", next)
	}
	if len(values) == 0 {
		return "/admin/login"
	}
	return "/admin/login?" + values.Encode()
}

// afterLoginPath is where a successful login (or an already logged-in
// visit to the login page) lands.
func afterLoginPath(next string) string {
	if next = loginNext(next); next != "" {
		return next
	}
	return "/admin"
}

// Chrome carries the shared page-frame fields into every admin template:
// the logged-in user, the session CSRF token and the active navigation key.
// Page data structs embed it so templates keep using .Username/.CSRFToken
// while the shared layout partial can highlight navigation via .Nav.
type Chrome struct {
	Username  string
	CSRFToken string
	Nav       string
	// PendingReviewCount 是全站核心内容审核总角标（作品关联 + 艺术家身份/署名/头像 + 中文别名），
	// 每个请求在 chromeFor 里用请求 context 查询一次。
	PendingReviewCount int
	ReviewCounts       storage.CoreReviewCounts
	ReviewCountsLoaded bool
}

// NextReviewQueue describes the next non-empty core review queue used to guide
// continuous zero-state triage across review workbenches.
type NextReviewQueue struct {
	Key   string
	Label string
	Count int
	URL   string
}

// ReviewRelayView carries the zero-state relay context for a review workbench.
// AllClear is only true when counts loaded successfully and no core queue has
// remaining items, preventing transient DB errors or active filters from falsely
// claiming all queues are cleared.
type ReviewRelayView struct {
	Next           *NextReviewQueue
	OtherRemaining int
	CountsLoaded   bool
	AllClear       bool
}

// NextReviewQueueFor returns the highest-priority non-empty core review queue
// other than currentKey, or nil when no other core review items remain.
func (c Chrome) NextReviewQueueFor(currentKey string) *NextReviewQueue {
	queues := []NextReviewQueue{
		{Key: "work-review:albums", Label: "作品关联 · 专辑候选", Count: c.ReviewCounts.AlbumSubjects, URL: "/admin/work-review?tab=albums"},
		{Key: "work-review:tracks", Label: "作品关联 · 曲目候选", Count: c.ReviewCounts.TrackSubjects, URL: "/admin/work-review?tab=tracks"},
		{Key: "work-review:works", Label: "作品关联 · 作品对齐", Count: c.ReviewCounts.WorkMatches, URL: "/admin/work-review?tab=works"},
		{Key: "work-review:series", Label: "作品关联 · 系列建议", Count: c.ReviewCounts.SeriesSuggestions, URL: "/admin/work-review?tab=series"},
		{Key: "matches:identity", Label: "艺术家待审身份", Count: c.ReviewCounts.ArtistIdentity, URL: "/admin/matches?tab=identity"},
		{Key: "matches:credits", Label: "复合署名拆分", Count: c.ReviewCounts.CreditSplits, URL: "/admin/matches?tab=credits"},
		{Key: "matches:avatars", Label: "待审头像", Count: c.ReviewCounts.ArtistAvatars, URL: "/admin/matches?tab=avatars"},
		{Key: "artist-aliases", Label: "中文别名补全", Count: c.ReviewCounts.ArtistAliases, URL: "/admin/artist-aliases"},
	}
	for i := range queues {
		if queues[i].Key != currentKey && queues[i].Count > 0 {
			q := queues[i]
			return &q
		}
	}
	return nil
}

// ReviewRelayFor builds a zero-state relay prompt from verified queue totals.
func (c Chrome) ReviewRelayFor(currentKey string, currentQueueCount int) ReviewRelayView {
	view := ReviewRelayView{CountsLoaded: c.ReviewCountsLoaded}
	if !c.ReviewCountsLoaded {
		return view
	}
	var selfCount int
	switch currentKey {
	case "work-review:albums":
		selfCount = c.ReviewCounts.AlbumSubjects
	case "work-review:tracks":
		selfCount = c.ReviewCounts.TrackSubjects
	case "work-review:works":
		selfCount = c.ReviewCounts.WorkMatches
	case "work-review:series":
		selfCount = c.ReviewCounts.SeriesSuggestions
	case "matches:identity":
		selfCount = c.ReviewCounts.ArtistIdentity
	case "matches:credits":
		selfCount = c.ReviewCounts.CreditSplits
	case "matches:avatars":
		selfCount = c.ReviewCounts.ArtistAvatars
	case "artist-aliases":
		selfCount = c.ReviewCounts.ArtistAliases
	}
	other := c.ReviewCounts.Total() - selfCount
	if other < 0 {
		other = 0
	}
	view.OtherRemaining = other
	view.Next = c.NextReviewQueueFor(currentKey)
	view.AllClear = currentQueueCount == 0 && other == 0 && selfCount == 0
	return view
}

// IsAdminNav reports whether the active page belongs to the dedicated admin
// workspace (rather than the music-library player experience).
func (c Chrome) IsAdminNav() bool {
	switch c.Nav {
	case "console", "missing", "rules", "review-hub", "work-review", "matches", "artist-aliases",
		"merges", "series", "enrichment", "audio-analysis", "ai-tagging", "loudness",
		"online-lyrics", "lyrics-translations", "daily-mixes", "settings",
		"acquisition-settings", "notifications", "ai-settings", "backups", "security":
		return true
	default:
		return false
	}
}

func (a *App) chromeFor(ctx context.Context, session adminSession, nav string) Chrome {
	chrome := Chrome{Username: session.Username, CSRFToken: session.CSRFToken, Nav: nav}
	counts, err := a.store.PendingCoreReviewCounts(ctx)
	if err != nil {
		a.logger.Warn("pending core review counts", "error", err)
		return chrome
	}
	chrome.ReviewCounts = counts
	chrome.PendingReviewCount = counts.Total()
	chrome.ReviewCountsLoaded = true
	return chrome
}

// indexLetters is the shared letter index used by the library index bar and
// the template helper.
var indexLetters = []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L", "M", "N", "O", "P", "Q", "R", "S", "T", "U", "V", "W", "X", "Y", "Z", "あ", "か", "さ", "た", "な", "は", "ま", "や", "ら", "わ", "#"}

// indexLettersWhere returns the indexLetters entries whose kana-ness matches
// kana, preserving order.
func indexLettersWhere(kana bool) []string {
	values := make([]string, 0, len(indexLetters))
	for _, letter := range indexLetters {
		if isKanaIndex(letter) == kana {
			values = append(values, letter)
		}
	}
	return values
}

type dashboardPageData struct {
	Identity             storage.ReleaseGroupRebuild
	ReleaseGroupRebuild  storage.ReleaseGroupRebuild
	IdentityFailures     []storage.ScanFailure
	BackupStatus         *storage.BackupStatus
	TOTPEnabled          bool
	BannedCount          int
	AllowlistCount       int
	Chrome
	Version              string
	Uptime               string
	DatabaseStatus       string
	LibraryName          string
	MusicDirectory       string
	Statistics           storage.Statistics
	Scan                 storage.ScanJob
	LatestFinishedScan   *storage.ScanJob
	ScanIsMountProtected bool
	ScanDiagKey          string
	RecentScanJobs       []scanJobHistoryItem
	LibraryWatch         libraryWatchView
	PurgeMissing         purgeMissingView
	AlbumRules           albumRulesSummary
	AudioAnalysis        audioAnalysisView
	Loudness             loudnessView
	AITagging            aiTaggingView
	DailyMixes           string
	Translation          string
	OnlineLyrics         string
	SetupWizard          dashboardSetupView
	Notice               string
}

func NewApp(cfg config.Config, store *storage.Store, scannerManager *scanner.Manager, enrichmentManager *enrichment.Manager, logger *slog.Logger, version string) (*App, error) {
	assets, err := newAssetRegistry(webFiles, "assets")
	if err != nil {
		return nil, err
	}

	templates, err := template.New("admin").Funcs(template.FuncMap{
		"albumCard":            albumCardContext,
		"artistLinks":          artistLinks,
		"albumSelectionBar":    albumSelectionBarContext,
		"artistFavorite":       artistFavoriteContext,
		"artistBiographyCard":  artistBiographyCardContext,
		"albumKindLabel":       albumKindLabel,
		"formatDurationMillis": formatDurationMillis,
		"pct":                  func(v float64) string { return strconv.Itoa(int(math.Round(v*100))) + "%" },
		"tagLabel":             tagging.TagLabel,
		"moodNegative": func(id string) bool {
			t, ok := tagging.MoodByID(id)
			return ok && t.Negative
		},
		"audioSpec":              audioSpecLabel,
		"albumSpec":              albumSpecLabel,
		"firstGenre":             firstGenre,
		"creditLabel":            creditLabel,
		"creditPeople":           creditPeople,
		"albumPeople":            albumPeople,
		"tracksDuration":         tracksDuration,
		"discSummary":            discSummary,
		"initial":                nameInitial,
		"focusLabel":             focusLabel,
		"formatAdminTime":        localTimeMarkup,
		"formatTime":             localTimeMarkup,
		"albumTypeLabel":         albumTypeLabel,
		"workTypeLabel":          workTypeLabel,
		"biographyOriginLabel":   biographyOriginLabel,
		"biographyLinkLabel":     biographyLinkLabel,
		"workRoleLabel":          workRoleLabel,
		"workRoleShortLabel":     workRoleShortLabel,
		"workRoleBadgeLabel":     workRoleBadgeLabel,
		"workAlbumRelationLabel": workAlbumRelationLabel,
		"workSourceLabel":        workSourceLabel,
		"matchKindLabel":         matchKindLabel,
		"matchKindClass":         matchKindClass,
		"playbackStateLabel":     playbackStateLabel,
		"enrichmentRunProgress":  enrichmentRunProgress,
		"enrichmentTargetLabel":  enrichmentTargetLabel,
		"aiReviewScopeLabel":     aiReviewScopeLabel,
		"aiTargetKindLabel":      aiTargetKindLabel,
		"enrichmentStageLine":    enrichmentStageLine,
		"runStatusLabel":         runStatusLabel,
		"artistScanModeLabel":    artistScanModeLabel,
		"artistImageModeLabel":   artistImageModeLabel,
		"artistImageIssueLabel":  artistImageIssueLabel,
		"tavilyKeyStateLabel":    tavilyKeyStateLabel,
		"artistBioModeLabel":     artistBioModeLabel,
		"artistBioScopeLabel":    artistBioScopeLabel,
		"pauseReasonLabel":       pauseReasonLabel,
		"enrichmentScopeLabel":   enrichmentScopeLabel,
		"percentDone":            percentDone,
		"clockOf":                clockOf,
		"waitSourceLabel":        waitSourceLabel,
		"waitUntilFuture":        waitUntilFuture,
		"waitTotalLabel":         waitTotalLabel,
		"runAutoResumes":         runAutoResumes,
		"add":                    func(a, b int) int { return a + b },
		"mul":                    func(a, b int) int { return a * b },
		"subtract":               func(a, b int) int { return a - b },
		"scanStatusLabel":        scanStatusLabel,
		"scanErrorCodeLabel":     storage.ScanErrorCodeLabel,
		"formatDurationRange":    formatRunDuration,
		"scanProgress": func(scan storage.ScanJob) int {
			if scan.DiscoveredFiles == 0 {
				return 0
			}
			processed := scan.ProcessedFiles + scan.SkippedFiles + scan.FailedFiles
			return int(min(100, processed*100/scan.DiscoveredFiles))
		},
		// indexValues and kanaIndexValues split indexLetters the same way the
		// library index bar does: "#" stays with the always-visible Latin
		// letters, only kana go behind the かな toggle.
		"indexValues": func() []string {
			return indexLettersWhere(false)
		},
		"kanaIndexValues": func() []string {
			return indexLettersWhere(true)
		},
		// asset* emit content-addressed asset URLs so browsers can cache them
		// forever; appBuild exposes the build hash as a meta tag used by the
		// PJAX layer to detect deployments. No-arg variants are used instead
		// of {{asset "name"}} because html/template's context escaper breaks
		// when several attribute actions carry string literals.
		"assetTokensCSS":             func() string { return assets.assetURL("tokens.css") },
		"assetBaseCSS":               func() string { return assets.assetURL("base.css") },
		"assetShellCSS":              func() string { return assets.assetURL("shell.css") },
		"assetPagesCSS":              func() string { return assets.assetURL("pages.css") },
		"assetHomeCSS":               func() string { return assets.assetURL("home.css") },
		"assetIconsSVG":              func() string { return assets.assetURL("icons.svg") },
		"assetNavJS":                 func() string { return assets.assetURL("navigation.js") },
		"assetPlayerMainJS":          func() string { return assets.assetURL("player-main.js") },
		"assetAdminJS":               func() string { return assets.assetURL("admin.js") },
		"assetBrowseJS":              func() string { return assets.assetURL("browse.js") },
		"assetAcquisitionSettingsJS":   func() string { return assets.assetURL("acquisition-settings.js") },
		"assetNotificationsSettingsJS": func() string { return assets.assetURL("notifications-settings.js") },
		"assetDiscoveryJS":           func() string { return assets.assetURL("discovery.js") },
		"assetDiscoveryCSS":          func() string { return assets.assetURL("discovery.css") },
		"assetHomeJS":                func() string { return assets.assetURL("home.js") },
		"assetSetupCSS":              func() string { return assets.assetURL("setup.css") },
		"assetSetupJS":               func() string { return assets.assetURL("setup.js") },
		"assetThemeJS":               func() string { return assets.assetURL("theme.js") },
		"assetFaviconICO":            func() string { return assets.assetURL("favicon.ico") },
		"assetFaviconSVG":            func() string { return assets.assetURL("favicon.svg") },
		"assetIcon192":               func() string { return assets.assetURL("icon-192.png") },
		"assetAppleIcon":             func() string { return assets.assetURL("apple-touch-icon.png") },
		"appBuild":                   func() string { return assets.hash },
		// thumb appends a thumbnail size parameter to an artwork or artist
		// image URL. Empty URLs stay empty so {{if}} guards keep working.
		"thumb": thumbURL,
		// workPoster returns the local poster URL, or "" until it is cached.
		// size > 0 时附带缩略图尺寸参数（批次 8 C3），0 表示原图。
		"workPoster": func(work storage.Work, size int) string { return workPosterURL(enrichmentManager, work, size) },
	}).ParseFS(webFiles, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse admin templates: %w", err)
	}

	credentialCtx, cancelCredentials := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelCredentials()
	credentials, err := newCredentialStore(credentialCtx, cfg, store, logger)
	if err != nil {
		return nil, fmt.Errorf("load credential overrides: %w", err)
	}
	trustedProxies, err := config.ParseTrustedProxies(cfg.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("parse MUSIC_SERVER_TRUSTED_PROXIES: %w", err)
	}
	limiter := newLoginLimiter()
	limiter.trustedProxies = trustedProxies
	loginAllowlist, err := config.ParseTrustedProxies(cfg.LoginAllowlist)
	if err != nil {
		return nil, fmt.Errorf("parse MUSIC_SERVER_LOGIN_ALLOWLIST: %w", err)
	}
	if err := limiter.loadBans(credentialCtx, store, loginAllowlist, logger); err != nil {
		return nil, fmt.Errorf("load login bans: %w", err)
	}

	return &App{
		similaritySlots: make(chan struct{}, 4),
		config:          cfg,
		credentials:     credentials,
		store:           store,
		logger:          logger,
		version:         version,
		startedAt:       time.Now(),
		templates:       templates,
		sessions:        newSessionManager(cfg.CookieSecure, store),
		loginLimiter:    limiter,
		scanner:         scannerManager,
		enrichment:      enrichmentManager,
		transcoder:      newTranscodeManager(cfg, logger),
		thumbnails:      newThumbnailManager(cfg),
		assets:          assets,
		homeRotation:    newHomeRotation(time.Now),
	}, nil
}

func (a *App) CancelTranscodes() { a.transcoder.CancelAll() }
func (a *App) WaitTranscodes()   { a.transcoder.Wait() }

// WaitBackgroundLyrics waits for background online lyrics lookups to finish saving.
func (a *App) WaitBackgroundLyrics() { a.lyricsBackground.Wait() }

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", a.handleHealth)
	mux.Handle("GET /api/v1/status", a.requireAPIOrAdmin(http.HandlerFunc(a.handleStatus)))
	mux.Handle("GET /api/v1/capabilities", a.requireAPIOrAdmin(http.HandlerFunc(a.handleCapabilities)))
	mux.Handle("GET /api/v1/audio-analysis", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAudioAnalysisStatus)))
	mux.Handle("GET /api/v1/loudness", a.requireAPIOrAdmin(http.HandlerFunc(a.handleLoudnessStatus)))
	mux.Handle("GET /api/v1/ai/tagging", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAITaggingStatus)))
	mux.Handle("POST /api/v1/ai/playlists", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIAIPlaylist)))
	mux.Handle("GET /api/v1/tracks/{id}/tags", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPITrackTags)))
	mux.Handle("PUT /api/v1/tracks/{id}/tags", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIPutTrackTags)))
	mux.Handle("GET /api/v1/daily-mixes", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIDailyMixes)))
	mux.Handle("GET /api/v1/daily-mixes/settings", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIDailyMixSettings)))
	mux.Handle("PATCH /api/v1/daily-mixes/settings", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIPatchDailyMixSettings)))
	mux.Handle("GET /api/v1/daily-mixes/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIDailyMix)))
	mux.Handle("PUT /api/v1/daily-mixes/{id}/rating", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIRateDailyMix)))
	mux.Handle("POST /api/v1/daily-mixes/{id}/regenerate", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIRegenerateDailyMix)))
	mux.Handle("POST /api/v1/daily-mixes/{id}/save", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISaveDailyMix)))
	mux.Handle("PUT /api/v1/tracks/{id}/recommendation-block", a.requireAPIOrAdmin(a.handleAPIRecommendationBlock(true)))
	mux.Handle("DELETE /api/v1/tracks/{id}/recommendation-block", a.requireAPIOrAdmin(a.handleAPIRecommendationBlock(false)))
	mux.Handle("GET /api/v1/home", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIHome)))
	mux.Handle("GET /api/v1/home/spotlight/random", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIHomeRandomSpotlight)))
	mux.Handle("GET /api/v1/home/works", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIHomeWorks)))
	mux.Handle("GET /api/v1/home/songs", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIHomeSongs)))
	mux.Handle("GET /api/v1/home/chronicle", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIHomeChronicle)))
	mux.Handle("GET /api/v1/browse/albums", a.requireAPIOrAdmin(http.HandlerFunc(a.handleBrowseAlbums)))
	mux.Handle("GET /api/v1/browse/tracks", a.requireAPIOrAdmin(http.HandlerFunc(a.handleBrowseTracks)))
	mux.Handle("GET /api/v1/browse/artists", a.requireAPIOrAdmin(http.HandlerFunc(a.handleBrowseArtists)))
	mux.Handle("GET /api/v1/search", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISearch)))
	mux.Handle("GET /api/v1/artists/{id}/search-aliases", a.requireAPIOrAdmin(http.HandlerFunc(a.handleArtistSearchAliases)))
	mux.Handle("POST /api/v1/artists/{id}/search-aliases", a.requireAPIOrAdmin(http.HandlerFunc(a.handleArtistSearchAliases)))
	mux.Handle("DELETE /api/v1/artists/{id}/search-aliases/{aliasId}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleArtistSearchAliases)))
	mux.Handle("GET /api/v1/artists", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIArtists)))
	mux.Handle("GET /api/v1/artists/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIArtist)))
	mux.Handle("GET /api/v1/artists/{id}/tracks", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIArtistTracks)))
	mux.Handle("PUT /api/v1/artists/{id}/favorite", a.requireAPIOrAdmin(http.HandlerFunc(a.handleSetArtistFavorite)))
	mux.Handle("DELETE /api/v1/artists/{id}/favorite", a.requireAPIOrAdmin(http.HandlerFunc(a.handleUnsetArtistFavorite)))
	mux.Handle("GET /api/v1/favorites/artists", a.requireAPIOrAdmin(http.HandlerFunc(a.handleFavoriteArtists)))
	mux.Handle("GET /api/v1/works", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIWorks)))
	mux.Handle("POST /api/v1/works", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPICreateWork)))
	mux.Handle("GET /api/v1/works/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIWork)))
	mux.Handle("PATCH /api/v1/works/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIUpdateWork)))
	mux.Handle("DELETE /api/v1/works/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIDeleteWork)))
	mux.Handle("GET /api/v1/works/{id}/tracks", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIWorkTracks)))
	mux.Handle("GET /api/v1/works/{id}/albums", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIWorkAlbums)))
	mux.Handle("GET /api/v1/series", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISeriesList)))
	mux.Handle("GET /api/v1/series/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISeriesDetail)))
	mux.Handle("GET /api/v1/series/{id}/albums", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISeriesAlbums)))
	mux.Handle("GET /api/v1/series/{id}/tracks", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISeriesTracks)))
	mux.Handle("POST /api/v1/works/{id}/albums", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIAddWorkAlbum)))
	mux.Handle("DELETE /api/v1/works/{id}/albums/{albumId}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIRemoveWorkAlbum)))
	mux.Handle("POST /api/v1/works/{id}/tracks", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIAddWorkTrack)))
	mux.Handle("DELETE /api/v1/works/{id}/tracks/{trackId}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIRemoveWorkTrack)))
	mux.Handle("GET /api/v1/albums", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIAlbums)))
	mux.Handle("GET /api/v1/albums/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIAlbum)))
	mux.Handle("GET /api/v1/albums/{id}/works", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIAlbumWorks)))
	mux.Handle("GET /api/v1/tracks", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPITracks)))
	mux.Handle("GET /api/v1/tracks/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPITrack)))
	mux.Handle("GET /api/v1/tracks/{id}/versions", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPITrackVersions)))
	mux.Handle("GET /api/v1/tracks/{id}/works", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPITrackWorks)))
	mux.Handle("GET /api/v1/tracks/{id}/similar", a.requireAPIOrAdmin(a.withSimilaritySlot(http.HandlerFunc(a.handleSimilarTracks))))
	mux.Handle("GET /api/v1/tracks/path", a.requireAPIOrAdmin(a.withSimilaritySlot(http.HandlerFunc(a.handleTrackPath))))
	mux.Handle("GET /api/v1/sync/albums", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISyncAlbums)))
	mux.Handle("GET /api/v1/sync/tracks", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISyncTracks)))
	mux.Handle("GET /api/v1/sync/artists", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISyncArtists)))
	mux.Handle("GET /api/v1/tracks/sync", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPISyncTracks)))
	mux.Handle("PATCH /api/v1/artists/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIUpdateArtist)))
	mux.Handle("PATCH /api/v1/albums/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIUpdateAlbum)))
	mux.Handle("PATCH /api/v1/tracks/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIUpdateTrack)))
	mux.Handle("PUT /api/v1/albums/{id}/favorite", a.requireAPIOrAdmin(http.HandlerFunc(a.handleSetAlbumFavorite)))
	mux.Handle("DELETE /api/v1/albums/{id}/favorite", a.requireAPIOrAdmin(http.HandlerFunc(a.handleUnsetAlbumFavorite)))
	mux.Handle("PUT /api/v1/tracks/{id}/favorite", a.requireAPIOrAdmin(http.HandlerFunc(a.handleSetTrackFavorite)))
	mux.Handle("DELETE /api/v1/tracks/{id}/favorite", a.requireAPIOrAdmin(http.HandlerFunc(a.handleUnsetTrackFavorite)))
	mux.Handle("GET /api/v1/favorites/albums", a.requireAPIOrAdmin(http.HandlerFunc(a.handleFavoriteAlbums)))
	mux.Handle("GET /api/v1/favorites/tracks", a.requireAPIOrAdmin(http.HandlerFunc(a.handleFavoriteTracks)))
	mux.Handle("GET /api/v1/playlists", a.requireAPIOrAdmin(http.HandlerFunc(a.handlePlaylists)))
	mux.Handle("POST /api/v1/playlists", a.requireAPIOrAdmin(http.HandlerFunc(a.handleCreatePlaylist)))
	mux.Handle("GET /api/v1/playlists/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handlePlaylist)))
	mux.Handle("PATCH /api/v1/playlists/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleUpdatePlaylist)))
	mux.Handle("DELETE /api/v1/playlists/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleDeletePlaylist)))
	mux.Handle("PUT /api/v1/playlists/{id}/items", a.requireAPIOrAdmin(http.HandlerFunc(a.handleReplacePlaylistItems)))
	mux.Handle("POST /api/v1/playlists/{id}/items/append", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAppendPlaylistItems)))
	mux.Handle("POST /api/v1/playlists/{id}/items/remove", a.requireAPIOrAdmin(http.HandlerFunc(a.handleRemovePlaylistItems)))
	mux.Handle("POST /api/v1/playlists/{id}/items/insert", a.requireAPIOrAdmin(http.HandlerFunc(a.handleInsertPlaylistItem)))
	mux.Handle("PUT /api/v1/playlists/{id}/order", a.requireAPIOrAdmin(http.HandlerFunc(a.handlePlaylistOrder)))
	mux.Handle("PUT /api/v1/playlists/{id}/artwork", a.requireAPIOrAdmin(http.HandlerFunc(a.handleUploadPlaylistArtwork)))
	mux.Handle("DELETE /api/v1/playlists/{id}/artwork", a.requireAPIOrAdmin(http.HandlerFunc(a.handleResetPlaylistArtwork)))
	mux.Handle("GET /api/v1/playlists/{id}/artwork", a.requireMediaAccess(http.HandlerFunc(a.handlePlaylistArtwork)))

	mux.Handle("GET /api/v1/cast/devices", a.requireAPIOrAdmin(http.HandlerFunc(a.handleCastDevices)))
	mux.Handle("GET /api/v1/cast/devices/{id}/status", a.requireAPIOrAdmin(http.HandlerFunc(a.handleCastStatus)))
	mux.Handle("GET /api/v1/cast/devices/{id}/queue", a.requireAPIOrAdmin(http.HandlerFunc(a.handleCastQueue)))
	mux.Handle("POST /api/v1/cast/devices/{id}/queue", a.requireAPIOrAdmin(http.HandlerFunc(a.handleCastLoadQueue)))
	mux.Handle("POST /api/v1/cast/devices/{id}/queue/remove", a.requireAPIOrAdmin(http.HandlerFunc(a.handleCastRemove)))
	mux.Handle("POST /api/v1/cast/devices/{id}/queue/move", a.requireAPIOrAdmin(http.HandlerFunc(a.handleCastMove)))
	mux.Handle("POST /api/v1/cast/devices/{id}/control", a.requireAPIOrAdmin(http.HandlerFunc(a.handleCastControl)))

	mux.Handle("POST /api/v1/playback/events", a.requirePlaybackReport(http.HandlerFunc(a.handlePlaybackEvents)))
	// Legacy playback endpoints were removed without a compatibility path
	// (apiRevision 3): they answer 410 so old clients fail loudly.
	mux.Handle("/api/v1/playback/timeline", http.HandlerFunc(handlePlaybackGone))
	mux.Handle("/api/v1/playback/scrobble", http.HandlerFunc(handlePlaybackGone))
	mux.Handle("GET /api/v1/playback/history", a.requireAPIOrAdmin(http.HandlerFunc(a.handlePlaybackHistory)))
	mux.Handle("DELETE /api/v1/playback/history", a.requireAPIOrAdmin(http.HandlerFunc(a.handleClearPlaybackHistory)))
	mux.Handle("GET /api/v1/tracks/{id}/lyrics.lrc", a.requireMediaAccess(http.HandlerFunc(a.handleAPITrackLyricsText)))
	mux.Handle("GET /api/v1/tracks/{id}/lyrics", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPITrackLyrics)))
	mux.Handle("POST /api/v1/tracks/{id}/lyrics/translation", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPILyricsTranslation)))
	mux.Handle("PUT /api/v1/tracks/{id}/lyrics/source", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIBindLyrics)))
	mux.Handle("DELETE /api/v1/tracks/{id}/lyrics/source", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIClearLyrics)))
	mux.Handle("GET /api/v1/lyrics/search", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPILyricsSearch)))
	mux.Handle("GET /api/v1/lyrics/remote/{source}/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIRemoteLyrics)))
	for _, format := range []string{"mp3", "ogg", "flac"} {
		mux.Handle("GET /api/v1/tracks/{id}/transcode."+format, a.requireMediaAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleTranscode(w, r, format) })))
	}
	mux.Handle("GET /api/v1/tracks/{id}/stream", a.requireMediaAccess(http.HandlerFunc(a.handleStream)))
	mux.Handle("GET /api/v1/artwork/{id}", a.requireMediaAccess(http.HandlerFunc(a.handleArtwork)))
	mux.Handle("GET /api/v1/artists/{id}/image", a.requireMediaAccess(http.HandlerFunc(a.handleArtistImage)))
	mux.Handle("GET /api/v1/works/{id}/poster", a.requireMediaAccess(http.HandlerFunc(a.handleWorkPoster)))
	mux.Handle("POST /api/v1/enrichment/run", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIStartEnrichment)))
	mux.Handle("GET /api/v1/enrichment/jobs", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIEnrichmentRuns)))
	mux.Handle("GET /api/v1/enrichment/jobs/{id}", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIEnrichmentRun)))
	mux.Handle("POST /api/v1/enrichment/jobs/{id}/cancel", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPICancelEnrichment)))
	mux.Handle("GET /api/v1/enrichment/albums/{albumId}/subjects", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIAlbumSubjectCandidates)))
	mux.Handle("POST /api/v1/enrichment/albums/{albumId}/subjects/{candidateId}/accept", a.requireAPIOrAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAPIAlbumSubjectDecision(w, r, true) })))
	mux.Handle("POST /api/v1/enrichment/albums/{albumId}/subjects/{candidateId}/reject", a.requireAPIOrAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAPIAlbumSubjectDecision(w, r, false) })))
	mux.Handle("GET /api/v1/enrichment/tracks/{trackId}/subjects", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPITrackSubjectCandidates)))
	mux.Handle("POST /api/v1/enrichment/tracks/{trackId}/subjects/{candidateId}/accept", a.requireAPIOrAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAPITrackSubjectDecision(w, r, true) })))
	mux.Handle("POST /api/v1/enrichment/tracks/{trackId}/subjects/{candidateId}/reject", a.requireAPIOrAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAPITrackSubjectDecision(w, r, false) })))
	mux.Handle("GET /api/v1/enrichment/works/{workId}/candidates", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIWorkEnrichmentCandidates)))
	mux.Handle("POST /api/v1/enrichment/works/{workId}/candidates/{candidateId}/accept", a.requireAPIOrAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAPIWorkCandidateDecision(w, r, "confirmed") })))
	mux.Handle("POST /api/v1/enrichment/works/{workId}/candidates/{candidateId}/reject", a.requireAPIOrAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAPIWorkCandidateDecision(w, r, "rejected") })))
	mux.Handle("GET /api/v1/enrichment/artists/{artistId}/relations", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIArtistRelationCandidates)))
	mux.Handle("POST /api/v1/enrichment/artists/{artistId}/relations/{candidateId}/accept", a.requireAPIOrAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAPIArtistRelationDecision(w, r, "confirmed") })))
	mux.Handle("POST /api/v1/enrichment/artists/{artistId}/relations/{candidateId}/reject", a.requireAPIOrAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAPIArtistRelationDecision(w, r, "rejected") })))

	mux.Handle("GET /admin/assets/", http.HandlerFunc(a.assets.serveAssets))
	mux.HandleFunc("GET /admin/login", a.handleLoginPage)
	mux.HandleFunc("POST /admin/login", a.handleLogin)
	mux.HandleFunc("GET "+totpLoginPath, a.handleTOTPLoginPage)
	mux.HandleFunc("POST "+totpLoginPath, a.handleTOTPLogin)
	mux.Handle("POST /admin/logout", a.requireAdmin(http.HandlerFunc(a.handleLogout)))
	a.registerSetupRoutes(mux)
	a.registerBackupRoutes(mux)
	mux.Handle("GET /admin", a.requireAdmin(http.HandlerFunc(a.handleDashboard)))
	mux.Handle("GET /admin/search", a.requireAdmin(http.HandlerFunc(a.handleSearchPage)))
	mux.Handle("POST /admin/artists/{id}/search-aliases", a.requireAdmin(http.HandlerFunc(a.handleArtistSearchAliases)))
	mux.Handle("POST /admin/artists/{id}/search-aliases/{aliasId}/delete", a.requireAdmin(http.HandlerFunc(a.handleArtistSearchAliases)))
	mux.Handle("GET /admin/home", a.requireAdmin(http.HandlerFunc(a.handleHome)))
	mux.Handle("GET /admin/home/spotlight/random", a.requireAdmin(http.HandlerFunc(a.handleHomeRandomSpotlight)))
	mux.Handle("GET /admin/home/chronicle", a.requireAdmin(http.HandlerFunc(a.handleHomeChronicle)))
	mux.Handle("GET /admin/home/works", a.requireAdmin(http.HandlerFunc(a.handleHomeWorks)))
	mux.Handle("GET /admin/home/songs", a.requireAdmin(http.HandlerFunc(a.handleHomeSongs)))
	mux.Handle("GET /admin/status", a.requireAdminJSON(http.HandlerFunc(a.handleAdminStatus)))
	mux.Handle("GET /admin/scan/jobs.json", a.requireAdminJSON(http.HandlerFunc(a.handleScanJobsHistory)))
	mux.Handle("GET /admin/scan/jobs/{id}/errors.json", a.requireAdminJSON(http.HandlerFunc(a.handleScanJobErrors)))
	mux.Handle("GET /admin/scan/rg/errors.json", a.requireAdminJSON(http.HandlerFunc(a.handleReleaseGroupRebuildErrors)))
	mux.Handle("GET /admin/options/artists", a.requireAdminJSON(http.HandlerFunc(a.handleAdminArtistOptions)))
	mux.Handle("GET /admin/settings/acquisition", a.requireAdmin(http.HandlerFunc(a.handleAcquisitionSettings)))
	mux.Handle("POST /admin/settings/acquisition", a.requireAdmin(http.HandlerFunc(a.handleAcquisitionSettings)))
	for _, route := range []string{"POST /admin/discover/rg/{rgid}/search", "POST /admin/discover/rg/{rgid}/acquire", "POST /admin/discover/daily/{itemId}/search", "POST /admin/discover/daily/{itemId}/acquire", "GET /admin/discover/acquisitions.json", "POST /admin/acquisitions/{publicId}/cancel", "POST /admin/acquisitions/{publicId}/retry", "POST /admin/acquisitions/{publicId}/link", "POST /admin/settings/acquisition/test-jackett", "POST /admin/settings/acquisition/test-qb"} {
		mux.Handle(route, a.requireAdminJSON(http.HandlerFunc(a.handleAcquisitionJSON)))
	}
	mux.Handle("GET /admin/discover", a.requireAdmin(http.HandlerFunc(a.handleDiscover)))
	mux.Handle("GET /admin/discover/covers/{rgid}", a.requireAdmin(http.HandlerFunc(a.handleDiscoveryCover)))
	mux.Handle("GET /admin/discover/daily/covers/{itemId}", a.requireAdmin(http.HandlerFunc(a.handleDailyDiscoveryCover)))
	for _, route := range []string{
		"GET /admin/discover/daily/status.json",
		"GET /admin/discover/daily/editions.json",
		"GET /admin/discover/daily/watchlist.json",
		"GET /admin/discover/daily/handled.json",
		"GET /admin/discover/daily/settings.json",
		"POST /admin/discover/daily/settings",
		"POST /admin/discover/daily/aliases",
		"DELETE /admin/discover/daily/aliases/{groupId}",
		"POST /admin/discover/daily/refresh",
		"POST /admin/discover/daily/watchlist",
		"DELETE /admin/discover/daily/watchlist/{watchId}",
	} {
		mux.Handle(route, a.requireAdminJSON(http.HandlerFunc(a.handleDailyDiscoveryJSON)))
	}
	for _, action := range []string{"listened", "ignore", "restore"} {
		act := action
		mux.Handle("POST /admin/discover/daily/items/{itemId}/"+act, a.requireAdminJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("action", act)
			a.handleDailyDiscoveryJSON(w, r)
		})))
	}
	for _, route := range []string{"GET /admin/discover/items.json", "GET /admin/discover/status.json", "POST /admin/discover/refresh", "POST /admin/discover/refresh/cancel", "POST /admin/discover/schedule"} {
		mux.Handle(route, a.requireAdminJSON(http.HandlerFunc(a.handleDiscoveryJSON)))
	}
	for _, route := range []struct{ method, action string }{{"POST", "confirm"}, {"POST", "reject"}, {"DELETE", "reject"}} {
		mux.Handle(route.method+" /admin/discover/mapping/{subjectId}/{rgid}/"+route.action, a.requireAdminJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("action", route.action)
			a.handleDiscoveryJSON(w, r)
		})))
	}
	for _, route := range []struct{ method, action string }{{"POST", "ignore"}, {"DELETE", "ignore"}, {"POST", "owned"}, {"POST", "not-same"}} {
		mux.Handle(route.method+" /admin/discover/rg/{rgid}/"+route.action, a.requireAdminJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("action", route.action)
			a.handleDiscoveryJSON(w, r)
		})))
	}
	mux.Handle("GET /admin/options/albums", a.requireAdminJSON(http.HandlerFunc(a.handleAdminAlbumOptions)))
	mux.Handle("GET /admin/options/works", a.requireAdminJSON(http.HandlerFunc(a.handleAdminWorkOptions)))
	mux.Handle("GET /admin/options/series", a.requireAdminJSON(http.HandlerFunc(a.handleAdminSeriesOptions)))
	mux.Handle("POST /admin/identity/rebuild", a.requireAdmin(http.HandlerFunc(a.handleIdentityRebuild)))
	mux.Handle("POST /admin/scan", a.requireAdmin(http.HandlerFunc(a.handleStartScan)))
	mux.Handle("POST /admin/settings/library-watch", a.requireAdmin(http.HandlerFunc(a.handleSaveLibraryWatch)))
	mux.Handle("POST /admin/settings/library-watch/reset", a.requireAdmin(http.HandlerFunc(a.handleResetLibraryWatch)))
	mux.Handle("GET /admin/library/missing", a.requireAdmin(http.HandlerFunc(a.handleMissingFilesPage)))
	mux.Handle("GET "+albumRulesPath, a.requireAdmin(http.HandlerFunc(a.handleAlbumRulesPage)))
	mux.Handle("POST "+albumRulesPath+"/delete", a.requireAdmin(http.HandlerFunc(a.handleDeleteAlbumRules)))
	mux.Handle("POST "+albumRulesPath+"/tracks/delete", a.requireAdmin(http.HandlerFunc(a.handleDeleteTrackRules)))
	mux.Handle("GET "+audioAnalysisPath, a.requireAdmin(http.HandlerFunc(a.handleAudioAnalysisPage)))
	mux.Handle("GET "+audioAnalysisPath+"/status", a.requireAdminJSON(http.HandlerFunc(a.handleAudioAnalysisStatus)))
	mux.Handle("POST "+audioAnalysisPath+"/settings", a.requireAdmin(http.HandlerFunc(a.handleSaveAudioAnalysis)))
	mux.Handle("POST "+audioAnalysisPath+"/pause", a.requireAdmin(a.handleAudioAnalysisPause(true)))
	mux.Handle("POST "+audioAnalysisPath+"/resume", a.requireAdmin(a.handleAudioAnalysisPause(false)))
	mux.Handle("POST "+audioAnalysisPath+"/failures/retry", a.requireAdmin(http.HandlerFunc(a.handleAudioAnalysisRetry)))
	mux.Handle("GET "+loudnessPath, a.requireAdmin(http.HandlerFunc(a.handleLoudnessPage)))
	mux.Handle("GET "+loudnessPath+"/status", a.requireAdminJSON(http.HandlerFunc(a.handleLoudnessStatus)))
	mux.Handle("POST "+loudnessPath+"/pause", a.requireAdmin(a.handleLoudnessPause(true)))
	mux.Handle("POST "+loudnessPath+"/resume", a.requireAdmin(a.handleLoudnessPause(false)))
	mux.Handle("POST "+loudnessPath+"/failures/retry", a.requireAdmin(http.HandlerFunc(a.handleLoudnessRetry)))
	mux.Handle("GET /admin/artist-aliases", a.requireAdmin(http.HandlerFunc(a.handleArtistAliasPage)))
	mux.Handle("GET /admin/artist-aliases/status", a.requireAdminJSON(http.HandlerFunc(a.handleArtistAliasStatus)))
	mux.Handle("POST /admin/artist-aliases/{action}", a.requireAdmin(http.HandlerFunc(a.handleArtistAliasAction)))
	mux.Handle("POST /admin/artist-aliases/candidates/{candidateId}/{action}", a.requireAdmin(http.HandlerFunc(a.handleArtistAliasReview)))
	mux.Handle("GET /api/v1/artist-alias-completion", a.requireAPIOrAdmin(http.HandlerFunc(a.handleArtistAliasStatus)))
	mux.Handle("GET "+aiSettingsPath, a.requireAdmin(http.HandlerFunc(a.handleAISettingsPage)))
	mux.Handle("POST "+aiSettingsPath, a.requireAdmin(http.HandlerFunc(a.handleSaveAISettings)))
	mux.Handle("POST "+aiSettingsPath+"/test", a.requireAdmin(http.HandlerFunc(a.handleAISettingsTest)))
	mux.Handle("POST "+aiSettingsPath+"/web-search/test", a.requireAdmin(http.HandlerFunc(a.handleAISettingsWebSearchTest)))
	mux.Handle("POST /admin/ai-review/run", a.requireAdmin(http.HandlerFunc(a.handleStartAIReviewRun)))
	mux.Handle("POST /admin/ai-review/runs/{id}/pause", a.requireAdmin(http.HandlerFunc(a.handlePauseAIReviewRun)))
	mux.Handle("POST /admin/ai-review/runs/{id}/resume", a.requireAdmin(http.HandlerFunc(a.handleResumeAIReviewRun)))
	mux.Handle("POST /admin/ai-review/runs/{id}/cancel", a.requireAdmin(http.HandlerFunc(a.handleCancelAIReviewRun)))
	mux.Handle("GET /admin/ai-review/runs/active.json", a.requireAdminJSON(http.HandlerFunc(a.handleActiveAIReviewRun)))
	mux.Handle("GET /admin/ai-review/runs/{id}/items.json", a.requireAdminJSON(http.HandlerFunc(a.handleAIReviewRunItems)))
	mux.Handle("POST /admin/ai-review/decisions/{id}/revert", a.requireAdmin(http.HandlerFunc(a.handleRevertAIReviewDecision)))
	mux.Handle("POST /admin/artists/{id}/apply-credit-split", a.requireAdmin(http.HandlerFunc(a.handleApplyCreditSplit)))
	mux.Handle("POST /admin/artists/{id}/exempt-composite", a.requireAdmin(http.HandlerFunc(a.handleExemptCompositeArtist)))
	mux.Handle("POST /admin/matches/credits/apply-high-confidence", a.requireAdmin(http.HandlerFunc(a.handleBatchApplyHighConfidenceCreditSplits)))
	mux.Handle("GET "+aiTaggingPath, a.requireAdmin(http.HandlerFunc(a.handleAITaggingPage)))
	mux.Handle("GET "+aiTaggingPath+"/status", a.requireAdminJSON(http.HandlerFunc(a.handleAITaggingStatus)))
	mux.Handle("POST "+aiTaggingPath+"/settings", a.requireAdmin(http.HandlerFunc(a.handleSaveAITagging)))
	mux.Handle("POST "+aiTaggingPath+"/test", a.requireAdmin(http.HandlerFunc(a.handleAITaggingTest)))
	mux.Handle("POST "+aiTaggingPath+"/pause", a.requireAdmin(a.handleAITaggingPause(true)))
	mux.Handle("POST "+aiTaggingPath+"/resume", a.requireAdmin(a.handleAITaggingPause(false)))
	mux.Handle("POST "+aiTaggingPath+"/failures/retry", a.requireAdmin(http.HandlerFunc(a.handleAITaggingRetry)))
	mux.Handle("POST "+aiTaggingPath+"/sample", a.requireAdmin(http.HandlerFunc(a.handleAITaggingSample)))
	mux.Handle("POST "+aiTaggingPath+"/sample/cancel", a.requireAdmin(http.HandlerFunc(a.handleAITaggingSampleCancel)))
	mux.Handle("GET "+onlineLyricsPath, a.requireAdmin(http.HandlerFunc(a.handleOnlineLyricsPage)))
	mux.Handle("POST "+onlineLyricsPath+"/delete", a.requireAdmin(http.HandlerFunc(a.handleDeleteOnlineLyrics)))
	mux.Handle("GET "+onlineLyricsPath+"/diagnose", a.requireAdmin(http.HandlerFunc(a.handleOnlineLyricsDiagnose)))
	mux.Handle("POST "+onlineLyricsPath+"/diagnose", a.requireAdmin(http.HandlerFunc(a.handleOnlineLyricsDiagnose)))
	mux.Handle("POST "+onlineLyricsPath+"/clear-misses", a.requireAdmin(http.HandlerFunc(a.handleClearOnlineLyricsMisses)))
	mux.Handle("GET "+lyricsTranslationPath, a.requireAdmin(http.HandlerFunc(a.handleLyricsTranslationsPage)))
	mux.Handle("POST "+lyricsTranslationPath+"/settings", a.requireAdmin(http.HandlerFunc(a.handleSaveLyricsTranslationSettings)))
	mux.Handle("POST "+lyricsTranslationPath+"/delete", a.requireAdmin(http.HandlerFunc(a.handleDeleteLyricsTranslations)))
	mux.Handle("GET "+lyricsTranslationPath+"/{id}", a.requireAdmin(http.HandlerFunc(a.handleLyricsTranslationDetail)))
	mux.Handle("POST "+lyricsTranslationPath+"/{id}/retranslate", a.requireAdmin(http.HandlerFunc(a.handleRetranslateLyrics)))
	mux.Handle("GET "+dailyMixPath, a.requireAdmin(http.HandlerFunc(a.handleDailyMixPage)))
	mux.Handle("POST "+dailyMixPath+"/settings", a.requireAdmin(http.HandlerFunc(a.handleSaveDailyMixSettings)))
	mux.Handle("POST "+dailyMixPath+"/regenerate", a.requireAdmin(http.HandlerFunc(a.handleRegenerateDailyMixesToday)))
	mux.Handle("POST "+dailyMixPath+"/{id}/replace", a.requireAdmin(http.HandlerFunc(a.handleAdminReplaceDailyMix)))
	mux.Handle("GET "+dailyMixPath+"/{id}", a.requireAdmin(http.HandlerFunc(a.handleDailyMixDetail)))
	mux.Handle("POST "+dailyMixPath+"/{id}/rating", a.requireAdmin(http.HandlerFunc(a.handleRateDailyMixForm)))
	mux.Handle("POST "+dailyMixPath+"/{id}/regenerate", a.requireAdmin(http.HandlerFunc(a.handleRegenerateDailyMixForm)))
	mux.Handle("POST "+dailyMixPath+"/{id}/save", a.requireAdmin(http.HandlerFunc(a.handleSaveDailyMixForm)))
	mux.Handle("POST /admin/tracks/{id}/recommendation-block", a.requireAdmin(http.HandlerFunc(a.handleAdminBlockTrack)))
	mux.Handle("GET /admin/tracks/{id}/artists", a.requireAdmin(http.HandlerFunc(a.handleArtistCorrection)))
	mux.Handle("POST /admin/tracks/{id}/artists", a.requireAdmin(http.HandlerFunc(a.handleArtistCorrection)))
	mux.Handle("GET /admin/tracks/{id}/tags", a.requireAdmin(http.HandlerFunc(a.handleTrackTagsPage)))
	mux.Handle("POST /admin/tracks/{id}/tags", a.requireAdmin(http.HandlerFunc(a.handleSaveTrackTags)))
	mux.Handle("POST /admin/tracks/{id}/tags/retag", a.requireAdmin(http.HandlerFunc(a.handleRetagTrack)))
	mux.Handle("POST /admin/library/missing/purge", a.requireAdmin(http.HandlerFunc(a.handlePurgeMissingFiles)))
	mux.Handle("POST /admin/settings/purge-missing", a.requireAdmin(http.HandlerFunc(a.handleSavePurgeMissing)))
	mux.Handle("POST /admin/settings/purge-missing/reset", a.requireAdmin(http.HandlerFunc(a.handleResetPurgeMissing)))
	mux.Handle("GET /admin/credits/{id}", a.requireAdmin(http.HandlerFunc(a.handleCreditArtistPage)))
	mux.Handle("GET /admin/credits", a.requireAdmin(http.HandlerFunc(a.handleCreditArtistsPage)))
	mux.Handle("GET /admin/artists", a.requireAdmin(http.HandlerFunc(a.handleArtistsPage)))
	mux.Handle("GET /admin/artists/album", a.requireAdmin(http.HandlerFunc(a.handleAlbumArtistsPage)))
	mux.Handle("GET /admin/artists/track", a.requireAdmin(http.HandlerFunc(a.handleTrackArtistsPage)))
	mux.Handle("GET /api/v1/artists/{id}/credits", a.requireAPIOrAdmin(http.HandlerFunc(a.handleAPIArtistCredits)))
	mux.Handle("GET /admin/artists/{id}", a.requireAdmin(http.HandlerFunc(a.handleArtistPage)))
	mux.Handle("POST /admin/artists/{id}", a.requireAdmin(http.HandlerFunc(a.handleUpdateArtist)))
	mux.Handle("POST /admin/artists/{id}/match", a.requireAdmin(http.HandlerFunc(a.handleMatchArtist)))
	mux.Handle("POST /admin/artists/{id}/biographies/refresh", a.requireAdmin(http.HandlerFunc(a.handleRefreshArtistBiographies)))
	mux.Handle("POST /admin/artists/{id}/biography", a.requireAdmin(http.HandlerFunc(a.handleSelectArtistBiography)))
	mux.Handle("POST /admin/artists/{id}/image", a.requireAdmin(http.HandlerFunc(a.handleUploadArtistImage)))
	mux.Handle("POST /admin/artists/{id}/image/reset", a.requireAdmin(http.HandlerFunc(a.handleResetArtistImage)))
	mux.Handle("POST /admin/artists/{id}/match/search", a.requireAdmin(http.HandlerFunc(a.handleSearchArtistCandidates)))
	mux.Handle("POST /admin/artists/{id}/confirm/{candidate}", a.requireAdmin(http.HandlerFunc(a.handleConfirmArtistMatch)))
	mux.Handle("POST /admin/artists/{id}/identity-conflict/{candidate}/merge", a.requireAdmin(http.HandlerFunc(a.handleMergeIdentityConflict)))
	mux.Handle("POST /admin/artists/{id}/identity/reset", a.requireAdmin(http.HandlerFunc(a.handleResetArtistIdentity)))
	mux.Handle("POST /admin/artists/{id}/reject/{candidate}", a.requireAdmin(http.HandlerFunc(a.handleRejectArtistMatch)))
	mux.Handle("POST /admin/artists/{id}/reject-all", a.requireAdmin(http.HandlerFunc(a.handleRejectAllArtistMatches)))
	mux.Handle("POST /admin/artists/{id}/merge", a.requireAdmin(http.HandlerFunc(a.handleMergeArtist)))
	mux.Handle("GET /admin/settings/metadata", a.requireAdmin(http.HandlerFunc(a.handleMetadataSettings)))
	mux.Handle("POST /admin/settings/metadata", a.requireAdmin(http.HandlerFunc(a.handleSaveMetadataSettings)))
	mux.Handle("POST /admin/settings/lastfm-scrobble", a.requireAdmin(http.HandlerFunc(a.handleSaveLastFMScrobble)))
	mux.Handle("POST /admin/settings/lastfm-scrobble/connect", a.requireAdmin(http.HandlerFunc(a.handleConnectLastFM)))
	mux.Handle("POST /admin/settings/lastfm-scrobble/complete", a.requireAdmin(http.HandlerFunc(a.handleCompleteLastFM)))
	mux.Handle("GET /admin/settings/lastfm-scrobble/callback", a.requireAdmin(http.HandlerFunc(a.handleLastFMCallback)))
	mux.Handle("POST /admin/settings/lastfm-scrobble/disconnect", a.requireAdmin(http.HandlerFunc(a.handleDisconnectLastFM)))
	mux.Handle("POST /admin/settings/lastfm-scrobble/retry", a.requireAdmin(http.HandlerFunc(a.handleRetryLastFM)))
	mux.Handle("POST /admin/settings/lastfm-scrobble/love-sync", a.requireAdmin(http.HandlerFunc(a.handleSaveLastFMLoveSync)))
	mux.Handle("GET /admin/settings/lastfm-scrobble/love-status", a.requireAdmin(http.HandlerFunc(a.handleLastFMLoveStatus)))
	mux.Handle("POST /admin/settings/lastfm-scrobble/love-backfill", a.requireAdmin(http.HandlerFunc(a.handleStartLastFMLoveBackfill)))
	mux.Handle("POST /admin/settings/lastfm-scrobble/love-backfill/cancel", a.requireAdmin(http.HandlerFunc(a.handleCancelLastFMLoveBackfill)))
	mux.Handle("POST /admin/settings/lastfm-scrobble/love-retry", a.requireAdmin(http.HandlerFunc(a.handleRetryLastFMLoves)))
	mux.Handle("POST /admin/settings/listenbrainz", a.requireAdmin(http.HandlerFunc(a.handleSaveListenBrainz)))
	mux.Handle("POST /admin/settings/listenbrainz/disconnect", a.requireAdmin(http.HandlerFunc(a.handleDisconnectListenBrainz)))
	mux.Handle("POST /admin/settings/listenbrainz/retry", a.requireAdmin(http.HandlerFunc(a.handleRetryListenBrainz)))
	mux.Handle("POST /admin/settings/listenbrainz/love-sync", a.requireAdmin(http.HandlerFunc(a.handleSaveListenBrainzLoveSync)))
	mux.Handle("GET /admin/settings/listenbrainz/love-status", a.requireAdmin(http.HandlerFunc(a.handleListenBrainzLoveStatus)))
	mux.Handle("POST /admin/settings/listenbrainz/love-backfill", a.requireAdmin(http.HandlerFunc(a.handleStartListenBrainzLoveBackfill)))
	mux.Handle("POST /admin/settings/listenbrainz/love-backfill/cancel", a.requireAdmin(http.HandlerFunc(a.handleCancelListenBrainzLoveBackfill)))
	mux.Handle("POST /admin/settings/listenbrainz/love-retry", a.requireAdmin(http.HandlerFunc(a.handleRetryListenBrainzLoves)))
	mux.Handle("GET /admin/settings/notifications", a.requireAdmin(http.HandlerFunc(a.handleNotificationsSettings)))
	mux.Handle("POST /admin/settings/notifications", a.requireAdmin(http.HandlerFunc(a.handleSaveNotificationsSettings)))
	mux.Handle("POST /admin/settings/notifications/test", a.requireAdmin(http.HandlerFunc(a.handleTestTelegramNotification)))
	mux.Handle("POST /admin/settings/notifications/retry", a.requireAdmin(http.HandlerFunc(a.handleRetryTelegramNotifications)))
	mux.Handle("POST /admin/settings/notifications/clear-failed", a.requireAdmin(http.HandlerFunc(a.handleClearFailedTelegramNotifications)))
	mux.Handle("GET /admin/settings/notifications/status.json", a.requireAdmin(http.HandlerFunc(a.handleTelegramNotificationsStatus)))
	mux.Handle("GET /admin/settings/security", a.requireAdmin(http.HandlerFunc(a.handleSecurityPage)))
	mux.Handle("POST /admin/settings/security/username", a.requireAdmin(http.HandlerFunc(a.handleSecurityUsername)))
	mux.Handle("POST /admin/settings/security/password", a.requireAdmin(http.HandlerFunc(a.handleSecurityPassword)))
	mux.Handle("POST /admin/settings/security/api-token", a.requireAdmin(http.HandlerFunc(a.handleSecurityAPIToken)))
	mux.Handle("POST /admin/settings/security/media-token", a.requireAdmin(http.HandlerFunc(a.handleSecurityMediaToken)))
	mux.Handle("POST /admin/settings/security/media-token/reveal", a.requireAdmin(http.HandlerFunc(a.handleSecurityRevealMediaToken)))
	mux.Handle("POST /admin/settings/security/reset/{key}", a.requireAdmin(http.HandlerFunc(a.handleSecurityReset)))
	mux.Handle("POST /admin/settings/security/totp/setup", a.requireAdmin(http.HandlerFunc(a.handleSecurityTOTPSetup)))
	mux.Handle("POST /admin/settings/security/totp/enable", a.requireAdmin(http.HandlerFunc(a.handleSecurityTOTPEnable)))
	mux.Handle("POST /admin/settings/security/totp/cancel", a.requireAdmin(http.HandlerFunc(a.handleSecurityTOTPCancel)))
	mux.Handle("POST /admin/settings/security/totp/disable", a.requireAdmin(http.HandlerFunc(a.handleSecurityTOTPDisable)))
	mux.Handle("POST /admin/settings/security/bans/remove", a.requireAdmin(http.HandlerFunc(a.handleSecurityUnban)))
	mux.Handle("POST /admin/settings/security/allowlist", a.requireAdmin(http.HandlerFunc(a.handleSecurityAllowAdd)))
	mux.Handle("POST /admin/settings/security/allowlist/remove", a.requireAdmin(http.HandlerFunc(a.handleSecurityAllowRemove)))
	mux.Handle("POST /admin/matches/run", a.requireAdmin(http.HandlerFunc(a.handleRunArtistMatching)))
	mux.Handle("POST /admin/matches/converge-conflicts", a.requireAdmin(http.HandlerFunc(a.handleConvergeArtistConflicts)))
	mux.Handle("POST /admin/matches/runs/{id}/cancel", a.requireAdmin(http.HandlerFunc(a.handleCancelArtistMatching)))
	mux.Handle("POST /admin/matches/runs/{id}/pause", a.requireAdmin(http.HandlerFunc(a.handlePauseArtistRun)))
	mux.Handle("POST /admin/matches/runs/{id}/resume", a.requireAdmin(http.HandlerFunc(a.handleResumeArtistRun)))
	mux.Handle("GET /admin/matches/runs/active.json", a.requireAdmin(http.HandlerFunc(a.handleActiveArtistRun)))
	mux.Handle("GET /admin/matches/runs", a.requireAdmin(http.HandlerFunc(a.handleArtistRunList)))
	mux.Handle("GET /admin/matches/runs/{id}", a.requireAdmin(http.HandlerFunc(a.handleArtistRunDetail)))
	mux.Handle("GET /admin/matches/runs/{id}/items.json", a.requireAdminJSON(http.HandlerFunc(a.handleArtistMatchRunItems)))
	mux.Handle("GET /admin/matches/auto-queues/status.json", a.requireAdminJSON(http.HandlerFunc(a.handleAutoQueuesCombinedStatus)))

	mux.Handle("POST /admin/matches/images/backfill", a.requireAdmin(http.HandlerFunc(a.handleStartArtistImageBackfill)))
	mux.Handle("POST /admin/matches/images/runs/{id}/pause", a.requireAdmin(http.HandlerFunc(a.handlePauseArtistImageBackfill)))
	mux.Handle("POST /admin/matches/images/runs/{id}/resume", a.requireAdmin(http.HandlerFunc(a.handleResumeArtistImageBackfill)))
	mux.Handle("POST /admin/matches/images/runs/{id}/cancel", a.requireAdmin(http.HandlerFunc(a.handleCancelArtistImageBackfill)))
	mux.Handle("GET /admin/matches/images/runs/active.json", a.requireAdmin(http.HandlerFunc(a.handleActiveArtistImageBackfill)))
	mux.Handle("GET /admin/matches/images/runs/{id}/items.json", a.requireAdminJSON(http.HandlerFunc(a.handleArtistImageRunItems)))
	mux.Handle("GET /admin/matches/images/candidates.json", a.requireAdminJSON(http.HandlerFunc(a.handleListArtistImageCandidates)))
	mux.Handle("GET /admin/matches/images/candidates/{id}/preview", a.requireAdmin(http.HandlerFunc(a.handleArtistImageCandidatePreview)))
	mux.Handle("POST /admin/matches/images/candidates/{id}/approve", a.requireAdmin(http.HandlerFunc(a.handleApproveArtistImageCandidate)))
	mux.Handle("POST /admin/matches/images/candidates/{id}/reject", a.requireAdmin(http.HandlerFunc(a.handleRejectArtistImageCandidate)))
	mux.Handle("POST /admin/matches/images/candidates/{id}/keep", a.requireAdmin(http.HandlerFunc(a.handleKeepArtistImageCandidate)))
	mux.Handle("POST /admin/matches/images/candidates/{id}/clear", a.requireAdmin(http.HandlerFunc(a.handleClearArtistImageCandidate)))
	mux.Handle("POST /admin/matches/images/candidates/{id}/search", a.requireAdmin(http.HandlerFunc(a.handleSearchForAuditCandidate)))
	mux.Handle("POST /admin/matches/images/candidates/batch-keep", a.requireAdmin(http.HandlerFunc(a.handleBatchKeepArtistImageCandidates)))
	mux.Handle("POST /admin/matches/images/candidates/batch-clear", a.requireAdmin(http.HandlerFunc(a.handleBatchClearArtistImageCandidates)))
	mux.Handle("GET /admin/matches/images/auto-queue.json", a.requireAdminJSON(http.HandlerFunc(a.handleArtistImageAutoQueueStatus)))
	mux.Handle("GET /admin/matches/images/auto-queue/items.json", a.requireAdminJSON(http.HandlerFunc(a.handleListImageAutoQueueItems)))
	mux.Handle("POST /admin/matches/images/auto-queue/{artistId}/retry", a.requireAdminJSON(http.HandlerFunc(a.handleRetryImageAutoQueueItem)))
	mux.Handle("POST /admin/matches/images/auto-queue/{artistId}/dismiss", a.requireAdminJSON(http.HandlerFunc(a.handleDismissImageAutoQueueItem)))
	mux.Handle("POST /admin/matches/images/auto-queue/retry-failed", a.requireAdminJSON(http.HandlerFunc(a.handleRetryFailedImageAutoQueueBatch)))
	mux.Handle("POST /admin/matches/images/auto-queue/clear-failed", a.requireAdminJSON(http.HandlerFunc(a.handleClearFailedImageAutoQueueBatch)))
	mux.Handle("GET /admin/matches/images/search-queue.json", a.requireAdminJSON(http.HandlerFunc(a.handleArtistImageSearchQueueStatus)))
	mux.Handle("POST /admin/matches/images/search-queue/enqueue", a.requireAdminJSON(http.HandlerFunc(a.handleEnqueueArtistImageSearchQueue)))
	mux.Handle("POST /admin/matches/images/search-queue/remove", a.requireAdminJSON(http.HandlerFunc(a.handleRemoveArtistImageSearchQueue)))
	mux.Handle("POST /admin/matches/images/search-queue/stop", a.requireAdminJSON(http.HandlerFunc(a.handleStopArtistImageSearchQueue)))
	mux.Handle("POST /admin/matches/images/search-queue/dismiss", a.requireAdminJSON(http.HandlerFunc(a.handleDismissArtistImageSearchQueue)))
	mux.Handle("POST /admin/matches/images/audit-actions/{id}/revert", a.requireAdmin(http.HandlerFunc(a.handleRevertArtistImageAuditAction)))
	mux.Handle("POST /admin/artists/{id}/image/web-search", a.requireAdminJSON(http.HandlerFunc(a.handleSearchArtistImageCandidate)))
	mux.Handle("GET /admin/artists/{id}/image/web-search/candidates/{token}/preview", a.requireAdmin(http.HandlerFunc(a.handleManualArtistImageCandidatePreview)))
	mux.Handle("POST /admin/artists/{id}/image/web-search/candidates/{token}/adopt", a.requireAdmin(http.HandlerFunc(a.handleAdoptManualArtistImageCandidate)))
	mux.Handle("GET /admin/settings/artist-images.json", a.requireAdminJSON(http.HandlerFunc(a.handleGetArtistImageSettings)))
	mux.Handle("POST /admin/settings/artist-images", a.requireAdmin(http.HandlerFunc(a.handleSaveArtistImageSettings)))
	mux.Handle("POST /admin/matches/biographies/backfill", a.requireAdmin(http.HandlerFunc(a.handleStartArtistBiographyBackfill)))
	mux.Handle("POST /admin/matches/biographies/runs/{id}/pause", a.requireAdmin(http.HandlerFunc(a.handlePauseArtistBiographyBackfill)))
	mux.Handle("POST /admin/matches/biographies/runs/{id}/resume", a.requireAdmin(http.HandlerFunc(a.handleResumeArtistBiographyBackfill)))
	mux.Handle("POST /admin/matches/biographies/runs/{id}/cancel", a.requireAdmin(http.HandlerFunc(a.handleCancelArtistBiographyBackfill)))
	mux.Handle("GET /admin/matches/biographies/runs/active.json", a.requireAdmin(http.HandlerFunc(a.handleActiveArtistBiographyBackfill)))
	mux.Handle("GET /admin/matches/biographies/runs/{id}/items.json", a.requireAdminJSON(http.HandlerFunc(a.handleArtistBioRunItems)))
	mux.Handle("GET /admin/matches/biographies/auto-queue.json", a.requireAdminJSON(http.HandlerFunc(a.handleArtistBiographyAutoQueueStatus)))
	mux.Handle("GET /admin/matches/biographies/auto-queue/items.json", a.requireAdminJSON(http.HandlerFunc(a.handleListBioAutoQueueItems)))
	mux.Handle("POST /admin/matches/biographies/auto-queue/{artistId}/retry", a.requireAdminJSON(http.HandlerFunc(a.handleRetryBioAutoQueueItem)))
	mux.Handle("POST /admin/matches/biographies/auto-queue/{artistId}/dismiss", a.requireAdminJSON(http.HandlerFunc(a.handleDismissBioAutoQueueItem)))
	mux.Handle("POST /admin/matches/biographies/auto-queue/retry-failed", a.requireAdminJSON(http.HandlerFunc(a.handleRetryFailedBioAutoQueueBatch)))
	mux.Handle("POST /admin/matches/biographies/auto-queue/clear-failed", a.requireAdminJSON(http.HandlerFunc(a.handleClearFailedBioAutoQueueBatch)))

	mux.Handle("GET /admin/review", a.requireAdmin(http.HandlerFunc(a.handleReviewHub)))
	mux.Handle("GET /admin/review/tasks/active.json", a.requireAdminJSON(http.HandlerFunc(a.handleReviewHubActiveTasks)))
	mux.Handle("GET /admin/matches", a.requireAdmin(http.HandlerFunc(a.handleMatchReview)))
	mux.Handle("GET /admin/work-review", a.requireAdmin(http.HandlerFunc(a.handleAdminWorkReview)))
	mux.Handle("POST /admin/work-review/batch", a.requireAdmin(http.HandlerFunc(a.handleAdminWorkReviewBatch)))
	mux.Handle("GET /admin/enrichment", a.requireAdmin(http.HandlerFunc(a.handleAdminEnrichment)))
	mux.Handle("POST /admin/enrichment/run", a.requireAdmin(http.HandlerFunc(a.handleAdminStartEnrichment)))
	mux.Handle("POST /admin/enrichment/runs/{id}/cancel", a.requireAdmin(http.HandlerFunc(a.handleAdminCancelEnrichment)))
	mux.Handle("POST /admin/enrichment/runs/{id}/pause", a.requireAdmin(http.HandlerFunc(a.handlePauseEnrichmentRun)))
	mux.Handle("POST /admin/enrichment/runs/{id}/resume", a.requireAdmin(http.HandlerFunc(a.handleResumeEnrichmentRun)))
	mux.Handle("GET /admin/enrichment/runs/active.json", a.requireAdmin(http.HandlerFunc(a.handleActiveEnrichmentRun)))
	mux.Handle("GET /admin/enrichment/runs", a.requireAdmin(http.HandlerFunc(a.handleEnrichmentRunList)))
	mux.Handle("GET /admin/enrichment/runs/{id}", a.requireAdmin(http.HandlerFunc(a.handleEnrichmentRunDetail)))
	mux.Handle("GET /admin/enrichment/runs/{id}/items.json", a.requireAdminJSON(http.HandlerFunc(a.handleEnrichmentRunItems)))

	mux.Handle("POST /admin/enrichment/posters/backfill", a.requireAdmin(http.HandlerFunc(a.handleWorkPosterBackfill)))
	mux.Handle("GET /admin/enrichment/posters/status.json", a.requireAdminJSON(http.HandlerFunc(a.handleWorkPosterStatus)))
	mux.Handle("GET /admin/enrichment/posters/failures.json", a.requireAdminJSON(http.HandlerFunc(a.handleWorkPosterFailures)))
	mux.Handle("POST /admin/enrichment/posters/{workId}/retry", a.requireAdminJSON(http.HandlerFunc(a.handleRetryWorkPoster)))
	mux.Handle("POST /admin/enrichment/albums/{albumId}/subjects/{candidateId}/accept", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminAlbumSubjectDecision(w, r, true) })))
	mux.Handle("POST /admin/enrichment/albums/{albumId}/subjects/{candidateId}/reject", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminAlbumSubjectDecision(w, r, false) })))
	mux.Handle("POST /admin/enrichment/albums/{albumId}/subjects/search", a.requireAdmin(http.HandlerFunc(a.handleAdminAlbumSubjectSearch)))
	mux.Handle("POST /admin/enrichment/tracks/{trackId}/subjects/{candidateId}/accept", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminTrackSubjectDecision(w, r, true) })))
	mux.Handle("POST /admin/enrichment/tracks/{trackId}/subjects/{candidateId}/reject", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminTrackSubjectDecision(w, r, false) })))
	mux.Handle("POST /admin/enrichment/works/{workId}/candidates/{candidateId}/accept", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminWorkCandidateDecision(w, r, "confirmed") })))
	mux.Handle("POST /admin/enrichment/works/{workId}/candidates/reject-all", a.requireAdmin(http.HandlerFunc(a.handleAdminWorkCandidatesRejectAll)))
	mux.Handle("POST /admin/enrichment/works/{workId}/candidates/{candidateId}/reject", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminWorkCandidateDecision(w, r, "rejected") })))
	mux.Handle("POST /admin/enrichment/artists/{artistId}/relations/{candidateId}/accept", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminArtistRelationDecision(w, r, "confirmed") })))
	mux.Handle("POST /admin/enrichment/artists/{artistId}/relations/{candidateId}/reject", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminArtistRelationDecision(w, r, "rejected") })))
	mux.Handle("GET /admin/merges", a.requireAdmin(http.HandlerFunc(a.handleMergeHistory)))
	mux.Handle("POST /admin/merges/{id}/rollback", a.requireAdmin(http.HandlerFunc(a.handleRollbackMerge)))
	mux.Handle("GET /admin/works", a.requireAdmin(http.HandlerFunc(a.handleWorksPage)))
	mux.Handle("POST /admin/works", a.requireAdmin(http.HandlerFunc(a.handleCreateWork)))
	mux.Handle("POST /admin/works/bangumi", a.requireAdmin(http.HandlerFunc(a.handleCreateWorkFromBangumi)))
	mux.Handle("GET /admin/works/{id}", a.requireAdmin(http.HandlerFunc(a.handleWorkPage)))
	mux.Handle("GET /admin/works/{id}/poster", a.requireAdmin(http.HandlerFunc(a.handleWorkPoster)))
	mux.Handle("POST /admin/works/{id}", a.requireAdmin(http.HandlerFunc(a.handleUpdateWork)))
	mux.Handle("POST /admin/works/{id}/bangumi", a.requireAdmin(http.HandlerFunc(a.handleManualWorkBangumi)))
	mux.Handle("POST /admin/works/{id}/delete", a.requireAdmin(http.HandlerFunc(a.handleDeleteWork)))
	mux.Handle("POST /admin/works/{id}/albums", a.requireAdmin(http.HandlerFunc(a.handleAddWorkAlbum)))
	mux.Handle("POST /admin/works/{id}/albums/{albumId}/remove", a.requireAdmin(http.HandlerFunc(a.handleRemoveWorkAlbum)))
	mux.Handle("POST /admin/works/refresh", a.requireAdmin(http.HandlerFunc(a.handleRefreshWorks)))
	mux.Handle("POST /admin/works/{id}/tracks", a.requireAdmin(http.HandlerFunc(a.handleAddWorkTrack)))
	mux.Handle("POST /admin/works/{id}/tracks/{trackId}/remove", a.requireAdmin(http.HandlerFunc(a.handleRemoveWorkTrack)))
	mux.Handle("POST /admin/works/{id}/series", a.requireAdmin(http.HandlerFunc(a.handleAddWorkSeries)))
	mux.Handle("POST /admin/works/{id}/series/detach", a.requireAdmin(http.HandlerFunc(a.handleDetachWorkSeries)))
	mux.Handle("POST /admin/series/{id}/rename", a.requireAdmin(http.HandlerFunc(a.handleRenameWorkSeries)))
	mux.Handle("POST /admin/series/{id}/dissolve", a.requireAdmin(http.HandlerFunc(a.handleDissolveWorkSeries)))
	mux.Handle("GET /admin/series", a.requireAdmin(http.HandlerFunc(a.handleAdminSeriesList)))
	mux.Handle("POST /admin/series", a.requireAdmin(http.HandlerFunc(a.handleAdminSeriesCreate)))
	mux.Handle("GET /admin/series/{id}", a.requireAdmin(http.HandlerFunc(a.handleAdminSeriesDetail)))
	mux.Handle("POST /admin/series/{id}/members", a.requireAdmin(http.HandlerFunc(a.handleAdminSeriesAddMember)))
	mux.Handle("POST /admin/series/{id}/members/{workId}/remove", a.requireAdmin(http.HandlerFunc(a.handleAdminSeriesRemoveMember)))
	mux.Handle("POST /admin/series/{id}/merge", a.requireAdmin(http.HandlerFunc(a.handleAdminSeriesMerge)))
	mux.Handle("POST /admin/work-review/series-suggestions/{id}/accept", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminSeriesSuggestionDecision(w, r, true) })))
	mux.Handle("POST /admin/work-review/series-suggestions/{id}/reject", a.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.handleAdminSeriesSuggestionDecision(w, r, false) })))
	mux.Handle("GET /admin/albums", a.requireAdmin(http.HandlerFunc(a.handleAlbumsPage)))
	mux.Handle("POST /admin/albums/merge", a.requireAdmin(http.HandlerFunc(a.handleMergeAlbums)))
	mux.Handle("POST /admin/albums/delete", a.requireAdmin(http.HandlerFunc(a.handleDeleteAlbums)))
	mux.Handle("GET /admin/albums/{id}", a.requireAdmin(http.HandlerFunc(a.handleAlbumPage)))
	mux.Handle("POST /admin/albums/{id}", a.requireAdmin(http.HandlerFunc(a.handleUpdateAlbum)))
	mux.Handle("POST /admin/albums/{id}/works", a.requireAdmin(http.HandlerFunc(a.handleAddAlbumWork)))
	mux.Handle("POST /admin/albums/{id}/artwork", a.requireAdmin(http.HandlerFunc(a.handleUploadAlbumArtwork)))
	mux.Handle("POST /admin/albums/{id}/artwork/reset", a.requireAdmin(http.HandlerFunc(a.handleResetAlbumArtwork)))
	mux.Handle("POST /admin/albums/{id}/works/{workId}/remove", a.requireAdmin(http.HandlerFunc(a.handleRemoveAlbumWork)))
	mux.Handle("GET /admin/tracks", a.requireAdmin(http.HandlerFunc(a.handleTracksPage)))
	mux.Handle("POST /admin/tracks/delete", a.requireAdmin(http.HandlerFunc(a.handleDeleteTracks)))
	mux.Handle("POST /admin/tracks/{id}", a.requireAdmin(http.HandlerFunc(a.handleUpdateTrack)))
	mux.Handle("GET /admin/favorites", a.requireAdmin(http.HandlerFunc(a.handleAdminFavorites)))
	mux.Handle("POST /admin/favorites/albums/{id}", a.requireAdmin(http.HandlerFunc(a.handleAdminAlbumFavorite)))
	mux.Handle("POST /admin/favorites/tracks/{id}", a.requireAdmin(http.HandlerFunc(a.handleAdminTrackFavorite)))
	mux.Handle("POST /admin/favorites/artists/{id}", a.requireAdmin(http.HandlerFunc(a.handleAdminArtistFavorite)))
	mux.Handle("GET /admin/playlists", a.requireAdmin(http.HandlerFunc(a.handleAdminPlaylists)))
	mux.Handle("POST /admin/playlists", a.requireAdmin(http.HandlerFunc(a.handleAdminCreatePlaylist)))
	mux.Handle("GET /admin/playlists/{id}", a.requireAdmin(http.HandlerFunc(a.handleAdminPlaylist)))
	mux.Handle("POST /admin/playlists/{id}", a.requireAdmin(http.HandlerFunc(a.handleAdminUpdatePlaylist)))
	mux.Handle("POST /admin/playlists/{id}/delete", a.requireAdmin(http.HandlerFunc(a.handleAdminDeletePlaylist)))
	mux.Handle("POST /admin/playlists/{id}/tracks", a.requireAdmin(http.HandlerFunc(a.handleAdminAddPlaylistTrack)))
	mux.Handle("POST /admin/playlists/{id}/tracks/{track}/remove", a.requireAdmin(http.HandlerFunc(a.handleAdminRemovePlaylistTrack)))
	mux.Handle("POST /admin/playlists/{id}/tracks/{track}/move", a.requireAdmin(http.HandlerFunc(a.handleAdminMovePlaylistTrack)))
	mux.Handle("GET /admin/playback", a.requireAdmin(http.HandlerFunc(a.handleAdminPlayback)))
	mux.Handle("POST /admin/playback/clear", a.requireAdmin(http.HandlerFunc(a.handleAdminClearPlayback)))
	// Browsers probe /favicon.ico on their own (e.g. for media or JSON opened
	// directly), so the root path serves the same embedded icon.
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		a.assets.serveNamed(w, r, "favicon.ico", "public, max-age=86400")
	})
	mux.HandleFunc("GET /favicon.svg", func(w http.ResponseWriter, r *http.Request) {
		a.assets.serveNamed(w, r, "favicon.svg", "public, max-age=86400")
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/home", http.StatusSeeOther)
	})

	// The /api/v1 subtree goes through apiFallback so OPTIONS preflights
	// reach the CORS logic (ServeMux method patterns would otherwise answer
	// a bare 405 before any middleware runs). The fallback forwards every
	// non-OPTIONS request that matches a registered route to the main mux,
	// so all routing and auth behavior for known endpoints is unchanged.
	root := http.NewServeMux()
	root.Handle("/api/v1/", a.apiFallback(mux))
	// A bare /api/v1 (no trailing slash) keeps the pre-P1 behavior: a plain
	// 404, not the subtree redirect ServeMux would otherwise synthesize.
	root.Handle("/api/v1", http.HandlerFunc(http.NotFound))
	root.Handle("/", mux)

	return a.recoverPanic(a.securityHeaders(a.logRequests(a.invalidateStatsOnWrite(a.gzipResponse(root)))))
}

func (a *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	response := a.health(r)
	statusCode := http.StatusOK
	if response.Status != "ok" {
		statusCode = http.StatusServiceUnavailable
	}
	writeJSON(w, statusCode, response)
}

func (a *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	stats, err := a.cachedStatistics(r.Context(), "")
	if err != nil {
		a.logger.Error("query status statistics", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "statistics_unavailable", "Statistics are currently unavailable.")
		return
	}
	writeJSON(w, http.StatusOK, statusResponse{healthResponse: a.health(r), Statistics: stats})
}

func (a *App) health(r *http.Request) healthResponse {
	databaseStatus := "ok"
	status := "ok"
	if err := a.store.Ping(r.Context()); err != nil {
		databaseStatus = "unavailable"
		status = "degraded"
	}
	return healthResponse{
		Status:        status,
		Version:       a.version,
		Time:          time.Now().UTC().Format(time.RFC3339),
		UptimeSeconds: int64(time.Since(a.startedAt).Seconds()),
		Database:      databaseStatus,
	}
}

func (a *App) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	next := loginNext(r.URL.Query().Get("next"))
	if _, ok := a.sessions.get(r); ok {
		http.Redirect(w, r, afterLoginPath(next), http.StatusSeeOther)
		return
	}
	// Only fixed messages keyed by a short code are shown, so the query
	// string cannot inject arbitrary text into the login page.
	a.render(w, http.StatusOK, "login.html", loginPageData{Error: loginNotices[r.URL.Query().Get("notice")], Next: next})
}

// loginNotices are the 303 redirect notices of handleLogin.
var loginNotices = map[string]string{
	"busy":        "系统繁忙，请稍后重试。",
	"retry":       "登录状态已变更，请重试。",
	"mfa_expired": "两步验证已超时或尝试次数过多，请重新登录。",
	"locked":      "失败次数过多，当前地址已被临时封禁，请稍后再试。",
}

// loginUsernameLogID identifies a submitted username in logs without
// recording the (possibly mistyped password-like) raw value.
func loginUsernameLogID(username string) string {
	return sessionTokenHash(username)[:12]
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.render(w, http.StatusBadRequest, "login.html", loginPageData{Error: "无法读取登录信息。"})
		return
	}

	next := loginNext(r.FormValue("next"))
	username := r.FormValue("username")
	a.loginLimiter.warnUntrustedForwarder(r, a.logger)
	if locked, remaining := a.loginLimiter.lockedFor(r, username); locked {
		a.logger.Warn("login attempt while locked out", "usernameHash", loginUsernameLogID(username), "remoteAddr", r.RemoteAddr)
		a.render(w, http.StatusTooManyRequests, "login.html", loginPageData{Error: fmt.Sprintf("失败次数过多,请 %s后再试。", humanDuration(remaining)), Next: next})
		return
	}

	// Order matters: read the session generation BEFORE the credentials.
	// A username/password change publishes the new credentials before it
	// bumps the generation, so a login that authenticates against the old
	// credentials always holds the old generation and createAt refuses it.
	generation := a.sessions.currentGeneration()
	creds := a.currentCredentials()
	if a.afterLoginCredentialsRead != nil {
		a.afterLoginCredentialsRead()
	}
	usernameOK := secureEqual(username, creds.username)
	// The password is always checked, even for a wrong username, so the
	// response time does not reveal whether the username exists.
	passwordOK, err := a.checkAdminPassword(r, creds, r.FormValue("password"))
	if errors.Is(err, errPasswordBusy) {
		http.Redirect(w, r, loginPath(next, "busy"), http.StatusSeeOther)
		return
	}
	if err != nil {
		a.logger.Error("verify admin password", "error", err)
		a.render(w, http.StatusServiceUnavailable, "login.html", loginPageData{Error: "暂时无法验证登录信息,请稍后再试。", Next: next})
		return
	}
	if !usernameOK || !passwordOK {
		a.loginLimiter.recordFailureFor(r, username)
		time.Sleep(loginFailureDelay)
		a.render(w, http.StatusUnauthorized, "login.html", loginPageData{Error: "用户名或密码不正确。", Next: next})
		return
	}
	if creds.totpEnabled() {
		// The limiter is cleared only after the code step succeeds, so a
		// known password cannot be used to reset it while guessing codes.
		a.startTOTPChallenge(w, r, creds, generation, next)
		return
	}
	a.loginLimiter.recordSuccessFor(r, username)
	a.finishLogin(w, r, creds.username, generation, next)
}

// finishLogin creates the admin session for a fully authenticated login.
func (a *App) finishLogin(w http.ResponseWriter, r *http.Request, username string, generation uint64, next string) {
	if _, err := a.sessions.createAt(w, username, generation); err != nil {
		if errors.Is(err, errSessionsRevoked) {
			http.Redirect(w, r, loginPath(next, "retry"), http.StatusSeeOther)
			return
		}
		a.logger.Error("create admin session", "error", err)
		a.render(w, http.StatusInternalServerError, "login.html", loginPageData{Error: "暂时无法创建登录会话。", Next: next})
		return
	}
	http.Redirect(w, r, afterLoginPath(next), http.StatusSeeOther)
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	session, ok := a.sessions.get(r)
	if !ok || !secureEqual(r.FormValue("csrfToken"), session.CSRFToken) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if err := a.sessions.delete(w, r); err != nil {
		a.logger.Error("delete admin session", "error", err)
		http.Error(w, "logout unavailable", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

func (a *App) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if a.shouldRedirectToSetup(r.Context()) {
		http.Redirect(w, r, setupWizardPath, http.StatusSeeOther)
		return
	}
	session, _ := a.sessions.get(r)
	scan := latestScan(a.store, r)
	stats, err := a.cachedStatistics(r.Context(), latestAnyScanKey(a.store, r.Context(), scan))
	if err != nil {
		a.logger.Error("query dashboard statistics", "error", err)
		http.Error(w, "dashboard unavailable", http.StatusInternalServerError)
		return
	}

	var latestFinishedScan *storage.ScanJob
	scanDiagKey := ""
	scanIsMountProtected := false
	if finished, ok := latestFinishedRegularScan(a.store, r.Context()); ok {
		cp := finished
		latestFinishedScan = &cp
		if finished.ID > 0 && (finished.Status == "failed" || finished.FailedFiles > 0 || finished.RecordedErrorCount > 0) {
			scanDiagKey = fmt.Sprintf("scan:%d", finished.ID)
		}
		scanIsMountProtected = finished.Status == "failed" && isMountProtectedScanError(finished.ErrorMessage)
	}

	var recentScanJobs []scanJobHistoryItem
	if page, histErr := a.store.ListRecentScanJobs(r.Context(), 10, 0); histErr == nil {
		recentScanJobs = make([]scanJobHistoryItem, 0, len(page.Items))
		for _, j := range page.Items {
			recentScanJobs = append(recentScanJobs, scanJobHistoryItemFrom(j))
		}
	} else {
		a.logger.Warn("query recent scan jobs", "error", histErr)
	}

	identity, identityErr := a.store.ReleaseGroupRebuildState(r.Context())
	if identityErr != nil {
		http.Error(w, "identity unavailable", 500)
		return
	}
	var identityFailures []storage.ScanFailure
	if identity.Error != "" && identity.Status != "rebuilding" {
		if identityFailures, identityErr = a.store.ReleaseGroupRebuildFailures(r.Context(), 100); identityErr != nil {
			a.logger.Warn("query identity rebuild failures", "error", identityErr)
		}
	}
	var backupStatus *storage.BackupStatus
	if a.backups != nil {
		status := a.backups.Status()
		backupStatus = &status
	}
	bans := a.loginLimiter.activeBans(time.Now())
	envAllow, pageAllow := a.loginLimiter.allowlists()
	a.render(w, http.StatusOK, "dashboard.html", dashboardPageData{
		BackupStatus:         backupStatus,
		TOTPEnabled:          a.currentCredentials().totpEnabled(),
		BannedCount:          len(bans),
		AllowlistCount:       len(envAllow) + len(pageAllow),
		Identity:             identity,
		ReleaseGroupRebuild:  identity,
		IdentityFailures:     identityFailures,
		Chrome:               a.chromeFor(r.Context(), session, "console"),
		Version:              a.version,
		Uptime:               time.Since(a.startedAt).Round(time.Second).String(),
		DatabaseStatus:       "正常",
		LibraryName:          a.config.LibraryName,
		MusicDirectory:       a.config.MusicDirectory,
		Statistics:           stats,
		Scan:                 scan,
		LatestFinishedScan:   latestFinishedScan,
		ScanIsMountProtected: scanIsMountProtected,
		ScanDiagKey:          scanDiagKey,
		RecentScanJobs:       recentScanJobs,
		LibraryWatch:         a.libraryWatchView(r.Context()),
		PurgeMissing:         a.purgeMissingView(r.Context()),
		AlbumRules:           a.albumRulesSummary(r.Context()),
		AudioAnalysis:        a.dashboardAudioAnalysisView(r.Context()),
		Loudness:             a.dashboardLoudnessView(r.Context()),
		AITagging:            a.dashboardAITaggingView(r.Context()),
		DailyMixes:           a.dashboardDailyMixSummary(r.Context()),
		Translation:          a.dashboardLyricsTranslationSummary(r.Context()),
		OnlineLyrics:         a.dashboardOnlineLyricsSummary(r.Context()),
		SetupWizard:          a.dashboardSetupView(r.Context()),
		Notice:               r.URL.Query().Get("notice"),
	})
}

func (a *App) requireAPIOrAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, X-CSRF-Token")
		// No OPTIONS branch here: apiFallback intercepts every /api/v1
		// preflight before the route-specific middleware runs.
		// A valid Bearer API token is a self-contained, non-ambient
		// credential: it bypasses the session CSRF check entirely and must
		// be honoured even when a browser session cookie rides along.
		if scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
			if a.currentCredentials().apiTokenMatches(token) {
				next.ServeHTTP(w, r)
				return
			}
			// An invalid Bearer attempt must not fall through to ambient
			// session auth; otherwise a cross-site page could attach a forged
			// Authorization header and still ride the victim's session.
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", "A valid API token is required.")
			return
		}
		if session, ok := a.sessions.get(r); ok {
			// Browser session writes are cross-site forgeable, so state
			// changing requests must prove they came from the admin UI by
			// echoing the per-session token from <meta name="csrf-token">.
			// Bearer-token clients are unaffected: the token itself is the
			// credential and is never ambient.
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
			default:
				if !secureEqual(r.Header.Get("X-CSRF-Token"), session.CSRFToken) {
					writeAPIError(w, http.StatusForbidden, "csrf_invalid", "A valid X-CSRF-Token header is required for session-authenticated writes.")
					return
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		a.requireAPIToken(next).ServeHTTP(w, r)
	})
}

// requirePlaybackReport guards the playback reporting endpoints (timeline and
// scrobble). Besides the API token and the admin session it accepts the media
// token — as a Bearer header or a mediaToken/token query parameter — so
// players that only hold the media token (the one embedded in their stream
// URLs) can still record plays. The media token grants nothing else here:
// these endpoints only update play statistics and the Last.fm outbox.
func (a *App) requirePlaybackReport(next http.Handler) http.Handler {
	apiOrAdmin := a.requireAPIOrAdmin(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		creds := a.currentCredentials()
		mediaOK := false
		if scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
			mediaOK = token != "" && !creds.apiTokenMatches(token) && creds.mediaTokenMatches(token)
		} else if r.Header.Get("Authorization") == "" {
			tokenQuery := r.URL.Query().Get("mediaToken")
			if tokenQuery == "" {
				tokenQuery = r.URL.Query().Get("token")
			}
			mediaOK = tokenQuery != "" && creds.mediaTokenMatches(tokenQuery)
		}
		if mediaOK {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, X-CSRF-Token")
			next.ServeHTTP(w, r)
			return
		}
		apiOrAdmin.ServeHTTP(w, r)
	})
}

func (a *App) requireMediaAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Range, Content-Type, Accept")
		w.Header().Set("Access-Control-Expose-Headers", "Content-Range, Content-Length, Accept-Ranges")
		// No OPTIONS branch here either: apiFallback answers preflights.
		// The media token is checked once, when the request starts: rotating
		// it from the admin page rejects new requests immediately but does
		// not cut off a stream that is already being served.
		if _, ok := a.sessions.get(r); ok {
			next.ServeHTTP(w, r)
			return
		}
		tokenQuery := r.URL.Query().Get("mediaToken")
		if tokenQuery == "" {
			tokenQuery = r.URL.Query().Get("token")
		}
		// Only the dedicated media token is accepted here. The full-access
		// API token must never be usable on media endpoints: media URLs are
		// routinely shared and leak into browser history, proxy logs and
		// Referer headers.
		creds := a.currentCredentials()
		if tokenQuery != "" && creds.mediaTokenMatches(tokenQuery) {
			next.ServeHTTP(w, r)
			return
		}
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if ok && strings.EqualFold(scheme, "Bearer") && token != "" && creds.mediaTokenMatches(token) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "A valid media token is required.")
	})
}

func (a *App) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := a.sessions.get(r); !ok {
			// A page request (address bar, bookmark, PJAX fetch) comes back
			// to the same page after logging in; JSON polls and form posts
			// just land on the login page.
			target := "/admin/login"
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.Contains(r.Header.Get("Accept"), "text/html") {
				target = loginPath(r.URL.RequestURI(), "")
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireAdminJSON is requireAdmin for fetch()-consumed admin endpoints: an
// unauthenticated request gets a 401 JSON error instead of a login redirect
// (which fetch would otherwise follow into an HTML page).
func (a *App) requireAdminJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := a.sessions.get(r); !ok {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", "Admin session required.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) requireAPIToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || !a.currentCredentials().apiTokenMatches(token) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", "A valid API token is required.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// apiFallback owns the /api/v1 subtree's edge cases:
//   - OPTIONS preflights get the union of the CORS allow-lists the API and
//     media middlewares use (they carry no credentials and must succeed so
//     browsers will send the real request).
//   - A request whose path and method both match a registered route is
//     forwarded to the main mux unchanged.
//   - A path that exists under other methods gets a JSON 405 with an Allow
//     header, mirroring what ServeMux itself would have produced.
//   - Anything else is an unknown path: it passes through the standard auth
//     middleware and ends at a JSON 404.
func (a *App) apiFallback(apiMux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Range, X-CSRF-Token")
			w.Header().Set("Access-Control-Expose-Headers", "Content-Range, Content-Length, Accept-Ranges")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if _, pattern := apiMux.Handler(r); pattern != "" {
			apiMux.ServeHTTP(w, r)
			return
		}
		allowed := []string{}
		hasGet := false
		for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			probe := r.Clone(r.Context())
			probe.Method = method
			if _, pattern := apiMux.Handler(probe); pattern != "" {
				allowed = append(allowed, method)
				if method == "GET" {
					hasGet = true
				}
			}
		}
		if len(allowed) > 0 {
			if hasGet {
				allowed = append(allowed, "HEAD")
			}
			allowed = append(allowed, "OPTIONS")
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			w.Header().Set("Access-Control-Allow-Origin", "*")
			writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "The requested method is not allowed for this resource.")
			return
		}
		a.requireAPIOrAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeAPIError(w, http.StatusNotFound, "not_found", "The requested API resource does not exist.")
		})).ServeHTTP(w, r)
	})
}

var renderBufferPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// render executes the template into a pooled buffer first. A template error
// then produces a clean 500 instead of a half-written page after the status
// line has already been committed.
func (a *App) render(w http.ResponseWriter, status int, name string, data any) {
	buffer := renderBufferPool.Get().(*bytes.Buffer)
	buffer.Reset()
	defer putRenderBuffer(buffer)
	if err := a.templates.ExecuteTemplate(buffer, name, data); err != nil {
		a.logger.Error("render admin template", "template", name, "error", err)
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Admin pages carry per-session data (CSRF token, one-shot security
	// flashes): never let the browser or a proxy keep a copy. no-store also
	// keeps these pages out of the back/forward cache.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buffer.WriteTo(w)
}

// putRenderBuffer returns a buffer to the pool unless it grew beyond 256KB;
// retaining oversized buffers would pin memory after a one-off large page.
func putRenderBuffer(buffer *bytes.Buffer) {
	if !poolableRenderBuffer(buffer) {
		return
	}
	renderBufferPool.Put(buffer)
}

// maxPooledRenderBuffer caps the capacity of buffers kept in renderBufferPool.
const maxPooledRenderBuffer = 256 * 1024

func poolableRenderBuffer(buffer *bytes.Buffer) bool {
	return buffer.Cap() <= maxPooledRenderBuffer
}

func (a *App) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		next.ServeHTTP(w, r)
		fields := []any{
			"method", r.Method,
			"path", r.URL.Path,
			"durationMs", time.Since(started).Milliseconds(),
		}
		if quietAccessLogPath(r.URL.Path) || r.Method == http.MethodGet && r.URL.Path == "/admin/login" {
			a.logger.Debug("http request", fields...)
			return
		}
		a.logger.Info("http request", fields...)
	})
}

// quietAccessLogPath keeps high-frequency asset, artwork and polling
// requests out of the Info log so real events stay visible.
func quietAccessLogPath(path string) bool {
	if strings.HasPrefix(path, "/admin/assets/") || strings.HasPrefix(path, "/api/v1/artwork/") || path == "/admin/status" || path == "/api/v1/health" || path == "/api/v1/playback/events" || path == "/admin/review/tasks/active.json" || path == "/admin/matches/runs/active.json" || path == "/admin/matches/images/runs/active.json" || path == "/admin/matches/images/search-queue.json" || path == "/admin/matches/images/auto-queue.json" || path == "/admin/matches/biographies/runs/active.json" || path == "/admin/matches/biographies/auto-queue.json" || path == "/admin/matches/auto-queues/status.json" || path == "/admin/enrichment/runs/active.json" || path == "/admin/ai-review/runs/active.json" {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/playlists/") && strings.HasSuffix(path, "/artwork") {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/artists/") && strings.HasSuffix(path, "/image") {
		return true
	}
	return false
}

func (a *App) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' data: blob:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func panicAsError(value any) error { err, _ := value.(error); return err }
func (a *App) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				if errors.Is(panicAsError(recovered), http.ErrAbortHandler) {
					panic(http.ErrAbortHandler)
				}
				a.logger.Error("panic recovered", "panic", recovered, "stack", string(debug.Stack()))
				writeAPIError(w, http.StatusInternalServerError, "internal_error", "An internal error occurred.")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func secureEqual(left, right string) bool {
	leftHash := sha256.Sum256([]byte(left))
	rightHash := sha256.Sum256([]byte(right))
	return subtle.ConstantTimeCompare(leftHash[:], rightHash[:]) == 1
}

// thumbURL appends a thumbnail size parameter to an artwork or artist
// image URL. Empty URLs stay empty so template {{if}} guards keep working.
func thumbURL(rawURL string, size int) string {
	if rawURL == "" {
		return ""
	}
	separator := "?"
	if strings.Contains(rawURL, "?") {
		separator = "&"
	}
	return rawURL + separator + "size=" + strconv.Itoa(size)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}

func (a *App) SetDiscovery(s *discovery.Service)                { a.discovery = s }
func (a *App) SetDailyDiscovery(s *dailydiscovery.Service)      { a.dailyDiscovery = s }
func (a *App) SetDailyDiscoveryAllowLocal(allow bool)           { a.dailyAllowLocal = allow }
func (a *App) validCSRFHeader(r *http.Request) bool {
	session, ok := a.sessions.get(r)
	return ok && secureEqual(r.Header.Get("X-CSRF-Token"), session.CSRFToken)
}

func (a *App) SetAcquisition(s *acquisition.Service) { a.acquisition = s }

func biographyLanguageDisplay(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "zh", "zh-hans", "zh-cn":
		return "中文"
	case "zh-hant", "zh-tw", "zh-hk":
		return "繁体中文"
	case "ja", "jp":
		return "日文"
	case "en":
		return "英文"
	case "ko":
		return "韩文"
	case "fr":
		return "法文"
	case "de":
		return "德文"
	case "es":
		return "西班牙文"
	default:
		return strings.TrimSpace(code)
	}
}

func biographySourceDisplay(source string) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "wikipedia":
		return "Wikipedia"
	case "lastfm":
		return "Last.fm"
	case "local":
		return "人工编辑"
	default:
		return strings.TrimSpace(source)
	}
}

func biographyOriginLabel(source, language, originSource, originLanguage string) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "ai_translated":
		origin := ""
		if originLanguage != "" {
			origin = biographyLanguageDisplay(originLanguage)
		}
		if originSource != "" {
			if origin != "" {
				origin += " "
			}
			origin += biographySourceDisplay(originSource)
		}
		if origin != "" {
			return "AI 翻译 · 译自" + origin
		}
		return "AI 翻译"
	case "ai_web":
		return "AI 基于网络资料整理"
	case "local":
		return "人工编辑"
	default:
		label := biographySourceDisplay(source)
		if strings.TrimSpace(language) != "" {
			return label + " · " + strings.TrimSpace(language)
		}
		return label
	}
}

func biographyLinkLabel(source string) string {
	if strings.ToLower(strings.TrimSpace(source)) == "ai_web" {
		return "参考来源"
	}
	return "查看原文"
}
