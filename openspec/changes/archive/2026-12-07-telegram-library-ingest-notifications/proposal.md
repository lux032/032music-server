# Proposal

## Why

当曲库通过目录自动监控、手动扫描或资源获取落盘有新音乐入库时，管理员目前必须主动打开 Web 界面才能知道哪些专辑已就绪。新增基于 Telegram Bot 的新音乐入库通知功能，可在每次扫描发现真正新增曲目时，按专辑为单位主动推送精简纯文本消息，减少人工巡检成本，同时通过首次建库静默与批量自动合并机制防止刷屏。

## What Changes

- **扫描入库增量识别**：扩展曲库导入结果与扫描完成回调，精确区分本次扫描全新入库的曲目与已有曲目（跳过重扫、标签更新与缺失恢复），并在扫描完成后按专辑聚合成入库增量；对首次空库建库、发行组身份重建（`StartIdentityRebuild`）和旧创作者转换扫描自动静默。
- **Telegram 通知配置与持久化队列**：新增 SQLite 迁移表保存 Telegram Bot 配置（启用开关、只写不读的 Bot Token、单 Chat ID、可选 `message_thread_id` 话题 ID、可选自定义 API Base URL、批量合并阈值）及待发 Outbox 队列与投递状态。
- **Telegram 发送服务与纯文本聚合策略**：新增 `internal/telegram` 服务包（遵循 `lastfm` / `listenbrainz` 的 Outbox + 后台 Worker 范式）：
  - 单次扫描新增专辑数 `<=` 阈值（默认 `5`）时，按专辑逐条发送纯文本消息，区分「新专辑入库」与「专辑新增曲目」，包含专辑名、歌手、年份、曲目数与音质格式，不含封面图与外链；
  - 超过阈值时自动合并为 1 条汇总消息；
  - 自动兼容 `HTTP_PROXY`/`HTTPS_PROXY` 及自定义 API Base URL，支持速率控制、429 `retry_after` 与网络/5xx 指数退避重试，永久配置错误停止重试并在后台展示，所有日志与落库错误严格脱敏移除 Bot Token。
- **管理后台配置页**：在侧边栏「集成与模型配置」下新增「消息通知」页面（`/admin/settings/notifications`），提供启用开关、凭据与参数配置、立即「发送测试消息」、失败重试/清空操作与投递状态展示，遵循 `.admin-wrap` 与 `@container app-main` 宽屏及移动端布局规范。

## Capabilities

### New Capabilities
- `telegram-ingest-notifications`: 通过 Telegram Bot 向单个目标 Chat 推送曲库新音乐入库纯文本通知，涵盖按专辑聚合与批量折叠规则、SQLite 配置与持久化 Outbox 重试投递、Token 脱敏安全边界以及管理后台配置与状态页面。

### Modified Capabilities
- `library-scanner-pipeline`: 扩展曲库扫描导入结果与完成回调，向后兼容地记录单次完成扫描中全新入库的曲目与专辑归属，并在空库首次导入、发行组重建及旧创作者转换等非日常新增场景下标记静默，确保不会误报已有曲目。

## Impact

- **存储与迁移**：新增 `internal/storage/migrations/103_telegram_notifications.sql` 及 `internal/storage/telegram_notifications.go`（配置、Outbox 队列、专辑摘要回查与测试）。
- **扫描器**：修改 `internal/storage/library.go`（`ImportResult` 增加新增标记与专辑归属）、`internal/scanner/scanner.go`（汇总单次扫描新增专辑增量并通过完成回调/钩子传递）。
- **通知服务与接入**：新增 `internal/telegram/`（Bot API 客户端、消息格式化、Token 脱敏与后台 Outbox Worker），在 `cmd/server/main.go` 中完成生命周期装配与优雅停机等待。
- **Web 后台与静态资源**：新增 `internal/http/notifications.go`、`internal/http/templates/notifications-settings.html` 及配套前端脚本与样式，更新 `internal/http/app.go`、`internal/http/assets.go`、`internal/http/templates/_layout.html`（含桌面侧边栏与移动端更多菜单）。
- **依赖**：无新增第三方 Go 模块依赖，复用 Go 标准库 `net/http` 与现有 SQLite 基础架构。
