package telegram

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/lux032/032music-server/internal/scanner"
	"github.com/lux032/032music-server/internal/storage"
)

const (
	idleRecheck          = 30 * time.Minute
	notReadyRecheck      = 10 * time.Minute
	errorRecheck         = time.Minute
	minSendInterval      = 1100 * time.Millisecond
	minRetryDelay        = time.Minute
	maxRetryDelay        = time.Hour
	minRateLimitDelay    = 5 * time.Second
	maxTransientAttempts = 8
	ackTimeout           = 5 * time.Second
	testNotificationBody = "032 Music Server 测试通知：Telegram 新音乐入库推送配置正常。"
)

// Sender abstracts Client.SendMessage for deterministic unit tests.
type Sender interface {
	SendMessage(ctx context.Context, req SendMessageRequest) error
}

// Service owns album-level ingest notification enqueueing and the SQLite
// outbox delivery worker.
type Service struct {
	store           *storage.Store
	logger          *slog.Logger
	newClient       func(token, baseURL string) Sender
	now             func() time.Time
	minSendInterval time.Duration

	wake chan struct{}
	wg   sync.WaitGroup

	mu         sync.Mutex
	lastSentAt time.Time
}

func NewService(store *storage.Store, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		store:  store,
		logger: logger,
		newClient: func(token, baseURL string) Sender {
			return NewClient(token, baseURL)
		},
		now:             time.Now,
		minSendInterval: minSendInterval,
		wake:            make(chan struct{}, 1),
	}
}

// SetClientFactory overrides the Telegram API client factory (for tests).
func (s *Service) SetClientFactory(factory func(token, baseURL string) Sender) {
	if factory != nil {
		s.newClient = factory
	}
}

// SetClock overrides the wall clock (for tests).
func (s *Service) SetClock(now func() time.Time) {
	if now != nil {
		s.now = now
	}
}

// SetMinSendInterval overrides pacing between consecutive messages (for tests).
func (s *Service) SetMinSendInterval(d time.Duration) {
	s.minSendInterval = d
}

// Start runs the outbox worker until ctx is cancelled.
func (s *Service) Start(ctx context.Context) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.run(ctx)
	}()
}

// Wait blocks until the background worker has stopped.
func (s *Service) Wait() { s.wg.Wait() }

// Wake signals the worker to check the outbox immediately.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) run(ctx context.Context) {
	for {
		delay := s.Flush(ctx)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// HandleScanIngest turns a completed scan's newly added tracks into album-level
// or batch-collapsed pure-text outbox messages when notifications are enabled.
// It is invoked synchronously before scan exclusivity is released so album
// summaries are snapshotted atomically and persisted before shutdown.
func (s *Service) HandleScanIngest(ctx context.Context, delta scanner.IngestDelta) {
	if len(delta.Albums) == 0 {
		return
	}
	cfg, err := s.store.TelegramDeliveryConfig(ctx)
	if err != nil {
		s.logger.Warn("load telegram delivery config failed", "error", err)
		return
	}
	if !cfg.Enabled || cfg.BotToken == "" || cfg.ChatID == "" {
		return
	}

	albumIDs := make([]int64, 0, len(delta.Albums))
	for _, a := range delta.Albums {
		if a.AlbumID > 0 && a.AddedTracks > 0 {
			albumIDs = append(albumIDs, a.AlbumID)
		}
	}
	if len(albumIDs) == 0 {
		return
	}

	threshold := cfg.BatchCollapseThreshold
	if threshold <= 0 {
		threshold = storage.TelegramDefaultBatchCollapseThreshold
	}
	includeAudioSpec := len(albumIDs) <= threshold

	summaries, err := s.store.TelegramAlbumSummariesByIDs(ctx, albumIDs, includeAudioSpec)
	if err != nil {
		s.logger.Warn("load album summaries for telegram notification failed", "error", err)
		return
	}

	digests := make([]AlbumDigest, 0, len(delta.Albums))
	for _, a := range delta.Albums {
		sum, ok := summaries[a.AlbumID]
		if !ok || sum.TotalTracks <= 0 {
			continue
		}
		digests = append(digests, AlbumDigest{
			AlbumID:        a.AlbumID,
			Title:          sum.Title,
			Artist:         sum.Artist,
			Year:           sum.Year,
			AddedTracks:    a.AddedTracks,
			TotalTracks:    sum.TotalTracks,
			NewAlbum:       a.NewAlbum,
			Formats:        sum.Formats,
			MaxSampleRate:  sum.MaxSampleRate,
			MaxBitDepth:    sum.MaxBitDepth,
			MaxBitrateKbps: sum.MaxBitrateKbps,
		})
	}
	if len(digests) == 0 {
		return
	}

	var outboxItems []storage.TelegramOutboxInput
	if len(digests) <= threshold {
		outboxItems = make([]storage.TelegramOutboxInput, 0, len(digests))
		for _, d := range digests {
			outboxItems = append(outboxItems, storage.TelegramOutboxInput{
				ScanJobID:   delta.ScanJobID,
				Kind:        "album",
				AlbumID:     d.AlbumID,
				MessageText: FormatAlbumMessage(d),
			})
		}
	} else {
		outboxItems = []storage.TelegramOutboxInput{{
			ScanJobID:   delta.ScanJobID,
			Kind:        "summary",
			MessageText: FormatBatchSummaryMessage(digests),
		}}
	}

	enqueued, err := s.store.EnqueueTelegramNotificationsIfEnabled(ctx, cfg.UpdatedAt, outboxItems, s.now())
	if err != nil {
		s.logger.Warn("enqueue telegram notifications failed", "scanJobId", delta.ScanJobID, "error", err)
		return
	}
	if enqueued {
		s.Wake()
	}
}

// SendTestMessage immediately sends a pure-text verification message using one
// atomic snapshot of the currently saved Telegram settings and records the result.
func (s *Service) SendTestMessage(ctx context.Context) error {
	cfg, err := s.store.TelegramDeliveryConfig(ctx)
	if err != nil {
		return err
	}
	if cfg.BotToken == "" {
		return errors.New("请先保存有效的 Bot Token")
	}
	if cfg.ChatID == "" {
		return errors.New("请先保存目标 Chat ID")
	}
	baseURL, err := ValidateAPIBaseURL(cfg.APIBaseURL)
	if err != nil {
		return err
	}

	client := s.newClient(cfg.BotToken, baseURL)
	sendErr := client.SendMessage(ctx, SendMessageRequest{
		ChatID:          cfg.ChatID,
		Text:            testNotificationBody,
		MessageThreadID: cfg.MessageThreadID,
	})
	now := s.now()
	if sendErr != nil {
		redacted := RedactToken(sendErr.Error(), cfg.BotToken)
		_ = s.store.RecordTelegramError(ctx, redacted, now)
		return errors.New(redacted)
	}
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ackTimeout)
	defer cancel()
	_ = s.store.RecordTelegramSendSuccess(ackCtx, now)
	return nil
}

// Flush processes due outbox items and returns how long the worker should wait
// before checking again. Exported for deterministic tests.
func (s *Service) Flush(ctx context.Context) time.Duration {
	for {
		if ctx.Err() != nil {
			return idleRecheck
		}
		cfg, err := s.store.TelegramDeliveryConfig(ctx)
		if err != nil {
			s.logger.Warn("load telegram delivery config failed", "error", err)
			return errorRecheck
		}
		if !cfg.Enabled || cfg.BotToken == "" || cfg.ChatID == "" {
			return notReadyRecheck
		}
		now := s.now()
		if !cfg.CooldownUntil.IsZero() && cfg.CooldownUntil.After(now) {
			return clampWait(cfg.CooldownUntil.Sub(now))
		}

		item, ok, err := s.store.NextDueTelegramNotification(ctx, now)
		if err != nil {
			s.logger.Warn("read telegram outbox failed", "error", err)
			return errorRecheck
		}
		if !ok {
			nextAt, hasNext, nextErr := s.store.NextTelegramAttemptAt(ctx)
			if nextErr != nil {
				return errorRecheck
			}
			if !hasNext {
				return idleRecheck
			}
			return clampWait(nextAt.Sub(now))
		}

		if pace := s.pacingWait(now); pace > 0 {
			timer := time.NewTimer(pace)
			select {
			case <-ctx.Done():
				timer.Stop()
				return idleRecheck
			case <-timer.C:
			}
			// Re-read config after pacing so a disable/clear/destination change
			// immediately stops sends under stale settings.
			cfg, err = s.store.TelegramDeliveryConfig(ctx)
			if err != nil {
				s.logger.Warn("reload telegram delivery config failed", "error", err)
				return errorRecheck
			}
			if !cfg.Enabled || cfg.BotToken == "" || cfg.ChatID == "" {
				return notReadyRecheck
			}
			now = s.now()
			if !cfg.CooldownUntil.IsZero() && cfg.CooldownUntil.After(now) {
				return clampWait(cfg.CooldownUntil.Sub(now))
			}
		}

		baseURL, valErr := ValidateAPIBaseURL(cfg.APIBaseURL)
		if valErr != nil {
			if recErr := s.store.RecordTelegramError(ctx, RedactToken(valErr.Error(), cfg.BotToken), s.now()); recErr != nil {
				s.logger.Warn("record telegram config error failed", "error", recErr)
			}
			return notReadyRecheck
		}

		client := s.newClient(cfg.BotToken, baseURL)
		sendErr := client.SendMessage(ctx, SendMessageRequest{
			ChatID:          cfg.ChatID,
			Text:            item.MessageText,
			MessageThreadID: cfg.MessageThreadID,
		})
		sentAt := s.now()
		s.markSent(sentAt)

		if sendErr == nil {
			ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ackTimeout)
			ackErr := s.store.CompleteTelegramNotification(ackCtx, item.ID, sentAt)
			cancel()
			if ackErr != nil {
				s.logger.Warn("complete telegram outbox item failed", "id", item.ID, "error", ackErr)
				return errorRecheck
			}
			continue
		}

		redacted := RedactToken(sendErr.Error(), cfg.BotToken)
		var apiErr *APIError
		if errors.As(sendErr, &apiErr) {
			if apiErr.RateLimited() {
				delay := time.Duration(apiErr.RetryAfter) * time.Second
				if delay < minRateLimitDelay {
					delay = minRateLimitDelay
				}
				deadline := sentAt.Add(delay)
				if err := s.store.RescheduleTelegramRateLimited(ctx, item.ID, deadline, deadline, redacted, sentAt); err != nil {
					s.logger.Warn("persist telegram rate limit failed", "id", item.ID, "error", err)
					return errorRecheck
				}
				return delay
			}
			if apiErr.Permanent() {
				s.logger.Warn("telegram notification permanently failed", "id", item.ID, "error", redacted)
				if err := s.store.FailTelegramNotification(ctx, item.ID, item.Attempts+1, redacted, sentAt); err != nil {
					s.logger.Warn("persist telegram permanent failure failed", "id", item.ID, "error", err)
					return errorRecheck
				}
				return notReadyRecheck
			}
		}

		nextAttempts := item.Attempts + 1
		if nextAttempts >= maxTransientAttempts {
			s.logger.Warn("telegram notification exceeded max retries", "id", item.ID, "attempts", nextAttempts, "error", redacted)
			if err := s.store.FailTelegramNotification(ctx, item.ID, nextAttempts, redacted, sentAt); err != nil {
				s.logger.Warn("persist telegram retry exhaustion failed", "id", item.ID, "error", err)
				return errorRecheck
			}
			continue
		}

		backoff := retryBackoff(nextAttempts)
		s.logger.Warn("telegram notification send failed; will retry", "id", item.ID, "attempts", nextAttempts, "retryIn", backoff.String(), "error", redacted)
		if err := s.store.RescheduleTelegramNotification(ctx, item.ID, nextAttempts, sentAt.Add(backoff), redacted, sentAt); err != nil {
			s.logger.Warn("persist telegram retry backoff failed", "id", item.ID, "error", err)
			return errorRecheck
		}
		// Continue draining any other due rows; if none are due, the next loop
		// iteration computes the earliest pending deadline via NextTelegramAttemptAt.
	}
}

func clampWait(wait time.Duration) time.Duration {
	if wait < time.Second {
		return time.Second
	}
	if wait > idleRecheck {
		return idleRecheck
	}
	return wait
}

func (s *Service) pacingWait(now time.Time) time.Duration {
	if s.minSendInterval <= 0 {
		return 0
	}
	s.mu.Lock()
	last := s.lastSentAt
	s.mu.Unlock()
	if last.IsZero() {
		return 0
	}
	elapsed := now.Sub(last)
	if elapsed >= s.minSendInterval {
		return 0
	}
	return s.minSendInterval - elapsed
}

func (s *Service) markSent(at time.Time) {
	s.mu.Lock()
	s.lastSentAt = at
	s.mu.Unlock()
}

func retryBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := minRetryDelay
	for i := 1; i < attempt; i++ {
		delay *= 2
		if delay >= maxRetryDelay {
			return maxRetryDelay
		}
	}
	return delay
}
