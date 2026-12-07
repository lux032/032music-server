# web-search-routing Specification

## Purpose

定义服务端统一联网搜索路由层的行为规范，涵盖 Tavily 网页搜索与正文提取、多 API Key 进程内共享轮询与按状态码自动故障转移、DeepSeek 兼容回退策略、AI 设置中心集中管理与密钥安全脱敏。

## Requirements

### Requirement: 全库联网功能统一收口至共享联网搜索路由
系统 SHALL 将艺术家头像联网兜底与审查重抓、歌手简介联网概括、歌手中文别名补全以及 AI 审核联网补证四个模块统一接入 `internal/websearch` 共享路由层，对外提供一致的 `Search` 与 `Fetch` 接口及安全 URL 校验，且不再在业务模块中维护独立的搜索客户端实现。

#### Scenario: 四大业务模块共用同一套联网配置与轮询状态
- **WHEN** 管理员在 AI 设置中心配置 Tavily 多 Key 后，先后触发头像联网搜图、歌手简介联网、中文别名补全或 AI 审核联网补证
- **THEN** 四个模块均通过进程内共享的 `websearch` 路由器发起请求，并共享同一套 Tavily 轮询游标与 Key 健康冷却状态

#### Scenario: 拒绝非公网或携带凭据的非法网页地址
- **WHEN** 任意调用方向共享搜索路由的 `Fetch` 或结果过滤传入非 `http`/`https` 协议或包含嵌入式账号密码的 URL
- **THEN** 系统拒绝处理该 URL，不向外发起携带敏感凭据或不安全协议的请求

### Requirement: 支持 Tavily 搜索与正文提取并平滑兼容 DeepSeek
系统 SHALL 实现 Tavily 搜索（`POST /search`）与网页提取（`POST /extract`）客户端，复用全局代理配置并支持 `native_then_search`、`tavily_then_deepseek`、`tavily` 与 `deepseek` 四种路由策略；升级后未重新配置时 SHALL 自动兼容既有 DeepSeek 联网密钥与原有路由策略。

#### Scenario: Tavily 搜索与提取返回标准化结果
- **WHEN** 路由策略选择 Tavily 且存在可用 Tavily Key，调用方执行 `Search` 或 `Fetch`
- **THEN** 客户端以 `Authorization: Bearer <key>` 向 Tavily `/search` 或 `/extract` 发起请求，并返回标准化的 `SearchResult` 列表或提取后的网页正文

#### Scenario: Tavily 不可用时按回退策略自动切换至 DeepSeek
- **WHEN** 路由策略为 `tavily_then_deepseek`，且未配置 Tavily Key 或全部 Tavily Key 均处于失效/冷却状态，但已配置有效 DeepSeek 联网 Key
- **THEN** 路由器自动回退调用 DeepSeek 联网接口完成本次搜索或网页读取

#### Scenario: 升级后自动继承原有中文别名模块中的 DeepSeek 密钥
- **WHEN** 历史实例在升级前仅在 `artist_alias_settings.deepseek_key` 中保存过 DeepSeek 联网密钥
- **THEN** 迁移后系统自动保留并继续使用该 DeepSeek 密钥提供联网能力，既有依赖 DeepSeek 联网的模块无需人工重新录入即可正常工作

### Requirement: Tavily 多 Key 进程内共享轮询与自动故障转移
系统 SHALL 将配置的多把 Tavily API Key 组织为进程内共享轮询池，按 Round-Robin 顺序均衡分发请求；当单把 Key 发生限流、额度耗尽、鉴权失败或服务端瞬时异常时 SHALL 按错误类型标记状态并自动切换下一把健康 Key 重试。

#### Scenario: 多把健康 Key 按 Round-Robin 均衡轮询
- **WHEN** 系统配置了 3 把健康 Tavily Key 并连续发起 3 次搜索请求
- **THEN** 轮询池依次将 3 次请求分发至 Key 1、Key 2 与 Key 3，配置未变化时游标在多次业务调用间持续保持

#### Scenario: 单把 Key 触发限流或额度耗尽时自动切往下一把 Key
- **WHEN** 当前选中的 Key 1 返回 HTTP 429（限流）或 HTTP 402/432/433（额度耗尽），而 Key 2 处于健康状态
- **THEN** 轮询池将 Key 1 分别置入短冷却或长冷却状态，并在同一次调用内立即使用 Key 2 重试成功返回结果

#### Scenario: 单把 Key 鉴权失效时隔离该 Key 且不阻断其余健康 Key
- **WHEN** Key 1 在搜索请求中返回 HTTP 401 或 HTTP 403，而 Key 2 处于健康状态
- **THEN** 轮询池将 Key 1 标记为失效（直至管理员重新保存配置），并自动切换至 Key 2 完成请求

#### Scenario: 网页提取因目标站不可访问失败时不误伤健康 Key
- **WHEN** 使用健康 Key 调用 Tavily `/extract` 抓取单个受限或不存在的网页返回目标页读取失败
- **THEN** 系统将该错误视为单页抓取失败返回调用方，而不将该 Key 标记为失效或额度耗尽

#### Scenario: 全部 Key 不可用时返回可识别的汇总状态
- **WHEN** 池内所有 Tavily Key 均处于冷却、额度耗尽或失效状态且无可用回退提供商
- **THEN** 系统返回对应分类错误（全员冷却返回 429 供任务退避，全员耗尽或失效返回 432/401 供任务暂停提示），且不陷入无限重试循环

### Requirement: AI 设置中心集中管理联网搜索并严格脱敏密钥
系统 SHALL 在 AI 设置中心集中提供联网搜索提供商策略、多行 Tavily Key 录入（支持追加、替换、清空与自动去重）、DeepSeek 联网 Key 配置及一键连接测试；页面展示、错误日志与数据库备份恢复 SHALL 严防明文密钥泄露或复活。

#### Scenario: 页面仅展示密钥掩码与健康状态而不回显明文
- **WHEN** 管理员保存多把 Tavily Key 后刷新 `/admin/settings/ai` 页面
- **THEN** 页面展示已配置 Key 总数与每把 Key 的掩码标识及当前健康状态（正常/冷却中/额度耗尽/失效），响应 HTML 与 JSON 中绝不包含任何明文 API Key

#### Scenario: 管理员一键测试联网搜索连通性
- **WHEN** 管理员在 AI 设置中心触发联网搜索连接测试
- **THEN** 服务端使用当前配置的提供商与 Key 发起受控探测并返回脱敏后的状态摘要（成功或各失效/冷却原因），不在提示或日志中输出密钥明文

#### Scenario: 数据库备份恢复保护当前联网搜索密钥不被旧快照覆盖
- **WHEN** 管理员执行数据库快照恢复，且快照中包含与当前实例不同的 `web_search_settings` 密钥记录
- **THEN** 恢复流程保留当前实例的 `tavily_keys_json` 与 `deepseek_key`（若当前为空则保持为空），绝不复活历史备份中的旧联网密钥

### Requirement: 支持复用全局 AI 的 OpenAI 原生联网搜索与来源池校验
当路由策略为 `native_then_search` 且全局 AI 配置（接口地址、API Key、主模型）已填写时，系统 SHALL 直接复用全局 AI 的接口地址、API Key、主模型、代理与共享 RPM 限流配置，通过 OpenAI `/v1/responses` 接口调用 `web_search_preview` 原生联网搜索，并基于服务端真实来源池对输出 URL 执行防幻觉过滤与用量记账。

#### Scenario: 归一化全局接口地址并采集服务端来源池过滤结果
- **WHEN** 全局 AI 接口地址配置为 `https://example.com/v1`、`https://example.com/v1/chat/completions` 或 `https://example.com/v1/responses`，系统发起原生联网搜索，且上游响应在 `web_search_call` 中返回已完成状态与 `action.sources`（或 `open_page`/`find_in_page` 的 `action.url`、`annotations`）
- **THEN** 系统自动向 `https://example.com/v1/responses` 发送携带 `web_search_preview` 工具与 `include: ["web_search_call.action.sources"]` 的请求
- **AND** 将模型输出结果的 URL 规范化（统一小写主机名、去掉 `www.`、尾斜杠及 `utm_*`/`fbclid`/`gclid` 等追踪参数）后与服务端真实来源池比对，仅保留命中来源池且通过安全校验的干净 URL，丢弃模型编造的未命中链接
- **AND** 将 `/v1/responses` 返回的 `input_tokens`、`cached_tokens`、`output_tokens`、`reasoning_tokens` 记入全局 `ai_usage` 统计

#### Scenario: 上游网关拒绝扩展参数时定向降级重试
- **WHEN** 第三方 OpenAI `/v1/responses` 兼容网关因不支持 `include`、`search_context_size` 或 `text.format` 返回 HTTP 400
- **THEN** 系统仅移除被拒绝的扩展参数重试，而不对 `model_not_found`、`invalid_api_key`、`context_length_exceeded` 等非扩展客户端错误重复发起无效降级重试

#### Scenario: 拒绝未真实触发联网搜索的假成功响应
- **WHEN** 上游 `/v1/responses` 返回 HTTP 200，但响应中不包含任何已完成的 `web_search_call` 且未返回任何服务端来源 URL 或引用注解
- **THEN** 系统将该响应判定为未执行真实联网搜索的失败，不采信模型仅凭记忆生成的链接

### Requirement: 原生优先路由支持自动回退、分层网页提取与免搜索密钥就绪
系统 SHALL 在 `native_then_search` 策略下按「模型原生 -> Tavily -> DeepSeek」的顺序执行自动回退；单页提取 SHALL 优先采用 SSRF 安全的本地公网直连抓取以保留真实网页原文；无需额外配置 Tavily 或 DeepSeek 密钥即可在管理端与初始化向导中判定联网搜索已就绪并完成连通性测试。

#### Scenario: 原生搜索失败或有效结果为零时自动回退搜索 API
- **WHEN** 路由策略为 `native_then_search`，同时已配置 Tavily 或 DeepSeek 联网凭据，且原生搜索因接口报错（4xx/5xx/超时）、未触发真实搜索或经来源池过滤后有效结果数为 0 而未返回可用结果
- **THEN** 路由器在同一次调用内自动回退至 Tavily（若可用）或 DeepSeek 完成本次搜索并返回结果

#### Scenario: 端点明确不支持原生搜索接口时短冷却防空转
- **WHEN** 在 `native_then_search` 策略下全局 AI 端点对 `/v1/responses` 返回 HTTP 404 或明确不支持 `web_search_preview` 工具，且已配置回退搜索 API
- **THEN** 路由器在进程内对该端点记录短冷却窗口，窗口内的后续请求直接跳过原生路径走回退引擎，且在管理员重新保存配置或主动触发联网搜索测试时立即清除该冷却状态

#### Scenario: 单页提取优先本地公网直连并按需降级提取器或原生打开页面
- **WHEN** 调用方在 `native_then_search` 策略下对合法公网 URL 调用 `Fetch`
- **THEN** 系统优先通过带 SSRF 防护与体积上限的本地公网直连抓取 HTML 并提取正文纯文本返回，以保留原始网页文本并避免额外搜索开销
- **AND** 若直连遭遇反爬拦截（如 HTTP 403/429/503）或返回空壳页面，则优先回退已配置的 Tavily `/extract` 或 DeepSeek `/fetch`，若均未配置则使用原生 `/v1/responses` 打开页面兜底提取

#### Scenario: 仅配置全局 AI 时即可判定就绪并验证原生联网连通性
- **WHEN** 管理员未配置任何 Tavily Key 或 DeepSeek 联网 Key，但已完整配置全局 AI（接口地址、API Key、主模型）并将联网搜索策略设为 `native_then_search`
- **THEN** AI 设置页与初始化向导均将联网搜索判定为已就绪，允许启用头像联网、简介联网、中文别名补全与 AI 审核联网补证
- **AND** 管理员点击「测试联网搜索」时服务端使用适配原生检索耗时的超时窗口向 `/v1/responses` 发起受控探测，确认真实触发 `web_search_call` 并返回脱敏后的结果摘要

### Requirement: 共享联网搜索路由支持可选图片候选检索与原生模式按需图片补检
系统 SHALL 在 `internal/websearch` 共享路由层提供带图片候选的检索能力：调用 Tavily `/search` 时支持开启 `include_images` 与 `include_image_descriptions` 以在同一次请求内返回经安全校验的图片 URL 与描述；当路由策略为 `native_then_search` 且已配置可用 Tavily Key 时，调用方在网页元数据取图不足的情况下 SHALL 可通过共享路由器按需触发一次 Tavily 图片补检而不破坏既有的原生优先文本检索与多 Key 故障转移机制。

#### Scenario: 路由至 Tavily 执行带图搜索时零额外请求返回安全图片候选
- **WHEN** 路由策略选择 Tavily（或回退至 Tavily）且调用方执行带图片选项的搜索请求
- **THEN** 客户端向 Tavily `/search` 发送 `include_images: true` 与 `include_image_descriptions: true`，返回标准化网页结果的同时返回经公网安全 URL 校验与去重后的图片候选列表及描述，不消耗额外搜索配额

#### Scenario: 原生搜索网页扒图不足且已配置 Tavily 时按需补检图片候选
- **WHEN** 路由策略为 `native_then_search`，原生搜索已返回网页结果但网页元数据提取出的候选图不足，且实例同时配置了可用的 Tavily Key
- **THEN** 调用方通过共享路由器按需触发一次 Tavily 图片检索补充图片候选，并复用既有 Tavily 多 Key 轮询与状态冷却池；若未配置 Tavily Key 或全部 Key 不可用，则平滑降级跳过图片补检而不阻断既有流程

#### Scenario: 过滤非法或携带凭据的搜索引擎返回图片链接
- **WHEN** 上游搜索接口返回的 `images` 列表中包含非 `http`/`https` 协议、空主机名、嵌入式凭据或明显占位图标链接
- **THEN** 共享路由层直接丢弃这些非法链接，仅向调用方输出干净的公网图片候选
