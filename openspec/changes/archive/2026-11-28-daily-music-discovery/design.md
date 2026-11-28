# Design

## Context

动机与范围见 [proposal.md](proposal.md)，行为契约见 [specs/daily-music-discovery/spec.md](specs/daily-music-discovery/spec.md)。

当前代码库已有关键基础与约束：
- **现有发现（曲库补漏）**：`internal/discovery` + `internal/http/discovery.go` + `internal/http/templates/discover.html`。整个 `/admin/discover` 页面在 `handleDiscover` 和 `handleDiscoveryJSON` 入口处强制要求 `store.IdentityReady()`，且所有候选主键均为 MusicBrainz RGID。
- **现有获取（Acquisition）**：`internal/acquisition` + `internal/storage/acquisition_*.go` + 迁移 `059_acquisition.sql`（及 `085` 性能索引）。当前 `acquisition_searches.rgid` 与 `acquisition_tasks.rgid` 均为 `NOT NULL` 且带 36 位 UUID `CHECK` 约束；`Confirm` 强制检查 `IdentityReady()` 并查 `discovery_release_groups`；下载完成后必然进入 `AWAITING_LIBRARY` 等待本地扫出带对应 RG 的音频文件。
- **现有 ListenBrainz 集成**：`internal/listenbrainz` 与 `listenbrainz_settings` 表已存储 `server_url`、`username`、`user_token`，但目前仅实现了写方向（Scrobble、NowPlaying、Love 同步），尚未实现读方向公开 API。
- **现有共享基础设施**：
  - `internal/sourcegate`：进程级外部来源限流与 429/503 冷却管理；
  - `internal/netfetch`：SSRF 安全的公网 HTTP 抓取与封面本地缓存；
  - `internal/aiclient`：统一结构化 JSON LLM 调用、限流、fallback 与 `ai_usage` 记账；
  - `internal/websearch`：统一联网搜索路由（Native LLM Search / Tavily / DeepSeek）；
  - `internal/storage/backup_restore.go`：数据库备份恢复时的凭据保留机制（`preserveCredentials`）。
- **SQLite 迁移编号**：最新迁移为 `096_native_web_search_provider.sql`，本变更从 `097` 开始。

## Goals / Non-Goals

**Goals:**
- 在 `032music-server` 内构建独立包 `internal/dailydiscovery`，以 **Go + SQLite 确定性数据与核验层 + 有界 LLM/WebSearch 辅助层** 实现三通道每日发掘引擎。
- 以零破坏性方式扩展 `internal/acquisition` 与 `acquisition_tasks` / `acquisition_searches`，让有 RGID 与无 RGID 两类获取任务共用同一套 Jackett/qB 基础设施，同时各自遵循合适的终态（`IN_LIBRARY` vs `DOWNLOADED`）。
- 在 `/admin/discover` 顶层实现模式切换，确保「每日发掘」完全不受 `IdentityReady()` 阻断。
- 严格保证所有用户专属设置项无预设默认值、MusicButler Feed URL 按敏感凭据脱敏保护。
- 在正式编码前先交付 `prototypes/daily-discovery.html` 供样式确认。

**Non-Goals:**
- 本期不实现任何外部主动通知通道（Telegram / Bark / Webhook / Email / 对外 RSS）。
- 不对接 Last.fm、Spotify OAuth、Apple Music 私有 API 或 MusicAutoTagger API。
- 不修改现有「曲库补漏」的排序、Bangumi 映射或 RG 入库证据判定逻辑。

## Decisions

### D1 · ListenBrainz 公开只读客户端与动态画像归并
- **方案**：在 `internal/listenbrainz/client.go` 新增只读方法，复用 `sourcegate`（新增 `"listenbrainz"` 间隔 `1s`）且不要求 `UserToken`：
  - `UserArtistStats(ctx, username, rangeName, count)` → `GET /1/stats/user/{user}/artists?range=<week|quarter|all_time>&count=<n>`
  - `UserListens(ctx, username, minTS, maxTS, count)` → `GET /1/user/{user}/listens`（支持时间窗向后翻页，设页数上限防失控）
  - `SimilarArtists(ctx, artistMBID)` → `GET https://labs.api.listenbrainz.org/similar-artists/json?artist_mbid=...&algorithm=...`（算法字符串可配置或使用经过验证的公开 preset，失败时优雅降级不阻断整轮）
- **艺人多名义归并**：
  - 每次运行构建内存归并查表（Union-Find）：① 自动加载本地 `artists` 合并链（`merged_into_artist_id`）及 `artist_aliases`；② 叠加用户在设置页维护的外部名义等价组（表 `daily_discovery_artist_aliases`）。
  - 归并后动态合并 `all_time` 艺人播放数，取前 30 名为**常听名单**；结合 `week`/`quarter` 排名与播放占比识别**近期上升艺人**。无需任何硬编码基线。
- **替代方案**：依赖用户手动维护静态 Top 30 列表 → 否决，随听歌习惯变化很快过时，且违背零预设默认值原则。

### D2 · MusicButler 私人 Feed 抓取与凭据安全
- **方案**：新增 `internal/dailydiscovery/musicbutler.go`，使用 `netfetch` 提供的 SSRF 安全公网 HTTP 客户端直接抓取用户配置的 Feed URL（经 `sourcegate` 注册 `"musicbutler"` 限流），支持标准 RSS 2.0 / Atom XML 解析，并从 `<description>` / `<content:encoded>` 中提取发行类型（Single/EP/Album）、发行日、封面图及 Apple Music / Spotify / YouTube Music 链接。
- **凭据安全**：MusicButler Feed URL 的路径 UUID 即等同于访问令牌，设计上与 `jackett_api_key` 同级对待：
  - 存储在 `daily_discovery_settings.musicbutler_feed_url`，前端只返回 `musicbutler_feed_set: bool`，留空提交保留原值、勾选清空才置空；
  - 复用 `internal/acquisition/sanitize` 或同类脱敏逻辑确保报错与日志永不输出完整 Feed URL 或 UUID；
  - 纳入 `internal/storage/backup_restore.go` 的 `preserveCredentials` 凭据组。

### D3 · 方案 A：免费结构化目录为主 + 站内 AI/联网辅助（通道 2 & 3）
- **主力目录（iTunes / Apple Music 公开 Search & Lookup API + MusicBrainz）**：
  - 新增 `internal/dailydiscovery/itunes.go`，查询 `https://itunes.apple.com/search` 与 `https://itunes.apple.com/lookup`（`country=jp`, `entity=album` / `entity=song`，挂 `sourcegate` `"itunes"` 限流约 `3s` 遵守 Apple 公开限频）。
  - 理由：对日音/ACG/Vocaloid/VTuber 数字首发覆盖率与时效远高于 MusicBrainz，直接返回精准 `releaseDate`、`collectionType`/`trackCount`、高清封面 URL、Apple Music 链接及完整曲目表；零 API Key、零费用。
  - 同时可选结合 `internal/discovery/mb`（已有 MB 客户端）做艺人 MBID 解析与关联艺人补充。
- **通道 2（库内未听）流水线**：
  1. 从归并后的 ListenBrainz `week` / `quarter` / `all_time` 艺人中，剔除 Top 30 常听艺人；按 `daily_discovery_artist_checks.last_checked_at` 从旧到新抽取一批（如每轮最多 15 位，近期在听权重更高）。
  2. 查 iTunes JP 获取该艺人近 6 个月内的 Single/EP/Album 发行（并经严格艺人名匹配防同名误判）。
  3. 用 ListenBrainz `listens` API 按 `[release_date - 2d, now]` 时间窗核对（结合曲目表与专辑名），确认 0 播放且不在历史已报/已听/已忽略表中。
  4. 生成结构化说明（基于 LB 合并后真实播放数与发行月份）。
- **通道 3（发掘新音乐）流水线**：
  1. **候选艺人生成**：从 Top 30 常听 + 近 7 天艺人出发，汇总 ① ListenBrainz Labs `similar-artists`（对有 MBID 的种子艺人）、② MusicBrainz 关联艺人、③ 站内 `aiclient.CompleteWithFallback` 基于用户画像生成的相邻圈层候选（弥补日音/ACG 在 LB Labs 里的冷门稀疏问题）。
  2. **确定性硬过滤（零播放/极低播放）**：核对 LB `all_time` 归并统计、近期 `listens` 与本地曲库，排除已听过（如合并播放 > 5 次）或本地已有专辑的艺人。
  3. **真实发行核验（防编造红线）**：对通过过滤的候选艺人，先查 iTunes JP 获取真实近 3 个月新作或口碑代表专；若 iTunes 无结果且配置了站内 `websearch`，再以 `websearch.Registry.ClientFromStore` 兜底搜索官方/流媒体页面并验证真实标题与日期；**仍无真实证据的候选一律丢弃**。
  4. **AI 择优与理由生成**：将通过全部硬核验的通道 2 与通道 3 候选交由 `aiclient`（结构化 JSON 输出）在每日共享上限（默认 0–3 条）内做最终去重择优，并为通道 3 每条生成一句精炼的口味关联理由；若未配置全局 AI，通道 2 仍可全自动运行，通道 3 仅保留 LB Labs/MB 命中的已核验候选并附规则理由（优雅降级）。

### D4 · 永久去重、未来发行待查与专辑收录旧单识别
- **规范化发行键（`release_key`）**：`normalized_artist + "::" + normalized_title`（复用并扩展标题去版本括号、NFKC + casefold 规范化），再辅以 `external_id`（如 iTunes `collectionId` 或 MusicButler GUID）联合去重，彻底避免不同渠道重复上报同一发行。
- **未来发行自动进「即将发行/待查」**：
  - 无论来自 MusicButler、iTunes 预售还是用户手工登记，只要 `release_date > today`，落入 `daily_discovery_watchlist`（状态 `pending`），不进当日简报、不标已听。
  - 每次运行时自动扫描 `release_date <= today` 的待查项：核查目录曲目表与 LB `listens`，仍有未听曲目则自动转入当期简报并标记 `reported`；全部已听则标记 `listened`。
- **专辑收录旧单曲自动防重报**：
  - 当待报告条目为 `Album` 或 `EP` 且已获取曲目表（iTunes Lookup `entity=song`）时，逐曲规范化曲名并与两类集合比对：① 该艺人等价组在 LB `listens` 中已播放曲目；② `daily_discovery_seen_releases` 中同艺人已报/已听过的 Single 标题。
  - 若所有曲目均命中旧单/已听 → 标记为已覆没并跳过；若仍有 `N > 0` 首未听新曲且命中 `M > 0` 首旧单 → 正常报告并在条目元数据记录 `new_track_count = N`、`excluded_single_count = M`（前端展示“含 N 首未听新曲 · 已排除 M 首已听/已报旧单”）。

### D5 · 解耦 `internal/acquisition`（支持无 RGID 目标与 `DOWNLOADED` 终态）
- **核心思路**：保留现有 RG 任务的一切行为与不变量，通过引入通用目标标识实现平滑兼容：
  - `acquisition_searches` 与 `acquisition_tasks`：
    - `rgid` 放宽为可空（`NULL` 或合法 36 位小写 UUID）；
    - 新增 `target_kind TEXT NOT NULL DEFAULT 'rg' CHECK(target_kind IN ('rg','daily'))` 与 `target_key TEXT NOT NULL`（历史数据回填为 `'rg:' || rgid`，每日发掘条目为 `'daily:' || item_id`）；
    - 将唯一活跃任务部分索引从 `(rgid)` 升级为 `(target_key) WHERE state IN ('QB_SUBMITTING','DOWNLOADING','AWAITING_LIBRARY','ATTENTION')`，同时保留 `idx_acq_active_hash`（跨两类发现全局防止同一种子 InfoHash 重复下发！）以及 `085` 要求的所有状态与查询索引。
    - `state` `CHECK` 约束新增 `'DOWNLOADED'` 终态。
  - **状态机分流**（`internal/acquisition/service.go`）：
    - 在 `found()` 中检测到 `qbit.Complete(r)` 时：
      - 若 `t.TargetKind == "rg"`（有 RGID）→ 维持原逻辑转 `AWAITING_LIBRARY`，走 RG 文件证据与 72h 超时诊断；
      - 若 `t.TargetKind == "daily"`（无 RGID）→ 直接原子转为终态 `DOWNLOADED`（写 `finished_at`，清 `download_ref`），不再查 `AcquisitionFileEvidence`，不进 `AWAITING_LIBRARY` 也不报 72h 超时。
    - `ListAcquisitionTasks` 返回活跃任务以及近 7 天内进入 `IN_LIBRARY` **或 `DOWNLOADED`** 的已完成任务。
  - **搜索与下单入口**：
    - `acquisition.Service` 新增 `SearchDaily(ctx, itemID, query, force)` 与 `ConfirmDaily(ctx, itemID, searchID, resultIdx, idempotencyKey)`（或统一底层 `searchTarget` / `confirmTarget` 辅助函数），绕过 `IdentityReady()` 和 `discovery_release_groups` 校验，直接从 `daily_discovery_items` 读取标题/艺人/封面，复用完全一致的 Jackett 搜种、15 分钟快照、bencode 解析、InfoHash 校验和 qB 提交逻辑。
    - 前端共享同一套 `<dialog>` 搜种选种弹窗，用户操作心智零割裂。

### D6 · SQLite 迁移 `097_daily_music_discovery.sql` 设计概览
新增表：
1. `daily_discovery_settings`（单行 `id=1`）：`enabled`、`lb_username`、`lb_server_url`、`musicbutler_feed_url`、`schedule_hour_utc`、`daily_quota`（表单配置，表级允许未配置时运行按 3 兜底或明确设置，但用户专属项如 `lb_username`、`musicbutler_feed_url`、`enabled` 默认均为空/`0`）、`last_run_at`、`last_status`、`last_gaps_json`。
2. `daily_discovery_artist_aliases`：用户维护的外部艺人名义等价组（`group_id`, `artist_name`, `normalized_name`）。
3. `daily_discovery_runs`：运行记录（`id`, `run_date`, `trigger` [`scheduled`/`manual`/`more`], `status`, `gaps_json`, `started_at`, `finished_at`）。
4. `daily_discovery_editions`：按日归档的简报期次（仅当有合格条目或显式缺口时创建，避免空期）。
5. `daily_discovery_items`：每期条目（`id`, `edition_id`, `lane` [`new_release`/`backlog`/`explore`], `release_key`, `artist`, `title`, `release_type`, `release_date`, `cover_url`, `cover_cached_ext`, `listen_links_json`, `reason`, `badges_json`, `play_count`, `new_track_count`, `excluded_single_count`, `status` [`active`/`listened`/`ignored`/`acquired`], `created_at`）。
6. `daily_discovery_seen_releases`：全局永久去重表（`release_key` PRIMARY KEY, `artist`, `title`, `release_type`, `release_date`, `external_id`, `disposition` [`reported`/`listened`/`ignored`/`acquired`], `first_seen_at`, `updated_at`）。
7. `daily_discovery_watchlist`：即将发行/待查清单（`id`, `artist`, `title`, `release_type`, `release_date`, `source` [`auto`/`manual`], `excluded_singles_json`, `listen_links_json`, `status` [`pending`/`reported`/`listened`/`dismissed`]）。
8. `daily_discovery_artist_checks`：通道 2 艺人抽查游标（`canonical_artist` PRIMARY KEY, `last_checked_at`, `last_play_count`）。
9. 重建并兼容迁移 `acquisition_searches` 与 `acquisition_tasks`（保留既有全部数据、外键与 `059`/`085` 索引，新增 `target_kind`/`target_key` 并放宽 `rgid` 可空与 `DOWNLOADED` 状态）。

### D7 · `/admin/discover` UI 结构、大封面升级与原型前置
- 页面顶层导航拆为 3 个平行模式/主标签：`每日发掘` | `曲库补漏` | `获取中`。
- **封面尺寸升级与每行列数手动调节（对齐专辑页）**：替换既有 `/admin/discover`（`internal/http/assets/discovery.css`）中偏小的 `92px` 左缩略图横排样式，将「每日发掘」「曲库补漏」「获取中」全部统一升级为与 `DESIGN.md` 专辑浏览器一致的**封面优先竖排大封面卡片**，并复用专辑页（`library.html` + `browse.js`）同款「**每行 [2–8] 滑块**」控件（通过 `--discover-cols` / `--discover-cols-eff` 驱动，沿用既有浏览偏好 Cookie 持久化，如 `discover_cols`，并具备与 `browse.js` 一致的视口宽度自适应上限与「当前 N 列」提示，适配 1080p/2K/4K 及收起右侧播放栏场景；移动端 ≤900px 隐藏滑块，≤600px 采用 `104px` 大尺寸正方形侧封面；抽屉目标封面放大至 `80px`）。
- `handleDiscover` 不再整页拦截 `ErrIdentityNotReady`，而是仅将 `IdentityReady` 状态传给「曲库补漏」子视图，保证「每日发掘」与无 RG「获取中」在未重建身份时仍完整可用。
- 设置项采用无默认值原则：首次进入「每日发掘」且未填写 ListenBrainz 用户名与 MusicButler Feed 时，展示清晰引导卡直达「每日发掘设置」表单（也可在设置页选择“复制当前 ListenBrainz Scrobble 账号”作为一次性手动按钮，但不自动静默预填）。
- 第 1 阶段先制作独立静态交互原型 `prototypes/daily-discovery.html`（严格遵循 `DESIGN.md` 视觉令牌与深浅主题），经用户评审确认后再进入后端与正式模板编码。

## Risks / Trade-offs

- **[Risk] MusicButler Feed HTML/XML 结构变更导致链接或发行类型解析缺失** → 解析器采用宽松多策略提取（RSS/Atom 标准字段 + 正则/HTML DOM 提取 Apple Music/Spotify/YTM URL），缺失字段降级保留标题与原文链接并在日志记录可观测告警，不让单条异常拖垮整期。
- **[Risk] iTunes Search API 限频（约 20 req/min）或同名艺人误匹配** → 通过 `sourcegate` 限流间隔（≥ 3 秒/次）与每轮艺人抽查上限控制节奏；先按艺人精确匹配再按 `artistId` 查专辑，过滤明显不匹配的合辑/伴奏/卡拉OK条目，并缓存近期查询结果。
- **[Risk] ListenBrainz Labs 相似艺人接口对小众日音/ACG 艺人覆盖不足或算法串变更** → 将算法串做成可更新配置/常量并容错降级，同时以站内 `aiclient` 相邻圈层扩圈作为互补来源，所有来源统一过 Go 确定性播放数 + 真实目录核验。
- **[Risk] SQLite 表重建迁移 `acquisition_tasks` 时意外破坏外键（`acquisition_evidence`）或既有索引** → 遵循 SQLite 官方 12 步安全表重建规范（先关 `PRAGMA foreign_keys` 检查并在事务外/迁移框架内校验 `PRAGMA foreign_key_check`），编写专门迁移回归测试覆盖存量 RG 任务 + 证据表 + 所有 `059`/`085` 索引完整性。
- **[Risk] 封面外链直接暴露给浏览器可能带来第三方追踪或加载失效** → 复用 `netfetch.DownloadImage` 将简报条目封面缓存至本地 `data/daily-discovery-covers/` 同源提供，避免前端直接外链图片。

## Migration Plan

1. 迁移 `097_daily_music_discovery.sql` 在服务启动时自动执行（受既有“迁移前自动快照备份，失败拒绝启动”机制保护）。
2. 对存量 `acquisition_searches` 与 `acquisition_tasks` 自动回填 `target_kind = 'rg'` 与 `target_key = 'rg:' || rgid`，存量 RG 任务、`acquisition_evidence` 及 `acquisition_search_results` 无损保留。
3. 新建的 `daily_discovery_settings` 默认 `enabled = 0` 且所有用户配置字段为空，升级后零自动外部请求、零后台开销，待用户在设置页主动配置后才启用。
4. 同步更新 `internal/storage/backup_restore.go` 的 `preserveCredentials` 逻辑，确保恢复旧备份时妥善保留 `musicbutler_feed_url`。
