package dailydiscovery

import (
	"regexp"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/listenbrainz"
	"github.com/lux032/032music-server/internal/storage"
)

var (
	reTrailingParen = regexp.MustCompile(`\s*[\(\[（【][^\)\]）】]{1,48}[\)\]）】]\s*$`)
	reVersionWords  = regexp.MustCompile(`(?i)\b(single|ep|album|mini[- ]?album|deluxe|edition|complete|remaster(?:ed)?|tv\s*size|short\s*ver|full\s*ver|radio\s*edit|feat\.?|ft\.?|bonus|ver\.?|version|live|acoustic|mix|remix)\b`)
	reInstrumental  = regexp.MustCompile(`(?i)(instrumental|off\s*vocal|backing\s*track|minus\s*one|karaoke|カラオケ|インスト)`)
)

// NormalizeReleaseTitle strips common edition/version suffixes and normalizes via NFKC+casefold.
func NormalizeReleaseTitle(raw string) string {
	s := strings.TrimSpace(raw)
	s = stripReleaseTypeSuffix(s)
	// Strip trailing bracketed edition tags like "(Deluxe Edition)", "(feat. X)", "(Remastered)"
	// while keeping the core title intact.
	for i := 0; i < 3; i++ {
		loc := reTrailingParen.FindStringIndex(s)
		if loc == nil {
			break
		}
		inner := s[loc[0]:loc[1]]
		rest := strings.TrimSpace(s[:loc[0]])
		if rest == "" {
			break
		}
		if reVersionWords.MatchString(inner) || strings.Contains(inner, "盤") || strings.Contains(inner, "版") {
			s = rest
			continue
		}
		break
	}
	return storage.NormalizeDailyDiscoveryKey(s)
}

// BuildReleaseKey constructs the permanent deduplication key canonical_artist::normalized_title.
func BuildReleaseKey(resolver *AliasResolver, artist, title string) string {
	ca := resolver.Canonical(artist)
	nt := NormalizeReleaseTitle(title)
	if ca == "" || nt == "" {
		return ""
	}
	return ca + "::" + nt
}

// IsFutureRelease reports whether releaseDate (YYYY-MM-DD) is strictly after todayDate (YYYY-MM-DD).
func IsFutureRelease(releaseDate, todayDate string) bool {
	rd := strings.TrimSpace(releaseDate)
	td := strings.TrimSpace(todayDate)
	if len(rd) < 10 || len(td) < 10 {
		return false
	}
	return rd[:10] > td[:10]
}

// ListenIndex indexes ListenBrainz historical listens by canonical artist for fast
// release & track cross-verification.
type ListenIndex struct {
	resolver   *AliasResolver
	byArtist   map[string][]indexedListen
	trackKeys  map[string]map[string]int64 // canonicalArtist -> normalizedTrack -> latest listened_at
	releaseKey map[string]map[string]int64 // canonicalArtist -> normalizedRelease -> latest listened_at
	totalCount map[string]int              // canonicalArtist -> count in window
}

type indexedListen struct {
	listenedAt int64
	trackKey   string
	releaseKey string
}

func NewListenIndex(resolver *AliasResolver, listens []listenbrainz.Listen) *ListenIndex {
	idx := &ListenIndex{
		resolver:   resolver,
		byArtist:   map[string][]indexedListen{},
		trackKeys:  map[string]map[string]int64{},
		releaseKey: map[string]map[string]int64{},
		totalCount: map[string]int{},
	}
	idx.Add(listens)
	return idx
}

func (idx *ListenIndex) Add(listens []listenbrainz.Listen) {
	for _, l := range listens {
		tk := NormalizeReleaseTitle(l.TrackName)
		rk := NormalizeReleaseTitle(l.ReleaseName)
		// Index under the full artist credit and every credited segment.
		keys := map[string]bool{}
		if ck := idx.resolver.Canonical(l.ArtistName); ck != "" {
			keys[ck] = true
		}
		for _, part := range splitArtistSegments(l.ArtistName) {
			if ck := idx.resolver.Canonical(part); ck != "" {
				keys[ck] = true
			}
		}
		for ck := range keys {
			idx.totalCount[ck]++
			idx.byArtist[ck] = append(idx.byArtist[ck], indexedListen{
				listenedAt: l.ListenedAt,
				trackKey:   tk,
				releaseKey: rk,
			})
			if tk != "" {
				if idx.trackKeys[ck] == nil {
					idx.trackKeys[ck] = map[string]int64{}
				}
				if l.ListenedAt >= idx.trackKeys[ck][tk] {
					idx.trackKeys[ck][tk] = l.ListenedAt
				}
			}
			if rk != "" {
				if idx.releaseKey[ck] == nil {
					idx.releaseKey[ck] = map[string]int64{}
				}
				if l.ListenedAt >= idx.releaseKey[ck][rk] {
					idx.releaseKey[ck][rk] = l.ListenedAt
				}
			}
		}
	}
}

// HasHeardRelease checks whether the user has listened to this release (by release title
// or matching single track title). If releaseDate is provided, listens up to 3 days prior
// (for timezone/pre-release streaming drops) or later count.
func (idx *ListenIndex) HasHeardRelease(artist, title, releaseDate string) bool {
	if idx == nil {
		return false
	}
	ck := idx.resolver.Canonical(artist)
	nt := NormalizeReleaseTitle(title)
	if ck == "" || nt == "" {
		return false
	}
	var minTS int64
	if len(releaseDate) >= 10 {
		if ts, err := time.Parse("2006-01-02", releaseDate[:10]); err == nil {
			minTS = ts.Add(-72 * time.Hour).Unix()
		}
	}
	if ts, ok := idx.releaseKey[ck][nt]; ok && (minTS == 0 || ts == 0 || ts >= minTS) {
		return true
	}
	if ts, ok := idx.trackKeys[ck][nt]; ok && (minTS == 0 || ts == 0 || ts >= minTS) {
		return true
	}
	return false
}

// HasHeardTrack checks whether the user has any listen for a specific track by canonicalArtist.
func (idx *ListenIndex) HasHeardTrack(canonicalArtist, trackTitle string) bool {
	if idx == nil || canonicalArtist == "" {
		return false
	}
	tk := NormalizeReleaseTitle(trackTitle)
	if tk == "" {
		return false
	}
	_, ok := idx.trackKeys[canonicalArtist][tk]
	return ok
}

// WindowPlayCount returns the number of indexed listens for an artist.
func (idx *ListenIndex) WindowPlayCount(artist string) int {
	if idx == nil {
		return 0
	}
	return idx.totalCount[idx.resolver.Canonical(artist)]
}

// AlbumTrackAudit summarizes new vs already-heard/previously-reported single tracks on an Album/EP.
type AlbumTrackAudit struct {
	TotalTracks         int
	NewTrackCount       int
	ExcludedSingleCount int
	ExcludedTitles      []string
	FullyOld            bool
}

// AuditAlbumTracks inspects an album/EP's full tracklist against ListenBrainz listens,
// previously seen/reported singles by the same artist, and any explicit excluded single titles.
func AuditAlbumTracks(
	resolver *AliasResolver,
	artist string,
	tracks []string,
	listens *ListenIndex,
	seenReleases []storage.DailyDiscoverySeenRelease,
	explicitExcluded []string,
) AlbumTrackAudit {
	if len(tracks) == 0 {
		return AlbumTrackAudit{}
	}
	ck := resolver.Canonical(artist)
	known := map[string]bool{}
	for _, s := range seenReleases {
		if s.CanonicalArtist != "" && s.CanonicalArtist != ck {
			continue
		}
		// Only count prior Single dispositions (not ignored items or unrelated albums) as known old singles.
		if s.ReleaseType != "" && !strings.EqualFold(s.ReleaseType, "Single") {
			continue
		}
		if s.Disposition != "reported" && s.Disposition != "listened" && s.Disposition != "acquired" {
			continue
		}
		if k := NormalizeReleaseTitle(s.Title); k != "" {
			known[k] = true
		}
	}
	for _, ex := range explicitExcluded {
		if k := NormalizeReleaseTitle(ex); k != "" {
			known[k] = true
		}
	}

	var audit AlbumTrackAudit
	seenTrack := map[string]bool{}
	for _, tr := range tracks {
		trimmed := strings.TrimSpace(tr)
		if trimmed == "" || isInstrumentalTrack(trimmed) {
			continue
		}
		tk := NormalizeReleaseTitle(trimmed)
		if tk == "" || seenTrack[tk] {
			continue
		}
		seenTrack[tk] = true
		audit.TotalTracks++
		if known[tk] || (listens != nil && listens.HasHeardTrack(ck, trimmed)) {
			audit.ExcludedSingleCount++
			audit.ExcludedTitles = append(audit.ExcludedTitles, trimmed)
		} else {
			audit.NewTrackCount++
		}
	}
	if audit.TotalTracks > 0 && audit.NewTrackCount == 0 {
		audit.FullyOld = true
	}
	return audit
}

func isInstrumentalTrack(title string) bool {
	return reInstrumental.MatchString(title)
}
