package storage

import (
	"strings"
	"testing"
)

func TestWorkPosterFailuresCRUDPaginationSanitizationAndCascade(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)

	w1, err := s.CreateWork(ctx, WorkInput{Title: "葬送のフリーレン", Type: "anime", PosterURL: "https://example.com/p1.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	w2, err := s.CreateWork(ctx, WorkInput{Title: "ぼっち・ざ・ろっく！", Type: "anime", PosterURL: "https://example.com/p2.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	w3, err := s.CreateWork(ctx, WorkInput{Title: "進撃の巨人", Type: "anime", PosterURL: "https://example.com/p3.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	wNoURL, err := s.CreateWork(ctx, WorkInput{Title: "No Poster Work", Type: "anime", PosterURL: "https://example.com/p4.jpg"})
	if err != nil {
		t.Fatal(err)
	}

	// Upsert failures including sensitive query params and UTF-8 text.
	if err := s.UpsertWorkPosterFailure(ctx, w1.ID, w1.Title, `Get "https://img.example/a.jpg?api_key=secret-123": context deadline exceeded after 10s`); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertWorkPosterFailure(ctx, w2.ID, w2.Title, "work poster: HTTP 403 Forbidden"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertWorkPosterFailure(ctx, w3.ID, w3.Title, "work poster: HTTP 429 Too Many Requests"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertWorkPosterFailure(ctx, wNoURL.ID, wNoURL.Title, "work poster: HTTP 404 Not Found"); err != nil {
		t.Fatal(err)
	}

	// Update w1 on conflict replaces old error.
	if err := s.UpsertWorkPosterFailure(ctx, w1.ID, w1.Title, `Get "https://img.example/a.jpg?token=tok-999": context deadline exceeded after 15s`); err != nil {
		t.Fatal(err)
	}

	// Clear poster_url on wNoURL -> should be lazily pruned on Count/List.
	if _, err := s.db.ExecContext(ctx, `UPDATE works SET poster_url='' WHERE id=?`, wNoURL.ID); err != nil {
		t.Fatal(err)
	}

	cnt, err := s.CountWorkPosterFailures(ctx)
	if err != nil || cnt != 3 {
		t.Fatalf("CountWorkPosterFailures = (%d, %v), want 3", cnt, err)
	}
	// Verify lazy cleanup actually deleted wNoURL's row.
	var rawCount int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM work_poster_failures`).Scan(&rawCount); err != nil || rawCount != 3 {
		t.Fatalf("raw work_poster_failures count = (%d, %v), want 3", rawCount, err)
	}

	// Inject a legacy unsanitized row directly to verify read-boundary sanitization too.
	if _, err := s.db.ExecContext(ctx, `UPDATE work_poster_failures SET error=? WHERE work_id=?`, "Authorization: Bearer raw-jwt-secret HTTP 403 Forbidden", w2.ID); err != nil {
		t.Fatal(err)
	}

	// Pagination: limit=2, offset=0 then offset=2.
	page1, err := s.ListWorkPosterFailures(ctx, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page1.Total != 3 || page1.Limit != 2 || page1.Offset != 0 || len(page1.Items) != 2 {
		t.Fatalf("page1 = %+v", page1)
	}
	if len(page1.ReasonSummary) != 3 {
		t.Fatalf("expected 3 reason buckets across all failures, got %+v", page1.ReasonSummary)
	}
	page2, err := s.ListWorkPosterFailures(ctx, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if page2.Total != 3 || len(page2.Items) != 1 {
		t.Fatalf("page2 = %+v", page2)
	}

	allItems := append(page1.Items, page2.Items...)
	seen := map[int64]WorkPosterFailure{}
	for _, it := range allItems {
		seen[it.WorkID] = it
		if strings.Contains(it.Error, "tok-999") || strings.Contains(it.Error, "secret-123") || strings.Contains(it.Error, "raw-jwt-secret") {
			t.Fatalf("leaked credential in work poster failure error: %+v", it)
		}
		if it.FailedAt == "" {
			t.Fatalf("missing FailedAt in %+v", it)
		}
	}
	if !strings.Contains(seen[w1.ID].Error, "[REDACTED]") || !strings.Contains(seen[w2.ID].Error, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in sanitized errors, got w1=%q w2=%q", seen[w1.ID].Error, seen[w2.ID].Error)
	}

	// DeleteWorkPosterFailure removes single row.
	if err := s.DeleteWorkPosterFailure(ctx, w3.ID); err != nil {
		t.Fatal(err)
	}
	cnt, err = s.CountWorkPosterFailures(ctx)
	if err != nil || cnt != 2 {
		t.Fatalf("count after delete = (%d, %v), want 2", cnt, err)
	}

	// Deleting a work cascades via FK ON DELETE CASCADE.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM works WHERE id=?`, w2.ID); err != nil {
		t.Fatal(err)
	}
	cnt, err = s.CountWorkPosterFailures(ctx)
	if err != nil || cnt != 1 {
		t.Fatalf("count after work delete cascade = (%d, %v), want 1", cnt, err)
	}
}

func TestWorkPosterFailuresURLGuards(t *testing.T) {
	s, ctx := openEnrichmentTestStore(t)

	oldURL := "https://example.com/old-poster.jpg"
	newURL := "https://example.com/new-poster.jpg"
	w, err := s.CreateWork(ctx, WorkInput{Title: "Guarded Work", Type: "anime", PosterURL: oldURL})
	if err != nil {
		t.Fatal(err)
	}

	// Guarded upsert matches current poster_url.
	ok, err := s.UpsertWorkPosterFailureGuarded(ctx, w.ID, w.Title, oldURL, "HTTP 503 old error")
	if err != nil || !ok {
		t.Fatalf("guarded upsert matching oldURL = (%v, %v), want true", ok, err)
	}

	// Simulate concurrent edit of works.poster_url -> newURL.
	if _, err := s.db.ExecContext(ctx, `UPDATE works SET poster_url=? WHERE id=?`, newURL, w.ID); err != nil {
		t.Fatal(err)
	}
	// Upsert for newURL succeeds.
	ok, err = s.UpsertWorkPosterFailureGuarded(ctx, w.ID, w.Title, newURL, "HTTP 403 new error")
	if err != nil || !ok {
		t.Fatalf("guarded upsert newURL = (%v, %v), want true", ok, err)
	}
	// Late failure from oldURL MUST NOT overwrite newURL's diagnostic!
	ok, err = s.UpsertWorkPosterFailureGuarded(ctx, w.ID, w.Title, oldURL, "HTTP 500 stale old error")
	if err != nil || ok {
		t.Fatalf("stale guarded upsert oldURL = (%v, %v), want false", ok, err)
	}
	// Late delete from oldURL or empty URL MUST NOT delete newURL's diagnostic!
	delOld, err := s.DeleteWorkPosterFailureGuarded(ctx, w.ID, oldURL)
	if err != nil || delOld {
		t.Fatalf("stale guarded delete oldURL = (%v, %v), want false", delOld, err)
	}
	delEmpty, err := s.DeleteWorkPosterFailureGuarded(ctx, w.ID, "")
	if err != nil || delEmpty {
		t.Fatalf("guarded delete empty while URL non-empty = (%v, %v), want false", delEmpty, err)
	}
	page, err := s.ListWorkPosterFailures(ctx, 10, 0)
	if err != nil || page.Total != 1 || page.Items[0].Error != "HTTP 403 new error" {
		t.Fatalf("expected newURL error preserved, got (%+v, %v)", page, err)
	}

	// Matching delete for newURL clears the row.
	delNew, err := s.DeleteWorkPosterFailureGuarded(ctx, w.ID, newURL)
	if err != nil || !delNew {
		t.Fatalf("guarded delete newURL = (%v, %v), want true", delNew, err)
	}
	cnt, err := s.CountWorkPosterFailures(ctx)
	if err != nil || cnt != 0 {
		t.Fatalf("count after guarded delete = (%d, %v), want 0", cnt, err)
	}

	// Re-insert failure, clear works.poster_url to whitespace, then guarded delete("") succeeds.
	if err := s.UpsertWorkPosterFailure(ctx, w.ID, w.Title, "HTTP 500"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE works SET poster_url='   ' WHERE id=?`, w.ID); err != nil {
		t.Fatal(err)
	}
	delEmpty2, err := s.DeleteWorkPosterFailureGuarded(ctx, w.ID, "")
	if err != nil || !delEmpty2 {
		t.Fatalf("guarded delete empty when poster_url blank = (%v, %v), want true", delEmpty2, err)
	}
}
