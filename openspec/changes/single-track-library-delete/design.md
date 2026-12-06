# Design: 单曲曲库移除与文件级屏蔽规则

## Context

详见 [proposal.md](./proposal.md) 的背景与动机。

当前代码库中与删除及扫描相关的既有约束如下：
- 曲库媒体目录按只读语义对待，所有编辑与删除操作均不触碰磁盘源文件及外挂 `.lrc`。
- 整张专辑删除由 [internal/storage/album_merge.go](../../internal/storage/album_merge.go) 的 `DeleteAlbums` 实现，通过 `album_key_rules(library_id, grouping_key, action='delete')` 防止重扫复活；`album_key_rules` 依赖从标签/目录推导的 `grouping_key`。
- 缺失文件清理由 [internal/storage/missing.go](../../internal/storage/missing.go) 的 `PurgeMissing` 实现，已沉淀单曲删除所需的关联清理模式：删除 `audio_files`、递增受影响 `playlists.revision`、删除 `tracks`（级联清理收藏/播放记录/作品关联/歌词/标签等）、执行 `cleanupOrphansSQL`、对留存专辑调用 `refreshAlbumFileReleaseGroupsByIDs`。
- 扫描器 [internal/scanner/scanner.go](../../internal/scanner/scanner.go) 在 `run()` 中执行单次目录遍历并预加载 `snapshot`（以 `relative_path` 为键），完成分类后通过并发工作池和批量写事务导入，在通过 S1 挂载保护后调用 `PruneStaleDeleteAlbumRules`。
- 管理端规则页 `/admin/library/rules`（[album-rules.html](../../internal/http/templates/album-rules.html)）采用 `.admin-wrap` 宽画布，控制台 `/admin`（[dashboard.html](../../internal/http/templates/dashboard.html)）展示规则摘要并在 `rule_skipped_files > 0` 时提供跳转链接。

## Goals / Non-Goals

### Goals
- 提供安全、可逆、不触碰磁盘源文件的单曲移除能力（单首与批量），避免重扫复活。
- 复用并对齐 `PurgeMissing` 与 `DeleteAlbums` 的数据一致性与孤儿清理保障（歌单版本、留存专辑碟数与发行组、孤儿专辑/歌手/流派、缓存统计失效）。
- 让扫描器在发现阶段以 O(1) 跳过被屏蔽单曲文件，避免无谓标签解析与音频探针开销，并在 S1 保护下自动回收磁盘已消失的僵尸规则。
- 在现有管理端页面（`/admin/albums/{id}`、`/admin/tracks`、`/admin/library/rules`、`/admin`）内自然融入交互，保持全宽屏与移动端布局一致性。

### Non-Goals
- 不提供物理删除或移动磁盘音频文件 / `.lrc` 文件的能力。
- 不开放 `DELETE /api/v1/tracks/{id}` 对外 REST API。
- 不支持跨重命名/移动文件的内容哈希追踪（规则以 `(library_id, relative_path)` 精确绑定，文件被改名或挪动视为新文件；原路径僵尸规则在下一次有效扫描后自动清理）。

## Decisions

### 1. 独立存储表 `track_delete_rules`（而非复用 `album_key_rules`）
- **决策**：新增迁移 `internal/storage/migrations/102_track_delete_rules.sql` 创建 `track_delete_rules` 表：
  ```sql
  CREATE TABLE track_delete_rules (
      library_id INTEGER NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
      relative_path TEXT NOT NULL,
      track_title TEXT NOT NULL DEFAULT '',
      album_title TEXT NOT NULL DEFAULT '',
      created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
      PRIMARY KEY (library_id, relative_path)
  ) STRICT;
  ```
- **理由**：`album_key_rules` 以专辑聚合键 `grouping_key` 为主键，同时承载 `merge`（带 `target_album_id` 外键及 `CHECK` 约束）与 `delete` 语义；单曲屏蔽精确绑定在 `audio_files` 的唯一路径 `(library_id, relative_path)` 上，无需计算 `grouping_key`，也不会与专辑合并规则互相干扰。
- **备选方案**：在 `album_key_rules` 增加 `scope` 字段。弃用原因：需要重建表约束与外键检查，且会把专辑规则的 `PruneStaleDeleteAlbumRules`（目录级判空）与文件级判空逻辑混杂，增加出错面。

### 2. 单事务 `Store.DeleteTracks(ctx, ids []int64)` 与关联收尾
- **决策**：新增 `DeleteTracksResult`（`DeletedTracks`、`DeletedFiles`、`AffectedAlbumIDs`、`DeletedAlbumIDs`）与 `Store.DeleteTracks(ctx, ids)`：
  1. 去重并校验 `ids`（空集合或含非正 ID 返回 `ErrTrackSelection`）。
  2. 调用 `s.beginWrite(ctx)` 获取写事务锁（遵循项目先取写锁再读的约束）。
  3. 查询目标 `tracks`（左连接 `albums` 与 `audio_files`）：若没有任何存在的目标曲目，返回 `ErrTrackSelection`。
  4. 为每条关联的 `audio_files` 记录（允许一首曲目存在一条或多条文件记录）`INSERT ... ON CONFLICT(library_id, relative_path) DO UPDATE` 写入 `track_delete_rules`，快照保存 `COALESCE(t.user_title, t.title)` 与 `COALESCE(a.user_title, a.title, '')`。
  5. 删除这些曲目对应的 `audio_files` 行（防止被后续扫描标记为 `missing`）。
  6. 递增所有引用了目标曲目的 `playlists.revision` 与 `updated_at`（与 `PurgeMissing` 一致）。
  7. 删除目标 `tracks` 行（触发外键 `ON DELETE CASCADE` 清理收藏、播放进度、歌单条目、作品关联、歌词绑定、AI 标签、音频特征等）。
  8. 事务内执行 `cleanupOrphansSQL`，清理因此失去全部曲目的空专辑、孤儿歌手与孤儿流派。
  9. 查询哪些 `affectedAlbumIDs` 仍然存活：
     - 对存活专辑重算 `disc_count = MAX(1, COALESCE((SELECT MAX(disc_number) FROM tracks WHERE album_id=?), 1))`，清空 `work_fingerprint = NULL` 并刷新 `updated_at`；
     - 调用 `refreshAlbumFileReleaseGroupsByIDs(ctx, tx, surviving)` 同步发行组信息。
  10. 提交事务并返回结果；若 `DeletedAlbumIDs` 非空，HTTP 处理器据此判断当前所在专辑详情页是否需要跳回 `/admin/albums`。
- **备选方案**：仅标记 `audio_files.status='hidden'` 而不删 `tracks`。弃用原因：项目中大量查询与聚合（歌单、搜索、推荐、统计、作品关联）未过滤 `hidden` 状态，容易造成多处漏改与计数偏差；直接删除曲目并由独立规则表拦截重扫与 `DeleteAlbums` 完全同构，零查询侵入。

### 3. 扫描器 O(1) 预过滤 + `importTrackTx` 兜底 + 僵尸规则自动清理
- **决策**：
  - **预加载**：在 `scanner.Manager.run()` 加载 `snapshot` 的同时调用 `m.store.LoadTrackDeleteRulePaths(ctx, m.library.ID)` 获取 `map[string]struct{}`（键为 `relative_path`）。
  - **分类阶段提前跳过**：遍历 `discovered.files` 时，在 `statErr` 检查之后、`snapshot` 比对之前检查 `df.rel` 是否命中屏蔽集合；命中则不加入 `toImport` 与 `seenRel`，直接 `skipped++`、`ruleSkipped++` 并调用 `flushProgress(df.rel)`。此举免除对已屏蔽单曲的标签读取和 ffprobe 开销。
  - **导入层兜底**：在 [internal/storage/library.go](../../internal/storage/library.go) 的 `importTrackTx` 中（`lookupAlbumKeyRule` 之前或之后）查询 `track_delete_rules(library_id, relative_path)`；命中同样返回 `ruleSkipped = true, err = nil`，确保直接调用 `ImportTrack` / `ImportTrackBatchDetailed` 时规则依然生效。
  - **S1 挂载保护兼容性**：被屏蔽文件仍在磁盘上，因此仍计入 `len(discovered.files)`，且其 `audio_files` 行已被删除不计入 `available`，不会误触发空发现或 >50% 缺失比例保护。
  - **僵尸规则清理**：新增 `Store.PruneStaleTrackDeleteRules(ctx, libraryID, discoveredPaths, unreadableDirs)`，在 `scanner.go` 中紧随 `PruneStaleDeleteAlbumRules`（同处 S1 保护之后、非取消扫描）执行：
    - 若 `len(discoveredPaths) == 0` 或任一 `unreadableDirs` 归一化为 `.` / 空，直接返回不清理；
    - 仅当某条规则的 `relative_path` 不在 `discoveredPaths` 中，且该文件的目录及任意祖先目录均不在 `unreadableDirs` 内时删除；
    - 无过期规则时不获取写锁（先读后按需开写事务，保持与 `PruneStaleDeleteAlbumRules` 一致）。

### 4. 管理端路由、CSRF 与空专辑安全重定向
- **决策**：
  - 新增单曲删除路由：
    - `POST /admin/tracks/delete`（`requireAdmin`，校验 CSRF）：支持同时接收单个或多个 `track` 表单字段（复选框批量提交与单行/抽屉表单复用同一路由）。
    - 解析 `returnTo`（经 `safeAdminReturnTo` 校验，默认 `/admin/tracks`）。
    - 调用 `a.store.DeleteTracks`；成功后调用 `a.markPipelineStatsDirty()`。
    - 参考 `albumBulkReturn` 新增 `trackDeleteReturn(ctx, back)`：若 `back` 指向 `/admin/albums/{albumId}` 且该专辑已被孤儿清理（不存在），则自动降级重定向到 `/admin/albums`；若指向 `/admin/artists/{id}` 或 `/admin/credits/{id}` 且该歌手已因孤儿清理消失，同样降级重定向到对应列表页，避免 PJAX 或浏览器落入 404。
    - Toast 提示清晰告知「已从曲库移除 N 首歌曲（磁盘源文件未删除，可在规则管理页恢复）」；若所属专辑因变空被一并移除，附带提示「所属空专辑已一并移除」。
  - 新增单曲屏蔽规则解除路由：
    - `POST /admin/library/rules/tracks/delete`（`requireAdmin`，校验 CSRF）：接收一个或多个 `trackRule`（格式 `libraryID:relative_path`，使用 `strings.Cut(raw, ":")` 以兼容路径中含冒号），调用 `DeleteTrackDeleteRules`，并支持 `rescan=1` 触发增量扫描，提示文案与现有 `handleDeleteAlbumRules` 保持一致。
  - 控制台概览：扩展 `albumRulesSummary` 增加 `TrackDeleteCount`，`Total()` 返回三类规则之和；`/admin` 规则卡片展示「专辑屏蔽 X · 单曲屏蔽 Y · 合并 Z」及前往 `/admin/library/rules` 的链接。

### 5. Web UI 布局与宽屏/移动端适配策略
遵循 `DESIGN.md`（中性灰层级、1px 无阴影平面管理卡片、单一紫色强调色、危险操作语义色、双主题成对令牌）与 `openspec/specs/web-wide-screen-layout/spec.md`：
- **壳层与宽画布约束**：
  - `/admin/albums/{id}`、`/admin/tracks`、`/admin/library/rules` 与 `/admin` 均保持 `<main id="app-main">` 及页面 `*-main` 根类不设固定 `max-width`，全幅占满侧边栏与右边界之间。
  - `/admin/library/rules` 与 `/admin` 继续使用 `.admin-wrap`（继承 `var(--admin-max)`，常规 `1860px` / `≥1760px` 为 `2040px` 居中宽画布），不引入任何窄单列上限。
- **跨断点适配策略**：
  - **1280px（常规笔记本）**：
    - 专辑页 `.playlist-selection` 工具条保持单行紧凑排布（「全选歌曲」「所选加入歌单」「从曲库移除所选」+ 已选计数），单行 `...` 菜单内新增「从曲库移除」危险操作项（复用菜单纵向栈，不额外增加曲目表格列宽）。
    - `/admin/tracks` 歌曲编辑抽屉内，在「快捷操作」下方或表单底部以 1px 分隔线放置「从曲库移除」危险操作区，避免与保存按钮误触。
    - `/admin/library/rules` 三块规则卡片（已屏蔽专辑、已屏蔽单曲、已合并专辑）沿 `.admin-wrap` 纵向排布，长相对路径使用 `overflow-wrap: anywhere` / `word-break: break-word` 断行，表格容器保留 `.data-table-wrap` 内部可控滚动不外溢。
  - **1920px（常规全高清桌面）**：
    - 专辑详情页保持 `.album-columns` 既有主栏 + 右侧栏布局，工具条按钮组自然左对齐紧凑聚合，已选计数紧随其后；规则管理页按 `1860px` 居中画布展开，单曲规则表展示歌曲名、原专辑、路径、时间与右侧操作列，间距均衡。
  - **2560px / 3840px（2K / 4K 宽屏）**：
    - 管理页 `.admin-wrap` 自动扩展至 `2040px` 居中宽画布；当 `@container app-main (min-width: 1500px)` 时，单曲屏蔽规则表格限制路径列合理可读宽度或通过卡片内信息列弹性配比，确保标题/路径与右侧操作按钮不出现跨屏过度割裂；规则空状态使用 `.zero-state` 规范（不使用被 `base.css` 覆盖的裸图标 `<span>`），全页保证 `scrollWidth <= innerWidth` 且右侧无左偏留白。
  - **≤900px / 375px（移动端）**：
    - 专辑页 `.playlist-selection` 允许 `flex-wrap: wrap` 自动换行，确保「从曲库移除所选」按钮触控目标清晰且不撑破视口；
    - 规则管理页三块卡片回落单列，表格单元格长路径折行且操作按钮可堆叠或紧贴内容，全页无横向溢出（`scrollWidth <= innerWidth`）。
- **二次确认交互**：
  - 单首移除与批量移除均弹出明确确认提示（例如确认弹窗或原生 `confirm` 对齐现有 `browse.js` 专辑删除确认风格），明确说明「仅从曲库移除，不会删除磁盘上的音乐文件；后续可在『曲库屏蔽与合并规则』页解除屏蔽并重新扫描恢复」。

## Risks / Trade-offs

- **[Risk] 相对路径大小写或分隔符不一致导致规则未命中或误清理** → **Mitigation**：全链路统一使用 `scanner` 产出的 slash-normalized `relative_path`（与 `audio_files.relative_path` 完全一致），写入规则时直接从 `audio_files.relative_path` 读取，不重新拼接路径。
- **[Risk] 并发扫描与删除单曲同时发生** → **Mitigation**：`DeleteTracks` 与 `ImportTrackBatchDetailed` 均通过 `beginWrite` 串行化写事务；即使扫描在删除前已将文件放入 `toImport`，提交时 `importTrackTx` 内的 `track_delete_rules` 兜底检查会拦截该文件并返回 `ruleSkipped=true`，杜绝并发复活。
- **[Risk] 扫描目录读取权限临时失败导致误删僵尸单曲规则** → **Mitigation**：`PruneStaleTrackDeleteRules` 复用 `PruneStaleDeleteAlbumRules` 相同的 `unreadableDirs` 前缀保护与 S1 挂载保护，遇到根目录或任意父目录不可读时跳过对应规则清理。
- **[Risk] 批量删除专辑全部曲目时前端停留在已删除的 `/admin/albums/{id}` 触发 404** → **Mitigation**：服务端 `trackDeleteReturn` 检测原专辑是否存在，若已被 `CleanupOrphans` 清理则自动重定向到 `/admin/albums` 并携带清晰提示。

## Migration Plan

1. 应用 SQLite 迁移 `102_track_delete_rules.sql`（纯新增表，无锁表重建，零停机风险，兼容既有备份恢复机制）。
2. 部署包含存储层、扫描器、HTTP 处理器与前端资源更新的新版本。
3. 回滚策略：若需回退，旧版二进制会忽略 `track_delete_rules` 表并按磁盘文件重新导入被屏蔽的单曲，不会丢失任何源文件；若计划永久停留在旧版可按需清空 `track_delete_rules`，若后续再次升级回新版，扫描器在通过 S1 保护后会自动清理与活跃单曲屏蔽规则冲突的重复入库记录（避免误报为 `missing`）。
