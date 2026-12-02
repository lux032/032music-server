package httpapi

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/lyricstrans"
	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
)

type fallbackTranslator struct {
	calls []string
	mode  string
}

func (f *fallbackTranslator) Complete(ctx context.Context, req tagging.ChatRequest) (tagging.ChatResult, error) {
	f.calls = append(f.calls, req.Model)
	if req.Model == "primary" {
		switch f.mode {
		case "timeout":
			<-ctx.Done()
			return tagging.ChatResult{}, ctx.Err()
		case "line-mismatch":
			// Repeatedly return 1 line for a 2-line input.
			return tagging.ChatResult{Content: `{"lines":[{"id":1,"text":"你好"}]}`, Usage: storage.AIUsage{Requests: 1, PromptTokens: 10, CompletionTokens: 5}}, nil
		case "incomplete":
			// Repeatedly leave the second line blank.
			return tagging.ChatResult{Content: `{"lines":[{"id":1,"text":"你好"},{"id":2,"text":""}]}`, Usage: storage.AIUsage{Requests: 1, PromptTokens: 10, CompletionTokens: 5}}, nil
		case "invalid-output":
			return tagging.ChatResult{Content: `{"lines":[{"id":1,"text":"truncated`, Usage: storage.AIUsage{Requests: 1, PromptTokens: 10, CompletionTokens: 5}}, nil
		case "filtered":
			return tagging.ChatResult{}, &tagging.LLMError{Kind: tagging.KindFiltered, Message: "模型没有返回结果（可能被内容过滤）"}
		case "success":
			return tagging.ChatResult{Content: `{"lines":[{"id":1,"text":"你好"},{"id":2,"text":"世界"}]}`, Usage: storage.AIUsage{Requests: 1, PromptTokens: 10, CompletionTokens: 5}}, nil
		default:
			return tagging.ChatResult{}, &tagging.LLMError{Kind: tagging.KindServer}
		}
	}
	if f.mode == "both-fail" {
		return tagging.ChatResult{}, &tagging.LLMError{Kind: tagging.KindServer}
	}
	return tagging.ChatResult{Content: `{"lines":[{"id":1,"text":"你好"},{"id":2,"text":"世界"}]}`, Usage: storage.AIUsage{Requests: 1, PromptTokens: 10, CompletionTokens: 5}}, nil
}

func TestLyricsFallback(t *testing.T) {
	modes := []struct {
		name      string
		wantCalls int
	}{
		{"success", 1},
		{"fallback", 2},
		{"both-fail", 2},
		{"timeout", 2},
		{"canceled", 0},
		{"filtered", 2},
		{"line-mismatch", 3},  // primary fails after 2 attempts, then backup succeeds
		{"incomplete", 3},     // primary fails after 2 attempts, then backup succeeds
		{"invalid-output", 3}, // primary fails after 2 attempts, then backup succeeds
	}
	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			app, store, _, _, id := lyricsTestApp(t, "Song", "hello\nworld")
			ctx := context.Background()
			if err := store.SaveLyricsTranslationSettings(ctx, storage.LyricsTranslationSettings{FallbackModel: "backup"}); err != nil {
				t.Fatal(err)
			}
			fake := &fallbackTranslator{mode: tc.name}
			app.newTranslationChat = func(storage.AISettings) (tagging.Chat, error) { return fake, nil }
			if tc.name == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 300*time.Millisecond)
				defer cancel()
			}
			if tc.name == "canceled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			got, err := app.runLyricsTranslation(ctx, storage.AISettings{}, "primary", storage.LyricsTranslation{
				TrackID: id, TargetLanguage: "zh-Hans", SourceHash: "hash", SourceLines: []string{"hello", "world"},
			})
			if tc.name == "canceled" {
				if err == nil || len(fake.calls) != 0 {
					t.Fatalf("calls=%v err=%v", fake.calls, err)
				}
				return
			}
			if len(fake.calls) != tc.wantCalls {
				t.Fatalf("calls=%v want=%d", fake.calls, tc.wantCalls)
			}
			if tc.name == "both-fail" {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantModel := "backup"
			if tc.name == "success" {
				wantModel = "primary"
			}
			saved, err := store.LyricsTranslationByID(ctx, got.ID)
			if err != nil || saved.Model != wantModel || saved.TranslatedLines[0] != "你好" || saved.TranslatedLines[1] != "世界" {
				t.Fatalf("saved=%+v err=%v", saved, err)
			}
		})
	}
}

func TestShouldFallbackLyricsTranslation(t *testing.T) {
	ctx := context.Background()
	for _, err := range []error{
		&tagging.LLMError{Kind: tagging.KindServer},
		&tagging.LLMError{Kind: tagging.KindFiltered},
		lyricstrans.ErrLineMismatch,
		lyricstrans.ErrIncompleteTranslation,
		lyricstrans.ErrInvalidOutput,
	} {
		if !shouldFallbackLyricsTranslation(ctx, "main", "backup", err) {
			t.Errorf("expected fallback for %v", err)
		}
		for _, fb := range []string{"", " main "} {
			if shouldFallbackLyricsTranslation(ctx, "main", fb, err) {
				t.Errorf("empty or identical fallback %q should not retry %v", fb, err)
			}
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if shouldFallbackLyricsTranslation(canceled, "main", "backup", lyricstrans.ErrLineMismatch) {
		t.Fatal("canceled context must not fall back")
	}
	for _, err := range []error{nil, &tagging.LLMError{Kind: tagging.KindBadRequest}, &tagging.LLMError{Kind: tagging.KindFormat}, errors.New("other")} {
		if shouldFallbackLyricsTranslation(ctx, "main", "backup", err) {
			t.Errorf("unexpected fallback for %v", err)
		}
	}
}

func TestFallbackSettingsForms(t *testing.T) {
	app, store, handler, cookie, _ := lyricsTestApp(t, "Song", "hello")
	postSecurity(t, app, handler, cookie, "/admin/ai-tagging/settings", url.Values{"fallback_model": {" tag-backup "}})
	ai, err := store.AISettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ai.FallbackModel != "tag-backup" {
		t.Fatalf("AI fallback=%q", ai.FallbackModel)
	}
	postSecurity(t, app, handler, cookie, lyricsTranslationPath+"/settings", url.Values{"fallback_model": {" translation-backup "}})
	tr, err := store.LyricsTranslationSettings(context.Background())
	if err != nil || tr.FallbackModel != "translation-backup" {
		t.Fatalf("translation=%+v err=%v", tr, err)
	}
	ai, _ = store.AISettings(context.Background())
	if ai.FallbackModel != "tag-backup" {
		t.Fatal("translation settings overwrote tagging")
	}
	for _, path := range []string{"/admin/ai-tagging", lyricsTranslationPath} {
		page := getWithCookie(handler, path, cookie)
		if page.Code != 200 || !strings.Contains(page.Body.String(), `name="fallback_model"`) {
			t.Fatalf("page %s: %d", path, page.Code)
		}
	}
}
