# Tasks

## 1. 静态交互原型先行评审

- [x] 1.1 基于 `DESIGN.md` 令牌与视觉规范制作独立静态 HTML 交互原型 `prototypes/review-center.html`（内置浅/深双主题切换、三圈分层总览、快捷减负条、侧边栏多级角标实时联动、内联艺术家关系处理及单队列清零后的连续通关模拟），并在浏览器中检查页面无控制台报错、浅/深双主题与窄屏布局正常
- [x] 1.2 根据用户对 `prototypes/review-center.html` 的试用反馈确认三圈归属、角标口径与交互细节（已移除生产无写入的「艺术家关系候选」并同步精简原型与规划文档），执行 `openspec validate review-center-hub --strict` 确认规划文档校验通过

## 2. 存储层轻量聚合计数与口径统一

- [x] 2.1 在 `internal/storage/artist_review.go` 提取待审身份与复合署名分类的共享查询逻辑，并在 `internal/storage/review_hub.go` 实现 `PendingCoreReviewCounts`（每请求极轻聚合）与 `ReviewHubSummary`（总览页三圈明细、高置信批处理计数、发现/运维异常摘要及 RG 未就绪降级），补充单元测试验证所有计数与各子工作台返回总数严格一致（运行 `go test ./internal/storage -run TestReviewHub` 通过）

## 3. 全站导航角标、首页提示与通用 PJAX 同步

- [x] 3.1 更新 `internal/http/app.go`（`Chrome` 与 `chromeFor`）、`internal/http/home_api.go`、`internal/http/templates/_layout.html`、`internal/http/templates/home.html` 与 `internal/http/templates/dashboard.html`，将「管理后台」、主页底部及「待审总览」角标统一为核心内容审核总数，为侧边栏各审核子入口补充分级子角标并更新主页链接指向 `/admin/review`；同步更新/补充 HTTP 单元测试覆盖多域汇总与取消上下文降级（运行 `go test ./internal/http -run "TestBatch3|TestHome|TestDashboard|TestReviewBadge"` 通过）
- [x] 3.2 升级 `internal/http/assets/router.js`，按 `data-badge-key` 通用同步桌面侧边栏、移动端「更多」抽屉与 `#sidebar-admin-entry` 上的全部审核角标（支持新增、递减与清零移除），并验证 PJAX 切页后各角标与新文档一致

## 4. 审核中心总览页与隐蔽整理入口互通

- [x] 4.1 注册 `GET /admin/review` 路由并实现 `internal/http/review_hub.go`、`internal/http/templates/review-center.html` 与 `internal/http/assets/pages.css` 样式，实现三圈分层卡片与顶部快捷减负区（一键收敛同 MBID、批量 ≥92% 复合署名拆分、AI 预审状态/启动控制与跨模块可撤销记录汇总），并补充鉴权、渲染、空态与 RG 未就绪降级 HTTP 单测（运行 `go test ./internal/http -run TestReviewHub` 通过）
- [x] 4.2 更新 `internal/http/templates/enrichment-jobs.html` 与 `internal/http/templates/works.html`，增加与 `/admin/review` 的互通入口同时保持既有路由与操作兼容，并运行对应 HTTP 测试验证无回归（运行 `go test ./internal/http -run "TestEnrichment|TestWork"` 通过）

## 5. 筛选参数直达与清零连续通关引导

- [x] 5.1 在 `internal/http/identity.go`、`internal/http/templates/match-review.html` 与 `internal/http/assets/admin.js` 中为待审身份（`ai=accept|reject|uncertain|conflict`）与待审头像（`filter=unsearched|queued|not_found|replacement|failed`）补齐 URL 查询参数初始筛选同步（兼容首次加载与 `032:pjax-applied` 事件，非法参数优雅回退 `all`），补充 HTTP 单测验证直达链接与筛选状态（运行 `go test ./internal/http -run "TestMatchReview|TestArtistReview"` 通过）
- [x] 5.2 实现跨核心队列的 `NextReviewQueue` 辅助计算，并在 `work-review.html`、`match-review.html` 与 `artist-aliases.html` 的零状态区域展示“下一待审队列（名称 + 数量）”主操作与“返回待审总览”链接，补充 HTTP 单测验证单队列清零接力与全部清零状态（运行 `go test ./internal/http -run "TestWorkReview|TestMatchReview|TestArtistAlias|TestReviewNextQueue"` 通过）

## 6. 端到端集成验证

- [x] 6.1 运行全量 Go 测试（`go test ./...`）确认无回归，并新增 Playwright E2E 测试验证 `/admin/review` 三圈聚合渲染、预设筛选直达 `/admin/matches`、队列清零连续通关引导及 PJAX 多角标实时同步（涵盖浅/深双主题，运行对应 `npx playwright test` 全部通过）
