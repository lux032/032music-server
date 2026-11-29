# Tasks

## 1. 匹配任务在自身改名/合并后不再暂停

- [x] 1.1 `internal/storage/artist_durable_runs.go`：新增包装 `ErrArtistRunState` 的 `ErrArtistRunInputStale`，展示名不一致或歌手已被合并时返回它；`CompleteArtistRunItem` 复制检查点并清空 `ExpectedName`，只校验条目认领。完成标准：`TestCompleteArtistRunItemIgnoresExpectedName` 通过。
- [x] 1.2 `internal/enrichment/manager.go`：自动绑定成功后用改名后的展示名重新锚定检查点；`internal/enrichment/artist_runtime.go`：遇到 `ErrArtistRunInputStale` 时把条目计为「跳过」并继续运行，收尾时任务已被暂停或取消则不再误报错误。完成标准：新增 `TestArtistRuntimeCanonicalRenameDoesNotPauseRun`（修复前在旧代码上复现 `paused / storage_or_runtime_error`，修复后完成且计为匹配）与 `TestArtistRuntimeConcurrentRenameSkipsItemOnly`（并发改名只跳过该条目、不绑定旧证据）通过。

## 2. 反转排序名核验与确定性自动合并

- [x] 2.1 `internal/storage/artist_identity_conflict.go`：`ArtistProfileNameMatches` 接受恰好两段的「姓, 名」排序名反转写法，多逗号不反转。完成标准：`TestArtistProfileNameMatchesReversedSortName` 通过；`TestArtistRunAutoMergesReversedSortNameTaggedIdentity` 验证 `Keisuke Yamasaki` 在耐久任务中被自动合并至 `山崎佳祐`，任务正常完成。

## 3. 带人工核对标记的冲突允许管理员显式合并

- [x] 3.1 `internal/storage/artist_identity_conflict.go` 与 `artist_review.go`：拆分 `CanMerge`（自动/AI，语义不变）与 `CanManualMerge`（管理员），并新增 `RequiresManualReview`；`MergeArtistsForIdentityConflict` 改用 `CanManualMerge`，AI 合并仍使用 `CanMerge`。完成标准：`TestManualReviewConflictAllowsHumanMergeOnly`（AI 合并被拦、人工合并成功）及既有 `TestTaggedMismatchMarksCandidateRequiresManualReviewAndBlocksMerge`、`TestArtistIdentityConflictMergeAndRollback` 通过。
- [x] 3.2 `internal/http/templates/match-review.html` 与 `artist.html`：合并入口改为由 `CanManualMerge` 控制，带人工核对标记时显示核验提示，复用既有 `.conflict-actions` 与对话框结构，不新增 CSS。完成标准：`TestManualReviewIdentityConflictOffersExplicitMerge` 验证审核卡片与歌手页都渲染合并入口和提示、不再显示「当前状态不支持直接合并」，提交后真实合并。
- [x] 3.3 新增 Playwright 用例 `tests/e2e/identity-conflict-merge.spec.js`（独立端口 45452，种子脚本 `scripts/seed_identity_conflict_e2e.go`），在 1280/2560/3840/375 视口核对：冲突卡片、提示与合并按钮可见，卡片不越出视口和卡片边界；1280px 及以上整页无横向溢出，2560/3840 下管理画布居中且宽度不小于 1800px；之后在桌面端经内联二次确认完成合并，卡片消失，合并历史中有记录。完成标准：以独立配置运行该用例通过，并检查各视口截图。375px 整页溢出来自页头既有提示气泡，已在 design.md 记录。

## 4. 全链路回归

- [x] 4.1 运行 `go build ./...`、`go vet ./internal/enrichment/ ./internal/storage/` 和 `go test ./internal/... -count=1` 全部通过（`TestTOTPLoginFlow` 在全量运行中因时间窗口偶发失败过一次，单独重跑和整包重跑均通过，与本变更无关）；GitHub Actions 中 Docker、Go test、Go performance 已通过；`openspec validate fix-artist-run-canonical-pause --strict` 通过。

## Workflow follow-up

- 归档本变更并把 delta spec 同步到 `openspec/specs/artist-identity-canonicalization/spec.md`。
- 另行跟踪：375px 下 `/admin/matches` 页头隐藏提示气泡 `.match-hint-popover` 造成的整页横向溢出。
