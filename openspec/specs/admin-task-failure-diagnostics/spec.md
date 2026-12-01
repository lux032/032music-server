# admin-task-failure-diagnostics Specification

## Purpose

定义管理端核心后台异步队列与批量补全/审核流水线的失败诊断持久化、双边界脱敏、读取时过期过滤、唯一入口任务历史下钻以及四层诊断交互（单条自适应异常条 `.issue-strip` + 与 `#now-playing` 互斥的右栏诊断面板 `.diag-rail`），消除 Web 面板中「幽灵失败数」与告警噪音问题。

## Requirements

### Requirement: 新确认艺人自动补简介与自动补图队列暴露失败明细并支持状态守卫闭环操作
系统 SHALL 为 `artist_biography_auto_queue` 与 `artist_image_auto_queue` 提供受管理员认证保护、含脱敏与读取时过期过滤的失败明细查询，及基于状态守卫与批量显式 `artistIds[]`（上限 100）的重试/忽略写操作；页面 SHALL 通过单条自适应异常条（`.issue-strip`）与右栏诊断面板（`.diag-rail`）闭环处理，全部健康时零噪音隐藏。

#### Scenario: 仅 1 条自动补全失败时在异常条就地重试无需打开诊断面板
- **WHEN** 自动补简介队列存在 1 条 `status='failed'` 记录且无其他失败项，管理员访问 `/admin/matches`
- **THEN** 页头下方展示单条 `.issue-strip` 直接呈现艺人名、可读中文原因、已试次数及「重试」「详情」「忽略」入口；点击「重试」并提交有效 CSRF 令牌后，服务端以 `WHERE artist_id=? AND status='failed'` 守卫重置记录并唤醒队列，异常条即时收敛或隐藏，无需打开右栏诊断面板

#### Scenario: 多条自动补全失败或混态时收拢至异常条并在右栏诊断面板处理
- **WHEN** 自动补简介与自动补图队列合计存在 3 条 `status='failed'` 记录（含补图队列无活跃排队项的仅失败态），或存在「进行中 + 失败」混态，管理员访问 `/admin/matches`
- **THEN** 页面仅渲染 1 条 `.issue-strip` 收拢展示分组计数与查看入口；点击后在右侧打开 `.diag-rail` 展示主要原因汇总、艺人链接（纯幕后指向 `/admin/credits/{id}`、歌手指向 `/admin/artists/{id}?view=profile`）、脱敏原因、单条「重试/忽略」、「全部重试」及需二次确认的「全部忽略」，且批量写操作仅作用于前端提交的显式 `artistIds[]`（上限 100）

#### Scenario: 自动补图重试遇已无需补图艺人以及读取时过期失败自动清理消失
- **WHEN** 某艺人在自动补图或自动补简介队列存在 `status='failed'` 记录，随后该艺人已被合并、已拥有简介或头像、或不再符合补图资格
- **THEN** 查询自动队列失败列表时系统通过 JOIN 自动过滤并顺手删除过期失败行使其消失；若管理员对过期项直接点击补图重试，服务端复用 `Enqueue` 返回 `false` 时删除该失败行并提示「已无需补图，记录已清除」；单条状态守卫命不中 `failed` 行时幂等返回 `200` 与最新状态

#### Scenario: 未登录或缺少有效 CSRF 令牌访问自动队列诊断接口被拒绝
- **WHEN** 未携带有效管理员会话的客户端请求自动补简介或自动补图队列的失败明细查询接口，或未携带有效 CSRF 令牌提交单条/批量重试或忽略请求
- **THEN** 查询接口返回 `401 Unauthorized` 且带 `Cache-Control: no-store`，写操作拒绝执行并返回 `401` 或 `403`

### Requirement: 核心批量任务持久化单条失败原因、双边界脱敏并简化海报当前失败表
系统 SHALL 为身份匹配、Bangumi 增强、AI 预审（`ai_review_run_items` 仅记 `failed` 并以 `UNIQUE` 保持 Resume 计数一致）、简介/头像补全及作品海报（单表 `work_poster_failures`，不存 `poster_url`）持久化单条失败原因，修复 3 张任务主表 `error_message` 死列与 `LastAIRun` 计数漏报，并在写入与 DTO 读取双边界执行凭据脱敏与 UTF-8 字符安全截断。

#### Scenario: 含 api_key 查询参数的外部来源报错在写入与读取双边界均被脱敏
- **WHEN** Last.fm 或 Fanart.tv 等外部来源请求报错或限流透传携带 `?api_key=...` 的完整 URL，或读取升级前已落库的含敏感凭据历史报错行
- **THEN** 系统在写入数据库前与生成诊断 DTO 返回前端前均调用同一共享脱敏与按字符（rune）安全截断 helper，输出文本不再泄露 `api_key` 等敏感凭据且不产生多字节中文截断乱码

#### Scenario: AI 预审非致命失败落库并在恢复重评后保持失败数与明细一致
- **WHEN** AI 预审执行中某待审候选发生非致命错误，随后任务暂停并恢复（Resume）且部分失败候选重评成功
- **THEN** 失败项以 `UNIQUE(run_id,target_kind,target_id)` 写入 `ai_review_run_items`（仅记 `failed` 并记录 `slog.Warn`），重评成功后删除对应行，对外失败计数一律以 `COUNT(items)` 为准避免 Resume 归零漂移，且读取明细时按 `target_kind` JOIN 还原实体真实标题；任务摘要正常渲染 `.Failed` 与 `.Skipped`

#### Scenario: 作品海报补全以单张当前状态表持久化失败清单且不保存 poster_url
- **WHEN** 作品海报补全有 3 部作品下载失败，随后服务端重启或其中 1 部作品补全成功
- **THEN** 失败作品持久化在单张表 `work_poster_failures(work_id PK, work_title, error, failed_at)` 且不存 `poster_url`；重启后 `/admin/enrichment` 仍通过 `GET /admin/enrichment/posters/failures.json` 在 `.diag-rail` 展示当前缺失海报清单（链接至 `/admin/works/{id}`），某作品缓存成功后自动删除其失败行

#### Scenario: 持久化批量任务因运行异常暂停或连续失败中止时保留作业级错误摘要
- **WHEN** 简介补全、头像补全或身份匹配任务因数据库或运行异常暂停（`pause_reason='storage_or_runtime_error'`），或 Bangumi 增强连续 5 次来源失败中止
- **THEN** 对应任务主表 `error_message` 写入脱敏错误摘要（增强中止保留最后一条真实错误摘要），界面按 `danger` 语义呈现并在配置类错误旁提供修复入口

### Requirement: 核心批量任务提供单一入口的历史下钻、当前状态标注与无明细兜底
`/admin/matches` 与 `/admin/enrichment` SHALL 为全部核心批量流水线提供含起止时间与耗时的任务历史，每条任务（含「最近任务 = 历史第一行」）仅保留唯一「失败 N」下钻入口并在 `.diag-rail` 中采用 `offset` +「加载更多」（`limit <= 100`）分页；下钻明细 SHALL 标注已解决过期项，迁移前无明细历史任务不得呈现为可点击空面板。

#### Scenario: 点击历史任务唯一失败入口在右栏面板下钻并标注现已补全项
- **WHEN** 管理员在 `/admin/matches?tab=tasks` 或 `/admin/enrichment` 点击某条带 `失败 23` 的任务唯一入口，且其中部分对象后续已被自动队列或人工补全
- **THEN** 右栏 `.diag-rail` 按需拉取该任务失败明细并展示主要原因汇总、总数与「加载更多」（单页上限 `limit <= 100`，不静默截断）；主行仅展示可读中文原因、折叠「原始错误 ▸」（含等宽原文与复制），其中已补全条目以 `status='resolved'` 标为「✓ 现已补全」并置灰

#### Scenario: 迁移升级前未记录明细的历史任务不可点击打开空面板
- **WHEN** 某条产生于诊断升级前的历史批量任务主表显示 `failed = 4` 但无对应明细行（`detailAvailable=false`）
- **THEN** 该任务行以中性次级纯文本展示「失败 4（早于诊断升级，未记录明细）」，不渲染可点击按钮，避免点击后打开空白诊断面板

#### Scenario: 任务零失败且全部自动队列健康时保持零噪音呈现
- **WHEN** 自动补全队列无活跃项且失败数为 0，且某条批量任务以 `failed = 0` 无错完成
- **THEN** 页面顶部不渲染 `.issue-strip`，该任务行仅展示紧凑的起止时间、耗时与常规计数，不出现多余诊断噪音

### Requirement: 诊断异常条与右栏面板遵循壳层互斥、宽窄屏适配与无障碍安全渲染
`.issue-strip` 与 `.diag-rail` SHALL 遵循 `DESIGN.md`（三档语义色、行间无分隔线、双主题对比度 `>= 4.5:1`、纯 `textContent` 安全渲染）、`#app-main` 无固定 `max-width` 及 `.admin-wrap` 居中宽画布规范；`.diag-rail` 与 `#now-playing` 共用右栏位置且严格互斥，并支持 PJAX 生命周期、Esc 拦截回焦、轮询防重绘及多视口适配。

#### Scenario: 诊断面板与右侧当前播放面板严格互斥且不遮挡底部播放栏
- **WHEN** 管理员在桌面端打开 `.diag-rail` 时 `#now-playing` 正处于展开状态，或诊断面板打开期间管理员点击播放栏队列按钮展开 `#now-playing`
- **THEN** 两者共用右栏位置且严格互斥（开面板自动收起 `#now-playing`，展开 `#now-playing` 自动关闭面板），面板底边贴合 `bottom: var(--player-h)` 且 `z-index < 1000` 始终不遮挡底部播放栏；按 `Esc`（`capture` 阶段 `stopImmediatePropagation`）关闭面板并将焦点还给原触发按钮

#### Scenario: 桌面常规屏与 2K/4K 宽屏采用覆盖或推开策略且零横向溢出
- **WHEN** 管理员分别在 `1280px`、`1920px`、`2560px` 与 `3840px` 视口打开管理页与 `.diag-rail`
- **THEN** 在 `≥1600px`（`1920px`/`2560px`/`3840px`）通过 `body.admin-workspace.diag-open` 设置 `--content-right: var(--nowplaying-w)` 平滑推开主内容避免压住页头按钮与行内操作，`901–1599px`（`1280px`）以带 `--shadow-drawer` 的右侧覆盖层悬浮；`#app-main` 无固定 `max-width`，全页无横向溢出（`scrollWidth <= innerWidth`）

#### Scenario: 移动端窄屏下诊断面板以底部弹出面板呈现并防 XSS 与轮询干扰
- **WHEN** 管理员在 `375px` 移动端视口触发 `.issue-strip` 或任务失败入口，且某条报错包含 `<script>` 等 HTML 特殊字符
- **THEN** `.diag-rail` 以 `bottom: var(--player-h)` 的底部弹出面板呈现，异常条最多折 2 行且全页无横向溢出；所有动态文本通过 `textContent` 安全转义渲染，PJAX 切页时自动关闭旧面板并仅按白名单正则重新打开 `?diag=` 深链，后台轮询期间不重绘已打开列表（仅提示「有 N 项新失败 · 刷新」）
