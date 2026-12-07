package scanner

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lux032/032music-server/internal/metadata"
	"github.com/lux032/032music-server/internal/storage"
)

func setupIngestScannerTest(t *testing.T) (*storage.Store, *Manager, string) {
	t.Helper()
	ctx := context.Background()
	store, err := storage.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err = store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = store.EnsureLibrary(ctx, "Test", root); err != nil {
		t.Fatal(err)
	}
	lib, err := store.LibraryByRoot(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	m := New(ctx, store, logger(), lib, t.TempDir())
	m.probeAudio = func(string, string) metadata.AudioProps {
		return metadata.AudioProps{Codec: "flac", SampleRate: 48000, BitDepth: 24, Channels: 2}
	}
	return store, m, root
}

func writeFakeAudioFile(t *testing.T, root, rel string, content string) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestScanOnIngestDeltaAndSuppression(t *testing.T) {
	ctx := context.Background()
	store, m, root := setupIngestScannerTest(t)

	metaByRel := map[string]metadata.AudioMetadata{
		"AlbumA/01.flac": {Title: "A1", Album: "Album A", Artists: []string{"Artist A"}, AlbumArtists: []string{"Artist A"}, Year: 2024, TrackNumber: 1, DiscNumber: 1, DurationMillis: 180000, Container: "flac", MIMEType: "audio/flac"},
		"AlbumA/02.flac": {Title: "A2", Album: "Album A", Artists: []string{"Artist A"}, AlbumArtists: []string{"Artist A"}, Year: 2024, TrackNumber: 2, DiscNumber: 1, DurationMillis: 190000, Container: "flac", MIMEType: "audio/flac"},
		"AlbumB/01.flac": {Title: "B1", Album: "Album B", Artists: []string{"Artist B"}, AlbumArtists: []string{"Artist B"}, Year: 2025, TrackNumber: 1, DiscNumber: 1, DurationMillis: 200000, Container: "flac", MIMEType: "audio/flac"},
		"AlbumB/02.flac": {Title: "B2", Album: "Album B", Artists: []string{"Artist B"}, AlbumArtists: []string{"Artist B"}, Year: 2025, TrackNumber: 2, DiscNumber: 1, DurationMillis: 210000, Container: "flac", MIMEType: "audio/flac"},
		"AlbumC/01.flac": {Title: "C1", Album: "Album C", Artists: []string{"Artist C"}, AlbumArtists: []string{"Artist C"}, Year: 2026, TrackNumber: 1, DiscNumber: 1, DurationMillis: 220000, Container: "flac", MIMEType: "audio/flac"},
		"AlbumD/01.flac": {Title: "D1", Album: "Album D", Artists: []string{"Artist D"}, AlbumArtists: []string{"Artist D"}, Year: 2026, TrackNumber: 1, DiscNumber: 1, DurationMillis: 230000, Container: "flac", MIMEType: "audio/flac"},
	}
	var metaMu sync.Mutex
	m.SetMetadataReader(func(path string) (metadata.AudioMetadata, error) {
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		metaMu.Lock()
		defer metaMu.Unlock()
		return metaByRel[rel], nil
	})

	var mu sync.Mutex
	var deltas []IngestDelta
	m.SetOnIngest(func(_ context.Context, d IngestDelta) {
		mu.Lock()
		deltas = append(deltas, d)
		mu.Unlock()
	})

	// 1. Initial empty-library scan -> must stay silent.
	writeFakeAudioFile(t, root, "AlbumA/01.flac", "a1-v1")
	if _, err := m.Start(ctx, "incremental"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if len(deltas) != 0 {
		t.Fatalf("expected initial empty-library scan to be silent, got %+v", deltas)
	}

	// 2. Incremental scan: edit AlbumA/01, add AlbumA/02 (existing album), add AlbumB/01+02 (new album).
	a1Path := writeFakeAudioFile(t, root, "AlbumA/01.flac", "a1-v2-edited")
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(a1Path, future, future)
	writeFakeAudioFile(t, root, "AlbumA/02.flac", "a2-new")
	writeFakeAudioFile(t, root, "AlbumB/01.flac", "b1-new")
	writeFakeAudioFile(t, root, "AlbumB/02.flac", "b2-new")

	if _, err := m.Start(ctx, "incremental"); err != nil {
		t.Fatal(err)
	}
	m.Wait()

	if len(deltas) != 1 {
		t.Fatalf("expected 1 ingest delta, got %+v", deltas)
	}
	if len(deltas[0].Albums) != 2 {
		t.Fatalf("expected 2 affected albums, got %+v", deltas[0].Albums)
	}

	albums, err := store.ListAlbums(ctx, storage.Filters{})
	if err != nil {
		t.Fatal(err)
	}
	idByTitle := map[string]int64{}
	for _, al := range albums {
		idByTitle[al.Title] = al.ID
	}
	byID := map[int64]IngestAlbumDelta{}
	for _, ad := range deltas[0].Albums {
		byID[ad.AlbumID] = ad
	}
	if gotA := byID[idByTitle["Album A"]]; gotA.AddedTracks != 1 || gotA.NewAlbum {
		t.Fatalf("Album A delta = %+v, want AddedTracks=1 NewAlbum=false", gotA)
	}
	if gotB := byID[idByTitle["Album B"]]; gotB.AddedTracks != 2 || !gotB.NewAlbum {
		t.Fatalf("Album B delta = %+v, want AddedTracks=2 NewAlbum=true", gotB)
	}

	// 3. Missing-file recovery must NOT emit ingest delta.
	snap, err := store.LoadScanFileSnapshot(ctx, m.LibraryID())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkMissingByIDs(ctx, m.LibraryID(), []int64{snap["AlbumA/02.flac"].AudioFileID}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(ctx, "incremental"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if len(deltas) != 1 {
		t.Fatalf("expected missing recovery not to emit delta, got %+v", deltas)
	}

	// 4. Identity rebuild & legacy creator conversion must suppress ingest delta even with new files.
	writeFakeAudioFile(t, root, "AlbumC/01.flac", "c1-new")
	if _, err := m.StartIdentityRebuild(ctx); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if len(deltas) != 1 {
		t.Fatalf("expected identity rebuild to suppress delta, got %+v", deltas)
	}

	writeFakeAudioFile(t, root, "AlbumD/01.flac", "d1-new")
	if _, err := m.StartLegacyCreatorConversion(ctx); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if len(deltas) != 1 {
		t.Fatalf("expected legacy creator conversion to suppress delta, got %+v", deltas)
	}

	// 5. S1 mount-loss failure must NOT emit ingest delta.
	_ = os.RemoveAll(filepath.Join(root, "AlbumA"))
	_ = os.RemoveAll(filepath.Join(root, "AlbumB"))
	_ = os.RemoveAll(filepath.Join(root, "AlbumC"))
	_ = os.RemoveAll(filepath.Join(root, "AlbumD"))
	writeFakeAudioFile(t, root, "AlbumE/01.flac", "e1-s1")
	metaMu.Lock()
	metaByRel["AlbumE/01.flac"] = metadata.AudioMetadata{Title: "E1", Album: "Album E", Artists: []string{"Artist E"}, AlbumArtists: []string{"Artist E"}, Year: 2026, TrackNumber: 1, DiscNumber: 1, DurationMillis: 200000, Container: "flac", MIMEType: "audio/flac"}
	metaMu.Unlock()
	if _, err := m.Start(ctx, "incremental"); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if len(deltas) != 1 {
		t.Fatalf("expected S1 failed scan not to emit delta, got %+v", deltas)
	}
}

func TestScanOnIngestRunsBeforeReleaseAndTracksRetaggedAlbumCreation(t *testing.T) {
	ctx := context.Background()
	_, m, root := setupIngestScannerTest(t)

	metaByRel := map[string]metadata.AudioMetadata{
		"Mix/01.flac": {Title: "T1", Album: "Old Album", Artists: []string{"Artist"}, AlbumArtists: []string{"Artist"}, Year: 2024, TrackNumber: 1, DiscNumber: 1, DurationMillis: 180000, Container: "flac", MIMEType: "audio/flac"},
		"Mix/02.flac": {Title: "T2", Album: "New Grouping", Artists: []string{"Artist"}, AlbumArtists: []string{"Artist"}, Year: 2025, TrackNumber: 2, DiscNumber: 1, DurationMillis: 190000, Container: "flac", MIMEType: "audio/flac"},
	}
	var metaMu sync.Mutex
	m.SetMetadataReader(func(path string) (metadata.AudioMetadata, error) {
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		metaMu.Lock()
		defer metaMu.Unlock()
		return metaByRel[rel], nil
	})

	// Seed initial track.
	t1Path := writeFakeAudioFile(t, root, "Mix/01.flac", "t1-v1")
	if _, err := m.Start(ctx, "incremental"); err != nil {
		t.Fatal(err)
	}
	m.Wait()

	// Retag existing Mix/01.flac to create "New Grouping" first, and add new Mix/02.flac into it.
	metaMu.Lock()
	m1 := metaByRel["Mix/01.flac"]
	m1.Album = "New Grouping"
	m1.Year = 2025
	metaByRel["Mix/01.flac"] = m1
	metaMu.Unlock()
	writeFakeAudioFile(t, root, "Mix/01.flac", "t1-v2-retagged")
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(t1Path, future, future)
	writeFakeAudioFile(t, root, "Mix/02.flac", "t2-new")

	var wasRunning bool
	var got IngestDelta
	m.SetOnIngest(func(_ context.Context, d IngestDelta) {
		wasRunning = m.Running()
		got = d
	})
	if _, err := m.Start(ctx, "incremental"); err != nil {
		t.Fatal(err)
	}
	m.Wait()

	if !wasRunning {
		t.Fatalf("expected onIngest to run synchronously while scanner holds exclusivity")
	}
	if len(got.Albums) != 1 || !got.Albums[0].NewAlbum || got.Albums[0].AddedTracks != 1 {
		t.Fatalf("expected NewAlbum=true AddedTracks=1, got %+v", got.Albums)
	}
}
