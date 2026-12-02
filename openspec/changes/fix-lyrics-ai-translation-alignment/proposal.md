# Proposal

## Why

线上真实故障显示，部分歌曲（如 DUSTCELL《Void》，共 48 行非空歌词，含独立叹词 `Uh...`、跨行倒装及结尾重复句）在调用 AI 逐行翻译时反复报 `模型返回的行数与原文不一致（原文 48 行，返回 47 行）`；用户连续重试 3 次（累计 6 次模型调用）全部稳定复现同一错误。

根因在于当前实现采用无行号的纯字符串数组收发歌词、遇到行数不一致或 JSON 解析失败时不做任何反馈就以 `temperature=0` 原样重发，且输出校验失败与内容过滤（`KindFiltered`）均不会触发翻译后备模型。需要从协议、重试纠错和回退策略三个层面系统加固 AI 歌词翻译的可靠性。

## What Changes

- **带显式行号的翻译协议与向后兼容解析**：`internal/lyricstrans` 发送给模型的请求与 `json_schema` 改为带 1-based 编号的对象数组 `{"lines":[{"id":1,"text":"..."}]}`，并在解析层兼容 `json_object` 降级场景下模型仍返回纯字符串数组 `{"lines":["..."]}` 或字符串化数字 `id` 的情况。
- **按 `id` 精确对齐、定向补译与带反馈重试**：
  - 当模型返回带 `id` 的结果但遗漏少量非尾部行（例如跳过第 32 行 `Uh...`，但未发生重编号错位）时，保留已对齐译文并仅对缺失 `id` 发起定向补译；
  - 当发生截断、尾部缺行、重复/越界 `id`、纯数组行数不一致或 JSON 解析失败时，重试请求携带明确错误反馈（期望行数、实际返回行数、缺失/异常 `id`），避免在 `temperature=0` 下无意义原样重发；
  - 漏译纠偏（`incompleteLines`）同样采用带 `id` 的结构化上下文，并支持模型只返回待修正 `id` 或返回完整列表两种形式进行安全回填；纯符号/无字母数字行不再因模型置空而整首失败。
- **扩展歌词翻译专属的后备模型回退范围**：在不改变通用 `tagging.ShouldFallback` 语义的前提下，在 `internal/http/lyrics_translation.go` 中为歌词翻译增加专用回退判断——除原有可用性错误外，主模型在重试后仍因 `ErrLineMismatch`、`ErrIncompleteTranslation`、`ErrInvalidOutput` 或内容过滤（`tagging.KindFiltered`）失败且已配置不同的 `FallbackModel` 时，自动切到后备模型尝试并记录失败原因日志。
- **同步管理页后备模型说明文案**：更新 `internal/http/templates/lyrics-translations.html` 中后备模型字段的一行说明文字（不涉及布局或 CSS 调整），准确反映触发回退的错误类型。

## Capabilities

### New Capabilities
- `lyrics-ai-translation`: 定义服务端 AI 歌词逐行翻译的显式行号协议、向后兼容解析、缺失行与漏译的定向修复/带反馈重试、非词汇/纯符号行处理以及歌词翻译后备模型回退行为。

### Modified Capabilities
<!-- 无既有规格的需求变更（online-lyrics-translation-alignment 仅覆盖网易云等在线源自带译文的时间轴对齐）。 -->

## Impact

- **翻译核心包**：`internal/lyricstrans/translate.go`、`internal/lyricstrans/completeness.go`、`internal/lyricstrans/translate_test.go`、`internal/lyricstrans/completeness_test.go`
- **HTTP 接口与回退策略**：`internal/http/lyrics_translation.go`、`internal/http/lyrics_translation_test.go`、`internal/http/lyrics_fallback_test.go`
- **管理页提示文案**：`internal/http/templates/lyrics-translations.html`（仅一行辅助说明文本，无布局/样式改动）
- **外部 API 兼容性**：`POST /api/v1/tracks/{id}/lyrics/translation` 的请求/响应 JSON 格式、缓存哈希与 SQLite 表结构均保持 100% 兼容，无破坏性变更。
