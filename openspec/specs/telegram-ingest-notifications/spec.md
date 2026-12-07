# telegram-ingest-notifications Specification

## Purpose

定义 `032music-server` 通过 Telegram Bot 向单个目标会话推送曲库新音乐入库纯文本通知的能力，覆盖按专辑聚合与批量折叠、只写不读密钥配置、持久化 Outbox 队列重试投递、Bot Token 脱敏安全边界以及管理后台配置与状态页行为。

## Requirements

### Requirement: Telegram 通知配置持久化与只写不读密钥保护
系统 SHALL 在 SQLite 中持久化保存单份 Telegram 通知配置，包含启用开关、Bot Token、单目标 `chat_id`、可选群组话题 `message_thread_id`、可选自定义 API Base URL（留空默认 `https://api.telegram.org`）及批量合并阈值（默认 `5`）。Bot Token SHALL 遵循只写不读原则：读取接口与页面仅返回是否已设置标记，保存时留空保留原值，仅显式勾选清除时清空。

#### Scenario: 保存配置时留空 Bot Token 保留原有密钥
- **WHEN** 管理员此前已保存有效 Bot Token，再次提交配置修改 `chat_id` 或批量阈值且 Bot Token 输入框留空、未勾选清除
- **THEN** 系统更新 `chat_id` 与批量阈值并保留数据库中的原 Bot Token，页面与状态接口仍只暴露 `botTokenSet: true` 而不回显明文

#### Scenario: 启用通知但缺少必填凭据时拒绝启用
- **WHEN** 管理员勾选启用 Telegram 通知但未保存 Bot Token 或 `chat_id` 为空，或填写了非法协议的自定义 API Base URL / 非正整数的 `message_thread_id`
- **THEN** 系统拒绝保存并返回可读校验错误，不写入损坏配置

#### Scenario: 清除 Bot Token 时自动停用通知
- **WHEN** 管理员勾选清除 Bot Token 并保存配置
- **THEN** 系统清空存储的 Bot Token 并确保通知状态变为未就绪/停用，不再尝试发送待发消息

### Requirement: 按专辑聚合新音乐入库纯文本消息并自动防刷屏折叠
当常规曲库扫描完成并产出新增曲目增量、且 Telegram 通知处于启用并已配置状态时，系统 SHALL 按专辑维度生成纯文本消息（不包含封面图片与 Web 直达链接），在新增专辑数不超过批量阈值时逐张专辑入队，超过阈值时合并为单条汇总消息入队；若通知未启用则 SHALL 跳过入队以免后续开启时积压爆发。

#### Scenario: 全新专辑入库时生成单专辑纯文本通知
- **WHEN** Telegram 通知已启用且批量阈值为 `5`，一次常规增量扫描新入库 `1` 张包含 `14` 首 FLAC 曲目的全新专辑
- **THEN** 系统生成 `1` 条纯文本通知写入 Outbox，标明「新专辑入库」并包含专辑名、专辑歌手、发行年份（若有）、曲目数与音质格式，不附带图片或页面链接

#### Scenario: 已有专辑补入新曲目时区分提示新增与总数
- **WHEN** 一次常规扫描向曲库中已存在的专辑追加了 `3` 首全新曲目（该专辑总可用曲目变为 `15` 首）
- **THEN** 系统生成 `1` 条纯文本通知写入 Outbox，标明「专辑新增曲目」并同时展示本次新增曲目数（`3`）与当前总曲目数（`15`）

#### Scenario: 单次扫描新增专辑数超过批量阈值时合并为单条汇总
- **WHEN** 批量阈值为 `5` 且一次常规扫描同时新增 `8` 张专辑共 `96` 首曲目
- **THEN** 系统不拆分 `8` 条消息，而是合并生成 `1` 条纯文本汇总消息写入 Outbox，包含本次新增专辑总数、曲目总数及前若干张代表专辑名称

#### Scenario: 未启用通知时不积压历史入库队列
- **WHEN** Telegram 通知处于关闭状态，曲库扫描新入库 `2` 张专辑，随后管理员开启通知开关
- **THEN** 关闭期间的 `2` 张专辑未被写入 Outbox，开启后不会补发历史入库通知

### Requirement: 持久化 Outbox 队列限速发送、故障退避重试与错误分类
系统 SHALL 使用 SQLite 持久化 Outbox 队列与后台 Worker 调用 Telegram Bot API `sendMessage` 投递纯文本消息，确保进程重启或网络短暂中断不丢失待发通知。Worker SHALL 自动遵循环境代理（`HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`）与可选自定义 API Base URL，在连续发送间保持节流，对 `429` 遵守 `retry_after`，对网络/`5xx` 临时错误指数退避重试，并在命中 `400`/`401`/`403` 等永久配置错误时停止无限重试且记录最近失败原因。

#### Scenario: Telegram 返回 429 限流时按 retry_after 延后重试
- **WHEN** Worker 发送 Outbox 中的消息收到 HTTP `429` 且响应体包含 `parameters.retry_after = 12`
- **THEN** 该条队列消息保留在 Outbox 中且 `next_attempt_at` 至少延后 `12` 秒，待到点后由 Worker 自动重试并成功投递

#### Scenario: 命中 401 或 403 永久配置错误时停止重试并展示状态
- **WHEN** Bot Token 失效或机器人被移除出目标群组，Telegram 返回 HTTP `401` 或 `403`
- **THEN** 系统将对应队列项标记为失败不再自动无限重试，并在通知状态中记录可读错误原因供管理员排查与手动触发重试

#### Scenario: 服务重启后继续投递未完成的 Outbox 队列
- **WHEN** Outbox 中存在尚未发送成功的新专辑通知且服务发生重启
- **THEN** 服务启动后后台 Worker 自动拾取到期队列项并完成发送

### Requirement: Bot Token 严格脱敏不泄漏到日志、数据库与前端
因为 Telegram Bot API 将 Token 嵌入请求 URL 路径（`/bot<TOKEN>/...`），系统 SHALL 对所有日志输出、Outbox 落库错误字段及 HTTP 接口错误响应执行 Bot Token 脱敏，保证明文 Token 永不出现在日志、数据库错误列或前端界面中。

#### Scenario: 网络超时或连接失败包含完整请求 URL 时脱敏 Bot Token
- **WHEN** `sendMessage` 因 DNS 解析失败、连接被拒或超时导致底层 HTTP 错误文本包含 `https://api.telegram.org/bot123456:ABC-DEF/sendMessage`
- **THEN** 写入日志、持久化错误字段以及返回给管理页的错误消息均将 Token 替换为脱敏占位符，绝不包含 `123456:ABC-DEF`

### Requirement: 管理后台消息通知配置页、测试发送与宽屏移动端布局
系统 SHALL 在管理后台「集成与模型配置」分组提供受管理员认证与 CSRF 保护的「消息通知」配置页（`/admin/settings/notifications`），支持保存配置、使用当前已保存配置立即发送测试消息、展示最近发送状态与待发/失败队列计数并提供一键重试/清空失败队列操作。页面 SHALL 使用 `.admin-wrap` 与 `@container app-main` 响应式多列排布，不得限制 `#app-main` 宽度。

#### Scenario: 管理员点击发送测试消息立即验证连通性
- **WHEN** 管理员保存有效的 Bot Token、Chat ID（及可选 Topic ID / API Base URL）后点击「发送测试消息」
- **THEN** 服务端通过 `sendMessage` 立即向目标会话发送一条纯文本测试通知，成功时返回成功提示，失败时返回脱敏后的可读错误原因

#### Scenario: 2560px/3840px 宽屏与 375px 移动端及零状态下页面无溢出且布局规范
- **WHEN** 管理员在 `2560px`/`3840px` 宽屏与 `375px` 移动端访问 `/admin/settings/notifications`（包括尚未配置 Bot 时的未配置零状态，以及已配置且队列为空的健康态）
- **THEN** `#app-main` 占满侧边栏与右边界间全部宽度，内容在 `.admin-wrap` 内居中展开，配置与状态卡片在宽屏下按多列并排且在 `375px` 移动端回落单列，无右侧大片留白与横向溢出（`scrollWidth <= innerWidth`），未配置与零失败状态下以清晰零状态呈现且不出现空报错噪音
