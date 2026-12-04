# Proposal

## Why

当歌手简介策略的「目标语言」设为简体中文（`zh-Hans`）且开启 AI 自动翻译时，中文维基百科（`zh.wikipedia.org`）上由港台编者撰写的繁体词条（例如日系歌手「美波」）会因为短语言码同为 `zh` 且信息量达标而被跳过 AI 翻译，并未经繁简归一直接展示到艺人页与后台卡片中，导致前台出现满屏繁体字与港台腔表述。

## What Changes

- 为原生 `zh` 简介引入基于正文叙述的繁体特征检测（剥离括号注音/外文原名与书名号/引号作品名后，以 OpenCC `t2s` 比较差异汉字数与占比），避免大陆简中词条中的日文汉字误触，同时稳定识别繁体及简繁混写词条。
- 调整 `zh-Hans` 目标语言下的 AI 翻译跳过判定（`enrichment` 实时刷新路径与 `storage` `retranslate` 复用缓存重译候选筛选保持同口径）：当原生 `zh` 源具有明显繁体特征时不再跳过 AI 翻译，交由 AI 基于信息量最完整的源版本润色或翻译为自然的大陆简体中文并写入 `ai_translated / zh-Hans`；纯大陆简体 `zh` 源继续零成本跳过。
- 补充 AI 简介翻译系统提示词，明确当源语言与目标语言为同语种不同变体（如繁体中文转简体中文或简体中文转繁体中文）时，除字形转换外还应自然本地化地区习惯用语（如「點閱次數」→「播放量/观看量」），并严格忠实保留全部事实与作品名。
- 在展示读取层增加面向 `zh-Hans` 目标语言的只读 OpenCC `t2s` 兜底：当主展示简介回退到原生 `wikipedia` / `lastfm` 的 `zh` 版本（例如关闭 AI 翻译、AI 失败或旧缓存尚未重译）时自动转换为简体中文展示；数据库中的原始 `wikipedia/zh` 文本、多版本预览折叠区原文与人工手写 `local` 简介均保持原样，不破坏后续重译信号。

## Capabilities

### New Capabilities

（无）

### Modified Capabilities

- `artist-biography-visibility`: 补充简体中文目标语言（`zh-Hans`）下繁体原生 `zh` 简介的 AI 润色触发条件、`retranslate` 复用缓存重译候选一致性，以及原生 `zh` 回退展示时的简体中文兜底行为（不改动人工手写简介与库内原始 `wikipedia/zh` 文本）。

## Impact

- `internal/enrichment/artist_biography_ai.go`：繁体正文检测、跳过判定 `shouldSkipAITranslationForTarget` 及翻译 Prompt 增强。
- `internal/storage/artist_biography_backfill.go`：`retranslate` 模式候选筛选同步复用繁体检测逻辑。
- `internal/storage/biography.go` / `internal/storage/identity.go`：主展示简介选择原生 `zh` 时的 `zh-Hans` 展示层 OpenCC 兜底（跳过人工 `local` 简介，保留 `Biographies` 版本预览原文）。
- `internal/enrichment/artist_biography_ai_test.go`、`internal/storage/artist_biography_backfill_test.go`、`internal/storage/artist_biography_visibility_test.go`：补齐单测覆盖。
- 无数据库 schema 变更，无新增第三方依赖（复用已有 `github.com/longbridgeapp/opencc`），无前端模板或 CSS 改动。
