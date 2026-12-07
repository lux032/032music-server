# Tasks

## 1. 存储层迁移与配置/队列持久化

- [x] 1.1 新增 SQLite 迁移 `internal/storage/migrations/103_telegram_notifications.sql`，创建 `telegram_notification_settings` 单行表（默认 `enabled=0, batch_collapse_threshold=5`）与 `telegram_notification_outbox` 队列及到期索引，并通过 `go test ./internal/storage -run TestStoreMigrations` 验证全新建库与升级迁移均可幂等通过
- [x] 1.2 实现 `internal/storage/telegram_notifications.go`，提供配置读写（Bot Token 只写不读、留空保留、显式清除自动停用）、Outbox 入队/到期拉取/标记成功/退避重试/标记永久失败/手动重试与清空失败、以及按专辑 ID 列表回查聚合摘要（标题、专辑艺术家、年份、总可用曲目数、音质格式），并补充 `internal/storage/telegram_notifications_test.go` 验证全部边界后运行 `go test ./internal/storage -run TestTelegram` 通过

## 2. 扫描器新曲目与新专辑增量识别

- [x] 2.1 扩展 `internal/storage/library.go` 中的 `ImportResult` 增加 `AlbumID`、`NewTrack`、`NewAlbum` 字段并在 `upsertScannedAlbum` 与 `importTrackIntoAlbum` 内准确区分全新曲目/专辑与已有记录更新，补充 `internal/storage` 单元测试覆盖全新专辑、已有专辑补曲、标签修改重扫与规则跳过后运行 `go test ./internal/storage -run TestImportTrack` 通过
- [x] 2.2 扩展 `internal/scanner/scanner.go` 在扫描管线中汇总单次完成扫描的新增曲目专辑增量，新增 `SetOnIngest` 回调并在首次空库建库、发行组身份重建（`StartIdentityRebuild`）、旧创作者转换及取消/S1 失败场景下静默不派发，补充 `internal/scanner` 单元测试覆盖上述全部场景后运行 `go test ./internal/scanner` 通过

## 3. Telegram 发送客户端与 Outbox 后台服务

- [x] 3.1 新增 `internal/telegram/client.go` 与 `internal/telegram/redact.go`，基于标准库 `net/http` 实现 `sendMessage`（支持 `HTTP_PROXY`/`HTTPS_PROXY` 环境变量、可选自定义 API Base URL 与可选 `message_thread_id`）、Telegram 错误码与 `429 retry_after` 解析以及双层 Bot Token 脱敏，补充单元测试验证代理/自定义地址/429/401/超时错误不泄露 Token 后运行 `go test ./internal/telegram -run TestClient` 通过
- [x] 3.2 新增 `internal/telegram/format.go` 与 `internal/telegram/service.go`，实现纯文本按专辑格式化（「新专辑入库」与「专辑新增曲目」、无封面无外链）、超过阈值合并单条汇总、长度安全截断以及后台 Outbox Worker（`Start`/`Wait`/`Wake`、`1.1s` 发送节流、429 与临时故障指数退避、永久配置错误停止重试并记录状态、关闭时跳过入队），补充单元测试覆盖聚合/折叠/重启恢复/退避/测试发送后运行 `go test ./internal/telegram` 通过
- [x] 3.3 在 `cmd/server/main.go` 装配 `telegram.Service`，接入 `scannerManager.SetOnIngest`、HTTP `app.SetTelegramNotifier` 及停机 `Wait()` 生命周期，运行 `go build ./cmd/server` 与既有扫描回调测试验证编译与启动接线正常

## 4. 管理后台消息通知页与宽屏/移动端适配

- [x] 4.1 新增 `internal/http/notifications.go` 并在 `internal/http/app.go` 注册受管理员认证与 CSRF 保护的 `/admin/settings/notifications`（GET/POST）、`/admin/settings/notifications/test`、`/admin/settings/notifications/retry`、`/admin/settings/notifications/clear-failed` 与 `/admin/settings/notifications/status.json`，校验配置合法性并对返回错误严格脱敏，补充 `internal/http/notifications_test.go` 验证鉴权、CSRF、留空保留 Token、清除停用、测试发送与队列重试/清空后运行 `go test ./internal/http -run TestNotification` 通过
- [x] 4.2 新增 `internal/http/templates/notifications-settings.html`、前端交互脚本与 `internal/http/assets/pages.css` 响应式样式，并在 `internal/http/templates/_layout.html`（桌面侧边栏与移动端更多菜单的「集成与模型配置」下）与 `internal/http/assets.go` 注册入口与版本化资源；页面严格使用 `.admin-wrap` 与 `@container app-main`（1280px/1920px 双列、2560px/3840px 三列与失败列表双列、≤900px 单列、独立零状态图标块、不限制 `#app-main` 宽度），运行 `go test ./internal/http -run 'TestCSSWideScreenShellAndTokenGuards|TestAsset'` 验证静态 CSS 护栏与资源注册通过

## 5. 端到端集成与宽屏/移动端回归验证

- [x] 5.1 运行全量后端测试 `go test ./...`，验证扫描管线、存储迁移、Telegram 服务与 HTTP 路由无回归
- [x] 5.2 启动本地服务并使用 Playwright 在 `2560px` / `3840px` 宽屏与 `375px` 移动端回归验证 `/admin/settings/notifications` 的未配置零状态、已保存健康态及失败队列展示均无右侧大片留白、无横向溢出（`scrollWidth <= innerWidth`），且模拟扫描新增专辑到 mock Telegram Bot API 的端到端纯文本推送与批量折叠链路工作正常
