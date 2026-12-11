# Tasks

## 1. 在 `hydrateAlbums` 中补齐生效发行日期

- [x] 1.1 修改 `internal/storage/browse.go` 中的 `Store.hydrateAlbums`，在基础专辑查询中追加 `COALESCE(a.user_release_date,a.release_date,'')` 与 `COALESCE(a.user_original_release_date,a.original_release_date,'')` 并扫描至 `v.ReleaseDate` 与 `v.OriginalReleaseDate`；运行 `go test ./internal/storage/...` 验证编译及现有测试通过。
- [x] 1.2 在 `internal/storage/artist_discography_test.go` 与 `internal/storage/album_date_sort_test.go` 中补充回归断言，验证 `ArtistDiscography` 与 `ListAlbums` 均正确填充生效 `ReleaseDate`（含同一年不同月份如 1 月与 12 月，以及用户手动编辑覆盖）与 `OriginalReleaseDate`；运行 `go test ./internal/storage/... -run "TestArtistDiscographyRelationsAndDateOrder|TestAlbumsSortByReleaseDate"` 验证通过。

## 2. 存储层与 HTTP API 回归验证

- [x] 2.1 运行 `go test ./internal/storage/... ./internal/http/...`，确认所有存储层与接口测试全部通过且无回归。
