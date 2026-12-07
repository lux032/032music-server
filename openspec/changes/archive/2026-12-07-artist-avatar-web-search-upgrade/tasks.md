# Tasks

## 1. 共享联网搜索路由图片检索扩展 (`internal/websearch`)

- [x] 1.1 在 `internal/websearch` 中新增 `SearchImage`、`SearchResponse` 与可选 `ImageSearcher` 接口（`SearchWithImages`、`SupplementImages`），为 `TavilyKeyRing` 实现 `include_images: true` 与 `include_image_descriptions: true` 解析及安全公网 URL / 占位图过滤，并编写 `go test ./internal/websearch/...` 单元测试覆盖正常返回、字符串/对象两种 `images` 格式、非法 URL 过滤与多 Key 故障转移
- [x] 1.2 在 `RouterClient` 中实现 `SearchWithImages` 与 `SupplementImages`：命中 Tavily 时透传同次图片结果，在 `native_then_search` 策略下支持按需补调 Tavily 图片搜索并复用既有轮询冷却池（无 Tavily Key 或全部不可用时平滑跳过），并补充路由层单测通过 `go test ./internal/websearch/...`

## 2. 网页图片提取、抗防盗链下载与立绘比例升级 (`internal/netfetch`)

- [x] 2.1 升级 `internal/netfetch/page_meta.go`：`maxPageMetaBytes` 提升至 `1 MiB`，支持 `<link rel="image_src">`、`srcset` 最大分辨率选图及 `data-original`/`data-lazy-src` 懒加载属性，放宽 `<img>` 兜底扫描上限，移除 `isLikelyJunkImageURL` 对 `alt` 含 `icon` 的误杀并保留明确徽标/占位拦截，将 `minAvatarAspect` 放宽至 `0.25`，补充单元测试验证大体积 HTML、懒加载、`alt="channel icon"` 与 `0.28`/`0.15` 宽高比边界并通过 `go test ./internal/netfetch/...`
- [x] 2.2 扩展 `internal/netfetch/image.go` 的 `DownloadImage`（或新增带选项函数）支持传入 Origin 级 `Referer` 与偏好 `image/webp,image/jpeg,image/png` 的 `Accept` 请求头，同时严格保持既有 SSRF 与重定向校验，补充单测验证请求头发送与非公网地址拦截并通过 `go test ./internal/netfetch/...`

## 3. 多源搜图引擎、VTuber 规则、Top-K 回退与分阶段诊断 (`internal/enrichment`)

- [x] 3.1 更新 `internal/enrichment/artist_image_ai.go` 的 Tier 3 搜索词、选图规则与身份证据透传：实现「主页优先 -> 候选不足时按需带代表作锚点二次检索」的两段式查询，提高 `imgMaxWebPages`/`imgMaxFlatItems` 上限，将 `artistImageWebSelectSystemPrompt` 与 VLM/Audit 规则对齐以明确放行 VTuber/虚拟歌手/角色企划官方立绘与频道头像，并将选图 Schema 升级为有序 Top-4 `candidates` 数组；同时读取本地已有简介摘要（若存在，截断约 200 字）与 `officialUrls` 传入文本选图、`verifyArtistAvatarWithVLM` 与 `auditExistingArtistAvatar`，并在 `verifyArtistAvatarWithVLM` 中透传候选图来源（`source`、`pageUrl`、`pageTitle`、`selectionReason`）且在 Prompt 中做不可信数据隔离；编写单元测试覆盖 VTuber 查询词、Prompt 规则、两段式回退、Top-K 解析及 VLM/Audit 载荷透传并通过 `go test ./internal/enrichment/...`
- [x] 3.2 实现 Top-K 候选顺延评估、按需 Tavily 图片补检合并与结构化 `WebImageDiagnostic`（覆盖 `search_empty`、`pages_unreachable`、`llm_rejected`、`download_failed`、`quality_rejected`、`vlm_rejected`）及结构化日志；在 `replaceAuditedArtistAvatarOpt` 与 `artist_image_search_queue.go` 中将具体诊断摘要持久化到 `web_search_note`，补充单测验证首候选 403/比例不合/VLM 拒审顺延至次候选以及各失败阶段诊断落库并通过 `go test ./internal/enrichment/...`
- [x] 3.3 实现手动多候选发现与会话级临时预览/采纳机制：在 `Manager` 新增有界 TTL 会话存储 `manualImageSessions` 与 `SearchArtistImageCandidatesNow`（合并结构化源 Deezer/Bangumi/Wikipedia 与增强版联网/图片搜索去重，过滤明确垃圾图并保留最多 4 张中/高置信候选，返回候选列表与诊断），以及 `ManualArtistImageCandidatePreview` 和 `AdoptManualArtistImageCandidate`（校验 token 归属/过期、并发自定义头像/合并保护，直接写入 `artist_image_cache` 且不写入 `artist_image_candidates` 或 `artist_image_rejections`）；补充单元测试验证多源合并、未采纳不污染待审表、采纳不拉黑落选图、跨艺人/过期 token 拒绝及并发自定义头像保护，并通过 `go test ./internal/enrichment/...`

## 4. HTTP 路由与艺人编辑抽屉多候选挑选器 UI (`internal/http`)

- [x] 4.1 在 `internal/http/app.go` 与 `internal/http/artist_image_backfill.go` 中升级 `POST /admin/artists/{id}/image/web-search` 返回 `{found, candidates, diagnostic}`，新增受管理员权限与 CSRF 保护的 `GET /admin/artists/{id}/image/web-search/candidates/{token}/preview`（附 `X-Content-Type-Options: nosniff`）与 `POST /admin/artists/{id}/image/web-search/candidates/{token}/adopt` 端点，并补充 HTTP 集成测试覆盖多候选返回、诊断透出、预览鉴权、采纳成功/过期/冲突场景并通过 `go test ./internal/http/...`
- [x] 4.2 更新 `internal/http/assets/admin.js`、`internal/http/assets/pages.css` 与 `internal/http/templates/artist.html`（按需）：在抽屉 `#artist-image-candidates-box` 中渲染响应式 `.artist-image-web-grid` 多候选卡片网格（预览 `object-position: center top`、尺寸、来源域名、置信度与 AI 说明、基于 `form="artist-image-approve-form"` + `formaction` 的独立「采纳为头像」按钮），同时向后兼容单 `candidate` 旧结构并在无结果时展示具体失败阶段诊断；严格使用 `tokens.css` 既有令牌且保持 `#app-main` 无固定 `max-width`，验证 `go test ./internal/http/...`（含静态 CSS 令牌与宽屏护栏测试）全通过

## 5. 端到端与宽屏/移动端集成回归验证

- [x] 5.1 扩展 Playwright E2E 测试（`tests/e2e/custom-image.spec.js`）覆盖多候选网格展示与选图采纳、无结果时的分阶段中文诊断展示，以及在 `2560px`/`3840px` 宽屏与 `375px` 移动端视口下验证 `#app-main` 全幅无右侧大片留白、抽屉候选网格响应式单/双列切换与全页无横向溢出（`scrollWidth <= innerWidth`），运行全套 Go 后端测试与相关 Playwright 用例全部通过
