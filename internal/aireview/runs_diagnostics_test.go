package aireview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/aiclient"
	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
)

type capturedLogRecord struct {
	Level slog.Level
	Msg   string
	Attrs map[string]string
}

type capturingLogHandler struct {
	mu      sync.Mutex
	records []capturedLogRecord
}

func (h *capturingLogHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *capturingLogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]string)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, capturedLogRecord{
		Level: r.Level,
		Msg:   r.Message,
		Attrs: attrs,
	})
	h.mu.Unlock()
	return nil
}

func (h *capturingLogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *capturingLogHandler) WithGroup(_ string) slog.Handler      { return h }

func (h *capturingLogHandler) snapshot() []capturedLogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]capturedLogRecord, len(h.records))
	copy(out, h.records)
	return out
}

func waitForRunStatus(t *testing.T, s *storage.Store, runID int64, wantStatus string) storage.AIReviewRun {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := s.AIReviewRunByID(context.Background(), runID)
		if err == nil && cur.Status == wantStatus {
			return cur
		}
		time.Sleep(15 * time.Millisecond)
	}
	cur, _ := s.AIReviewRunByID(context.Background(), runID)
	t.Fatalf("timed out waiting for run %d status=%q, last=%+v", runID, wantStatus, cur)
	return storage.AIReviewRun{}
}

func TestAIReviewRunNonFatalFailureLogsWarnPersistsAndResumesConsistently(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	// Use Concurrency=1 so pass-1 ordering w1 -> w2 -> w3 is deterministic for pause testing.
	aiCfg, err := s.AISettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	aiCfg.Concurrency = 1
	if err = s.SaveAISettings(ctx, aiCfg); err != nil {
		t.Fatal(err)
	}

	w1, _ := s.CreateWork(ctx, storage.WorkInput{Title: "Work One", Type: "anime"})
	w2, _ := s.CreateWork(ctx, storage.WorkInput{Title: "Work Two", Type: "anime"})
	w3, _ := s.CreateWork(ctx, storage.WorkInput{Title: "Work Three", Type: "anime"})

	addCand := func(workID int64, extID, title string) int64 {
		if err := s.ReplaceWorkMatchCandidates(ctx, workID, []storage.WorkMatchCandidate{{
			WorkID: workID, Source: "bangumi", ExternalID: extID, Title: title, Type: "anime", Score: 75,
		}}); err != nil {
			t.Fatal(err)
		}
		cands, _ := s.WorkMatchCandidates(ctx, workID)
		return cands[0].ID
	}
	c1 := addCand(w1.ID, "10001", "Work One JP")
	_ = addCand(w2.ID, "10002", "Work Two JP")
	c3 := addCand(w3.ID, "10003", "Work Three JP")

	var phase atomic.Int32
	phase.Store(1)
	reachedW3 := make(chan struct{}, 1)
	unblockW3 := make(chan struct{})

	logHandler := &capturingLogHandler{}
	svc := New(s, slog.New(logHandler), Options{
		Limiter: aiclient.NewLimiter(6000),
		NewChat: func(storage.AISettings) (tagging.Chat, error) {
			return fakeChat{fn: func(req tagging.ChatRequest) (tagging.ChatResult, error) {
				switch {
				case strings.Contains(req.User, `"Work One"`):
					if phase.Load() == 1 {
						return tagging.ChatResult{}, errors.New("POST https://llm.example/v1?api_key=sk-nonfatal-secret: context deadline exceeded after 30s")
					}
					return tagging.ChatResult{
						Content: fmt.Sprintf(`{"decision":"select","candidateId":%d,"confidence":96,"needWebSearch":false,"searchQuery":"","quote":"","reason":"exact match","evidence":["title"]}`, c1),
						Usage:   storage.AIUsage{Requests: 1},
					}, nil
				case strings.Contains(req.User, `"Work Two"`):
					if phase.Load() == 1 {
						return tagging.ChatResult{}, errors.New("HTTP 429 too many requests from provider")
					}
					return tagging.ChatResult{}, errors.New("HTTP 502 bad gateway on retry")
				case strings.Contains(req.User, `"Work Three"`):
					if phase.Load() == 1 {
						select {
						case reachedW3 <- struct{}{}:
						default:
						}
						<-unblockW3
						return tagging.ChatResult{}, context.Canceled
					}
					return tagging.ChatResult{
						Content: fmt.Sprintf(`{"decision":"select","candidateId":%d,"confidence":96,"needWebSearch":false,"searchQuery":"","quote":"","reason":"exact match","evidence":["title"]}`, c3),
						Usage:   storage.AIUsage{Requests: 1},
					}, nil
				default:
					return tagging.ChatResult{}, fmt.Errorf("unexpected prompt: %s", req.User)
				}
			}}, nil
		},
	})

	run, err := svc.StartRun(ctx, "works", false)
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	// Wait until w1 & w2 have failed and worker reaches w3, then pause.
	select {
	case <-reachedW3:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for worker to reach Work Three")
	}
	if err = svc.PauseRun(ctx, run.ID); err != nil {
		t.Fatalf("PauseRun: %v", err)
	}
	close(unblockW3)

	pausedRun := waitForRunStatus(t, s, run.ID, "paused")
	if pausedRun.Failed != 2 || pausedRun.RecordedFailedCount != 2 || !pausedRun.DetailAvailable {
		t.Fatalf("pausedRun expected Failed=2 RecordedFailedCount=2, got %+v", pausedRun)
	}

	// Verify slog.Warn emitted structured fields with sanitized error for both non-fatal failures.
	logs := logHandler.snapshot()
	warnTargets := map[string]capturedLogRecord{}
	for _, rec := range logs {
		if rec.Level == slog.LevelWarn && rec.Msg == "ai review target failed" {
			key := rec.Attrs["target_kind"] + ":" + rec.Attrs["target_id"]
			warnTargets[key] = rec
		}
	}
	w1Warn, ok1 := warnTargets[fmt.Sprintf("%s:%d", storage.AITargetWorkMatch, w1.ID)]
	w2Warn, ok2 := warnTargets[fmt.Sprintf("%s:%d", storage.AITargetWorkMatch, w2.ID)]
	if !ok1 || !ok2 {
		t.Fatalf("expected slog.Warn for both w1 and w2, got logs=%+v", logs)
	}
	if w1Warn.Attrs["run_id"] != fmt.Sprintf("%d", run.ID) || strings.Contains(w1Warn.Attrs["err"], "sk-nonfatal-secret") || !strings.Contains(w1Warn.Attrs["err"], "[REDACTED]") {
		t.Fatalf("w1 slog.Warn missing sanitized fields: %+v", w1Warn)
	}
	if w2Warn.Attrs["run_id"] != fmt.Sprintf("%d", run.ID) || !strings.Contains(w2Warn.Attrs["err"], "429") {
		t.Fatalf("w2 slog.Warn unexpected: %+v", w2Warn)
	}

	// Verify persisted failed items before resume.
	pausedItems, err := s.ListAIReviewRunFailedItems(ctx, run.ID, 20, 0)
	if err != nil {
		t.Fatalf("ListAIReviewRunFailedItems(paused): %v", err)
	}
	if pausedItems.Total != 2 || len(pausedItems.Items) != 2 {
		t.Fatalf("expected 2 failed items while paused, got %+v", pausedItems)
	}

	// Phase 2: Resume! Work One succeeds, Work Two fails again, Work Three succeeds.
	phase.Store(2)
	if err = svc.ResumeRun(ctx, run.ID); err != nil {
		t.Fatalf("ResumeRun: %v", err)
	}

	doneRun := waitForRunStatus(t, s, run.ID, "completed")
	if doneRun.Failed != 1 || doneRun.RecordedFailedCount != 1 || !doneRun.DetailAvailable {
		t.Fatalf("after resume where 1 of 2 failed items succeeded, expected Failed=1 matching COUNT(items), got %+v", doneRun)
	}
	cnt, err := s.CountAIReviewRunFailedItems(ctx, run.ID)
	if err != nil || cnt != 1 {
		t.Fatalf("CountAIReviewRunFailedItems = %d, err = %v; want 1", cnt, err)
	}

	finalItems, err := s.ListAIReviewRunFailedItems(ctx, run.ID, 20, 0)
	if err != nil {
		t.Fatalf("ListAIReviewRunFailedItems(final): %v", err)
	}
	if finalItems.Total != 1 || finalItems.RunFailedCount != 1 || len(finalItems.Items) != 1 {
		t.Fatalf("finalItems unexpected: %+v", finalItems)
	}
	if finalItems.Items[0].TargetID != w2.ID || finalItems.Items[0].Title != "Work Two" || !strings.Contains(finalItems.Items[0].Error, "502 bad gateway") {
		t.Fatalf("remaining failed item should be Work Two with updated error, got %+v", finalItems.Items[0])
	}
}

func TestAIReviewRunFatalErrorSanitizedAndRecorded(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	w1, _ := s.CreateWork(ctx, storage.WorkInput{Title: "Auth Fail Work", Type: "anime"})
	if err := s.ReplaceWorkMatchCandidates(ctx, w1.ID, []storage.WorkMatchCandidate{{
		WorkID: w1.ID, Source: "bangumi", ExternalID: "20001", Title: "Auth Fail Work", Type: "anime", Score: 75,
	}}); err != nil {
		t.Fatal(err)
	}

	logHandler := &capturingLogHandler{}
	svc := New(s, slog.New(logHandler), Options{
		Limiter: aiclient.NewLimiter(6000),
		NewChat: func(storage.AISettings) (tagging.Chat, error) {
			return fakeChat{fn: func(tagging.ChatRequest) (tagging.ChatResult, error) {
				return tagging.ChatResult{}, &tagging.LLMError{
					Kind:    tagging.KindAuth,
					Message: "OpenAI HTTP 401 unauthorized https://api.example/v1?api_key=sk-fatal-leak Bearer top-secret-jwt",
				}
			}}, nil
		},
	})

	run, err := svc.StartRun(ctx, "works", false)
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	failedRun := waitForRunStatus(t, s, run.ID, "failed")
	if strings.Contains(failedRun.ErrorMessage, "sk-fatal-leak") || strings.Contains(failedRun.ErrorMessage, "top-secret-jwt") || !strings.Contains(failedRun.ErrorMessage, "[REDACTED]") {
		t.Fatalf("expected sanitized fatal ErrorMessage, got %q", failedRun.ErrorMessage)
	}
	if failedRun.Failed != 1 || failedRun.RecordedFailedCount != 1 || !failedRun.DetailAvailable {
		t.Fatalf("expected fatal run to persist its failed item count consistently, got %+v", failedRun)
	}
	page, err := s.ListAIReviewRunFailedItems(ctx, run.ID, 20, 0)
	if err != nil {
		t.Fatalf("ListAIReviewRunFailedItems: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].ReasonKind != storage.DiagnosticReasonAuth401 || page.Items[0].RepairURL != "/admin/settings/ai" {
		t.Fatalf("expected auth_401 repair metadata on fatal item, got %+v", page.Items)
	}
}

func TestAIReviewRunSkippedDueToDisabledModePreservesExistingFailure(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	aiCfg, err := s.AISettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	aiCfg.Concurrency = 1
	if err = s.SaveAISettings(ctx, aiCfg); err != nil {
		t.Fatal(err)
	}

	w1, _ := s.CreateWork(ctx, storage.WorkInput{Title: "First Work", Type: "anime"})
	w2, _ := s.CreateWork(ctx, storage.WorkInput{Title: "Second Work", Type: "anime"})
	w3, _ := s.CreateWork(ctx, storage.WorkInput{Title: "Third Work", Type: "anime"})
	addCand := func(workID int64, extID, title string) int64 {
		if err := s.ReplaceWorkMatchCandidates(ctx, workID, []storage.WorkMatchCandidate{{
			WorkID: workID, Source: "bangumi", ExternalID: extID, Title: title, Type: "anime", Score: 75,
		}}); err != nil {
			t.Fatal(err)
		}
		cands, _ := s.WorkMatchCandidates(ctx, workID)
		return cands[0].ID
	}
	c1 := addCand(w1.ID, "30001", "First Work JP")
	_ = addCand(w2.ID, "30002", "Second Work JP")
	_ = addCand(w3.ID, "30003", "Third Work JP")

	var phase atomic.Int32
	phase.Store(1)
	reachedW3 := make(chan struct{}, 1)
	unblockW3 := make(chan struct{})

	svc := New(s, slog.New(&capturingLogHandler{}), Options{
		Limiter: aiclient.NewLimiter(6000),
		NewChat: func(storage.AISettings) (tagging.Chat, error) {
			return fakeChat{fn: func(req tagging.ChatRequest) (tagging.ChatResult, error) {
				switch {
				case strings.Contains(req.User, `"First Work"`):
					if phase.Load() == 1 {
						// Fail in pass 1 so w1 stays pending for pass 2.
						return tagging.ChatResult{}, errors.New("HTTP 503 temporary error")
					}
					// In pass 2: w1 succeeds, AND right before w2/w3 are evaluated we:
					// 1) turn WorkMode OFF so w2 is skipped WITHOUT being re-evaluated (must KEEP w2 failure!)
					// 2) manually resolve w3's candidates so w3 is skipped BECAUSE it is resolved (must CLEAR w3 failure!)
					rev, _ := s.AIReviewSettings(context.Background())
					rev.WorkMode = storage.AIReviewModeOff
					if saveErr := s.SaveAIReviewSettings(context.Background(), rev); saveErr != nil {
						t.Errorf("SaveAIReviewSettings(off): %v", saveErr)
					}
					if err := s.ReplaceWorkMatchCandidates(context.Background(), w3.ID, nil); err != nil {
						t.Errorf("clear w3 candidates: %v", err)
					}
					return tagging.ChatResult{
						Content: fmt.Sprintf(`{"decision":"select","candidateId":%d,"confidence":96,"needWebSearch":false,"searchQuery":"","quote":"","reason":"exact match","evidence":["title"]}`, c1),
						Usage:   storage.AIUsage{Requests: 1},
					}, nil
				case strings.Contains(req.User, `"Second Work"`):
					return tagging.ChatResult{}, errors.New("context deadline exceeded after 30s")
				case strings.Contains(req.User, `"Third Work"`):
					if phase.Load() == 1 {
						select {
						case reachedW3 <- struct{}{}:
						default:
						}
						<-unblockW3
						return tagging.ChatResult{}, context.Canceled
					}
					return tagging.ChatResult{}, errors.New("should have been skipped when WorkMode is off")
				default:
					return tagging.ChatResult{}, fmt.Errorf("unexpected prompt: %s", req.User)
				}
			}}, nil
		},
	})

	run, err := svc.StartRun(ctx, "works", false)
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	select {
	case <-reachedW3:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pass 1 to reach Third Work")
	}
	if err = svc.PauseRun(ctx, run.ID); err != nil {
		t.Fatalf("PauseRun: %v", err)
	}
	close(unblockW3)

	pausedRun := waitForRunStatus(t, s, run.ID, "paused")
	if pausedRun.Failed != 2 {
		t.Fatalf("expected 2 failures before resume, got %+v", pausedRun)
	}
	// Seed a prior failure for w3 as well so pass 2 verifies resolved-skip clearing.
	if err = s.UpsertAIReviewRunFailedItem(ctx, run.ID, storage.AITargetWorkMatch, w3.ID, "prior w3 timeout"); err != nil {
		t.Fatalf("seed w3 failure: %v", err)
	}

	phase.Store(2)
	if err = svc.ResumeRun(ctx, run.ID); err != nil {
		t.Fatalf("ResumeRun: %v", err)
	}

	doneRun := waitForRunStatus(t, s, run.ID, "completed")
	// w1 succeeded (cleared), w2 skipped due to WorkMode=off while STILL pending (MUST BE PRESERVED),
	// w3 skipped while confirmed manually resolved (cleared).
	if doneRun.Failed != 1 || doneRun.RecordedFailedCount != 1 {
		t.Fatalf("expected only unresolved skipped w2 failure preserved (Failed=1), got %+v", doneRun)
	}
	if doneRun.Skipped != 2 {
		t.Fatalf("expected Skipped=2 (w2 + w3), got %+v", doneRun)
	}
	page, err := s.ListAIReviewRunFailedItems(ctx, run.ID, 20, 0)
	if err != nil {
		t.Fatalf("ListAIReviewRunFailedItems: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].TargetID != w2.ID || page.Items[0].Title != "Second Work" {
		t.Fatalf("expected w2 failure preserved after mode-off skip, got %+v", page.Items)
	}
}

