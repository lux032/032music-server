# Proposal

## Why

批量专辑水合函数 `Store.hydrateAlbums` 在查询专辑基础展示字段时漏选了 `release_date` 与 `original_release_date`，导致所有依赖 `hydrateAlbums` 的读接口——尤其是 `GET /api/v1/artists/{id}` 的 `releases[]`（经 `ArtistDiscography`），以及 `ListAlbums`、统一搜索等——即使 SQL 层已按完整生效发行日期排好顺序，序列化返回的 `releaseDate` 与 `originalReleaseDate` 仍始终为空字符串。下游客户端基于 `releases[]` 做日期排序或展示时会退化为仅按年份排序（例如同一年内 1 月作品排在 12 月作品之前）。

## What Changes

- 在 `Store.hydrateAlbums` 的基础查询与 `Scan` 中补充 `Album.ReleaseDate` 与 `Album.OriginalReleaseDate`，采用与 `albumByIDSelect` 一致的覆盖优先级表达式（`COALESCE(a.user_release_date,a.release_date,'')` 和 `COALESCE(a.user_original_release_date,a.original_release_date,'')`）。
- 在存储层单元测试中补充回归断言，验证 `ArtistDiscography` 与 `ListAlbums` 均正确返回生效的 `ReleaseDate`（含手动编辑覆盖）与 `OriginalReleaseDate`。

## Capabilities

### New Capabilities
<!-- 无 -->

### Modified Capabilities
- `library-query-and-search`: 新增规格要求，约束批量专辑水合读路径（歌手作品集、专辑列表、统一搜索及相关浏览查询）与单专辑详情查询保持一致，返回生效的 `ReleaseDate` 与 `OriginalReleaseDate`。

## Impact

- 涉及存储层代码：`internal/storage/browse.go`（`hydrateAlbums`）。
- 涉及测试文件：`internal/storage/artist_discography_test.go`、`internal/storage/album_date_sort_test.go`。
- 涉及 API 响应（仅补齐原本为空字符串的已有字段，无结构或破坏性变更）：`GET /api/v1/artists/{id}`（`releases[]`）、`GET /api/v1/albums`、`GET /api/v1/search`（`albums`）及其他调用 `hydrateAlbums` 的接口。
- 不涉及 Web UI 模板或 CSS 改动。
