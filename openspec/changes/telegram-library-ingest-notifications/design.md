# Design

## Context

`032music-server` 是单管理员自托管音乐服务器，所有新音乐（手动放入目录由 `scanner.Watcher` 定时轮询、手动触发扫描或 `acquisition` 下载落盘）统一经由 `internal/scanner/scanner.go` 进入 `internal/storage/library.go` 的 `ImportTrackBatchDetailed` 批量写事务，并在扫描结束后触发 `cmd/server/main.go` 注册的完成回调。

目前系统内尚无通用通知或 Webhook 子系统，但 `internal/lastfm` 与 `internal/listenbrainz` 已经验证了适合本项目的外部推送架构：**SQLite 配置表（密钥只写不读）+ SQLite Outbox 持久化队列 + 单 Worker 后台退避重试 + 管理后台配置与状态诊断页**。需求动机与范围边界见 `proposal.md`，行为契约见 `specs/telegram-ingest-notifications/spec.md` 与 `specs/library-scanner-pipeline/spec.md`。

## Goals / Non-Goals

**Goals:**
- 在不改变既有扫描性能（单次快照分类 + 并发准备 + 批量 savepoint 写入）的前提下，精确识别单次常规扫描真正新增的曲目与所属专辑。
- 提供基于 SQLite Outbox 的 Telegram Bot 纯文本投递通道，具备速率控制、故障重试、进程重启恢复与严格 Bot Token 脱敏。
- 提供符合 `DESIGN.md` 与 `web-wide-screen-layout` 规范的后台「消息通知」配置、测试与状态诊断页。

**Non-Goals:**
- 不发送专辑封面图片（`sendPhoto`）、不构造 Web 播放器外链、不在消息中展开完整曲目清单。
- 本期仅支持单目标 `chat_id`（可选单个 `message_thread_id`），不做多接收人/多订阅规则路由。
- 不覆盖资源下载失败、审核中心待审提醒等其他事件类型（仅在模块划分上保持 `internal/telegram` 独立以便未来复用）。
- 不引入第三方 Telegram Bot Go SDK，仅使用 Go 标准库 `net/http`。

## Decisions

### 1. 在入库事务内精确标记 `NewTrack` / `NewAlbum`，通过新增回调向后兼容传递增量

- **方案**：
  - 扩展 `storage.ImportResult` 增加 `AlbumID int64`、`NewTrack bool`、`NewAlbum bool`。
  - 在 `upsertScannedAlbum` 中检查专辑写入前是否存在（或通过 `SELECT id` 先查后插/区分插入与冲突更新），确定该条记录是否首次创建了专辑行；在 `importTrackIntoAlbum` 中，原有的 `SELECT af.track_id, t.album_id ...` 分支已明确区分 `sql.ErrNoRows || trackID == 0`（新建曲目）与 `UPDATE`（更新已有曲目），直接据此设置 `NewTrack = true`。
  - `scanner.run` 在 `runImportPipeline` 消费 `ImportResult` 时，仅当 `res.Err == nil && !res.RuleSkipped && res.NewTrack` 时按 `res.AlbumID` 累加 `AddedTracks` 与 `IsNewAlbum`（同一次扫描内只要任意一首触发了专辑新建即标记 `IsNewAlbum = true`）。
  - 保留 `scanner.Manager.SetOnComplete(func())` 签名不变，新增 `SetOnIngest(func(context.Context, IngestDelta))`（或由 `onComplete` 接收并派发，保留兼容包装），仅在扫描成功完成（`completed == true`）且非静默场景时调用。
- **静默守卫**：当 `len(snapshot) == 0`（扫描前曲库为空的首次建库）、`identity == true`（`StartIdentityRebuild`）或 `legacyCreators == true`（旧创作者转换）时，标记为静默并跳过 `onIngest` 触发。
- **备选方案与取舍**：
  - *备选：扫描后按 `tracks.added_at >= scan_started_at` 反查数据库*。缺点是依赖时间戳精度且在全量重扫/并发边界下语义不如事务内明确返回可靠，因此选择直接在 `ImportResult` 返回精确状态。

### 2. 扫描完成后回查专辑最终元数据，按阈值决定逐张发送或单条汇总

- **方案**：
  - `onIngest` 回调触发 `telegramService.HandleScanIngest(ctx, delta)`。
  - 首步读取 `TelegramNotificationSettings`：若 `!Enabled` 或未配置 `BotToken` / `ChatID`，立即返回，不写 Outbox，避免关闭期间积压历史事件。
  - 启用状态下，按 `delta.Albums` 中的 `AlbumID` 列表批量查询 `albums` 与可用 `tracks`/`audio_files` 聚合信息（专辑标题 `COALESCE(user_title, title)`、专辑歌手展示名、发行年份 `COALESCE(user_release_year, release_year)`、总可用曲目数、音频格式与最高规格如 `FLAC · 48kHz / 24bit`）。
  - 聚合阈值 `batch_collapse_threshold`（默认 `5`，允许配置 `1..50`）：
    - `len(albums) <= threshold`：为每张专辑各生成 1 条 `kind='album'` 的纯文本消息写入 Outbox。全新专辑标题为「新专辑入库」，已有专辑补歌标题为「专辑新增曲目」并展示「新增 X 首 / 共 Y 首」。
    - `len(albums) > threshold`：合并生成 1 条 `kind='summary'` 的汇总消息写入 Outbox，列出本次新增专辑总数、新增曲目总数以及前 `threshold`（或最多 8）张专辑的「专辑名 - 歌手」列表与「等共 N 张专辑」。
  - 消息统一采用纯文本（不使用复杂 MarkdownV2 转义，避免专辑名中的 `_ * [ ] ( ) ~` 符号导致 Telegram API `400 Bad Request`），并对超出 `4096` UTF-16/rune 安全长度的消息做截断保护。
- **备选方案与取舍**：
  - *备选：在扫描器内部直接拼接消息*。缺点是曲目逐批导入时前几首还未写入整张专辑的最终曲目数与格式汇总，扫完后统一回查数据库更准确，且将消息文案完全隔离在 `internal/telegram` 中。

### 3. SQLite Schema 与 Outbox 生命周期（迁移 `103_telegram_notifications.sql`）

- **配置表 `telegram_notification_settings`**（单行 `id INTEGER PRIMARY KEY CHECK (id = 1)`）：
  - `enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1))`
  - `bot_token TEXT NOT NULL DEFAULT ''`（只写不读）
  - `chat_id TEXT NOT NULL DEFAULT ''`
  - `message_thread_id INTEGER`（可空，非空时须 `> 0`）
  - `api_base_url TEXT NOT NULL DEFAULT ''`（留空默认 `https://api.telegram.org`）
  - `batch_collapse_threshold INTEGER NOT NULL DEFAULT 5 CHECK (batch_collapse_threshold >= 1 AND batch_collapse_threshold <= 50)`
  - `last_sent_at TEXT NOT NULL DEFAULT ''`
  - `last_error TEXT NOT NULL DEFAULT ''`
  - `last_error_at TEXT NOT NULL DEFAULT ''`
  - `updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`
- **Outbox 队列 `telegram_notification_outbox`**：
  - `id INTEGER PRIMARY KEY`
  - `scan_job_id INTEGER NOT NULL DEFAULT 0`
  - `kind TEXT NOT NULL CHECK (kind IN ('album', 'summary'))`
  - `album_id INTEGER`（可空）
  - `message_text TEXT NOT NULL`
  - `status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'failed'))`
  - `attempts INTEGER NOT NULL DEFAULT 0`
  - `next_attempt_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`
  - `last_error TEXT NOT NULL DEFAULT ''`
  - `created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`
  - `updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))`
  - 索引：`idx_telegram_outbox_due ON telegram_notification_outbox(status, next_attempt_at, id)`
- **队列清理策略**：发送成功即从 Outbox 删除并更新 `settings.last_sent_at`（同时清空 `settings.last_error`）；失败项留存在 `status='failed'` 以便后台展示、一键重试（重置为 `pending`、`attempts=0`、`next_attempt_at=now`）或一键清空，避免成功历史无限增长。

### 4. Telegram 客户端、退避重试与 Token 脱敏边界

- **HTTP 客户端**：`internal/telegram/client.go` 构造独立 `&http.Client{Timeout: 20 * time.Second}`，继承 `http.ProxyFromEnvironment`，天然支持容器级 `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`；当配置了自定义 `api_base_url` 时校验 scheme 仅允许 `http`/`https` 且包含有效 host，拼装 `<baseURL>/bot<token>/sendMessage` 并以 JSON 请求体发送 `{chat_id, text, message_thread_id?}`。
- **错误分类与重试策略**：
  - `HTTP 429`：解析 Telegram JSON 响应的 `parameters.retry_after`（秒），设置至少 `max(retry_after, 5s)` 后重试，不计入永久失败上限。
  - 网络错误 / 超时 / `HTTP 5xx`：临时故障，采用指数退避（`1m -> 2m -> 4m -> ... -> 1h`），超过 `maxAttempts`（例如 `8` 次）后转为 `status='failed'`。
  - `HTTP 400 / 401 / 403 / 404`：配置或权限错误（如 Token 无效、Chat ID 不存在、Bot 被踢出群、Topic ID 无效），立即标记 `status='failed'` 并写入 `settings.last_error`，停止自动重试直到管理员修正配置或手动重试。
- **速率控制**：单 Worker 串行处理 Outbox，两条连续发送间隔至少 `1100ms`，兼容私聊与群组频率限制。
- **Token 严格脱敏**：提供 `RedactToken(msg, token)`：先替换已知明文 `token`，再用正则 `(?i)/bot[^/\s?#]+` 兜底替换为 `/bot[REDACTED]`。客户端返回的所有 `error` 在离开 `Client.SendMessage` 前即完成脱敏；存储层结构体沿用 `acquisition_settings.go` 模式，凭据结构体字段加 `json:"-"` 并覆写 `String()`/`GoString()`。

### 5. 管理后台页面与宽屏 / 移动端布局设计

- **路由与导航**：
  - 页面：`GET /admin/settings/notifications`（独立模板 `notifications-settings.html`，Nav=`notifications`）、保存 `POST /admin/settings/notifications`、测试发送 `POST /admin/settings/notifications/test`、重试失败 `POST /admin/settings/notifications/retry`、清空失败 `POST /admin/settings/notifications/clear-failed`、状态查询 `GET /admin/settings/notifications/status.json`。
  - 入口：在 `internal/http/templates/_layout.html` 的桌面侧边栏「集成与模型配置」分组与移动端「更多」抽屉中新增「消息通知」链接；所有写接口均受 `requireAdmin` 与既有 CSRF 校验保护。
- **容器与响应式布局（遵循 `web-wide-screen-layout` 与 `DESIGN.md`）**：
  - 页面根元素采用 `<main id="app-main" class="admin-wrap notifications-main">`，CSS 严格保持 `#app-main` 与 `.notifications-main` 不声明固定 `max-width`（全幅占满侧边栏与右边界之间），直接子区块自动继承 `.admin-wrap > * { max-width: var(--admin-max); margin-inline: auto; }`（常规 `1860px`，`≥1760px` 宽屏 `2040px`）。
  - 仅引用 `tokens.css` 与同层样式中真实定义的令牌，沿用 1px 无阴影平面 `.card` 与单一紫色强调色，深浅双主题对称适配。
  - **1280px（常规桌面）**：顶部为统一 `.admin-header`（页标题 + 简要说明 + 「发送测试消息」主操作区），主体采用 `.notifications-grid` 2 列网格（左列：Bot 凭据与目标会话配置卡；右列：入库通知策略与投递状态卡），下方为失败队列卡片（仅存在待发或失败项时展开明细）。
  - **1920px（全高清桌面）**：`.admin-wrap` 居中展开至 `1860px`/`2040px`，主配置区维持舒展的 2 列卡片并排，状态卡内的统计项以 3 列小指标行排布，表单控件保持合理行宽避免过度拉长。
  - **2560px / 3840px（2K / 4K 宽屏）**：通过 `@container app-main (min-width: 1480px)` 将主卡片区扩展为 **3 列并排网格**（卡 1：Bot 凭据与网络地址；卡 2：推送目标与防刷屏策略；卡 3：投递状态与测试发送），下方失败消息列表在 `≥1480px` 下自动扩展为 **2 列卡片网格**，消除宽屏左侧窄栏留白与“文字贴左、按钮孤悬右侧”的问题。
  - **≤900px（含 375px 移动端）**：通过 `@container app-main (max-width: 820px)` 回落为单列纵向布局，表单输入与操作按钮全宽排布，长错误文本与自定义 URL 设置 `overflow-wrap: anywhere`，确保 `scrollWidth <= innerWidth` 无横向溢出。
  - **零状态呈现**：尚未配置 Bot 时，状态卡以独立块级图标容器（`<div class="notifications-zero-ic">` 而非会被 `base.css` 的 `.zero-state span` 覆盖的 `<span>`）提示「尚未配置 Telegram Bot」；已配置且无待发/失败消息时呈现简洁健康态，不渲染空失败警告噪音。

## Risks / Trade-offs

- **[Risk] 拷贝大型专辑文件夹耗时超过单次目录监控轮询稳定窗口，导致同一张专辑被拆成两次扫描入库** → Mitigation：`scanner.Watcher` 本身已具备指纹稳定检测，常规拷盘会自动合并为一次扫描；若极端情况仍分两次扫入，第二次会作为「专辑新增曲目」温和补充提醒而不会静默遗漏。
- **[Risk] 用户自建反代地址填错或指向内网不可达地址导致阻塞扫描完成回调** → Mitigation：`HandleScanIngest` 仅执行轻量 SQLite 写 Outbox 并 `Wake()` 唤醒异步 Worker，不阻塞 `scanner.Manager` 的 `onComplete` 与后续元数据增强/声学分析任务；所有 HTTP 请求均带 `20s` 超时。
- **[Risk] 错误信息中意外携带明文 Bot Token** → Mitigation：在 `Client.SendMessage` 出口与 `Service` 落库前双层调用 `RedactToken`，并编写专门的单元测试验证超时/连接拒绝/非 200 响应等场景均不泄露 Token。
- **[Risk] 数据库恢复（backup restore）后首次保护扫描可能重扫文件** → Mitigation：`importTrackIntoAlbum` 仅在数据库不存在对应 `audio_files/tracks` 行时才标记 `NewTrack = true`，备份恢复后的已有曲目不会误报为新音乐；若存在备份后新增的文件则会正常通知。

## Migration Plan

1. 新增幂等 SQLite 迁移 `internal/storage/migrations/103_telegram_notifications.sql`，创建 `telegram_notification_settings`（并插入默认 `id=1, enabled=0, batch_collapse_threshold=5` 单行）与 `telegram_notification_outbox` 表及索引。
2. 升级部署后默认关闭（`enabled = 0`），对现有曲库扫描、备份恢复与 Web 使用零侵入；管理员在「集成与模型配置 → 消息通知」填写 Bot Token 与 Chat ID 并测试通过后再主动开启。
3. 回滚策略：若需临时停用，直接在后台关闭开关即可停止入队与发送；代码回退时新增表为独立孤立表，不影响既有曲库表结构。
