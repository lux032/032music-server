# Design

## Context

变更动机详见 `proposal.md`。在 `internal/storage/browse.go` 中，`Store.hydrateAlbums` 先通过一条 `SELECT ... FROM albums a WHERE a.id IN (...)` 查询加载专辑基础字段，再分维度批量水合流派、格式、曲目数、封面与艺人关联。曲库大多数读路径（`ArtistDiscography`、`ListAlbums`、统一搜索、幕后作品专辑、首页专辑）都经由 `hydrateAlbums` 返回 `Album`，而 `AlbumByID` 和 `ArtistAlbums`（`albumsByIDs`）则使用 `internal/storage/library.go` 中的 `albumByIDSelect`。

`albumByIDSelect` 已经查询并填充了：
- `COALESCE(a.user_release_date,a.release_date,'')` → `Album.ReleaseDate`
- `COALESCE(a.user_original_release_date,a.original_release_date,'')` → `Album.OriginalReleaseDate`

而 `hydrateAlbums` 遗漏了这两列，导致所有批量水合接口返回的 `ReleaseDate` 和 `OriginalReleaseDate` 均为空字符串。

## Goals / Non-Goals

**Goals:**
- 在不增加额外 SQL 查询的前提下，使 `hydrateAlbums` 对 `ReleaseDate` 与 `OriginalReleaseDate` 的填充逻辑与 `albumByIDSelect` 保持一致。
- 通过存储层单元测试覆盖 `ArtistDiscography` 与 `ListAlbums` 的有效日期返回与用户覆盖优先级。

**Non-Goals:**
- 不修改 SQL 排序表达式 `albumReleaseDateSort` 或 `Album` 的 JSON 序列化字段名/标签。
- 不涉及任何 Web UI 模板或样式文件修改（纯后端存储与 API 数据补齐）。
- 不将其他仅详情页使用的字段（如 `Review`、`Label`、`CatalogNumber`）加入 `hydrateAlbums`。

## Decisions

### 决策 1：在 `hydrateAlbums` 基础查询中直接补选生效的 `release_date` 与 `original_release_date`
- **方案**：在 `hydrateAlbums` 的 `base` 查询中追加 `COALESCE(a.user_release_date,a.release_date,'')` 与 `COALESCE(a.user_original_release_date,a.original_release_date,'')`，并直接 `Scan` 到 `v.ReleaseDate` 与 `v.OriginalReleaseDate`。
- **理由**：这两列位于已按主键 `IN (...)` 读取的 `albums` 主表上，不会增加任何关联查询或子查询，且与 `albumByIDSelect` 完全同口径。
- **备选方案**：像 `SyncAlbums` 一样把 `albumReleaseDateSort` 写入 `v.ReleaseDate`。不采用，因为 `Album` 结构体本身区分 `ReleaseDate` 与 `OriginalReleaseDate`（与 `albumByIDSelect` 及 `/api/v1/albums/{id}` 契约一致），而 `albumReleaseDateSort` 会把纯年份混入日期串并忽略 `OriginalReleaseDate`；保持与 `albumByIDSelect` 一致可避免 `/api/v1/artists/{id}` 中 `albums[]` 与 `releases[]` 语义分叉。

## Risks / Trade-offs

- [`ListAlbums`、搜索与 `ArtistDiscography` 响应体积轻微增大] → 单张专辑仅多约 20–40 字节，且这两个字段原本就不带 `omitempty`（一直输出 `""`），属于修复已有契约缺失。
- [用户仅修改 `user_release_year` 与标签 `release_date` 年份冲突但未填 `user_release_date`] → 与 `albumByIDSelect` 行为完全一致：`Year` 返回覆盖后的年份（`COALESCE(a.user_release_year,a.release_year,0)`），客户端（如 MusicBridge）已处理年份冲突时的覆盖规则。
