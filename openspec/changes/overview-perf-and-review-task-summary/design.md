# Design

## Context

详见 `proposal.md`（Why）。当前 `032music-server` 为单进程 Go + SQLite（WAL、`MaxOpenConns(8)`）服务端渲染 + PJAX 应用：
- `/admin/review`（`internal/http/review_hub.go`、`internal/storage/review_hub.go`）在单次请求中串行调用 `CountConvergeableArtistConflicts`（触发全库 `artistTaggedMBIDs(0)` 及循环 N+1）、`ListDiscovery(ctx, "recommended", "all", 1, 0)`（全量拉取发现候选与 `evidence_json`）以及三个后台分析服务的完整 `Snapshot()`；页面仅在「快捷减负」卡片内部展示了作品/艺人两类 AI 预审运行卡。
- `/admin`（`internal/http/app.go`）与 `/admin/status` 共享 `Statistics()`（对每个歌手跑 3 层嵌套 `artistVisibleSQL`）、`PendingCoreReviewCounts()` 以及声学分析/AI 打标/响度三个 `Snapshot()`（3–5 秒缓存失效即在请求线程同步重算全库进度，特别是 `TaggingStats` 的 7 表 CTE `source_stamp` 聚合）；同时 `admin.js` 在 `032:pjax-applied` 时立刻并发请求 4 个 status 端点，且 `/admin/status` 在空闲状态下依然每 1.5 秒轮询。
- Web 模板与样式遵循 `DESIGN.md` 与 `openspec/specs/web-wide-screen-layout/spec.md`：`#app-main` 不设固定 `max-width`，管理页面通过 `.admin-wrap`（`var(--admin-max)`：`1860px` / `≥1760px` 为 `2040px`）与 `@container app-main` 实现 2K/4K 宽屏多列适配。

## Goals / Non-Goals

**Goals:**
- 将 `/admin/review` 与 `/admin` 的常规打开耗时从秒级压降至几十毫秒级，并消除总览页因后台进度缓存过期而偶发同步卡顿的问题。
- 保持所有审核待办计数、可收敛重复艺人计数、发现待确认/可能已有计数与各专业工作台 100% 口径一致，且核心审核角标在写操作后立即可见最新值。
- 在 `/admin/review` 顶部提供统一、低噪音的「进行中的批量任务」进度条汇总（覆盖 8 类审核与元数据补全批量任务 + 2 类新艺人自动队列），采用单一聚合端点自适应轮询与原地 `returnTo` 控制。
- 保证 1280px、1920px、2560px/3840px 宽屏与 ≤900px 移动端下无右侧大片留白、无横向溢出、无未定义 CSS 令牌。

**Non-Goals:**
- 不为 `PendingCoreReviewCounts` 引入时间 TTL 缓存（避免审核后跳转出现旧角标）。
- 不将曲库扫描、声学分析、AI 打标、响度测量、发现刷新或同步红心回填并入 `/admin/review` 的批量任务汇总区（仍归属 `/admin` 控制台及对应后台页）。
- 不引入外部缓存中间件或改用 WebSocket/SSE 基础设施，沿用单进程内存同步与轻量 HTTP JSON 轮询。

## Decisions

### 1. 集合化重写 `CountConvergeableArtistConflicts`（消除全库标签扫描与 N+1）
- **方案**：重构 `findDeterministicArtistConflicts`（`internal/storage/artist_identity_conflict.go`）：
  - **路径 1（高置信待审 MB 候选）**：沿用既有单 SQL 候选查询，但将循环内的 `canonicalArtistID`、目标名称、复合署名豁免（`compositeExemptArtistIDs` 一次性加载）与历史回退合并对（`artist_merge_operations` 一次性查出 `status='rolled_back'` 集合）全部改为批量内存查找，消除逐行 SQL。
  - **路径 2（未绑定艺人的标签 MBID 冲突）**：不再调用全库 `artistTaggedMBIDs(ctx, 0)` 后再遍历全表未绑定艺人。改为先检查 `artist_external_profiles WHERE source='musicbrainz'` 集合（若为空直接跳过路径 2），再仅针对**标签 MBID 确实落在已有 MB profile 集合中**的候选未绑定艺人计算一致性与名称核验（`ArtistProfileNameMatches`），同样复用批量加载的豁免集、合并链和已回退集合。
- **替代方案**：仅给 `CountConvergeableArtistConflicts` 套长 TTL 缓存。放弃原因：首次打开及每次艺人合并/匹配后仍会触发全库慢查询，治标不治本；集合化改写从根上将复杂度从 `O(全库标签 + N_artists * 5 SQL)` 降至 `O(实际冲突子集)`。

### 2. 新增轻量发现计数查询 `DiscoveryReviewCounts` 替代 `ListDiscovery`
- **方案**：在 `internal/storage/discovery_queries.go` 新增 `DiscoveryReviewCounts(ctx) (mappingCount, possibleCount int, err error)`，复用与 `ListDiscovery` 完全相同的过滤语义：
  - `possibleCount`：仅从 `discovery_possible_matches`（关联 `discovery_candidates` 与 `albums` 可见性，排除 `discovery_match_rejections`、已拥有/已忽略/获取中 RGID 及未确认的 work mapping）直接计算符合条件的候选数；
  - `mappingCount`：仅查询 `discovery_bangumi_mappings(status='suggested')` 且存在 `discovery_bangumi_music` 与 `discovery_work_music` 的条目（排除同 `subject_id` 已 confirmed、本地已有可见确认专辑、已拥有/获取中/忽略的 RGID），按 `subject_id` 去重计数（每 subject 最多取前 3 条与否不影响 `subject_id` 去重计数本身）。
  - 完全不查询 `recommended`/`ignored` 排序、不读取 `reasons_json` / `evidence_json` / 专辑封面与展示元数据，也不重复调用 `CountAcquisitionTasks`。
- **替代方案**：缓存 `ListDiscovery` 的 `DiscoveryCounts`。放弃原因：缓存命中前仍需水合整页，且用户每次在发现页确认对应或标记“不是同一发行”都需维护失效钩子。

### 3. 待审总览第三圈运维告警直查失败小表，与全库进度统计脱钩
- **方案**：在存储层新增三个极轻量查询（只扫描失败表本身，通常 0–几十行）：
  - `AudioAnalysisFailureCounts(ctx, version, now)`：按 `audio_analysis_failures` 直接关联 `audio_files` 与 `track_audio_features`（仅针对失败表命中的 `track_id`）统计生效的 `PermanentFailures` 与 `RetryPending`；
  - `AITaggingFailureCounts(ctx, now)`：从 `ai_tagging_failures` 驱动（仅针对失败行校验存在可用音频且尚无有效 `track_tag_meta` 或用单曲 `TrackTaggingStamp` 校验少量失败行）统计 `Permanent` 与 `RetryPending`；
  - `AudioLoudnessFailureCounts(ctx, version, now)`：从 `audio_loudness_failures` 驱动统计 `PermanentFailures` 与 `RetryPending`。
  - 三个服务暴露轻量 `FailureSummary(ctx)` 供 `loadReviewHubOpsItems` 调用，彻底切断 `/admin/review` 对全库进度与 `taggingBaseSetSQL` 的依赖。

### 4. `Statistics()` 改写、缺失索引迁移与 `LyricsTranslationCount`
- **方案**：
  - 新增迁移 `internal/storage/migrations/100_overview_perf_indexes.sql`：
    - `CREATE INDEX IF NOT EXISTS idx_audio_files_missing ON audio_files(id) WHERE status='missing';`
    - `CREATE INDEX IF NOT EXISTS idx_artist_alias_candidates_status ON artist_alias_candidates(status, id);`
  - 改写 `Store.Statistics(ctx)`（`internal/storage/store.go`）：不再在单条 SQL 内逐歌手运行 `artistVisibleSQL` 三层相关子查询；改为利用 `idx_audio_files_available_track(track_id, id)` 一次物化可见 `track_id` / `album_id` 集合，通过 `JOIN` + `COUNT(DISTINCT ...)` 一次性计算可见曲目、可见专辑、收藏曲目、收藏专辑与可见未合并歌手，并与轻量 `libraries`/`scan_jobs`/`playlists`/`missing` 计数合并。
  - 新增 `Store.CountLyricsTranslations(ctx)` 直接执行 `SELECT COUNT(*) FROM lyrics_translations`，替换 `dashboardLyricsTranslationSummary` 中多表 JOIN + 排序的 `ListLyricsTranslations(..., Limit: 1)`。
  - `PendingCoreReviewCounts` 保持无时间 TTL 实时查询，依靠新增的 `idx_artist_alias_candidates_status` 与既有索引维持低毫秒延迟。

### 5. L2-A 非阻塞缓存：三大管线 SWR + 控制台 `Statistics` 单飞短缓存
- **三大后台管线（`internal/analysis/service.go`、`internal/tagging/service.go`、`internal/loudness/service.go`）**：
  - 沿用 `acousticCache` 经验证的非阻塞单飞模式，为三者既有 `statsCache` 增加 `refreshing bool` 与 `dirty bool` 状态：
    - **热缓存命中**：有效期内直接返回内存副本；
    - **过期但有旧值（SWR）**：立即返回已有快照不阻塞 HTTP 请求，若当前无后台刷新在进行，起一个脱离请求 context 的单飞 goroutine（带合理超时）异步刷新缓存；
    - **冷启动（首次无值）**：通过单飞通道合并并发请求，仅执行一次查询并回填缓存；
    - **动态 TTL 与脏标记**：worker 处于运行中/有在途任务时刷新窗口保持 `5s`，完全空闲时放宽至 `45s`；单曲处理完成、重试失败（`RetryFailures`）或扫描/清理文件后调用轻量 `MarkStatsDirty()`（仅置位脏标记，不同步重算）。
- **控制台 `Statistics` 轻量缓存**：
  - 在 `Store` 或 `httpapi.App` 侧为 `Statistics(ctx)` 提供单飞内存缓存（或仅在 `httpapi` 控制台/状态路径使用）：扫库运行中 TTL `2s`，空闲态 TTL `15s`；扫描结束、缺失文件清理、曲目/专辑/歌手编辑与收藏、歌手合并/拆分、专辑删除/合并后调用 `InvalidateStatisticsCache()` 立即失效。
  - **为什么放在 `httpapi`（或提供显式 bypass）**：避免直接用 `s.db.ExecContext` 写库的底层 storage 单元测试读到旧统计，同时 `GET /admin`、`GET /admin/status`、`GET /api/v1/status` 全部受益。

### 6. 待审总览待审头像预览防阻塞策略
- **方案**：`/admin/review` 仅展示最多 3 组待审头像预览缩略图。
  - 模板对新候选图链接附加 `?cachedOnly=1`（或优先展示本地已有 `CurrentImageURL` 的 `thumb(..., 64)`，候选预览端点 `handleArtistImageCandidatePreview` 支持 `cachedOnly=1` 时仅返回已落盘缓存字节并按 64px 缩略尺寸/缓存头响应，缓存未命中时快速返回 `204/404` 并在前端回退为轻量占位/仅保留当前头像，绝不在总览页首帧触发服务端同步 `downloadPublicImage` 公网抓取）。
  - 进入 `/admin/matches?tab=avatars` 专业工作台时仍保留原有按需回源下载能力。

### 7. 待审总览顶部「进行中的批量任务」汇总与单一聚合轮询协议
- **任务覆盖范围（方案 A，审核与元数据补全链路 8 类 + 2 类自动队列）**：
  1. `enrichment`：元数据自动增强（Bangumi，`UnfinishedDurableEnrichmentRun`）
  2. `artistMatch`：艺术家身份匹配（`UnfinishedArtistMatchRun`）
  3. `artistImage`：头像批量补全 / AI 视觉质检（`UnfinishedArtistImageBackfillRun`）
  4. `avatarSearch`：待审头像联网搜图队列（`ArtistImageSearchQueueSnapshot`，当 `Status` 为 `running` 或 `queued` 时）
  5. `artistBio`：人物简介批量补全（`UnfinishedArtistBiographyBackfillRun`）
  6. `artistAlias`：中文别名补全队列（`ArtistAliasStats`，当 `Queued + Running > 0` 时展示，结合 `ArtistAliasSettings.Paused` 标识进行中或已暂停）
  7. `aiReviewWorks`：作品 AI 预审（`ActiveAIReviewRun(worksScopes)`）
  8. `aiReviewArtists`：艺人 AI 预审（`ActiveAIReviewRun(artistScopes)`）
  - **底部轻量自动队列条**：`artistImageAutoQueue`（`pending + running > 0`）与 `artistBioAutoQueue`（`pending + running > 0` 或存在 `failed > 0` 时提示，若仅历史失败不单独撑起整个面板，仅在有活跃排队或有上方批量任务时附带展示，保持全空闲自动隐藏语义）。
- **原地控制与 `returnTo` 补齐**：
  - 为 `handleEnrichmentControl`（`internal/http/enrichment_runs.go`）、`handleAdminCancelEnrichment`（`internal/http/enrichment.go`）及 `handleArtistAliasAction`（`internal/http/artist_aliases.go` 的 `pause`/`resume` 分支）补齐 `safeAdminReturnTo(r.FormValue("returnTo"), fallback)`；
  - `avatarSearch` 停止按钮复用既有 `POST /admin/matches/images/search-queue/stop`（携带 CSRF 头异步提交并立刻刷新聚合状态，不跳离 `/admin/review`）。
- **单一聚合轮询端点 `GET /admin/review/tasks/active.json`**：
  - 受 `requireAdminJSON` 保护，响应头设 `Cache-Control: no-store`，并加入 `admin_cache` / 请求日志白名单（与既有 `active.json` 一致）。
  - 返回结构：
    ```json
    {
      "runningCount": 2,
      "pausedCount": 1,
      "tasks": [
        {
          "key": "enrichment",
          "kind": "enrichment",
          "id": 42,
          "title": "元数据自动增强 #42 · 全部（专辑、曲目及作品）",
          "status": "running",
          "statusLabel": "进行中",
          "processed": 120,
          "total": 300,
          "percent": 40,
          "countsText": "处理 120 / 300 · 成功 95 · 跳过 12 · 审核 10 · 失败 3",
          "current": "孤独摇滚！",
          "waitSource": "bangumi",
          "waitingUntil": "2026-11-30T06:50:00Z",
          "waitTotalMs": 12000,
          "pauseReason": "",
          "errorMessage": "",
          "workbenchUrl": "/admin/enrichment",
          "workbenchLabel": "增强页",
          "pauseUrl": "/admin/enrichment/runs/42/pause",
          "resumeUrl": "/admin/enrichment/runs/42/resume",
          "cancelUrl": "/admin/enrichment/runs/42/cancel",
          "stopJsonUrl": ""
        }
      ],
      "autoQueues": [
        {
          "key": "artistImageAuto",
          "label": "新确认艺人自动补图",
          "active": 4,
          "processed": 12,
          "failed": 0,
          "current": "milet",
          "workbenchUrl": "/admin/matches?tab=avatars"
        }
      ]
    }
    ```
  - **前端统一轮询控制器（`admin.js`）**：
    - 在 `/admin/review` 仅挂载一个 `[data-review-hub-tasks]` 容器（不再在页面上放置多个独立 `[data-run-tasks]` 轮询器）。
    - SSR 首帧已经带入初始快照，页面加载与 PJAX 切入后按常规周期排期（不立即重打）：任一任务 `running` 或自动队列活跃时 `2500ms`；仅存在 `paused` 任务时 `15000ms`；全部空闲时 `30000ms` 静默探测；`document.hidden` 时停止轮询。
    - DOM 全部使用安全 `textContent` / 结构化节点更新；任务从存在变为消失时，卡片就地显示“任务已结束”状态条与“刷新统计”按钮（调用 PJAX 刷新 `/admin/review` 最新待审数），不强制重载打断阅读；空闲页探测到新任务出现时自动显露汇总区并渲染卡片。

### 8. 前端总览轮询治理（`admin.js`）
- `/admin/status`（`pollDelay`）：仅在 `lastScanStatus === 'running'` 时保持 `1500ms`；在控制台页面但无扫描运行时改为 `20000ms`；非控制台页面维持 `30000ms`。
- `032:pjax-applied` 处理：对于 scan status、audio-analysis、ai-tagging、loudness 四个轮询器，当页面刚完成 SSR/PJAX 切入控制台时改为调用 `schedule()` 按正常延迟排期（仅在跨入需要立即更新侧边栏且尚未初始化时才拉一次），消除切入 `/admin` 瞬间的 4 路重复并发请求。

### 9. Web 宽屏与移动端布局适配策略
遵循 `DESIGN.md`（中性灰 1px 无阴影平面卡片、单一紫色强调色、深浅双主题 `tokens.css` 成对令牌）及 `web-wide-screen-layout` 规范：
- **壳层与画布**：`#app-main.admin-wrap.review-hub-main` 保持 `max-width: none`，占满侧边栏右侧全幅空间；新增的顶部汇总区 `<section class="review-hub-panel review-hub-tasks-panel">` 作为 `.admin-wrap` 直接子区块自动继承 `max-width: var(--admin-max); margin-inline: auto;` 居中宽画布。
- **按视口/容器分档响应**（通过 `@container app-main` 驱动）：
  - **≤900px（移动端，含 375px）**：单列堆叠，任务卡头部标题与操作按钮自动换行，计数与当前项纵向排布，底部自动队列条纵向排列，确保 `scrollWidth <= innerWidth` 无横向溢出。
  - **1280px（常规笔记本，侧边栏 240px 后 `app-main ≈ 1040px`）**：单列（或 1 项时全宽）展示任务卡，确保每张卡的进度条、分项计数、限流倒计时与右侧暂停/停止按钮同屏宽松不挤折。
  - **1920px（常规桌面，`app-main ≈ 1680px`）**：当存在 `≥2` 项活跃任务时，通过 `@container app-main (min-width: 1120px)` 展开为 **2 列均分网格**（仅 1 项任务时单列铺满，避免半边空洞），单卡宽约 780–820px，标题到操作按钮视距紧凑。
  - **2560px / 3840px（2K / 4K 宽屏，`var(--admin-max)` 为 `2040px`）**：汇总区与下方快捷减负区、核心三圈卡片共享 `2040px` 对称居中画布；`≥2` 项任务时保持 2 列宽适网格（每卡约 980px，3 项及以上时在 `@container app-main (min-width: 1960px)` 下同样可保持 2 列或 3 列，综合考虑每张任务卡包含 3 个控制按钮 + 6 段计数文本 + 限流倒计时，**锁定 2 列为上限**以避免 3 列下计数折行和按钮拥挤），全部空闲时面板 `hidden` 不占任何空间。
- **CSS 令牌与样式隔离**：全部样式仅使用 `tokens.css` 已定义令牌（`--surface`、`--bg-soft`、`--line`、`--text`、`--text-secondary`、`--muted`、`--accent`、`--accent-soft`、`--warning`、`--danger`、`--radius-lg`、`--fs-xs`/`--fs-sm`/`--fs-lg` 等），不修改 `.zero-state` 通用子元素规则。

## Risks / Trade-offs

- **[Risk] `CountConvergeableArtistConflicts` 或 `DiscoveryReviewCounts` 改写后与原逻辑在边界数据上出现计数偏差**
  → Mitigation：在存储层编写对照回归测试，构造含同 MBID 候选、标签 MBID、多值/冲突标签、复合署名、已合并继承、已回退合并、已拒绝发现匹配、已确认工作映射等复杂夹具，断言新旧路径结果 100% 一致，并用 `EXPLAIN QUERY PLAN` 断言无全表扫描。
- **[Risk] 三大后台管线 SWR 异步刷新在进程退出或测试收尾时遗留 goroutine 竞争关闭中的 SQLite**
  → Mitigation：异步刷新使用服务生命周期 `ctx`（或通过 `sync.WaitGroup` 纳入服务 `Stop`/关闭等待），并加单飞互斥确保同时至多 1 个刷新任务在跑；测试可同步等待刷新完成或关闭服务后安全释放。
- **[Risk] 控制台 `Statistics` 缓存漏掉某条写路径导致短时（≤15s）数字延迟**
  → Mitigation：覆盖所有高频写入口（扫描结束、缺失清理、收藏、编辑、合并、拆分、删除规则）主动失效，且 15s 的短 TTL 本身提供兜底；对严格要求零延迟的审核角标（`PendingCoreReviewCounts`）则坚持不做 TTL 缓存。
- **[Risk] 待审总览批量任务汇总区在客户端动态插入卡片时引入 XSS 或与既有 `admin.js` 轮询冲突**
  → Mitigation：前端一律使用 `document.createElement` + `textContent` 构建任务卡（沿用 `admin.js` 既有安全规范），并为 `/admin/review` 使用独立容器属性 `data-review-hub-tasks` 与既有 `data-run-tasks` 完全解耦，确保单页仅 1 路聚合轮询。

## Migration Plan

1. 应用新增只读索引迁移 `internal/storage/migrations/100_overview_perf_indexes.sql`（纯 `CREATE INDEX IF NOT EXISTS`，不修改表结构与存量数据，回滚仅需移除索引或降级二进制）。
2. 按存储层查询优化 → 后台服务 SWR 缓存 → HTTP 聚合端点与 `returnTo` 补齐 → 模板/CSS/JS 前端适配顺序落地，全部向后兼容既有路由与 API。
