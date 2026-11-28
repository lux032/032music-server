# Tasks

## 1. 静态 HTML 样式原型（评审前置）

- [x] 1.1 参照 `DESIGN.md` 与 `prototypes/discovery.html` 视觉体系制作独立静态交互原型 `prototypes/daily-discovery.html`，覆盖 `/admin/discover` 顶层模式切换（`每日发掘` | `曲库补漏` | `获取中`）、按日归档简报时间线、三通道卡片（新歌提醒 / 库内未听 / 发掘新音乐）、常听/上升/本地已有/旧单剔除徽标、「即将发行/待查」清单、「今天再挖一批」、零默认值设置界面、以及共享 Jackett 选种弹窗与「获取中」双态卡片（`DOWNLOADED` 与既有 `IN_LIBRARY`），在浏览器打开并经用户确认样式与交互后再启动后续编码

## 2. 数据库迁移与存储层基础

- [x] 2.1 新增迁移 `internal/storage/migrations/097_daily_music_discovery.sql`，创建 `daily_discovery_settings`、`daily_discovery_artist_aliases`、`daily_discovery_runs`、`daily_discovery_editions`、`daily_discovery_items`、`daily_discovery_seen_releases`、`daily_discovery_watchlist`、`daily_discovery_artist_checks` 表，确保所有用户专属配置列默认留空且定时开关为 `0`；同步向后兼容重建 `acquisition_searches` 与 `acquisition_tasks`（新增 `target_kind`/`target_key`、放宽 `rgid` 可空、允许 `DOWNLOADED` 终态，无损回填存量 RG 任务并保留 `059`/`085` 全部索引与外键），编写迁移与外键完整性测试并运行 `go test ./internal/storage -run TestMigration097` 验证通过
- [x] 2.2 实现每日发掘存储方法 `internal/storage/daily_discovery*.go`（设置读写与 MusicButler Feed URL 脱敏、外部别名等价组 CRUD、期次与条目分页读写、永久去重、待查清单与艺人游标）并在 `internal/storage/backup_restore.go` 将 `musicbutler_feed_url` 加入 `preserveCredentials` 凭据保留逻辑，补充单元测试覆盖零默认值初始化、备份恢复凭据保留与去重并运行 `go test ./internal/storage -run TestDailyDiscovery` 验证通过

## 3. 解耦获取层（无 RGID 支持与 `DOWNLOADED` 终态）

- [x] 3.1 扩展 `internal/storage/acquisition_searches.go`、`internal/storage/acquisition_tasks.go` 与 `internal/acquisition/service.go`，支持按 `target_kind`/`target_key`（`rg:<uuid>` 与 `daily:<item_id>`）执行 Jackett 搜种缓存与下单确认；每日发掘目标跳过 `IdentityReady()` 与 `discovery_release_groups` 校验，复用全局 `info_hash` 活跃冲突锁与 qB 提交逻辑，且在 qB 判定下载完成后直接转入终态 `DOWNLOADED`（在「获取中」保留展示 7 天、不进 `AWAITING_LIBRARY`）；补充单元测试与 race 检测并运行 `go test -race ./internal/acquisition/... ./internal/storage -run "TestAcquisition"` 验证既有 RG 路径与新增无 RG 路径全部通过

## 4. 外部只读客户端（ListenBrainz、MusicButler、iTunes 目录）

- [x] 4.1 扩展 `internal/listenbrainz/client.go` 新增公开只读接口 `UserArtistStats`（`week`/`quarter`/`all_time`）、`UserListens`（时间窗翻页）与 `SimilarArtists`（ListenBrainz Labs API，容错降级），接入 `sourcegate` 限流并在 `internal/listenbrainz/listenbrainz_test.go` 使用 `httptest` 覆盖分页、429 退避与无 Token 访问，运行 `go test ./internal/listenbrainz/...` 验证通过
- [x] 4.2 新建 `internal/dailydiscovery/musicbutler.go` 与 `internal/dailydiscovery/itunes.go`，分别实现 MusicButler RSS/Atom 抓取解析（基于 `netfetch` 防 SSRF、提取艺人/标题/类型/发行日/封面/Apple Music·Spotify·YTM 链接，错误与日志严格脱敏隐藏 Feed URL 与 UUID）与 iTunes/Apple Music JP Search & Lookup 公开目录客户端（含专辑曲目表抓取、同名艺人严格匹配与 `sourcegate` 限流），补充 `httptest` 单元测试并运行 `go test ./internal/dailydiscovery/... -run "Test(MusicButler|ITunes)"` 验证通过

## 5. 三通道每日发掘引擎与定时调度

- [x] 5.1 实现 `internal/dailydiscovery/aliases.go` 与 `internal/dailydiscovery/dedupe.go`，融合本地 `artists` 合并链/别名与用户维护的外部等价组，动态计算 Top 30 常听与近期上升艺人，实现永久去重键、未来发行自动归入待查并在到期复核浮出、以及基于目录曲目表的专辑收录旧单曲自动识别与标注，编写单元测试覆盖多别名合并、旧单全覆盖跳过、部分新曲标注与待查到期浮出，运行 `go test ./internal/dailydiscovery/... -run "Test(Alias|Dedupe|Watchlist|AlbumTrack)"` 验证通过
- [x] 5.2 实现 `internal/dailydiscovery/service.go` 串联三通道流水线（通道 1 新歌提醒、通道 2 库内未听、通道 3 相似/AI 扩圈 + 硬核验 + `websearch` 兜底 + `aiclient` 择优与理由生成）、本地曲库“本地已有”提示、封面本地缓存（`data/daily-discovery-covers/`）、缺口显式上报、每日静默定时调度与「今天再挖一批」加量逻辑，并在 `cmd/server/main.go` 完成 `sourcegate` 注册、服务启停与优雅关机接入；补充伪造外部源的全流程与 race 测试并运行 `go test -race ./internal/dailydiscovery/...` 验证通过

## 6. HTTP 接口与 Web 面板实现

- [x] 6.1 扩展 `internal/http/discovery.go`、`internal/http/acquisition.go` 与 `internal/http/app.go`，解除 `/admin/discover` 入口对 `IdentityReady()` 的整页拦截（仅在「曲库补漏」子视图保留门禁），新增每日发掘设置读写、别名等价组管理、待查清单增删、简报期次分页、手动刷新/加量、条目状态变更（已听/忽略）、本地封面同源伺服及无 RG 获取（`POST /admin/discover/daily/{itemId}/search|acquire`）路由（全量写路由执行 `requireAdmin` + CSRF 校验），补充 HTTP 测试并运行 `go test ./internal/http -run "Test(DailyDiscovery|Discovery|Acquisition)"` 验证通过
- [x] 6.2 依据第 1 步评审通过的原型样式更新 `internal/http/templates/discover.html`、`internal/http/assets/discovery.{js,css}` 及每日发掘设置界面（遵守项目 CSP、深浅主题、PJAX 切换不中断播放与键盘可访问性），同步将「每日发掘」「曲库补漏」「获取中」卡片统一升级为封面优先的大封面竖排网格，并在桌面端增加与专辑页一致的「每行（2–8）」列数滑块、视口自适应上限提示与偏好持久化（移动端使用 `104px` 正方形侧封面），实现顶层三模式切换、按日归档简报流、待查清单、零默认值配置与共享 Jackett 选种下载交互，同步更新 `docs/features.md` 说明新能力，运行 `go test ./internal/http/...` 验证模板渲染与路由测试通过

## 7. 端到端与回归验证

- [x] 7.1 编写 Playwright 端到端测试 `tests/e2e/daily-discovery.spec.js`（配合本地 fake ListenBrainz / MusicButler / iTunes / Jackett / qB），在桌面、移动与 820px 边界三视口覆盖未重建 RG 身份直达每日发掘、零默认值设置保存与脱敏、简报展示与待查管理、无 RG 搜种下单流转至 `DOWNLOADED` 以及既有曲库补漏无回归，执行全量 `go test ./...` 与 Playwright 测试确认全部通过
