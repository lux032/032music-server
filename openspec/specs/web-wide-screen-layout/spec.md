# web-wide-screen-layout Specification

## Purpose

定义 `032music-server` Web 端（播放库与管理工作区）在 2K/4K 宽屏、常规桌面与移动端下的壳层横向铺满、管理工作区居中宽画布、容器查询多列自适应以及共享基础组件样式隔离规范，避免新页面或改版页面在宽屏显示器上反复出现右侧大面积留白、操作按钮距正文过远或基础样式冲突。

## Requirements

### Requirement: 主内容壳层 `#app-main` 必须始终占满可用横向空间
系统所有使用应用壳层的 Web 页面 SHALL 保持 `#app-main`（以及挂载在 `<main id="app-main">` 上的任何页面根类，如 `.*-main`）不设固定 `max-width`（仅允许 `max-width: none`），由 `shell.css` 通过 `margin-left: var(--sidebar-w)` 与 `margin-right: var(--content-right)` 占满侧边栏与视口右边界（或右侧当前播放面板左边界）之间的全部横向空间，并作为 `container: app-main / inline-size` 容器查询宿主。

#### Scenario: 2K 与 4K 宽屏访问任意管理页或浏览页
- **WHEN** 用户在 `1920px`、`2560px`（如 4K 显示器 150% 缩放）或 `3840px`（4K 原生宽度）桌面视口打开任意壳层页面（含右侧当前播放面板展开与收起两种状态）
- **THEN** `#app-main` 的右边界与视口右边界（面板收起或管理工作区模式）或 `#now-playing` 左边界（面板展开）对齐误差 `<= 1px`，且全页无横向溢出（`scrollWidth <= innerWidth`）

#### Scenario: 静态样式护栏阻止为页面根容器新增固定 max-width
- **WHEN** 运行 HTTP 资源单元测试检查 `internal/http/assets/*.css`
- **THEN** 任何针对 `#app-main` 或 `.*-main` 选择器的规则均不得声明固定宽度 `max-width`（仅允许 `max-width: none`）

### Requirement: 管理工作区统一遵循 `.admin-wrap` 宽画布与 `@container app-main` 多列扩展
所有管理工作区页面 SHALL 在 `<main id="app-main">` 上使用 `.admin-wrap` 类，使直接子区块统一继承 `.admin-wrap > * { max-width: var(--admin-max); margin-inline: auto; }`（常规桌面 `1860px`，`≥1760px` 宽屏 `2040px`），禁止在页面或区块上私自套用 `1060px` / `1120px` 窄单列上限并左对齐堆叠。页面内的多卡片集合、设置卡片组、审核队列卡片、运维提醒与撤销列表 SHALL 通过 `@container app-main (min-width: ...)` 在宽屏下自动扩展为多列网格，在充分利用画布的同时控制单卡片宽度及行内标题到操作按钮的视距。

#### Scenario: 2560px 与 3840px 视口查看管理页与审核中心
- **WHEN** 管理员在 `2560px` 或 `3840px` 宽屏查看 `/admin/review`、`/admin/matches`、`/admin/work-review` 或设置类管理页
- **THEN** 页面主体区块按 `var(--admin-max)` 对称居中展开而非左侧窄栏留空，卡片网格及多条列表项随 `app-main` 容器宽度扩展为多列（例如 `/admin/review` 核心队列在 `≥1960px` 容器下呈现首行宽幅领衔卡 + 下方 4 列并排卡片，运维提醒多条时按 2–3 列排布），且移动端 `≤900px` 自动回落为单列

#### Scenario: 单行列表在宽屏下避免正文与主操作按钮过度分离
- **WHEN** 列表页或运维提醒区包含多条带右侧操作按钮的条目并处于宽屏视口
- **THEN** 条目通过多列卡片网格或有界信息轨道约束正文与操作按钮的水平间距，不出现文字贴左、按钮孤悬于 1500px 之外的割裂排版

### Requirement: 共享基础组件样式隔离与 CSS 设计令牌完整性
所有 Web 页面模板与样式表 SHALL 遵守基础组件选择器边界与令牌一致性：
- 在 `.zero-state` 等包含通用元素规则（如 `base.css` 的 `.zero-state span`）的共享容器内，图标徽章等结构元素 SHALL 使用块级语义元素（如 `<div>`）并配以高优先级修饰选择器（如 `.zero-state .review-hub-zero-ic`），避免被基础规则覆盖 `display`、`color` 或 `margin`。
- 样式表中所有无回退值的 `var(--token)` 引用 SHALL 对应 `tokens.css` 或同层样式文件中真实存在的自定义属性定义（动态行内变量除外），并由自动化测试持续守护。

#### Scenario: 审核中心核心清零零状态图标视觉居中与语义色正确
- **WHEN** `/admin/review` 第一圈核心待审总数为 0 并渲染清零零状态
- **THEN** 圆形成功底色容器以 `grid` 居中展示 `var(--success)` 绿色对勾图标（SVG 中心与圆形容器中心横纵偏差 `<= 1px`），不被 `.zero-state span` 的 `display: block` 或 `color: var(--muted)` 覆盖
