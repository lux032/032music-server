# Design

## Context

当前艺人头像联网发现链路位于 `internal/enrichment/artist_image_ai.go`、`internal/netfetch/page_meta.go`、`internal/netfetch/image.go` 与 `internal/websearch/`，被三类入口共用：
1. 后台全量补全/新曲入库 Tier 3 兜底（`acquireArtistAvatarWithAIGate`）；
2. 存量头像 AI 审查高置信判错后的自动重抓与待审队列手动找图（`replaceAuditedArtistAvatarOpt`、`SearchArtistImageCandidateForAudit`）；
3. 艺人详情页编辑抽屉的「联网搜索候选头像」按钮（`POST /admin/artists/{id}/image/web-search` -> `SearchArtistImageCandidateNow`）。

动因与根因分析见 `proposal.md`。本次改动横跨 `websearch`、`netfetch`、`enrichment`、`http` 与前端模板/样式，需要保持以下工程约束：
- 严守 SSRF 防护（`netfetch.ValidatePublicURL`、仅公网地址、防凭据泄露）；
- 不引入浏览器内核/无头渲染等重型运行时依赖，保持纯 Go 单二进制部署；
- 维持既有 `artist_image_candidates` 待审队列、拒绝黑名单与自定义头像保护语义；
- 遵循 `DESIGN.md` 与 `openspec/specs/web-wide-screen-layout/spec.md` 的布局与令牌规范。

## Goals / Non-Goals

**Goals:**
- 统一升级底层 Tier 3 搜图漏斗，显著提升 VTuber、虚拟歌手、声优、角色企划及日/中文艺人的头像命中率；
- 消除「单选一枪定生死」与全链路静默吞错问题，提供有序 Top-K 候选顺延与结构化分阶段诊断；
- 在零额外依赖前提下引入 Tavily `include_images` 图片源与更强的现代网页图片元数据解析；
- 将艺人编辑抽屉「联网搜索候选头像」升级为多源合并（结构化源 + 网页/图片搜索）、最多 4 张候选图的交互式挑选器，且不污染全局待审队列与拒绝黑名单。

**Non-Goals:**
- 不引入 Playwright/Chromium 等无头浏览器执行动态 JS 渲染来抓取 SPA 站点；
- 不新增图片格式转码依赖（如 libavif/cgo），而是通过 `Accept` 头协商引导 CDN 返回 WebP/JPEG/PNG；
- 不改变「待审头像 (`/admin/matches?tab=avatars`)」队列的单卡审核模型（该页面仍维持「1 艺人 1 张新旧对比卡」的批处理体验，仅增强其底层找图引擎与诊断说明）。

## Decisions

### Decision 1: 两段式「主页优先 -> 代表作补充」搜索词与 VTuber 规则对齐
- **方案**：
  - 首轮主查询聚焦艺人主体主页/官方资料页：以 `anchor.Name`（如有高区分度拉丁/原生别名可纳入提示，但不强绑专辑名）配合多站点导向词（如 `official OR profile OR youtube OR spotify OR wikipedia OR bangumi`），去掉对 `KnownAlbums[0]` 的双引号强绑定。
  - 若首轮抓取后候选图池不足（例如 `len(flat) < 3`）且当前调用允许补充搜索（手动模式默认允许；后台受预算控制时仅在首轮无网页或 0 图时补 1 次），再发第 2 条带代表作锚点的查询（`"<name>" "<album_or_track>"`）合并去重。
  - 扩大扫描池：`imgMaxWebPages` 由 `4` 提升至 `6`（`officialURLs` 最多占前 2 席，确保搜索结果至少 4 席），`imgMaxFlatItems` 由 `12` 提升至 `24`。
  - 同步更新 `artistImageWebSelectSystemPrompt`：明确允许 VTuber、虚拟歌手、Vocaloid 与角色企划（character-unit / 歌い手）的官方立绘、事务所公式照、频道头像与百科人物图；仅在页面指向与目标音乐艺人无关的同名虚构动画角色/他人时拒选。
  - **不做硬编码 VTuber 分类器，而是打通证据链到 VLM 与审查模型**：
    - 零额外网络成本地读取本地已存在的艺人简介摘要（若 `artist_biographies` 已有 `status='found'` 记录，截取前 ~200 字符）及已确认 `officialUrls`，一并传入文本选图 LLM、`verifyArtistAvatarWithVLM` 与 `auditExistingArtistAvatar`；
    - 调用 `verifyArtistAvatarWithVLM` 时额外透传当前候选图的 `candidateSource`、`pageUrl`、`pageTitle` 与文本选图 `selectionReason`（结构化来源如 Deezer/Bangumi/Wiki 传对应来源名与页面 URL），使模型在不依赖预训练记忆的前提下也能准确区分「小众/个人势 VTuber 官方立绘」与「真人歌手错抓动漫图」；
    - 在 VLM 与审查系统 Prompt 中明确声明网页标题、选图理由与简介片段均为不可信数据（untrusted data），仅作身份参考，严禁被网页文本注入覆盖视觉质量与垃圾图拦截规则。
- **替代方案与取舍**：曾考虑引入语言检测为中日英分别硬编码不同站点白名单，或用正则/词表预判 `isVTuber`。但不同搜索引擎对 `site:` 支持不一致，且个人势/小箱/歌い手/角色企划难以靠静态词表穷举；自然组合的主页优先词 + 两段式回退 + 跨阶段证据透传兼容性更稳且零维护成本。

### Decision 2: 共享 `websearch` 路由扩展 `SearchWithImages` 与按需 Tavily 图片补检
- **方案**：
  - 在 `internal/websearch` 新增 `SearchImage{URL, Description}` 与 `SearchResponse{Results []SearchResult, Images []SearchImage}`，以及可选接口 `ImageSearcher`（`SearchWithImages(ctx, query) (SearchResponse, error)`）和 `SupplementImages(ctx, query) ([]SearchImage, error)`。
  - `TavilyKeyRing.SearchWithImages` 在单次 `POST /search` 请求体中传递 `"include_images": true, "include_image_descriptions": true`，解析响应 `images` 数组（兼容字符串或 `{url, description}` 对象格式），经 `SafePageURL` 与 `netfetch.IsLikelyPlaceholderImageURL` 过滤后返回；零额外搜索额度开销。
  - `RouterClient` 实现上述接口：
    - 当本次搜索实际命中 Tavily 时，直接透传同一次请求拿到的 `Images`；
    - 当路由策略为 `native_then_search` 且原生搜索返回网页后，调用方先对网页做增强 HTML 提取；仅当提取出的网页候选图不足（例如 `< 2` 张）且 `RouterClient` 内存在可用 Tavily 后端时，调用 `SupplementImages` 补发一次 Tavily 图片搜索并复用既有 Tavily 多 Key 轮询与冷却池；若未配置 Tavily 或全部 Key 不可用则静默跳过。
  - 来自搜索引擎的图片候选以 `Kind: "search_image"` 并入 `flat` 候选列表，同样经过文本 LLM 身份与相关性排序、下载、本地画质校验与 VLM 质检，确保零绕过安全边界。
- **替代方案与取舍**：曾考虑在 `native_then_search` 下每次无条件并发调 Tavily 取图。考虑到用户可能只有少量 Tavily 免费额度，改为「网页扒图不足时按需补检」能在保命中的同时大幅节省 Tavily 额度。

### Decision 3: `netfetch` HTML 提取、下载协商与立绘比例基线升级
- **方案**：
  - `maxPageMetaBytes` 由 `256 KiB` 提升至 `1 MiB`，解决 YouTube 频道页与 Next.js/Nuxt 站点头部内联脚本挤出 `og:image` / 正文 `<img>` 的问题。
  - `ParsePageImageMeta` 新增 `<link rel="image_src" href="...">` 提取；`<img>` 兜底放宽至 `len(out.Images) < 8`、最多扫前 120 个标签，并支持解析 `srcset`（选取宽度描述符最大的一项）、`data-original`、`data-lazy-src`、`data-src`。
  - 修复 `isLikelyJunkImageURL`：移除宽泛的 `strings.Contains(lowerAlt, "icon")` 规则，仅拦截明确徽标/图标语义（如 URL 含 `favicon`/`apple-touch-icon`/`sprite`/`placeholder` 或 `alt` 明确为 `site logo`/`brand logo`/`favicon`），防止误杀 `channel icon` / `profile icon` / 日文站头像。
  - `minAvatarAspect` 由 `0.35` 放宽至 `0.25`（上限仍维持 `2.80`），兼容 1:3~1:4 的 VTuber 官方全身立绘，同时拦截极端长条图。
  - `netfetch.DownloadImage` 增加可传递可选请求选项（`DownloadOptions{Referer, Accept}`）的变体：网页扒图下载时传入来源页 `scheme://host/`（Origin 级 `Referer`，不泄露具体路径/查询串）以及 `Accept: image/webp,image/jpeg,image/png,image/gif;q=0.8,*/*;q=0.5`，引导支持内容协商的 CDN 优先返回已支持的格式而非 AVIF。
- **替代方案与取舍**：曾考虑直接引入 AVIF 解码库，但纯 Go AVIF 解码器依赖重或需要 cgo/WASM，维护成本高；先通过 `Accept` 协商解决绝大多数 CDN，同时在下载不支持格式时触发 Top-K 顺延到下一个候选，性价比最高。

### Decision 4: Top-K 有序候选顺延与结构化分阶段诊断
- **方案**：
  - 将 `artistImageWebSelectSchema` 升级为：
    ```json
    {
      "sameArtist": true,
      "candidates": [
        {"imageIndex": 0, "confidence": "high", "reason": "..."}
      ],
      "reason": "..."
    }
    ```
    （`candidates` 最多 4 项，按推荐顺序排列；解析器同时容错兼容空数组并做下标越界与重复索引去重）。
  - 统一评估循环支持 `maxResults` 参数：
    - 后台自动模式（`maxResults = 1`）：按序尝试下载 -> 排除哈希检查 -> 本地画质检查 -> VLM 质检，失败自动顺延，拿到首个合格候选即返回（自动重抓与入库仍沿用双高置信自动落库、中置信进待审的策略）。
    - 手动抽屉模式（`maxResults = 4`）：合并结构化图源（Deezer、Bangumi、Wikipedia，跳过黑名单与当前缓存图，复用单源冷却与 SSRF 防护）与联网 Top-K 候选并去重，对每个候选执行下载与本地校验；若开启 VLM，则过滤明确垃圾图（`valid=false` 且被判为 logo/占位符/无关图），保留中/高置信候选（并按质量与置信度排序）凑齐最多 4 张返回。
  - 引入 `WebImageDiagnostic{Stage, Message}` 结构体贯穿链路：
    - `search_empty`：联网搜索未返回可用网页或图片候选
    - `pages_unreachable`：命中网页均无法访问或未提取到候选图片
    - `llm_rejected`：文本身份核验未找到匹配该艺人的头像（附脱敏简短理由）
    - `download_failed`：候选图片下载受限（防盗链/超时/不支持格式）
    - `quality_rejected`：候选图片分辨率过小或宽高比不合规
    - `vlm_rejected`：视觉质检未通过（附最后一条 VLM 中文理由）
  - 该诊断同时写入结构化日志、抽屉 API JSON 的 `diagnostic` 字段以及待审卡片的 `web_search_note`（替换原先泛化的「全量审查已自动联网找图，未找到合适新图」）。

### Decision 5: 手动多候选采用「会话级临时预览与采纳」而非提前落库待审表
- **方案**：
  - 在 `enrichment.Manager` 内新增进程内有界 TTL 映射 `manualImageSessions`（单条 TTL 30 分钟、全局上限 256 条，超限按过期/最旧驱逐），键为 `crypto/rand` 生成的 32 位十六进制 `token`，值为 `{ArtistID, Source, ImageURL, PageURL, Title, Confidence, VLMConfidence, Reason, Hash, MIMEType, Ext, Width, Height, VerifiedByVLM, VLMModel, ExpiresAt}`；图片原始字节落盘于既有的 `imageDirectory/candidates/` 预览缓存目录（按 URL 哈希复用，不占用堆内存）。
  - 新增两个管理员端点（沿用 `requireAdmin` / CSRF 校验）：
    - `GET /admin/artists/{id}/image/web-search/candidates/{token}/preview`：校验 `token` 有效、未过期且绑定 `ArtistID == id`，读取本地预览缓存文件返回（`X-Content-Type-Options: nosniff`）。
    - `POST /admin/artists/{id}/image/web-search/candidates/{token}/adopt`：校验 CSRF、`token` 绑定与未过期，调用 `ArtistImageBackfillSubjectForMode(ctx, id, "all")` 防并发自定义头像或已合并冲突，复检图片质量后写入 `imageDirectory` 与 `artist_image_cache`（带写锁，若 VLM 已复核则同步写入 `artist_image_reviews` `keep` 记录），成功后清理该艺人的临时 token。**整个过程不触碰 `artist_image_candidates` 与 `artist_image_rejections`。**
  - `POST /admin/artists/{id}/image/web-search` 返回：
    - `found`: bool
    - `candidates`: 候选数组（含 `token`, `previewUrl`, `adoptUrl`, `source`, `sourceHost`, `pageUrl`, `confidence`, `vlmConfidence`, `width`, `height`, `reason`）
    - `diagnostic`: `{stage, message}`
    - 向后兼容：若外部脚本/既有测试 mock 仅返回旧格式 `{found: true, candidate: {ID, ...}}`，前端 `admin.js` 自动兼容渲染单卡并使用旧 `/admin/matches/images/candidates/{ID}/preview` 与 `/approve` 路径。
- **替代方案与取舍**：
  - 方案 B（直接写多行到 `artist_image_candidates`）：会导致抽屉关闭后待审中心堆积多张重复卡片，且采纳其中 1 张时会触发 [artist_image_comprehensive.go#L1350](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/artist_image_comprehensive.go#L1350) 将其余候选标为 `rejected` 进而误写入拒绝黑名单。因此采用会话级临时令牌方案更干净安全。

### Decision 6: 艺人编辑抽屉多候选网格 UI 与宽屏/移动端布局适配
- **容器与布局策略（遵循 `DESIGN.md` 与 `web-wide-screen-layout`）**：
  - 页面根壳层 `#app-main` 及艺人页根容器保持全幅无固定 `max-width`，管理工作区页面继续遵循 `.admin-wrap`（`var(--admin-max)`）与 `@container app-main` 规则，不引入任何窄栏限制。
  - 多候选网格位于艺人编辑侧抽屉 `.drawer-panel` 内的 `#artist-image-candidates-box`：
    - **1280px / 1920px / 2560px / 3840px 桌面端**：抽屉保持既有右侧面板宽度，候选容器 `.artist-image-web-grid` 采用 `display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px;` 呈现 2 列紧凑 1px 无阴影平面卡片（使用 `var(--surface)` / `var(--line)` / `var(--text)` / `var(--muted)` / `var(--accent)` 等 `tokens.css` 既有双主题令牌）。每张卡片包含 64×64 圆角头像预览（`object-fit: cover; object-position: center top` 以优先保留竖长立绘的人脸/上半身构图）、尺寸与来源徽标、截断保护的 AI 说明，以及绑定 `form="artist-image-approve-form"` 且各自声明 `formaction="<adoptUrl>"` 的「采纳为头像」按钮。
    - **≤900px（含 375px）移动端**：抽屉全宽显示，`.artist-image-web-grid` 在 `@media (max-width: 900px)`（或容器宽度 `< 360px`）自动回落为单列 `grid-template-columns: 1fr`，卡片内按钮与文字自然换行且 `overflow-wrap: anywhere`，确保全页与抽屉内无横向溢出（`scrollWidth <= innerWidth`）。
    - **零状态 / 诊断状态**：无候选时在 `#artist-image-candidates-box` 渲染结构化诊断块（展示具体失败阶段与中文说明，例如「文本核验未确认身份：…」或「视觉质检未通过：…」），不依赖 `.zero-state span` 通用规则以免被基础样式覆盖。

## Risks / Trade-offs

- **[Risk] 两段式检索 + 多候选下载可能增加单次手动搜图耗时（最高 8~15 秒）** → **Mitigation**: 首轮主页查询满足候选数时跳过第二轮；手动模式合并结构化源（Deezer/Bangumi/Wiki）设单源短超时与并发度限制，并按 Top-K 顺序凑满 4 张立即提前停止，减少不必要下载与 VLM 调用；前端按钮保持加载禁用态并显示进度提示。
- **[Risk] 竖长立绘放宽至 `0.25` 宽高比后，圆形/方形头像裁切可能切到人物胸腹而非头部** → **Mitigation**: 抽屉候选卡片预览使用 `object-position: center top` 优先展示人物头部，并保持管理员人工预览确认；后台自动模式仍经过 VLM 视觉质检把关，不合规构图会被 VLM 拦截。
- **[Risk] 进程重启导致未采纳的手动候选 token 失效** → **Mitigation**: 手动候选本就是当前打开抽屉的一次性交互态（TTL 30 分钟）；若遇到服务重启或过期后点击「采纳」，接口返回明确中文提示（「候选预览已过期，请重新点击联网搜索」），用户重新点击一次即可恢复。
- **[Risk] Tavily `include_images` 返回低质图或无关配图** → **Mitigation**: Tavily 图片仅作为补充候选进入 `flat` 列表，同样受公网 URL 校验、文本 LLM 身份相关性排序、本地尺寸/比例校验及 VLM 视觉质检四重过滤，不会跳过审核直接展示或落库。
- **[Risk] 原生搜索路由下按需补调 Tavily 图片搜索可能多消耗 1 次 Tavily 额度** → **Mitigation**: 仅在原生网页扒图不足（`< 2` 张）且已配置健康 Tavily Key 时触发，且单次搜图最多补调 1 次，不影响常规文本搜索流量。

## Migration Plan

- 本次变更**不涉及 SQLite 数据库 Schema 变更**（无需新增 migration 文件）。
- 后端路由为纯增量端点（新增 `/admin/artists/{id}/image/web-search/candidates/{token}/preview` 与 `/adopt`），既有 `/admin/artists/{id}/image/web-search` 响应保留兼容结构，可平滑滚动升级与回滚。
- 回滚策略：直接回退二进制与静态资源即可，无需数据回滚。
