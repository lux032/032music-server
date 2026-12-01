# Proposal

## Why

管理端的核心审核、补全与曲库扫描链路普遍存在「幽灵失败数」问题：页面横幅、任务卡片或扫描状态仅显示「1 项重试失败」「失败 N」等裸计数，甚至给出「可在详情页手动刷新」「请查看控制台日志」等死路提示，却无法在 Web 面板看到具体是哪个艺人/专辑/曲目/作品/文件失败、原因是什么、当前是否仍未解决，也无法顺手重试或忽略过期记录。其中相当一部分失败明细早已持久化在 SQLite 中却未透出到界面（例如 `artist_biography_auto_queue`、`artist_image_auto_queue`、`artist_biography_backfill_items`、`artist_image_backfill_items`，以及 `scanner.go` 早已持续写入的 `scan_errors`）；另一些关键链路（`artist_match_run_items`、`enrichment_run_items`、`ai_review_runs`、作品海报补全）则缺少单条错误留痕、存在死列与模板漏报，或将 RG 重建与常规扫描混为一谈，导致管理员无法仅靠 Web 面板完成故障定位与闭环处理。

## What Changes

本变更聚焦第一期核心主战场（**审核与补全工作台 + 曲库扫描 + 审核中心异常汇总**），建立管理端克制、安静且统一的 **四层失败诊断层级** 与 **三档语义色** 规范，并在正式编写业务代码前先交付嵌入真实壳层的可交互静态 HTML 原型供视觉与交互评审：

- **四层诊断层级与三档语义色（替代堆叠双横幅与卡片/表格行原地展开）**
  - **L0 零噪音**：全部队列与扫描健康时完全不渲染异常条与审核中心第三圈提醒。
  - **L1 每页单条自适应异常条（`.issue-strip`）**：位于页头下方，替换现有两条堆叠横幅；仅 1 条失败时直接就地展示失败对象、可读中文原因及「重试 / 详情 / 忽略」操作，一步闭环无需打开抽屉；多条失败或「进行中 + 失败」混态时自动收拢计数并提供查看入口。
  - **L2 共用右栏的非模态诊断面板（`.diag-rail`）**：与右侧 `#now-playing` 播放面板共用位置且严格互斥（宽屏推开主内容、常规桌面覆盖悬浮、移动端退化为播放栏上方底部弹出面板），默认全部收起，按需拉取分页明细，统一承载自动队列、批量任务历史下钻、作品海报、常规扫描与 RG 重建诊断。
  - **L3 折叠原始错误原文与复制**：主行只写可读中文原因与归类，脱敏后的原始等宽报错收纳于可折叠区并支持一键复制。
  - **三档语义色**：`danger` 仅用于作业级中止或配置错误（如扫描 S1 挂载保护中止、AI 401、Bangumi 连续 5 次中止、存储只读暂停，旁附修复入口）；`warning` 用于单项失败、重试耗尽、文件读取失败；`muted` 用于进行中、已解决过期项、迁移前无明细历史与跳过。
- **新确认艺人自动补全队列透明化与闭环操作（自动补简介 & 自动补图）**
  - 为 `artist_biography_auto_queue` 与 `artist_image_auto_queue` 暴露受保护的失败明细查询接口（读取时通过 JOIN 自动过滤并顺手清理已合并、已有简介或已有头像的过期失败行），以及基于状态守卫与批量显式 `artistIds[]`（上限 100）的「单条重试」「全部重试」「单条忽略」「全部忽略」写操作接口。
  - 修复 `artist_image_auto_queue` 失败项在前端完全不可见的缺陷，明确自动补图单条重试直接复用 `Enqueue`（若返回 `false` 说明已无需补图，自动删除该失败行并提示）。
  - 升级 `/admin/matches` 顶部队列提示为单条自适应 `.issue-strip`，支持 1 条失败就地闭环、多条失败打开 `.diag-rail` 处理。
- **核心批量补全与审核流水线的单条失败留痕、脱敏与历史下钻（`/admin/matches` & `/admin/enrichment`）**
  - 为 `artist_match_run_items` 补充 `error` 字段、为 `enrichment_run_items` 补充 `error` 与 `updated_at` 字段；为 `ai_review_runs` 新建持久化表 `ai_review_run_items`（仅记录 `failed`、带 `UNIQUE(run_id,target_kind,target_id)` 约束，重评成功后删除对应行、展示计数以 `COUNT(items)` 为准以解决 Resume 清零漂移，读取时按 `target_kind` JOIN 还原实体真实标题）。
  - 将作品海报补全失败清单简化持久化为单张当前状态表 `work_poster_failures(work_id PK, work_title, error, failed_at)`（不存 `poster_url`，失败时 upsert、成功时 delete），替代纯内存态且避免双表与轮次回收复杂度。
  - 修复 `artist_biography_backfill_runs`、`artist_image_backfill_runs` 与 durable `artist_match_runs` 三个任务主表 `error_message` 死列未写入问题、修复 `LastAIRun` 模板漏渲染 `.Failed` 与 `.Skipped`、替换按字节截断导致中文 UTF-8 乱码的旧逻辑，并在错误写入与 DTO 读取双边界强制执行敏感凭据脱敏（覆盖 Last.fm / Fanart 查询串 `api_key` 泄露隐患与历史存量行）。
  - 为简介补全、头像补全、AI 预审补齐最近任务历史列表，并为全部 5 类批量流水线补齐起止时间/耗时元数据；确立「最近任务 = 历史第一行」，每个任务只保留唯一「失败 N」下钻入口并在 `.diag-rail` 标注每行当前状态（已补全项标为「✓ 现已补全」并置灰），迁移前无明细的历史任务显示不可点击的纯文本提示。
- **曲库扫描失败明细读取、类型去重与扫描历史（`/admin` 控制台）**
  - `scan_errors` 在 `scanner.go` 中早已持续写入，本次核心补齐按 `scan_job_id` 的受保护分页读取、通过 `LEFT JOIN release_group_rebuild ON scan_job_id` 区分常规扫描与 RG 重建并去重（防止同一批失败在扫描卡、RG 卡与审核中心重复报警），并明确「当前失败文件 = 最近一次已完成常规扫描的 `scan_errors`」。
  - 在控制台扫描卡片直接以 `danger` 语义渲染作业级 `scan_jobs.error_message`，将常规扫描失败文件与 RG 重建失败文件（突破 100 条静默截断，支持总数提示与「加载更多」）统一接入 `.diag-rail`，补齐默认折叠的最近扫描历史列表与起止时间/耗时，彻底消除侧边栏「请查看控制台日志」死链。
- **审核中心总览（`/admin/review`）异常闭环升级**
  - 第三圈「曲库整理与运维提醒」以轻量索引查询纳入自动队列失败、最近常规曲库扫描失败（与 RG 重建去重）及核心批量任务终态失败，每条提醒绑定具体 `scan_job_id` / `run_id`，点击主操作「查看」直接在审核中心当页打开 `.diag-rail`（「前往」作为次要链接）；无异常时彻底隐藏第三圈。明确侧边栏待审 `nav-badge` 仍只代表核心待审数，不混入失败数。
  - 顶部「进行中的批量任务」通过有界去重的 `tracked=kind:id,...` 精确查询终态，任务以 `status='failed'`（`danger`）或 `failed > 0`（`warning`）结束时就地保留结果提示与打开 `.diag-rail` 的入口。
- **原型先行门禁**
  - 在修改任何 Go/JS/CSS 业务代码前，先产出嵌入 032 真实壳层（侧栏、底栏播放条、可互斥的 `#now-playing` 与移动端底部导航）的可交互原型 `prototypes/admin-failure-diagnostics.html`，经多视口与深浅双主题评审确认后再推进实现。

## Capabilities

### New Capabilities

- `admin-task-failure-diagnostics`: 定义管理端核心后台异步队列（自动补简介、自动补图）与批量流水线（身份匹配、AI 预审、头像补全、简介补全、Bangumi 增强、作品海报当前缺失状态）的单条失败持久化、双边界脱敏与过期过滤、唯一入口任务历史下钻、四层诊断交互（`.issue-strip` + 与 `#now-playing` 互斥的 `.diag-rail`）及全视口响应与无障碍规范。

### Modified Capabilities

- `library-scanner-pipeline`: 扩展曲库扫描控制台可见性，补齐既有 `scan_errors` 的分页读取与前端 `.diag-rail` 展示、常规扫描与 RG 重建类型区分去重、作业级 `error_message` 渲染、默认折叠扫描历史与侧边栏死链消除，并要求 RG 身份重建失败清单显式展示总数且支持分页加载至尾页。
- `review-center-hub`: 升级审核中心轮询为基于有界去重 `tracked=kind:id,...` 的精确终态查询，扩展第三圈轻量运维提醒绑定具体 `scan_job_id`/`run_id`（与 RG 重建去重）且支持当页直接打开 `.diag-rail`，并保持侧栏待审 `nav-badge` 仅计待审数不混入失败数。

## Impact

- **数据库与迁移**：新增迁移 `internal/storage/migrations/101_admin_core_failure_diagnostics.sql`（为 `artist_match_run_items` 补 `error`、为 `enrichment_run_items` 补 `error`/`updated_at`；新建仅记 `failed` 且带 `UNIQUE(run_id,target_kind,target_id)` 的 `ai_review_run_items` 与单张当前状态表 `work_poster_failures`；补充失败明细查询索引）。
- **存储与后台引擎**：`internal/storage/`（`artist_biography_auto_queue.go`, `artist_image_auto_queue.go`, `artist_biography_backfill.go`, `artist_image_backfill.go`, `artist_durable_runs.go`, `enrichment_durable.go`, `ai_review.go`, `library.go`, `release_group_rebuild.go`, `review_hub.go`）、`internal/enrichment/`（`artist_biography_auto_queue.go`, `artist_image_auto_queue.go`, `artist_biography_backfill.go`, `artist_image_backfill.go`, `artist_runtime.go`, `enrichment_runtime.go`, `work_poster.go`, `manager.go`, `artist_image_sources.go`）、`internal/aireview/`（`runs.go`）。
- **HTTP API、模板与静态资源**：`internal/http/`（`artist_biography_backfill.go`, `artist_image_backfill.go`, `artist_runs.go`, `enrichment.go`, `enrichment_runs.go`, `ai_review.go`, `library.go`, `review_hub.go`, `app.go`）、`internal/http/templates/`（`match-review.html`, `enrichment-jobs.html`, `work-review.html`, `dashboard.html`, `review-center.html`, `_admin_tabs.html`, `_layout.html`）、`internal/http/assets/`（`shell.css`, `pages.css`, `admin.js`）、以及真实壳层评审原型 `prototypes/admin-failure-diagnostics.html`。
- **范围边界**：本变更明确仅覆盖第一期核心主战场（审核/补全工作台、曲库扫描与审核中心）；Last.fm / ListenBrainz 同步队列、发现/获取、声学/AI 打标/响度/歌词/备份/每日推荐以及 `scan_errors` 历史保留裁剪与批量勾选补救归入后续阶段，不与本变更耦合。
