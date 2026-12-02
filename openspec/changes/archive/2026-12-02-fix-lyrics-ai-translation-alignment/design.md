# Design

## Context

参见 `proposal.md` 的背景说明。当前 AI 歌词翻译的实现分为两层：

1. **翻译引擎层（`internal/lyricstrans`）**：
   - `Translate` 仅发送非空行，输入格式为无行号纯数组 `{"targetLanguage":"...","lines":[...]}`，由 `ChatClient.Complete`（固定 `temperature: 0`）调用大模型；
   - `parse` 仅提取 `{"lines": []string}`，未返回带类型哨兵错误；
   - `len(out) != len(send)` 与 `parse` 失败均原样重发同一 `user` 载荷，仅 `incompleteLines` 会构造带行号的纠偏载荷；
   - `incompleteLines` 对任意空译文均报错，未区分纯符号/标点行。
2. **HTTP 编排层（`internal/http/lyrics_translation.go`）**：
   - `runLyricsTranslation` 复用 `tagging.ShouldFallback`，只对 `KindAuth`/`KindModel`/`KindRateLimit`/`KindQuota`/`KindServer`/`KindNetwork` 回退到 `tr.FallbackModel`，且日志未输出主模型具体错误。
   - `internal/tagging/llm.go` 将上游 HTTP 400 内容审核拒答归为 `KindBadRequest`，仅将空 `choices`/空 `content`/`refusal` 归为 `KindFiltered`。

本次改动不涉及数据库 schema、外部 HTTP API 契约或 Web 页面布局/CSS（仅更新 `lyrics-translations.html` 中一行辅助说明文案，保持现有 `.admin-wrap`、宽屏断点与模板结构完全不变）。

## Goals / Non-Goals

**Goals:**
- 通过 1-based 显式行号对象数组从根源降低 40~100 行歌词翻译的跳行、合行与错位概率；
- 在保留对齐安全性的前提下，支持对非尾部少量漏行做定向 `id` 补译，避免整首重译；
- 消除 `temperature: 0` 下的原样重试死循环，让所有可恢复的解析/行数/漏译错误都携带明确反馈进入下一轮；
- 允许歌词翻译在主模型输出校验耗尽或触发内容过滤时自动回退至 `FallbackModel`，同时保持通用 `tagging.ShouldFallback` 语义不变。

**Non-Goals:**
- 不修改 `POST /api/v1/tracks/{id}/lyrics/translation` 的请求/响应字段或 `lyrics_translations` 缓存表结构；
- 不改变 `internal/lyricsonline`（网易云/LRCLIB 检索与 `tlyric` 时间轴对齐）的行为；
- 不改变 `tagging.ShouldFallback` 对 AI 打标、AI 审核等其他模块的回退语义；
- 不做分块并发翻译（整首单次翻译可保持歌词上下文与语境连贯性，且 48 行规模单次上下文极小）。

## Decisions

### 1. 带 1-based `id` 的结构化协议 + 兼容纯字符串数组解析
- **选择**：
  - 请求载荷改为 `{"targetLanguage":"...","lines":[{"id":1,"text":"..."}, ...]}`；
  - `json_schema` 要求返回 `{"lines":[{"id":integer,"text":string}, ...]}`；
  - `parse` 使用 `Lines []json.RawMessage` 同时兼容两种输出：
    1. 对象数组（主路径），自定义 `flexLineID` 兼容整型 `32` 与数字字符串 `"32"`；
    2. 纯字符串数组（兼容 `json_object` 降级下忽略字段结构的模型），按位置映射为 `1..len`。
  - 导出 `ErrInvalidOutput` 哨兵错误包装所有 JSON 提取/反序列化失败，便于调用方使用 `errors.Is` 判断。
- **替代方案及取舍**：
  - *方案 B：在纯字符串前加前缀如 `"1: 原文"`* → 模型常把编号保留在译文里需要正则剥离，易误伤以数字开头的歌词；对象 `{id, text}` 通过 `json_schema` 约束更干净可靠。
  - *方案 C：改为 JSON 对象字典 `{"1":"...","2":"..."}`* → OpenAI strict `json_schema` 不允许动态 key（要求 `additionalProperties: false` 且显式枚举 `properties`），无法用于任意行数歌词。

### 2. 区分「安全可定向补译」与「必须整首带反馈重试」
- **选择**：
  对带 `id` 的解析结果按 `1..N` 归类：
  - **严格对齐**：全部 `1..N` 均存在且无重复、无越界 `id` → 直接按 `id` 拼出 `out[0..N-1]`，进入完整性检查；
  - **可安全定向补译（非尾部少量缺行）**：所有返回 `id` 均合法且唯一（无重复、无越界）、最大返回 `id == N`（确保末尾未发生重编号偏移）、且缺失数量 `1 <= missing <= max(3, N/5)` →
    - 保留已对齐的译文，同时对已对齐部分先执行一次完整性检查，合并得到本轮需要补齐/修正的全部 `targetIDs`；
    - 下一轮请求携带完整带 `id` 原文、已对齐译文和明确的 `missingIds` / `linesNeedingTranslation` 提示，允许模型**仅返回待补 `id` 的对象数组**（也兼容模型返回完整 `1..N` 列表），按 `id` 回填后再统一做完整性校验。
  - **不可安全局部补丁（整首带反馈重试）**：
    - 缺失尾部 `id`（例如 `N=48` 但只返回 `1..47`）——无法排除前文跳行后顺延重编号的风险，禁止盲目只补第 48 行，防止静默错位；
    - 出现重复 `id`、越界 `id`、大量缺行（`> max(3, N/5)`）、纯字符串数组长度不等于 `N` 或 JSON 解析失败；
    - 下一轮构造新的 `user` 载荷，明确附带 `previousIssue` / `instruction`（例如：`expected 48 lines (ids 1..48), got 47; missing ids [48]; do not skip vocalizations like "Uh..." or repeated lines`），既提供纠错线索，也打破 `temperature=0` 的确定性复现。
- **重试上限**：保持单模型 `maxParseRetries = 2`（1 次初始请求 + 1 次带反馈修复/重试），避免在配置 `FallbackModel`（主模型分得一半总超时即 90s）时因过多重试挤占回退时间预算。

### 3. 纯符号行兜底与漏译纠偏的局部回填
- **选择**：
  - 在 `completeness.go` 中增加 `hasLexicalRune(s)`（检查是否含字母或数字）；若某非空原文不含任何字母或数字（如 `"..."`、`"♪"`、`"—"`）且模型输出为空白，直接回填原文 `src` 而不视为漏译。
  - 含字母的短叹词（如 `"Uh..."`）仍要求非空，但在 `systemPrompt` 与修复指令中显式提示：非词汇叹词与重复行必须保留对应 `id`，不可省略或置空，必要时原样返回原文文本。
  - 漏译纠偏响应若为带 `id` 的子集数组且覆盖全部待修正 `id`，直接合并回已对齐的 `out`；若为完整 `1..N` 数组则整体替换。

### 4. 歌词翻译专属回退策略与 HTTP 400 内容过滤归类
- **选择**：
  - 在 `internal/tagging/llm.go` 的 `completeOnce` 中优先检查 `refusal` 与内容过滤类 `finish_reason`（如 `content_filter`、`safety`、`recitation`、`prohibited_content`），即使 HTTP 200 带有非空内容也归类为 `KindFiltered`；同时在 `classify` 中为 HTTP 400 增加高置信度内容审核错误识别（精确错误码与显式安全拦截文案，避免误伤 `safety_settings` 等普通参数错误），归类为 `KindFiltered`（不改变 `tagging.ShouldFallback`，因此 AI 打标行为不变）。
  - 在 `internal/http/lyrics_translation.go` 中新增 `shouldFallbackLyricsTranslation(ctx, model, fallback, err)`：
    - 复用 `tagging.ShouldFallback(ctx, model, fallback, err)`；
    - 额外在 `ctx.Err() == nil && fallback != "" && fallback != strings.TrimSpace(model)` 时，对 `lyricstrans.ErrLineMismatch`、`lyricstrans.ErrIncompleteTranslation`、`lyricstrans.ErrInvalidOutput` 以及 `tagging.KindFiltered` 返回 `true`；
    - 触发回退时的 `Warn` 日志附带 `"error", err`，便于排障。
  - 同步更新 `internal/http/templates/lyrics-translations.html` 中后备模型提示语，说明输出校验失败与内容过滤也会触发回退（纯文案调整，零布局/CSS 改动）。

## Risks / Trade-offs

- **旧版模型或第三方中转在 `json_object` 模式下不遵循 `{id, text}` 对象格式** → 解析器兼容纯字符串数组 `{"lines":[...]}` 及字符串化数字 `id`，确保降级路径零退化。
- **对象数组比纯字符串数组略增少量 Token（每行增加 `{"id":N,"text":""}` 约 6~8 token）** → 48 行歌词仅增加 ~350 token，但消除了反复重试 6 次失败的巨额浪费，综合成本更低。
- **定向补译仅在 `max(id) == N` 且无重复/越界时启用，极端情况下若模型在中间跳行又自己补了末尾编号仍可能触发整首重试** → 宁可触发带反馈整首重试，也绝不把错位译文静默写入缓存，优先保证逐行对齐准确度。
- **HTTP 400 内容过滤关键字匹配误判普通参数错误** → 将精确审核错误码与自由文本匹配拆分，自由文本要求显式安全拦截短语（如 `content_filter`、`data_inspection`/`datainspection`、`prohibited_content`、`inappropriate content`、`content_policy`、`safety policy`、`blocked by safety` 等），避免匹配 `Unknown parameter: safety_settings` 一类普通参数错误，且在 `classify` 中置于 `KindFormat` 之后。
