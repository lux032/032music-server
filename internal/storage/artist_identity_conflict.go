package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

type ArtistExternalIDConflictError struct {
	Source, ExternalID, OwnerName string
	OwnerArtistID                 int64
}

func (e *ArtistExternalIDConflictError) Error() string {
	return fmt.Sprintf("该 %s 身份已绑定到歌手 %s", e.Source, e.OwnerName)
}

var ErrIdentityConflictStale = errors.New("身份归属或候选已变化，未执行合并")
var ErrCompositeArtistIdentity = errors.New("疑似合作署名，不能绑定单个艺术家的身份；请先核对 ARTISTS 标签并完整重扫，或手动修正署名")

type artistIdentityQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func artistIdentityOwnerCheck(ctx context.Context, db artistIdentityQuerier, artistID int64, source, externalID string) error {
	var e ArtistExternalIDConflictError
	e.Source, e.ExternalID = source, externalID
	err := db.QueryRowContext(ctx, `SELECT p.artist_id,COALESCE(a.user_display_name,a.display_name) FROM artist_external_profiles p JOIN artists a ON a.id=p.artist_id WHERE p.source=? AND p.external_id=? AND p.artist_id<>?`, source, externalID, artistID).Scan(&e.OwnerArtistID, &e.OwnerName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &e
}

type ArtistIdentityConflict struct {
	CandidateID, OwnerArtistID, TargetArtistID int64
	Source, ExternalID, OwnerName, TargetName  string
	// CanMerge gates automatic/AI merges: it additionally requires the
	// candidate not to be flagged for manual review.
	CanMerge bool
	// CanManualMerge gates an administrator's explicit, double-confirmed
	// merge. A manual-review flag exists precisely so a human decides, so it
	// does not block the human; composite and self-merge guards still apply.
	CanManualMerge       bool
	RequiresManualReview bool
}

func artistIdentityConflict(ctx context.Context, db artistIdentityQuerier, artistID, candidateID int64) (ArtistIdentityConflict, error) {
	var v ArtistIdentityConflict
	v.CandidateID = candidateID
	var manualOnly int
	err := db.QueryRowContext(ctx, `SELECT c.source,c.external_id,c.requires_manual_review,p.artist_id,COALESCE(a.user_display_name,a.display_name) FROM artist_match_candidates c JOIN artist_external_profiles p ON p.source=c.source AND p.external_id=c.external_id JOIN artists a ON a.id=p.artist_id WHERE c.id=? AND c.artist_id=? AND c.status='candidate' AND p.artist_id<>?`, candidateID, artistID, artistID).Scan(&v.Source, &v.ExternalID, &manualOnly, &v.OwnerArtistID, &v.OwnerName)
	if err != nil {
		return v, err
	}
	v.TargetArtistID, err = canonicalArtistID(ctx, db, v.OwnerArtistID)
	if err != nil {
		return v, err
	}
	var sourceMerged sql.NullInt64
	if err = db.QueryRowContext(ctx, `SELECT merged_into_artist_id FROM artists WHERE id=?`, artistID).Scan(&sourceMerged); err != nil {
		return v, err
	}
	if err = db.QueryRowContext(ctx, `SELECT COALESCE(user_display_name,display_name) FROM artists WHERE id=?`, v.TargetArtistID).Scan(&v.TargetName); err != nil {
		return v, err
	}
	var sourceName string
	if err = db.QueryRowContext(ctx, `SELECT COALESCE(user_display_name,display_name) FROM artists WHERE id=?`, artistID).Scan(&sourceName); err != nil {
		return v, err
	}
	// A formatted collaboration or unsafe tagged identity is not auto-mergeable.
	targetComposite, err := isCompositeArtistTx(ctx, db, v.TargetArtistID, v.TargetName)
	if err != nil {
		return v, err
	}
	sourceComposite, err := isCompositeArtistTx(ctx, db, artistID, sourceName)
	if err != nil {
		return v, err
	}
	v.CanManualMerge = !sourceMerged.Valid && v.TargetArtistID != artistID && !targetComposite && !sourceComposite
	v.RequiresManualReview = manualOnly != 0
	v.CanMerge = v.CanManualMerge && manualOnly == 0
	return v, nil
}
func hasRolledBackArtistMergePairTx(ctx context.Context, db artistIdentityQuerier, artistA, artistB int64) (bool, error) {
	if artistA <= 0 || artistB <= 0 || artistA == artistB {
		return false, nil
	}
	var exists bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM artist_merge_operations
		WHERE status='rolled_back'
		  AND ((source_artist_id=? AND target_artist_id=?) OR (source_artist_id=? AND target_artist_id=?))
	)`, artistA, artistB, artistB, artistA).Scan(&exists)
	return exists, err
}

// HasRolledBackArtistMergePair reports whether an admin previously rolled back
// any merge between artistA and artistB in either direction.
func (s *Store) HasRolledBackArtistMergePair(ctx context.Context, artistA, artistB int64) (bool, error) {
	return hasRolledBackArtistMergePairTx(ctx, s.db, artistA, artistB)
}

// ArtistProfileNameMatches checks whether a local artist name matches the
// display name, sort name, flat aliases, or structured aliases of an external
// artist profile after whitespace/case normalization.
func ArtistProfileNameMatches(name string, profile ExternalArtistProfile) bool {
	local := normalizeArtistName(name)
	if local == "" {
		return false
	}
	for _, value := range append([]string{profile.DisplayName, profile.SortName}, profile.Aliases...) {
		if normalizeArtistName(value) == local {
			return true
		}
	}
	// MusicBrainz sort names are "Family, Given" (e.g. "Yamasaki, Keisuke").
	// The same person's romanized credit is commonly "Keisuke Yamasaki".
	if reversed := reverseSortName(profile.SortName); reversed != "" && normalizeArtistName(reversed) == local {
		return true
	}
	structured := profile.StructuredAliases
	if len(structured) == 0 {
		structured = parseStructuredAliasesFromRaw(profile.Raw)
	}
	for _, alias := range structured {
		if normalizeArtistName(alias.Name) == local {
			return true
		}
	}
	return false
}

// reverseSortName turns a MusicBrainz "Family, Given" sort name into
// "Given Family". Anything other than exactly two non-empty parts (e.g.
// "Beatles, The" still qualifies, multi-comma names do not) yields "".
func reverseSortName(sortName string) string {
	parts := strings.Split(sortName, ",")
	if len(parts) != 2 {
		return ""
	}
	family, given := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	if family == "" || given == "" {
		return ""
	}
	return given + " " + family
}

func (s *Store) ArtistIdentityConflict(ctx context.Context, artistID, candidateID int64) (ArtistIdentityConflict, error) {
	return artistIdentityConflict(ctx, s.db, artistID, candidateID)
}
func (s *Store) MergeArtistsForIdentityConflict(ctx context.Context, sourceID, candidateID, expectedTargetID int64) (int64, error) {
	var operation int64
	err := withBusyRetry(ctx, func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		conflict, err := artistIdentityConflict(ctx, tx, sourceID, candidateID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrIdentityConflictStale
		}
		if err != nil {
			return err
		}
		if !conflict.CanManualMerge || expectedTargetID <= 0 || conflict.TargetArtistID != expectedTargetID {
			return ErrIdentityConflictStale
		}
		operation, err = mergeArtistsTx(ctx, tx, sourceID, expectedTargetID)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return 0, err
	}
	return operation, nil
}

// ArtistConflictConvergenceResult summarizes a deterministic backfill merge run
// triggered by an administrator to converge pre-existing same-MBID duplicates.
type ArtistConflictConvergenceResult struct {
	Merged  int
	Skipped int
	Failed  int
}

type deterministicArtistConflict struct {
	SourceArtistID int64
	TargetArtistID int64
	CandidateID    int64
	Source         string
	ExternalID     string
}

const legacyMBIDTagFieldsSQL = `('MUSICBRAINZ_ARTISTID','MUSICBRAINZ ARTIST ID','MUSICBRAINZ_COMPOSERID','MUSICBRAINZ COMPOSER ID','MUSICBRAINZ_LYRICISTID','MUSICBRAINZ LYRICIST ID','MUSICBRAINZ_ARRANGERID','MUSICBRAINZ ARRANGER ID','MUSICBRAINZ_PRODUCERID','MUSICBRAINZ PRODUCER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ARTISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ARTIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_COMPOSERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ COMPOSER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_LYRICISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ LYRICIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ARRANGERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ARRANGER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_PRODUCERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ PRODUCER ID')`

func (s *Store) loadMergedArtistParents(ctx context.Context) (map[int64]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, merged_into_artist_id FROM artists WHERE merged_into_artist_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	parents := map[int64]int64{}
	for rows.Next() {
		var id, parent int64
		if err = rows.Scan(&id, &parent); err != nil {
			return nil, err
		}
		parents[id] = parent
	}
	return parents, rows.Err()
}

func resolveCanonicalArtistFromMap(parents map[int64]int64, id int64) (int64, bool) {
	if id <= 0 {
		return 0, false
	}
	seen := map[int64]bool{}
	for {
		if seen[id] {
			return 0, false
		}
		seen[id] = true
		next, ok := parents[id]
		if !ok || next <= 0 {
			return id, true
		}
		id = next
	}
}

func (s *Store) loadRolledBackArtistMergePairs(ctx context.Context) (map[[2]int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT source_artist_id, target_artist_id FROM artist_merge_operations WHERE status='rolled_back'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pairs := map[[2]int64]bool{}
	for rows.Next() {
		var src, tgt int64
		if err = rows.Scan(&src, &tgt); err != nil {
			return nil, err
		}
		pairs[[2]int64{src, tgt}] = true
		pairs[[2]int64{tgt, src}] = true
	}
	return pairs, rows.Err()
}

func (s *Store) loadArtistNamesByIDs(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := make(map[int64]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, COALESCE(user_display_name, display_name) FROM artists WHERE id IN (SELECT value FROM json_each(?))`, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err = rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

func (s *Store) loadMusicBrainzProfilesByIDs(ctx context.Context, externalIDs []string) (map[string]struct {
	ownerID int64
	profile ExternalArtistProfile
}, error) {
	out := make(map[string]struct {
		ownerID int64
		profile ExternalArtistProfile
	}, len(externalIDs))
	if len(externalIDs) == 0 {
		return out, nil
	}
	encoded, err := json.Marshal(externalIDs)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT artist_id, source, external_id, display_name, COALESCE(sort_name,''), aliases_json, raw_json
		FROM artist_external_profiles
		WHERE source = 'musicbrainz'
		  AND external_id IN (SELECT value FROM json_each(?))`, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ownerID int64
		var p ExternalArtistProfile
		var aliases, raw string
		if err = rows.Scan(&ownerID, &p.Source, &p.ExternalID, &p.DisplayName, &p.SortName, &aliases, &raw); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(aliases), &p.Aliases)
		p.Raw = json.RawMessage(raw)
		p.StructuredAliases = parseStructuredAliasesFromRaw(p.Raw)
		out[p.ExternalID] = struct {
			ownerID int64
			profile ExternalArtistProfile
		}{ownerID: ownerID, profile: p}
	}
	return out, rows.Err()
}

func (s *Store) findDeterministicArtistConflicts(ctx context.Context) ([]deterministicArtistConflict, error) {
	// Fast path: if no MusicBrainz external profiles exist, neither conflict
	// path can ever produce a match.
	mbOwners := map[string]int64{}
	mbRows, err := s.db.QueryContext(ctx, `SELECT external_id, artist_id FROM artist_external_profiles WHERE source = 'musicbrainz'`)
	if err != nil {
		return nil, err
	}
	for mbRows.Next() {
		var extID string
		var ownerID int64
		if err = mbRows.Scan(&extID, &ownerID); err != nil {
			mbRows.Close()
			return nil, err
		}
		mbOwners[extID] = ownerID
	}
	if err = mbRows.Err(); err != nil {
		mbRows.Close()
		return nil, err
	}
	mbRows.Close()
	if len(mbOwners) == 0 {
		return nil, nil
	}

	// Batch-load small guard tables once so neither path performs per-artist
	// N+1 queries for canonical resolution, composite exemptions, or rollbacks.
	mergedParents, err := s.loadMergedArtistParents(ctx)
	if err != nil {
		return nil, err
	}
	exempt, err := compositeExemptArtistIDs(ctx, s.db)
	if err != nil {
		return nil, err
	}
	rolledBackPairs, err := s.loadRolledBackArtistMergePairs(ctx)
	if err != nil {
		return nil, err
	}

	seenSource := map[int64]bool{}
	var result []deterministicArtistConflict

	// 1. Pending high-confidence MusicBrainz candidates (>=92, requires_manual_review=0)
	// whose external_id is already owned by another canonical artist.
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, c.artist_id, c.source, c.external_id, p.artist_id, COALESCE(src.user_display_name, src.display_name)
		FROM artist_match_candidates c
		JOIN artists src ON src.id = c.artist_id
		JOIN artist_external_profiles p ON p.source = c.source AND p.external_id = c.external_id
		WHERE c.source = 'musicbrainz'
		  AND c.status = 'candidate'
		  AND c.score >= 92
		  AND c.requires_manual_review = 0
		  AND src.merged_into_artist_id IS NULL
		  AND p.artist_id <> c.artist_id
		  AND NOT EXISTS(SELECT 1 FROM artist_external_profiles own WHERE own.artist_id = c.artist_id AND own.source = 'musicbrainz')
		ORDER BY c.score DESC, c.id ASC`)
	if err != nil {
		return nil, err
	}
	type candRow struct {
		candID, srcID, ownerID int64
		source, extID, srcName string
	}
	var candRows []candRow
	for rows.Next() {
		var r candRow
		if err = rows.Scan(&r.candID, &r.srcID, &r.source, &r.extID, &r.ownerID, &r.srcName); err != nil {
			rows.Close()
			return nil, err
		}
		candRows = append(candRows, r)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if len(candRows) > 0 {
		targetIDSet := map[int64]bool{}
		targetIDs := make([]int64, 0, len(candRows))
		for _, r := range candRows {
			if targetID, ok := resolveCanonicalArtistFromMap(mergedParents, r.ownerID); ok && targetID != r.srcID && !targetIDSet[targetID] {
				targetIDSet[targetID] = true
				targetIDs = append(targetIDs, targetID)
			}
		}
		targetNames, err := s.loadArtistNamesByIDs(ctx, targetIDs)
		if err != nil {
			return nil, err
		}
		for _, r := range candRows {
			if seenSource[r.srcID] {
				continue
			}
			targetID, ok := resolveCanonicalArtistFromMap(mergedParents, r.ownerID)
			if !ok || targetID == r.srcID {
				continue
			}
			targetName, ok := targetNames[targetID]
			if !ok {
				continue
			}
			if isCompositeWithExemptions(exempt, r.srcID, r.srcName) || isCompositeWithExemptions(exempt, targetID, targetName) {
				continue
			}
			if rolledBackPairs[[2]int64{r.srcID, targetID}] {
				continue
			}
			seenSource[r.srcID] = true
			result = append(result, deterministicArtistConflict{
				SourceArtistID: r.srcID,
				TargetArtistID: targetID,
				CandidateID:    r.candID,
				Source:         r.source,
				ExternalID:     r.extID,
			})
		}
	}

	// 2. Unbound unmerged artists with verified TaggedMBID matching another
	// canonical artist's MusicBrainz profile AND passing ArtistProfileNameMatches.
	// Intersect directly in SQL against the normalized owned MBID set (using
	// idx_file_artist_identity_mbid) and batch-verify candidate tagged MBIDs in a
	// fixed number of queries instead of scanning all unbound artists or N+1 SQL.
	ownedMBIDList := make([]string, 0, len(mbOwners))
	for mbid := range mbOwners {
		ownedMBIDList = append(ownedMBIDList, mbid)
	}
	ownedMBIDsJSON, err := json.Marshal(ownedMBIDList)
	if err != nil {
		return nil, err
	}
	ownedArg := string(ownedMBIDsJSON)

	candidateSet := map[int64]bool{}
	collectCandidateID := func(artistID int64) {
		if !seenSource[artistID] {
			candidateSet[artistID] = true
		}
	}

	// 2a. Import-verified per-role identities (post-074), driven from owned MBIDs.
	idRows, err := s.db.QueryContext(ctx, `SELECT DISTINCT e.artist_id
		FROM audio_file_artist_identities e
		JOIN artists a ON a.id = e.artist_id
		WHERE LOWER(TRIM(e.mbid)) IN (SELECT value FROM json_each(?))
		  AND e.status <> 'conflict'
		  AND e.mbid <> ''
		  AND a.merged_into_artist_id IS NULL
		  AND NOT EXISTS(SELECT 1 FROM artist_external_profiles own WHERE own.artist_id = a.id AND own.source = 'musicbrainz')`, ownedArg)
	if err != nil {
		return nil, err
	}
	for idRows.Next() {
		var artistID int64
		if err = idRows.Scan(&artistID); err != nil {
			idRows.Close()
			return nil, err
		}
		collectCandidateID(artistID)
	}
	if err = idRows.Err(); err != nil {
		idRows.Close()
		return nil, err
	}
	idRows.Close()

	// 2b & 2c. Legacy pre-074 tags without per-role check/identity rows: skip
	// entirely on up-to-date libraries where every audio file has identity checks.
	var hasLegacyUnchecked bool
	if err = s.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM audio_files af
		WHERE NOT EXISTS(SELECT 1 FROM audio_file_identity_checks chk WHERE chk.audio_file_id = af.id)
	)`).Scan(&hasLegacyUnchecked); err != nil {
		return nil, err
	}
	if hasLegacyUnchecked {
		legacyTrackRows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ta.artist_id
			FROM audio_file_tags tag
			JOIN audio_files af ON af.id = tag.audio_file_id
			JOIN track_artists ta ON ta.track_id = af.track_id
			JOIN artists a ON a.id = ta.artist_id
			WHERE tag.field_name IN `+legacyMBIDTagFieldsSQL+`
			  AND LOWER(TRIM(tag.value)) IN (SELECT value FROM json_each(?))
			  AND a.merged_into_artist_id IS NULL
			  AND NOT EXISTS(SELECT 1 FROM artist_external_profiles own WHERE own.artist_id = a.id AND own.source = 'musicbrainz')
			  AND NOT EXISTS(SELECT 1 FROM audio_file_identity_checks chk WHERE chk.audio_file_id = af.id AND chk.role = ta.role)
			  AND NOT EXISTS(SELECT 1 FROM audio_file_artist_identities e WHERE e.audio_file_id = af.id AND e.role = ta.role)`, ownedArg)
		if err != nil {
			return nil, err
		}
		for legacyTrackRows.Next() {
			var artistID int64
			if err = legacyTrackRows.Scan(&artistID); err != nil {
				legacyTrackRows.Close()
				return nil, err
			}
			collectCandidateID(artistID)
		}
		if err = legacyTrackRows.Err(); err != nil {
			legacyTrackRows.Close()
			return nil, err
		}
		legacyTrackRows.Close()

		legacyAlbumRows, err := s.db.QueryContext(ctx, `SELECT DISTINCT aa.artist_id
			FROM audio_file_tags tag
			JOIN audio_files af ON af.id = tag.audio_file_id
			JOIN tracks t ON t.id = af.track_id
			JOIN album_artists aa ON aa.album_id = t.album_id
			JOIN artists a ON a.id = aa.artist_id
			WHERE `+legacyAlbumArtistTagPred+`
			  AND LOWER(TRIM(tag.value)) IN (SELECT value FROM json_each(?))
			  AND a.merged_into_artist_id IS NULL
			  AND NOT EXISTS(SELECT 1 FROM artist_external_profiles own WHERE own.artist_id = a.id AND own.source = 'musicbrainz')
			  AND NOT EXISTS(SELECT 1 FROM audio_file_identity_checks chk WHERE chk.audio_file_id = af.id AND chk.role = 'album_artist')
			  AND NOT EXISTS(SELECT 1 FROM audio_file_artist_identities e WHERE e.audio_file_id = af.id AND e.role = 'album_artist')`, ownedArg)
		if err != nil {
			return nil, err
		}
		for legacyAlbumRows.Next() {
			var artistID int64
			if err = legacyAlbumRows.Scan(&artistID); err != nil {
				legacyAlbumRows.Close()
				return nil, err
			}
			collectCandidateID(artistID)
		}
		if err = legacyAlbumRows.Err(); err != nil {
			legacyAlbumRows.Close()
			return nil, err
		}
		legacyAlbumRows.Close()
	}

	if len(candidateSet) == 0 {
		return result, nil
	}

	candidateIDs := make([]int64, 0, len(candidateSet))
	for id := range candidateSet {
		candidateIDs = append(candidateIDs, id)
	}
	sort.Slice(candidateIDs, func(i, j int) bool { return candidateIDs[i] < candidateIDs[j] })

	type verifiedCandidate struct {
		srcID    int64
		targetID int64
		mbid     string
	}
	verified := make([]verifiedCandidate, 0, len(candidateIDs))
	matchedMBIDSet := map[string]bool{}
	matchedMBIDs := make([]string, 0, len(candidateIDs))
	nameIDSet := map[int64]bool{}
	nameIDs := make([]int64, 0, len(candidateIDs)*2)
	addNameID := func(id int64) {
		if !nameIDSet[id] {
			nameIDSet[id] = true
			nameIDs = append(nameIDs, id)
		}
	}

	// Verify exact tagged MBID consistency across all candidate artists in one
	// fixed batch (handling conflicts, reverify flags, primary-artist overrides,
	// and legacy single-credit guards without per-artist N+1 queries).
	taggedByArtist, err := s.artistTaggedMBIDsBatch(ctx, candidateIDs)
	if err != nil {
		return nil, err
	}
	for _, srcID := range candidateIDs {
		mbid := taggedByArtist[srcID]
		if mbid == "" {
			continue
		}
		ownerID, ok := mbOwners[mbid]
		if !ok {
			continue
		}
		targetID, ok := resolveCanonicalArtistFromMap(mergedParents, ownerID)
		if !ok || targetID == srcID {
			continue
		}
		if rolledBackPairs[[2]int64{srcID, targetID}] {
			continue
		}
		verified = append(verified, verifiedCandidate{srcID: srcID, targetID: targetID, mbid: mbid})
		if !matchedMBIDSet[mbid] {
			matchedMBIDSet[mbid] = true
			matchedMBIDs = append(matchedMBIDs, mbid)
		}
		addNameID(srcID)
		addNameID(targetID)
	}
	if len(verified) == 0 {
		return result, nil
	}

	profiles, err := s.loadMusicBrainzProfilesByIDs(ctx, matchedMBIDs)
	if err != nil {
		return nil, err
	}
	names, err := s.loadArtistNamesByIDs(ctx, nameIDs)
	if err != nil {
		return nil, err
	}

	for _, vc := range verified {
		if seenSource[vc.srcID] {
			continue
		}
		srcName, okSrc := names[vc.srcID]
		targetName, okTgt := names[vc.targetID]
		profEntry, okProf := profiles[vc.mbid]
		if !okSrc || !okTgt || !okProf {
			continue
		}
		if !ArtistProfileNameMatches(srcName, profEntry.profile) {
			continue
		}
		if isCompositeWithExemptions(exempt, vc.srcID, srcName) || isCompositeWithExemptions(exempt, vc.targetID, targetName) {
			continue
		}
		seenSource[vc.srcID] = true
		result = append(result, deterministicArtistConflict{
			SourceArtistID: vc.srcID,
			TargetArtistID: vc.targetID,
			Source:         "musicbrainz",
			ExternalID:     vc.mbid,
		})
	}

	return result, nil
}

// CountConvergeableArtistConflicts returns the number of pre-existing duplicate
// artists eligible for safe deterministic same-MBID convergence.
func (s *Store) CountConvergeableArtistConflicts(ctx context.Context) (int, error) {
	items, err := s.findDeterministicArtistConflicts(ctx)
	if err != nil {
		return 0, err
	}
	return len(items), nil
}

// ConvergeDeterministicArtistConflicts batch-merges pre-existing same-MBID
// duplicate artists that satisfy all deterministic safety guards, writing
// auditable backfill merge records into artist_merge_operations.
func (s *Store) ConvergeDeterministicArtistConflicts(ctx context.Context) (ArtistConflictConvergenceResult, error) {
	items, err := s.findDeterministicArtistConflicts(ctx)
	if err != nil {
		return ArtistConflictConvergenceResult{}, err
	}
	var out ArtistConflictConvergenceResult
	for _, item := range items {
		var merged bool
		txErr := withBusyRetry(ctx, func() error {
			merged = false
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()

			var srcName string
			var srcMerged sql.NullInt64
			if err = tx.QueryRowContext(ctx, `SELECT COALESCE(user_display_name, display_name), merged_into_artist_id FROM artists WHERE id=?`, item.SourceArtistID).Scan(&srcName, &srcMerged); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				return err
			}
			if srcMerged.Valid {
				return nil
			}
			var ownMB int
			if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM artist_external_profiles WHERE artist_id=? AND source='musicbrainz'`, item.SourceArtistID).Scan(&ownMB); err != nil {
				return err
			}
			if ownMB > 0 {
				return nil
			}
			targetID, err := canonicalArtistID(ctx, tx, item.TargetArtistID)
			if err != nil || targetID == item.SourceArtistID {
				return err
			}
			var targetName string
			if err = tx.QueryRowContext(ctx, `SELECT COALESCE(user_display_name, display_name) FROM artists WHERE id=?`, targetID).Scan(&targetName); err != nil {
				return err
			}
			if srcComp, cErr := isCompositeArtistTx(ctx, tx, item.SourceArtistID, srcName); cErr != nil || srcComp {
				return cErr
			}
			if tgtComp, cErr := isCompositeArtistTx(ctx, tx, targetID, targetName); cErr != nil || tgtComp {
				return cErr
			}
			if rolledBack, rbErr := hasRolledBackArtistMergePairTx(ctx, tx, item.SourceArtistID, targetID); rbErr != nil || rolledBack {
				return rbErr
			}
			if item.CandidateID > 0 {
				var status string
				var manualOnly, score int
				err = tx.QueryRowContext(ctx, `SELECT status, requires_manual_review, score FROM artist_match_candidates WHERE id=? AND artist_id=?`, item.CandidateID, item.SourceArtistID).Scan(&status, &manualOnly, &score)
				if errors.Is(err, sql.ErrNoRows) || status != "candidate" || manualOnly != 0 || score < 92 {
					return nil
				}
				if err != nil {
					return err
				}
			}
			if _, err = mergeArtistsWithTriggerTx(ctx, tx, item.SourceArtistID, targetID, MergeTriggerBackfill); err != nil {
				return err
			}
			if item.CandidateID > 0 {
				if _, err = tx.ExecContext(ctx, `UPDATE artist_match_candidates SET status=CASE WHEN id=? THEN 'confirmed' ELSE 'rejected' END WHERE artist_id=? AND source=? AND status='candidate'`, item.CandidateID, item.SourceArtistID, item.Source); err != nil {
					return err
				}
			}
			if err = tx.Commit(); err != nil {
				return err
			}
			merged = true
			return nil
		})
		if txErr != nil {
			out.Failed++
		} else if merged {
			out.Merged++
		} else {
			out.Skipped++
		}
	}
	return out, nil
}
