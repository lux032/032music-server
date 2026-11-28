package dailydiscovery

import (
	"sort"
	"strings"
	"unicode"

	"github.com/lux032/032music-server/internal/listenbrainz"
	"github.com/lux032/032music-server/internal/storage"
)

// AliasResolver merges artist name aliases from both the local library merge chain
// and user-maintained external alias groups using Union-Find.
type AliasResolver struct {
	parent  map[string]string
	members map[string][]string // root -> ordered unique display names
	seen    map[string]map[string]bool
}

func NewAliasResolver(localGroups [][]string, userGroups []storage.DailyDiscoveryAliasGroup) *AliasResolver {
	r := &AliasResolver{
		parent:  map[string]string{},
		members: map[string][]string{},
		seen:    map[string]map[string]bool{},
	}
	for _, g := range localGroups {
		r.AddGroup(g)
	}
	for _, g := range userGroups {
		r.AddGroup(g.Names)
	}
	return r
}

func (r *AliasResolver) AddGroup(names []string) {
	var firstKey string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		k := storage.NormalizeDailyDiscoveryKey(name)
		if name == "" || k == "" {
			continue
		}
		r.ensure(k, name)
		if firstKey == "" {
			firstKey = k
		} else {
			r.union(firstKey, k)
		}
	}
}

func (r *AliasResolver) ensure(k, display string) {
	if _, ok := r.parent[k]; !ok {
		r.parent[k] = k
		r.seen[k] = map[string]bool{}
	}
	root := r.find(k)
	if display != "" && !r.seen[root][k] {
		r.seen[root][k] = true
		r.members[root] = append(r.members[root], display)
	}
}

func (r *AliasResolver) find(k string) string {
	p, ok := r.parent[k]
	if !ok {
		return k
	}
	if p == k {
		return k
	}
	root := r.find(p)
	r.parent[k] = root
	return root
}

func (r *AliasResolver) union(a, b string) {
	ra, rb := r.find(a), r.find(b)
	if ra == rb {
		return
	}
	// Keep ra as root so the first/local primary group stays stable.
	r.parent[rb] = ra
	if r.seen[ra] == nil {
		r.seen[ra] = map[string]bool{}
	}
	for _, name := range r.members[rb] {
		nk := storage.NormalizeDailyDiscoveryKey(name)
		if !r.seen[ra][nk] {
			r.seen[ra][nk] = true
			r.members[ra] = append(r.members[ra], name)
		}
	}
	delete(r.members, rb)
	delete(r.seen, rb)
}

// Canonical returns the unified canonical key for an artist name.
func (r *AliasResolver) Canonical(name string) string {
	k := storage.NormalizeDailyDiscoveryKey(name)
	if k == "" || r == nil {
		return k
	}
	if _, ok := r.parent[k]; !ok {
		return k
	}
	return r.find(k)
}

// Aliases returns all known display variants for an artist (always including name itself).
func (r *AliasResolver) Aliases(name string) []string {
	trimmed := strings.TrimSpace(name)
	k := storage.NormalizeDailyDiscoveryKey(trimmed)
	if k == "" {
		return nil
	}
	if r == nil {
		return []string{trimmed}
	}
	if _, ok := r.parent[k]; !ok {
		return []string{trimmed}
	}
	root := r.find(k)
	out := make([]string, 0, len(r.members[root])+1)
	seen := map[string]bool{}
	for _, m := range r.members[root] {
		nk := storage.NormalizeDailyDiscoveryKey(m)
		if nk != "" && !seen[nk] {
			seen[nk] = true
			out = append(out, m)
		}
	}
	if trimmed != "" && !seen[k] {
		out = append(out, trimmed)
	}
	return out
}

// SameArtist reports whether two artist names refer to the same canonical artist.
func (r *AliasResolver) SameArtist(a, b string) bool {
	ca, cb := r.Canonical(a), r.Canonical(b)
	return ca != "" && ca == cb
}

// CreditMatchesCanonical checks if a full track/album artist credit (which may include
// collaborations like "A feat. B" or "A & B") matches targetCanonical.
func (r *AliasResolver) CreditMatchesCanonical(credit, targetCanonical string) bool {
	if targetCanonical == "" {
		return false
	}
	if r.Canonical(credit) == targetCanonical {
		return true
	}
	for _, part := range splitArtistSegments(credit) {
		if r.Canonical(part) == targetCanonical {
			return true
		}
	}
	return false
}

// MergedArtistStat holds merged ListenBrainz stats across all aliases of one artist.
type MergedArtistStat struct {
	CanonicalKey string
	DisplayName  string
	Names        []string
	MBIDs        []string
	AllTimePlays int
	QuarterPlays int
	WeekPlays    int
	IsTop30      bool
	IsRising     bool
}

// MergeArtistStats aggregates all_time, quarter, and week ListenBrainz stats by canonical artist,
// dynamically identifying the Top 30 frequently-listened artists and rising artists.
func MergeArtistStats(
	resolver *AliasResolver,
	allTime, quarter, week []listenbrainz.ArtistStat,
	localMBIDs map[string]string,
) ([]*MergedArtistStat, map[string]*MergedArtistStat) {
	byKey := map[string]*MergedArtistStat{}
	bestNameScore := map[string]int{}
	seenName := map[string]map[string]bool{}
	seenMBID := map[string]map[string]bool{}

	ensure := func(rawName string, mbids []string, weight int) *MergedArtistStat {
		name := strings.TrimSpace(rawName)
		ck := resolver.Canonical(name)
		if ck == "" {
			return nil
		}
		st := byKey[ck]
		if st == nil {
			st = &MergedArtistStat{CanonicalKey: ck}
			byKey[ck] = st
			seenName[ck] = map[string]bool{}
			seenMBID[ck] = map[string]bool{}
			for _, alias := range resolver.Aliases(name) {
				ak := storage.NormalizeDailyDiscoveryKey(alias)
				if ak != "" && !seenName[ck][ak] {
					seenName[ck][ak] = true
					st.Names = append(st.Names, alias)
				}
				if localMBIDs != nil {
					if mid := localMBIDs[ak]; mid != "" && !seenMBID[ck][mid] {
						seenMBID[ck][mid] = true
						st.MBIDs = append(st.MBIDs, mid)
					}
				}
			}
		}
		nk := storage.NormalizeDailyDiscoveryKey(name)
		if name != "" && !seenName[ck][nk] {
			seenName[ck][nk] = true
			st.Names = append(st.Names, name)
		}
		// Prefer the highest-count surface name (tie-break toward CJK original script).
		score := weight * 10
		if hasCJK(name) {
			score += 5
		}
		if st.DisplayName == "" || score > bestNameScore[ck] {
			st.DisplayName = name
			bestNameScore[ck] = score
		}
		for _, mid := range mbids {
			if mid != "" && !seenMBID[ck][mid] {
				seenMBID[ck][mid] = true
				st.MBIDs = append(st.MBIDs, mid)
			}
		}
		if localMBIDs != nil {
			if mid := localMBIDs[nk]; mid != "" && !seenMBID[ck][mid] {
				seenMBID[ck][mid] = true
				st.MBIDs = append(st.MBIDs, mid)
			}
		}
		return st
	}

	for _, a := range allTime {
		if st := ensure(a.ArtistName, a.ArtistMBIDs, a.ListenCount+1000); st != nil {
			st.AllTimePlays += a.ListenCount
		}
	}
	for _, a := range quarter {
		if st := ensure(a.ArtistName, a.ArtistMBIDs, a.ListenCount+100); st != nil {
			st.QuarterPlays += a.ListenCount
		}
	}
	for _, a := range week {
		if st := ensure(a.ArtistName, a.ArtistMBIDs, a.ListenCount+10); st != nil {
			st.WeekPlays += a.ListenCount
		}
	}

	all := make([]*MergedArtistStat, 0, len(byKey))
	for _, st := range byKey {
		all = append(all, st)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].AllTimePlays != all[j].AllTimePlays {
			return all[i].AllTimePlays > all[j].AllTimePlays
		}
		if all[i].QuarterPlays != all[j].QuarterPlays {
			return all[i].QuarterPlays > all[j].QuarterPlays
		}
		return all[i].DisplayName < all[j].DisplayName
	})

	// Mark dynamic all_time Top 30.
	for i, st := range all {
		if i < 30 && st.AllTimePlays > 0 {
			st.IsTop30 = true
		}
	}

	// Mark rising artists (not in Top 30, strong week or quarter momentum).
	byRecent := make([]*MergedArtistStat, 0, len(all))
	for _, st := range all {
		if !st.IsTop30 && (st.WeekPlays > 0 || st.QuarterPlays > 0) {
			byRecent = append(byRecent, st)
		}
	}
	sort.Slice(byRecent, func(i, j int) bool {
		scoreI := byRecent[i].WeekPlays*4 + byRecent[i].QuarterPlays
		scoreJ := byRecent[j].WeekPlays*4 + byRecent[j].QuarterPlays
		if scoreI != scoreJ {
			return scoreI > scoreJ
		}
		return byRecent[i].DisplayName < byRecent[j].DisplayName
	})
	for i, st := range byRecent {
		if st.WeekPlays >= 12 || st.QuarterPlays >= 40 || (i < 10 && (st.WeekPlays >= 5 || st.QuarterPlays >= 15)) {
			st.IsRising = true
		}
	}

	return all, byKey
}

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			return true
		}
	}
	return false
}
