# Tasks

## 1. 真实壳层交互原型先行评审（代码实现前置门禁）

- [x] 1.1 构建嵌入 032 真实壳层（248/268px 左侧栏、86/92px 底部播放栏、可用队列按钮开关的 `#now-playing` 右侧面板、移动端 60px 底部导航）的单文件可交互原型 `prototypes/admin-failure-diagnostics.html`，严格遵守 `DESIGN.md`、`tokens.css` 双主题令牌、四层诊断层级（L0 零噪音、L1 每页单条 `.issue-strip`、L2 与 `#now-playing` 互斥的 `.diag-rail`/移动端底部弹出面板、L3 折叠原始错误与复制）与三档语义色且默认全部收起；完整演示 4 大核心页面与状态：① `/admin/matches`（1 条失败默认就地处理 / 3 条失败 / 进行中+失败 / 全部健康 4 态切换、任务页「最近任务 = 历史第一行」唯一入口与迁移前无明细不可点击行）；② `/admin/enrichment`（作品海报当前缺失 3 部与增强记录表下钻）；③ `/admin` 控制台（单文件失败 / S1 挂载保护中止 / 新扫描已成功 3 态切换、RG 重建 135 条真实唯一路径加载至尾页、默认折叠扫描历史）；④ `/admin/review`（Ring 3 点击「查看」当页打开 `.diag-rail`、任务卡带失败/中止收尾态、模拟全部健康隐藏第三圈）；在 `1280px`（覆盖）、`1920px`（推开）、`2560px` 与 `375px` 及深浅双主题验证零横向溢出与对比度 ≥4.5:1，待用户确认后再进入第 2 节及后续代码实施。

## 2. 数据库迁移、双边界脱敏与自动队列状态守卫闭环

- [x] 2.1 新增迁移 `internal/storage/migrations/101_admin_core_failure_diagnostics.sql`：为 `artist_match_run_items` 增补 `error` 列、为 `enrichment_run_items` 增补 `error` 与 `updated_at` 列、新建仅记 `failed` 且带 `UNIQUE(run_id,target_kind,target_id)` 的 `ai_review_run_items` 表、新建单张当前状态表 `work_poster_failures(work_id PK, work_title, error, failed_at)`（不存 `poster_url`）及失败明细查询复合索引；补充迁移与备份 schema 校验测试并运行 `go test ./internal/storage -run "TestMigration|TestBackup"` 验证通过。
- [x] 2.2 抽出共享的写入 + DTO 读取双边界凭据脱敏与 UTF-8 rune 安全截断 helper（重点覆盖 Last.fm `manager.go:1097` 与 Fanart `artist_image_sources.go:520` URL 查询串 `api_key` 泄露隐患及历史存量行），替换 `artist_biography_backfill.go`、`artist_image_backfill.go` 中按字节 `[:500]` 截断的旧逻辑，补充含多字节中文、URL `api_key` 与限流透传错误的单元测试并运行 `go test ./internal/storage ./internal/enrichment -run "Truncat|Redact|Sanitize|Backfill"` 验证通过。
- [x] 2.3 为 `artist_biography_auto_queue` 与 `artist_image_auto_queue` 实现存储层失败明细 `offset` 分页查询（`limit <= 100`，含角色判断区分歌手/幕后链接、读取时归类主要原因、读取时通过 JOIN 过滤并顺手删除已合并/已有简介/已有头像的过期失败行）、基于 `WHERE artist_id=? AND status='failed'` 状态守卫的单条重试/忽略、基于显式 `artistIds[]`（上限 100）的批量重试/忽略，以及自动补图重试直接复用 `Enqueue`（返回 `false` 时删除失败行并提示已无需补图）；补充存储与引擎单测并运行 `go test ./internal/storage ./internal/enrichment -run "AutoQueue"` 验证通过。
- [x] 2.4 新增自动补简介与自动补图队列的 HTTP 明细查询（`GET .../auto-queue/items.json`，带 `Cache-Control: no-store` 与读取侧二次脱敏）与写操作端点（单条状态守卫幂等返回最新状态，批量显式 `artistIds[]` 上限 100，强制校验管理员会话与 CSRF），补充鉴权/CSRF/状态守卫幂等/超限参数单测并运行 `go test ./internal/http -run "AutoQueue"` 验证通过。

## 3. 核心批量任务错误落库、AI 计数一致与海报单表接口

- [x] 3.1 修复 `artist_biography_backfill_runs`、`artist_image_backfill_runs` 与 durable `artist_match_runs` 三个任务主表 `error_message` 死列未写入问题，并在 `enrichment_runtime.go` 连续 5 次失败中止时保留最后一条脱敏真实错误摘要；将单条脱敏错误持久化写入 `artist_match_run_items.error` 与 `enrichment_run_items.error`/`updated_at`；运行 `go test ./internal/storage ./internal/enrichment -run "Durable|ArtistRun|Enrichment|Backfill"` 验证通过。
- [x] 3.2 修复 `internal/aireview/runs.go` 非致命错误静默吞错及 Resume 计数清零漂移问题：同步记录 `slog.Warn` 并以 `UNIQUE(run_id,target_kind,target_id)` 仅写入 `failed` 项至 `ai_review_run_items`，重评成功后删除对应行，对外失败计数以 `COUNT(items)` 为准，读取明细时按 `target_kind` JOIN 还原实体真实标题；补充存储与 Resume 一致性单测并运行 `go test ./internal/aireview ./internal/storage -run "AIReview"` 验证通过。
- [x] 3.3 将作品海报补全（`internal/enrichment/work_poster.go`）失败清单简化持久化至单张当前状态表 `work_poster_failures(work_id PK, work_title, error, failed_at)`（不存 `poster_url`；失败 upsert、缓存成功或作品删除时 delete），补充跨重启留痕与成功后自动清理单测并运行 `go test ./internal/enrichment ./internal/storage -run "Poster"` 验证通过。
- [x] 3.4 为全部 5 类批量流水线（身份匹配、头像补全、简介补全、AI 预审、Bangumi 增强）补齐最近任务历史查询（含 `created_at`/`finished_at`/耗时与 `detailAvailable` 标记）与统一诊断 DTO 契约（含 `detailAvailable`、`reasonKind`、`status` 含 `resolved`、`runFailedCount`/`recordedTotal`、主要原因归类汇总、DTO 二次脱敏及 `offset` 分页 `limit <= 100`）的失败明细端点（`GET .../runs/{id}/items.json`），并新增简化后的 `GET /admin/enrichment/posters/failures.json`（及可选单作品重试）；补充鉴权、分页、无明细标记、已解决项标注与实体 URL 路由单测并运行 `go test ./internal/http -run "RunItems|PosterFailures|History"` 验证通过。

## 4. 曲库扫描失败明细读取、类型去重与 RG 重建分页

- [x] 4.1 基于 `scanner.go` 已持续写入的 `scan_errors`，在 `internal/storage/library.go` 与 `internal/storage/release_group_rebuild.go` 补齐按 `scan_job_id` 的 `offset` 分页读取（`limit <= 100`，返回总数、中文错误分类与读取脱敏）、经 `LEFT JOIN release_group_rebuild ON scan_job_id` 区分常规扫描与 RG 重建并去重（明确当前失败文件 = 最近一次已完成常规扫描的 `scan_errors`）及最近 `scan_jobs` 历史列表查询；补充 `GET /admin/scan/jobs/{id}/errors.json` 端点并确保 `/admin/status` 与控制台 SSR 口径一致；运行 `go test ./internal/storage ./internal/http -run "Scan|ReleaseGroup"` 验证通过。
- [x] 4.2 升级 `dashboard.html`、`_layout.html` 与 `admin.js` 的控制台扫描卡片、侧边栏健康行 `#sidebar-scan` 及 RG 重建卡片：作业级 `error_message` 以 `danger` 语义直接展示在卡片并附建议、彻底消除侧边栏「请查看控制台日志」死链、常规扫描失败文件与 RG 重建失败文件（突破 100 条截断，显式展示总数并在面板内「加载更多」）均打开右栏 `.diag-rail`，最近扫描历史默认折叠；运行 `go test ./internal/http -run "Dashboard|Scan|IdentityRebuild"` 验证通过。

## 5. 共享 `.issue-strip` / `.diag-rail` 组件、工作台接入与审核中心汇聚

- [x] 5.1 在 `internal/http/assets/shell.css`、`pages.css` 与 `admin.js` 实现共享诊断组件 `.issue-strip` 与 `.diag-rail`：严格复用 `tokens.css` 令牌、三档语义色、列表行无分隔线、文字 `>= 12px`、双主题对比度 `>= 4.5:1`、纯 `textContent` 防 XSS；实现与 `#now-playing` 严格互斥、底边贴合 `bottom: var(--player-h)` 且 `z-index < 1000`；实现 `≥1600px` 通过 `body.admin-workspace.diag-open { --content-right: var(--nowplaying-w) }` 推开主内容、`901–1599px` 右侧覆盖层（`--shadow-drawer`）与 `≤900px` 底部弹出面板；JS 懒挂载到 `body`，在 `032:pjax-before-swap` 关闭并中止请求、`032:pjax-applied` 仅按白名单正则 `^(auto:(bio|image)|run:(artist|ai|image|bio|enrichment):\d+|scan:\d+|rg|poster)$` 重新打开；所有请求使用 `AbortController` + 请求序号防并发竞态；Esc 在 `capture` 阶段 `stopImmediatePropagation` 关闭并回焦触发按钮，`aria-live="polite"` 播报操作结果；运行静态 CSS 令牌与宽屏护栏单测 `go test ./internal/http -run "Assets|CSS|Tokens|Wide"` 验证通过。
- [x] 5.2 将 `.issue-strip` 与 `.diag-rail` 接入 `match-review.html`、`work-review.html`、`enrichment-jobs.html` 与 `_admin_tabs.html`：以单条自适应 `.issue-strip` 替换旧双 `.avatar-auto-queue-banner`（1 条失败就地处理、多条/混态打开 `.diag-rail`，轮询期间不重绘已打开列表而提示「有 N 项新失败 · 刷新」）；修复 `LastAIRun` 漏渲染 `.Failed`/`.Skipped`；补齐简介/头像/AI 预审历史并严格遵循「最近任务 = 历史第一行」（每任务唯一「失败 N」入口，迁移前无明细显示不可点击纯文本）；作品海报卡展示当前缺失作品数并接入 `.diag-rail`；运行 `go test ./internal/http -run "Matches|WorkReview|Enrichment|AIReview"` 验证通过。
- [x] 5.3 升级 `internal/http/review_hub.go`、`review-center.html` 与 `admin.js`：`GET /admin/review/tasks/active.json` 仅采用有界去重 `tracked=kind:id,...` 精确查询终态（删除最近 5 分钟回退），顶部任务卡按 `warning`/`danger` 展示失败收尾态并支持当页打开 `.diag-rail`；Ring 3 轻量提醒绑定具体 `scan_job_id`/`run_id` 且与 RG 重建去重，主按钮「查看」直接在 `/admin/review` 当页打开 `.diag-rail`（「前往」为次要链接），无异常彻底隐藏第三圈，且侧栏待审 `nav-badge` 保持仅计核心待审数不混入失败数；运行 `go test ./internal/http -run "ReviewHub"` 验证通过。

## 6. 全链路集成与多视口回归验证

- [x] 6.1 新增 Playwright E2E 回归测试覆盖核心诊断闭环（1 条失败就地重试、多条失败打开 `.diag-rail` 与 `#now-playing` 互斥、Esc 关闭回焦、PJAX 切页清理与白名单深链、过期失败自动消失、迁移前无明细不可点击、RG 135 条加载更多至尾页、审核中心 Ring 3 当页开面板、HTML 特殊字符转义防 XSS），并在 `1280px`（覆盖）、`1920px`（推开）、`2560px`/`3840px`（2K/4K 宽屏）与 `375px`（移动端底部弹出面板）多视口及深浅双主题校验无右侧大片留白、无横向溢出（`scrollWidth <= innerWidth`）与对比度合规。
- [x] 6.2 运行全量 Go 测试与前端静态/Playwright 回归套件（`go test ./...` 与相关 Playwright spec），确认零回归且全部规格场景验收通过。

## Workflow follow-up

- 在用户完成第 1 节真实壳层原型评审并根据反馈微调后，正式执行第 2–6 节代码实现与验证。
- 所有任务完成后执行 `/openspec-verify-change` 验证实现与规格一致性，随后归档 `admin-core-failure-diagnostics`。
