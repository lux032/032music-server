# Proposal

## Why

生产库排查与实测暴露出三个阻断幕后人员及存量歌手简介补全的根因问题：
1. 曲库中超过 74% 的纯幕后人员（已绑定 MusicBrainz ID）处于「未搜索」状态，因为 `/admin/matches` 的「歌手简介补全」任务与统计仍硬编码排除纯幕后人员，存量与历史漏抓的幕后人员没有任何批量兜底入口。
2. 当开启「启用 AI 自动翻译最完整源」（`ai_translate_enabled = 1`）时，批量简介补全对缓存期内已有 `missing` 记录（无任何可翻译源）的艺人误判 `aiTranslateNeeded = true`，绕过 `skipped_fresh` 并在无源可抓时全部误报 `failed: all enabled biography sources failed`（生产库单次任务 279/279 假失败）。
3. 新入库或人工确认外部身份后的简介抓取仍为同步 45s 一次性尝试，任一来源处于冷却期或瞬时 429/超时即直接跳过丢弃、无持久化重试队列，且宽屏下详情页简介卡片标题与右侧操作按钮间距过远。

## What Changes

- **修复 `ai_translate_enabled = 1` 引发的 `all enabled biography sources failed` 假失败**
  - 在批量补全新鲜度判定与单艺人 `refreshArtistBiographies` 中，当结构化来源无需刷新（缓存期内）时，仅在存在可翻译的本地 `wikipedia` / `lastfm` `found` 简介时才触发 `aiTranslateNeeded`；无待抓源且无本地可译源时直接计 `skipped_fresh` / 正常返回，不再误报失败。
- **扩展「简介补全」支持纯幕后人员与范围选择（迁移 `099_artist_biography_scope_and_auto_queue.sql`）**
  - 为 `artist_biography_backfill_runs` 新增 `scope` 列（`performers` / `credits` / `all`，历史行默认 `performers` 保持兼容），支持在 `/admin/matches` 选择补全范围（「全部人员（歌手 + 幕后）」「仅演唱歌手」「仅幕后人员」），并在卡片中清晰展示歌手与幕后人员的覆盖进度与缺口统计。
  - 暂停、继续、重启恢复及单项实时资格复查均严格遵循任务的持久化 `scope`，使 `credits` / `all` 任务能可靠补齐纯幕后人员（自动串联百科 → AI 翻译 → 带幕后锚点的 AI 联网搜索）。
- **新增新确认身份艺人简介的持久化异步重试队列（`artist_biography_auto_queue`）**
  - 新增轻量持久化队列小表 `artist_biography_auto_queue` 与后台串行 Worker，统一承接规则自动匹配、AI 自动确认与人工点击「确认匹配」后的全角色艺人简介补全（服务重启自动恢复 `running -> pending`）。
  - 遭遇源限流冷却（`RateLimitError`）或瞬时网络/模型错误时按退避策略（结合共享源冷却时间）最多重试 3 次，不再因单次冷却直接 `return` 丢弃，也彻底消除人工确认 HTTP 请求被外部简介抓取阻塞的问题。
  - 新增 `GET /admin/matches/biographies/auto-queue.json` 状态端点（纳入 `quietAccessLogPath`），接入 `/admin/matches` 顶部任务概览芯片实时展示自动补简介队列进度。
- **优化宽屏详情页简介卡片头部操作按钮间距**
  - 调整 `.artist-bio-head` 在宽屏下的对齐与间距策略，避免 `2560px` / `3840px` 宽屏下「刷新简介 / AI 联网生成」按钮漂移到卡片最右端与标题/状态徽标过度分离，同时保持移动端自然换行与全页零横向溢出。

## Capabilities

### New Capabilities

<!-- 本变更扩展既有 `artist-biography-visibility` 能力边界，不另建碎片化新 capability。 -->

### Modified Capabilities

- `artist-biography-visibility`: 新增批量简介补全覆盖纯幕后人员（支持 `all` / `performers` / `credits` 范围与覆盖统计）、修复开启 AI 翻译时对新鲜 `missing` 缓存的 `skipped_fresh` 判定、新增新确认身份全角色艺人的持久化异步简介重试队列与任务概览可见性，并细化宽屏下简介卡片标题与操作按钮的视觉间距要求。

## Impact

- **存储与迁移**：`internal/storage/migrations/099_artist_biography_scope_and_auto_queue.sql`（新增）、[internal/storage/biography.go](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/biography.go)、[internal/storage/artist_biography_backfill.go](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/artist_biography_backfill.go)、`internal/storage/artist_biography_auto_queue.go`（新增）。
- **富化与异步队列引擎**：[internal/enrichment/manager.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/manager.go)、[internal/enrichment/artist_biography_backfill.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_biography_backfill.go)、`internal/enrichment/artist_biography_auto_queue.go`（新增）、[internal/enrichment/artist_runtime.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_runtime.go)、[internal/enrichment/artist_image_backfill.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_image_backfill.go)、[cmd/server/main.go](file:///home/ubuntu/ds-workspace/032music-server/cmd/server/main.go)。
- **HTTP、前端模板与脚本**：[internal/http/artist_biography_backfill.go](file:///home/ubuntu/ds-workspace/032music-server/internal/http/artist_biography_backfill.go)、[internal/http/identity.go](file:///home/ubuntu/ds-workspace/032music-server/internal/http/identity.go)、[internal/http/app.go](file:///home/ubuntu/ds-workspace/032music-server/internal/http/app.go)、[internal/http/templates/match-review.html](file:///home/ubuntu/ds-workspace/032music-server/internal/http/templates/match-review.html)、[internal/http/assets/admin.js](file:///home/ubuntu/ds-workspace/032music-server/internal/http/assets/admin.js)、[internal/http/assets/pages.css](file:///home/ubuntu/ds-workspace/032music-server/internal/http/assets/pages.css)。
- **兼容性**：既有未指定 `scope` 的 Go 内部补全接口默认按 `performers` 兼容；管理后台表单默认选中 `all`（「全部人员（歌手 + 幕后）」），历史 `artist_biography_backfill_runs` 行自动回填 `scope = 'performers'`。
