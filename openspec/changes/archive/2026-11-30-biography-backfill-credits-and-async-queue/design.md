# Design

## Context

参见 `proposal.md` 了解背景与动机。系统在上一变更 `credit-biography-visibility-and-anchor` 之后已具备完整的简介检索状态可见性、幕后页简介卡片及纯幕后联网身份锚点，且在头像侧已落地成熟的持久化异步队列范式（[093_artist_image_auto_queue.sql](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/migrations/093_artist_image_auto_queue.sql)、[internal/storage/artist_image_auto_queue.go](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/artist_image_auto_queue.go)、[internal/enrichment/artist_image_auto_queue.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_image_auto_queue.go)）。最新数据库迁移为 `098_daily_discovery_timezone.sql`。

## Goals / Non-Goals

**Goals:**
- 根除开启 `ai_translate_enabled = 1` 时缓存期内 `missing` 艺人被误报 `all enabled biography sources failed` 的 Bug。
- 使 `/admin/matches` 批量简介补全完整支持纯幕后人员（`all` / `performers` / `credits` 范围持久化、双维度覆盖统计、暂停/恢复/重启一致）。
- 为新确认外部身份（MusicBrainz / Last.fm）的全角色艺人建立持久化异步简介重试队列 `artist_biography_auto_queue`，解耦同步匹配循环与 HTTP 确认请求，并提供 `/admin/matches` 顶部实时状态芯片。
- 修正宽屏下详情页简介卡片头部按钮远离标题的视觉分离问题，以及 `/admin/matches` 卡片 4 新增范围选择器后的多视口排版。

**Non-Goals:**
- 不改变无外部身份（`no_result` / `review` / 未拆分复合署名）艺人自动入队边界（未确认身份仍仅通过详情页手动「AI 联网生成」触发）。
- 不修改 `artists.user_biography` 人工简介保护边界与既有 `artist_biographies` 缓存失效天数语义。
- 不引入新的第三方 Go 依赖或新的 AI 模型配置项。

## Decisions

### 决策 1：数据库迁移 `099_artist_biography_scope_and_auto_queue.sql`

```sql
ALTER TABLE artist_biography_backfill_runs
    ADD COLUMN scope TEXT NOT NULL DEFAULT 'performers' CHECK (scope IN ('performers', 'credits', 'all'));

CREATE TABLE artist_biography_auto_queue (
    artist_id INTEGER PRIMARY KEY REFERENCES artists(id) ON DELETE CASCADE,
    trigger_source TEXT NOT NULL DEFAULT 'auto_match',
    force_refresh INTEGER NOT NULL DEFAULT 0 CHECK (force_refresh IN (0, 1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'failed')),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_retry_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

CREATE INDEX idx_artist_biography_auto_queue_claim
    ON artist_biography_auto_queue(status, next_retry_at, created_at);
```

- **为何复用独立小表模式而非复开 `artist_biography_backfill_runs`**：与头像 `artist_image_auto_queue` 完全同构，单主键 `artist_id` 天然去重，不占用管理员手动补全任务的单活动槽位，不误拉历史存量缺口，启动恢复仅需一条 `UPDATE ... SET status='pending' WHERE status='running'`。

### 决策 2：修复 `aiTranslateNeeded` 误判与无源可译保护

- 在 [internal/storage/biography.go](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/biography.go) 新增 `ArtistHasTranslatableBiography(ctx, artistID)`：沿递归合并链检查是否存在 `status='found' AND biography<>'' AND source IN ('wikipedia','lastfm')` 的有效源行（直接命中 `idx_artist_biographies_artist`）。
- 在 [internal/enrichment/artist_biography_backfill.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_biography_backfill.go) (`processArtistBiographyBackfillItem`) 与 [internal/enrichment/manager.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/manager.go) (`refreshArtistBiographies`) 统一收紧非强制（`!force`）模式下的 `aiTranslateNeeded` 判定：
  - `cachedTranslationOnly == true`（`retranslate` 模式）保持为 `true`；
  - 否则仅当 `ai_translated` 不新鲜 **且**（`wikipediaNeeded || lastFMNeeded` 或 `ArtistHasTranslatableBiography == true`）时才置 `aiTranslateNeeded = true`。
- 额外防线：在 `refreshArtistBiographies` 末尾 `if !resolved` 之前，若 `!wikipediaNeeded && !lastFMNeeded && !aiWebNeeded && aiTranslateNeeded && !hasBest && !opts.cachedTranslationOnly`，说明未发任何抓取请求且本地本无可译简介，直接返回 `nil` 而非报错 `"all enabled biography sources failed"`。

### 决策 3：批量简介补全范围扩展（`performers` / `credits` / `all`）

- 在 [internal/storage/artist_biography_backfill.go](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/artist_biography_backfill.go) 定义索引化范围谓词：
  - `performers`：沿用既有 `artistBiographyPerformerPredicate`（`album_artists` 或 `track_artists.role='primary'`）；
  - `credits`：`NOT artistBiographyPerformerPredicate AND EXISTS(SELECT 1 FROM track_artists ta WHERE ta.role IN ('composer','lyricist','arranger','producer') AND ta.artist_id=a.id)`（纯幕后人员，与 `/admin/credits` 统计严格互斥不重复）；
  - `all`：`artistBiographyPerformerPredicate OR EXISTS(SELECT 1 FROM track_artists ta WHERE ta.role IN ('composer','lyricist','arranger','producer') AND ta.artist_id=a.id)`。
- 新增 `ArtistBiographyScopeCounts`（一次 SQL 扫描返回 `PerformerTotal / PerformerMissing / CreditTotal / CreditMissing`，供 `/admin/matches` 卡片展示总覆盖率及歌手/幕后分项缺口）。
- `ArtistBiographyBackfillCandidatesForModeAndScope`、`ArtistBiographyBackfillSubjectForScope`、`ArtistBiographyBackfillRetrySubjectForScope`、`CreateArtistBiographyBackfillRunWithOptions` 均按范围过滤；旧签名方法默认委托 `scope = "performers"` 保持完全向后兼容。
- `executeArtistBiographyBackfill` 在启动与恢复时从 `DurableArtistBiographyBackfillRun` 读取 `run.Scope`，逐项复查传入 `run.Scope`，保证 `credits` / `all` 任务跨暂停/重启无缝续跑。

### 决策 4：新确认身份艺人持久化异步简介队列（`artist_biography_auto_queue`）

- **入队条件**（`EnqueueArtistBiographyAutoQueue`）：规范未合并、无 `user_biography`、沿合并链存在已确认的 MusicBrainz 或 Last.fm 身份（复用 `artistConfirmedIdentitySQL` / `artistConfirmedLastFMIdentitySQL`），以 `ON CONFLICT(artist_id) DO UPDATE ... WHERE status<>'running'` 幂等入队并唤醒后台串行 Worker（`WakeAutoBiographyQueue`）。
- **三处触发入口统一收口**：
  1. `executeArtistRun`（[artist_runtime.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_runtime.go)）：规则自动匹配成功后调用 `QueueAutoConfirmedArtistBiography(ctx, targetID, "auto_match")`；
  2. `EnrichAutoConfirmedArtist`（[artist_image_backfill.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_image_backfill.go)）：Inline/批量 AI 自动确认后调用 `QueueAutoConfirmedArtistBiography(ctx, artistID, "inline_ai")`；
  3. `confirmArtistCandidate`（[identity.go](file:///home/ubuntu/ds-workspace/032music-server/internal/http/identity.go)）：人工点击「确认匹配」后调用 `QueueAutoConfirmedArtistBiography(r.Context(), id, "manual_confirm")`，彻底解耦 HTTP 阻塞，并在当前有来源处于限流时在 notice 中友好提示“已在后台排队等待冷却后自动补全”。
- **Worker 执行与退避重试**（`internal/enrichment/artist_biography_auto_queue.go`）：
  - 并发 1、逐项间隔 300ms、单次请求 60s 超时（留足 Wikipedia + AI 翻译 / Tier 3 联网搜索时间）；
  - 若 `refreshArtistBiographies` 返回 `RateLimitError`（含预检共享源冷却 `m.checkSourceCooldown`）或瞬时错误，不写 30 天 `missing` 负缓存，调用 `RetryArtistBiographyAutoQueueItem` 按 `1m -> 5m -> 15m`（并与 `m.sourceBlockedUntil(source)` 取较大值）退避重试，最多 3 次；
  - 若艺人已合并、已填写人工简介、身份已解除或所有源已新鲜，直接 `CompleteArtistBiographyAutoQueueItem` 出队；
  - 服务启动阶段在 `enrichment.New()` 执行 `RecoverArtistBiographyAutoQueue`，在 `cmd/server/main.go` 调用 `enrichmentManager.WakeAutoBiographyQueue()`。
- **状态端点与前端轮询**：
  - 新增 `GET /admin/matches/biographies/auto-queue.json`（管理员 JSON 鉴权 + 列入 `quietAccessLogPath`），返回 `{autoQueue: {pending, running, failed, currentArtist, processed, filled, missing, skipped, errored}}`；
  - 在 `admin.js` 的 `watchArtistTasks()` 中并行拉取 `/admin/matches/biographies/auto-queue.json`，当 `pending + running > 0` 时在 `[data-artist-task-list]` 展示芯片 `新确认艺人自动补简介 · 排队 N · 当前：xxx`，空闲时隐藏。

### 决策 5：Web 宽屏与移动端容器布局适配策略

遵循 `DESIGN.md` 与 `openspec/specs/web-wide-screen-layout/spec.md`：
- **壳层与根容器**：保持 `#app-main`、`.identity-main`、`.admin-wrap` 不新增固定 `max-width` 限制，管理页 `/admin/matches` 继续由 `.admin-wrap`（`var(--admin-max)`：`1860px` / `≥1760px` 为 `2040px`）居中承载并通过 `@container app-main` 多列扩展。
- **各断点布局表现**：
  - **`1280px` 与 `1920px`**：
    - 详情页（`/admin/credits/{id}`、`/admin/artists/{id}`）：`.artist-bio-head` 改为 `justify-content: flex-start; gap: 12px 20px;` 且 `.artist-bio-heading` 改为 `flex: 0 1 auto;`（保留 `min-width: 0`），使标题、状态徽标、时间戳与「刷新简介 / AI 联网生成」按钮紧凑相邻，消除过长水平扫视距离；
    - `/admin/matches` 卡片 4（「人物简介补全」）：`.match-pipeline-form` 容纳范围选择器（`scope`）、模式选择器（`mode`）与「启动简介补全」按钮，使用 `flex-wrap: wrap; gap: 8px;` 整齐排布在卡片网格列内。
  - **`2560px` / `3840px`（2K / 4K 宽屏）**：
    - 详情页 `#app-main` 铺满视口，`.artist-bio-card` 随主体流对齐，`.artist-bio-head` 的操作按钮紧随标题/徽标右侧（间距约 `20px`，远小于 `480px` 约束），不再孤悬卡片最右端；
    - `/admin/matches` 管道卡片区在 `@container app-main` 宽屏网格下多列均衡展开，无左对齐窄栏与右侧大片留白，顶部任务概览芯片组自然横向排布。
  - **`≤900px` 与 `375px` 移动端**：
    - 详情页 `.artist-bio-head` 与 `.artist-bio-title-row`、`.artist-bio-actions` 自动换行，控件四边完整留在卡片内部且无横向溢出；
    - `/admin/matches` 管道卡片回落单列，卡片 4 的范围与模式 `<select>` 在窄屏下自适应占满可用宽度且不超出卡片边界。
- **CSS 令牌守卫**：全部新增或调整规则仅引用 `tokens.css` 已定义令牌，通过 `TestCSSWideScreenShellAndTokenGuards` 守护。

## Risks / Trade-offs

- **[批量补全默认范围改为 `all` 后，存量 1,669 位纯幕后人员首次启动耗时较长]** → 持久化 durable run 天然支持随时暂停/继续、服务重启续跑、限流自动恢复；同时提供下拉切换「仅幕后人员」或「仅演唱歌手」，管理员可按需分批跑。
- **[新确认身份后简介异步队列与手动补全任务并发处理同一艺人]** → 双方均写入 `artist_biographies` 同一主键 `(artist_id, source, language)` 且走 `UpsertArtistBiographyForIdentityGuarded` 单事务前置写锁；队列与手动任务都会先做新鲜度检查，互不覆盖错误数据。
- **[人工确认匹配测试原本假设同步触发 `RefreshArtistBiographies` 返回限流文案]** → 在 `confirmArtistCandidate` 入队后若检测到目标来源当前正处于冷却期，在 notice 中友好提示“已确认匹配；<来源> 限流中，头像与简介已加入后台队列等待冷却后自动补全”，既保持不阻塞 HTTP 又保留清晰用户反馈，并同步更新对应 HTTP 测试断言。

## Migration Plan

1. 升级部署自动执行 `099_artist_biography_scope_and_auto_queue.sql`：为 `artist_biography_backfill_runs` 添加 `scope` 列（历史行回填 `'performers'`），创建 `artist_biography_auto_queue` 空队列小表及索引。
2. 服务启动后恢复未完成队列项并拉起轻量按需休眠的 `autoBioWorker`（队列为空时零开销）。
3. 回滚策略：可安全回退应用二进制，既有 `artist_biographies` 与历史补全任务记录无破坏性变更。
