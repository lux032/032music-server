# Tasks

## 1. 数据库迁移与存储层（范围统计、可翻译判断、异步简介队列）

- [x] 1.1 新增迁移 `internal/storage/migrations/099_artist_biography_scope_and_auto_queue.sql`（为 `artist_biography_backfill_runs` 新增 `scope` 列并创建 `artist_biography_auto_queue` 表与索引），在 `internal/storage/biography.go` 新增 `ArtistHasTranslatableBiography` 查询；运行 `go test ./internal/storage -run "TestMigrate|TestArtistBiography"` 验证迁移幂等与查询正确。
- [x] 1.2 扩展 `internal/storage/artist_biography_backfill.go` 支持 `scope`（`performers` / `credits` / `all`）：新增范围谓词、`ArtistBiographyBackfillCountsByScope`、`ArtistBiographyBackfillCandidatesForModeAndScope`、`ArtistBiographyBackfillSubjectForScope`、`ArtistBiographyBackfillRetrySubjectForScope`、`CreateArtistBiographyBackfillRunWithOptions`，并在所有 `Durable/Unfinished/Latest` 查询中读写 `scope`；补充存储单元测试覆盖 3 种范围与混合/纯幕后分项统计，运行 `go test ./internal/storage -run "TestArtistBiographyBackfill"` 通过。
- [x] 1.3 新增 `internal/storage/artist_biography_auto_queue.go` 及单元测试 `internal/storage/artist_biography_auto_queue_test.go`，实现 `EnqueueArtistBiographyAutoQueue`、`ClaimNextArtistBiographyAutoQueueItem`、`CompleteArtistBiographyAutoQueueItem`、`RetryArtistBiographyAutoQueueItem`、`RecoverArtistBiographyAutoQueue` 与 `ArtistBiographyAutoQueueStats`，覆盖入队资格（含纯幕后、合并继承身份、跳过人工简介）、重启恢复与重试终态，运行 `go test ./internal/storage -run "TestArtistBiographyAutoQueue"` 通过。

## 2. 富化层：修复 `aiTranslateNeeded` 假失败、范围化补全与异步重试 Worker

- [x] 2.1 修复 `internal/enrichment/artist_biography_backfill.go`（`processArtistBiographyBackfillItem`）与 `internal/enrichment/manager.go`（`refreshArtistBiographies`）在 `ai_translate_enabled = 1` 且无待抓源、无本地可翻译简介时误报 `all enabled biography sources failed` 的问题，确保批量任务记 `skipped_fresh`、单艺人非强制刷新正常返回 `nil`；补充单元测试覆盖 `ai_translate_enabled=1 + ai_web_fallback_enabled=1 + fresh missing` 场景，运行 `go test ./internal/enrichment -run "TestArtistBiographyBackfill|TestBiography"` 通过。
- [x] 2.2 更新 `internal/enrichment/artist_biography_backfill.go` 新增 `StartArtistBiographyBackfillWithOptions(ctx, mode, scope)` 与 `ArtistBiographyBackfillScopeStats(ctx)`，使 `executeArtistBiographyBackfill` 与 `processArtistBiographyBackfillItem` 遵循 `run.Scope`（支持纯幕后人员在缺失/重译/全量重扫与暂停恢复下正常补全）；补充纯幕后补全与暂停恢复单测，运行 `go test ./internal/enrichment -run "TestArtistBiographyBackfill"` 通过。
- [x] 2.3 新增 `internal/enrichment/artist_biography_auto_queue.go` 及测试 `internal/enrichment/artist_biography_auto_queue_test.go`，实现串行按需唤醒 Worker、限流/瞬时错误指数退避重试（结合共享源冷却时间，最多 3 次不写 30 天负缓存）、启动恢复与实时状态快照 `ArtistBiographyAutoQueueStatus`；并在 `enrichment.New()`、`cmd/server/main.go`、`artist_runtime.go`、`artist_image_backfill.go` 与 `internal/http/identity.go` 统一接入新确认身份入队，运行 `go test ./internal/enrichment -run "TestArtistBiographyAutoQueue|TestArtistScanModes"` 通过。

## 3. HTTP、管理后台 UI 与宽屏简介卡片间距优化

- [x] 3.1 更新 `internal/http/artist_biography_backfill.go`、`internal/http/identity.go`、`internal/http/app.go`、`internal/http/templates/match-review.html` 与 `internal/http/assets/admin.js`：卡片 4 升级为「人物简介补全」，展示全部/歌手/幕后分项覆盖统计与范围下拉框（`all` / `performers` / `credits`），新增 `GET /admin/matches/biographies/auto-queue.json`（纳入 `quietAccessLogPath`）并在顶部任务概览芯片实时轮询展示；补充/更新 HTTP 单元测试验证 `scope` 启动、队列状态 JSON、手动确认异步入队通知，运行 `go test ./internal/http -run "TestArtistBiography|TestMatchReviewPageBiography|TestConfirmArtistMatchRateLimitNotice"` 通过。
- [x] 3.2 调整 `internal/http/assets/pages.css` 中的 `.artist-bio-head` / `.artist-bio-heading` 布局与 `/admin/matches` 卡片 4 多选择器表单自适应样式（仅使用 `tokens.css` 令牌，不限制 `#app-main` / `.identity-main` 宽度），确保 `2560px`/`3840px` 宽屏下简介卡片操作按钮紧邻标题/状态标识（间距 `<= 480px`）且 `375px` 移动端自然换行无溢出；运行 `go test ./internal/http -run "TestCSSWideScreenShellAndTokenGuards|TestCreditDetail"` 通过。

## 4. 全链路回归与 Playwright 宽屏/移动端验证

- [x] 4.1 运行全量受影响 Go 包回归测试 `go test ./internal/storage ./internal/enrichment ./internal/http`、`go vet ./...` 与 `go build -o /dev/null ./cmd/server`，确认无编译错误、无测试回归且静态 CSS 护栏测试通过。
- [x] 4.2 扩展 Playwright 端到端回归（`tests/e2e/credit-biography-visibility.spec.js`），覆盖 `/admin/credits/{id}`、`/admin/artists/{id}?view=profile` 与 `/admin/matches?tab=tasks` 在 `1280px`、`1920px`、`2560px`、`3840px` 宽屏与 `375px` 移动端视口下无右侧异常留白、无横向溢出、详情页简介卡片标题与操作按钮宽屏距离 `<= 480px`，以及 `/admin/matches` 选择「仅幕后人员」范围能成功启动并统计纯幕后简介补全。
