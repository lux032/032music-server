# Proposal

## Why

开启「自动统一为 MusicBrainz 原文名」后，艺术家匹配任务常常暂停，暂停原因显示为「存储或运行错误」。罗马字署名的歌手（如 `Kouichiro Takahashi`）自动绑定 MBID 时，同一事务会把展示名改成原文名（`高橋浩一郎`）；确定性同 MBID 冲突还会把歌手自动合并走。之后条目收尾时仍核对改名前的名字，把任务自己的写入误判为并发改名，于是整条任务暂停，管理员只能每遇到一个这类歌手就手动「继续」一次。

另外，罗马字署名与 MusicBrainz「姓, 名」顺序的排序名（如 `Yamasaki, Keisuke`）对不上，会被误标为需人工核对：这类冲突既不能自动合并，在审核卡片和歌手页上也只显示「当前状态不支持直接合并」，管理员没有可操作的入口。

## What Changes

- 匹配任务收尾时只校验条目认领，不再要求展示名与匹配开始时一致；任务自己的规范改名或自动合并不再导致暂停。
- 条目自动绑定成功后，以改名后的展示名作为同一条目后续写入（如 Last.fm 次要来源绑定）的基准。
- 真正的并发改名或合并（其他写入方在条目处理期间改动了该歌手）只把该条目计为「跳过」，旧证据不写入，任务继续运行。
- 名称核验接受反转后的 MusicBrainz「姓, 名」排序名，`Keisuke Yamasaki` 可以通过 `Yamasaki, Keisuke` 核验，进而走确定性自动合并和一键收敛。
- `requires_manual_review` 只阻断自动合并与 AI 合并；管理员在审核卡片和歌手页上可以经二次确认直接合并，界面同时提示标签身份未能自动核验一致。复合署名与合并到自身的护栏保持不变。

## Capabilities

### New Capabilities

（无）

### Modified Capabilities

- `artist-identity-canonicalization`：自动合并的名称核验接受反转的「姓, 名」排序名；新增要求：带人工核对标记的身份冲突可由管理员显式合并；新增要求：匹配任务在自身规范改名或自动合并后保持连续运行。

## Impact

- 后端：`internal/storage/artist_durable_runs.go`（条目收尾校验、`ErrArtistRunInputStale`）、`internal/enrichment/artist_runtime.go`、`internal/enrichment/manager.go`、`internal/storage/artist_identity_conflict.go`、`internal/storage/artist_review.go`。
- 模板：`internal/http/templates/match-review.html`、`internal/http/templates/artist.html`（复用既有冲突操作结构，不新增 CSS）。
- 测试：enrichment / storage / http 的 Go 回归测试，以及新增 Playwright 用例 `tests/e2e/identity-conflict-merge.spec.js`（配套种子脚本 `scripts/seed_identity_conflict_e2e.go`）。
- 无数据迁移，无 API 变化。
