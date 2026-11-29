# Proposal

## Why

当前 032 Music Server 在新入库曲目的幕后人员（作曲、作词、编曲、制作人）确认外部身份后虽已触发简介抓取与可选的 AI 联网概括，但存在三个影响可见性与准确率的缺口：
1. 数据库 `artist_biographies` 虽已持久化每个来源的 `found` / `missing` 记录及 `fetched_at`，读取与展示层却过滤掉了全部 `missing` 记录，导致管理员在歌手页和幕后人员页无法分辨“从未搜索过”“已查百科/Last.fm 未收录”还是“已 AI 联网搜索仍无可靠资料”。
2. 幕后人员主详情页 `/admin/credits/{id}` 虽已加载包含简介的 `ArtistDetail`，但模板完全未渲染人物简介卡片与刷新/AI 联网生成操作，必须额外跳转 `/admin/artists/{id}?view=profile` 才能查看或触发。
3. 联网搜索与 VLM 质检共用的身份锚点 `ArtistBiographyAnchor` 仅查询 `album_artists` 与 `track_artists.role IN ('primary','featured')`，导致纯幕后人员在 AI 联网搜简介时缺少代表作曲目、专辑与幕后角色锚点，极易因同名消歧证据不足而落为空结果。

## What Changes

- **基于既有 `artist_biographies` 记录暴露简介搜索状态标识（无需数据库迁移）**
  - 存储层汇总规范艺人及其合并来源在 `artist_biographies` 中的全部记录（同时包含 `found` 与 `missing` 状态、来源与 `fetched_at`），生成结构化搜索状态摘要（例如：未搜索、已查百科/Last.fm 未收录、已 AI 联网检索未找到、已有简介）。
  - 在歌手页（`/admin/artists/{id}`）与幕后人员页（`/admin/credits/{id}`）的简介卡片内统一渲染该状态徽标与对应空状态提示文案，让管理员一目了然是否已执行过搜索、覆盖了哪一层以及最近搜索时间。
- **在幕后人员详情页 `/admin/credits/{id}` 补齐人物简介卡片与闭环操作**
  - 抽取并复用歌手与幕后详情页共享的简介卡片局部模板，在 `/admin/credits/{id}` 的 Hero 与幕后作品之间展示人物简介、搜索状态标识、来源链接、可用版本切换以及「刷新简介」「AI 联网生成」操作按钮。
  - 扩展 `POST /admin/artists/{id}/biographies/refresh` 与 `POST /admin/artists/{id}/biography` 支持经 `safeAdminReturnTo` 校验的 `returnTo` 参数，使在幕后人员页触发刷新、AI 联网生成或切换简介版本后直接回跳 `/admin/credits/{id}` 而非跳离到歌手资料页。
- **补全纯幕后人员的联网搜索身份锚点与检索策略**
  - 扩展 `ArtistBiographyAnchor`（新增幕后角色列表并补充查询 `track_artists.role IN ('composer','lyricist','arranger','producer')` 关联的曲目与专辑，演唱曲目/专辑优先，纯幕后自动回退到幕后作品）。
  - 在 `synthesizeArtistBiographyFromWeb` 中将幕后角色纳入搜索关键词与 LLM 身份核验上下文，避免纯幕后人员仅以 `"<姓名>" music artist bio` 裸搜或因缺少代表作被误判 `sameArtist=false`；同时复用 `ArtistBiographyAnchor` 的头像联网搜图与 VLM 质检自动受益。

## Capabilities

### New Capabilities

- `artist-biography-visibility`: 定义歌手与幕后人员简介检索状态持久化可见性（区分未搜索、百科/Last.fm 已查未收录、AI 联网已查未找到、已有简介）、幕后人员详情页 `/admin/credits/{id}` 简介卡片展示与闭环回跳交互，以及面向纯幕后人员的联网身份锚点与检索消歧行为规范。

### Modified Capabilities

<!-- 本变更引入独立的 `artist-biography-visibility` 能力规格，不修改既有 spec 的既有需求。 -->

## Impact

- **存储层**：[internal/storage/biography.go](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/biography.go)、[internal/storage/identity.go](file:///home/ubuntu/ds-workspace/032music-server/internal/storage/identity.go)（无 SQL schema 迁移，复用 `artist_biographies` 现有字段与索引）。
- **富化与 AI 检索层**：[internal/enrichment/artist_biography_ai.go](file:///home/ubuntu/ds-workspace/032music-server/internal/enrichment/artist_biography_ai.go)（以及间接复用 `ArtistBiographyAnchor` 的头像检索/VLM 质检路径）。
- **HTTP 与模板/样式层**：[internal/http/identity.go](file:///home/ubuntu/ds-workspace/032music-server/internal/http/identity.go)、[internal/http/credit_detail.go](file:///home/ubuntu/ds-workspace/032music-server/internal/http/credit_detail.go)、[internal/http/templates/artist.html](file:///home/ubuntu/ds-workspace/032music-server/internal/http/templates/artist.html)、[internal/http/templates/credit.html](file:///home/ubuntu/ds-workspace/032music-server/internal/http/templates/credit.html)、共享简介卡片局部模板及 [internal/http/assets/pages.css](file:///home/ubuntu/ds-workspace/032music-server/internal/http/assets/pages.css)。
- **外部依赖与兼容性**：无新增第三方依赖，无破坏性 API 变更；既有 `POST /admin/artists/{id}/biographies/refresh` 与 `POST /admin/artists/{id}/biography` 不传 `returnTo` 时保持默认回跳 `/admin/artists/{id}?view=profile`。
