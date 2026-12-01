# Design

## Context

参见 `proposal.md` 与本变更下三份规格（`admin-task-failure-diagnostics`、`library-scanner-pipeline`、`review-center-hub`）。管理端目前存在 4 条独立演化出来的后端任务体系：

1. **持久化异步自动队列**：`artist_biography_auto_queue`、`artist_image_auto_queue`（已存 `artist_id / attempts / next_retry_at / last_error / updated_at`，但状态接口仅返回聚合整数；`artist_image_auto_queue` 失败项在前端完全隐身，缺少 `ClearFailed`，且未过滤已合并或已补全的过期失败行）。
2. **持久化批量流水线**：`artist_match_runs/_items`、`enrichment_runs/_items`、`artist_biography_backfill_runs/_items`、`artist_image_backfill_runs/_items`、`ai_review_runs`（前两类 `_items` 缺 `error` 列；AI 预审缺单条明细表且吞掉非致命错误，且 `aireview/runs.go:142-148` 在 Resume 时会清零 `Failed/Skipped`；三个任务主表 `error_message` 为死列；简介/头像/AI 预审缺历史列表；作品海报补全纯内存态；Last.fm `manager.go:1097` 与 Fanart `artist_image_sources.go:520` 将 `api_key` 放在 URL 查询串中，存在随 `*url.Error` 或限流透传写入错误文本的风险）。
3. **曲库扫描**：`scan_jobs` + `scan_errors`（`scanner.go` 早已通过 `recordError` 持续全量写入每文件失败，但常规扫描与扫描历史未接入前端；`dashboard.html` 未渲染 `scan_jobs.error_message`；`StartIdentityRebuild` 与 `StartLegacyCreatorConversion` 均写入 `scan_type='full'`，导致 RG 重建无法与常规全量扫描区分，且 RG 失败清单静默截断前 100 条）。
4. **审核中心总览（`/admin/review`）**：`GET /admin/review/tasks/active.json` 只返回活跃任务；Ring 3 `loadReviewHubOpsItems` 未接入自动队列、常规扫描与核心批量任务终态失败，且无法在当前页直接查看明细。

所有前端变更须严格沿用 `DESIGN.md` 中性灰平面管理卡片、列表行无分隔线、单一紫色强调色、深浅双主题成对 `tokens.css` 令牌，以及 `web-wide-screen-layout` 的 `#app-main` 全幅与 `.admin-wrap` + `@container app-main` 宽屏规则，并与 032 真实三栏壳层（左侧栏、右侧 `#now-playing`、底部 `#player-bar`、PJAX 与全局快捷键）和平共处。

## Goals / Non-Goals

**Goals:**
- 建立**四层诊断层级（L0 零噪音 / L1 每页单条自适应异常条 `.issue-strip` / L2 与 `#now-playing` 共用右栏位置且互斥的非模态诊断面板 `.diag-rail` / L3 折叠原始错误与复制）**与**三档语义色**，一套前端控制器覆盖全部核心队列、批量任务、作品海报、常规扫描与 RG 重建。
- 以单一轻量迁移 `101_admin_core_failure_diagnostics.sql` 补齐缺失留痕（含 AI `UNIQUE` 失败表与作品海报单张当前状态表），无损兼容历史库，并区分迁移前无明细历史任务。
- 强化安全、隐私与并发护栏：写入 + DTO 读取双边界脱敏、状态守卫 + 批量显式 `artistIds[]`、读取时 JOIN 过滤过期失败、前端 `AbortController` + 请求序号防竞态、纯 `textContent` 与白名单深链校验。
- 在编写任何 Go/JS/CSS 业务代码前，先交付嵌入 032 真实壳层的可交互原型 `prototypes/admin-failure-diagnostics.html` 完成评审。

**Non-Goals:**
- 不新建独立的 `/admin/logs` 全站 stdout 日志查看器。
- 不在本变更中重构 Last.fm / ListenBrainz 队列、发现/获取、声学/AI 打标/响度/歌词/备份/每日推荐（归入第二期）。
- 不引入过度设计：不为自动队列叠加额外 revision/快照 token、不建作品海报双表与 20 轮回收机制、不做游标分页、本期不做批量勾选补救、`ai_review_run_items` 不记录 `skipped`、`scan_errors` 历史保留裁剪归入 P2，且严禁将失败数混入侧栏待审 `nav-badge`。

## Decisions

### Decision 1: 统一诊断明细 JSON 契约、读取时过期过滤与 `offset` 分页

所有按需拉取的失败明细端点统一返回同一 JSON 契约（前端 `.diag-rail` 唯一消费形态）：

```json
{
  "total": 23,
  "recordedTotal": 23,
  "runFailedCount": 23,
  "detailAvailable": true,
  "reasonSummary": [
    { "kind": "timeout", "label": "检索超时", "count": 14 },
    { "kind": "rate_limit", "label": "限流 429", "count": 6 },
    { "kind": "http_403", "label": "来源拒绝 403", "count": 3 }
  ],
  "limit": 20,
  "offset": 0,
  "items": [
    {
      "id": 412,
      "entityKind": "artist",
      "entityId": 108,
      "title": "澤野弘之",
      "subtitle": "幕后人员 · 自动补简介",
      "url": "/admin/credits/108",
      "status": "failed",
      "outcome": "failed",
      "outcomeLabel": "失败",
      "reasonKind": "timeout",
      "error": "AI 联网检索超时（60s）",
      "rawError": "context deadline exceeded after 60s while querying web search provider",
      "attempts": 3,
      "maxAttempts": 3,
      "updatedAt": "2026-12-01T06:12:04Z",
      "nextRetryAt": "",
      "retryUrl": "/admin/matches/biographies/auto-queue/108/retry",
      "dismissUrl": "/admin/matches/biographies/auto-queue/108/dismiss",
      "repairUrl": "",
      "repairLabel": ""
    }
  ]
}
```

- **关键字段语义**：
  - `detailAvailable`：当任务主表 `runFailedCount > 0` 但迁移前未持久化单条记录（`recordedTotal == 0`）时为 `false`；历史列表同步透出该标记，前端直接渲染不可点击的中性文本，杜绝可点击却打开空面板。
  - `reasonKind` 与 `reasonSummary`：在读取时基于脱敏错误文本归类（如 `timeout` / `rate_limit` / `auth_401` / `http_403` / `parse_error` / `file_read` / `storage_error` / `unknown`），无需新增数据库列；主行展示可读中文摘要 `error`，等宽脱敏原文放 `rawError` 供 L3 折叠展开与复制；配置类错误可选携带 `repairUrl`/`repairLabel`（如 AI 401 指向 `/admin/settings/ai`）。
  - `status`（含 `resolved`）：在批量任务历史下钻时，通过 JOIN 实体当前最新状态判断该历史失败对象是否现已补全（如艺人已有简介/头像、作品已有海报或已完成匹配）；已解决行返回 `status: "resolved"`，面板标注「✓ 现已补全」并置灰，帮助管理员聚焦「现在仍未解决的项」而非纯考古。
  - `runFailedCount` / `recordedTotal`：明示任务主表计数与当前持久化明细条数，便于校验一致性与历史兜底。
- **读取时过滤并顺手清理过期自动队列失败（替代到处埋 Clear 钩子）**：
  - 查询自动补简介 / 自动补图失败列表及汇总计数时，SQL 通过 JOIN 排除已合并（`merged_into_artist_id IS NOT NULL`）、已有简介或已有头像/自定义头像的艺人，并顺手 `DELETE` 这些已过期的 `failed` 行。这样即使未来新增新的头像/简介写入入口漏埋钩子，也不会产生幽灵失败（同时保留既有显式成功路径清理作为双保险）。
- **分页策略**：不采用游标分页；统一采用 `offset` + 复合索引 + 面板底部「加载更多」（`limit <= 100`，默认 `20`/`50`）。在管理端百至千级失败量级下，索引 `offset` 实现简单且完全满足性能要求。
- **实体链接路由规则**：纯幕后人员（无专辑艺人/主唱关系）指向 `/admin/credits/{id}`，歌手指向 `/admin/artists/{id}?view=profile`，作品指向 `/admin/works/{id}`。

### Decision 2: 端点布局、状态守卫并发控制与唯一任务入口

新增端点全部挂载在现有已认证 `/admin/...` 路由分组下，读端点全部返回 `Cache-Control: no-store`，写端点强制校验管理员会话与 CSRF 令牌：

1. **自动队列明细与状态守卫闭环写操作**：
   - `GET /admin/matches/biographies/auto-queue/items.json?status=failed&limit=20&offset=0`
   - `POST /admin/matches/biographies/auto-queue/{artistId}/retry` & `/dismiss`
   - `POST /admin/matches/biographies/auto-queue/retry-failed` & `/clear-failed`
   - `GET /admin/matches/images/auto-queue/items.json?status=failed&limit=20&offset=0`
   - `POST /admin/matches/images/auto-queue/{artistId}/retry` & `/dismiss`
   - `POST /admin/matches/images/auto-queue/retry-failed` & `/clear-failed`
   - **状态守卫（取代 revision/快照 token）**：单条 `retry` / `dismiss` 执行 `UPDATE/DELETE ... WHERE artist_id = ? AND status = 'failed'`；影响 0 行时幂等返回 `200 OK` 与该项最新状态，绝不误覆盖 `running` 行，也无需在 `artist_biography_auto_queue` 既有 worker `revision` 之外再叠一套快照令牌。
   - **批量显式 `artistIds[]`**：`retry-failed` 与 `clear-failed` 接收前端当前已见列表的显式 `artistIds[]`（上限 `100`，超限返回 `400`），SQL 同步附带 `AND status = 'failed'` 守卫，避免在管理员查看期间刚新入队失败的记录被「全部忽略」静默误删。
   - **自动补图重试语义**：`artist_image_auto_queue` 的单条与批量重试直接复用既有 `EnqueueArtistImageAutoQueue`；当其返回 `false`（说明艺人已合并、已有自定义头像或不再具备 MusicBrainz 补图资格）时，服务端删除对应 `failed` 行并返回「已无需补图，记录已清除」提示。
2. **核心批量流水线历史与作品海报简化接口**：
   - `GET /admin/matches/runs/{id}/items.json?outcome=failed&limit=20&offset=0`
   - `GET /admin/matches/images/runs/{id}/items.json?outcome=failed&limit=20&offset=0`
   - `GET /admin/matches/biographies/runs/{id}/items.json?outcome=failed&limit=20&offset=0`
   - `GET /admin/ai-review/runs/{id}/items.json?outcome=failed&limit=20&offset=0`
   - `GET /admin/enrichment/runs/{id}/items.json?outcome=failed&limit=20&offset=0`
   - **作品海报接口简化**：`GET /admin/enrichment/posters/failures.json?limit=20&offset=0`（直读当前状态表，消除按 `runId` 竞态）及可选单作品重试 `POST /admin/enrichment/posters/{workId}/retry`（成功后立即删除对应失败行）。
   - **唯一任务入口约定**：补齐简介补全、头像补全、AI 预审最近任务历史（含 `created_at` / `finished_at` / 耗时）以及身份匹配、Bangumi 增强的起止时间与耗时列；明确 **「最近任务 = 历史第一行」**，同一任务在页面上只保留唯一一个「失败 N」按钮触发 `.diag-rail`，消除「最近任务」与「任务记录」双份重复入口。
3. **曲库扫描与 RG 重建**：
   - `GET /admin/scan/jobs/{id}/errors.json?limit=50&offset=0`（常规扫描、历史扫描与 RG 重建共用，直接突破 RG 100 条截断）。
   - 控制台 SSR 渲染默认折叠的最近 10 条扫描历史（或按需 `GET /admin/scan/jobs.json?limit=15&offset=0`）。
4. **前端并发防竞态**：所有诊断读取、加载更多与切换面板请求统一使用 `AbortController` + 递增请求序号（`requestSeq`）；新请求发出时立即 `abort()` 在途请求并丢弃旧序号响应，单条重试后就地将该行置灰为「已重新排队 ✓」且支持连续点击其他行不互踩。

### Decision 3: 最小增量迁移（`101_admin_core_failure_diagnostics.sql`）、双边界脱敏与扫描去重

- **已有表增量列与索引**：
  - `ALTER TABLE artist_match_run_items ADD COLUMN error TEXT NOT NULL DEFAULT '';`
  - `ALTER TABLE enrichment_run_items ADD COLUMN error TEXT NOT NULL DEFAULT '';`
  - `ALTER TABLE enrichment_run_items ADD COLUMN updated_at TEXT NOT NULL DEFAULT '';`
  - 为 `artist_match_run_items`、`enrichment_run_items`、`artist_biography_backfill_items`、`artist_image_backfill_items`、`artist_biography_auto_queue`、`artist_image_auto_queue` 与 `scan_errors` 补充复合查询索引（如 `(run_id, outcome, id)`、`(status, updated_at)`、`(scan_job_id, id)`）。
- **新增两张轻量表（替代旧方案三表）**：
  1. **`ai_review_run_items`**：仅记录 `failed`（不记录 `skipped`），结构含 `(id INTEGER PRIMARY KEY, run_id INTEGER NOT NULL REFERENCES ai_review_runs(id) ON DELETE CASCADE, target_kind TEXT NOT NULL, target_id INTEGER NOT NULL, error TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')), UNIQUE(run_id, target_kind, target_id)) STRICT`。
     - 在 `internal/aireview/runs.go` 中所有非致命错误同步记录 `slog.Warn` 并执行 `ON CONFLICT(run_id,target_kind,target_id) DO UPDATE` upsert；
     - 当 `Resume` 或后续对同一目标重新评估成功时，**删除对应 `(run_id,target_kind,target_id)` 行**；
     - 对外展示的失败计数一律以 `COUNT(items)` 为准，彻底解决 `aireview/runs.go:142-148` 在 Resume 时把 `Failed/Skipped` 归零导致的计数漂移；
     - 读取明细时按 `target_kind` JOIN 对应实体表还原真实名称/标题，避免展示 `t.label` 式的「艺术家 #123」占位文案。
  2. **`work_poster_failures`**：单张当前状态表 `(work_id INTEGER PRIMARY KEY REFERENCES works(id) ON DELETE CASCADE, work_title TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '', failed_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))) STRICT`，**明确不存 `poster_url`**。作品海报下载失败时 `UPSERT`，成功缓存时 `DELETE`；上次补全摘要继续轻量化存内存或 setting，砍掉旧双表与 20 轮启动回收复杂度。
- **写入 + DTO 读取双边界脱敏与 UTF-8 安全截断**：
  - 抽出共享 `sanitizeAndTruncateError(raw string, maxRunes int)`：移除 URL 查询参数中的 `api_key`、`apikey`、`token`、`access_token`、`key`、`secret`、`signature`、`auth` 以及 `Authorization` / `Bearer` 凭据（专门覆盖 `internal/enrichment/manager.go:1097` Last.fm 与 `internal/enrichment/artist_image_sources.go:520` Fanart.tv URL 含 `api_key` 经 Go `*url.Error` 或限流分支透传泄露的真实隐患），再按 `[]rune` 安全截断并附 `…`，替换 `artist_biography_backfill.go` / `artist_image_backfill.go` 按字节 `[:500]` 切分的旧逻辑。
  - **强制双边界执行**：所有错误写库前调用一次，且所有诊断 DTO 在序列化返回前再次调用同一 helper，确保迁移前已写入数据库的存量历史行同样受到脱敏保护。
- **死列修复**：在 `TransitionArtistBiographyBackfillRun`、`TransitionArtistImageBackfillRun` 与 `TransitionArtistRun` 的 `storage_or_runtime_error` / `failed` 路径写入脱敏后的 `error_message`；`enrichment_runtime.go` 连续 5 次失败中止时保留最后一条脱敏错误摘要。
- **常规扫描与 RG 重建去重**：
  - `scanner.go` 的 `recordError` 已在持续写入 `scan_errors`，本次聚焦查询、类型识别与前端展示。
  - 查询扫描状态与历史时通过 `LEFT JOIN release_group_rebuild ON release_group_rebuild.scan_job_id = scan_jobs.id` 区分常规扫描与 RG 重建；定义 **「当前失败文件 = 最近一次已完成常规扫描的 `scan_errors`」**，避免 RG 重建失败文件在常规扫描卡、RG 卡与审核中心重复报警。历史列表默认折叠，仅保留作业级失败与按任务下钻入口（`scan_errors` 历史保留裁剪作为 P2）。

### Decision 4: 审核中心总览（`/admin/review`）精确终态轮询、Ring 3 当页开面板与徽标隔离

- **精确终态轮询（删除最近 5 分钟回退）**：`GET /admin/review/tasks/active.json` 仅接受有界去重的 `tracked=kind:id,...` 参数（单次上限 20 个，严格校验白名单 `kind` 与正整数 `id`），按主键精确查出已脱离活跃态的被追踪实例并放入 `recentFinished` 返回（彻底删除「或最近 5 分钟」回退分支）。前端 `markHubTaskCardDone` 据此区分无错完成、`failed > 0`（`warning`：「已完成 · N 项失败 `[查看]`」）与 `status='failed'`（`danger`：「已失败 `[查看]`」及错误摘要），点击 `[查看]` 直接当页打开 `.diag-rail`。
- **Ring 3 轻量聚合与当页开面板**：
  - `loadReviewHubOpsItems` 仅执行索引级 `COUNT(*)` / `ORDER BY id DESC LIMIT 1` 查询，新增自动补简介/补图失败、最近常规曲库扫描失败（排除 `release_group_rebuild.scan_job_id` 与 RG 重建去重）及核心批量任务最近终态失败；每条提醒**绑定具体 `scan_job_id` 或 `run_id`**（携带白名单 `diagKey`）。
  - 点击每条提醒的主按钮 **`[查看]` 直接在 `/admin/review` 当页打开右栏 `.diag-rail`** 展示所指那次任务/扫描的明细；`[前往]` 作为次要链接保留。全部健康时第三圈彻底隐藏。
- **侧栏徽标语义严格隔离**：侧边栏待审 `nav-badge`（`data-badge-key`）**始终只统计第一圈核心待审数**，绝不混入任何后台队列或扫描失败数；侧栏底部 `#sidebar-scan` 健康行去除「请查看控制台日志」死链，扫描失败时点击打开对应扫描诊断面板。

### Decision 5: 四层诊断 UI、`.issue-strip` + `.diag-rail` 壳层融合与全视口响应策略

遵循 `DESIGN.md`（中性灰平面管理卡片、列表行无分隔线、单一紫色强调色、双主题成对 `tokens.css` 令牌、所有文字 `>= 12px` 即 `var(--fs-xs)`、不使用 kicker 眉标与无限脉冲圆点动画）与 `web-wide-screen-layout`（严禁给 `#app-main` 或 `*-main` 加固定 `max-width`，管理页统一用 `.admin-wrap` 继承 `var(--admin-max)` 对称居中与 `@container app-main` 扩展）：

- **四层信息密度与三档语义色**：
  - **L0 零噪音**：健康态完全不渲染异常条与第三圈。
  - **L1 自适应异常条（`.issue-strip`）**：每页最多 1 条，位于页头下方替换双 `.avatar-auto-queue-banner`；桌面单行 `36–40px`、`--bg-soft` 底、无彩色描边、左侧 `8px` 语义圆点、`tabular-nums`。1 条失败时直接就地展示「谁 + 可读中文原因 + `[重试]` `[详情]` `[⋯ 忽略]`」一步解决；多条失败或进行中+失败混态收拢分组计数与 `[查看并处理]`/`[查看]`；全部进行中无失败时保持单行紫色圆点进度。
  - **L2 右栏诊断面板（`.diag-rail`）**：非模态，复用 `#now-playing` 的右栏几何尺寸（`position: fixed; inset: 0 0 var(--player-h) auto; width: var(--nowplaying-w); z-index: 900; background: var(--surface)`），底边严贴播放栏且 `z-index < 1000`（严禁复用 `z-index: 1500` 带遮罩的模态 `.edit-drawer`）。面板头含标题/计数/关闭，次行含分组筛选、`[全部重试]` 与 `[⋯]` 菜单（「全部忽略（不再提醒，直到下次失败）」，需二次确认），紧接读取时归类的「主要原因汇总」；列表行无分隔线、靠圆角 `--surface-hover` 区分，行内按钮为幽灵样式（仅焦点环用紫色），保证次级字色在 `--surface` 底上双主题对比度 `>= 4.5:1`；底部提供「加载更多」。
  - **L3 原始错误**：行右下角「原始错误 ▸」可折叠展开等宽字体脱敏原文 + `[复制]`；主行只写人话+原因分类，界面文案绝不出现「死列」「落库」「目录监控自动触发」等实现术语或无数据支撑标签。
  - **三档语义色**：`danger` 仅用于作业级中止或配置错误（S1 保护、AI 401、Bangumi 连续 5 次中止、存储只读暂停，旁附修复入口）；`warning` 用于单项失败/重试耗尽/文件读取失败；`muted` 用于进行中/已解决过期项/历史无明细/跳过。
- **壳层互斥、PJAX、Esc 与无障碍**：
  - **与 `#now-playing` 严格互斥**：打开 `.diag-rail` 时自动收起 `#now-playing`；点击 `#player-btn-queue` 或展开 `#now-playing` 时自动关闭 `.diag-rail`。
  - **PJAX 生命周期**：由 `admin.js` 懒挂载 `.diag-rail` 到 `body`；在 `032:pjax-before-swap` 立即关闭面板并 `abort()` 在途请求；在 `DOMContentLoaded` 与 `032:pjax-applied` 检查 `?diag=`，仅匹配白名单正则 `^(auto:(bio|image)|run:(artist|ai|image|bio|enrichment):\d+|scan:\d+|rg|poster)$` 时才自动打开对应诊断面板。
  - **键盘与焦点**：打开时聚焦面板标题；在 `capture` 阶段注册 `Escape` 监听并调用 `stopImmediatePropagation()`（避免与 `shortcuts.js` 全局 Esc 冲突），关闭后把焦点还给原触发按钮；操作反馈与分页更新通过 `aria-live="polite"` 播报并保持焦点连贯；非模态面板不锁焦点。
- **全视口响应式策略**（面板定宽后，不再需要旧版逐视口 4 列表格列宽细则）：
  - **`≥1600px`（`1920px`、`2560px`、`3840px` 宽屏）**：面板打开时通过 `body.admin-workspace.diag-open { --content-right: var(--nowplaying-w); }` 复用意图一致的 `margin-right` 过渡将 `#app-main` 平滑推开，杜绝 `1920px` 下遮挡右对齐页头按钮与行内操作；在 `2560px`/`3840px` 下 `.admin-wrap`（`2040px`）对称居中，`.diag-rail`（`420px`）自然落在右侧空间不遮挡核心工作流；`.issue-strip` 在宽屏受 `.admin-wrap` 约束保持紧凑视距，`/admin/review` 第三圈运维提醒继续按 `@container app-main` 扩展为 2–3 列卡片网格。
  - **`901px–1599px`（含 `1280px` 常规桌面）**：面板不挤压主体宽度，改为右侧覆盖层悬浮（`box-shadow: var(--shadow-drawer)`、`bottom: var(--player-h)`、`z-index: 900`）；`.issue-strip` 单行排布并优雅省略长原因。
  - **`≤900px`（含 `375px` 移动端）**：`.diag-rail` 退化为播放栏上方的**底部弹出面板**（`inset: auto 0 var(--player-h) 0; max-height: calc(100dvh - var(--player-h) - 56px)`，顶部圆角，内容多时内部滚动，避免 1 条失败即全屏盖住视口）；`.issue-strip` 最多折 2 行，操作收拢为 `[处理]`；长文件路径 `overflow-wrap: anywhere`，保证 `scrollWidth <= innerWidth`。
- **原型先行门禁**：先交付嵌入真实壳层（248/268px 侧栏、86/92px 播放栏、可用队列按钮打开的 `#now-playing`、移动端 60px 底部导航）的自包含可交互原型 `prototypes/admin-failure-diagnostics.html`，覆盖 4 页面、全部状态切换、互斥演示与 `1280px`/`1920px`/`2560px`/`375px` 深浅双主题验收，待确认后再推进代码实现。

## Risks / Trade-offs

- **[Risk] 与 `#now-playing` 共用右栏位置导致双面板叠加遮挡** → **Mitigation**: 在壳层与 `admin.js` 中建立双向互斥协调：打开 `.diag-rail` 时强制折叠 `#now-playing`，点击 `#player-btn-queue` 或打开 `#now-playing` 时强制关闭 `.diag-rail`；共用 `--nowplaying-w` 与 `bottom: var(--player-h)` 且保持 `z-index: 900 < 1000` 不盖住播放栏。
- **[Risk] PJAX 导航切换管理页后，挂载于 `body` 的 `.diag-rail` 残留上一页诊断内容或在途请求回写** → **Mitigation**: 监听 `032:pjax-before-swap` 立即关闭面板并 `abort()` 在途请求；在 `032:pjax-applied` 仅按严格白名单正则 `^(auto:(bio|image)|run:(artist|ai|image|bio|enrichment):\d+|scan:\d+|rg|poster)$` 重新打开，杜绝跨页污染与参数注入。
- **[Risk] 面板内按 `Esc` 与 `shortcuts.js` 全局 Esc（关闭歌词浮层/播放面板）冲突** → **Mitigation**: 参照 `np-more-menu` 模式在 `capture` 阶段注册 `Escape` 监听并调用 `stopImmediatePropagation()`，仅关闭 `.diag-rail` 并把焦点归还给原触发按钮。
- **[Risk] `watchArtistTasks` / 审核中心 5s–15s 轮询重绘 DOM 导致打开中的 `.diag-rail` 列表跳动或表单状态丢失** → **Mitigation**: 轮询严格只更新异常条文本与计数；若 `.diag-rail` 当前已打开，**禁止重绘已渲染列表**，仅在面板顶栏显示轻量提示「有 N 项新失败 · 刷新」，由管理员主动点击刷新；单条重试/忽略成功后原地更新对应行状态并同步扣减计数。
- **[Risk] 迁移 101 之前的历史批量任务主表 `failed > 0` 但无单条明细行** → **Mitigation**: 接口显式返回 `detailAvailable: false`，任务列表直接渲染不可点击的中性文本「失败 N（早于诊断升级，未记录明细）」，避免点击后打开空面板。
- **[Risk] 存量错误行或第三方源 URL 含 `api_key` 泄露以及大规模扫描失败性能开销** → **Mitigation**: 写入与 DTO 输出双边界执行统一脱敏 helper；明细接口强制服务端 `offset` 分页（`limit <= 100`）走复合索引并按需请求；常规扫描与 RG 重建通过 `LEFT JOIN release_group_rebuild` 去重。

## Migration Plan

1. **阶段 0（真实壳层原型评审）**：交付嵌入真实壳层的 `prototypes/admin-failure-diagnostics.html` 并在 `1280px`/`1920px`/`2560px`/`375px` 与深浅双主题完成验收确认。
2. **阶段 1（无损迁移）**：上线 `101_admin_core_failure_diagnostics.sql`（新增默认空字符串列 + 新建 `ai_review_run_items` 与 `work_poster_failures` 两张轻表 + 复合索引），兼容所有存量 SQLite 数据库与备份 schema 校验。
3. **阶段 2（后端存储、引擎与 API）**：落地双边界脱敏与 rune 安全截断、自动队列读取过期过滤与状态守卫/显式 IDs 端点、批量流水线留痕与死列修复、海报单表接口、常规扫描与 RG 重建去重分页接口、审核中心 `tracked` 精确终态与 Ring 3 轻量绑定查询，并补齐 Go 单元测试。
4. **阶段 3（壳层、共享诊断组件与页面接入）**：落地 `shell.css`/`pages.css`/`admin.js` 的 `.issue-strip` 与 `.diag-rail`（含互斥、PJAX、Esc、宽屏推开与中屏覆盖/移动底部弹出），接入 4 个核心管理页并验证静态 CSS 令牌与宽屏护栏。
5. **阶段 4（全链路 E2E 与回归）**：运行全量 Go 单测与 Playwright E2E（覆盖 `1280px`/`1920px`/`2560px`/`3840px`/`375px`、深浅主题、互斥、无溢出与 XSS 转义）。
6. **回滚策略**：新增表与 `DEFAULT ''` 列向下兼容旧读取逻辑；如需回滚代码，直接恢复前版本二进制即可，无破坏性表结构变更。
