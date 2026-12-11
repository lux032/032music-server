# Spec Delta

## ADDED Requirements

### Requirement: 批量专辑水合查询返回生效发行日期
所有通过批量专辑水合路径返回专辑记录的曲库读接口（包括歌手作品集、专辑列表、统一搜索、首页及幕后作品专辑查询）SHALL 填充每张专辑的生效 `releaseDate` 与 `originalReleaseDate` 字段，并遵循与单专辑详情查询一致的覆盖优先级（`user_release_date` 优先于 `release_date`，`user_original_release_date` 优先于 `original_release_date`）。

#### Scenario: 歌手作品集返回各发行记录的完整发行日期与手动覆盖值
- **WHEN** 客户端查询某位歌手的作品集，其中包含带完整标签日期的作品（如 `2026-01-15` 与 `2026-12-01`）以及手动编辑过发行日期的作品
- **THEN** 返回的每条发行记录均携带其生效 `releaseDate`（手动修改优先于扫描标签）与 `originalReleaseDate`，与单专辑详情接口保持一致

#### Scenario: 专辑列表与统一搜索返回专辑发行日期
- **WHEN** 客户端通过 `ListAlbums` 获取专辑分页或通过统一搜索查询匹配专辑，且专辑具有标签日期或用户编辑日期
- **THEN** 水合后的专辑对象对 `releaseDate` 与 `originalReleaseDate` 各自独立遵循「用户编辑覆盖优先于标签值、均缺失时为空字符串」的规则，取值与 `albumByIDSelect` 一致

#### Scenario: 无发行日期的专辑序列化为空字符串
- **WHEN** 被水合的专辑既没有用户编辑日期也没有扫描到的标签日期
- **THEN** 其 `releaseDate` 与 `originalReleaseDate` 保持为空字符串，不报错且不污染其他字段
