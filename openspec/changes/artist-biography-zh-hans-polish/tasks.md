# Tasks

## 1. 共享繁体正文检测与 OpenCC 转换基础

- [x] 1.1 在 `internal/storage` 新增共享简繁工具（进程级 `sync.Once` 懒初始化 OpenCC `t2s`，导出 `ToSimplifiedChinese` 与剥离括号 `（...）`/`(...)` 及书名号/引号 `《...》`/`「...」`/`『...』` 后按差异汉字数与占比判定的 `HasTraditionalChineseBody`），并在 `internal/storage` 单元测试中覆盖纯繁体正文（如「美波」样例）、简繁混写正文、纯简体夹杂括号日文原名与书名号日文作品名、以及纯英文/日文边界，验证 `go test ./internal/storage -run TestTraditionalChinese` 通过。

## 2. AI 翻译跳过逻辑、Prompt 与 `retranslate` 候选对齐

- [x] 2.1 更新 [artist_biography_ai.go](file:///workspace/032music-server/internal/enrichment/artist_biography_ai.go)：让 `normalizeSimplifiedChinese` 复用 `storage.ToSimplifiedChinese`；在 `shouldSkipAITranslationForTarget` 中对目标语言为 `zh-Hans` 且 `nativeTarget.Language == "zh"` 命中 `storage.HasTraditionalChineseBody` 的情况返回 `false`；并在 `bioTranslateSystemPrompt` 补充同语种不同变体（繁简转换）自然本地化地区习惯用语的规则；在 [artist_biography_ai_test.go](file:///workspace/032music-server/internal/enrichment/artist_biography_ai_test.go) 新增单测验证繁体 `zh` 触发 AI 润色/最优源翻译、纯简体 `zh`（含括号日文原名和《作品名》）仍跳过 AI，运行 `go test ./internal/enrichment -run "TestBiography|TestArtistBiography"` 通过。
- [x] 2.2 更新 [artist_biography_backfill.go](file:///workspace/032music-server/internal/storage/artist_biography_backfill.go) 中 `ArtistBiographyBackfillCandidatesForModeAndScope` 的 `retranslate` 候选过滤，在 `targetTag == "zh-Hans"` 且原生 `zh` 简介命中 `HasTraditionalChineseBody` 时保留候选而不跳过；在 [artist_biography_backfill_test.go](file:///workspace/032music-server/internal/storage/artist_biography_backfill_test.go) 与 [artist_biography_ai_test.go](file:///workspace/032music-server/internal/enrichment/artist_biography_ai_test.go) 补齐 `retranslate` 候选筛选及零维基请求重译繁体缓存为 `ai_translated / zh-Hans` 的回归测试，验证相关 `go test` 通过。

## 3. 展示层只读简体中文兜底

- [x] 3.1 更新 [identity.go](file:///workspace/032music-server/internal/storage/identity.go) 的 `ArtistDetail`：在非人工简介（`!hasLocalBiography`）且目标语言归一化为 `zh-Hans` 时，对主展示区命中原生 `wikipedia`/`lastfm`（`zh`）或 `Profiles` 回退的中文简介正文执行只读 `ToSimplifiedChinese` 转换，同时保持 `artist_biographies` 落库原文、`d.Biographies` 版本预览文本与人工手写 `local` 简介不被改写，且 `zh-Hant` 目标语言不强转简体；在 [artist_biography_visibility_test.go](file:///workspace/032music-server/internal/storage/artist_biography_visibility_test.go) 补充覆盖上述场景的单测并验证 `go test ./internal/storage -run TestArtistBiography` 通过。

## 4. 端到端回归与规范校验

- [x] 4.1 运行全量相关包测试 `go test ./internal/storage/... ./internal/enrichment/... ./internal/http/...`，确认无回归且所有新增与既有简介用例全部通过。
