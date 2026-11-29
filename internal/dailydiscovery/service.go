package dailydiscovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lux032/032music-server/internal/aiclient"
	"github.com/lux032/032music-server/internal/appmeta"
	"github.com/lux032/032music-server/internal/listenbrainz"
	"github.com/lux032/032music-server/internal/netfetch"
	"github.com/lux032/032music-server/internal/sourcegate"
	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
	"github.com/lux032/032music-server/internal/websearch"
)

var (
	ErrAlreadyRunning = errors.New("daily discovery refresh is already running")
	ErrNotConfigured  = errors.New("请先配置 ListenBrainz 用户名或 MusicButler Feed 地址")
)

type Options struct {
	Gate              *sourcegate.Gate
	DataDir           string
	AILimiter         *aiclient.Limiter
	ChatFactory       aiclient.ChatFactory
	WebRegistry       *websearch.Registry
	LBClientFactory   func(serverURL string) *listenbrainz.Client
	MusicButler       *MusicButlerClient
	ITunes            *ITunesClient
	ImageHTTP         *http.Client
	AllowPrivateCover bool
	Now               func() time.Time
	Scheduler         bool
	UserAgent         func() string
}

type RunResult struct {
	EditionDate string   `json:"editionDate"`
	NewCount    int      `json:"newCount"`
	Gaps        []string `json:"gaps"`
	Status      string   `json:"status"`
}

type Service struct {
	store             *storage.Store
	logger            *slog.Logger
	gate              *sourcegate.Gate
	dataDir           string
	aiLimiter         *aiclient.Limiter
	chatFactory       aiclient.ChatFactory
	webRegistry       *websearch.Registry
	lbFactory         func(serverURL string) *listenbrainz.Client
	musicButler       *MusicButlerClient
	itunes            *ITunesClient
	imageHTTP         *http.Client
	allowPrivateCover bool
	now               func() time.Time
	scheduler         bool
	userAgent         func() string

	mu            sync.Mutex
	running       bool
	schedulerOn   bool
	baseCtx       context.Context
	lastSchedDate string
	wg            sync.WaitGroup
}

func New(store *storage.Store, logger *slog.Logger, o Options) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ChatFactory == nil {
		o.ChatFactory = aiclient.DefaultChatFactory
	}
	if o.LBClientFactory == nil {
		o.LBClientFactory = func(serverURL string) *listenbrainz.Client {
			c := listenbrainz.NewClient(serverURL)
			c.Gate = o.Gate
			return c
		}
	}
	mb := o.MusicButler
	if mb == nil {
		mb = NewMusicButlerClient(o.Gate)
	}
	it := o.ITunes
	if it == nil {
		it = NewITunesClient(o.Gate)
	}
	imgHTTP := o.ImageHTTP
	if imgHTTP == nil {
		imgHTTP = netfetch.NewPublicClient(20 * time.Second)
	}
	return &Service{
		store:             store,
		logger:            logger,
		gate:              o.Gate,
		dataDir:           o.DataDir,
		aiLimiter:         o.AILimiter,
		chatFactory:       o.ChatFactory,
		webRegistry:       o.WebRegistry,
		lbFactory:         o.LBClientFactory,
		musicButler:       mb,
		itunes:            it,
		imageHTTP:         imgHTTP,
		allowPrivateCover: o.AllowPrivateCover,
		now:               o.Now,
		scheduler:         o.Scheduler,
		userAgent:         o.UserAgent,
	}
}

func (s *Service) Start(ctx context.Context) {
	_ = s.store.RecoverStaleDailyDiscoveryRuns(ctx)
	s.mu.Lock()
	s.baseCtx = ctx
	if !s.scheduler || s.schedulerOn {
		s.mu.Unlock()
		return
	}
	s.schedulerOn = true
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			s.schedulerOn = false
			s.mu.Unlock()
		}()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		// Initial check after a short startup settle delay.
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
			s.maybeRunScheduled(ctx)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.maybeRunScheduled(ctx)
			}
		}
	}()
}

func (s *Service) Wait() { s.wg.Wait() }

func (s *Service) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *Service) resolveLocation(st storage.DailyDiscoverySettings) *time.Location {
	if tz := strings.TrimSpace(st.TimezoneName); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil && loc != nil {
			return loc
		}
	}
	if st.TZOffsetMinutes != nil && *st.TZOffsetMinutes >= -720 && *st.TZOffsetMinutes <= 840 {
		return time.FixedZone("LOCAL", *st.TZOffsetMinutes*60)
	}
	if loc := s.now().Location(); loc != nil {
		return loc
	}
	return time.UTC
}

func (s *Service) localScheduleMinute(st storage.DailyDiscoverySettings, nowLocal time.Time) int {
	var offsetMin int
	if st.TZOffsetMinutes != nil && *st.TZOffsetMinutes >= -720 && *st.TZOffsetMinutes <= 840 {
		offsetMin = *st.TZOffsetMinutes
	} else {
		_, offSec := nowLocal.Zone()
		offsetMin = offSec / 60
	}
	return ((st.ScheduleHourUTC*60+offsetMin)%1440 + 1440) % 1440
}

func (s *Service) maybeRunScheduled(ctx context.Context) {
	st, err := s.store.DailyDiscoverySettings(ctx)
	if err != nil || !st.Enabled || st.ScheduleHourUTC < 0 {
		return
	}
	creds, err := s.store.DailyDiscoveryCredentials(ctx)
	if err != nil {
		return
	}
	if strings.TrimSpace(st.LBUsername) == "" && strings.TrimSpace(creds.MusicButlerFeedURL) == "" {
		return
	}
	nowLocal := s.now().In(s.resolveLocation(st))
	targetMin := s.localScheduleMinute(st, nowLocal)
	if nowLocal.Hour()*60+nowLocal.Minute() < targetMin {
		return
	}
	today := nowLocal.Format("2006-01-02")
	s.mu.Lock()
	if s.lastSchedDate == today || s.running {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	if done, err := s.store.HasCompletedScheduledDailyRun(ctx, today); err == nil && done {
		s.mu.Lock()
		s.lastSchedDate = today
		s.mu.Unlock()
		return
	}
	res, err := s.RunOnce(ctx, "scheduled")
	if err != nil {
		if !errors.Is(err, ErrAlreadyRunning) {
			s.logger.Warn("scheduled daily discovery failed", "error", err)
		}
		return
	}
	if res.Status != "failed" {
		s.mu.Lock()
		s.lastSchedDate = today
		s.mu.Unlock()
	}
	s.logger.Info("scheduled daily discovery completed", "date", res.EditionDate, "new_count", res.NewCount, "gaps", len(res.Gaps))
}

// TriggerRefresh kicks off an asynchronous manual or "more" refresh run.
func (s *Service) TriggerRefresh(trigger string) error {
	if trigger != "manual" && trigger != "more" {
		trigger = "manual"
	}
	s.mu.Lock()
	if s.baseCtx != nil && s.baseCtx.Err() != nil {
		s.mu.Unlock()
		return context.Canceled
	}
	if s.running {
		s.mu.Unlock()
		return ErrAlreadyRunning
	}
	ctx := s.baseCtx
	if ctx == nil {
		ctx = context.Background()
	}
	s.running = true
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			s.running = false
			s.mu.Unlock()
		}()
		runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if _, err := s.runLocked(runCtx, trigger); err != nil && ctx.Err() == nil {
			s.logger.Warn("daily discovery refresh failed", "trigger", trigger, "error", err)
		}
	}()
	return nil
}

// RunOnce executes one full daily discovery cycle synchronously.
func (s *Service) RunOnce(ctx context.Context, trigger string) (RunResult, error) {
	if trigger != "scheduled" && trigger != "manual" && trigger != "more" {
		trigger = "manual"
	}
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return RunResult{}, ErrAlreadyRunning
	}
	s.running = true
	s.wg.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
		s.wg.Done()
	}()
	return s.runLocked(ctx, trigger)
}

func (s *Service) runLocked(ctx context.Context, trigger string) (RunResult, error) {
	now := s.now()
	nowUTC := now.UTC()
	res := RunResult{EditionDate: nowUTC.Format("2006-01-02"), Gaps: []string{}}

	settings, err := s.store.DailyDiscoverySettings(ctx)
	if err != nil {
		return res, err
	}
	nowLocal := now.In(s.resolveLocation(settings))
	todayDate := nowLocal.Format("2006-01-02")
	res.EditionDate = todayDate

	creds, err := s.store.DailyDiscoveryCredentials(ctx)
	if err != nil {
		return res, err
	}
	lbUser := strings.TrimSpace(settings.LBUsername)
	feedURL := strings.TrimSpace(creds.MusicButlerFeedURL)
	if lbUser == "" && feedURL == "" {
		return res, ErrNotConfigured
	}

	runID, err := s.store.BeginDailyDiscoveryRun(ctx, todayDate, trigger)
	if err != nil {
		return res, err
	}

	var gaps []string
	addGap := func(msg string) {
		msg = strings.TrimSpace(RedactFeedSecret(msg, feedURL))
		if msg == "" {
			return
		}
		for _, g := range gaps {
			if g == msg {
				return
			}
		}
		gaps = append(gaps, msg)
	}

	// Load local + external aliases and local inventory (never gated on RG identity readiness).
	localAliases, _ := s.store.LocalArtistAliasGroups(ctx)
	userAliases, _ := s.store.ListDailyDiscoveryAliasGroups(ctx)
	localMBIDs, _ := s.store.LocalArtistMBIDMap(ctx)
	localArtists, localAlbums, _ := s.store.LocalLibraryInventory(ctx)
	resolver := NewAliasResolver(localAliases, userAliases)

	seenKeys, seenExtIDs, err := s.store.DailyDiscoverySeenKeys(ctx)
	if err != nil {
		_ = s.store.FinishDailyDiscoveryRun(ctx, runID, "failed", 0, gaps, err.Error())
		return res, err
	}

	// Step A: Fetch ListenBrainz public stats & recent listens with per-source coverage tracking.
	var (
		allTimeVerified bool
		listensVerified bool
		listensComplete bool
		listensFloorTS  int64
		mergedStats     []*MergedArtistStat
		mergedByKey     = map[string]*MergedArtistStat{}
		listenIdx       = NewListenIndex(resolver, nil)
		lbClient        *listenbrainz.Client
	)
	if lbUser != "" {
		lbServer := strings.TrimSpace(settings.LBServerURL)
		if lbServer == "" {
			lbServer = listenbrainz.DefaultServerURL
		}
		lbClient = s.lbFactory(lbServer)
		allTime, errAll := lbClient.UserArtistStats(ctx, lbUser, "all_time", 300)
		quarter, errQ := lbClient.UserArtistStats(ctx, lbUser, "quarter", 100)
		week, errW := lbClient.UserArtistStats(ctx, lbUser, "week", 100)
		sixMonthsAgoTS := nowUTC.AddDate(0, -6, 0).Unix()
		winRes, errL := lbClient.UserListensWindowDetailed(ctx, lbUser, sixMonthsAgoTS, 0, 10)
		if errAll != nil && errQ != nil && errW != nil && errL != nil {
			addGap("ListenBrainz 公开接口拉取失败，无法核对已听记录与收听统计")
		} else {
			if errAll != nil {
				addGap("ListenBrainz 历史艺人统计拉取失败，已暂停库内未听与新艺人发掘")
			} else if len(allTime) > 0 {
				allTimeVerified = true
			}
			if errQ != nil {
				addGap("ListenBrainz 近 90 天艺人统计拉取失败")
			}
			if errW != nil {
				addGap("ListenBrainz 近 7 天艺人统计拉取失败")
			}
			if errL != nil {
				addGap("ListenBrainz 最近收听记录拉取失败，无法完成已听核对")
			} else {
				listensVerified = true
				listensComplete = winRes.Complete
				listensFloorTS = winRes.FloorTS
				listenIdx.Add(winRes.Listens)
			}
			mergedStats, mergedByKey = MergeArtistStats(resolver, allTime, quarter, week, localMBIDs)
		}
	}

	releaseCoveredByListens := func(releaseDate string) bool {
		if !listensVerified {
			return false
		}
		if listensComplete || len(releaseDate) < 10 {
			return true
		}
		ts, err := time.Parse("2006-01-02", releaseDate[:10])
		if err != nil {
			return true
		}
		return ts.Unix() >= listensFloorTS
	}

	localOwnedCheck := func(artist, title string) bool {
		nt := NormalizeReleaseTitle(title)
		if nt == "" {
			return false
		}
		for _, alias := range resolver.Aliases(artist) {
			if an := storage.NormalizeDailyDiscoveryKey(alias); an != "" {
				if localAlbums[an+"::"+nt] {
					return true
				}
			}
		}
		if an := storage.NormalizeDailyDiscoveryKey(artist); an != "" && localAlbums[an+"::"+nt] {
			return true
		}
		return false
	}

	artistOwnedLocally := func(artist string) bool {
		for _, alias := range resolver.Aliases(artist) {
			if an := storage.NormalizeDailyDiscoveryKey(alias); an != "" && localArtists[an] {
				return true
			}
		}
		if an := storage.NormalizeDailyDiscoveryKey(artist); an != "" && localArtists[an] {
			return true
		}
		return false
	}

	type stagedEntry struct {
		item    storage.DailyDiscoveryItem
		watchID int64
	}
	var stagedItems []stagedEntry
	stagedKeys := map[string]bool{}
	stagedExtIDs := map[string]bool{}
	stageItem := func(item storage.DailyDiscoveryItem, watchID int64) {
		if item.ReleaseKey == "" || stagedKeys[item.ReleaseKey] {
			return
		}
		if item.ExternalID != "" && stagedExtIDs[item.ExternalID] {
			return
		}
		stagedKeys[item.ReleaseKey] = true
		seenKeys[item.ReleaseKey] = "reported"
		if item.ExternalID != "" {
			stagedExtIDs[item.ExternalID] = true
			seenExtIDs[item.ExternalID] = "reported"
		}
		stagedItems = append(stagedItems, stagedEntry{item: item, watchID: watchID})
	}

	// Step B: Watchlist graduation for releases whose release_date <= todayDate.
	// Leave entries pending when ListenBrainz is configured but listens verification failed.
	if trigger != "more" && (lbUser == "" || listensVerified) {
		dueItems, err := s.store.DueDailyDiscoveryWatchlist(ctx, todayDate)
		if err == nil {
			for _, w := range dueItems {
				if ctx.Err() != nil {
					break
				}
				if _, seen := seenKeys[w.ReleaseKey]; seen {
					_ = s.store.UpdateDailyDiscoveryWatchlistStatus(ctx, w.ID, "reported")
					continue
				}
				if w.ExternalID != "" {
					if _, seen := seenExtIDs[w.ExternalID]; seen {
						_ = s.store.UpdateDailyDiscoveryWatchlistStatus(ctx, w.ID, "reported")
						continue
					}
				}
				var audit AlbumTrackAudit
				coverURL := w.CoverURL
				links := w.ListenLinks
				isAlbumOrEP := w.ReleaseType == "Album" || w.ReleaseType == "EP"
				if isAlbumOrEP {
					audit, coverURL, links = s.enrichAndAuditAlbum(ctx, resolver, w.Artist, w.Title, w.ExternalID, coverURL, links, listenIdx, w.ExcludedSingles)
					if audit.FullyOld {
						_ = s.store.UpdateDailyDiscoveryWatchlistStatus(ctx, w.ID, "listened")
						_ = s.store.UpsertDailyDiscoverySeen(ctx, storage.DailyDiscoverySeenRelease{
							ReleaseKey: w.ReleaseKey, Artist: w.Artist, CanonicalArtist: w.CanonicalArtist,
							Title: w.Title, ReleaseType: w.ReleaseType, ReleaseDate: w.ReleaseDate,
							ExternalID: w.ExternalID, Disposition: "skipped_old",
						})
						seenKeys[w.ReleaseKey] = "skipped_old"
						continue
					}
				}
				// Only mark listened via release/single title when tracklist audit did not find new tracks.
				if audit.NewTrackCount == 0 && listensVerified && listenIdx.HasHeardRelease(w.Artist, w.Title, w.ReleaseDate) {
					_ = s.store.UpdateDailyDiscoveryWatchlistStatus(ctx, w.ID, "listened")
					_ = s.store.UpsertDailyDiscoverySeen(ctx, storage.DailyDiscoverySeenRelease{
						ReleaseKey: w.ReleaseKey, Artist: w.Artist, CanonicalArtist: w.CanonicalArtist,
						Title: w.Title, ReleaseType: w.ReleaseType, ReleaseDate: w.ReleaseDate,
						ExternalID: w.ExternalID, Disposition: "listened",
					})
					seenKeys[w.ReleaseKey] = "listened"
					continue
				}
				item := s.buildItem("new_release", resolver, mergedByKey, localOwnedCheck, w.ReleaseKey, w.ExternalID, w.Artist, w.Title, w.ReleaseType, w.ReleaseDate, coverURL, links, w.Note, audit)
				if item.Reason == "" {
					if listensVerified {
						item.Reason = "待查发行已到期，尚未在 ListenBrainz 记录到收听。"
					} else {
						item.Reason = "待查发行已到期（未配置 ListenBrainz 收听核对）。"
					}
				}
				stageItem(item, w.ID)
			}
		}
	}

	// Step C: Lane 1 — MusicButler new releases (no daily cap; skipped on "more").
	if trigger != "more" && feedURL != "" {
		feedItems, feedErr := s.musicButler.Fetch(ctx, feedURL)
		if feedErr != nil {
			addGap(feedErr.Error())
		} else {
			for _, rel := range feedItems {
				if ctx.Err() != nil {
					break
				}
				rk := BuildReleaseKey(resolver, rel.Artist, rel.Title)
				if rk == "" {
					continue
				}
				if _, seen := seenKeys[rk]; seen {
					continue
				}
				if rel.ExternalID != "" {
					if _, seen := seenExtIDs[rel.ExternalID]; seen {
						continue
					}
				}
				ck := resolver.Canonical(rel.Artist)
				// Future release -> auto watchlist (never count as listened/reported).
				if IsFutureRelease(rel.ReleaseDate, todayDate) {
					_, _ = s.store.UpsertDailyDiscoveryWatchlist(ctx, storage.DailyDiscoveryWatchItem{
						ReleaseKey:      rk,
						Artist:          rel.Artist,
						CanonicalArtist: ck,
						Title:           rel.Title,
						ReleaseType:     rel.ReleaseType,
						ReleaseDate:     rel.ReleaseDate,
						Source:          "auto",
						ExternalID:      rel.ExternalID,
						CoverURL:        rel.CoverURL,
						ListenLinks:     rel.ListenLinks,
						Note:            "自动从 MusicButler 待发行流收录，发行日到期后复核",
					})
					continue
				}
				var audit AlbumTrackAudit
				coverURL := rel.CoverURL
				links := rel.ListenLinks
				if rel.ReleaseType == "Album" || rel.ReleaseType == "EP" {
					audit, coverURL, links = s.enrichAndAuditAlbum(ctx, resolver, rel.Artist, rel.Title, "", coverURL, links, listenIdx, nil)
					if audit.FullyOld {
						_ = s.store.UpsertDailyDiscoverySeen(ctx, storage.DailyDiscoverySeenRelease{
							ReleaseKey: rk, Artist: rel.Artist, CanonicalArtist: ck,
							Title: rel.Title, ReleaseType: rel.ReleaseType, ReleaseDate: rel.ReleaseDate,
							ExternalID: rel.ExternalID, Disposition: "skipped_old",
						})
						seenKeys[rk] = "skipped_old"
						continue
					}
				}
				if audit.NewTrackCount == 0 && listensVerified && listenIdx.HasHeardRelease(rel.Artist, rel.Title, rel.ReleaseDate) {
					_ = s.store.UpsertDailyDiscoverySeen(ctx, storage.DailyDiscoverySeenRelease{
						ReleaseKey: rk, Artist: rel.Artist, CanonicalArtist: ck,
						Title: rel.Title, ReleaseType: rel.ReleaseType, ReleaseDate: rel.ReleaseDate,
						ExternalID: rel.ExternalID, Disposition: "listened",
					})
					seenKeys[rk] = "listened"
					continue
				}
				item := s.buildItem("new_release", resolver, mergedByKey, localOwnedCheck, rk, rel.ExternalID, rel.Artist, rel.Title, rel.ReleaseType, rel.ReleaseDate, coverURL, links, "", audit)
				stageItem(item, 0)
			}
		}
	}

	// Step D: Shared Quota (Lane 2 backlog + Lane 3 explore) — enforced per edition for ordinary runs
	// and capped at 3 verified picks for "more" ("今天再挖一批").
	baseQuota := settings.EffectiveQuota()
	effectiveQuota := baseQuota
	if trigger == "more" {
		effectiveQuota = min(baseQuota, 3)
	} else {
		if existingQuota, err := s.store.CountDailyDiscoveryEditionQuotaItems(ctx, todayDate); err == nil {
			effectiveQuota = max(0, baseQuota-existingQuota)
		}
	}
	if allTimeVerified && listensVerified && effectiveQuota > 0 && ctx.Err() == nil {
		backlogCands := s.collectBacklogCandidates(ctx, resolver, mergedStats, listenIdx, seenKeys, seenExtIDs, todayDate, nowLocal, nowUTC, releaseCoveredByListens, localOwnedCheck, effectiveQuota)
		exploreCands := s.collectExploreCandidates(ctx, lbClient, resolver, mergedStats, mergedByKey, listenIdx, seenKeys, seenExtIDs, todayDate, nowLocal, artistOwnedLocally, localOwnedCheck, effectiveQuota)

		selected := selectSharedQuotaItems(backlogCands, exploreCands, effectiveQuota)
		for _, item := range selected {
			stageItem(item, 0)
		}
	}

	// Step E: Persist Edition & Items atomically + cache covers. Count ONLY committed rows.
	committedCount := 0
	if len(stagedItems) > 0 || len(gaps) > 0 {
		edID, err := s.store.UpsertDailyDiscoveryEdition(ctx, todayDate, gaps)
		if err != nil {
			finCtx, finCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.store.FinishDailyDiscoveryRun(finCtx, runID, "failed", 0, gaps, err.Error())
			finCancel()
			return res, err
		}
		for i := range stagedItems {
			stagedItems[i].item.EditionID = edID
			inserted, err := s.store.InsertDailyDiscoveryItemAtomic(ctx, stagedItems[i].item, stagedItems[i].watchID)
			if err != nil {
				if !errors.Is(err, storage.ErrDailyDiscoveryAlreadySeen) {
					s.logger.Warn("insert daily discovery item failed", "release_key", stagedItems[i].item.ReleaseKey, "error", err)
				}
				continue
			}
			committedCount++
			if inserted.CoverURL != "" {
				s.cacheItemCover(ctx, inserted.ID, inserted.CoverURL)
			}
		}
	}

	status := "completed"
	if len(gaps) > 0 {
		if committedCount > 0 {
			status = "partial"
		} else {
			status = "failed"
		}
	}

	finCtx, finCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer finCancel()
	_ = s.store.FinishDailyDiscoveryRun(finCtx, runID, status, committedCount, gaps, "")
	_ = s.store.UpdateDailyDiscoveryRunSummary(finCtx, nowUTC, status, gaps)

	res.NewCount = committedCount
	res.Gaps = gaps
	res.Status = status
	return res, nil
}

func (s *Service) enrichAndAuditAlbum(
	ctx context.Context,
	resolver *AliasResolver,
	artist, title, storedExtID, coverURL string,
	links []storage.DailyDiscoveryListenLink,
	listenIdx *ListenIndex,
	explicitExcluded []string,
) (AlbumTrackAudit, string, []storage.DailyDiscoveryListenLink) {
	ck := resolver.Canonical(artist)
	seenByArtist, _ := s.store.DailyDiscoverySeenByArtist(ctx, ck)
	var colID int64
	if strings.HasPrefix(storedExtID, "itunes:") {
		colID, _ = strconv.ParseInt(strings.TrimPrefix(storedExtID, "itunes:"), 10, 64)
	}
	if colID <= 0 {
		rels, err := s.itunes.SearchRelease(ctx, resolver.Aliases(artist), title)
		if err != nil || len(rels) == 0 {
			return AlbumTrackAudit{}, coverURL, links
		}
		targetNorm := NormalizeReleaseTitle(title)
		var matched *CatalogRelease
		for i := range rels {
			if NormalizeReleaseTitle(rels[i].Title) == targetNorm {
				matched = &rels[i]
				break
			}
		}
		if matched == nil {
			return AlbumTrackAudit{}, coverURL, links
		}
		colID = matched.CollectionID
		if coverURL == "" && matched.CoverURL != "" {
			coverURL = matched.CoverURL
		}
		if matched.StoreURL != "" {
			hasApple := false
			for _, l := range links {
				if l.Label == "Apple Music" {
					hasApple = true
					break
				}
			}
			if !hasApple {
				links = append([]storage.DailyDiscoveryListenLink{{Label: "Apple Music", URL: matched.StoreURL}}, links...)
			}
		}
	}
	tracks, err := s.itunes.CollectionTracks(ctx, colID)
	if err != nil || len(tracks) == 0 {
		return AlbumTrackAudit{}, coverURL, links
	}
	audit := AuditAlbumTracks(resolver, artist, tracks, listenIdx, seenByArtist, explicitExcluded)
	return audit, coverURL, links
}

func (s *Service) buildItem(
	lane string,
	resolver *AliasResolver,
	mergedByKey map[string]*MergedArtistStat,
	localOwnedCheck func(artist, title string) bool,
	releaseKey, extID, artist, title, relType, relDate, coverURL string,
	links []storage.DailyDiscoveryListenLink,
	reason string,
	audit AlbumTrackAudit,
) storage.DailyDiscoveryItem {
	ck := resolver.Canonical(artist)
	if relType == "" {
		relType = "Release"
	}
	var badges []storage.DailyDiscoveryBadge
	playCount := 0
	if st := mergedByKey[ck]; st != nil {
		playCount = st.AllTimePlays
		if playCount == 0 {
			playCount = st.QuarterPlays
		}
		if st.IsTop30 {
			badges = append(badges, storage.DailyDiscoveryBadge{Text: "常听歌手", Kind: "neutral"})
		} else if st.IsRising {
			badges = append(badges, storage.DailyDiscoveryBadge{Text: "近期上升", Kind: "accent"})
		}
	}
	localOwned := localOwnedCheck(artist, title)
	if localOwned {
		badges = append(badges, storage.DailyDiscoveryBadge{Text: "本地已有", Kind: "success"})
	}
	if audit.ExcludedSingleCount > 0 && audit.NewTrackCount > 0 {
		badges = append(badges, storage.DailyDiscoveryBadge{
			Text: fmt.Sprintf("含 %d 首新曲（已剔除 %d 首旧单）", audit.NewTrackCount, audit.ExcludedSingleCount),
			Kind: "neutral",
		})
	}
	return storage.DailyDiscoveryItem{
		Lane:                lane,
		ReleaseKey:          releaseKey,
		ExternalID:          extID,
		Artist:              artist,
		CanonicalArtist:     ck,
		Title:               title,
		ReleaseType:         relType,
		ReleaseDate:         relDate,
		CoverURL:            coverURL,
		ListenLinks:         links,
		Reason:              reason,
		Badges:              badges,
		PlayCount:           playCount,
		NewTrackCount:       audit.NewTrackCount,
		ExcludedSingleCount: audit.ExcludedSingleCount,
		LocalOwned:          localOwned,
		Status:              "active",
	}
}

func (s *Service) collectBacklogCandidates(
	ctx context.Context,
	resolver *AliasResolver,
	mergedStats []*MergedArtistStat,
	listenIdx *ListenIndex,
	seenKeys, seenExtIDs map[string]string,
	todayDate string,
	nowLocal time.Time,
	nowUTC time.Time,
	releaseCoveredByListens func(releaseDate string) bool,
	localOwnedCheck func(artist, title string) bool,
	quota int,
) []storage.DailyDiscoveryItem {
	checks, _ := s.store.DailyDiscoveryArtistChecks(ctx)
	sixMonthsAgo := nowLocal.AddDate(0, -6, 0).Format("2006-01-02")

	var pool []*MergedArtistStat
	for _, st := range mergedStats {
		if st.IsTop30 {
			continue
		}
		if st.AllTimePlays <= 0 && st.QuarterPlays <= 0 && st.WeekPlays <= 0 {
			continue
		}
		pool = append(pool, st)
	}
	// Rotate by stalest LastCheckedAt first, tie-breaking by recent activity.
	sort.Slice(pool, func(i, j int) bool {
		ci := checks[pool[i].CanonicalKey].LastCheckedAt
		cj := checks[pool[j].CanonicalKey].LastCheckedAt
		if ci != cj {
			return ci < cj
		}
		si := pool[i].WeekPlays*4 + pool[i].QuarterPlays*2 + pool[i].AllTimePlays
		sj := pool[j].WeekPlays*4 + pool[j].QuarterPlays*2 + pool[j].AllTimePlays
		return si > sj
	})

	maxInspect := min(len(pool), max(quota*3, 6))
	var out []storage.DailyDiscoveryItem
	for _, st := range pool[:maxInspect] {
		if ctx.Err() != nil {
			break
		}
		_ = s.store.TouchDailyDiscoveryArtistCheck(ctx, st.CanonicalKey, st.DisplayName, st.AllTimePlays, nowUTC)
		rels, err := s.itunes.ArtistReleases(ctx, st.Names, 15)
		if err != nil {
			continue
		}
		for _, rel := range rels {
			if rel.ReleaseDate == "" || rel.ReleaseDate < sixMonthsAgo {
				continue
			}
			rk := BuildReleaseKey(resolver, st.DisplayName, rel.Title)
			if rk == "" {
				continue
			}
			extID := fmt.Sprintf("itunes:%d", rel.CollectionID)
			if _, seen := seenKeys[rk]; seen {
				continue
			}
			if _, seen := seenExtIDs[extID]; seen {
				continue
			}
			if IsFutureRelease(rel.ReleaseDate, todayDate) {
				var links []storage.DailyDiscoveryListenLink
				if rel.StoreURL != "" {
					links = append(links, storage.DailyDiscoveryListenLink{Label: "Apple Music", URL: rel.StoreURL})
				}
				_, _ = s.store.UpsertDailyDiscoveryWatchlist(ctx, storage.DailyDiscoveryWatchItem{
					ReleaseKey:      rk,
					Artist:          st.DisplayName,
					CanonicalArtist: st.CanonicalKey,
					Title:           rel.Title,
					ReleaseType:     rel.ReleaseType,
					ReleaseDate:     rel.ReleaseDate,
					Source:          "auto",
					ExternalID:      extID,
					CoverURL:        rel.CoverURL,
					ListenLinks:     links,
					Note:            "自动从目录检测到未发行新作，发行日到期后复核",
				})
				continue
			}
			if !releaseCoveredByListens(rel.ReleaseDate) {
				continue
			}
			var audit AlbumTrackAudit
			if rel.ReleaseType == "Album" || rel.ReleaseType == "EP" {
				tracks, err := s.itunes.CollectionTracks(ctx, rel.CollectionID)
				if err == nil && len(tracks) > 0 {
					seenByArtist, _ := s.store.DailyDiscoverySeenByArtist(ctx, st.CanonicalKey)
					audit = AuditAlbumTracks(resolver, st.DisplayName, tracks, listenIdx, seenByArtist, nil)
					if audit.FullyOld {
						_ = s.store.UpsertDailyDiscoverySeen(ctx, storage.DailyDiscoverySeenRelease{
							ReleaseKey: rk, Artist: st.DisplayName, CanonicalArtist: st.CanonicalKey,
							Title: rel.Title, ReleaseType: rel.ReleaseType, ReleaseDate: rel.ReleaseDate,
							ExternalID: extID, Disposition: "skipped_old",
						})
						seenKeys[rk] = "skipped_old"
						continue
					}
				}
			}
			if audit.NewTrackCount == 0 && listenIdx.HasHeardRelease(st.DisplayName, rel.Title, rel.ReleaseDate) {
				_ = s.store.UpsertDailyDiscoverySeen(ctx, storage.DailyDiscoverySeenRelease{
					ReleaseKey: rk, Artist: st.DisplayName, CanonicalArtist: st.CanonicalKey,
					Title: rel.Title, ReleaseType: rel.ReleaseType, ReleaseDate: rel.ReleaseDate,
					ExternalID: extID, Disposition: "listened",
				})
				seenKeys[rk] = "listened"
				continue
			}
			var links []storage.DailyDiscoveryListenLink
			if rel.StoreURL != "" {
				links = append(links, storage.DailyDiscoveryListenLink{Label: "Apple Music", URL: rel.StoreURL})
			}
			plays := st.AllTimePlays
			if plays == 0 {
				plays = st.QuarterPlays
			}
			reason := fmt.Sprintf("你在 ListenBrainz 累计听过 %d 次，这张 %s 发行的 %s 尚未有收听记录。", plays, formatMonthLabel(rel.ReleaseDate), rel.ReleaseType)
			item := s.buildItem("backlog", resolver, map[string]*MergedArtistStat{st.CanonicalKey: st}, localOwnedCheck, rk, extID, st.DisplayName, rel.Title, rel.ReleaseType, rel.ReleaseDate, rel.CoverURL, links, reason, audit)
			out = append(out, item)
			break // at most 1 freshest unheard release per backlog artist per run
		}
		if len(out) >= quota*2 {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ReleaseDate != out[j].ReleaseDate {
			return out[i].ReleaseDate > out[j].ReleaseDate
		}
		return out[i].PlayCount > out[j].PlayCount
	})
	return out
}

type exploreCandidate struct {
	Artist     string
	SeedArtist string
	Hint       string
}

func (s *Service) collectExploreCandidates(
	ctx context.Context,
	lbClient *listenbrainz.Client,
	resolver *AliasResolver,
	mergedStats []*MergedArtistStat,
	mergedByKey map[string]*MergedArtistStat,
	listenIdx *ListenIndex,
	seenKeys, seenExtIDs map[string]string,
	todayDate string,
	nowLocal time.Time,
	artistOwnedLocally func(artist string) bool,
	localOwnedCheck func(artist, title string) bool,
	quota int,
) []storage.DailyDiscoveryItem {
	// Pick seed artists from Top 30 + recent week/rising artists.
	var seeds []*MergedArtistStat
	seenSeed := map[string]bool{}
	for _, st := range mergedStats {
		if st.IsTop30 && len(seeds) < 5 {
			seeds = append(seeds, st)
			seenSeed[st.CanonicalKey] = true
		}
	}
	for _, st := range mergedStats {
		if (st.IsRising || st.WeekPlays >= 3) && !seenSeed[st.CanonicalKey] && len(seeds) < 8 {
			seeds = append(seeds, st)
			seenSeed[st.CanonicalKey] = true
		}
	}
	if len(seeds) == 0 {
		return nil
	}

	var candidates []exploreCandidate
	seenCand := map[string]bool{}
	addCand := func(name, seed, hint string) {
		name = strings.TrimSpace(name)
		ck := resolver.Canonical(name)
		if name == "" || ck == "" || seenCand[ck] {
			return
		}
		// Hard unheard filter: must have 0 or very low ListenBrainz plays and not be owned locally.
		if st := mergedByKey[ck]; st != nil && (st.AllTimePlays > 3 || st.QuarterPlays > 2 || st.WeekPlays > 2) {
			return
		}
		if listenIdx.WindowPlayCount(name) > 2 || artistOwnedLocally(name) {
			return
		}
		seenCand[ck] = true
		candidates = append(candidates, exploreCandidate{Artist: name, SeedArtist: seed, Hint: strings.TrimSpace(hint)})
	}

	// Source 1: ListenBrainz Labs similar-artists for seed artists with MBIDs.
	if lbClient != nil {
		queried := 0
		for _, seed := range seeds {
			if ctx.Err() != nil || queried >= 3 {
				break
			}
			if len(seed.MBIDs) == 0 {
				continue
			}
			queried++
			sims, err := lbClient.SimilarArtists(ctx, seed.MBIDs[0], "")
			if err != nil {
				continue
			}
			for _, sim := range sims {
				addCand(sim.Name, seed.DisplayName, "")
				if len(candidates) >= 10 {
					break
				}
			}
		}
	}

	// Source 2: Optional AI taste-adjacent expansion (strictly unverified candidates until catalog check).
	if aiCands := s.proposeExploreArtistsWithAI(ctx, seeds, 6); len(aiCands) > 0 {
		for _, c := range aiCands {
			addCand(c.Artist, c.SeedArtist, c.Hint)
		}
	}

	threeMonthsAgo := nowLocal.AddDate(0, -3, 0).Format("2006-01-02")
	var verified []storage.DailyDiscoveryItem
	for _, cand := range candidates {
		if ctx.Err() != nil || len(verified) >= quota*2 {
			break
		}
		rel, ok := s.verifyExploreRelease(ctx, resolver, cand, threeMonthsAgo, todayDate, seenKeys, seenExtIDs)
		if !ok {
			continue
		}
		// Re-apply low-play & local-ownership gates against the returned catalog artist credit.
		retCK := resolver.Canonical(rel.Artist)
		if st := mergedByKey[retCK]; st != nil && (st.AllTimePlays > 3 || st.QuarterPlays > 2 || st.WeekPlays > 2) {
			continue
		}
		if listenIdx.WindowPlayCount(rel.Artist) > 2 || artistOwnedLocally(rel.Artist) {
			continue
		}
		rk := BuildReleaseKey(resolver, rel.Artist, rel.Title)
		if rk == "" {
			continue
		}
		extID := fmt.Sprintf("itunes:%d", rel.CollectionID)
		if rel.CollectionID == 0 {
			extID = "web:" + rk
		}
		var audit AlbumTrackAudit
		if rel.CollectionID > 0 && (rel.ReleaseType == "Album" || rel.ReleaseType == "EP") {
			if tracks, err := s.itunes.CollectionTracks(ctx, rel.CollectionID); err == nil && len(tracks) > 0 {
				seenByArtist, _ := s.store.DailyDiscoverySeenByArtist(ctx, retCK)
				audit = AuditAlbumTracks(resolver, rel.Artist, tracks, listenIdx, seenByArtist, nil)
				if audit.FullyOld {
					continue
				}
			}
		}
		if audit.NewTrackCount == 0 && listenIdx.HasHeardRelease(rel.Artist, rel.Title, rel.ReleaseDate) {
			continue
		}
		var links []storage.DailyDiscoveryListenLink
		if rel.StoreURL != "" && safeHTTPURL(rel.StoreURL) {
			label, rank := classifyListenLink(rel.StoreURL, "")
			if label != "" && rank <= 8 {
				links = append(links, storage.DailyDiscoveryListenLink{Label: label, URL: rel.StoreURL})
			}
		}
		reason := cand.Hint
		if reason == "" {
			if cand.SeedArtist != "" {
				reason = fmt.Sprintf("与你常听的 %s 风格相近的新圈层艺人，值得尝试这张 %s。", cand.SeedArtist, rel.ReleaseType)
			} else {
				reason = fmt.Sprintf("基于你的近期听歌画像发掘的未听艺人新作（%s）。", rel.ReleaseType)
			}
		}
		item := s.buildItem("explore", resolver, mergedByKey, localOwnedCheck, rk, extID, rel.Artist, rel.Title, rel.ReleaseType, rel.ReleaseDate, rel.CoverURL, links, reason, audit)
		item.Badges = append(item.Badges, storage.DailyDiscoveryBadge{Text: "新艺人发掘", Kind: "accent"})
		verified = append(verified, item)
	}

	// Optional AI selection & 1-sentence reason polish over already-verified items only.
	if len(verified) > 0 {
		verified = s.polishExploreReasonsWithAI(ctx, seeds, verified)
	}
	return verified
}

func (s *Service) verifyExploreRelease(
	ctx context.Context,
	resolver *AliasResolver,
	cand exploreCandidate,
	threeMonthsAgo, todayDate string,
	seenKeys, seenExtIDs map[string]string,
) (CatalogRelease, bool) {
	isUnseen := func(r CatalogRelease) bool {
		rk := BuildReleaseKey(resolver, r.Artist, r.Title)
		if rk == "" {
			return false
		}
		if _, seen := seenKeys[rk]; seen {
			return false
		}
		if r.CollectionID > 0 {
			if _, seen := seenExtIDs[fmt.Sprintf("itunes:%d", r.CollectionID)]; seen {
				return false
			}
		}
		return true
	}

	rels, err := s.itunes.ArtistReleases(ctx, []string{cand.Artist}, 12)
	if err == nil && len(rels) > 0 {
		// Priority 1: Unseen real release within last 3 months (not future).
		for _, r := range rels {
			if r.ReleaseDate != "" && r.ReleaseDate >= threeMonthsAgo && !IsFutureRelease(r.ReleaseDate, todayDate) && isUnseen(r) {
				return r, true
			}
		}
		// Priority 2: Best unseen acclaimed Album/EP (not future).
		for _, r := range rels {
			if (r.ReleaseType == "Album" || r.ReleaseType == "EP") && !IsFutureRelease(r.ReleaseDate, todayDate) && isUnseen(r) {
				return r, true
			}
		}
		// Priority 3: Latest unseen released Single.
		for _, r := range rels {
			if !IsFutureRelease(r.ReleaseDate, todayDate) && isUnseen(r) {
				return r, true
			}
		}
		return CatalogRelease{}, false
	}
	// Fallback: strict websearch verification — requires approved HTTPS release URL,
	// artist corroboration, and a valid non-future ISO release date.
	if s.webRegistry != nil {
		wsClient, err := s.webRegistry.ClientFromStore(ctx, s.store)
		if err == nil && wsClient != nil {
			hits, err := wsClient.Search(ctx, fmt.Sprintf("%s album OR single site:music.apple.com OR site:open.spotify.com", cand.Artist))
			if err == nil {
				candNorm := storage.NormalizeDailyDiscoveryKey(cand.Artist)
				for _, hit := range hits {
					if !isApprovedReleaseURL(hit.URL) {
						continue
					}
					combinedNorm := storage.NormalizeDailyDiscoveryKey(hit.Title + " " + hit.Content)
					if candNorm == "" || !strings.Contains(combinedNorm, candNorm) {
						continue
					}
					title := cleanWebReleaseTitle(hit.Title, cand.Artist)
					if title == "" {
						continue
					}
					m := reISODate.FindStringSubmatch(hit.Content)
					if len(m) < 2 || !isValidISODate(m[1]) || IsFutureRelease(m[1], todayDate) {
						continue
					}
					candRel := CatalogRelease{
						Artist:      cand.Artist,
						Title:       title,
						ReleaseType: "Release",
						ReleaseDate: m[1],
						StoreURL:    hit.URL,
					}
					if !isUnseen(candRel) {
						continue
					}
					return candRel, true
				}
			}
		}
	}
	return CatalogRelease{}, false
}

func isApprovedReleaseURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	p := strings.ToLower(u.Path)
	switch host {
	case "music.apple.com":
		return strings.Contains(p, "/album/")
	case "open.spotify.com":
		return strings.HasPrefix(p, "/album/") || strings.HasPrefix(p, "/track/")
	default:
		return false
	}
}

func cleanWebReleaseTitle(rawTitle, artist string) string {
	s := strings.TrimSpace(rawTitle)
	for _, cut := range []string{" - Apple Music", " | Spotify", " - Album by ", " - Single by ", " - EP by "} {
		if idx := strings.Index(s, cut); idx > 0 {
			s = strings.TrimSpace(s[:idx])
		}
	}
	s = strings.Trim(s, "「」『』《》\"'")
	if s == "" || storage.NormalizeDailyDiscoveryKey(s) == storage.NormalizeDailyDiscoveryKey(artist) {
		return ""
	}
	return s
}

func (s *Service) proposeExploreArtistsWithAI(ctx context.Context, seeds []*MergedArtistStat, count int) []exploreCandidate {
	aiSt, err := s.store.AISettings(ctx)
	if err != nil || strings.TrimSpace(aiSt.BaseURL) == "" || strings.TrimSpace(aiSt.APIKey) == "" || strings.TrimSpace(aiSt.Model) == "" {
		return nil
	}
	chat, err := s.chatFactory(aiSt)
	if err != nil {
		return nil
	}
	seedNames := make([]string, 0, len(seeds))
	for _, st := range seeds {
		seedNames = append(seedNames, st.DisplayName)
	}
	prompt := fmt.Sprintf(
		"用户常听及近期在听的艺人有：%s。\n请推荐 %d 位风格相近但用户可能还没听过的真实音乐人/乐队（优先日系摇滚、ACG、电子流行、Vocaloid/唱见、独立女声等相关圈层，严禁编造不存在的艺人）。\n仅输出 JSON：{\"candidates\":[{\"artist\":\"艺人原名\",\"seed\":\"最相关的用户艺人\",\"reason\":\"一句话口味关联理由（中文，30字内）\"}]}",
		strings.Join(seedNames, "、"), count,
	)
	res, _, err := aiclient.CompleteWithFallback(ctx, s.store, chat, s.aiLimiter, aiSt, tagging.ChatRequest{
		System: "你是专业音乐策展助手，只返回严格 JSON。",
		User:   prompt,
		Format: "json_object",
	}, "daily_discovery_expand")
	if err != nil {
		return nil
	}
	var parsed struct {
		Candidates []struct {
			Artist string `json:"artist"`
			Seed   string `json:"seed"`
			Reason string `json:"reason"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(extractJSONBlock(res.Content)), &parsed); err != nil {
		return nil
	}
	out := make([]exploreCandidate, 0, len(parsed.Candidates))
	for _, c := range parsed.Candidates {
		if strings.TrimSpace(c.Artist) != "" {
			out = append(out, exploreCandidate{
				Artist:     strings.TrimSpace(c.Artist),
				SeedArtist: strings.TrimSpace(c.Seed),
				Hint:       strings.TrimSpace(c.Reason),
			})
		}
	}
	return out
}

func (s *Service) polishExploreReasonsWithAI(ctx context.Context, seeds []*MergedArtistStat, items []storage.DailyDiscoveryItem) []storage.DailyDiscoveryItem {
	// Skip LLM call if all items already have crisp custom reasons or AI isn't configured.
	needsPolish := false
	for _, it := range items {
		if strings.Contains(it.Reason, "值得尝试这张") || strings.Contains(it.Reason, "发掘的未听艺人新作") {
			needsPolish = true
			break
		}
	}
	if !needsPolish {
		return items
	}
	aiSt, err := s.store.AISettings(ctx)
	if err != nil || strings.TrimSpace(aiSt.BaseURL) == "" || strings.TrimSpace(aiSt.APIKey) == "" || strings.TrimSpace(aiSt.Model) == "" {
		return items
	}
	chat, err := s.chatFactory(aiSt)
	if err != nil {
		return items
	}
	seedNames := make([]string, 0, len(seeds))
	for _, st := range seeds {
		seedNames = append(seedNames, st.DisplayName)
	}
	var lines []string
	for i, it := range items {
		lines = append(lines, fmt.Sprintf("%d. %s — 《%s》（%s，%s）", i, it.Artist, it.Title, it.ReleaseType, it.ReleaseDate))
	}
	prompt := fmt.Sprintf(
		"用户常听艺人：%s。\n下面这些发行已通过真实目录核验，请为每条写一句简短精准的口味关联推荐理由（中文，35字内，不捏造未给事实）：\n%s\n仅返回 JSON：{\"reasons\":[{\"index\":0,\"reason\":\"...\"}]}",
		strings.Join(seedNames, "、"), strings.Join(lines, "\n"),
	)
	res, _, err := aiclient.CompleteWithFallback(ctx, s.store, chat, s.aiLimiter, aiSt, tagging.ChatRequest{
		System: "你是专业音乐编辑，只返回严格 JSON。",
		User:   prompt,
		Format: "json_object",
	}, "daily_discovery_reasons")
	if err != nil {
		return items
	}
	var parsed struct {
		Reasons []struct {
			Index  int    `json:"index"`
			Reason string `json:"reason"`
		} `json:"reasons"`
	}
	if err := json.Unmarshal([]byte(extractJSONBlock(res.Content)), &parsed); err != nil {
		return items
	}
	for _, r := range parsed.Reasons {
		if r.Index >= 0 && r.Index < len(items) && strings.TrimSpace(r.Reason) != "" {
			items[r.Index].Reason = strings.TrimSpace(r.Reason)
		}
	}
	return items
}

func selectSharedQuotaItems(backlog, explore []storage.DailyDiscoveryItem, quota int) []storage.DailyDiscoveryItem {
	if quota <= 0 {
		return nil
	}
	out := make([]storage.DailyDiscoveryItem, 0, quota)
	// Prioritize newest backlog releases while leaving room for at least 1 explore item when quota >= 2.
	maxBacklog := quota
	if len(explore) > 0 && quota >= 2 {
		maxBacklog = quota - 1
	}
	bi, ei := 0, 0
	for bi < len(backlog) && len(out) < maxBacklog {
		out = append(out, backlog[bi])
		bi++
	}
	for ei < len(explore) && len(out) < quota {
		out = append(out, explore[ei])
		ei++
	}
	for bi < len(backlog) && len(out) < quota {
		out = append(out, backlog[bi])
		bi++
	}
	return out
}

func extractJSONBlock(raw string) string {
	s := strings.TrimSpace(raw)
	if start := strings.Index(s, "{"); start >= 0 {
		if end := strings.LastIndex(s, "}"); end > start {
			return s[start : end+1]
		}
	}
	return s
}

func formatMonthLabel(isoDate string) string {
	if len(isoDate) >= 7 {
		parts := strings.Split(isoDate[:7], "-")
		if len(parts) == 2 {
			m := strings.TrimLeft(parts[1], "0")
			if m == "" {
				m = parts[1]
			}
			return parts[0] + "年" + m + "月"
		}
	}
	return "近期"
}

func (s *Service) coverDir() string {
	if strings.TrimSpace(s.dataDir) == "" {
		return ""
	}
	return filepath.Join(s.dataDir, "daily-discovery-covers")
}

func (s *Service) cacheItemCover(ctx context.Context, itemID int64, rawURL string) {
	dir := s.coverDir()
	if dir == "" || !safeHTTPURL(rawURL) {
		return
	}
	ua := "032-Music-Server/dev (" + appmeta.RepoURL + ")"
	if s.userAgent != nil && strings.TrimSpace(s.userAgent()) != "" {
		ua = s.userAgent()
	}
	var img netfetch.Image
	var err error
	if s.allowPrivateCover {
		img, err = downloadCoverPrivateForTest(ctx, s.imageHTTP, rawURL, ua)
	} else {
		img, err = netfetch.DownloadImage(ctx, s.imageHTTP, nil, "daily-discovery-cover", rawURL, ua)
	}
	if err != nil {
		return
	}
	name := fmt.Sprintf("%d%s", itemID, img.Ext)
	if _, err := netfetch.WriteCacheFile(dir, name, img.Data); err != nil {
		return
	}
	_ = s.store.UpdateDailyDiscoveryItemCover(ctx, itemID, img.Ext)
}

func downloadCoverPrivateForTest(ctx context.Context, client *http.Client, rawURL, ua string) (netfetch.Image, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return netfetch.Image{}, err
	}
	req.Header.Set("User-Agent", ua)
	resp, err := client.Do(req)
	if err != nil {
		return netfetch.Image{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return netfetch.Image{}, fmt.Errorf("cover HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil || len(data) == 0 {
		return netfetch.Image{}, errors.New("empty cover")
	}
	mimeType := http.DetectContentType(data)
	ext := map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}[mimeType]
	if ext == "" {
		return netfetch.Image{}, errors.New("unsupported image")
	}
	return netfetch.Image{Data: data, MIME: mimeType, Ext: ext}, nil
}

func validCoverExt(ext string) bool {
	switch ext {
	case ".jpg", ".png", ".gif", ".webp":
		return true
	default:
		return false
	}
}

// CachedCover returns the local cached cover file path for a daily discovery item,
// strictly allowlisting cover_ext on read to prevent path traversal from tampered DB rows.
func (s *Service) CachedCover(ctx context.Context, itemID int64) (string, error) {
	dir := s.coverDir()
	if dir == "" || itemID <= 0 {
		return "", sql.ErrNoRows
	}
	item, err := s.store.DailyDiscoveryItemByID(ctx, itemID)
	if err != nil {
		return "", err
	}
	if validCoverExt(item.CoverExt) {
		name := fmt.Sprintf("%d%s", item.ID, item.CoverExt)
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if item.CoverURL != "" {
		s.cacheItemCover(ctx, item.ID, item.CoverURL)
		item, err = s.store.DailyDiscoveryItemByID(ctx, itemID)
		if err == nil && validCoverExt(item.CoverExt) {
			name := fmt.Sprintf("%d%s", item.ID, item.CoverExt)
			p := filepath.Join(dir, name)
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
		}
	}
	return "", os.ErrNotExist
}
