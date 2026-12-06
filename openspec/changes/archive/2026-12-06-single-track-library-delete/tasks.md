# Tasks

## 1. 数据库迁移与存储层单曲移除/规则管理

- [x] 1.1 新增 SQLite 迁移 `internal/storage/migrations/102_track_delete_rules.sql` 创建 `track_delete_rules` 表（主键 `(library_id, relative_path)`，含 `track_title`、`album_title`、`created_at`），并运行 `go test ./internal/storage -run TestMigrations` 验证迁移在新库与升级路径下均成功应用。
- [x] 1.2 在 `internal/storage` 实现 `ErrTrackSelection`、`DeleteTracksResult` 与单事务 `Store.DeleteTracks(ctx, ids)`（写锁前置、写入 `track_delete_rules` 快照、删除 `audio_files`、递增受影响 `playlists.revision`、删除 `tracks`、执行 `cleanupOrphansSQL`、重算存活专辑 `disc_count`/`work_fingerprint`/`updated_at` 并调用 `refreshAlbumFileReleaseGroupsByIDs`），并编写 `internal/storage` 单元测试覆盖单首删除、批量去重、空/无效 ID 拒绝、歌单版本递增、多碟专辑 `disc_count` 重算与空专辑孤儿清理，运行 `go test ./internal/storage -run TestDeleteTracks` 通过。
- [x] 1.3 在 `internal/storage` 实现 `TrackDeleteRule` / `TrackDeleteRuleKey` 的 `LoadTrackDeleteRulePaths`、`ListTrackDeleteRules`、`CountTrackDeleteRules`、`DeleteTrackDeleteRules`、`PruneStaleTrackDeleteRules`（含 `unreadableDirs` 祖先保护、空发现保护与无过期规则不取写锁），并在 `importTrackTx` 中增加 `track_delete_rules` 兜底拦截返回 `ruleSkipped=true`；编写对应单元测试并运行 `go test ./internal/storage -run "TestTrackDeleteRules|TestImportTrack.*Rule"` 通过。

## 2. 曲库扫描器预过滤与僵尸规则回收

- [x] 2.1 在 `internal/scanner/scanner.go` 的 `run()` 中预加载 `LoadTrackDeleteRulePaths`，在分类阶段早于 `snapshot` 与工作池跳过命中规则的文件（不调用 `readMetadata` / `probe`，计入 `skipped` 与 `ruleSkipped`，仍计入 `discovered` 保持 S1 语义），并在通过 S1 挂载保护且非取消扫描后调用 `PruneStaleTrackDeleteRules` 清理磁盘已消失文件的僵尸规则；编写 `internal/scanner` 流水线测试验证预跳过、计数守恒、并发导入兜底、S1 保护与不可读目录保护，运行 `go test ./internal/scanner` 通过。

## 3. 管理后台路由与规则页整合

- [x] 3.1 在 `internal/http` 注册并实现 `POST /admin/tracks/delete`（管理员会话与 CSRF 校验、支持单个与多个 `track` 参数、`markPipelineStatsDirty()`、以及当 `returnTo` 指向已清理空专辑或孤儿歌手时自动降级重定向至 `/admin/albums` / `/admin/artists/album` / `/admin/credits`）与 `POST /admin/library/rules/tracks/delete`（支持单条/批量解除及 `rescan=1` 立即增量扫描），同步扩展 `albumRulesSummary` 汇总 `TrackDeleteCount`；编写 `internal/http` 路由测试覆盖权限/CSRF 拒绝、单首与批量移除、空专辑重定向、规则解除与重扫，运行 `go test ./internal/http -run "TestAdminDeleteTracks|TestAdminAlbumRules|TestAdminTrackDeleteRules"` 通过。

## 4. Web 管理端界面与交互适配

- [x] 4.1 更新 `internal/http/templates/album.html`、`internal/http/templates/library.html` 及对应前端脚本与样式（`playlist-picker.js` / `browse.js` / `pages.css`）：在专辑详情页 `.playlist-selection` 增加「从曲库移除所选」批量操作并在单行 `...` 菜单补充单首移除，在 `/admin/tracks` 编辑抽屉内增加带分隔线的「从曲库移除」危险操作，所有入口均带清晰二次确认（注明不删磁盘源文件且可在规则管理页恢复），遵循 `DESIGN.md` 令牌与无固定 `max-width` 规范；运行 `go test ./internal/http` 验证模板渲染、静态 CSS 令牌与 `#app-main` 布局护栏全部通过。
- [x] 4.2 更新 `internal/http/templates/album-rules.html` 与 `internal/http/templates/dashboard.html`：在 `/admin/library/rules` 新增「已屏蔽入库的单曲」卡片区块（展示曲名、原专辑、长路径断行、创建时间、单条/批量解除及解除并扫描，以及规范 `.zero-state` 空状态），更新控制台规则概览与规则跳过提示文案以同时涵盖专辑与单曲屏蔽规则；运行 `go test ./internal/http` 验证页面渲染与统计展示无回归。

## 5. 端到端与多视口回归验证

- [x] 5.1 运行全量后端测试 `go test ./...`，验证存储层、扫描器与 HTTP 层无回归且静态 CSS 护栏通过。
- [x] 5.2 使用 Playwright（或浏览器回归脚本）在 `2560px`/`3840px` 宽屏与 `375px` 移动端实测 `/admin/albums/{id}`、`/admin/tracks`、`/admin/library/rules`（含长路径单曲规则与零状态）和 `/admin`，确认无右侧大片留白、无横向溢出（`scrollWidth <= innerWidth`）、批量/单首移除与解除恢复全流程表现正常。
