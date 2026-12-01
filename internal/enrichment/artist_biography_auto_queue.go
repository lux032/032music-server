package enrichment

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/lux032/032music-server/internal/storage"
)

const (
	artistBiographyAutoQueueMaxAttempts    = 3
	artistBiographyAutoQueuePace           = 300 * time.Millisecond
	artistBiographyAutoQueueItemTimeout    = 60 * time.Second
	artistBiographyAutoQueueErrorRetryWait = 5 * time.Second
)

// ArtistBiographyAutoQueueStatus exposes live status of the persistent async
// post-confirmation biography backfill worker to the admin UI.
type ArtistBiographyAutoQueueStatus struct {
	Pending       int    `json:"pending"`
	Running       int    `json:"running"`
	Failed        int    `json:"failed"`
	CurrentArtist string `json:"currentArtist,omitempty"`
	Processed     int    `json:"processed"`
	Filled        int    `json:"filled"`
	Missing       int    `json:"missing"`
	Skipped       int    `json:"skipped"`
	Errored       int    `json:"errored"`
}

type artistBiographyAutoQueueState struct {
	mu               sync.Mutex
	workerRunning    bool
	wakeRequested    bool
	workerGen        uint64
	strandedArtistID int64
	retryTimer       *time.Timer
	currentArtist    string
	processed        int
	filled           int
	missing          int
	skipped          int
	errored          int
	retryBackoff     func(attempt int) time.Duration
	testItemHook     func(artistID int64)
}

func newArtistBiographyAutoQueueState() *artistBiographyAutoQueueState {
	return &artistBiographyAutoQueueState{
		retryBackoff: defaultAutoBiographyRetryBackoff,
	}
}

func defaultAutoBiographyRetryBackoff(attempt int) time.Duration {
	switch attempt {
	case 0:
		return 1 * time.Minute
	case 1:
		return 5 * time.Minute
	default:
		return 15 * time.Minute
	}
}

func (m *Manager) ensureAutoBiographyQueue() *artistBiographyAutoQueueState {
	if m.autoBioQueue == nil {
		m.autoBioQueue = newArtistBiographyAutoQueueState()
	}
	return m.autoBioQueue
}

// ActiveBiographySourceCooldownForArtist reports the user-facing Chinese name
// of a biography source currently in shared rate-limit cooldown ONLY if that
// source is enabled and actually applies to artistID's confirmed identity.
func (m *Manager) ActiveBiographySourceCooldownForArtist(ctx context.Context, artistID int64) (string, bool) {
	canonicalID, err := m.store.CanonicalArtistID(ctx, artistID)
	if err != nil {
		return "", false
	}
	identity, err := m.store.ArtistBiographySource(ctx, canonicalID)
	if err != nil {
		return "", false
	}
	settings, err := m.store.BiographySettings(ctx)
	if err != nil {
		return "", false
	}
	if identity.Source == "musicbrainz" {
		if settings.WikipediaEnabled {
			for _, src := range []string{"musicbrainz", "wikidata", "wikipedia"} {
				if m.checkSourceCooldown(src) != nil {
					return noticeSourceName(src), true
				}
			}
		} else if settings.AIWebFallbackEnabled {
			if m.checkSourceCooldown("musicbrainz") != nil {
				return noticeSourceName("musicbrainz"), true
			}
		}
	}
	if lastFMSetting, lErr := m.store.MetadataSourceSetting(ctx, "lastfm"); lErr == nil && lastFMSetting.Enabled && lastFMSetting.APIKey != "" {
		if m.checkSourceCooldown("lastfm") != nil {
			return noticeSourceName("lastfm"), true
		}
	}
	return "", false
}

// QueueAutoConfirmedArtistBiography idempotently enqueues a newly confirmed-
// identity artist (across any role: performer, album artist, or pure backstage
// credit) into the persistent async biography queue and wakes the drain-on-
// demand background worker. Uses a non-canceled context derived from ctx so
// caller disconnection cannot drop an already-committed identity confirmation.
func (m *Manager) QueueAutoConfirmedArtistBiography(ctx context.Context, artistID int64, triggerSource string) bool {
	if artistID <= 0 {
		return false
	}
	dbCtx := context.Background()
	if ctx != nil {
		dbCtx = context.WithoutCancel(ctx)
	}
	enqueued, err := m.store.EnqueueArtistBiographyAutoQueue(dbCtx, artistID, triggerSource)
	if err != nil {
		m.logger.Warn("enqueue artist biography auto queue", "artistId", artistID, "trigger", triggerSource, "error", err)
		return false
	}
	if !enqueued {
		return false
	}
	m.WakeAutoBiographyQueue()
	return true
}

// WakeAutoBiographyQueue starts the drain-on-demand background biography worker
// if not already running and baseCtx is still live.
func (m *Manager) WakeAutoBiographyQueue() {
	if m.baseCtx.Err() != nil {
		return
	}
	q := m.ensureAutoBiographyQueue()
	q.mu.Lock()
	if q.retryTimer != nil {
		q.retryTimer.Stop()
		q.retryTimer = nil
	}
	if q.workerRunning {
		q.wakeRequested = true
		q.mu.Unlock()
		return
	}
	q.workerGen++
	gen := q.workerGen
	q.workerRunning = true
	q.wakeRequested = false
	q.mu.Unlock()

	m.goBackground("artist-biography-auto-queue", func() {
		m.runArtistBiographyAutoQueue(gen)
	})
}

func (m *Manager) scheduleAutoBioRetryLocked(q *artistBiographyAutoQueueState, delay time.Duration) {
	if m.baseCtx.Err() != nil {
		return
	}
	if delay < 50*time.Millisecond {
		delay = 50 * time.Millisecond
	}
	if q.retryTimer != nil {
		q.retryTimer.Stop()
	}
	q.retryTimer = time.AfterFunc(delay, func() {
		if m.baseCtx.Err() == nil {
			m.WakeAutoBiographyQueue()
		}
	})
}

// ArtistBiographyAutoQueueStatus returns current persistent backlog counts and
// live session metrics for the admin workbench status chip.
func (m *Manager) ArtistBiographyAutoQueueStatus(ctx context.Context) ArtistBiographyAutoQueueStatus {
	out := ArtistBiographyAutoQueueStatus{}
	if stats, err := m.store.ArtistBiographyAutoQueueStats(ctx); err == nil {
		out.Pending = stats.Pending
		out.Running = stats.Running
		out.Failed = stats.Failed
	}
	q := m.ensureAutoBiographyQueue()
	q.mu.Lock()
	out.CurrentArtist = q.currentArtist
	out.Processed = q.processed
	out.Filled = q.filled
	out.Missing = q.missing
	out.Skipped = q.skipped
	out.Errored = q.errored
	q.mu.Unlock()
	return out
}

// RetryFailedArtistBiographyAutoQueueItem retries a single failed biography
// auto-queue row using a status='failed' guard and wakes the background worker
// when the row transitions back to pending.
func (m *Manager) RetryFailedArtistBiographyAutoQueueItem(ctx context.Context, artistID int64) (storage.AutoQueueActionResult, error) {
	res, err := m.store.RetryFailedArtistBiographyAutoQueueItem(ctx, artistID)
	if err != nil {
		return res, err
	}
	if res.Matched {
		m.WakeAutoBiographyQueue()
	}
	return res, nil
}

// RetryFailedArtistBiographyAutoQueueItems retries the explicitly specified
// failed biography auto-queue items (1..100 IDs) and wakes the worker if any
// row transitioned to pending.
func (m *Manager) RetryFailedArtistBiographyAutoQueueItems(ctx context.Context, artistIDs []int64) (int64, error) {
	affected, err := m.store.RetryFailedArtistBiographyAutoQueueItems(ctx, artistIDs)
	if err != nil {
		return 0, err
	}
	if affected > 0 {
		m.WakeAutoBiographyQueue()
	}
	return affected, nil
}

// DismissFailedArtistBiographyAutoQueueItem removes a single failed biography
// auto-queue row with a status='failed' state guard.
func (m *Manager) DismissFailedArtistBiographyAutoQueueItem(ctx context.Context, artistID int64) (storage.AutoQueueActionResult, error) {
	return m.store.DismissFailedArtistBiographyAutoQueueItem(ctx, artistID)
}

// ClearFailedArtistBiographyAutoQueueItems removes the explicitly specified
// failed biography auto-queue rows (1..100 IDs) with a status='failed' guard.
func (m *Manager) ClearFailedArtistBiographyAutoQueueItems(ctx context.Context, artistIDs []int64) (int64, error) {
	return m.store.ClearFailedArtistBiographyAutoQueueItems(ctx, artistIDs)
}

func (m *Manager) retryAutoBioDBTransition(fn func() error) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = fn(); err == nil {
			return nil
		}
		if m.baseCtx.Err() != nil {
			return err
		}
		if m.sleep(m.baseCtx, time.Duration(attempt+1)*50*time.Millisecond) != nil {
			return err
		}
	}
	return err
}

// handoffAutoBioWriteError attempts to release a claimed running row after a
// DB write failure, retains strandedArtistID if the release also fails so the
// next wake repairs it before claiming new work, and atomically either honors
// a concurrent wakeRequested or transitions workerRunning=false with a retry
// timer under the same lock. Returns true when the worker loop should continue.
func (m *Manager) handoffAutoBioWriteError(q *artistBiographyAutoQueueState, artistID int64) bool {
	if m.baseCtx.Err() != nil {
		return false
	}
	relErr := m.store.ReleaseArtistBiographyAutoQueueItem(m.baseCtx, artistID)
	if relErr != nil {
		m.logger.Warn("release stranded artist biography auto queue item", "artistId", artistID, "error", relErr)
	}
	q.mu.Lock()
	if relErr != nil {
		q.strandedArtistID = artistID
	} else if q.strandedArtistID == artistID {
		q.strandedArtistID = 0
	}
	if relErr == nil && q.wakeRequested {
		q.wakeRequested = false
		q.mu.Unlock()
		return m.sleep(m.baseCtx, artistBiographyAutoQueuePace) == nil
	}
	q.currentArtist = ""
	q.workerRunning = false
	m.scheduleAutoBioRetryLocked(q, artistBiographyAutoQueueErrorRetryWait)
	q.mu.Unlock()
	return false
}

func (m *Manager) runArtistBiographyAutoQueue(gen uint64) {
	q := m.ensureAutoBiographyQueue()
	defer func() {
		q.mu.Lock()
		if q.workerGen == gen && q.workerRunning {
			q.currentArtist = ""
			q.workerRunning = false
		}
		q.mu.Unlock()
	}()

	for {
		if m.baseCtx.Err() != nil {
			return
		}
		q.mu.Lock()
		q.wakeRequested = false
		stranded := q.strandedArtistID
		q.mu.Unlock()

		// Repair any claim left running by a prior DB outage before resuming claims.
		if stranded > 0 {
			if relErr := m.store.ReleaseArtistBiographyAutoQueueItem(m.baseCtx, stranded); relErr != nil {
				m.logger.Warn("retry release stranded artist biography auto queue item", "artistId", stranded, "error", relErr)
				q.mu.Lock()
				q.currentArtist = ""
				q.workerRunning = false
				m.scheduleAutoBioRetryLocked(q, artistBiographyAutoQueueErrorRetryWait)
				q.mu.Unlock()
				return
			}
			q.mu.Lock()
			if q.strandedArtistID == stranded {
				q.strandedArtistID = 0
			}
			q.mu.Unlock()
		}

		item, err := m.store.ClaimNextArtistBiographyAutoQueueItem(m.baseCtx)
		if errors.Is(err, sql.ErrNoRows) {
			stats, statsErr := m.store.ArtistBiographyAutoQueueStats(m.baseCtx)
			q.mu.Lock()
			if q.wakeRequested {
				q.wakeRequested = false
				q.mu.Unlock()
				continue
			}
			if statsErr == nil && stats.ReadyPending > 0 {
				q.mu.Unlock()
				continue
			}
			q.currentArtist = ""
			q.workerRunning = false
			if statsErr != nil {
				m.logger.Warn("load artist biography auto queue stats", "error", statsErr)
				m.scheduleAutoBioRetryLocked(q, artistBiographyAutoQueueErrorRetryWait)
			} else if stats.NextRetryAt != "" && m.baseCtx.Err() == nil {
				if nextAt, parseErr := time.Parse(time.RFC3339Nano, stats.NextRetryAt); parseErr == nil {
					m.scheduleAutoBioRetryLocked(q, time.Until(nextAt)+50*time.Millisecond)
				} else {
					m.scheduleAutoBioRetryLocked(q, artistBiographyAutoQueueErrorRetryWait)
				}
			}
			q.mu.Unlock()
			return
		}
		if err != nil {
			m.logger.Warn("claim artist biography auto queue item", "error", err)
			q.mu.Lock()
			wake := q.wakeRequested
			q.wakeRequested = false
			if !wake {
				q.currentArtist = ""
				q.workerRunning = false
				m.scheduleAutoBioRetryLocked(q, artistBiographyAutoQueueErrorRetryWait)
				q.mu.Unlock()
				return
			}
			q.mu.Unlock()
			if m.sleep(m.baseCtx, artistBiographyAutoQueuePace) != nil {
				return
			}
			continue
		}

		q.mu.Lock()
		q.currentArtist = item.ArtistName
		hook := q.testItemHook
		backoffFn := q.retryBackoff
		q.mu.Unlock()

		if hook != nil {
			hook(item.ArtistID)
		}

		outcome, errText, rate := m.processAutoQueuedArtistBiography(m.baseCtx, item)
		if m.baseCtx.Err() != nil {
			// Leave row running so startup recovery resets it to pending cleanly.
			return
		}

		if rate != nil && rate.CooldownOnly {
			if backoffFn == nil {
				backoffFn = defaultAutoBiographyRetryBackoff
			}
			delay := backoffFn(item.Attempts)
			if rate.RetryAfter > delay {
				delay = rate.RetryAfter
			}
			if shared := m.sourceBlockedUntil(rate.Source); shared.After(m.clockNow()) {
				if d := shared.Sub(m.clockNow()); d > delay {
					delay = d
				}
			}
			if errText == "" {
				errText = rate.Error()
			}
			sanitized := RedactSourceError(errors.New(errText)).Error()
			var requeued bool
			if deferErr := m.retryAutoBioDBTransition(func() error {
				var e error
				requeued, e = m.store.DeferArtistBiographyAutoQueueItem(m.baseCtx, item.ArtistID, item.Revision, delay, sanitized)
				return e
			}); deferErr != nil {
				m.logger.Warn("defer artist biography auto queue item", "artistId", item.ArtistID, "error", deferErr)
				if m.handoffAutoBioWriteError(q, item.ArtistID) {
					continue
				}
				return
			}
			if requeued {
				continue
			}
		} else if rate != nil || outcome == "failed" {
			if backoffFn == nil {
				backoffFn = defaultAutoBiographyRetryBackoff
			}
			delay := backoffFn(item.Attempts)
			if rate != nil {
				if rate.RetryAfter > delay {
					delay = rate.RetryAfter
				}
				if shared := m.sourceBlockedUntil(rate.Source); shared.After(m.clockNow()) {
					if d := shared.Sub(m.clockNow()); d > delay {
						delay = d
					}
				}
				if errText == "" {
					errText = rate.Error()
				}
			}
			sanitized := RedactSourceError(errors.New(errText)).Error()
			var terminalFail bool
			if retryErr := m.retryAutoBioDBTransition(func() error {
				var e error
				terminalFail, e = m.store.RetryArtistBiographyAutoQueueItem(m.baseCtx, item.ArtistID, item.Revision, delay, artistBiographyAutoQueueMaxAttempts, sanitized)
				return e
			}); retryErr != nil {
				m.logger.Warn("retry artist biography auto queue item", "artistId", item.ArtistID, "error", retryErr)
				if m.handoffAutoBioWriteError(q, item.ArtistID) {
					continue
				}
				return
			}
			if terminalFail {
				q.mu.Lock()
				q.processed++
				q.errored++
				q.mu.Unlock()
			}
		} else {
			var requeued bool
			if compErr := m.retryAutoBioDBTransition(func() error {
				var e error
				requeued, e = m.store.CompleteArtistBiographyAutoQueueItem(m.baseCtx, item.ArtistID, item.Revision)
				return e
			}); compErr != nil {
				m.logger.Warn("complete artist biography auto queue item", "artistId", item.ArtistID, "error", compErr)
				if m.handoffAutoBioWriteError(q, item.ArtistID) {
					continue
				}
				return
			}
			if requeued {
				// Identity changed while this item was running; re-run immediately.
				continue
			}
			q.mu.Lock()
			q.processed++
			switch outcome {
			case "filled":
				q.filled++
			case "missing":
				q.missing++
			default:
				q.skipped++
			}
			q.mu.Unlock()
		}

		if m.sleep(m.baseCtx, artistBiographyAutoQueuePace) != nil {
			return
		}
	}
}

func (m *Manager) transferMergedAutoBioItem(ctx context.Context, item storage.ArtistBiographyAutoQueueItem, fallbackReason string) (outcome, errText string, rate *RateLimitError) {
	canonicalID, cErr := m.store.CanonicalArtistID(ctx, item.ArtistID)
	if errors.Is(cErr, sql.ErrNoRows) {
		return "skipped", fallbackReason, nil
	}
	if cErr != nil {
		return "failed", cErr.Error(), nil
	}
	if canonicalID > 0 && canonicalID != item.ArtistID {
		if _, enqErr := m.store.EnqueueArtistBiographyAutoQueueWithOptions(context.WithoutCancel(ctx), canonicalID, item.TriggerSource, item.ForceRefresh); enqErr != nil {
			return "failed", enqErr.Error(), nil
		}
		return "skipped", "已随合并迁移至规范艺人", nil
	}
	return "skipped", fallbackReason, nil
}

func (m *Manager) processAutoQueuedArtistBiography(ctx context.Context, item storage.ArtistBiographyAutoQueueItem) (outcome, errText string, rate *RateLimitError) {
	if _, err := m.store.ArtistBiographyAutoQueueSubject(ctx, item.ArtistID); errors.Is(err, sql.ErrNoRows) {
		return m.transferMergedAutoBioItem(ctx, item, "状态已变化（已合并或已有人工简介）")
	} else if err != nil {
		return "failed", err.Error(), nil
	}

	settings, err := m.store.BiographySettings(ctx)
	if err != nil {
		return "failed", err.Error(), nil
	}
	languages := languageList(settings.PreferredLanguages, settings.EnglishFallback)
	if len(languages) == 0 && !settings.AITranslateEnabled && !settings.AIWebFallbackEnabled {
		return "skipped", "未配置简介语言", nil
	}
	targetTag := resolveTargetLanguageTag(settings)
	if len(languages) == 0 && targetTag != "" {
		languages = []string{normalizeBioShortLanguage(targetTag)}
	}
	lastFMSetting, lastFMErr := m.store.MetadataSourceSetting(ctx, "lastfm")
	if lastFMErr != nil {
		return "failed", lastFMErr.Error(), nil
	}
	wikipediaEnabled := settings.WikipediaEnabled
	lastFMEnabled := lastFMSetting.Enabled && lastFMSetting.APIKey != ""
	aiWebEnabled := settings.AIWebFallbackEnabled
	if !wikipediaEnabled && !lastFMEnabled && !aiWebEnabled && !settings.AITranslateEnabled {
		return "skipped", "所有简介来源均已禁用或未配置密钥", nil
	}

	identity, identityErr := m.store.ArtistBiographySource(ctx, item.ArtistID)
	if errors.Is(identityErr, sql.ErrNoRows) {
		return "skipped", "无已确认外部身份", nil
	}
	if identityErr != nil {
		return "failed", identityErr.Error(), nil
	}
	if identity.Source != "musicbrainz" && !lastFMEnabled && !aiWebEnabled && !settings.AITranslateEnabled {
		return "skipped", "仅确认 Last.fm 身份且未启用可用来源", nil
	}

	wikipediaNeeded := identity.Source == "musicbrainz" && wikipediaEnabled
	lastFMNeeded := lastFMEnabled
	aiTranslateNeeded := settings.AITranslateEnabled && targetTag != ""
	aiWebNeeded := aiWebEnabled && targetTag != ""
	if !item.ForceRefresh {
		wikipediaNeeded = wikipediaNeeded && m.biographySourceNeedsRefresh(ctx, item.ArtistID, "wikipedia", languages, settings.CacheDays)
		lastFMNeeded = lastFMNeeded && m.biographySourceNeedsRefresh(ctx, item.ArtistID, "lastfm", languages, settings.CacheDays)
		if aiTranslateNeeded {
			fresh, _ := m.store.ArtistBiographyFresh(ctx, item.ArtistID, "ai_translated", targetTag, settings.CacheDays)
			if fresh {
				aiTranslateNeeded = false
			} else if !wikipediaNeeded && !lastFMNeeded {
				hasSource, hasErr := m.store.ArtistHasTranslatableBiography(ctx, item.ArtistID)
				if hasErr != nil {
					return "failed", hasErr.Error(), nil
				}
				aiTranslateNeeded = hasSource
			}
		}
		if aiWebNeeded {
			fresh, _ := m.store.ArtistBiographyFresh(ctx, item.ArtistID, "ai_web", targetTag, settings.CacheDays)
			aiWebNeeded = !fresh
		}
		if !wikipediaNeeded && !lastFMNeeded && !aiTranslateNeeded && !aiWebNeeded {
			return "skipped", "", nil
		}
	}

	// Pre-check shared source cooldowns so we defer cleanly without consuming
	// retry attempts or issuing doomed partial fetches.
	if wikipediaNeeded {
		for _, src := range []string{"musicbrainz", "wikidata", "wikipedia"} {
			if rateErr := asRateLimited(m.checkSourceCooldown(src)); rateErr != nil {
				return "", rateErr.Error(), rateErr
			}
		}
	} else if aiWebNeeded && identity.Source == "musicbrainz" {
		if rateErr := asRateLimited(m.checkSourceCooldown("musicbrainz")); rateErr != nil {
			return "", rateErr.Error(), rateErr
		}
	}
	if lastFMNeeded {
		if rateErr := asRateLimited(m.checkSourceCooldown("lastfm")); rateErr != nil {
			return "", rateErr.Error(), rateErr
		}
	}

	itemCtx, cancel := context.WithTimeout(ctx, artistBiographyAutoQueueItemTimeout)
	defer cancel()
	if err = m.refreshArtistBiographies(itemCtx, item.ArtistID, item.ForceRefresh, nil, BiographyRefreshOptions{}); err != nil {
		if rateErr := asRateLimited(err); rateErr != nil {
			return "", rateErr.Error(), rateErr
		}
		if errors.Is(err, storage.ErrArtistBiographyBackfillState) || errors.Is(err, sql.ErrNoRows) {
			// If the artist merged while the fetch was in flight, transfer the
			// refresh to its new canonical target before retiring this row.
			return m.transferMergedAutoBioItem(ctx, item, err.Error())
		}
		if errors.Is(err, ErrNoBiographyLanguages) {
			return "skipped", err.Error(), nil
		}
		return "failed", err.Error(), nil
	}
	found, err := m.store.ArtistBiographyFoundExists(ctx, item.ArtistID)
	if err != nil {
		return "failed", err.Error(), nil
	}
	if !found {
		return "missing", "", nil
	}
	return "filled", "", nil
}
