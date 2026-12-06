package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// ErrTrackSelection reports an invalid single/batch track delete selection.
var ErrTrackSelection = errors.New("invalid track selection")

// DeleteTracksResult summarizes what Store.DeleteTracks removed from the
// library. Audio files on disk are never modified or deleted.
type DeleteTracksResult struct {
	DeletedTracks    int
	DeletedFiles     int64
	AffectedAlbumIDs []int64
	DeletedAlbumIDs  []int64
}

// TrackDeleteRule represents one persisted file-level single-track delete rule
// in track_delete_rules.
type TrackDeleteRule struct {
	LibraryID    int64
	RelativePath string
	TrackTitle   string
	AlbumTitle   string
	CreatedAt    string
}

// TrackDeleteRuleKey uniquely identifies one row in track_delete_rules.
type TrackDeleteRuleKey struct {
	LibraryID    int64
	RelativePath string
}

func distinctTrackIDs(ids []int64) ([]int64, error) {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, fmt.Errorf("%w: invalid track id %d", ErrTrackSelection, id)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

func hasTrackDeleteRule(ctx context.Context, tx *sql.Tx, libraryID int64, relativePath string) (bool, error) {
	if libraryID <= 0 || relativePath == "" {
		return false, nil
	}
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM track_delete_rules WHERE library_id=? AND relative_path=?`, libraryID, relativePath).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) || (err != nil && strings.Contains(err.Error(), "no such table: track_delete_rules")) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// DeleteTracks removes the selected tracks and their audio_files rows from the
// library inside one write transaction. Source audio files on disk are untouched;
// every removed file's (library_id, relative_path) is recorded in
// track_delete_rules so future scans skip it without re-importing.
//
// In the same transaction it increments revision on affected playlists, runs
// orphan cleanup (removing albums, artists, and genres left with zero tracks),
// and refreshes disc_count / work_fingerprint / updated_at / release groups on
// surviving affected albums.
func (s *Store) DeleteTracks(ctx context.Context, ids []int64) (DeleteTracksResult, error) {
	var result DeleteTracksResult
	uniqueIDs, err := distinctTrackIDs(ids)
	if err != nil {
		return result, err
	}
	if len(uniqueIDs) == 0 {
		return result, fmt.Errorf("%w: no track selected", ErrTrackSelection)
	}

	tx, err := s.beginWrite(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	type targetTrack struct {
		id         int64
		albumID    int64
		trackTitle string
		albumTitle string
	}
	targets := make(map[int64]targetTrack, len(uniqueIDs))
	existingTrackIDs := make([]int64, 0, len(uniqueIDs))
	affectedAlbumSet := make(map[int64]struct{})

	for start := 0; start < len(uniqueIDs); start += purgeChunk {
		chunk := uniqueIDs[start:min(start+purgeChunk, len(uniqueIDs))]
		placeholders, chunkArgs := inClause(chunk)
		rows, qErr := tx.QueryContext(ctx, `SELECT t.id,t.album_id,COALESCE(t.user_title,t.title,''),COALESCE(a.user_title,a.title,'') FROM tracks t LEFT JOIN albums a ON a.id=t.album_id WHERE t.id IN (`+placeholders+`)`, chunkArgs...)
		if qErr != nil {
			return result, qErr
		}
		for rows.Next() {
			var t targetTrack
			if sErr := rows.Scan(&t.id, &t.albumID, &t.trackTitle, &t.albumTitle); sErr != nil {
				rows.Close()
				return result, sErr
			}
			if _, dup := targets[t.id]; !dup {
				targets[t.id] = t
				existingTrackIDs = append(existingTrackIDs, t.id)
			}
			if t.albumID > 0 {
				if _, seen := affectedAlbumSet[t.albumID]; !seen {
					affectedAlbumSet[t.albumID] = struct{}{}
					result.AffectedAlbumIDs = append(result.AffectedAlbumIDs, t.albumID)
				}
			}
		}
		if rErr := rows.Err(); rErr != nil {
			rows.Close()
			return result, rErr
		}
		rows.Close()
	}

	if len(existingTrackIDs) == 0 {
		return result, fmt.Errorf("%w: no matching tracks found", ErrTrackSelection)
	}

	// Record a file-level delete rule for every audio_files row attached to the
	// removed tracks before deleting those rows.
	type fileRuleRow struct {
		libraryID    int64
		relativePath string
		trackTitle   string
		albumTitle   string
	}
	var rulesToInsert []fileRuleRow
	for start := 0; start < len(existingTrackIDs); start += purgeChunk {
		chunk := existingTrackIDs[start:min(start+purgeChunk, len(existingTrackIDs))]
		placeholders, chunkArgs := inClause(chunk)
		rows, qErr := tx.QueryContext(ctx, `SELECT library_id,track_id,relative_path FROM audio_files WHERE track_id IN (`+placeholders+`)`, chunkArgs...)
		if qErr != nil {
			return result, qErr
		}
		for rows.Next() {
			var libID, trackID int64
			var relPath string
			if sErr := rows.Scan(&libID, &trackID, &relPath); sErr != nil {
				rows.Close()
				return result, sErr
			}
			t := targets[trackID]
			rulesToInsert = append(rulesToInsert, fileRuleRow{
				libraryID:    libID,
				relativePath: relPath,
				trackTitle:   t.trackTitle,
				albumTitle:   t.albumTitle,
			})
		}
		if rErr := rows.Err(); rErr != nil {
			rows.Close()
			return result, rErr
		}
		rows.Close()
	}

	for _, rule := range rulesToInsert {
		if _, err = tx.ExecContext(ctx, `INSERT INTO track_delete_rules(library_id,relative_path,track_title,album_title) VALUES(?,?,?,?) ON CONFLICT(library_id,relative_path) DO UPDATE SET track_title=excluded.track_title,album_title=excluded.album_title,created_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`, rule.libraryID, rule.relativePath, rule.trackTitle, rule.albumTitle); err != nil {
			return result, err
		}
	}

	// Collect affected playlist IDs once so each playlist's revision increments
	// exactly once even when multiple tracks from the same playlist are deleted.
	playlistSet := make(map[int64]struct{})
	var affectedPlaylistIDs []int64
	for start := 0; start < len(existingTrackIDs); start += purgeChunk {
		chunk := existingTrackIDs[start:min(start+purgeChunk, len(existingTrackIDs))]
		placeholders, chunkArgs := inClause(chunk)
		pIDs, pErr := queryTxIDs(ctx, tx, `SELECT DISTINCT playlist_id FROM playlist_items WHERE track_id IN (`+placeholders+`)`, chunkArgs...)
		if pErr != nil {
			return result, pErr
		}
		for _, pid := range pIDs {
			if _, seen := playlistSet[pid]; !seen {
				playlistSet[pid] = struct{}{}
				affectedPlaylistIDs = append(affectedPlaylistIDs, pid)
			}
		}
	}
	for start := 0; start < len(affectedPlaylistIDs); start += purgeChunk {
		chunk := affectedPlaylistIDs[start:min(start+purgeChunk, len(affectedPlaylistIDs))]
		placeholders, chunkArgs := inClause(chunk)
		if _, err = tx.ExecContext(ctx, `UPDATE playlists SET revision=revision+1,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id IN (`+placeholders+`)`, chunkArgs...); err != nil {
			return result, err
		}
	}

	// Drop audio_files rows first so they are never reported as missing and
	// scanner runs honour track_delete_rules.
	for start := 0; start < len(existingTrackIDs); start += purgeChunk {
		chunk := existingTrackIDs[start:min(start+purgeChunk, len(existingTrackIDs))]
		placeholders, chunkArgs := inClause(chunk)
		res, e := tx.ExecContext(ctx, `DELETE FROM audio_files WHERE track_id IN (`+placeholders+`)`, chunkArgs...)
		if e != nil {
			return result, e
		}
		n, _ := res.RowsAffected()
		result.DeletedFiles += n
	}

	for start := 0; start < len(existingTrackIDs); start += purgeChunk {
		chunk := existingTrackIDs[start:min(start+purgeChunk, len(existingTrackIDs))]
		placeholders, chunkArgs := inClause(chunk)
		res, e := tx.ExecContext(ctx, `DELETE FROM tracks WHERE id IN (`+placeholders+`)`, chunkArgs...)
		if e != nil {
			return result, e
		}
		n, _ := res.RowsAffected()
		result.DeletedTracks += int(n)
	}

	if result.DeletedTracks > 0 {
		if _, err = tx.ExecContext(ctx, cleanupOrphansSQL); err != nil {
			return result, err
		}
	}

	if len(result.AffectedAlbumIDs) > 0 {
		survivingSet := make(map[int64]struct{}, len(result.AffectedAlbumIDs))
		var surviving []int64
		for start := 0; start < len(result.AffectedAlbumIDs); start += purgeChunk {
			chunk := result.AffectedAlbumIDs[start:min(start+purgeChunk, len(result.AffectedAlbumIDs))]
			placeholders, chunkArgs := inClause(chunk)
			found, qErr := queryTxIDs(ctx, tx, `SELECT id FROM albums WHERE id IN (`+placeholders+`)`, chunkArgs...)
			if qErr != nil {
				return DeleteTracksResult{}, qErr
			}
			for _, id := range found {
				survivingSet[id] = struct{}{}
				surviving = append(surviving, id)
			}
		}
		for _, albumID := range result.AffectedAlbumIDs {
			if _, ok := survivingSet[albumID]; !ok {
				result.DeletedAlbumIDs = append(result.DeletedAlbumIDs, albumID)
			}
		}
		for _, albumID := range surviving {
			if _, err = tx.ExecContext(ctx, `UPDATE albums SET work_fingerprint=NULL,disc_count=MAX(1,COALESCE((SELECT MAX(disc_number) FROM tracks WHERE album_id=?),1)),updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, albumID, albumID); err != nil {
				return DeleteTracksResult{}, err
			}
		}
		if len(surviving) > 0 {
			if err = refreshAlbumFileReleaseGroupsByIDs(ctx, tx, surviving); err != nil {
				return DeleteTracksResult{}, err
			}
		}
	}

	if err = tx.Commit(); err != nil {
		return DeleteTracksResult{}, err
	}
	return result, nil
}

// ReconcileBlockedTrackFiles removes any audio_files rows (and tracks left
// without files) for relative paths that are already blocked in
// track_delete_rules (e.g. re-imported during a binary rollback and later
// encountered after re-upgrade). Existing track_delete_rules rows are preserved.
func (s *Store) ReconcileBlockedTrackFiles(ctx context.Context, libraryID int64, relativePaths []string) (DeleteTracksResult, error) {
	var result DeleteTracksResult
	if libraryID <= 0 || len(relativePaths) == 0 {
		return result, nil
	}
	seenPaths := make(map[string]struct{}, len(relativePaths))
	uniquePaths := make([]string, 0, len(relativePaths))
	for _, p := range relativePaths {
		if p == "" {
			continue
		}
		if _, dup := seenPaths[p]; dup {
			continue
		}
		seenPaths[p] = struct{}{}
		uniquePaths = append(uniquePaths, p)
	}
	if len(uniquePaths) == 0 {
		return result, nil
	}

	tx, err := s.beginWrite(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	fileIDs := make([]int64, 0, len(uniquePaths))
	trackSet := make(map[int64]struct{})
	var candidateTrackIDs []int64
	albumSet := make(map[int64]struct{})

	for start := 0; start < len(uniquePaths); start += purgeChunk {
		chunk := uniquePaths[start:min(start+purgeChunk, len(uniquePaths))]
		placeholders := strings.TrimRight(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, 0, len(chunk)+1)
		args = append(args, libraryID)
		for _, p := range chunk {
			args = append(args, p)
		}
		rows, qErr := tx.QueryContext(ctx, `SELECT af.id,COALESCE(af.track_id,0),COALESCE(t.album_id,0) FROM audio_files af LEFT JOIN tracks t ON t.id=af.track_id WHERE af.library_id=? AND af.relative_path IN (`+placeholders+`) AND EXISTS(SELECT 1 FROM track_delete_rules r WHERE r.library_id=af.library_id AND r.relative_path=af.relative_path)`, args...)
		if qErr != nil {
			return result, qErr
		}
		for rows.Next() {
			var fileID, trackID, albumID int64
			if sErr := rows.Scan(&fileID, &trackID, &albumID); sErr != nil {
				rows.Close()
				return result, sErr
			}
			fileIDs = append(fileIDs, fileID)
			if trackID > 0 {
				if _, ok := trackSet[trackID]; !ok {
					trackSet[trackID] = struct{}{}
					candidateTrackIDs = append(candidateTrackIDs, trackID)
				}
			}
			if albumID > 0 {
				if _, ok := albumSet[albumID]; !ok {
					albumSet[albumID] = struct{}{}
					result.AffectedAlbumIDs = append(result.AffectedAlbumIDs, albumID)
				}
			}
		}
		if rErr := rows.Err(); rErr != nil {
			rows.Close()
			return result, rErr
		}
		rows.Close()
	}

	if len(fileIDs) == 0 {
		return result, nil
	}

	for start := 0; start < len(fileIDs); start += purgeChunk {
		chunk := fileIDs[start:min(start+purgeChunk, len(fileIDs))]
		placeholders, chunkArgs := inClause(chunk)
		res, e := tx.ExecContext(ctx, `DELETE FROM audio_files WHERE id IN (`+placeholders+`)`, chunkArgs...)
		if e != nil {
			return result, e
		}
		n, _ := res.RowsAffected()
		result.DeletedFiles += n
	}

	var orphanTrackIDs []int64
	for start := 0; start < len(candidateTrackIDs); start += purgeChunk {
		chunk := candidateTrackIDs[start:min(start+purgeChunk, len(candidateTrackIDs))]
		placeholders, chunkArgs := inClause(chunk)
		orphaned, qErr := queryTxIDs(ctx, tx, `SELECT t.id FROM tracks t WHERE t.id IN (`+placeholders+`) AND NOT EXISTS(SELECT 1 FROM audio_files af WHERE af.track_id=t.id)`, chunkArgs...)
		if qErr != nil {
			return result, qErr
		}
		orphanTrackIDs = append(orphanTrackIDs, orphaned...)
	}

	if len(orphanTrackIDs) > 0 {
		playlistSet := make(map[int64]struct{})
		var affectedPlaylistIDs []int64
		for start := 0; start < len(orphanTrackIDs); start += purgeChunk {
			chunk := orphanTrackIDs[start:min(start+purgeChunk, len(orphanTrackIDs))]
			placeholders, chunkArgs := inClause(chunk)
			pIDs, pErr := queryTxIDs(ctx, tx, `SELECT DISTINCT playlist_id FROM playlist_items WHERE track_id IN (`+placeholders+`)`, chunkArgs...)
			if pErr != nil {
				return result, pErr
			}
			for _, pid := range pIDs {
				if _, seen := playlistSet[pid]; !seen {
					playlistSet[pid] = struct{}{}
					affectedPlaylistIDs = append(affectedPlaylistIDs, pid)
				}
			}
		}
		for start := 0; start < len(affectedPlaylistIDs); start += purgeChunk {
			chunk := affectedPlaylistIDs[start:min(start+purgeChunk, len(affectedPlaylistIDs))]
			placeholders, chunkArgs := inClause(chunk)
			if _, err = tx.ExecContext(ctx, `UPDATE playlists SET revision=revision+1,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id IN (`+placeholders+`)`, chunkArgs...); err != nil {
				return result, err
			}
		}
		for start := 0; start < len(orphanTrackIDs); start += purgeChunk {
			chunk := orphanTrackIDs[start:min(start+purgeChunk, len(orphanTrackIDs))]
			placeholders, chunkArgs := inClause(chunk)
			res, e := tx.ExecContext(ctx, `DELETE FROM tracks WHERE id IN (`+placeholders+`)`, chunkArgs...)
			if e != nil {
				return result, e
			}
			n, _ := res.RowsAffected()
			result.DeletedTracks += int(n)
		}
		if _, err = tx.ExecContext(ctx, cleanupOrphansSQL); err != nil {
			return result, err
		}
	}

	if len(result.AffectedAlbumIDs) > 0 {
		survivingSet := make(map[int64]struct{}, len(result.AffectedAlbumIDs))
		var surviving []int64
		for start := 0; start < len(result.AffectedAlbumIDs); start += purgeChunk {
			chunk := result.AffectedAlbumIDs[start:min(start+purgeChunk, len(result.AffectedAlbumIDs))]
			placeholders, chunkArgs := inClause(chunk)
			found, qErr := queryTxIDs(ctx, tx, `SELECT id FROM albums WHERE id IN (`+placeholders+`)`, chunkArgs...)
			if qErr != nil {
				return DeleteTracksResult{}, qErr
			}
			for _, id := range found {
				survivingSet[id] = struct{}{}
				surviving = append(surviving, id)
			}
		}
		for _, albumID := range result.AffectedAlbumIDs {
			if _, ok := survivingSet[albumID]; !ok {
				result.DeletedAlbumIDs = append(result.DeletedAlbumIDs, albumID)
			}
		}
		for _, albumID := range surviving {
			if _, err = tx.ExecContext(ctx, `UPDATE albums SET work_fingerprint=NULL,disc_count=MAX(1,COALESCE((SELECT MAX(disc_number) FROM tracks WHERE album_id=?),1)),updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=?`, albumID, albumID); err != nil {
				return DeleteTracksResult{}, err
			}
		}
		if len(surviving) > 0 {
			if err = refreshAlbumFileReleaseGroupsByIDs(ctx, tx, surviving); err != nil {
				return DeleteTracksResult{}, err
			}
		}
	}

	if err = tx.Commit(); err != nil {
		return DeleteTracksResult{}, err
	}
	return result, nil
}

// LoadTrackDeleteRuleSnapshot returns the active (relative_path -> created_at)
// snapshot for libraryID. Taking this snapshot before filesystem discovery lets
// post-scan pruning delete only the exact rule generation that predated the
// walk without ever dropping rules created or replaced mid-scan.
func (s *Store) LoadTrackDeleteRuleSnapshot(ctx context.Context, libraryID int64) (map[string]string, error) {
	out := make(map[string]string)
	if libraryID <= 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT relative_path,created_at FROM track_delete_rules WHERE library_id=?`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rel, createdAt string
		if err = rows.Scan(&rel, &createdAt); err != nil {
			return nil, err
		}
		out[rel] = createdAt
	}
	return out, rows.Err()
}

// LoadTrackDeleteRulePaths returns the set of blocked relative_path values for
// libraryID so the scanner can skip suppressed single tracks in O(1) before
// metadata reading or audio probing.
func (s *Store) LoadTrackDeleteRulePaths(ctx context.Context, libraryID int64) (map[string]struct{}, error) {
	out := make(map[string]struct{})
	if libraryID <= 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT relative_path FROM track_delete_rules WHERE library_id=?`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rel string
		if err = rows.Scan(&rel); err != nil {
			return nil, err
		}
		out[rel] = struct{}{}
	}
	return out, rows.Err()
}

// ListTrackDeleteRules returns all stored single-track delete rules, newest first.
func (s *Store) ListTrackDeleteRules(ctx context.Context) ([]TrackDeleteRule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT library_id,relative_path,track_title,album_title,created_at FROM track_delete_rules ORDER BY created_at DESC,relative_path ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]TrackDeleteRule, 0)
	for rows.Next() {
		var r TrackDeleteRule
		if err = rows.Scan(&r.LibraryID, &r.RelativePath, &r.TrackTitle, &r.AlbumTitle, &r.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// CountTrackDeleteRules returns the total number of active single-track delete rules.
func (s *Store) CountTrackDeleteRules(ctx context.Context) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM track_delete_rules`).Scan(&count)
	return count, err
}

// DeleteTrackDeleteRules removes the specified track_delete_rules entries so
// future scans import those files again.
func (s *Store) DeleteTrackDeleteRules(ctx context.Context, keys []TrackDeleteRuleKey) (int64, error) {
	deleted, _, err := s.DeleteTrackDeleteRulesDetailed(ctx, keys)
	return deleted, err
}

// DeleteTrackDeleteRulesDetailed removes the specified track_delete_rules
// entries and returns both the total removed count and per-library counts so
// callers know which libraries actually had rules lifted.
func (s *Store) DeleteTrackDeleteRulesDetailed(ctx context.Context, keys []TrackDeleteRuleKey) (int64, map[int64]int64, error) {
	seen := make(map[TrackDeleteRuleKey]struct{}, len(keys))
	unique := make([]TrackDeleteRuleKey, 0, len(keys))
	for _, k := range keys {
		if k.LibraryID <= 0 || k.RelativePath == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		unique = append(unique, k)
	}
	if len(unique) == 0 {
		return 0, nil, nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	var total int64
	byLibrary := make(map[int64]int64)
	for _, k := range unique {
		res, execErr := tx.ExecContext(ctx, `DELETE FROM track_delete_rules WHERE library_id=? AND relative_path=?`, k.LibraryID, k.RelativePath)
		if execErr != nil {
			return 0, nil, execErr
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return 0, nil, raErr
		}
		if n > 0 {
			total += n
			byLibrary[k.LibraryID] += n
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, nil, err
	}
	return total, byLibrary, nil
}

func cleanUnreadableDirs(unreadableDirs []string) ([]string, bool) {
	cleanUnreadable := make([]string, 0, len(unreadableDirs))
	for _, u := range unreadableDirs {
		// Normalize slash syntax without trimming whitespace: directory names
		// may legitimately contain leading or trailing spaces.
		slash := filepath.ToSlash(u)
		if slash == "" {
			return nil, true
		}
		cleaned := path.Clean(slash)
		if cleaned == "." || cleaned == "/" {
			return nil, true
		}
		cleaned = strings.TrimPrefix(cleaned, "./")
		cleaned = strings.TrimPrefix(cleaned, "/")
		if cleaned == "" || cleaned == "." {
			return nil, true
		}
		cleanUnreadable = append(cleanUnreadable, cleaned)
	}
	return cleanUnreadable, false
}

// PruneStaleTrackDeleteRules removes track_delete_rules rows for libraryID
// whose relative_path was not discovered in a completed, non-cancelled,
// S1-validated scan and whose directory (or any ancestor directory) was not
// unreadable. Returns pruned rows without acquiring a write lock when nothing
// is stale, and matches the candidate's created_at so a concurrent replacement
// is never deleted.
func (s *Store) PruneStaleTrackDeleteRules(ctx context.Context, libraryID int64, discoveredPaths map[string]struct{}, unreadableDirs []string) ([]TrackDeleteRule, error) {
	if libraryID <= 0 || len(discoveredPaths) == 0 {
		return nil, nil
	}
	snapshot, err := s.LoadTrackDeleteRuleSnapshot(ctx, libraryID)
	if err != nil || len(snapshot) == 0 {
		return nil, err
	}
	return s.PruneStaleTrackDeleteRulesSnapshot(ctx, libraryID, snapshot, discoveredPaths, unreadableDirs)
}

// PruneStaleTrackDeleteRulesSnapshot prunes only rules present in preScanRules
// (captured before filesystem discovery) that were not observed in
// seenRulePaths and are not protected by unreadableDirs. Each DELETE matches
// created_at so rules created or replaced during or after the scan are never
// removed.
func (s *Store) PruneStaleTrackDeleteRulesSnapshot(ctx context.Context, libraryID int64, preScanRules map[string]string, seenRulePaths map[string]struct{}, unreadableDirs []string) ([]TrackDeleteRule, error) {
	if libraryID <= 0 || len(preScanRules) == 0 {
		return nil, nil
	}
	cleanUnreadable, rootUnreadable := cleanUnreadableDirs(unreadableDirs)
	if rootUnreadable {
		return nil, nil
	}

	var candidates []TrackDeleteRule
	for rel, createdAt := range preScanRules {
		if !trackDeleteRulePathActive(rel, seenRulePaths, cleanUnreadable) {
			candidates = append(candidates, TrackDeleteRule{
				LibraryID:    libraryID,
				RelativePath: rel,
				CreatedAt:    createdAt,
			})
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	tx, err := s.beginWrite(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	pruned := make([]TrackDeleteRule, 0, len(candidates))
	for _, r := range candidates {
		res, execErr := tx.ExecContext(ctx, `DELETE FROM track_delete_rules WHERE library_id=? AND relative_path=? AND created_at=?`, libraryID, r.RelativePath, r.CreatedAt)
		if execErr != nil {
			return nil, execErr
		}
		if n, raErr := res.RowsAffected(); raErr != nil {
			return nil, raErr
		} else if n > 0 {
			pruned = append(pruned, r)
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return pruned, nil
}

func trackDeleteRulePathActive(relativePath string, seenRulePaths map[string]struct{}, unreadableDirs []string) bool {
	if _, ok := seenRulePaths[relativePath]; ok {
		return true
	}
	cleanPath := strings.TrimPrefix(filepath.ToSlash(relativePath), "./")
	for _, u := range unreadableDirs {
		if cleanPath == u || strings.HasPrefix(cleanPath, u+"/") {
			return true
		}
	}
	return false
}
