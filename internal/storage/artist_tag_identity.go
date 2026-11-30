package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

const (
	roleTagExistsPred        = `((e.role='primary' AND tag.field_name IN ('MUSICBRAINZ_ARTISTID','MUSICBRAINZ ARTIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ARTISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ARTIST ID')) OR (e.role='album_artist' AND tag.field_name IN ('MUSICBRAINZ_ALBUMARTISTID','MUSICBRAINZ ALBUM ARTIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ALBUMARTISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ALBUM ARTIST ID')) OR (e.role='composer' AND tag.field_name IN ('MUSICBRAINZ_COMPOSERID','MUSICBRAINZ COMPOSER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_COMPOSERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ COMPOSER ID')) OR (e.role='lyricist' AND tag.field_name IN ('MUSICBRAINZ_LYRICISTID','MUSICBRAINZ LYRICIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_LYRICISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ LYRICIST ID')) OR (e.role='arranger' AND tag.field_name IN ('MUSICBRAINZ_ARRANGERID','MUSICBRAINZ ARRANGER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ARRANGERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ARRANGER ID')) OR (e.role='producer' AND tag.field_name IN ('MUSICBRAINZ_PRODUCERID','MUSICBRAINZ PRODUCER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_PRODUCERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ PRODUCER ID')))`
	legacyTagPred            = `((ta.role='primary' AND tag.field_name IN ('MUSICBRAINZ_ARTISTID','MUSICBRAINZ ARTIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ARTISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ARTIST ID') AND NOT EXISTS(SELECT 1 FROM track_primary_artist_state st WHERE st.track_id=ta.track_id AND st.active=1)) OR (ta.role='composer' AND tag.field_name IN ('MUSICBRAINZ_COMPOSERID','MUSICBRAINZ COMPOSER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_COMPOSERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ COMPOSER ID')) OR (ta.role='lyricist' AND tag.field_name IN ('MUSICBRAINZ_LYRICISTID','MUSICBRAINZ LYRICIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_LYRICISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ LYRICIST ID')) OR (ta.role='arranger' AND tag.field_name IN ('MUSICBRAINZ_ARRANGERID','MUSICBRAINZ ARRANGER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ARRANGERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ARRANGER ID')) OR (ta.role='producer' AND tag.field_name IN ('MUSICBRAINZ_PRODUCERID','MUSICBRAINZ PRODUCER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_PRODUCERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ PRODUCER ID')))`
	legacyGuard              = `NOT EXISTS(SELECT 1 FROM audio_file_identity_checks chk WHERE chk.audio_file_id=af.id AND chk.role=ta.role) AND NOT EXISTS(SELECT 1 FROM audio_file_artist_identities e WHERE e.audio_file_id=af.id AND e.role=ta.role) AND NOT EXISTS(SELECT 1 FROM audio_file_artist_identities c WHERE c.audio_file_id=af.id AND c.artist_id=ta.artist_id AND c.status='conflict') AND NOT EXISTS(SELECT 1 FROM track_artist_sources s WHERE s.track_id=ta.track_id AND s.role=ta.role AND s.source<>'file_tag') AND NOT EXISTS(SELECT 1 FROM artist_merge_relation_moves m JOIN artist_merge_operations op ON op.id=m.operation_id WHERE op.status='merged' AND m.relation_type='track' AND m.owner_id=ta.track_id AND m.role=ta.role) AND (SELECT COUNT(*) FROM track_artists p WHERE p.track_id=ta.track_id AND p.role=ta.role)=1`
	legacyAlbumArtistTagPred = `tag.field_name IN ('MUSICBRAINZ_ALBUMARTISTID','MUSICBRAINZ ALBUM ARTIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ALBUMARTISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ALBUM ARTIST ID')`
	legacyAlbumArtistGuard   = `NOT EXISTS(SELECT 1 FROM audio_file_identity_checks chk WHERE chk.audio_file_id=af.id AND chk.role='album_artist') AND NOT EXISTS(SELECT 1 FROM audio_file_artist_identities e WHERE e.audio_file_id=af.id AND e.role='album_artist') AND NOT EXISTS(SELECT 1 FROM audio_file_artist_identities c WHERE c.audio_file_id=af.id AND c.artist_id=aa.artist_id AND c.status='conflict') AND NOT EXISTS(SELECT 1 FROM artist_merge_relation_moves m JOIN artist_merge_operations op ON op.id=m.operation_id WHERE op.status='merged' AND m.relation_type='album' AND m.owner_id=aa.album_id) AND (SELECT COUNT(*) FROM album_artists p WHERE p.album_id=aa.album_id)=1`
)

type taggedIdentityScope int

const (
	taggedScopeAll taggedIdentityScope = iota
	taggedScopeSingle
	taggedScopeBatch
)

func legacyAlbumArtistTaggedIdentityQuery(single bool) string {
	if single {
		return legacyAlbumArtistTaggedIdentityQueryScoped(taggedScopeSingle)
	}
	return legacyAlbumArtistTaggedIdentityQueryScoped(taggedScopeAll)
}

func legacyAlbumArtistTaggedIdentityQueryScoped(scope taggedIdentityScope) string {
	switch scope {
	case taggedScopeSingle:
		return `SELECT aa.artist_id,af.id,'album_artist',tag.field_name,tag.value FROM album_artists aa JOIN tracks t ON t.album_id=aa.album_id JOIN audio_files af ON af.track_id=t.id JOIN audio_file_tags tag ON tag.audio_file_id=af.id WHERE aa.artist_id=? AND ` + legacyAlbumArtistTagPred + ` AND ` + legacyAlbumArtistGuard
	case taggedScopeBatch:
		return `SELECT aa.artist_id,af.id,'album_artist',tag.field_name,tag.value FROM album_artists aa JOIN tracks t ON t.album_id=aa.album_id JOIN audio_files af ON af.track_id=t.id JOIN audio_file_tags tag ON tag.audio_file_id=af.id WHERE aa.artist_id IN (SELECT value FROM json_each(?)) AND ` + legacyAlbumArtistTagPred + ` AND ` + legacyAlbumArtistGuard
	default:
		return `SELECT aa.artist_id,af.id,'album_artist',tag.field_name,tag.value FROM audio_file_tags tag JOIN audio_files af ON af.id=tag.audio_file_id JOIN tracks t ON t.id=af.track_id JOIN album_artists aa ON aa.album_id=t.album_id WHERE ` + legacyAlbumArtistTagPred + ` AND ` + legacyAlbumArtistGuard
	}
}

func taggedIdentityQuery(single bool) string {
	if single {
		return taggedIdentityQueryScoped(taggedScopeSingle)
	}
	return taggedIdentityQueryScoped(taggedScopeAll)
}

func taggedIdentityQueryScoped(scope taggedIdentityScope) string {
	filter := ""
	switch scope {
	case taggedScopeSingle:
		filter = "e.artist_id=? AND "
	case taggedScopeBatch:
		filter = "e.artist_id IN (SELECT value FROM json_each(?)) AND "
	}
	return `SELECT e.artist_id,e.role,e.mbid,e.status FROM audio_file_artist_identities e JOIN audio_files af ON af.id=e.audio_file_id WHERE ` + filter + `(e.role<>'primary' OR NOT EXISTS(SELECT 1 FROM track_primary_artist_state st WHERE st.track_id=af.track_id AND st.active=1)) AND (e.status='conflict' OR (NOT EXISTS(SELECT 1 FROM audio_file_identity_checks chk WHERE chk.audio_file_id=e.audio_file_id AND chk.role=e.role AND chk.status='blocked') AND EXISTS(SELECT 1 FROM audio_file_tags tag WHERE tag.audio_file_id=e.audio_file_id AND ` + roleTagExistsPred + `)))`
}

func reverifyIdentityQuery(single bool) string {
	if single {
		return reverifyIdentityQueryScoped(taggedScopeSingle)
	}
	return reverifyIdentityQueryScoped(taggedScopeAll)
}

func reverifyIdentityQueryScoped(scope taggedIdentityScope) string {
	filter := ""
	switch scope {
	case taggedScopeSingle:
		filter = "r.artist_id=? AND "
	case taggedScopeBatch:
		filter = "r.artist_id IN (SELECT value FROM json_each(?)) AND "
	}
	return `SELECT r.artist_id FROM audio_file_artist_reverify r JOIN audio_files af ON af.id=r.audio_file_id WHERE ` + filter + `(r.role<>'primary' OR NOT EXISTS(SELECT 1 FROM track_primary_artist_state st WHERE st.track_id=af.track_id AND st.active=1))`
}

func legacyTaggedIdentityQuery(single bool) string {
	if single {
		return legacyTaggedIdentityQueryScoped(taggedScopeSingle)
	}
	return legacyTaggedIdentityQueryScoped(taggedScopeAll)
}

func legacyTaggedIdentityQueryScoped(scope taggedIdentityScope) string {
	switch scope {
	case taggedScopeSingle:
		return `SELECT ta.artist_id,af.id,ta.role,tag.field_name,tag.value FROM track_artists ta JOIN audio_files af ON af.track_id=ta.track_id JOIN audio_file_tags tag ON tag.audio_file_id=af.id WHERE ta.artist_id=? AND ` + legacyTagPred + ` AND ` + legacyGuard
	case taggedScopeBatch:
		return `SELECT ta.artist_id,af.id,ta.role,tag.field_name,tag.value FROM track_artists ta JOIN audio_files af ON af.track_id=ta.track_id JOIN audio_file_tags tag ON tag.audio_file_id=af.id WHERE ta.artist_id IN (SELECT value FROM json_each(?)) AND ` + legacyTagPred + ` AND ` + legacyGuard
	default:
		return `SELECT ta.artist_id,af.id,ta.role,tag.field_name,tag.value FROM audio_file_tags tag JOIN audio_files af ON af.id=tag.audio_file_id JOIN track_artists ta ON ta.track_id=af.track_id WHERE tag.field_name IN ('MUSICBRAINZ_ARTISTID','MUSICBRAINZ ARTIST ID','MUSICBRAINZ_COMPOSERID','MUSICBRAINZ COMPOSER ID','MUSICBRAINZ_LYRICISTID','MUSICBRAINZ LYRICIST ID','MUSICBRAINZ_ARRANGERID','MUSICBRAINZ ARRANGER ID','MUSICBRAINZ_PRODUCERID','MUSICBRAINZ PRODUCER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ARTISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ARTIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_COMPOSERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ COMPOSER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_LYRICISTID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ LYRICIST ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_ARRANGERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ ARRANGER ID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ_PRODUCERID','----:ORG.MUSICBRAINZ.ITUNES:MUSICBRAINZ PRODUCER ID') AND ` + legacyTagPred + ` AND ` + legacyGuard
	}
}

// Only unambiguous single-person-per-role credits (pre-074 legacy rows) or
// import-verified per-role alignments provide identity evidence.
func (s *Store) artistTaggedMBIDs(ctx context.Context, artistID int64) (map[int64]string, error) {
	if artistID > 0 {
		return s.queryArtistTaggedMBIDs(ctx, taggedScopeSingle, artistID)
	}
	return s.queryArtistTaggedMBIDs(ctx, taggedScopeAll, nil)
}

func (s *Store) artistTaggedMBIDsBatch(ctx context.Context, artistIDs []int64) (map[int64]string, error) {
	if len(artistIDs) == 0 {
		return map[int64]string{}, nil
	}
	if len(artistIDs) == 1 {
		return s.queryArtistTaggedMBIDs(ctx, taggedScopeSingle, artistIDs[0])
	}
	encoded, err := json.Marshal(artistIDs)
	if err != nil {
		return nil, err
	}
	return s.queryArtistTaggedMBIDs(ctx, taggedScopeBatch, string(encoded))
}

func (s *Store) queryArtistTaggedMBIDs(ctx context.Context, scope taggedIdentityScope, arg any) (map[int64]string, error) {
	result := map[int64]string{}
	inconsistent := map[int64]bool{}

	record := func(artist int64, mbid string) {
		if previous := result[artist]; previous != "" && previous != mbid {
			inconsistent[artist] = true
		}
		result[artist] = mbid
	}

	query := func(sqlText string) (*sql.Rows, error) {
		if scope == taggedScopeAll {
			return s.db.QueryContext(ctx, sqlText)
		}
		return s.db.QueryContext(ctx, sqlText, arg)
	}

	evidence, err := query(taggedIdentityQueryScoped(scope))
	if err != nil {
		return nil, err
	}
	for evidence.Next() {
		var artist int64
		var role, mbid, status string
		if err = evidence.Scan(&artist, &role, &mbid, &status); err != nil {
			evidence.Close()
			return nil, err
		}
		_ = role
		if status == "conflict" {
			inconsistent[artist] = true
			continue
		}
		if normalized := normalizedArtistMBID(mbid); normalized != "" {
			record(artist, normalized)
		}
	}
	if err = evidence.Err(); err != nil {
		evidence.Close()
		return nil, err
	}
	evidence.Close()

	reverify, err := query(reverifyIdentityQueryScoped(scope))
	if err != nil {
		return nil, err
	}
	for reverify.Next() {
		var artist int64
		if err = reverify.Scan(&artist); err != nil {
			reverify.Close()
			return nil, err
		}
		inconsistent[artist] = true
	}
	if err = reverify.Err(); err != nil {
		reverify.Close()
		return nil, err
	}
	reverify.Close()

	rows, err := query(legacyTaggedIdentityQueryScoped(scope))
	if err != nil {
		return nil, err
	}
	type fileRoleKey struct {
		artist, file int64
		role         string
	}
	type fileEvidence struct {
		artist int64
		byKey  map[string][]string
	}
	files := map[fileRoleKey]*fileEvidence{}
	scanLegacy := func(legacyRows *sql.Rows) error {
		defer legacyRows.Close()
		for legacyRows.Next() {
			var artist, file int64
			var role, fieldName, value string
			if err = legacyRows.Scan(&artist, &file, &role, &fieldName, &value); err != nil {
				return err
			}
			key := fileRoleKey{artist: artist, file: file, role: role}
			if files[key] == nil {
				files[key] = &fileEvidence{artist: artist, byKey: map[string][]string{}}
			}
			upperKey := strings.ToUpper(strings.TrimSpace(fieldName))
			files[key].byKey[upperKey] = append(files[key].byKey[upperKey], strings.Split(value, ";")...)
		}
		return legacyRows.Err()
	}
	if err = scanLegacy(rows); err != nil {
		return nil, err
	}
	albumRows, err := query(legacyAlbumArtistTaggedIdentityQueryScoped(scope))
	if err != nil {
		return nil, err
	}
	if err = scanLegacy(albumRows); err != nil {
		return nil, err
	}
	for _, file := range files {
		agreed := ""
		ambiguous := false
		for _, vals := range file.byKey {
			if len(vals) != 1 {
				ambiguous = true
				break
			}
			id := normalizedArtistMBID(vals[0])
			if id == "" {
				ambiguous = true
				break
			}
			if agreed != "" && agreed != id {
				ambiguous = true
				break
			}
			agreed = id
		}
		if ambiguous {
			inconsistent[file.artist] = true
			continue
		}
		if agreed != "" {
			record(file.artist, agreed)
		}
	}
	for artist := range inconsistent {
		delete(result, artist)
	}
	return result, nil
}
func normalizedArtistMBID(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) != 36 {
		return ""
	}
	for i, c := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return ""
			}
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	if value == "00000000-0000-0000-0000-000000000000" {
		return ""
	}
	return value
}
