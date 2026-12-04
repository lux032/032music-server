package storage

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// 歌手简介补全的持久化任务层：完整镜像 040 头像补全的 durable run 语义
// （claim token、限流等待预算、自动恢复轮次、启动恢复），与身份匹配 run、
// 头像补全 run 互为独立任务。补全只消费已确认的 MusicBrainz 身份（含合并
// 来源继承），绝不写身份，绝不触碰 artists.user_biography。

var ErrArtistBiographyBackfillState = errors.New("artist biography backfill run state conflict")
var ErrArtistBiographyBackfillBudget = errors.New("artist biography backfill rate limit budget exhausted")

// ArtistBiographyBackfillCheckpoint 是单个补全项的纪元围栏：claim_token 在
// claim/resume 时递增，旧 worker 的写入会因 token 失配被拒绝。
type ArtistBiographyBackfillCheckpoint struct {
	RunID, ItemID int64
	ClaimToken    int64
}

// ArtistBiographyBackfillCandidate 是 DB 级候选（H2/M4 口径）：未合并、
// 具有实际演唱/专辑关系（歌手；歌手兼幕后算歌手，纯幕后不纳入）、本行无
// 人工简介、本人与合并来源均无 status='found' 的简介版本行。是否有已确认
// MBID 不在 SQL 内判断——无 MBID（含合并继承）者逐项计 skipped_no_mbid。
type ArtistBiographyBackfillCandidate struct {
	ID   int64
	Name string
}

type ArtistBiographyBackfillItem struct {
	ID, RunID, ArtistID int64
	ClaimToken          int64
	RateLimitCount      int
	ArtistName          string
	Status, Outcome     string
}

type ArtistBiographyBackfillRun struct {
	ID                                    int64
	Status                                string
	Mode                                  string
	Scope                                 string
	Total, Processed                      int
	Filled, Missing, Skipped, Failed      int
	Current, ErrorMessage                 string
	PauseReason, WaitSource, WaitingUntil string
	WaitTotalMS, BudgetBaselineMS         int64
	AutoResumeCount                       int
	CreatedAt                             string
	FinishedAt                            string
	RecordedFailedCount                   int
	DetailAvailable                       bool
}

// ArtistBiographyScopeCounts holds mutually exclusive biography coverage counts
// for performers (album artists or primary vocalists, including dual-role) and
// pure behind-the-scenes credit artists (composer/lyricist/arranger/producer
// without performer credits).
type ArtistBiographyScopeCounts struct {
	PerformerTotal   int
	PerformerMissing int
	CreditTotal      int
	CreditMissing    int
}

func (c ArtistBiographyScopeCounts) AllTotal() int {
	return c.PerformerTotal + c.CreditTotal
}

func (c ArtistBiographyScopeCounts) AllMissing() int {
	return c.PerformerMissing + c.CreditMissing
}

// MaxArtistBiographyBackfillAutoResumeRounds 与身份匹配/头像补全 run 一致：
// 限流自动恢复每任务最多 3 轮，用尽后停在终态等人工继续。
const MaxArtistBiographyBackfillAutoResumeRounds = 3

// 歌手（performer）判定谓词与 ListArtistOptions(role="performer") 同口径：
// 专辑歌手或曲目 primary 演唱关系；artists.artist_type 是外部元数据字段，
// 绝不用作歌手判定。使用 EXISTS 直接命中 idx_track_artists_role(role, artist_id, track_id)。
const artistBiographyPerformerPredicate = `(EXISTS(SELECT 1 FROM album_artists aa WHERE aa.artist_id=a.id) OR EXISTS(SELECT 1 FROM track_artists ta WHERE ta.role='primary' AND ta.artist_id=a.id))`

// 幕后创作关系谓词（作曲/作词/编曲/制作人），直接命中 idx_track_artists_role。
const artistBiographyCreditExistsPredicate = `EXISTS(SELECT 1 FROM track_artists ta WHERE ta.role IN ('composer','lyricist','arranger','producer') AND ta.artist_id=a.id)`

// 纯幕后人员谓词：具有幕后创作关系且非演唱歌手，与 performer 严格互斥不重复。
const artistBiographyCreditOnlyPredicate = `(NOT ` + artistBiographyPerformerPredicate + ` AND ` + artistBiographyCreditExistsPredicate + `)`

// 全部人员谓词：演唱歌手（含歌手兼幕后）与纯幕后人员并集。
const artistBiographyAllScopePredicate = `(` + artistBiographyPerformerPredicate + ` OR ` + artistBiographyCreditExistsPredicate + `)`

// 候选缺口谓词（M4）：本行无人工简介，且本人与合并来源（同
// ArtistBiographies 的一跳继承口径）都没有可用的 found 版本行。
const artistBiographyGapPredicate = `COALESCE(a.user_biography,'')='' AND NOT (EXISTS(SELECT 1 FROM artist_biographies b WHERE b.artist_id=a.id AND b.status='found' AND b.biography<>'') OR EXISTS(SELECT 1 FROM artists ma JOIN artist_biographies b ON b.artist_id=ma.id WHERE ma.merged_into_artist_id=a.id AND b.status='found' AND b.biography<>''))`

// ArtistBiographyBackfillAutoResumeEligible 报告暂停中的补全任务是否可由
// 限流自动恢复倒计时继续：必须带有限流截止时间且暂停原因不是人工/存储决定。
func ArtistBiographyBackfillAutoResumeEligible(r ArtistBiographyBackfillRun) bool {
	if r.Status != "paused" || r.WaitingUntil == "" || r.AutoResumeCount >= MaxArtistBiographyBackfillAutoResumeRounds {
		return false
	}
	switch r.PauseReason {
	case "rate_limit_count", "rate_limit_wait_budget", "server_restart":
		return true
	}
	return false
}

func artistBiographyBackfillWriteLock(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET status=status WHERE 0`)
	return err
}

func requireArtistBiographyBackfillCheckpoint(ctx context.Context, tx *sql.Tx, c *ArtistBiographyBackfillCheckpoint, artistID int64) error {
	if c == nil {
		return nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM artist_biography_backfill_items i JOIN artist_biography_backfill_runs r ON r.id=i.run_id WHERE i.id=? AND r.id=? AND i.artist_id=? AND i.status='in_progress' AND r.status='running' AND i.claim_token=?`, c.ItemID, c.RunID, artistID, c.ClaimToken).Scan(&count); err != nil {
		return err
	}
	if count != 1 {
		return ErrArtistBiographyBackfillState
	}
	return nil
}

// ArtistBiographyBackfillCandidates 返回 DB 级候选：未合并的歌手（H2
// performer 口径）、本行无人工简介、本人与合并来源均无 found 版本行。
// NormalizeArtistBiographyBackfillMode 规范化简介补全模式：
// missing（默认，仅缺口）、retranslate（复用缓存重译）、rescan_all（全量重扫）。
func NormalizeArtistBiographyBackfillMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "retranslate":
		return "retranslate"
	case "rescan_all":
		return "rescan_all"
	default:
		return "missing"
	}
}

// NormalizeArtistBiographyBackfillScope 规范化简介补全人员范围：
// performers（默认，仅演唱歌手）、credits（仅纯幕后人员）、all（全部人员：歌手 + 幕后）。
func NormalizeArtistBiographyBackfillScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "credits":
		return "credits"
	case "all":
		return "all"
	default:
		return "performers"
	}
}

func artistBiographyScopePredicate(scope string) string {
	switch NormalizeArtistBiographyBackfillScope(scope) {
	case "credits":
		return artistBiographyCreditOnlyPredicate
	case "all":
		return artistBiographyAllScopePredicate
	default:
		return artistBiographyPerformerPredicate
	}
}

var (
	storageLastFMReadMoreRe  = regexp.MustCompile(`(?is)\s*<a\s+href="https?://[^"]*last\.fm[^"]*">.*?</a>\.?\s*$`)
	storageLastFMPlainTailRe = regexp.MustCompile(`(?is)\s*Read more on Last\.fm\.?\s*$`)
	storageWikiCitationRe    = regexp.MustCompile(`\[\d+\]`)
)

func storageBiographyInfoScore(source, text string) float64 {
	s := strings.TrimSpace(text)
	if source == "lastfm" {
		s = storageLastFMReadMoreRe.ReplaceAllString(s, "")
		s = storageLastFMPlainTailRe.ReplaceAllString(s, "")
	}
	s = strings.TrimSpace(storageWikiCitationRe.ReplaceAllString(s, ""))
	var cjk, other int
	for _, r := range s {
		if unicode.IsSpace(r) {
			continue
		}
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			cjk++
		} else {
			other++
		}
	}
	return float64(cjk)*2.5 + float64(other)
}

func (s *Store) biographySettingsOrDefault(ctx context.Context) BiographySettings {
	st, err := s.BiographySettings(ctx)
	if err != nil {
		return BiographySettings{PreferredLanguages: "zh,ja,en", SourcePriority: "wikipedia,lastfm", WikipediaEnabled: true, EnglishFallback: true, CacheDays: 30, TargetLanguage: "zh-Hans"}
	}
	return st
}

// artistBiographyDisplayableSQL matches selectBiography's exact visibility rules
// so untranslated foreign sitelink rows never mask a blank artist page.
// Splitting own vs merged-source lookups into separate EXISTS avoids OR-induced
// full scans of artist_biographies.
func artistBiographyDisplayableSQL(alias string, settings BiographySettings) (string, []any) {
	targetTag := normalizeTargetLanguage(settings.TargetLanguage)
	langs := splitCSV(settings.PreferredLanguages)
	if settings.EnglishFallback && !contains(langs, "en") {
		langs = append(langs, "en")
	}
	if settings.AITranslateEnabled {
		tl := normalizeLanguage(settings.TargetLanguage)
		if tl == "" {
			if len(langs) > 0 {
				tl = langs[0]
			} else {
				tl = "zh"
			}
		}
		if tl != "" && !contains(langs, tl) {
			langs = append(langs, tl)
		}
	}
	var langPred string
	var langArgs []any
	if len(langs) == 0 {
		langPred = "0"
	} else {
		langPred = "b.language IN (" + sqlPlaceholders(len(langs)) + ")"
		langArgs = make([]any, len(langs))
		for i, lang := range langs {
			langArgs[i] = lang
		}
	}
	bioMatch := `b.status='found' AND b.biography<>'' AND (` +
		`(COALESCE(` + alias + `.preferred_biography_source,'')<>'' AND b.source=` + alias + `.preferred_biography_source AND b.language=COALESCE(` + alias + `.preferred_biography_language,''))` +
		` OR (?=1 AND b.source='ai_translated' AND b.language=?)` +
		` OR (b.source='ai_web' AND b.language=?)` +
		` OR (b.source IN ('wikipedia','lastfm') AND ` + langPred + `)` +
		`)`
	cond := `(EXISTS(SELECT 1 FROM artist_biographies b WHERE b.artist_id=` + alias + `.id AND ` + bioMatch + `) OR EXISTS(SELECT 1 FROM artists ma JOIN artist_biographies b ON b.artist_id=ma.id WHERE ma.merged_into_artist_id=` + alias + `.id AND ` + bioMatch + `))`
	aiEnabled := boolInt(settings.AITranslateEnabled)
	branchArgs := make([]any, 0, 3+len(langArgs))
	branchArgs = append(branchArgs, aiEnabled, targetTag, targetTag)
	branchArgs = append(branchArgs, langArgs...)
	args := make([]any, 0, len(branchArgs)*2)
	args = append(args, branchArgs...)
	args = append(args, branchArgs...)
	return cond, args
}

var artistBiographyRetranslateCandidatesSQL = artistBiographyRetranslateCandidatesSQLForScope("performers")

func artistBiographyRetranslateCandidatesSQLForScope(scope string) string {
	return `SELECT a.id,COALESCE(a.user_display_name,a.display_name)
	FROM artists a
	WHERE a.merged_into_artist_id IS NULL
		AND ` + artistBiographyScopePredicate(scope) + `
		AND COALESCE(a.user_biography,'')=''
		AND (
			EXISTS(SELECT 1 FROM artist_biographies b WHERE b.artist_id=a.id AND b.status='found' AND b.source IN ('wikipedia','lastfm') AND b.biography<>'')
			OR EXISTS(SELECT 1 FROM artists ma JOIN artist_biographies b ON b.artist_id=ma.id WHERE ma.merged_into_artist_id=a.id AND b.status='found' AND b.source IN ('wikipedia','lastfm') AND b.biography<>'')
		)
	ORDER BY a.id`
}

type retranslateSourceBio struct {
	Source    string
	Language  string
	Biography string
}

// retranslateSourceBiographiesByArtistIDs 按与 ArtistBiographies 一致的一跳合并继承口径，
// 分块批量加载候选歌手的 wikipedia/lastfm 有效简介，消除 retranslate 模式的 N+1 查询。
func (s *Store) retranslateSourceBiographiesByArtistIDs(ctx context.Context, artistIDs []int64) (map[int64][]retranslateSourceBio, error) {
	byOwner := make(map[int64][]retranslateSourceBio, len(artistIDs))
	if len(artistIDs) == 0 {
		return byOwner, nil
	}
	const chunkSize = 400
	for start := 0; start < len(artistIDs); start += chunkSize {
		end := min(start+chunkSize, len(artistIDs))
		chunk := artistIDs[start:end]
		ph := sqlPlaceholders(len(chunk))
		args := make([]any, 0, len(chunk)*2)
		for _, id := range chunk {
			args = append(args, id)
		}
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.db.QueryContext(ctx, `SELECT owner_id, source, language, biography FROM (
			SELECT b.artist_id AS owner_id, b.source, b.language, b.biography, b.fetched_at
			FROM artist_biographies b
			WHERE b.artist_id IN (`+ph+`) AND b.status='found' AND b.source IN ('wikipedia','lastfm') AND b.biography<>''
			UNION ALL
			SELECT ma.merged_into_artist_id AS owner_id, b.source, b.language, b.biography, b.fetched_at
			FROM artists ma
			JOIN artist_biographies b ON b.artist_id = ma.id
			WHERE ma.merged_into_artist_id IN (`+ph+`) AND b.status='found' AND b.source IN ('wikipedia','lastfm') AND b.biography<>''
		) ORDER BY fetched_at DESC`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ownerID int64
			var item retranslateSourceBio
			if err := rows.Scan(&ownerID, &item.Source, &item.Language, &item.Biography); err != nil {
				rows.Close()
				return nil, err
			}
			byOwner[ownerID] = append(byOwner[ownerID], item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return byOwner, nil
}

// ArtistBiographyBackfillCandidatesForMode 按模式返回待处理演唱歌手列表（向后兼容 performers 范围）。
func (s *Store) ArtistBiographyBackfillCandidatesForMode(ctx context.Context, mode, targetLanguage string) ([]ArtistBiographyBackfillCandidate, error) {
	return s.ArtistBiographyBackfillCandidatesForModeAndScope(ctx, mode, "performers", targetLanguage)
}

// ArtistBiographyBackfillCandidatesForModeAndScope 按模式与人员范围返回待处理艺人列表，
// 始终跳过已合并与有人工简介的艺人。
func (s *Store) ArtistBiographyBackfillCandidatesForModeAndScope(ctx context.Context, mode, scope, targetLanguage string) ([]ArtistBiographyBackfillCandidate, error) {
	mode = NormalizeArtistBiographyBackfillMode(mode)
	scope = NormalizeArtistBiographyBackfillScope(scope)
	if mode == "missing" {
		return s.ArtistBiographyBackfillCandidatesForScope(ctx, scope)
	}
	var query string
	if mode == "retranslate" {
		query = artistBiographyRetranslateCandidatesSQLForScope(scope)
	} else {
		query = `SELECT a.id,COALESCE(a.user_display_name,a.display_name) FROM artists a WHERE a.merged_into_artist_id IS NULL AND ` + artistBiographyScopePredicate(scope) + ` AND COALESCE(a.user_biography,'')='' ORDER BY a.id`
	}
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	var raw []ArtistBiographyBackfillCandidate
	for rows.Next() {
		var v ArtistBiographyBackfillCandidate
		if err = rows.Scan(&v.ID, &v.Name); err != nil {
			rows.Close()
			return nil, err
		}
		raw = append(raw, v)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if mode != "retranslate" || len(raw) == 0 {
		return raw, nil
	}
	targetTag := normalizeTargetLanguage(targetLanguage)
	targetShort := normalizeLanguage(targetTag)
	// Traditional Chinese targets should never skip zhwiki rows that may be Simplified.
	if targetTag == "zh-Hant" || targetShort == "" {
		return raw, nil
	}
	ids := make([]int64, len(raw))
	for i, cand := range raw {
		ids[i] = cand.ID
	}
	biosByArtist, err := s.retranslateSourceBiographiesByArtistIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	type sourceLangKey struct{ source, lang string }
	var filtered []ArtistBiographyBackfillCandidate
	for _, cand := range raw {
		bios := biosByArtist[cand.ID]
		seen := make(map[sourceLangKey]bool, len(bios))
		var bestScore, nativeScore float64
		var bestSource, bestLang, nativeSource, nativeText string
		hasTradWikiZH := false
		for _, b := range bios {
			key := sourceLangKey{source: b.Source, lang: b.Language}
			if seen[key] {
				continue
			}
			seen[key] = true
			sc := storageBiographyInfoScore(b.Source, b.Biography)
			if sc <= 0 {
				continue
			}
			if b.Source == "wikipedia" && b.Language == "zh" && HasTraditionalChineseBody(b.Biography) {
				hasTradWikiZH = true
			}
			if b.Language == targetShort && sc > nativeScore {
				nativeScore = sc
				nativeSource = b.Source
				nativeText = b.Biography
			}
			if sc > bestScore {
				bestScore = sc
				bestSource = b.Source
				bestLang = b.Language
			}
		}
		if targetTag == "zh-Hans" && targetShort == "zh" && (hasTradWikiZH || HasTraditionalChineseBody(nativeText)) {
			filtered = append(filtered, cand)
			continue
		}
		if nativeScore > 0 && bestScore > 0 && ((bestLang == targetShort && bestSource == nativeSource) || (nativeScore >= 300.0 && nativeScore >= bestScore*0.70)) {
			continue
		}
		filtered = append(filtered, cand)
	}
	return filtered, nil
}

func (s *Store) ArtistBiographyBackfillCandidates(ctx context.Context) ([]ArtistBiographyBackfillCandidate, error) {
	return s.ArtistBiographyBackfillCandidatesForScope(ctx, "performers")
}

// ArtistBiographyBackfillCandidatesForScope 按指定范围返回缺失可展示简介的未合并艺人候选。
func (s *Store) ArtistBiographyBackfillCandidatesForScope(ctx context.Context, scope string) ([]ArtistBiographyBackfillCandidate, error) {
	cond, args := artistBiographyDisplayableSQL("a", s.biographySettingsOrDefault(ctx))
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,COALESCE(a.user_display_name,a.display_name) FROM artists a WHERE a.merged_into_artist_id IS NULL AND `+artistBiographyScopePredicate(scope)+` AND COALESCE(a.user_biography,'')='' AND NOT `+cond+` ORDER BY a.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []ArtistBiographyBackfillCandidate
	for rows.Next() {
		var v ArtistBiographyBackfillCandidate
		if err = rows.Scan(&v.ID, &v.Name); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}

// ArtistIsPerformer 报告艺术家当前是否是未合并歌手（H2 performer 口径），
// 供自动匹配后的 best-effort 简介补全筛选：纯幕后人员绝不触发简介请求。
func (s *Store) ArtistIsPerformer(ctx context.Context, id int64) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artists a WHERE a.id=? AND a.merged_into_artist_id IS NULL AND `+artistBiographyPerformerPredicate+`)`, id).Scan(&ok)
	return ok, err
}

// ArtistBiographyBackfillSubject 是演唱歌手范围的单项实时资格审查（向后兼容）。
func (s *Store) ArtistBiographyBackfillSubject(ctx context.Context, artistID int64) (ArtistBiographyBackfillCandidate, error) {
	return s.ArtistBiographyBackfillSubjectForScope(ctx, artistID, "performers")
}

// ArtistBiographyBackfillSubjectForScope 是按指定范围的单项 DB 级实时资格审查
// （与候选同口径），供 worker 在任务提交前再次验证当前状态；不合格返回 sql.ErrNoRows。
func (s *Store) ArtistBiographyBackfillSubjectForScope(ctx context.Context, artistID int64, scope string) (ArtistBiographyBackfillCandidate, error) {
	var v ArtistBiographyBackfillCandidate
	cond, args := artistBiographyDisplayableSQL("a", s.biographySettingsOrDefault(ctx))
	queryArgs := append([]any{artistID}, args...)
	err := s.db.QueryRowContext(ctx, `SELECT a.id,COALESCE(a.user_display_name,a.display_name) FROM artists a WHERE a.id=? AND a.merged_into_artist_id IS NULL AND `+artistBiographyScopePredicate(scope)+` AND COALESCE(a.user_biography,'')='' AND NOT `+cond, queryArgs...).Scan(&v.ID, &v.Name)
	return v, err
}

// ArtistBiographyBackfillRetrySubject 是演唱歌手范围的放宽复查（向后兼容）。
func (s *Store) ArtistBiographyBackfillRetrySubject(ctx context.Context, artistID int64) (ArtistBiographyBackfillCandidate, error) {
	return s.ArtistBiographyBackfillRetrySubjectForScope(ctx, artistID, "performers")
}

// ArtistBiographyBackfillRetrySubjectForScope 是按指定范围的限流重试/断点重放放宽复查（P2-1）：
// 只要求仍在指定范围内、未合并且本行无人工简介——不要求“无 found 行”。不合格返回 sql.ErrNoRows。
func (s *Store) ArtistBiographyBackfillRetrySubjectForScope(ctx context.Context, artistID int64, scope string) (ArtistBiographyBackfillCandidate, error) {
	var v ArtistBiographyBackfillCandidate
	err := s.db.QueryRowContext(ctx, `SELECT a.id,COALESCE(a.user_display_name,a.display_name) FROM artists a WHERE a.id=? AND a.merged_into_artist_id IS NULL AND `+artistBiographyScopePredicate(scope)+` AND COALESCE(a.user_biography,'')=''`, artistID).Scan(&v.ID, &v.Name)
	return v, err
}

// ArtistBiographyPerformerCount 统计未合并歌手总数（H2 口径，供页面统计行）。
func (s *Store) ArtistBiographyPerformerCount(ctx context.Context) (int, error) {
	var total int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM artists a WHERE a.merged_into_artist_id IS NULL AND `+artistBiographyPerformerPredicate).Scan(&total)
	return total, err
}

// ArtistBiographyBackfillCounts 在单次 SQL 扫描中同时统计未合并歌手总数与缺简介数。
func (s *Store) ArtistBiographyBackfillCounts(ctx context.Context) (missing, total int, err error) {
	cond, args := artistBiographyDisplayableSQL("a", s.biographySettingsOrDefault(ctx))
	err = s.db.QueryRowContext(ctx, `SELECT count(*),COALESCE(SUM(CASE WHEN COALESCE(a.user_biography,'')='' AND NOT `+cond+` THEN 1 ELSE 0 END),0) FROM artists a WHERE a.merged_into_artist_id IS NULL AND `+artistBiographyPerformerPredicate, args...).Scan(&total, &missing)
	return missing, total, err
}

// ArtistBiographyBackfillCountsByScope 在单次扫描中按互斥口径统计歌手与纯幕后人员总数及缺简介数。
func (s *Store) ArtistBiographyBackfillCountsByScope(ctx context.Context) (ArtistBiographyScopeCounts, error) {
	var counts ArtistBiographyScopeCounts
	cond, args := artistBiographyDisplayableSQL("a", s.biographySettingsOrDefault(ctx))
	err := s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN is_performer=1 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN is_performer=1 AND is_missing=1 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN is_performer=0 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN is_performer=0 AND is_missing=1 THEN 1 ELSE 0 END), 0)
	FROM (
		SELECT
			CASE WHEN `+artistBiographyPerformerPredicate+` THEN 1 ELSE 0 END AS is_performer,
			CASE WHEN COALESCE(a.user_biography,'')='' AND NOT `+cond+` THEN 1 ELSE 0 END AS is_missing
		FROM artists a
		WHERE a.merged_into_artist_id IS NULL AND `+artistBiographyAllScopePredicate+`
	)`, args...).Scan(&counts.PerformerTotal, &counts.PerformerMissing, &counts.CreditTotal, &counts.CreditMissing)
	return counts, err
}

// ArtistBiographyIdentity 是简介抓取的身份快照（分叉 C1）：沿合并链（含
// 多跳）找到的第一个已确认 MusicBrainz 身份。Owner 是身份资料所在的
// artists 行（本行优先，其次按合并来源 id 最小继承）；简介一律写规范
// （未合并）歌手行。链上没有已确认 MBID 时返回 sql.ErrNoRows。
type ArtistBiographyIdentity struct {
	OwnerID int64
	MBID    string
}

func (s *Store) ArtistBiographyIdentity(ctx context.Context, artistID int64) (ArtistBiographyIdentity, error) {
	var v ArtistBiographyIdentity
	err := s.db.QueryRowContext(ctx, artistConfirmedIdentitySQL, artistID, artistID, artistID).Scan(&v.OwnerID, &v.MBID)
	return v, err
}

// ArtistBiographySourceIdentity captures whichever confirmed identity drives
// artist biography lookup along the merge chain: confirmed MusicBrainz MBID
// takes priority (unlocking Wikipedia + MBID-anchored Last.fm), falling back to
// an explicitly confirmed Last.fm profile when no MusicBrainz identity exists.
type ArtistBiographySourceIdentity struct {
	OwnerID     int64
	Source      string // "musicbrainz" or "lastfm"
	ExternalID  string
	DisplayName string
}

type biographyRowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func resolveArtistBiographySource(ctx context.Context, q biographyRowQuerier, artistID int64) (ArtistBiographySourceIdentity, error) {
	var owner int64
	var mbid string
	err := q.QueryRowContext(ctx, artistConfirmedIdentitySQL, artistID, artistID, artistID).Scan(&owner, &mbid)
	if err == nil && mbid != "" {
		return ArtistBiographySourceIdentity{OwnerID: owner, Source: "musicbrainz", ExternalID: mbid}, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ArtistBiographySourceIdentity{}, err
	}
	var lfOwner int64
	var lfExtID, lfName string
	err = q.QueryRowContext(ctx, artistConfirmedLastFMIdentitySQL, artistID, artistID, artistID).Scan(&lfOwner, &lfExtID, &lfName)
	if err != nil {
		return ArtistBiographySourceIdentity{}, err
	}
	if lfExtID == "" && lfName == "" {
		return ArtistBiographySourceIdentity{}, sql.ErrNoRows
	}
	return ArtistBiographySourceIdentity{
		OwnerID:     lfOwner,
		Source:      "lastfm",
		ExternalID:  lfExtID,
		DisplayName: lfName,
	}, nil
}

// ArtistBiographySource resolves the highest-priority confirmed biography
// identity (MusicBrainz first, then confirmed Last.fm) along the merge chain.
func (s *Store) ArtistBiographySource(ctx context.Context, artistID int64) (ArtistBiographySourceIdentity, error) {
	return resolveArtistBiographySource(ctx, s.db, artistID)
}

// ArtistBiographyFoundExists 报告规范歌手（含合并来源继承）是否已有当前可展示
// 的 found 简介版本行，供补全项区分 filled/missing 终态。
func (s *Store) ArtistBiographyFoundExists(ctx context.Context, artistID int64) (bool, error) {
	var found bool
	cond, args := artistBiographyDisplayableSQL("a", s.biographySettingsOrDefault(ctx))
	queryArgs := append([]any{artistID}, args...)
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artists a WHERE a.id=? AND `+cond+`)`, queryArgs...).Scan(&found)
	return found, err
}

// UpsertUnmatchedArtistWebBiographyGuarded persists an on-demand AI web-search
// biography for an artist that does not yet have a confirmed external profile,
// rejecting writes if the artist was concurrently merged.
func (s *Store) UpsertUnmatchedArtistWebBiographyGuarded(ctx context.Context, artistID int64, value ArtistBiography) error {
	value.Source = strings.ToLower(strings.TrimSpace(value.Source))
	if value.Source != "ai_web" {
		return ErrArtistBiographyBackfillState
	}
	value.Language = normalizeBiographyLanguage(value.Source, value.Language)
	value.Biography = strings.TrimSpace(value.Biography)
	value.PageURL = strings.TrimSpace(value.PageURL)
	value.OriginSource = strings.ToLower(strings.TrimSpace(value.OriginSource))
	value.OriginLanguage = normalizeLanguage(value.OriginLanguage)
	value.Model = strings.TrimSpace(value.Model)
	if value.Status == "" {
		value.Status = "found"
	}
	if value.Biography == "" {
		value.Status = "missing"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biographies SET id=id WHERE 0`); err != nil {
		return err
	}
	var canonical bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artists WHERE id=? AND merged_into_artist_id IS NULL)`, artistID).Scan(&canonical); err != nil {
		return err
	}
	if !canonical {
		return ErrArtistBiographyBackfillState
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,page_url,origin_source,origin_language,model,status) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(artist_id,source,language) DO UPDATE SET biography=excluded.biography,page_url=excluded.page_url,origin_source=excluded.origin_source,origin_language=excluded.origin_language,model=excluded.model,status=excluded.status,fetched_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`, artistID, value.Source, value.Language, value.Biography, value.PageURL, value.OriginSource, value.OriginLanguage, value.Model, value.Status); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertArtistBiographyGuarded 在单事务内写入一条简介版本行（H1 围栏）：
// ① 携带 checkpoint 时要求 run running + item in_progress + claim_token
// 匹配（暂停/停止/恢复抢先后旧 worker 不得写入）；② 规范歌手仍未合并；
// ③ 身份属主行上的 (musicbrainz, expectedMBID) 资料仍存在且该属主仍沿
// 合并链归属于规范歌手（网络窗口内身份被解除/改认/合并关系变化时，迟到
// 的简介绝不落库）。任一条件不成立返回
// ErrArtistBiographyBackfillState，调用方按 skipped_state 处理。
func (s *Store) UpsertArtistBiographyGuarded(ctx context.Context, artistID, ownerID int64, expectedMBID string, value ArtistBiography, c *ArtistBiographyBackfillCheckpoint) error {
	if expectedMBID == "" || ownerID == 0 {
		return ErrArtistBiographyBackfillState
	}
	return s.UpsertArtistBiographyForIdentityGuarded(ctx, artistID, ArtistBiographySourceIdentity{
		OwnerID:    ownerID,
		Source:     "musicbrainz",
		ExternalID: expectedMBID,
	}, value, c)
}

// UpsertArtistBiographyForIdentityGuarded validates both backfill checkpoint
// state and the resolved confirmed identity snapshot (MusicBrainz or Last.fm)
// inside a single write transaction before persisting a biography row.
func (s *Store) UpsertArtistBiographyForIdentityGuarded(ctx context.Context, artistID int64, expected ArtistBiographySourceIdentity, value ArtistBiography, c *ArtistBiographyBackfillCheckpoint) error {
	if expected.OwnerID == 0 || expected.Source == "" || (expected.ExternalID == "" && expected.DisplayName == "") {
		return ErrArtistBiographyBackfillState
	}
	value.Source = strings.ToLower(strings.TrimSpace(value.Source))
	value.Language = normalizeBiographyLanguage(value.Source, value.Language)
	value.Biography = strings.TrimSpace(value.Biography)
	value.PageURL = strings.TrimSpace(value.PageURL)
	value.OriginSource = strings.ToLower(strings.TrimSpace(value.OriginSource))
	value.OriginLanguage = normalizeLanguage(value.OriginLanguage)
	value.Model = strings.TrimSpace(value.Model)
	if value.Status == "" {
		value.Status = "found"
	}
	if value.Biography == "" {
		value.Status = "missing"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biographies SET id=id WHERE 0`); err != nil {
		return err
	}
	if err = requireArtistBiographyBackfillCheckpoint(ctx, tx, c, artistID); err != nil {
		return err
	}
	var canonical bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artists WHERE id=? AND merged_into_artist_id IS NULL)`, artistID).Scan(&canonical); err != nil {
		return err
	}
	if !canonical {
		return ErrArtistBiographyBackfillState
	}
	current, err := resolveArtistBiographySource(ctx, tx, artistID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrArtistBiographyBackfillState
	}
	if err != nil {
		return err
	}
	if current.OwnerID != expected.OwnerID || current.Source != expected.Source || current.ExternalID != expected.ExternalID {
		return ErrArtistBiographyBackfillState
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO artist_biographies(artist_id,source,language,biography,page_url,origin_source,origin_language,model,status) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(artist_id,source,language) DO UPDATE SET biography=excluded.biography,page_url=excluded.page_url,origin_source=excluded.origin_source,origin_language=excluded.origin_language,model=excluded.model,status=excluded.status,fetched_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`, artistID, value.Source, value.Language, value.Biography, value.PageURL, value.OriginSource, value.OriginLanguage, value.Model, value.Status); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CreateArtistBiographyBackfillRun(ctx context.Context, items []ArtistBiographyBackfillCandidate) (int64, error) {
	return s.CreateArtistBiographyBackfillRunWithOptions(ctx, "missing", "performers", items)
}

func (s *Store) CreateArtistBiographyBackfillRunWithMode(ctx context.Context, mode string, items []ArtistBiographyBackfillCandidate) (int64, error) {
	return s.CreateArtistBiographyBackfillRunWithOptions(ctx, mode, "performers", items)
}

func (s *Store) CreateArtistBiographyBackfillRunWithOptions(ctx context.Context, mode, scope string, items []ArtistBiographyBackfillCandidate) (int64, error) {
	if len(items) == 0 {
		return 0, ErrArtistBiographyBackfillState
	}
	mode = NormalizeArtistBiographyBackfillMode(mode)
	scope = NormalizeArtistBiographyBackfillScope(scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err = artistBiographyBackfillWriteLock(ctx, tx); err != nil {
		return 0, err
	}
	var active int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM artist_biography_backfill_runs WHERE status IN ('running','queued','paused')`).Scan(&active); err != nil {
		return 0, err
	}
	if active > 0 {
		return 0, ErrArtistBiographyBackfillState
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO artist_biography_backfill_runs(status,mode,scope,total_items) VALUES('running',?,?,?)`, mode, scope, len(items))
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO artist_biography_backfill_items(run_id,artist_id,artist_name) VALUES(?,?,?)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	for _, item := range items {
		if _, err = stmt.ExecContext(ctx, id, item.ID, item.Name); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) ClaimArtistBiographyBackfillItem(ctx context.Context, runID int64) (ArtistBiographyBackfillItem, error) {
	var item ArtistBiographyBackfillItem
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return item, err
	}
	defer tx.Rollback()
	if err = artistBiographyBackfillWriteLock(ctx, tx); err != nil {
		return item, err
	}
	var status string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM artist_biography_backfill_runs WHERE id=?`, runID).Scan(&status); err != nil {
		return item, err
	}
	if status != "running" {
		return item, ErrArtistBiographyBackfillState
	}
	var rateLimitCount int64
	err = tx.QueryRowContext(ctx, `SELECT id,run_id,artist_id,artist_name,status,COALESCE(outcome,''),claim_token,rate_limit_count FROM artist_biography_backfill_items WHERE run_id=? AND status='pending' ORDER BY id LIMIT 1`, runID).Scan(&item.ID, &item.RunID, &item.ArtistID, &item.ArtistName, &item.Status, &item.Outcome, &item.ClaimToken, &rateLimitCount)
	if err != nil {
		return item, err
	}
	item.RateLimitCount = int(rateLimitCount)
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_items SET status='in_progress',claim_token=claim_token+1 WHERE id=?`, item.ID); err != nil {
		return item, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET current_artist=? WHERE id=?`, item.ArtistName, runID); err != nil {
		return item, err
	}
	item.Status = "in_progress"
	item.ClaimToken++
	return item, tx.Commit()
}

// CompleteArtistBiographyBackfillItem 幂等完成一个补全项并刷新 run 计数；
// 已完成的项目直接返回 nil（断点重放安全），checkpoint 失配拒绝旧 worker。
func (s *Store) CompleteArtistBiographyBackfillItem(ctx context.Context, c ArtistBiographyBackfillCheckpoint, outcome, errText string) error {
	var outcomeCol string
	switch outcome {
	case "filled":
		outcomeCol = "filled_items"
	case "missing":
		outcomeCol = "missing_items"
	case "skipped_no_mbid", "skipped_state", "skipped_fresh", "skipped_source_disabled":
		outcomeCol = "skipped_items"
	case "failed":
		outcomeCol = "failed_items"
	default:
		return ErrArtistBiographyBackfillState
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = artistBiographyBackfillWriteLock(ctx, tx); err != nil {
		return err
	}
	var status string
	var artistID int64
	if err = tx.QueryRowContext(ctx, `SELECT status,artist_id FROM artist_biography_backfill_items WHERE id=? AND run_id=?`, c.ItemID, c.RunID).Scan(&status, &artistID); err != nil {
		return err
	}
	if status == "completed" {
		return nil
	}
	if err = requireArtistBiographyBackfillCheckpoint(ctx, tx, &c, artistID); err != nil {
		return err
	}
	errText = SanitizeAndTruncateError(errText, DefaultDiagnosticErrorMaxRunes)
	res, err := tx.ExecContext(ctx, `UPDATE artist_biography_backfill_items SET status='completed',outcome=?,error=?,updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE id=? AND status<>'completed'`, outcome, errText, c.ItemID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET processed_items=processed_items+1,`+outcomeCol+`=`+outcomeCol+`+1,wait_source='',waiting_until=NULL WHERE id=?`, c.RunID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) TransitionArtistBiographyBackfillRun(ctx context.Context, id int64, action, reason string) error {
	return s.TransitionArtistBiographyBackfillRunWithError(ctx, id, action, reason, "")
}

// TransitionArtistBiographyBackfillRunWithError transitions a biography
// backfill run and persists a sanitized error_message on failure or
// storage/runtime error pause.
func (s *Store) TransitionArtistBiographyBackfillRunWithError(ctx context.Context, id int64, action, reason, errMessage string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = artistBiographyBackfillWriteLock(ctx, tx); err != nil {
		return err
	}
	var status string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM artist_biography_backfill_runs WHERE id=?`, id).Scan(&status); err != nil {
		return err
	}
	sanitizedErr := SanitizeAndTruncateError(errMessage, DefaultDiagnosticErrorMaxRunes)
	switch action {
	case "resume":
		if status != "paused" {
			return ErrArtistBiographyBackfillState
		}
		var active int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM artist_biography_backfill_runs WHERE status IN ('running','queued') AND id<>?`, id).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return ErrArtistBiographyBackfillState
		}
		if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_items SET status='pending',rate_limit_count=0,claim_token=claim_token+1 WHERE run_id=? AND status<>'completed'`, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET status='running',pause_reason='',error_message=NULL,budget_baseline_ms=wait_total_ms WHERE id=?`, id)
	case "auto_resume":
		// 自动恢复重新校验持久化状态：先落地的人工暂停/停止优先。
		if status != "paused" {
			return ErrArtistBiographyBackfillState
		}
		var reason0, waiting string
		var autoCount int
		if err = tx.QueryRowContext(ctx, `SELECT pause_reason,COALESCE(waiting_until,''),auto_resume_count FROM artist_biography_backfill_runs WHERE id=?`, id).Scan(&reason0, &waiting, &autoCount); err != nil {
			return err
		}
		eligible := ArtistBiographyBackfillRun{Status: status, PauseReason: reason0, WaitingUntil: waiting, AutoResumeCount: autoCount}
		if !ArtistBiographyBackfillAutoResumeEligible(eligible) {
			return ErrArtistBiographyBackfillState
		}
		var active int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM artist_biography_backfill_runs WHERE status IN ('running','queued') AND id<>?`, id).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return ErrArtistBiographyBackfillState
		}
		if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_items SET status='pending',rate_limit_count=0,claim_token=claim_token+1 WHERE run_id=? AND status<>'completed'`, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET status='running',pause_reason='',error_message=NULL,budget_baseline_ms=wait_total_ms,auto_resume_count=auto_resume_count+1 WHERE id=?`, id)
	case "pause", "cancel", "fail":
		if status != "running" && !(action == "cancel" && status == "paused") {
			return ErrArtistBiographyBackfillState
		}
		next := "paused"
		if action == "fail" {
			next = "failed"
			if sanitizedErr == "" {
				sanitizedErr = SanitizeAndTruncateError(reason, DefaultDiagnosticErrorMaxRunes)
			}
		}
		if action == "cancel" {
			next = "cancelled"
		}
		_, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET status=?,pause_reason=?,error_message=CASE WHEN ?<>'' THEN ? ELSE error_message END,finished_at=CASE WHEN ? IN ('cancelled','failed') THEN strftime('%Y-%m-%dT%H:%M:%fZ','now') ELSE NULL END WHERE id=?`, next, reason, sanitizedErr, sanitizedErr, next, id)
	case "complete":
		if status != "running" {
			return ErrArtistBiographyBackfillState
		}
		var pending int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM artist_biography_backfill_items WHERE run_id=? AND status<>'completed'`, id).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			return ErrArtistBiographyBackfillState
		}
		_, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET status='completed',finished_at=strftime('%Y-%m-%dT%H:%M:%fZ','now'),wait_source='',waiting_until=NULL WHERE id=?`, id)
	default:
		return ErrArtistBiographyBackfillState
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// RecoverArtistBiographyBackfillRuns 启动恢复：中断的运行/排队任务转为
// 暂停，保留限流截止时间与累计等待；自动恢复轮次已用尽的任务标记为终态
// 原因，页面不得再承诺后端永远不会执行的自动继续。
func (s *Store) RecoverArtistBiographyBackfillRuns(ctx context.Context) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err = artistBiographyBackfillWriteLock(ctx, tx); err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET status='paused',pause_reason=CASE WHEN pause_reason='' AND waiting_until IS NOT NULL AND waiting_until<>'' AND auto_resume_count>=? THEN 'rate_limit_exhausted' WHEN pause_reason='' THEN 'server_restart' ELSE pause_reason END WHERE status IN ('running','queued')`, MaxArtistBiographyBackfillAutoResumeRounds)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

const artistBiographyBackfillRunSelect = `SELECT r.id,r.status,r.mode,r.scope,r.total_items,r.processed_items,r.filled_items,r.missing_items,r.skipped_items,r.failed_items,COALESCE(r.current_artist,''),COALESCE(r.error_message,''),r.pause_reason,r.wait_source,COALESCE(r.waiting_until,''),r.wait_total_ms,r.budget_baseline_ms,r.auto_resume_count,r.created_at,COALESCE(r.finished_at,''),(SELECT count(*) FROM artist_biography_backfill_items i WHERE i.run_id=r.id AND i.outcome='failed') FROM artist_biography_backfill_runs r`

func scanArtistBiographyBackfillRun(row interface{ Scan(...any) error }) (ArtistBiographyBackfillRun, error) {
	var r ArtistBiographyBackfillRun
	err := row.Scan(&r.ID, &r.Status, &r.Mode, &r.Scope, &r.Total, &r.Processed, &r.Filled, &r.Missing, &r.Skipped, &r.Failed, &r.Current, &r.ErrorMessage, &r.PauseReason, &r.WaitSource, &r.WaitingUntil, &r.WaitTotalMS, &r.BudgetBaselineMS, &r.AutoResumeCount, &r.CreatedAt, &r.FinishedAt, &r.RecordedFailedCount)
	if err != nil {
		return r, err
	}
	r.Scope = NormalizeArtistBiographyBackfillScope(r.Scope)
	r.ErrorMessage = SanitizeAndTruncateError(r.ErrorMessage, DefaultDiagnosticErrorMaxRunes)
	r.DetailAvailable = r.Failed == 0 || r.RecordedFailedCount > 0
	return r, nil
}

func (s *Store) DurableArtistBiographyBackfillRun(ctx context.Context, id int64) (ArtistBiographyBackfillRun, error) {
	return scanArtistBiographyBackfillRun(s.db.QueryRowContext(ctx, artistBiographyBackfillRunSelect+` WHERE r.id=?`, id))
}

// ListArtistBiographyBackfillRuns returns recent biography backfill runs
// ordered newest first, enriched with timestamps, RecordedFailedCount, and
// DetailAvailable.
func (s *Store) ListArtistBiographyBackfillRuns(ctx context.Context, limit int) ([]ArtistBiographyBackfillRun, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, artistBiographyBackfillRunSelect+` ORDER BY r.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := make([]ArtistBiographyBackfillRun, 0, limit)
	for rows.Next() {
		r, scanErr := scanArtistBiographyBackfillRun(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// ListArtistBiographyBackfillFailedItems returns a paginated failure diagnostic
// slice for one biography backfill run, including full-run reason summary,
// performer classification, and live resolved state (artist now has a manual or
// displayable biography, was merged, or was deleted).
func (s *Store) ListArtistBiographyBackfillFailedItems(ctx context.Context, runID int64, limit, offset int) (RunFailedItemPage, error) {
	limit, offset = clampDiagnosticPage(limit, offset, 20)
	var page RunFailedItemPage
	page.RunID = runID
	page.Limit = limit
	page.Offset = offset
	page.Items = []RunFailedItem{}
	page.ReasonSummary = []DiagnosticReasonCount{}

	if err := s.db.QueryRowContext(ctx, `SELECT status, failed_items, COALESCE(error_message,'') FROM artist_biography_backfill_runs WHERE id=?`, runID).Scan(&page.RunStatus, &page.RunFailedCount, &page.RunErrorMessage); err != nil {
		return RunFailedItemPage{}, err
	}
	page.RunErrorMessage = SanitizeAndTruncateError(page.RunErrorMessage, DefaultDiagnosticErrorMaxRunes)

	errRows, err := s.db.QueryContext(ctx, `SELECT error FROM artist_biography_backfill_items WHERE run_id=? AND outcome='failed' ORDER BY id ASC`, runID)
	if err != nil {
		return RunFailedItemPage{}, err
	}
	var allErrors []string
	for errRows.Next() {
		var raw string
		if scanErr := errRows.Scan(&raw); scanErr != nil {
			errRows.Close()
			return RunFailedItemPage{}, scanErr
		}
		allErrors = append(allErrors, SanitizeAndTruncateError(raw, DefaultDiagnosticErrorMaxRunes))
	}
	if err := errRows.Err(); err != nil {
		errRows.Close()
		return RunFailedItemPage{}, err
	}
	errRows.Close()

	page.RecordedTotal = len(allErrors)
	page.Total = page.RecordedTotal
	page.DetailAvailable = page.RunFailedCount == 0 || page.RecordedTotal > 0
	page.ReasonSummary = SummarizeDiagnosticReasons(allErrors)
	if page.RecordedTotal == 0 || offset >= page.RecordedTotal {
		return page, nil
	}

	dispSQL, dispArgs := artistBiographyDisplayableSQL("a", s.biographySettingsOrDefault(ctx))
	queryArgs := make([]any, 0, len(dispArgs)+3)
	queryArgs = append(queryArgs, dispArgs...)
	queryArgs = append(queryArgs, runID, limit, offset)
	rows, err := s.db.QueryContext(ctx, `SELECT
			i.id,
			i.run_id,
			i.artist_id,
			COALESCE(NULLIF(a.user_display_name, ''), NULLIF(a.display_name, ''), i.artist_name),
			CASE WHEN a.id IS NOT NULL AND `+artistBiographyPerformerPredicate+` THEN 1 ELSE 0 END,
			COALESCE(i.outcome, 'failed'),
			i.error,
			i.updated_at,
			CASE WHEN a.id IS NULL
				OR a.merged_into_artist_id IS NOT NULL
				OR COALESCE(a.user_biography, '') <> ''
				OR `+dispSQL+`
				THEN 1 ELSE 0 END
		FROM artist_biography_backfill_items i
		LEFT JOIN artists a ON a.id=i.artist_id
		WHERE i.run_id=? AND i.outcome='failed'
		ORDER BY i.id ASC
		LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return RunFailedItemPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var item RunFailedItem
		var isPerf, resolved int
		if scanErr := rows.Scan(
			&item.ID, &item.RunID, &item.EntityID, &item.Title, &isPerf,
			&item.Outcome, &item.Error, &item.UpdatedAt, &resolved,
		); scanErr != nil {
			return RunFailedItemPage{}, scanErr
		}
		item.EntityKind = "artist"
		item.IsPerformer = isPerf != 0
		item.Resolved = resolved != 0
		item.Error = SanitizeAndTruncateError(item.Error, DefaultDiagnosticErrorMaxRunes)
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return RunFailedItemPage{}, err
	}
	return page, nil
}

func (s *Store) UnfinishedArtistBiographyBackfillRun(ctx context.Context) (ArtistBiographyBackfillRun, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM artist_biography_backfill_runs WHERE status IN ('running','paused','queued') ORDER BY id DESC LIMIT 1`).Scan(&id)
	if err != nil {
		return ArtistBiographyBackfillRun{}, err
	}
	return s.DurableArtistBiographyBackfillRun(ctx, id)
}

// LatestArtistBiographyBackfillRun 返回最近一条补全任务（任何状态），供
// 页面在没有活动任务时展示上一轮结果；从没有补全过时返回 sql.ErrNoRows。
func (s *Store) LatestArtistBiographyBackfillRun(ctx context.Context) (ArtistBiographyBackfillRun, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM artist_biography_backfill_runs ORDER BY id DESC LIMIT 1`).Scan(&id)
	if err != nil {
		return ArtistBiographyBackfillRun{}, err
	}
	return s.DurableArtistBiographyBackfillRun(ctx, id)
}

// RecordArtistBiographyBackfillWait 记录一次限流（response=true 计连续
// 次数），共享冷却较长者取胜；连续 3 次或 30 分钟窗口预算耗尽即持久化
// 暂停并返回 ErrArtistBiographyBackfillBudget，自动恢复轮次用尽则标记
// rate_limit_exhausted。
func (s *Store) RecordArtistBiographyBackfillWait(ctx context.Context, c ArtistBiographyBackfillCheckpoint, source string, until time.Time, elapsed time.Duration, response bool) error {
	if elapsed < 0 {
		return ErrArtistBiographyBackfillState
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = artistBiographyBackfillWriteLock(ctx, tx); err != nil {
		return err
	}
	var artistID int64
	if err = tx.QueryRowContext(ctx, `SELECT artist_id FROM artist_biography_backfill_items WHERE id=? AND run_id=?`, c.ItemID, c.RunID).Scan(&artistID); err != nil {
		return err
	}
	var runStatus string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM artist_biography_backfill_runs WHERE id=?`, c.RunID).Scan(&runStatus); err != nil {
		return err
	}
	if err = requireArtistBiographyBackfillCheckpoint(ctx, tx, &c, artistID); err != nil {
		if response || (runStatus != "paused" && runStatus != "cancelled") {
			return err
		}
		var token int64
		var itemStatus string
		if e := tx.QueryRowContext(ctx, `SELECT claim_token,status FROM artist_biography_backfill_items WHERE id=?`, c.ItemID).Scan(&token, &itemStatus); e != nil {
			return e
		}
		if token != c.ClaimToken || itemStatus != "in_progress" {
			return ErrArtistBiographyBackfillState
		}
	}
	increment := 0
	if response {
		increment = 1
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_items SET rate_limit_count=rate_limit_count+? WHERE id=?`, increment, c.ItemID); err != nil {
		return err
	}
	var current, currentSource string
	var total, baseline int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(waiting_until,''),wait_source,wait_total_ms,budget_baseline_ms FROM artist_biography_backfill_runs WHERE id=?`, c.RunID).Scan(&current, &currentSource, &total, &baseline); err != nil {
		return err
	}
	if current != "" {
		old, e := time.Parse(time.RFC3339Nano, current)
		if e != nil {
			return e
		}
		if old.After(until) {
			until = old
			source = currentSource
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET wait_source=?,waiting_until=?,wait_total_ms=wait_total_ms+? WHERE id=?`, source, until.UTC().Format(time.RFC3339Nano), elapsed.Milliseconds(), c.RunID); err != nil {
		return err
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT rate_limit_count FROM artist_biography_backfill_items WHERE id=?`, c.ItemID).Scan(&count); err != nil {
		return err
	}
	reason := ""
	if count >= 3 {
		reason = "rate_limit_count"
	}
	if total+elapsed.Milliseconds()-baseline >= int64((30*time.Minute)/time.Millisecond) {
		reason = "rate_limit_wait_budget"
	}
	if reason != "" && runStatus == "running" {
		var autoCount int
		if err = tx.QueryRowContext(ctx, `SELECT auto_resume_count FROM artist_biography_backfill_runs WHERE id=?`, c.RunID).Scan(&autoCount); err != nil {
			return err
		}
		if autoCount >= MaxArtistBiographyBackfillAutoResumeRounds {
			// 自动恢复轮次用尽：标记为需人工处理，绝不无限自动重试。
			reason = "rate_limit_exhausted"
		}
		if _, err = tx.ExecContext(ctx, `UPDATE artist_biography_backfill_runs SET status='paused',pause_reason=? WHERE id=?`, reason, c.RunID); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if reason != "" {
		return ErrArtistBiographyBackfillBudget
	}
	return nil
}

// ArtistBiographyBackfillRunsAwaitingAutoResume 列出需要自动恢复定时器的
// 限流暂停任务（含重启后恢复出来的）。
func (s *Store) ArtistBiographyBackfillRunsAwaitingAutoResume(ctx context.Context) ([]ArtistBiographyBackfillRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM artist_biography_backfill_runs WHERE status='paused' AND waiting_until IS NOT NULL AND waiting_until<>'' AND pause_reason IN ('rate_limit_count','rate_limit_wait_budget','server_restart') AND auto_resume_count<? ORDER BY id`, MaxArtistBiographyBackfillAutoResumeRounds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	var runs []ArtistBiographyBackfillRun
	for _, id := range ids {
		run, e := s.DurableArtistBiographyBackfillRun(ctx, id)
		if e != nil {
			return nil, e
		}
		runs = append(runs, run)
	}
	return runs, nil
}

const artistConfirmedIdentitySQL = `WITH RECURSIVE src(id) AS (SELECT a.id FROM artists a WHERE a.merged_into_artist_id=? UNION SELECT a.id FROM artists a JOIN src s ON a.merged_into_artist_id=s.id) SELECT p.artist_id,p.external_id FROM artist_external_profiles p WHERE p.source='musicbrainz' AND (p.artist_id=? OR p.artist_id IN (SELECT id FROM src)) ORDER BY (p.artist_id=?) DESC,p.artist_id LIMIT 1`

const artistConfirmedLastFMIdentitySQL = `WITH RECURSIVE src(id) AS (SELECT a.id FROM artists a WHERE a.merged_into_artist_id=? UNION SELECT a.id FROM artists a JOIN src s ON a.merged_into_artist_id=s.id) SELECT p.artist_id,p.external_id,COALESCE(NULLIF(p.display_name,''),'') FROM artist_external_profiles p WHERE p.source='lastfm' AND (p.artist_id=? OR p.artist_id IN (SELECT id FROM src)) ORDER BY (p.artist_id=?) DESC,p.artist_id LIMIT 1`
