# Proposal: 单曲曲库移除与文件级屏蔽规则

## Why

当前 032music-server 仅支持在管理后台整张删除专辑（写入 `album_key_rules` 防止重扫复活）以及清理磁盘上已删除的缺失文件，缺乏从专辑内单独移除一首或多首单曲的能力。面对专辑中不需要保留的伴奏（Instrumental / Off Vocal）、广播剧轨或重复音轨，管理员目前只能先手动操作磁盘文件再触发扫描与缺失清理，既破坏了只读媒体库的操作习惯，也缺少可逆的曲库级管理体验。

## What Changes

- 新增独立的文件级单曲屏蔽规则表（`track_delete_rules`，主键 `(library_id, relative_path)`，保存曲目标题、原所属专辑标题与创建时间快照）与单事务单曲删除存储方法 `DeleteTracks`：在不修改或删除磁盘源文件的前提下，从曲库移除选中的单曲及其 `audio_files`，写入文件屏蔽规则，同步递增受影响歌单 `revision`、清理孤儿专辑与歌手/流派、刷新留存专辑的 `disc_count` 与 `release_group`。
- 在管理后台新增单曲移除入口（均受管理员会话与 CSRF 校验保护，带二次确认及「不删磁盘源文件、可在规则页恢复」提示）：
  - 专辑详情页（`/admin/albums/{id}`）：复用现有曲目多选栏新增「从曲库移除所选」批量操作，并在单行菜单补充单首移除；若移除最后一批曲目导致当前专辑被孤儿清理，自动重定向至 `/admin/albums`。
  - 歌曲列表页（`/admin/tracks`）：在歌曲编辑抽屉中提供单首移除入口。
- 将单曲屏蔽规则纳入曲库扫描管道：扫描阶段预加载活跃单曲屏蔽路径并在读标签/音频探针前 O(1) 跳过（同时在 `importTrackTx` 保留兜底校验），统一计入 `skipped` 与 `rule_skipped_files`；常规扫描完成且通过 S1 挂载保护后，自动清理磁盘文件已消失（且父目录非不可读）的僵尸单曲屏蔽规则。
- 扩展规则管理页（`/admin/library/rules`）与控制台总览（`/admin`）：在规则管理页新增「已屏蔽入库的单曲」区块，支持单条与批量解除及可选立即增量扫描，并在控制台概览中纳入单曲屏蔽规则计数。
- 保持对外 REST API 边界：本次不开放 `DELETE /api/v1/tracks/{id}`，仅限管理员后台操作。

## Capabilities

### New Capabilities

- `track-library-deletion`: 定义管理后台单首及批量从曲库移除单曲（不删磁盘源文件）的事务语义、关联数据收尾、空专辑重定向与 Web 管理交互行为。

### Modified Capabilities

- `album-key-rules-management`: 扩展规则全生命周期管理以涵盖单曲文件级屏蔽规则（`track_delete_rules`），包括扫描后对已消失文件的僵尸规则自动清理、规则管理页展示与解除恢复，以及控制台规则概览汇总。
- `library-scanner-pipeline`: 扩展扫描管道以预加载并 O(1) 跳过命中活跃单曲屏蔽规则的文件（兼顾 `importTrackTx` 兜底校验），并沿用 `skipped` / `rule_skipped_files` 记账语义与控制台规则跳过提示。

## Impact

- **数据库迁移与存储层**：新增迁移（`internal/storage/migrations/102_track_delete_rules.sql`）及 `internal/storage/` 下单曲删除、单曲屏蔽规则查询/解除/僵尸清理与导入兜底逻辑。
- **扫描器**：`internal/scanner/scanner.go` 预加载文件屏蔽集合、在 `run()` 分类阶段提前跳过并记账、在 S1 保护后执行单曲僵尸规则清理。
- **管理后台 HTTP 与模板/前端资源**：`internal/http/` 新增单曲移除处理器与单曲规则解除路由；更新 `album.html`、`library.html`、`album-rules.html`、`dashboard.html` 及配套前端交互脚本与样式，遵循 `DESIGN.md` 与宽屏/移动端布局约束。
- **测试**：覆盖存储层事务/孤儿/歌单版本/僵尸清理、扫描器跳过与 S1 保护、HTTP CSRF/权限/空专辑重定向、规则解除重扫及宽屏/移动端 UI 回归测试。
