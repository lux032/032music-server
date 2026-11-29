# Tasks

## 1. 存储层：简介检索状态汇总与纯幕后身份锚点

- [x] 1.1 在 `internal/storage/biography.go` 与 `internal/storage/identity.go` 新增 `ArtistBiographySearchStatus` 结构及 `ArtistBiographySearchSummary` 查询（沿一跳合并链读取 `artist_biographies` 的 `found` 与 `missing` 记录及 `fetched_at`），并在 `ArtistDetail` 中计算状态（`found` / `web_not_found` / `structured_not_found` / `never`）；新增存储单元测试覆盖 4 种状态、人工简介覆盖以及合并来源继承，运行 `go test ./internal/storage -run TestArtistBiography` 通过。
- [x] 1.2 扩展 `internal/storage/biography.go` 中的 `ArtistBiographyAnchor`：新增 `CreditRoles []string`，在保留演唱关系（`album_artists`、`track_artists.role IN ('primary','featured')`）优先的前提下，补充查询幕后角色（`composer`/`lyricist`/`arranger`/`producer`）的可见曲目与所属专辑并去重补齐；新增单元测试覆盖纯幕后、兼具演唱与幕后、以及合并来源场景，运行 `go test ./internal/storage -run TestArtistBiographyAnchor` 通过。

## 2. 富化层：幕后人员联网简介检索词与模型消歧上下文

- [x] 2.1 更新 `internal/enrichment/artist_biography_ai.go` 的 `synthesizeArtistBiographyFromWeb` 与 `bioWebSynthSystemPrompt`：在请求 payload 中传入 `creditRoles`，针对纯幕后人员在检索查询词中优先带入代表幕后作品与创作角色关键词（替代泛化 `"music artist bio"`），并在系统提示词中说明 `knownAlbums` / `knownTracks` 可能为 `creditRoles` 参与作品；补充 `internal/enrichment/artist_biography_ai_test.go` 用例验证纯幕后与主唱两类检索词和 payload，运行 `go test ./internal/enrichment -run TestSynthesizeArtistBiographyFromWeb` 通过。

## 3. HTTP 与 Web UI：共享简介卡片、搜索状态标识与幕后页回跳

- [x] 3.1 更新 `internal/http/identity.go` 中的 `handleRefreshArtistBiographies` 与 `handleSelectArtistBiography` 支持经 `safeAdminReturnTo` 校验的 `returnTo` 参数（缺省或非法外链回退至 `/admin/artists/{id}?view=profile`），补充 HTTP 单元测试覆盖 `/admin/credits/{id}` 回跳与非法外部 URL 拦截，运行 `go test ./internal/http -run "TestRefreshArtistBiographies|TestCreditDetail"` 通过。
- [x] 3.2 新增共享局部模板 `internal/http/templates/_artist_biography.html` 与对应模板辅助函数，统一渲染简介正文、检索状态徽标（`未搜索` / `已查百科 · 未收录` / `已 AI 联网检索 · 未找到` / `已有简介` 与最近日期）、状态化空态提示、版本切换与附带 `returnTo` 的「刷新简介 / AI 联网生成」表单；接入 `internal/http/templates/artist.html` 与 `internal/http/templates/credit.html`（位于 `.artist-hero` 与 `#credits` 之间），并在 `internal/http/assets/pages.css` 补充仅使用 `tokens.css` 已定义令牌的卡片头部换行与间距样式（不给 `#app-main` / `.identity-main` 设固定 `max-width`）；更新 `internal/http/credit_detail_test.go` 与 `internal/http/artist_biography_backfill_test.go` 验证两页 4 种状态渲染及表单 `returnTo`，运行 `go test ./internal/http -run "TestCreditDetail|TestArtistBiography|TestCSSWideScreenShellAndTokenGuards"` 通过。

## 4. 全链路回归与宽屏/移动端布局验证

- [x] 4.1 运行全量受影响 Go 包回归测试 `go test ./internal/storage ./internal/enrichment ./internal/http`，确认无编译错误、无测试回归且静态 CSS 护栏测试 `TestCSSWideScreenShellAndTokenGuards` 通过。
- [x] 4.2 使用 Playwright 对 `/admin/credits/{id}` 与 `/admin/artists/{id}?view=profile`（覆盖有简介、已搜未找到、未搜索零状态以及多版本切换场景）在 `1280px`、`1920px`、`2560px`、`3840px` 宽屏与 `375px` 移动端视口下进行回归检查，验证 `#app-main` 无右侧异常留白、全页无横向溢出（`scrollWidth <= innerWidth`）、状态徽标与操作按钮无裁切重叠，以及幕后页点击刷新/版本切换后正确回跳留在 `/admin/credits/{id}`。
