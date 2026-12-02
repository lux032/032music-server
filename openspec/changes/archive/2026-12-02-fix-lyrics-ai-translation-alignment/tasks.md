# Tasks

## 1. 带行号歌词翻译协议与定向恢复（`internal/lyricstrans`）

- [x] 1.1 修改 `internal/lyricstrans/translate.go`，将请求载荷升级为 1-based 带编号对象数组（`{"targetLanguage":"...","lines":[{"id":1,"text":"..."}]}`），同步更新 `schema` 与 `systemPrompt`（明确禁止跳过 `"Uh..."` 等叹词行和重复行），导出 `ErrInvalidOutput`，并使解析器同时兼容带编号对象数组（含字符串化数字 `id` 与乱序返回）及旧版纯字符串数组；运行 `go test ./internal/lyricstrans -run 'TestTranslate'` 验证通过
- [x] 1.2 在 `internal/lyricstrans/translate.go` 实现安全对齐、非尾部少量漏行定向补译（唯一合法 `id` 且含末行 `N` 且 `1 <= 缺失数 <= max(3, N/5)`），以及针对连续尾部缺行（`1..N-1`）、重复/越界 `id`、纯数组行数不一致与无效 JSON 的带反馈整首重试；在 `internal/lyricstrans/translate_test.go` 补充单元测试覆盖 48 行含 `"Uh..."` 中间漏行补译、`1..47` 带反馈整首重试、重复/越界 `id`、畸形 JSON 重试返回 `ErrInvalidOutput`、字符串化/乱序 `id` 及纯字符串数组兼容，并运行 `go test -v ./internal/lyricstrans` 验证通过
- [x] 1.3 更新 `internal/lyricstrans/completeness.go` 与 `internal/lyricstrans/translate.go`，对不含字母数字的纯标点/符号行在模型置空时自动保留原文，并使漏译纠偏支持局部编号补丁回填与完整列表替换；更新并补充 `internal/lyricstrans/completeness_test.go`，运行 `go test -v ./internal/lyricstrans` 验证通过

## 2. 内容过滤归类与歌词翻译回退路由（`internal/tagging`、`internal/http`）

- [x] 2.1 更新 `internal/tagging/llm.go` 的 `ChatClient.classify`，将 HTTP 400 中的常见内容审核拦截响应（`content_filter`、`data_inspection`/`datainspection`、`prohibited_content`、`inappropriate content`、`content_policy`、`safety`）归类为 `KindFiltered`，保持通用 `tagging.ShouldFallback` 语义不变；在 `internal/tagging/tagging_test.go` 补充单元测试并运行 `go test -v ./internal/tagging -run 'TestShouldFallback|TestChatClient'` 验证通过
- [x] 2.2 在 `internal/http/lyrics_translation.go` 新增 `shouldFallbackLyricsTranslation`，使歌词翻译在可用性错误之外，遇到 `lyricstrans.ErrLineMismatch`、`lyricstrans.ErrIncompleteTranslation`、`lyricstrans.ErrInvalidOutput` 及 `tagging.KindFiltered` 时自动回退至 `FallbackModel`（遵循取消上下文及空/同名后备模型保护），并在回退告警日志中附带 `"error", err`；更新 `internal/http/lyrics_translation_test.go` 与 `internal/http/lyrics_fallback_test.go` 覆盖带编号请求以及上述 4 类失败回退场景，运行 `go test -v ./internal/http -run 'TestLyrics'` 验证通过
- [x] 2.3 更新 `internal/http/templates/lyrics-translations.html` 中后备模型的一行辅助说明文案（仅文本调整，不修改布局与 CSS），说明内容过滤与输出校验失败也会自动回退；运行 `go test -v ./internal/http -run 'TestLyrics|TestFallbackSettingsForms|TestAssets'` 验证模板渲染与静态资源护栏通过

## 3. 跨包集成回归验证

- [x] 3.1 运行受影响包的完整测试套件（`go test ./internal/lyricstrans ./internal/tagging ./internal/http`），确认全部通过且无回归

## Workflow follow-up

- 实施完成并通过测试后，运行 `openspec verify` 校验实现与规格一致性。
- 验证通过并确认后，归档 `fix-lyrics-ai-translation-alignment` 并同步主 specs。
