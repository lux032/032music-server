package enrichment

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/lux032/032music-server/internal/storage"
)

// 回归：自动匹配绑定 MusicBrainz 身份时，同一事务会把纯拉丁展示名规范为
// MB 原文名（如 "ACE+" → "エース"）。这是本任务自己的写入，不能让同一条目
// 的收尾校验把它误判为并发改名，进而以「存储或运行错误」暂停整个任务。
func TestArtistRuntimeCanonicalRenameDoesNotPauseRun(t *testing.T) {
	m, artist := artistRuntimeIdentityOnlyManager(t, false)
	m.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return cannedResponse(200, http.Header{}, `{"id":"`+safetyMBID+`","name":"エース","sort-name":"ACE+","country":"JP","aliases":[{"name":"ACE+","locale":"en","primary":true,"type":"Artist name"}],"tags":[],"relations":[]}`), nil
	})
	ctx := context.Background()
	run, err := m.StartAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	state, err := m.store.DurableArtistRun(ctx, run)
	if err != nil || state.Status != "completed" || state.Matched != 1 || state.PauseReason != "" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if id, err := m.store.ArtistExternalID(ctx, artist, "musicbrainz"); err != nil || id != safetyMBID {
		t.Fatalf("identity=%q err=%v", id, err)
	}
	renamed, err := m.store.ArtistForMatching(ctx, artist)
	if err != nil || renamed.Name != "エース" {
		t.Fatalf("expected canonical rename, got %+v err=%v", renamed, err)
	}
}

// 他人（用户或并发任务）在条目执行期间改名：只跳过该条目，不暂停任务。
func TestArtistRuntimeConcurrentRenameSkipsItemOnly(t *testing.T) {
	m, artist := artistRuntimeIdentityOnlyManager(t, false)
	db := writableSafetyDB(t, m)
	m.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if _, err := db.Exec(`UPDATE artists SET user_display_name='Renamed By User' WHERE id=?`, artist); err != nil {
			return nil, err
		}
		return cannedResponse(200, http.Header{}, `{"id":"`+safetyMBID+`","name":"ACE+","sort-name":"ACE+","aliases":[],"tags":[],"relations":[]}`), nil
	})
	ctx := context.Background()
	run, err := m.StartAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	state, err := m.store.DurableArtistRun(ctx, run)
	if err != nil || state.Status != "completed" || state.Skipped != 1 || state.Matched != 0 {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if _, err := m.store.ArtistExternalID(ctx, artist, "musicbrainz"); err == nil {
		t.Fatal("stale evidence must not bind identity after a concurrent rename")
	}
}

func TestCompleteArtistRunItemIgnoresExpectedName(t *testing.T) {
	m, artist := artistRuntimeIdentityOnlyManager(t, false)
	ctx := context.Background()
	input, _ := m.store.ArtistForMatching(ctx, artist)
	run, err := m.store.CreateDurableArtistRun(ctx, []storage.ArtistRunItemInput{{Artist: input}})
	if err != nil {
		t.Fatal(err)
	}
	item, err := m.store.ClaimArtistRunItem(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	c := storage.ArtistRunCheckpoint{RunID: run, ItemID: item.ID, ClaimToken: item.ClaimToken, ExpectedName: "Some Old Name"}
	if err = m.store.CompleteArtistRunItem(ctx, c, "review"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(storage.ErrArtistRunInputStale, storage.ErrArtistRunState) {
		t.Fatal("ErrArtistRunInputStale must wrap ErrArtistRunState")
	}
}
