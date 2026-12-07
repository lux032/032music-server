package enrichment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/lux032/032music-server/internal/netfetch"
	"github.com/lux032/032music-server/internal/storage"
	"github.com/lux032/032music-server/internal/tagging"
)

const (
	manualImageSessionTTL        = 30 * time.Minute
	manualImageSessionMaxEntries = 256
	manualStructuredSourceBudget = 4 * time.Second
)

// ErrManualCandidateExpired indicates an ephemeral manual search token is
// missing, expired, or bound to a different artist.
var ErrManualCandidateExpired = errors.New("候选预览已过期，请重新点击联网搜索")

// ManualArtistImageCandidate is a single ephemeral avatar option rendered in
// the artist edit drawer without polluting the global review queue.
type ManualArtistImageCandidate struct {
	Token         string `json:"token"`
	Source        string `json:"source"`
	SourceHost    string `json:"sourceHost,omitempty"`
	PageURL       string `json:"pageUrl,omitempty"`
	Title         string `json:"title,omitempty"`
	Confidence    string `json:"confidence"`
	VLMConfidence int    `json:"vlmConfidence,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
}

// ManualArtistImageSearchResult is returned by on-demand multi-candidate avatar
// search in the artist edit drawer.
type ManualArtistImageSearchResult struct {
	Found      bool                         `json:"found"`
	Candidates []ManualArtistImageCandidate `json:"candidates"`
	Diagnostic WebImageDiagnostic           `json:"diagnostic"`
}

type manualImageSessionEntry struct {
	Token         string
	ArtistID      int64
	Source        string
	ImageURL      string
	PageURL       string
	Title         string
	Confidence    string
	VLMConfidence int
	VerifiedByVLM bool
	VLMModel      string
	Reason        string
	Hash          string
	MIMEType      string
	Ext           string
	SnapshotPath  string
	Width         int
	Height        int
	CreatedAt     time.Time
	ExpiresAt     time.Time
}

func newManualCandidateToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func extractDisplayHost(pageURL, imageURL string) string {
	for _, raw := range []string{pageURL, imageURL} {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Hostname() != "" {
			return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		}
	}
	return ""
}

func extractWikipediaLangTitle(rawURL string) (string, string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", "", false
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasSuffix(host, ".wikipedia.org") {
		return "", "", false
	}
	lang := strings.TrimSuffix(host, ".wikipedia.org")
	if lang == "" || strings.Contains(lang, ".") {
		return "", "", false
	}
	if !strings.HasPrefix(u.Path, "/wiki/") {
		return "", "", false
	}
	title, err := url.PathUnescape(strings.TrimPrefix(u.Path, "/wiki/"))
	if err != nil || strings.TrimSpace(title) == "" {
		return "", "", false
	}
	return lang, strings.ReplaceAll(strings.TrimSpace(title), "_", " "), true
}

func (m *Manager) manualPreviewDir() string {
	if m.imageDirectory == "" {
		return ""
	}
	return filepath.Join(m.imageDirectory, "manual-previews")
}

// writeImmutableManualSnapshot persists content-addressed bytes keyed by SHA-256
// hash so a token can never preview or adopt bytes different from what was verified.
func (m *Manager) writeImmutableManualSnapshot(hash, ext string, data []byte) (string, error) {
	dir := m.manualPreviewDir()
	if dir == "" || strings.TrimSpace(hash) == "" || len(data) == 0 {
		return "", errors.New("manual preview directory unavailable")
	}
	if ext == "" {
		ext = ".img"
	}
	return writeCacheFile(dir, hash+ext, data)
}

func (m *Manager) readVerifiedManualSnapshot(entry manualImageSessionEntry) ([]byte, string, string, bool) {
	if strings.TrimSpace(entry.SnapshotPath) == "" || strings.TrimSpace(entry.Hash) == "" {
		return nil, "", "", false
	}
	raw, err := os.ReadFile(entry.SnapshotPath)
	if err != nil || len(raw) == 0 {
		return nil, "", "", false
	}
	actualHash := fmt.Sprintf("%x", sha256.Sum256(raw))
	if actualHash != entry.Hash {
		return nil, "", "", false
	}
	detected := http.DetectContentType(raw)
	ext := map[string]string{
		"image/jpeg": ".jpg",
		"image/png":  ".png",
		"image/gif":  ".gif",
		"image/webp": ".webp",
	}[detected]
	if ext == "" {
		return nil, "", "", false
	}
	return raw, detected, ext, true
}

func (m *Manager) storeManualImageSession(entry manualImageSessionEntry) {
	now := m.clockNow()
	m.manualImageMu.Lock()
	defer m.manualImageMu.Unlock()
	if m.manualImageSessions == nil {
		m.manualImageSessions = make(map[string]manualImageSessionEntry)
	}
	for k, existing := range m.manualImageSessions {
		if !existing.ExpiresAt.After(now) {
			delete(m.manualImageSessions, k)
		}
	}
	for len(m.manualImageSessions) >= manualImageSessionMaxEntries {
		var oldestKey string
		var oldestTime time.Time
		for k, existing := range m.manualImageSessions {
			if oldestKey == "" || existing.CreatedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = existing.CreatedAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m.manualImageSessions, oldestKey)
	}
	m.manualImageSessions[entry.Token] = entry
}

func (m *Manager) lookupManualImageSession(artistID int64, token string) (manualImageSessionEntry, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return manualImageSessionEntry{}, false
	}
	now := m.clockNow()
	m.manualImageMu.Lock()
	defer m.manualImageMu.Unlock()
	entry, ok := m.manualImageSessions[token]
	if !ok {
		return manualImageSessionEntry{}, false
	}
	if !entry.ExpiresAt.After(now) {
		delete(m.manualImageSessions, token)
		return manualImageSessionEntry{}, false
	}
	if entry.ArtistID != artistID {
		return manualImageSessionEntry{}, false
	}
	return entry, true
}

// reserveManualAdoption atomically validates the token and marks artistID as
// adopting so two concurrent adopt requests for the same artist cannot race.
func (m *Manager) reserveManualAdoption(artistID int64, token string) (manualImageSessionEntry, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return manualImageSessionEntry{}, ErrManualCandidateExpired
	}
	now := m.clockNow()
	m.manualImageMu.Lock()
	defer m.manualImageMu.Unlock()
	entry, ok := m.manualImageSessions[token]
	if !ok {
		return manualImageSessionEntry{}, ErrManualCandidateExpired
	}
	if !entry.ExpiresAt.After(now) {
		delete(m.manualImageSessions, token)
		return manualImageSessionEntry{}, ErrManualCandidateExpired
	}
	if entry.ArtistID != artistID {
		return manualImageSessionEntry{}, ErrManualCandidateExpired
	}
	if m.manualAdoptInFlight == nil {
		m.manualAdoptInFlight = make(map[int64]bool)
	}
	if m.manualAdoptInFlight[artistID] {
		return manualImageSessionEntry{}, storage.ErrArtistImageBackfillState
	}
	m.manualAdoptInFlight[artistID] = true
	return entry, nil
}

func (m *Manager) finishManualAdoption(artistID int64, clearArtistTokens bool) {
	m.manualImageMu.Lock()
	defer m.manualImageMu.Unlock()
	delete(m.manualAdoptInFlight, artistID)
	if clearArtistTokens {
		for k, existing := range m.manualImageSessions {
			if existing.ArtistID == artistID {
				delete(m.manualImageSessions, k)
			}
		}
	}
}

func withSourceBudget(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if parent.Err() != nil {
		return parent, func() {}
	}
	return context.WithTimeout(parent, d)
}

// SearchArtistImageCandidatesNow runs an on-demand multi-source avatar lookup
// for the artist edit drawer, merging structured sources (Deezer, Bangumi,
// confirmed Wikipedia biographies, confirmed external profiles) with enhanced
// Tier 3 web/image search. Discovered candidates are cached as immutable
// content-addressed session previews (max 4) and never inserted into
// artist_image_candidates or artist_image_rejections.
func (m *Manager) SearchArtistImageCandidatesNow(ctx context.Context, artistID int64) (ManualArtistImageSearchResult, error) {
	var zero ManualArtistImageSearchResult
	if _, err := m.store.ArtistImageBackfillSubjectForMode(ctx, artistID, "all"); err != nil {
		return zero, err
	}
	settings, err := m.store.ArtistImageSettings(ctx)
	if err != nil {
		return zero, err
	}
	anchor, err := m.store.ArtistBiographyAnchor(ctx, artistID)
	if err != nil {
		return zero, err
	}
	exclusions, err := m.store.ArtistImageRejections(ctx, artistID)
	if err != nil {
		return zero, err
	}
	if exclusions.URLs == nil {
		exclusions.URLs = map[string]bool{}
	}
	if exclusions.Hashes == nil {
		exclusions.Hashes = map[string]bool{}
	}
	if eff, effErr := m.store.ArtistEffectiveImageCache(ctx, artistID); effErr == nil {
		if u := strings.TrimSpace(eff.RemoteURL); u != "" {
			exclusions.URLs[u] = true
		}
		if h := strings.TrimSpace(eff.ContentHash); h != "" {
			exclusions.Hashes[h] = true
		}
	}
	officialURLs, _ := m.store.ArtistConfirmedPageURLs(ctx, artistID)
	bioSummary := m.artistBiographySummary(ctx, artistID)

	var aiSt storage.AISettings
	var chat tagging.Chat
	var vModel string
	vlmActive := false
	if settings.VisionEnabled {
		if loadedAI, aiErr := m.store.AISettings(ctx); aiErr == nil &&
			strings.TrimSpace(loadedAI.BaseURL) != "" &&
			strings.TrimSpace(loadedAI.APIKey) != "" {
			if vm := resolveArtistImageVisionModel(loadedAI, settings); vm != "" {
				if c, cErr := m.newBiographyChatClient(loadedAI); cErr == nil {
					aiSt = loadedAI
					chat = c
					vModel = vm
					vlmActive = true
				}
			}
		}
	}

	var structuredPool []webImageDiscoveryResult
	seenURLs := map[string]bool{}
	seenHashes := map[string]bool{}
	const reservedWebSlots = 2

	addStructuredCandidate := func(srcName, imgURL, pageURL, title string, isTier1Profile bool) {
		if ctx.Err() != nil || len(structuredPool) >= imgManualMaxCandidates {
			return
		}
		imgURL = strings.TrimSpace(imgURL)
		if imgURL == "" || seenURLs[imgURL] || exclusions.URLs[imgURL] {
			return
		}
		if !isTier1Profile && !validStructuredArtistImageURL(imgURL) {
			return
		}
		seenURLs[imgURL] = true
		dlCtx, cancel := withSourceBudget(ctx, manualStructuredSourceBudget)
		data, mimeType, ext, dlErr := m.downloadPublicImageWithReferer(dlCtx, imgURL, "artist image", pageURL)
		cancel()
		if dlErr != nil {
			return
		}
		imgHash := fmt.Sprintf("%x", sha256.Sum256(data))
		if exclusions.Hashes[imgHash] || seenHashes[imgHash] {
			return
		}
		w, h, ok, _ := netfetch.InspectImageQuality(data)
		if !ok {
			return
		}
		conf := "medium"
		if isTier1Profile || srcName == "deezer" || srcName == "bangumi" || srcName == "wikipedia" {
			conf = "high"
		}
		vlmScore := 0
		verifiedByVLM := false
		usedVLMModel := ""
		reason := "结构化音乐资料源候选"
		switch srcName {
		case "deezer":
			reason = "Deezer 艺人资料头像"
		case "bangumi":
			reason = "Bangumi 人物资料头像"
		case "wikipedia":
			reason = "Wikipedia 词条主图"
		}
		if settings.VisionEnabled {
			if !vlmActive {
				// Vision is required by settings, but VLM is unavailable: never publish unverified structured images as VLM-checked.
				return
			}
			valid, score, vlmReason, vlmErr := m.verifyArtistAvatarWithVLM(ctx, chat, aiSt, settings, anchor, data, mimeType, vlmCandidateContext{
				Source:           srcName,
				CandidateKind:    "structured",
				PageURL:          pageURL,
				PageTitle:        title,
				BiographySummary: bioSummary,
				OfficialURLs:     officialURLs,
			})
			if vlmErr != nil {
				m.logger.Debug("manual structured avatar skipped on VLM error", "artistId", artistID, "source", srcName, "error", RedactSourceError(vlmErr))
				return
			}
			cleanVLMReason := sanitizeDiagnosticReason(vlmReason, 120)
			if !valid {
				m.logger.Info("manual structured artist image filtered by VLM", "artistId", artistID, "source", srcName, "reason", cleanVLMReason)
				return
			}
			vlmScore = score
			verifiedByVLM = true
			usedVLMModel = vModel
			conf = confidenceLabelFromScore(score, artistImageAuditThreshold(settings))
			if cleanVLMReason != "" {
				reason = cleanVLMReason
			}
		}
		seenHashes[imgHash] = true
		exclusions.URLs[imgURL] = true
		exclusions.Hashes[imgHash] = true
		structuredPool = append(structuredPool, webImageDiscoveryResult{
			Source:        srcName,
			ImageURL:      imgURL,
			PageURL:       pageURL,
			Title:         title,
			Confidence:    conf,
			VLMConfidence: vlmScore,
			VerifiedByVLM: verifiedByVLM,
			VLMModel:      usedVLMModel,
			Reason:        reason,
			Data:          data,
			Hash:          imgHash,
			MIMEType:      mimeType,
			Ext:           ext,
			Width:         w,
			Height:        h,
		})
	}

	// Phase 1: bounded structured sources (confirmed profiles, Deezer, Bangumi, confirmed Wikipedia links).
	if profiles, pErr := m.store.ArtistImageProfileSources(ctx, artistID); pErr == nil {
		for _, p := range profiles {
			addStructuredCandidate(p.Source, p.RemoteURL, "", "", true)
		}
	}
	if ctx.Err() == nil && len(structuredPool) < imgManualMaxCandidates && settings.DeezerEnabled {
		if mbid, mbErr := m.store.ArtistExternalID(ctx, artistID, "musicbrainz"); mbErr == nil && mbid != "" {
			if raw, pErr := m.store.ArtistExternalProfileRaw(ctx, artistID, "musicbrainz", mbid); pErr == nil && len(raw) > 0 {
				for _, dzID := range extractStoredDeezerIDs(raw) {
					if ctx.Err() != nil || len(structuredPool) >= imgManualMaxCandidates {
						break
					}
					srcCtx, cancel := withSourceBudget(ctx, manualStructuredSourceBudget)
					imgURL, err := m.deezerArtistImageByID(srcCtx, dzID)
					cancel()
					if err == nil && imgURL != "" {
						addStructuredCandidate("deezer", imgURL, "https://www.deezer.com/artist/"+dzID, anchor.Name, false)
					}
				}
			}
		}
		if ctx.Err() == nil && len(structuredPool) < imgManualMaxCandidates {
			srcCtx, cancel := withSourceBudget(ctx, manualStructuredSourceBudget)
			imgURL, pageURL, err := m.deezerSearchArtistImage(srcCtx, anchor)
			cancel()
			if err == nil && imgURL != "" {
				addStructuredCandidate("deezer", imgURL, pageURL, anchor.Name, false)
			}
		}
	}
	if ctx.Err() == nil && len(structuredPool) < imgManualMaxCandidates && settings.BangumiEnabled {
		srcCtx, cancel := withSourceBudget(ctx, manualStructuredSourceBudget)
		imgURL, pageURL, err := m.bangumiPersonImage(srcCtx, anchor)
		cancel()
		if err == nil && imgURL != "" {
			addStructuredCandidate("bangumi", imgURL, pageURL, anchor.Name, false)
		}
	}
	if ctx.Err() == nil && len(structuredPool) < imgManualMaxCandidates && settings.WikipediaEnabled {
		// Only trust confirmed Wikipedia biography URLs; unconfirmed name-only Wikipedia
		// pages are left to Tier 3 web search + LLM identity verification.
		if bios, bErr := m.store.ArtistBiographies(ctx, artistID); bErr == nil {
			for _, b := range bios {
				if ctx.Err() != nil || len(structuredPool) >= imgManualMaxCandidates {
					break
				}
				if lang, title, ok := extractWikipediaLangTitle(b.PageURL); ok {
					srcCtx, cancel := withSourceBudget(ctx, manualStructuredSourceBudget)
					imgURL, err := m.wikipediaPageImage(srcCtx, lang, title)
					cancel()
					if err == nil && imgURL != "" {
						addStructuredCandidate("wikipedia", imgURL, b.PageURL, title, false)
					}
				}
			}
		}
	}
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}

	// Keep up to (imgManualMaxCandidates - reservedWebSlots) structured picks first
	// so web search always has slots, then top up any unused slots from overflow.
	initialStructured := imgManualMaxCandidates - reservedWebSlots
	if initialStructured > len(structuredPool) {
		initialStructured = len(structuredPool)
	}
	collected := make([]webImageDiscoveryResult, 0, imgManualMaxCandidates)
	collected = append(collected, structuredPool[:initialStructured]...)
	structuredOverflow := structuredPool[initialStructured:]

	// Phase 2: enhanced Tier 3 web + image search.
	webBudget := imgManualMaxCandidates - len(collected)
	var webDiag WebImageDiagnostic
	if webBudget > 0 {
		webFound, diag, webErr := m.discoverArtistImagesFromWebWithExclusions(ctx, artistID, officialURLs, settings, exclusions, settings.VisionEnabled, webBudget, true)
		webDiag = diag
		if webErr != nil {
			if ctx.Err() != nil {
				return zero, ctx.Err()
			}
			if len(collected) == 0 && len(structuredOverflow) == 0 {
				return zero, webErr
			}
			m.logger.Warn("manual artist web image search failed after structured hits", "artistId", artistID, "error", RedactSourceError(webErr))
		} else {
			for _, item := range webFound {
				if len(collected) >= imgManualMaxCandidates {
					break
				}
				if seenURLs[item.ImageURL] || seenHashes[item.Hash] {
					continue
				}
				seenURLs[item.ImageURL] = true
				seenHashes[item.Hash] = true
				collected = append(collected, item)
			}
		}
	}

	// Top up any remaining unused slots with overflow structured candidates.
	for _, extra := range structuredOverflow {
		if len(collected) >= imgManualMaxCandidates {
			break
		}
		collected = append(collected, extra)
	}

	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	if len(collected) == 0 {
		if strings.TrimSpace(webDiag.Stage) == "" {
			webDiag = WebImageDiagnostic{Stage: "not_found", Message: "未找到符合身份锚点与画质要求的候选头像"}
		}
		return ManualArtistImageSearchResult{
			Found:      false,
			Candidates: []ManualArtistImageCandidate{},
			Diagnostic: webDiag,
		}, nil
	}

	// Rank higher confidence / higher VLM score / larger pixel area first.
	confWeight := func(c string) int {
		switch strings.ToLower(strings.TrimSpace(c)) {
		case "high":
			return 3
		case "medium":
			return 2
		default:
			return 1
		}
	}
	sort.SliceStable(collected, func(i, j int) bool {
		if wi, wj := confWeight(collected[i].Confidence), confWeight(collected[j].Confidence); wi != wj {
			return wi > wj
		}
		if collected[i].VLMConfidence != collected[j].VLMConfidence {
			return collected[i].VLMConfidence > collected[j].VLMConfidence
		}
		return collected[i].Width*collected[i].Height > collected[j].Width*collected[j].Height
	})
	if len(collected) > imgManualMaxCandidates {
		collected = collected[:imgManualMaxCandidates]
	}

	now := m.clockNow()
	out := make([]ManualArtistImageCandidate, 0, len(collected))
	for _, item := range collected {
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		snapshotPath, snapErr := m.writeImmutableManualSnapshot(item.Hash, item.Ext, item.Data)
		if snapErr != nil {
			return zero, snapErr
		}
		token, tokErr := newManualCandidateToken()
		if tokErr != nil {
			return zero, tokErr
		}
		m.storeManualImageSession(manualImageSessionEntry{
			Token:         token,
			ArtistID:      artistID,
			Source:        item.Source,
			ImageURL:      item.ImageURL,
			PageURL:       item.PageURL,
			Title:         item.Title,
			Confidence:    item.Confidence,
			VLMConfidence: item.VLMConfidence,
			VerifiedByVLM: item.VerifiedByVLM,
			VLMModel:      item.VLMModel,
			Reason:        item.Reason,
			Hash:          item.Hash,
			MIMEType:      item.MIMEType,
			Ext:           item.Ext,
			SnapshotPath:  snapshotPath,
			Width:         item.Width,
			Height:        item.Height,
			CreatedAt:     now,
			ExpiresAt:     now.Add(manualImageSessionTTL),
		})
		out = append(out, ManualArtistImageCandidate{
			Token:         token,
			Source:        item.Source,
			SourceHost:    extractDisplayHost(item.PageURL, item.ImageURL),
			PageURL:       item.PageURL,
			Title:         item.Title,
			Confidence:    item.Confidence,
			VLMConfidence: item.VLMConfidence,
			Reason:        item.Reason,
			Width:         item.Width,
			Height:        item.Height,
		})
	}

	return ManualArtistImageSearchResult{
		Found:      true,
		Candidates: out,
		Diagnostic: WebImageDiagnostic{Stage: "ok"},
	}, nil
}

// ManualArtistImageCandidatePreview returns hash-verified preview bytes for an
// ephemeral manual candidate token bound to artistID.
func (m *Manager) ManualArtistImageCandidatePreview(ctx context.Context, artistID int64, token string) ([]byte, string, error) {
	entry, ok := m.lookupManualImageSession(artistID, token)
	if !ok {
		return nil, "", sql.ErrNoRows
	}
	data, mimeType, _, verified := m.readVerifiedManualSnapshot(entry)
	if !verified {
		return nil, "", sql.ErrNoRows
	}
	return data, mimeType, nil
}

// AdoptManualArtistImageCandidate atomically reserves adoption for artistID,
// verifies the immutable content-addressed snapshot matches the token's hash,
// and saves the avatar directly into artist_image_cache without polluting
// artist_image_candidates or artist_image_rejections.
func (m *Manager) AdoptManualArtistImageCandidate(ctx context.Context, artistID int64, token string) error {
	entry, err := m.reserveManualAdoption(artistID, token)
	if err != nil {
		return err
	}
	adopted := false
	defer func() {
		m.finishManualAdoption(artistID, adopted)
	}()

	if _, subErr := m.store.ArtistImageBackfillSubjectForMode(ctx, artistID, "all"); subErr != nil {
		if errors.Is(subErr, sql.ErrNoRows) {
			return storage.ErrArtistImageBackfillState
		}
		return subErr
	}
	data, mimeType, ext, verified := m.readVerifiedManualSnapshot(entry)
	if !verified {
		return ErrManualCandidateExpired
	}
	if _, _, ok, reason := netfetch.InspectImageQuality(data); !ok {
		return fmt.Errorf("invalid candidate image: %s", reason)
	}
	cachePath, err := writeCacheFile(m.imageDirectory, entry.Hash+ext, data)
	if err != nil {
		return err
	}
	var review *storage.ArtistImageReview
	if entry.VerifiedByVLM {
		model := strings.TrimSpace(entry.VLMModel)
		if model == "" {
			model = "manual_adopt_vlm"
		}
		conf := entry.VLMConfidence
		if conf <= 0 {
			conf = 85
		}
		review = &storage.ArtistImageReview{
			ArtistID:   artistID,
			ImageHash:  entry.Hash,
			Verdict:    "keep",
			IssueType:  "none",
			Confidence: conf,
			Reason:     "人工采纳 VLM 复核候选头像",
			Model:      model,
		}
	}
	if err := m.store.AdoptManualArtistImage(ctx, storage.ArtistImageInput{
		ArtistID:  artistID,
		ByteSize:  int64(len(data)),
		Source:    entry.Source,
		RemoteURL: entry.ImageURL,
		Hash:      entry.Hash,
		MIMEType:  mimeType,
		CachePath: cachePath,
	}, review); err != nil {
		return err
	}
	adopted = true
	return nil
}
