# Spec Delta

## ADDED Requirements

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
