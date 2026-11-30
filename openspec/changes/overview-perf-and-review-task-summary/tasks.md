# Tasks

## 1. 数据库索引与存储层总览查询优化（L1）

- [x] 1.1 新增迁移 `internal/storage/migrations/100_overview_perf_indexes.sql`，为 `audio_files(id) WHERE status='missing'` 与 `artist_alias_candidates(status, id)` 创建索引，并在 `internal/storage` 测试中通过迁移回放与 `EXPLAIN QUERY PLAN` 验证两条计数查询命中新索引无全表扫描
- [x] 1.2 集合化重构 `internal/storage/artist_identity_conflict.go` 的 `findDeterministicArtistConflicts` 与 `CountConvergeableArtistConflicts`，先以已有 MusicBrainz 档案集合收窄冲突交集并批量加载合并链、豁免集与历史回退对以消除全库标签扫描和循环 N+1；补充存储层单元测试验证新逻辑与 `ConvergeDeterministicArtistConflicts` 边界语义一致且 `go test ./internal/storage/... -run 'Conflict|ReviewHub'` 通过
- [x] 1.3 在 `internal/storage/discovery_queries.go` 新增轻量计数查询 `DiscoveryReviewCounts(ctx)` 并在 `internal/storage/review_hub.go` 的 `ReviewHubSummary` 中替换 `ListDiscovery(..., 1, 0)`；补充单元测试构造推荐/忽略/可能已有/已拒绝/待确认/已确认工作映射数据，验证 `DiscoveryReviewCounts` 与 `ListDiscovery` 的 `Mapping` / `Possible` 计数严格一致
- [x] 1.4 在 `internal/storage/audio_analysis.go`、`internal/storage/ai_tagging.go` 与 `internal/storage/loudness.go` 分别实现从失败表驱动的轻量失败计数查询（`AudioAnalysisFailureCounts`、`AITaggingFailureCounts`、`AudioLoudnessFailureCounts`），并在 `internal/storage/lyrics_translation.go` 新增 `CountLyricsTranslations`；补充存储层单元测试验证失败计数与完整统计口径一致及 `EXPLAIN QUERY PLAN` 由失败表驱动
- [x] 1.5 优化 `internal/storage/store.go` 的 `Statistics(ctx)`，以 `idx_audio_files_available_track` 集合连接替代逐歌手 3 层嵌套 `artistVisibleSQL`，并运行 `go test ./internal/storage/... -run 'Statistics|Visibility|QueryPlans'` 验证缺失文件隐藏与收藏统计结果完全一致且查询计划不再逐歌手全表扫描

## 2. 后台管线非阻塞缓存与控制台统计轻量缓存（L2-A）

- [x] 2.1 为 `internal/analysis/service.go`、`internal/tagging/service.go` 与 `internal/loudness/service.go` 升级 `statsCache`：实现非阻塞 Stale-While-Revalidate 单飞异步刷新、空闲态长 TTL（45s）/运行中短 TTL（5s）、`MarkStatsDirty()` 脏标记与生命周期安全退出，并暴露轻量 `FailureSummary(ctx)`；在三个包各自补充并发与过期非阻塞单元测试并通过 `go test -race ./internal/analysis/... ./internal/tagging/... ./internal/loudness/...`
- [x] 2.2 在 `internal/http` 层为 `Statistics(ctx)` 引入 singleflight 短缓存（扫描中 2s、空闲 15s），接入 `handleDashboard`、`handleAdminStatus` 与 `handleStatus`，并在扫描完成、缺失文件清理、曲库/收藏/合并/拆分/专辑规则等写路径调用失效函数；更新 `dashboardLyricsTranslationSummary` 使用 `CountLyricsTranslations`，补充 HTTP 单元测试验证缓存命中与写后立即可见最新统计

## 3. 待审总览批量任务汇总后端接口与性能优化

- [x] 3.1 在 `internal/http/review_hub.go` 将 `loadReviewHubOpsItems` 改为调用三大后台服务的轻量 `FailureSummary(ctx)`；为 `handleArtistImageCandidatePreview` 增加 `cachedOnly=1` 非阻塞本地缓存模式，并在待审总览头像预览链接上启用，补充单元测试验证缓存未命中时不发起公网下载且告警计数准确
- [x] 3.2 为 `internal/http/enrichment_runs.go`（`pause`/`resume`）、`internal/http/enrichment.go`（`cancel`）与 `internal/http/artist_aliases.go`（`pause`/`resume`）补齐 `safeAdminReturnTo(r.FormValue("returnTo"), ...)` 支持，补充 HTTP 单元测试验证携带 `returnTo=/admin/review` 正确回跳并拒绝外部恶意重定向
- [x] 3.3 在 `internal/http/review_hub.go` 与 `internal/http/app.go` 聚合 8 类审核与补全批量任务及 2 类新艺人自动队列快照，注入 `handleReviewHub` 首帧数据并暴露 `GET /admin/review/tasks/active.json`（管理员鉴权、`Cache-Control: no-store`、日志降噪白名单）；补充 HTTP 单元测试覆盖未登录 401、多任务并行活跃、仅暂停与全空闲响应结构

## 4. 待审总览批量任务汇总 UI 与前端轮询治理

- [x] 4.1 重构 `internal/http/templates/review-center.html` 与 `internal/http/assets/pages.css`：在快捷减负区上方新增「进行中的批量任务」汇总面板（全空闲自动隐藏，统一收编作品/艺人 AI 预审卡片、进度条、分项计数、当前对象、限流倒计时、原地暂停/继续/停止按钮、工作台直达链接及底部自动队列轻量条），保持 `#app-main` 无固定 `max-width`，利用 `.admin-wrap` 与 `@container app-main` 实现 1280px 单列、1920px/2560px/3840px 多任务 2 列网格及 ≤900px 单列布局且仅使用 `tokens.css` 合法令牌；运行 `go test ./internal/http/... -run 'ReviewHub|Assets|Layout|Tokens'` 验证模板渲染与静态 CSS 护栏
- [x] 4.2 在 `internal/http/assets/admin.js` 实现 `/admin/review` 单一聚合轮询控制器（`[data-review-hub-tasks]`，自适应间隔：运行中 2.5s / 仅暂停 15s / 全空闲 30s 静默探测 / 隐藏停轮询，纯 `textContent`/安全 DOM 更新，支持联网搜图队列 JSON 停止、任务结束后就地提示“刷新统计”以及空闲页新任务自动浮现），并同步修复控制台 `/admin` 在 PJAX 切入后不立刻重打 4 个 status 接口及空闲时 `/admin/status` 降频至 20s；补充前端行为或 HTTP 回归测试验证无旧式多路轮询标记残留

## 5. 全链路集成、性能基准与多视口布局回归验证

- [x] 5.1 运行 Go 全量相关单元测试与竞态检测（`go test -race ./internal/storage/... ./internal/analysis/... ./internal/tagging/... ./internal/loudness/... ./internal/http/...`），并校验 `PendingCoreReviewCounts` 在批处理操作后无缓存延迟、实时反映角标变更
- [x] 5.2 运行静态 CSS 护栏与 Playwright 端到端回归测试，覆盖 `/admin/review`（多活跃任务、任务结束就地提示、全空闲隐藏与核心清零零状态）与 `/admin` 控制台在 `1280px`、`1920px`、`2560px`、`3840px` 宽屏及 `375px` 移动端下的深浅双主题表现，验证无右侧大片留白、无横向溢出、切页无并发 4 路状态请求风暴且空闲轮询频率符合预期

## Workflow follow-up

- 实施完成并通过全部验证后，使用 `/openspec-verify-change` 校验规格一致性，再归档 `overview-perf-and-review-task-summary` 并同步主 specs。
