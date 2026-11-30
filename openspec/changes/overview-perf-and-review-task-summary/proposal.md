# Proposal

## Why

管理员打开「待审总览（`/admin/review`）」与「控制台总览（`/admin`）」时响应偏慢：两个页面串行执行了多项全库扫描与 N+1 统计查询，并在缓存短暂过期（3–5 秒）时同步阻塞于全库 `source_stamp` / 声学 / 响度统计，前端 PJAX 切页还会立刻重打多路状态接口并在空闲时高频轮询 `/admin/status`。同时，「待审总览」目前只内嵌展示作品/艺人两类 AI 预审进度，缺少对元数据自动增强、艺术家匹配、头像补全/质检、头像联网搜图、人物简介补全、中文别名补全及新艺人自动队列等活跃批量任务的统一进度条汇总与原地控制。

## What Changes

- **待审总览与控制台总览慢查询与索引治理（L1）**：
  - 集合化重写 `CountConvergeableArtistConflicts`，消除全库 `audio_file_tags` 扫描与循环 N+1 查询。
  - 为待审总览第二圈提供专用的轻量发现计数查询，替代全量计算整个发现页的 `ListDiscovery(..., limit=1, offset=0)`。
  - 待审总览第三圈运维失败提醒改为直接查询声学分析、AI 打标、响度三张失败小表，不再触发全库进度与 `source_stamp` 重算。
  - 优化 `Statistics()` 的可见性统计 SQL、`dashboardLyricsTranslationSummary` 的总数统计，以及迁移新增缺失索引（`audio_files(status='missing')` 部分索引与 `artist_alias_candidates(status)` 索引）；保持 `PendingCoreReviewCounts` 实时精确不加时间 TTL。
  - 待审总览头像预览避免在冷缓存时触发服务端同步公网回源拉取原图阻塞感知加载。
- **后台管线非阻塞缓存与控制台统计轻量缓存（L2-A）**：
  - 为声学分析、AI 打标与响度分析服务既有 `statsCache` 升级为非阻塞 Stale-While-Revalidate + 空闲长 TTL + 写入/重试脏标记，避免总览页同步等待全库重算。
  - 为 `Statistics()` 提供 singleflight 轻量短缓存（扫描中短周期、空闲较长周期，并在扫描/清理/收藏/合并/删专辑等写路径失效）。
- **前端总览轮询节流治理**：
  - 修复 `admin.js` 在 `032:pjax-applied` 切入控制台时立刻并发重打 `/admin/status`、`/admin/audio-analysis/status`、`/admin/ai-tagging/status`、`/admin/loudness/status` 的冗余请求风暴。
  - 将 `/admin/status` 轮询改为仅在扫描运行中保持 1.5s 高频，空闲时降频至低频轮询。
- **待审总览顶部「进行中的批量任务」进度条汇总（方案 A）**：
  - 在 `/admin/review` 顶部新增独立「进行中的批量任务」汇总区，统一收编原有作品/艺人 AI 预审卡片并覆盖审核与元数据补全链路全部 8 类任务：元数据自动增强（Bangumi）、艺术家身份匹配、头像补全/AI 质检、待审头像联网搜图队列、人物简介补全、中文别名补全队列、作品/艺人 AI 预审，并在底部轻量条展示新确认艺人自动补图/自动补简介排队状态。
  - 支持在汇总区直接展示进度条、分项统计、当前对象、限流倒计时，以及暂停/继续/停止原地控制（为 `enrichment_runs` 与 `artist_aliases` 补齐 `returnTo` 支持）与直达对应工作台链接。
  - 新增单一轻量聚合轮询端点 `GET /admin/review/tasks/active.json` 驱动前端自适应轮询（运行中高频、仅暂停低频、全空闲低频静默探测），任务结束时就地提示刷新最新待审数而不强刷打断浏览；全部空闲时整个汇总区自动隐藏。

## Capabilities

### New Capabilities
- `admin-overview-performance`: 定义控制台总览（`/admin`）、待审总览（`/admin/review`）及共享全局统计的低复杂度查询计划、缺失索引、后台管线非阻塞 SWR 缓存、`Statistics` 轻量缓存与前端自适应轮询治理规范。

### Modified Capabilities
- `review-center-hub`: 扩展待审总览需求——新增顶部「进行中的批量任务」统一进度条汇总区、单一聚合轮询协议、全空闲自动隐藏与宽屏/移动端多列适配、收编既有 AI 预审运行卡并补齐 `returnTo` 原地控制，同时明确第三圈运维告警轻量直查与头像预览防阻塞行为。

## Impact

- **数据库迁移与存储层**：`internal/storage/migrations/100_overview_perf_indexes.sql`、`internal/storage/review_hub.go`、`internal/storage/artist_identity_conflict.go`、`internal/storage/discovery_queries.go`、`internal/storage/store.go`、`internal/storage/audio_analysis.go`、`internal/storage/ai_tagging.go`、`internal/storage/loudness.go`、`internal/storage/lyrics_translation.go`。
- **后台服务层**：`internal/analysis/service.go`、`internal/tagging/service.go`、`internal/loudness/service.go`。
- **HTTP 路由、模板与前端资源**：`internal/http/app.go`、`internal/http/review_hub.go`、`internal/http/enrichment_runs.go`、`internal/http/enrichment.go`、`internal/http/artist_aliases.go`、`internal/http/lyrics_translation.go`、`internal/http/templates/review-center.html`、`internal/http/assets/admin.js`、`internal/http/assets/pages.css`。
- **自动化测试与验证**：存储层查询计划与语义一致测试、HTTP 接口与控制回跳测试、Playwright 2K/4K 宽屏与移动端布局及实时轮询验证。
