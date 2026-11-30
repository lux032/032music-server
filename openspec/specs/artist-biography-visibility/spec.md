# artist-biography-visibility Specification

## Purpose

定义歌手与幕后人员简介的检索状态持久化可见性、幕后人员详情页人物简介卡片与闭环回跳交互，以及面向纯幕后人员的联网身份锚点与消歧检索行为，消除“是否已搜过无从得知”“幕后页看不到简介”以及“纯幕后联网缺代表作锚点”三个体验与准确率缺口。

## Requirements

### Requirement: 艺人详情页展示结构化的简介检索状态标识
系统 SHALL 基于 `artist_biographies` 中规范艺人及其合并来源已持久化的 `found` 与 `missing` 记录（含来源与最近检索时间），在歌手页（`/admin/artists/{id}`）与幕后人员页（`/admin/credits/{id}`）的简介卡片中展示明确的检索状态标识，以区分“已有简介”“已 AI 联网检索未找到”“已查百科/Last.fm 未收录”与“尚未检索”。

#### Scenario: 艺人从未执行过简介检索
- **WHEN** 规范艺人及其合并来源无人工简介且在 `artist_biographies` 中不存在任何记录
- **THEN** 简介卡片展示「未搜索」状态标识，并在空状态文案中提示确认身份后刷新或使用「AI 联网生成」

#### Scenario: 仅检索过结构化百科或 Last.fm 且未收录
- **WHEN** 规范艺人无可用简介，但存在 `wikipedia` 或 `lastfm` 的 `missing` 记录且不存在 `ai_web` 记录
- **THEN** 简介卡片展示「已查百科 · 未收录」（或对应已查结构化源）状态标识及最近检索时间，并提示尚未进行 AI 联网检索

#### Scenario: 已执行 AI 联网检索但未找到可靠资料
- **WHEN** 规范艺人无可用简介，且存在 `ai_web` 的 `missing` 记录
- **THEN** 简介卡片展示「已 AI 联网检索 · 未找到」状态标识及最近检索时间，空状态文案明确告知此前联网检索未确认到可靠公开资料

#### Scenario: 已有简介或通过合并来源继承简介记录
- **WHEN** 规范艺人存在人工简介，或在自身/合并来源中存在可用的 `found` 简介记录
- **THEN** 简介卡片展示正常简介正文、来源标识与最近获取时间，不误报为未搜索或未找到

### Requirement: 幕后人员详情页渲染人物简介卡片与管理入口
幕后人员详情页（`/admin/credits/{id}`）SHALL 在顶部 Hero 区域与「幕后作品」区块之间展示人物简介卡片，呈现当前选中的简介正文、来源外链、检索状态标识、可用简介版本切换以及「刷新简介」和（无简介时的）「AI 联网生成」操作入口。

#### Scenario: 有简介的幕后人员打开幕后详情页
- **WHEN** 管理员访问已拥有简介的幕后人员详情页 `/admin/credits/{id}`
- **THEN** 页面在 Hero 与幕后作品之间渲染「人物简介」卡片，展示简介正文、来源标签与可选原文链接，并在存在多个版本时提供版本切换与预览折叠区

#### Scenario: 无简介的幕后人员打开幕后详情页零状态
- **WHEN** 管理员访问尚无简介的幕后人员详情页 `/admin/credits/{id}`
- **THEN** 页面仍渲染「人物简介」卡片、对应检索状态标识、面向当前状态的空状态说明，以及「刷新简介」与「AI 联网生成」按钮

### Requirement: 简介刷新与版本切换支持安全的页面回跳
简介刷新接口（`POST /admin/artists/{id}/biographies/refresh`）与简介版本选择接口（`POST /admin/artists/{id}/biography`）SHALL 接收可选的 `returnTo` 表单字段，仅放行安全的站内 `/admin/...` 相对路径并在操作完成后携带通知重定向回该页面；未提供或提供非法外部跳转地址时 SHALL 回退到 `/admin/artists/{id}?view=profile`。

#### Scenario: 在幕后人员页触发刷新或 AI 联网生成后留在幕后页
- **WHEN** 管理员在 `/admin/credits/{id}` 点击「刷新简介」「AI 联网生成」或切换简介版本（表单携带 `returnTo=/admin/credits/{id}` 及当前筛选查询串）
- **THEN** 操作完成后浏览器收到 303 重定向回对应的 `/admin/credits/{id}` 地址并展示操作结果通知

#### Scenario: 非法外部 returnTo 被安全拦截
- **WHEN** 请求携带指向外部域名或非 `/admin/` 前缀的 `returnTo` 参数（例如 `https://evil.example/` 或 `//evil.example`）
- **THEN** 服务端忽略该参数并安全回退重定向至 `/admin/artists/{id}?view=profile`

### Requirement: 幕后人员详情页简介卡片遵循宽屏与移动端自适应布局
幕后人员详情页（`/admin/credits/{id}`）与歌手详情页（`/admin/artists/{id}`）的简介卡片 SHALL 保持 `#app-main` 及页面根容器无固定 `max-width` 限制，仅使用设计系统已定义令牌，在 `2560px`/`3840px` 宽屏与 `375px` 移动端下均不产生右侧异常留白或横向溢出，且在宽屏下保持卡片头部标题/状态标识与「刷新简介 / AI 联网生成」操作按钮处于紧凑可读的水平距离内，不出现标题贴左而按钮孤悬于卡片最右端的割裂排版。

#### Scenario: 2K 与 4K 宽屏查看幕后人员页简介卡片
- **WHEN** 用户在 `2560px` 或 `3840px` 视口打开 `/admin/credits/{id}`（含已有简介与无简介零状态）
- **THEN** 主内容壳层占满侧边栏与视口右边界之间可用宽度，简介卡片横向对齐页内主体轨道且无横向溢出，卡片头部标题、状态标识与操作按钮紧凑相邻（间距不超过 `480px`）而非被推离到视口最右端

#### Scenario: 移动端窄屏查看幕后人员页简介卡片
- **WHEN** 用户在 `375px` 宽移动端视口打开 `/admin/credits/{id}`（含多版本切换与空状态）
- **THEN** 卡片头部标题、检索状态标识与「刷新简介 / AI 联网生成」按钮自动换行且不互相挤压裁切，版本芯片组与简介正文无横向溢出

### Requirement: 纯幕后人员联网检索具备幕后作品与角色身份锚点
系统在为纯幕后人员（仅存在 `composer`、`lyricist`、`arranger` 或 `producer` 关联，无专辑艺人或主唱/客座曲目关联）构建联网身份锚点并执行 AI 联网简介概括时，SHALL 加载该艺人及其合并来源参与的可见幕后曲目、所属专辑与幕后角色列表，并将代表作品与创作角色纳入联网检索词及模型防同名混淆上下文；对同时具备演唱关系的艺人，SHALL 优先保留其演唱曲目与专辑，并在不足或补充场景下合并幕后角色信息。

#### Scenario: 纯幕后人员执行 AI 联网简介搜索
- **WHEN** 仅作为作曲/编曲出现的幕后人员触发 AI 联网简介概括
- **THEN** 身份锚点包含其参与的幕后曲目、所属专辑与具体幕后角色，联网搜索词包含代表作品与音乐创作角色关键词（不再退化为无作品锚点的泛化歌手搜索），模型输入 payload 同时携带上述锚点以完成同名消歧

#### Scenario: 兼具演唱与幕后角色的艺人执行 AI 联网简介搜索
- **WHEN** 同时拥有主唱专辑/曲目与幕后制作关系的艺人触发 AI 联网简介概括
- **THEN** 身份锚点优先采用其演唱专辑与演唱曲目作为代表作品，并保留其幕后角色列表供模型完整识别其多重身份

### Requirement: 开启 AI 自动翻译时新鲜无简介缓存必须按跳过结算而非误报失败
当 `ai_translate_enabled` 开启且所有已启用的简介抓取来源（Wikipedia、Last.fm、AI 联网概括）均处于缓存期内而无需重新抓取时，若规范艺人及其合并来源本地不存在可翻译的 `wikipedia` 或 `lastfm` 有效简介，系统 SHALL 不触发 AI 翻译分支，在批量补全任务中将该项目记为 `skipped_fresh` 并在单艺人非强制刷新中正常返回，不得报出 `all enabled biography sources failed`。

#### Scenario: 批量补全遇到缓存期内无简介艺人
- **WHEN** `ai_translate_enabled` 与 `ai_web_fallback_enabled` 均已开启，某已确认身份的艺人在 `cache_days` 窗口内已有 `wikipedia` 与 `ai_web` 的 `missing` 记录且无任何 `found` 简介，管理员启动 `missing` 模式简介补全
- **THEN** 该艺人以零外部请求直接记为 `skipped_fresh`，不计入 `failed`

#### Scenario: 开启 AI 翻译后本地已有可翻译外语简介仍正常翻译
- **WHEN** `ai_translate_enabled` 已开启，某艺人的 `wikipedia` 已在缓存期内且存在有效的 `ja` 语种 `found` 简介，但尚无目标语言 `ai_translated` 记录
- **THEN** 系统仍判定需要执行 AI 翻译并生成目标语言 `ai_translated` 简介入库

### Requirement: 批量简介补全支持覆盖幕后人员并按范围持久化执行
管理后台（`/admin/matches`）的「人物简介补全」卡片 SHALL 同时展示歌手与纯幕后人员的简介覆盖统计与缺口数，并支持按 `all`（全部人员：歌手 + 幕后）、`performers`（仅演唱歌手）或 `credits`（仅幕后人员）范围启动持久化补全任务；任务在暂停、恢复、限流重试及服务重启后 SHALL 持续遵循其持久化范围。

#### Scenario: 选择纯幕后范围或全部范围启动简介补全
- **WHEN** 管理员在 `/admin/matches` 选择范围「仅幕后人员（`credits`）」或「全部人员（`all`）」并启动缺失简介补全
- **THEN** 系统将未合并、无人工简介且当前无可用简介的纯幕后人员纳入补全任务项，任务执行、暂停恢复与单项实时复查均保留纯幕后人员资格而不误判为 `skipped_state`

#### Scenario: 选择仅演唱歌手范围保持原有过滤边界
- **WHEN** 管理员选择范围「仅演唱歌手（`performers`）」启动简介补全
- **THEN** 候选列表与单项复查仅包含专辑歌手或曲目 `primary` 主唱，纯幕后人员不被纳入

### Requirement: 新确认外部身份的全角色艺人通过持久化异步队列补全简介并自动退避重试
当任何角色（主唱、专辑艺人或纯幕后人员）通过规则自动匹配、AI 自动确认或人工点击「确认匹配」绑定外部身份（MusicBrainz 或 Last.fm）后，系统 SHALL 将该规范艺人幂等写入持久化队列 `artist_biography_auto_queue` 并由后台串行 Worker 异步补全简介；遭遇来源限流冷却或瞬时错误时 SHALL 按退避策略自动重试（最多 3 次）而非静默丢弃，服务重启后未完成项自动恢复续跑，且管理后台提供实时状态轮询端点与顶部任务概览芯片。

#### Scenario: 确认身份遇限流冷却或瞬时错误后自动退避重试
- **WHEN** 新确认 MusicBrainz 身份的纯幕后人员入队后，首次刷新简介遭遇 MusicBrainz/Wikipedia 限流冷却或瞬时网络错误
- **THEN** 队列保留该艺人并按不早于共享源冷却时间的退避延迟置为 `pending` 待重试，待冷却结束后自动重跑并成功写入简介，不提前写入 30 天 `missing` 负缓存

#### Scenario: 人工确认匹配不阻塞 HTTP 响应且管理页可见队列进度
- **WHEN** 管理员在艺人页或审核队列点击「确认匹配」绑定身份
- **THEN** 确认请求立即提交身份并将简介补全交由后台异步队列执行，不阻塞等待外部网络请求；当队列存在 `pending` 或 `running` 项时，`/admin/matches/biographies/auto-queue.json` 返回实时排队数与当前处理艺人，`/admin/matches` 顶部任务概览自动展示进度芯片并在清空后隐藏
