# Design

## Context

详见 `proposal.md` 的背景说明。当前歌手简介链路分布在两个核心包中：

- `internal/enrichment`（[artist_biography_ai.go](file:///workspace/032music-server/internal/enrichment/artist_biography_ai.go)、[manager.go](file:///workspace/032music-server/internal/enrichment/manager.go)）：负责抓取 `wikipedia` / `lastfm` 原文，并通过 `shouldSkipAITranslationForTarget` 决定是否调用 AI 翻译；目前 `normalizeSimplifiedChinese`（基于已引入的 `github.com/longbridgeapp/opencc` `t2s`）仅用于 AI 翻译/联网概括的产出。
- `internal/storage`（[biography.go](file:///workspace/032music-server/internal/storage/biography.go)、[identity.go](file:///workspace/032music-server/internal/storage/identity.go)、[artist_biography_backfill.go](file:///workspace/032music-server/internal/storage/artist_biography_backfill.go)）：负责持久化读写、主展示简介选择 `selectBiography`，以及 `retranslate` 模式的候选预过滤（其内有一份镜像的跳过判定逻辑）。

由于 `internal/enrichment` 已经单向依赖 `internal/storage`，繁体判定与简繁转换逻辑适合下沉为共享辅助函数，保证实时刷新、批量重译与展示层三处口径完全一致。

## Goals / Non-Goals

**Goals:**
- 在 `zh-Hans` 目标语言下，准确识别繁体及简繁混写的原生 `zh` 简介并交由 AI 润色或从更完整的外语源翻译，同时保持纯大陆简体词条（含括号日文原名/书名号日文作品名）零额外 token 跳过。
- 让「复用缓存重译（`retranslate`）」与单艺人刷新/批量补全共享同一份繁体判定逻辑，使存量繁体缓存可零维基请求批量升级为 AI 润色版。
- 在展示层为原生 `zh` 回退提供只读简体兜底，确保已缓存旧数据、关闭 AI 翻译或 AI 失败时前台不再出现满屏繁体，且不破坏库内原文与人工简介。

**Non-Goals:**
- 不在抓取 `zh.wikipedia.org` 时注入 `Accept-Language: zh-cn` 或 `variant=zh-cn`（见下方决策 3）。
- 不修改数据库表结构，不批量改写已持久化的 `artist_biographies` 原始 `wikipedia` / `lastfm` 行。
- 不调整任何 Web 模板或 CSS 布局。
- 不对非中文语言或人工手写 `local` 简介执行自动繁简转换。

## Decisions

### 1. 繁体正文检测与 OpenCC 转换下沉到 `internal/storage` 共享

- **决策**：在 `internal/storage`（如新增 `biography_script.go` 或放在 `biography.go` 同包）维护进程级 `sync.Once` 懒初始化的 OpenCC `t2s` 实例，导出 `ToSimplifiedChinese(text string) string` 与 `HasTraditionalChineseBody(text string) bool`，由 `internal/storage`（`retranslate` 候选筛选、`ArtistDetail` 展示兜底）和 `internal/enrichment`（`shouldSkipAITranslationForTarget`、`normalizeSimplifiedChinese`）共同复用。
- **替代方案**：在 `enrichment` 与 `storage` 各自维护一份正则表达式和 OpenCC 实例。
- **选择理由**：避免 `retranslate` 预过滤与运行时跳过判定漂移（此前 `zh-Hant` 就在两处重复写了特判），同时消除重复加载 OpenCC 词典的内存开销。

### 2. 剥离括号与书名号后再做繁体字占比判定

- **决策**：`HasTraditionalChineseBody(text)` 先用正则剥离成对括号内容（`（...）`、`(...)`）以及书名号/日文书名引号内容（`《...》`、`「...」`、`『...』`），再对剩余正文执行 `t2s` 转换，统计正文总汉字数 `hanCount`（`unicode.In(r, unicode.Han)`）与繁转简发生变化的汉字数 `diffCount`：
  - 若 `hanCount == 0` 或 `diffCount < 3`，判定为 `false`；
  - 若 `diffCount >= 3` 且 `float64(diffCount)/float64(hanCount) >= 0.02`（或 `hanCount < 50` 且 `diffCount >= 3`），判定为 `true`。
- **替代方案**：
  1. 只要 `t2s(text) != text`（差异 `>= 1`）就触发 AI：会被大陆简中词条中的日文原名（如 `米津 玄師`）、作品名（如 `《紅蓮華》`）或人名异体字大量误触。
  2. 所有 `zh` 源在开启 AI 翻译时一律不跳过：会对大量高质量大陆简体词条消耗额外 AI token 与耗时，且违背现有单测对完整简中词条跳过 AI 的预期。
- **选择理由**：剥离括号与书名号后，大陆简中词条中的日文汉字差异归零；而港台繁体或简繁混写词条的正文叙述中高频繁体字（`於`、`並`、`為`、`動畫`、`發行`、`專輯`、`點閱` 等）占比通常在 10%–25%，`>= 3` 字且 `>= 2%` 能在零误判与高召回间取得稳健平衡。

### 3. 保留维基百科原始抓取与库内原生 `zh` 文本，在展示层做只读 OpenCC 兜底

- **决策**：
  - 抓取 `zh.wikipedia.org` 时继续保持不传 `Accept-Language: zh-cn` / `variant=zh-cn`，`artist_biographies` 中的 `wikipedia/zh` 与 `lastfm/zh` 行原样持久化。
  - 在 `storage.ArtistDetail`（[identity.go](file:///workspace/032music-server/internal/storage/identity.go#L850-L878)）完成简介选择后，若非人工手写简介（`!hasLocalBiography`）、目标语言归一化为 `zh-Hans`、且最终主展示简介来自原生 `zh`（`selected.Source` 为 `wikipedia` 或 `lastfm` 且 `selected.Language == "zh"`；或回退到 `Profiles` 中的 `lastfm` 简介且文本为中文），对 `d.Biography` 执行只读 `ToSimplifiedChinese` 转换；`d.Biographies` 版本预览切片保持原始文本。
- **替代方案**：在抓取时带 `Accept-Language: zh-cn` 并在入库前覆盖为简体。
- **选择理由**：维基预转简会把繁体字形提前转掉，却保留「點閱次數」「惟次數已不如以往」等港台腔表达，反而破坏了 `HasTraditionalChineseBody` 触发 AI 润色的信号；只读展示兜底既能让库内既有缓存（如「美波」）发布即显示简体，又保留了原始信号供 `retranslate` 升级为 AI 润色版，且切换 `zh-Hans` / `zh-Hant` 时无损。

### 4. AI 翻译跳过逻辑与 Prompt 增强

- **决策**：
  - `shouldSkipAITranslationForTarget(nativeTarget, best, targetTag)`：当 `normalizeTargetLanguage(targetTag) == "zh-Hans"` 且 `nativeTarget.Language == "zh"` 且 `storage.HasTraditionalChineseBody(nativeTarget.Text)` 为真时，返回 `false`（不跳过 AI 翻译）。
  - `storage.ArtistBiographyBackfillCandidatesForModeAndScope` 的 `retranslate` 预过滤循环中，若 `targetTag == "zh-Hans"` 且 `nativeText` 命中 `HasTraditionalChineseBody`，同样不 `continue` 跳过该候选艺人。
  - `bioTranslateSystemPrompt` 新增一条明确规则：当源文本与 `targetLanguage` 同属中文但分属不同书写/地区变体（如繁体中文转简体中文或简体中文转繁体中文）时，需转换字形并将地区习惯表述自然本地化为目标地区常用百科表达（同时严守不增删事实、保留原作品名或通行译名）。
- **说明**：当 `shouldSkipAITranslationForTarget` 返回 `false` 时，现有 [manager.go](file:///workspace/032music-server/internal/enrichment/manager.go#L1489-L1523) 会自动以 `best`（信息量最完整的源版本）送交 AI——若日文/英文维基比繁体中文维基更完整，AI 直接从更完整的外语源翻译；若繁体中文维基本身最完整，AI 直接对其进行简中本地化润色。

## Risks / Trade-offs

- **[Risk] 极少数原生简介为全简体字但带港台/书面腔（例如 Last.fm 粘贴自已转简的维基页面）不会自动触发 AI 润色** → 发生比例极低；管理员仍可在艺人页点击「刷新简介」或手写人工简介覆盖，不值得为此让所有纯大陆简体维基白跑 AI。
- **[Risk] OpenCC 词典初始化失败（极端运行环境）** → `ToSimplifiedChinese` 与 `HasTraditionalChineseBody` 在 `opencc.New("t2s")` 失败时安全退回原文本/`false`，绝不 panic 或阻断简介展示与补全流程。
- **[Risk] 多版本预览折叠区展示原生 `Wikipedia · zh` 原文与主展示区兜底简体存在字形差异** → 属于预期设计，方便管理员直观看到「原生维基为繁体」与「AI 润色版/主展示区为简体」的对照。
- **[Risk] `storage` 展示层每次读取 `ArtistDetail` 执行 OpenCC 转换的开销** → 仅在未命中 `local`/`ai_translated`/`ai_web` 且回退到原生 `zh` 的单艺人详情读取时触发；单篇数百字 OpenCC 内存转换耗时在亚毫秒级，对接口延迟无感知。

## Migration Plan

- 无需数据库迁移；新版本发布后立即可通过展示层只读兜底使存量繁体缓存以简体展示。
- 如需将存量繁体中文缓存批量升级为 AI 润色版本，管理员可在「匹配与补全」页面选择「复用缓存重译（`retranslate`）」执行一次批量重译（零额外维基百科抓取请求）。
- 回滚安全：代码回滚后 `artist_biographies` 中的原始 `wikipedia/zh` 与已生成的 `ai_translated/zh-Hans` 行均完全兼容旧逻辑。
