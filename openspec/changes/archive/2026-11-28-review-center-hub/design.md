# Design

## Context

详见 [proposal.md](./proposal.md) 的背景与动机。结合代码库现状，设计需要兼顾以下既有约束与事实：

1. **全站壳层与视觉语言**：Web 界面遵循 `DESIGN.md`（中性灰底、1px 细线平面管理卡片无阴影、单一紫色仅用于主操作与选中、浅/深双主题成对令牌），所有管理页共享 `_layout.html` 的侧边栏与 `router.js` PJAX 无刷新导航。
2. **每请求角标开销约束**：`App.chromeFor()` 在每一个管理页请求中被调用（[app.go](file:///workspace/032music-server/internal/http/app.go#L209-L217)），目前仅执行 `PendingWorkReviewTotal()` 的 4 条 `COUNT` 查询。若新增其他队列计数，必须确保单次请求依然是亚毫秒/极低毫秒级的纯聚合查询，绝不可调用 `PendingArtistReviewSplitPages()` 这类会拉取候选列表和角色明细的重型分页函数。
3. **现有专业工作台已高度定制**：`/admin/work-review`（专辑/作品分组、多选批审、AI 推荐勾选）与 `/admin/matches`（身份冲突合并、复合署名内联编辑、头像新旧图视觉网格与异步联网找图队列）已有完备测试与交互，重写成本高且会破坏现有高效交互。
4. **前端现状缺口**：
   - `router.js:328-343` 仅硬编码同步 `a[data-nav="work-review"] .nav-badge` 到 `#sidebar-admin-entry`。
   - `/admin/matches` 的 AI / 冲突筛选与头像状态筛选（`admin.js:1107`）目前只响应前端点击，尚未读取 URL 查询参数进行初始态激活。
   - 受保护无引用作品目前仅渲染在音乐库浏览页 `works.html` 顶部；而 `artist_relation_candidates` 仅保留了早期 Phase 4 表结构与测试夹具，生产链路并无写入，故不纳入总览页占用版面。

## Goals / Non-Goals

**Goals:**
- 先产出高保真可交互静态原型 `prototypes/review-center.html`，在写后端代码前验证三圈布局、角标观感与连续通关交互。
- 构建轻量、与各工作台 100% 同口径的全站审核计数汇总层，支撑侧边栏分级角标、主页提示与 `/admin/review` 总览页。
- 让 `/admin/review` 成为“先批处理减负 -> 再分流清零 -> 审完自动接力下一队列”的审核指挥台，并收编隐蔽小队列。
- 保持所有既有审核子路由（`/admin/work-review`、`/admin/matches`、`/admin/artist-aliases` 等）向后兼容。

**Non-Goals:**
- 不将所有 10+ 种异构审核卡片揉进单一瀑布流列表，不重写作品关联或头像审核的专业交互。
- 不改变既有 AI 预审算法、置信度阈值、合并护栏或数据库表结构（本次不新增表，原则上不需要 schema 迁移）。
- 不把发现页（`/admin/discover`）或运维失败页（缺失文件、分析失败、同步错误）的完整处理流程搬迁到 `/admin/review`——仅在总览提供准确计数与直达链接。

## Decisions

### Decision 1: 三圈分层模型与主角标口径分离

**选择**：将全站需人工关注项明确划分为三圈：
- **第一圈（核心内容审核，计入主角标）**：`AlbumSubjects + TrackSubjects + WorkMatches + SeriesSuggestions + ArtistIdentity + CreditSplits + ArtistAvatars + ArtistAliases`。
- **第二圈（发现与入库确认，总览独立分区展示，不计入核心审核角标）**：发现页「待确认对应（`Mapping`）」、「可能已有（`Possible`）」及获取任务 `state='ATTENTION'`。
- **第三圈（曲库整理与运维异常，仅 >0 时显示，不计入核心审核角标）**：受保护无引用作品、缺失文件、声学分析/AI 打标/响度永久或连续失败数、Last.fm / ListenBrainz 同步错误/失败队列。

**理由**：
- 防止“角标麻木”：用户不逛发现页时，几十个 `Mapping` 推荐对应不应让「管理后台」常年挂红点；磁盘暂时未挂载或个别音频文件分析失败也不应掩盖新入库专辑的待审候选。
- **替代方案**：将所有三圈加总进一个红点（噪音大，用户无法区分“有新元数据要拍板”和“旧文件缺失”）；或完全隐藏二三圈（用户仍会遗漏发现异常与无引用作品）。

### Decision 2: 指挥台（Hub）+ 连续通关，而非单流收件箱

**选择**：`/admin/review` 作为总览指挥台，顶部放高杠杆「快捷减负区」，中部放 5 大核心队列矩阵卡片，点击进入既有专业工作台；各子工作台队列清零时，根据统一的队列优先级顺序展示“下一待审队列”接力按钮。

**理由**：
- 复用 100% 既有工作台的高效批审与视觉对比能力，避免重复维护两套审核表单。
- 借助现有 PJAX 无刷新导航 + URL 筛选直达 + 清零接力引导，跨队列流转体感接近单一工作台。
- **替代方案**：开发全异构的单流逐条审核器（Inbox Feed）——头像网格对比与专辑按作品分组批审会显著降效，且改动面过大。

### Decision 3: 双层存储查询设计（Chrome 极轻计数 vs 总览详细快照）

**选择**：在 `internal/storage/` 新增 `review_hub.go`，拆分为两个粒度：
1. **`PendingCoreReviewCounts(ctx) (CoreReviewCounts, error)`**（供 `chromeFor` 与主页 API 每请求调用）：
   - 复用 `PendingWorkReviewCounts`（4 条走索引的 `COUNT`）。
   - 新增 `PendingArtistIdentityAndCreditCounts(ctx)`：复用 `PendingArtistReviewSplitPages` 相同的 SQL 条件（`artist_match_candidates` 索引驱动 + `compositeExemptArtistIDs` + `flagged_composites`），但只扫描 `(id, name)` 做内存分类计数，**不做**分页切片、候选水合、冲突查询、角色统计与链接拼接。
   - 复用 `PendingArtistImageCandidateCount(ctx)` 与 `SELECT COUNT(*) FROM artist_alias_candidates WHERE status='pending'`。
   - 为避免同口径漂移，抽出共享 SQL 片段供 `PendingArtistReviewSplitPages` 与 `PendingArtistIdentityAndCreditCounts` 共同使用。
2. **`ReviewHubSummary(ctx) (ReviewHubSummary, error)`**（仅在访问 `GET /admin/review` 时调用）：
   - 在核心计数之上，补充卡片细分指标：待审身份冲突数、AI 推荐采纳数、作品关联 AI 推荐/建议拒绝数、`ConvergeableConflictCount`、`CreditHighConfidenceCount`、待审头像中 `replacement` vs `audit_review` 及搜图失败细分、第二圈发现待确认/可能已有/`ATTENTION` 获取数、第三圈无引用作品/缺失文件/流水线失败与同步报错摘要、以及跨模块最近 AI 自动处理撤销记录（合并 `RecentAIAppliedDecisions` 与 `RecentArtistImageAuditActions` 按时间倒序合并展示）。

**理由**：
- 将重查询严格隔离在 `/admin/review` 页面本身，确保普通听歌/浏览页面（调用 `chromeFor`）保持极低延迟。
- 第二圈的 `Discovery` 计数（`Mapping`/`Possible`）若直接跑完整 `ListDiscovery` 在大库下开销较高，因此总览页采用针对 `discovery_bangumi_mappings` / `acquisition_tasks` 的轻量聚合查询（或复用已有的低复杂度计数逻辑），并且当发行组身份未就绪时优雅降级为“曲库补漏未就绪”提示而不报错阻塞总览页。

### Decision 4: 通用多角标 PJAX 同步与 URL 筛选直达

**选择**：
- **模板侧（`_layout.html`）**：为每个带角标的导航项（`#sidebar-admin-entry`、`data-nav="review-hub"`、`data-nav="work-review"`、`data-nav="matches"`、`data-nav="artist-aliases"`）统一渲染 `.nav-badge`（非 0 时渲染）与 `data-badge-key` 属性。
- **脚本侧（`router.js`）**：将硬编码的 `work-review` 同步替换为遍历所有带 `[data-badge-key]` 的元素，从新文档匹配同键值的 `.nav-badge` 并就地更新或移除。
- **筛选直达（`match-review.html` + `admin.js`）**：在 `admin.js` 的工作台初始化逻辑（首次加载与 `032:pjax-applied`）中读取 `URLSearchParams` 的 `ai`（身份页签：`accept` / `reject` / `uncertain` / `conflict`）与 `filter`（头像页签：`unsearched` / `queued` / `not_found` / `replacement` / `failed`），自动调用既有 `applyMatchFilter` / 头像筛选函数；同时允许服务端透传无效参数回退为 `all`。
- **清零连续通关**：在 `Chrome` 或审核页共享 helper 中计算 `NextReviewQueue`（排除当前所在队列，按固定优先级返回第一个非空核心队列的 `{Label, Count, URL}`），供 `work-review.html`、`match-review.html`、`artist-aliases.html` 的零状态区块直接复用。

### Decision 5: 现有 POST 动作的 `returnTo` 安全回跳复用

**选择**：快捷减负区的一键收敛（`/admin/matches/converge-conflicts`）、批量高置信拆分（`/admin/matches/credits/apply-high-confidence`）、AI 预审启动/暂停/恢复/停止（`/admin/ai-review/...`）以及 AI 撤销（`/admin/ai-review/decisions/{id}/revert`、`/admin/matches/images/audit-actions/{id}/revert`）全部复用既有端点，并通过白名单校验的 `returnTo=/admin/review` 回到总览页。

**理由**：无需复制任何业务写路径或 CSRF 校验逻辑，最大化一致性与安全性。

## Risks / Trade-offs

- **[Risk] `chromeFor` 新增 4–5 条 SQL 查询在超大规模曲库下可能带来轻微延迟** → Mitigation：仅执行走索引的纯 `COUNT` 与轻量 ID 扫描（`artist_match_candidates`、`artist_image_candidates`、`artist_alias_candidates`、`artist_relation_candidates` 均有 `status` 相关索引），并补充基准/单测；若后续发现大库下聚合耗时可观测，可在 `Store` 层按需加极短 TTL 或写操作失效的内存缓存。
- **[Risk] 待审身份与复合署名计数口径与 `/admin/matches` 页面数字不一致** → Mitigation：将 `PendingArtistReviewSplitPages` 的筛选 SQL 谓词与复合署名归类逻辑提取为共享函数，并编写存储层对照测试断言 `PendingCoreReviewCounts` 与各子工作台返回总数逐项相等。
- **[Risk] `/admin/review` 上聚合的发现页计数在 RG 身份未就绪（`ErrIdentityNotReady`）时可能报错或产生误导** → Mitigation：检测身份就绪状态，未就绪时第二圈对依赖 RG 的 `Mapping`/`Possible` 显式显示“需先重建发行组身份”，不影响 `ATTENTION` 获取任务和第一/三圈正常展示。
- **[Risk] 既有测试（如 `batch3_ui_test.go`、E2E 测试）可能断言侧边栏角标或首页 `pendingReviewCount` 仅等于作品审核数** → Mitigation：先检查并同步更新相关单测与 E2E 用例，明确新口径为“核心内容审核总计”，当其他核心队列为 0 时天然与旧值兼容。
- **[Risk] 原型评审后用户可能调整三圈归属（例如要求将 `ATTENTION` 获取异常并入红点或新增内联卡片）** → Mitigation：将静态原型 `prototypes/review-center.html` 作为首个交付与评审门禁，在进入后端实现前根据原型反馈回写调整 `specs` / `design`。

## Migration Plan

1. 无数据库 Schema 变更与数据迁移风险，可随时安全回滚。
2. 阶段 1：交付静态交互原型 `prototypes/review-center.html`，供用户试用确认交互与分层口径。
3. 阶段 2：落地存储层聚合计数、HTTP 路由 `/admin/review`、模板与 `router.js`/`admin.js`/`pages.css` 改动，并保留 `/admin/enrichment`、`/admin/works`、`/admin/matches`、`/admin/work-review` 等全部既有路径与兼容入口。
4. 阶段 3：执行 Go 单元测试、计数口径一致性测试与 Playwright E2E 验证（含浅/深双主题与 PJAX 角标刷新）。
