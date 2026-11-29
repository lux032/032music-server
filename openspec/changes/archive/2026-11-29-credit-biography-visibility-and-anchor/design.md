# Design

## Context

参见 `proposal.md` 了解背景与动机。本变更建立在以下既有架构之上，不改动数据库表结构：

- `artist_biographies`（见 [081_artist_biography_ai.sql](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/migrations/081_artist_biography_ai.sql)）已具备 `(artist_id, source, language, status, fetched_at)` 字段及复合索引 `idx_artist_biographies_artist(artist_id, status, language, source)`，且 [refreshArtistBiographies](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/manager.go#L1250-L1547) 在 `wikipedia` / `lastfm` / `ai_web` 无结果时已持久化 `status='missing'` 行。
- [ArtistDetail](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/identity.go#L757-L846) 已同时被歌手页 [handleArtistPage](file:///home/ubuntu/ds-workspace/032music-server/internal/http/identity.go#L713-L791) 与幕后人员页 [handleCreditArtistPage](file:///home/ubuntu/ds-workspace/032music-server/internal/http/credit_detail.go#L54-L193) 调用。
- 站内安全重定向已有通用校验函数 [safeAdminReturnTo](file:///home/ubuntu/ds-workspace/032music-server/internal/http/admin_client_features.go#L470) 并在全部审核/管理回跳场景复用。
- 联网搜索简介（[artist_biography_ai.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_biography_ai.go)）与头像联网/VLM 质检（[artist_image_ai.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_image_ai.go)）均通过 [ArtistBiographyAnchor](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/biography.go#L150-L191) 加载艺人代表作锚点。

## Goals / Non-Goals

**Goals:**
- 零数据库迁移地从既有 `artist_biographies` 表推导精确的检索状态标识，在歌手页与幕后人员页统一呈现。
- 抽取单一共享简介卡片局部模板服务 `artist.html` 与 `credit.html`，避免两页样式与交互分叉，并打通幕后人员页就地刷新、AI 联网生成与切换版本后的安全回跳。
- 补全 `ArtistBiographyAnchor` 的幕后参与曲目、专辑与幕后角色，使纯幕后人员在 AI 联网搜索简介（及复用同一锚点的头像 AI 检索/VLM 质检）时拥有可靠的代表作消歧依据。

**Non-Goals:**
- 不新增独立异步简介队列或修改 `/admin/matches` 批量「歌手简介补全」的候选范围（保持本变更聚焦可见性、幕后页补齐与锚点质量）。
- 不在 `/admin/credits` 或 `/admin/artists` 列表页增加额外的逐行简介状态徽标或筛选器，避免加重列表页查询与信息密度。
- 不改变 `POST /admin/artists/{id}/biographies/refresh` 未传 `returnTo` 时的既有默认跳转语义。

## Decisions

### 决策 1：从既有 `artist_biographies` 聚合检索状态（无需新增表或列）

在 [internal/storage/biography.go](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/biography.go) 新增查询 `ArtistBiographySearchSummary(ctx, artistID)`，沿与 `ArtistBiographies` 一致的一跳合并继承口径查询 `artist_id=? OR artist_id IN (SELECT id FROM artists WHERE merged_into_artist_id=?)` 的全部记录（含 `found` 与 `missing`），按 `source` 聚合状态与最新 `fetched_at`，并挂载到 `ArtistDetail`：

```go
type ArtistBiographySearchStatus struct {
    State              string // "found" | "web_not_found" | "structured_not_found" | "never"
    LastSearchedAt     string // 最近一次任意源的 fetched_at
    StructuredSources  []string // 已查结构化源，如 ["wikipedia", "lastfm"]
    WebSearchedAt      string // ai_web 记录的最近 fetched_at（若存在）
}
```

状态判定优先级（在 `ArtistDetail` 选中最终 `Biography` 之后计算）：
1. `d.Biography != ""`（含人工 `user_biography`、选中的 `artist_biographies` 行或 `artist_external_profiles.biography` 回退）→ `State = "found"`，`LastSearchedAt` 优先取选中行 `FetchedAt` 或聚合最新时间。
2. `d.Biography == ""` 且存在 `source='ai_web'` 的记录（说明已走完联网检索）→ `State = "web_not_found"`，`LastSearchedAt = WebSearchedAt`（或全局最新时间）。
3. `d.Biography == ""` 且存在 `wikipedia` 或 `lastfm` 的记录（无 `ai_web`）→ `State = "structured_not_found"`，记录 `StructuredSources` 与最新 `fetched_at`。
4. `d.Biography == ""` 且无任何记录 → `State = "never"`。

- **为何不新增 `artist_biography_attempts` 独立表**：`artist_biographies` 的 `status='missing'` + `fetched_at` 本身就是防重复打源的持久化负缓存表，直接复用零迁移、无双写一致性风险，且天然兼容历史已入库数据（升级后立即能看见历史已查过的状态）。
- **替代方案**：在 `artists` 表加 `biography_last_searched_at` 列。拒绝——无法区分仅查百科未收录与已 AI 联网检索，且需要回填历史数据。

### 决策 2：抽离共享局部模板 `_artist_biography.html` 与 `returnTo` 安全回跳

1. **共享局部模板**：新增 `internal/http/templates/_artist_biography.html`，通过紧凑视图上下文（`Artist`、`Title` 如 `"歌手简介"` / `"人物简介"`、`CSRFToken`、`ReturnTo`）统一渲染：
   - 卡片头：标题、简介来源副标题（有简介时）或检索状态徽标（复用 `base.css` 的 `.status-badge` 语义色：`never` 中性、`structured_not_found` / `web_not_found` 弱提示/警告语义、`found` 成功语义）+ 简洁日期（如 `YYYY-MM-DD`），右侧放「刷新简介」与（无简介时）「AI 联网生成」表单按钮。
   - 正文与零状态：
     - `found`：展示原文外链、简介正文、AI 生成提示（`ai_web` 时）与版本切换/预览折叠区；
     - `web_not_found`：「已于 <日期> 执行 AI 联网搜索，未确认到可靠公开资料。可稍后重试，或点击「资料与身份管理」手动编辑简介。」
     - `structured_not_found`：「已检索 <来源>（<日期>），未收录词条，尚未执行 AI 联网搜索。可点击「AI 联网生成」尝试基于公开资料整理。」
     - `never`：「尚未检索人物简介。确认 MusicBrainz 身份后可点击「刷新简介」，或直接点击「AI 联网生成」基于公开资料整理。」
   - 所有表单（刷新简介、AI 联网生成、版本切换、恢复全局优先级）均附带 `<input type="hidden" name="returnTo" value="{{.ReturnTo}}">`。
2. **安全回跳**：
   - [handleRefreshArtistBiographies](file:///workspace/032music-server/internal/http/identity.go#L613-L656) 与 [handleSelectArtistBiography](file:///workspace/032music-server/internal/http/identity.go#L658-L678) 统一通过 `returnTo := safeAdminReturnTo(r.FormValue("returnTo"), artistProfilePath(id))` 解析重定向目标，保持向后兼容同时阻止开放重定向。
   - 幕后人员页 [credit.html](file:///workspace/032music-server/internal/http/templates/credit.html) 在 `.artist-hero` 后、`#credits` 前插入该简介卡片，传入 `Title: "人物简介"` 与 `ReturnTo: .ReturnTo`（即当前 `/admin/credits/{id}` 含筛选与分页的相对 URI）；歌手页 [artist.html](file:///workspace/032music-server/internal/http/templates/artist.html) 传入 `Title: "歌手简介"` 与 `ReturnTo: artistProfilePath .Artist.ID`（或当前页 URI）。

### 决策 3：Web 宽屏与移动端容器布局适配策略

遵循 `DESIGN.md` 与 [web-wide-screen-layout/spec.md](file:///home/ubuntu/ds-workspace/032music-server/openspec/specs/web-wide-screen-layout/spec.md)：

- **壳层与根容器约束**：保持 `#app-main`、`.browser-main`、`.identity-main` 均不设固定 `max-width`（沿用 `pages.css` 中 `.identity-main { max-width: none; }`），确保 `credit.html` 与 `artist.html` 的主内容壳层始终占满侧边栏与视口右边界（或右侧当前播放面板）之间的全部横向空间，并通过静态样式护栏测试 `TestCSSWideScreenShellAndTokenGuards` 验证。
- **各断点布局策略**：
  - **`1280px`（常规桌面）与 `1920px`（全高清桌面）**：`.artist-bio-card` 作为详情页主内容流的全宽 1px 平面卡片（无阴影、纯 `tokens.css` 令牌），位于 Hero 下方与幕后作品/发行目录上方，与下方区块左右对齐；卡片头（`.card-head`）采用横向 Flex 排布，左侧展示标题 + 状态徽标/来源说明，右侧操作按钮组紧凑右对齐。
  - **`2560px` / `3840px`（2K / 4K 宽屏）**：主容器继续铺满可用视口，不引入左对齐窄栏留白；卡片正文（`.artist-bio`）保持单列宽幅可读布局，借助 `@container app-main (min-width: 1400px)` 控制正文行宽上限或保持卡片头标题与操作按钮组的自然对齐间距，避免 4K 宽屏下出现横向溢出或操作按钮视觉漂移过远；在 `credit.html` 中为 `.artist-bio-card` 与下方 `#credits` 保留一致的区块垂直间距（`margin-bottom: 28px` 或纳入统一纵向流容器）。
  - **`≤900px` 平板与 `375px` 移动端**：通过 `@container app-main (max-width: 625px)` 与 `@media (max-width: 900px)` 使 `.artist-bio-card .card-head` 允许纵向换行（`flex-wrap: wrap; gap: 12px;`），状态徽标、来源时间与「刷新简介 / AI 联网生成」按钮自动换行且不互相遮挡裁切；版本切换 `.chip-row` 支持 `flex-wrap: wrap`，保证零横向溢出（`scrollWidth <= innerWidth`）。
- **令牌与选择器隔离**：新增状态徽标样式仅复用 `base.css` 已有 `.status-badge` 及 `tokens.css` 已定义令牌（`--muted`、`--line`、`--surface`、`--success`、`--warning`、`--accent`、`--text-secondary`），不引入未定义 CSS 变量，也不修改 `.zero-state span` 等共享基础选择器。

### 决策 4：扩展 `ArtistBiographyAnchor` 与幕后人员联网搜索策略

1. **存储层锚点补全**（[internal/storage/biography.go](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/biography.go#L31-L191)）：
   - `ArtistBiographyAnchor` 新增 `CreditRoles []string` 字段（收集规范艺人及其合并来源在可见曲目上的去重幕后角色：`composer`、`lyricist`、`arranger`、`producer`，按曲目数降序）。
   - `KnownAlbums` 与 `KnownTracks` 保持**演唱关系优先**（`album_artists` 与 `track_artists.role IN ('primary','featured')`）；若不足上限（尤其是纯幕后人员为 0 条时），补充查询 `track_artists.role IN ('composer','lyricist','arranger','producer')` 且满足 `trackVisibleSQL` / `albumVisibleSQL` 的幕后曲目与所属专辑（按原顺序去重补齐至 6 张专辑 / 8 首曲目）。
2. **检索词与 LLM 上下文增强**（[internal/enrichment/artist_biography_ai.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_biography_ai.go#L447-L597)）：
   - `synthesizeArtistBiographyFromWeb` 构造 `queryParts` 时：
     - 依然优先带入 `anchor.Name` 与首条代表作（`KnownAlbums[0]` 或 `KnownTracks[0]`，此时纯幕后已能命中其参与作品）；
     - 尾部关键词根据角色区分：若艺人仅有幕后角色（无演唱作品且 `len(anchor.CreditRoles) > 0`），拼接可读音乐创作角色词（如 `composer` / `lyricist` / `arranger` / `producer` + `music bio`，替代单一的 `"music artist bio"`）；有演唱作品时保持 `"music artist bio"`。
   - 发送给 LLM 的 `artist` JSON 对象新增 `"creditRoles": anchor.CreditRoles`，并在 `bioWebSynthSystemPrompt` 明确说明 `knownAlbums` / `knownTracks` 可能为该人物作为 `creditRoles`（作曲/作词/编曲/制作人）参与的作品，避免模型把幕后创作者误判为“未演唱该专辑/曲目因而不同人”。
   - **附带收益**：[artist_image_ai.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_image_ai.go) 的头像联网搜图与 VLM 质检直接调用 `ArtistBiographyAnchor`，升级后纯幕后人员也能自动带上代表作锚点。

## Risks / Trade-offs

- **[历史“冷却期跳过”或“未匹配 MBID”的幕后人员在 `artist_biographies` 无记录，会被归类为“未搜索”]** → 这恰好准确反映真实状态（确实没有完成搜索），且卡片内直接提供「AI 联网生成」按钮供管理员一键补搜，不会误导为“已搜过无果”。
- **[纯幕后人员在合辑/原声带中参与的曲目较多，代表作专辑名可能较泛（如 `Original Soundtrack`）导致搜索噪音]** → 在纯幕后锚点回退查询中，优先取可见曲目名（`KnownTracks`）与带较强识别度的专辑名，且在 `synthesizeArtistBiographyFromWeb` 对纯幕后优先用曲目名（当 `KnownTracks` 非空且无个人主唱专辑时）或搭配角色关键词，提高检索精准度。
- **[`credit.html` 顶部新增简介卡片会增加首屏高度，推低「幕后作品」列表]** → 控制卡片内边距紧凑、无简介时压缩为单行提示（不渲染厚重空态大框），有简介时正文限合理阅读行距且版本预览默认折叠在 `<details>` 中，确保首屏仍能迅速看到「幕后作品」。
- **[`ArtistBiographyAnchor` 新增 SQL 查询对纯歌手是否带来额外开销]** → 仅在演唱专辑/曲目未满上限时（纯歌手大多已达上限或按单条索引查询）补充幕后作品，且 `CreditRoles` 查询直接走 `idx_track_artists_artist` / `idx_track_artists_role` 索引，单艺人毫秒级。

## Migration Plan

1. 无需数据库 schema 迁移或数据回填；部署升级后，既有 `artist_biographies` 中的 `found` / `missing` 历史记录立即转化为前端可见的状态标识。
2. 回滚策略：无持久化结构变更，代码级直接回滚即可恢复原状，不影响任何已有简介数据。
