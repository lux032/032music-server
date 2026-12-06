# track-library-deletion Specification

## Purpose

定义管理后台单首及批量从曲库移除单曲的能力，确保在不修改或删除磁盘源文件的前提下持久屏蔽重扫、维护歌单与专辑关联一致性，并提供安全的 Web 管理端交互与重定向体验。

## Requirements

### Requirement: 管理员可单首或批量从曲库移除单曲且不触碰磁盘源文件
系统 SHALL 在单事务中支持按曲目 ID 列表移除一首或多首单曲：为目标曲目关联的每条 `audio_files` 记录按 `(library_id, relative_path)` 写入 `track_delete_rules`（保存曲目标题与原专辑标题快照），删除对应 `audio_files` 与 `tracks` 行，且 SHALL NOT 修改、移动或删除磁盘上的音频文件及外挂 `.lrc` 文件。

#### Scenario: 从多首曲目的专辑中单独移除一首单曲
- **WHEN** 管理员在包含 5 首曲目的专辑中移除第 3 首单曲
- **THEN** 该曲目及其 `audio_files` 记录从数据库移除，其余 4 首曲目与该专辑保持完整，`track_delete_rules` 新增一条对应该文件 `(library_id, relative_path)` 且包含曲名与专辑名快照的屏蔽规则，磁盘原文件保持完好

#### Scenario: 批量移除同一专辑内的多首单曲
- **WHEN** 管理员在专辑详情页勾选多首单曲并提交批量移除（包含重复 ID 时自动去重）
- **THEN** 所有选中的现存单曲在同一写事务中移除并全部写入 `track_delete_rules`，受影响的曲库统计缓存标记失效

#### Scenario: 未选择有效单曲或所选单曲已不存在时安全拒绝
- **WHEN** 请求未提供任何曲目 ID、包含非正整数 ID，或全部所选曲目已不存在
- **THEN** 存储层返回 `ErrTrackSelection` 且不修改任何数据库记录，HTTP 层返回提示并重定向回安全来源页

### Requirement: 移除单曲后自动维护歌单版本、孤儿实体与留存专辑元数据
移除单曲时，系统 SHALL 在同一事务内递增所有包含被移除曲目的 `playlists.revision` 与 `updated_at`，执行孤儿清理以移除失去全部曲目的空专辑、孤儿歌手与孤儿流派，并刷新留存受影响专辑的 `disc_count`、`updated_at`、`work_fingerprint` 与文件级 `release_group` 归属。

#### Scenario: 被移除单曲曾被歌单引用时歌单版本号递增
- **WHEN** 某首单曲存在于用户自定义歌单中并被管理员从曲库移除
- **THEN** 该曲目的歌单条目随外键级联移除，且受影响歌单的 `revision` 严格递增、`updated_at` 刷新

#### Scenario: 移除双碟专辑的整张 Disc 2 后自动重算专辑碟数
- **WHEN** 管理员移除双碟专辑中 Disc 2 的全部曲目而保留 Disc 1 的曲目
- **THEN** 该专辑仍保留在曲库中，其 `disc_count` 重算为 `1`，且留存专辑的 `release_group` 与统计信息同步刷新

#### Scenario: 移除专辑全部剩余曲目时自动清理空专辑与孤儿歌手
- **WHEN** 管理员移除某张专辑内仅剩的最后 1 首（或全部）单曲，且该专辑对应歌手不再被其他曲目或专辑引用
- **THEN** 该空专辑与无引用的孤儿歌手被自动清理，同时所有被移除文件的 `track_delete_rules` 完整保留

### Requirement: 管理后台提供受权限与 CSRF 保护的单曲移除入口及安全重定向
管理后台 SHALL 仅对已认证管理员并通过 CSRF 校验的 `POST /admin/tracks/delete` 请求执行单曲移除（不开放 `DELETE /api/v1/tracks/{id}`）；专辑详情页（`/admin/albums/{id}`）提供批量多选移除与单行菜单移除，歌曲列表页（`/admin/tracks`）提供编辑抽屉单首移除，均包含明确二次确认与可恢复说明；若移除操作导致来源专辑或歌手已被清理，系统 SHALL 自动降级重定向至对应列表页。

#### Scenario: 未登录或缺失无效 CSRF 令牌的请求被拒绝
- **WHEN** 未登录客户端或携带无效 CSRF 令牌的请求提交 `POST /admin/tracks/delete`
- **THEN** 系统返回未认证重定向或 `403 Forbidden`，数据库与规则表保持不变

#### Scenario: 专辑详情页移除最后一首歌后自动回退至专辑列表避免 404
- **WHEN** 管理员在 `/admin/albums/{id}` 页面移除该专辑的最后一首单曲，且表单 `returnTo` 为 `/admin/albums/{id}`
- **THEN** 服务端检测到原专辑已被清理，自动重定向至 `/admin/albums` 并展示移除成功与空专辑已一并移除的提示，不落入 404 错误页

#### Scenario: 宽屏与移动端下专辑页多选移除栏与歌曲抽屉保持无溢出排布
- **WHEN** 管理员在 `2560px`/`3840px` 宽屏与 `375px` 移动端访问 `/admin/albums/{id}` 和 `/admin/tracks` 并展开移除操作
- **THEN** `#app-main` 保持无固定 `max-width` 铺满可用横向空间，专辑页 `.playlist-selection` 在移动端自动换行不裁切「从曲库移除所选」按钮，歌曲编辑抽屉内危险操作区与保存按钮清晰分隔，全页无横向溢出（`scrollWidth <= innerWidth`）
