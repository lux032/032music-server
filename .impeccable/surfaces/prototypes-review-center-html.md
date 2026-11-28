---
version: 1
slug: "prototypes-review-center-html"
primary_target: "prototypes/review-center.html"
related_targets: []
---

# 审核中心总览原型

- Scope: `prototypes/review-center.html`，静态、可交互的 Web 管理工作区原型，不接真实服务。
- Visitor mode: Operate。
- Audience/job: 曲库管理员集中查看全站十余类待审与需关注队列，先通过高杠杆批处理与 AI 预审减负，再按预设筛选直达对应专业工作台，并在单队列清零后顺滑接力到下一待审队列。
- Content: 演示积压数据（标准积压 / 仅剩小队列 / RG 未就绪 / 全部清零四组预设）与复用 `prototypes/assets/` 本地封面，明确标注为静态原型演示数据。
- Constraints: 继承 `DESIGN.md` 与 `tokens.css` / `shell.css` 视觉体系——中性灰分层（浅色 `#f7f7f9` / `#efeff3` / `#ffffff`，深色 `#0f0f13` / `#0b0b0e` / `#15151b`）、1px 安静平面管理卡片无阴影、单一 Library Violet（`#5b47e0` / `#8d7dff`）仅作主操作与当前选中、墨色播放栏主播放键、`Inter` + 平台 CJK 字体栈、无 kicker/eyebrow、无侧边色条与嵌套卡片；支持浅/深双主题、响应式与 `prefers-reduced-motion`。

## Direction contract

THESIS: 在 `/admin/review` 以「先批处理减负 -> 核心审核矩阵 -> 发现/运维分离提醒 -> 单队列清零连续接力」打造安静高密度的审核指挥台，拒绝把十余种异构审核表单塞进杂乱瀑布流或铺满同尺寸图标卡片。

OWN-WORLD: 严格沿用 032 Music Server 管理工作区中性灰阶、248px `--bg-chrome` 固定侧栏（支持切换预览音乐库视角下的统一角标）、底部 80px 播放栏与墨色主播放键、1px 细线无阴影平面容器、单一紫色仅标主操作与当前选中，以及 `tabular-nums` 对齐计数。

STORY: 管理员在侧边栏一眼看到核心审核总角标与分项角标，进入「待审总览」先一键收敛同 MBID、批量拆分 ≥92% 复合署名或启动 AI 预审并可统一撤销，再通过“仅看冲突 / 仅看 AI 推荐 / 仅看新图对比”一步直达子工作台或在总览内联处理艺术家关系候选，每清空一个队列立刻获得“下一待审队列”接力入口直至清零。

FIRST VIEWPORT: 左侧固定 032 ADMIN 工作区侧栏（高亮「待审总览」并展示全部分级角标），底部固定 80px 播放器栏；主区顶部为页头（`审核中心总览` 标题、核心待审摘要与紫色「开始连续清零」主按钮），紧接安静的一体化「快捷减负与 AI 预审」条，下方首屏直接展开第一圈「核心内容审核」结构化 2 列矩阵（作品关联、艺术家身份与冲突、复合署名、待审头像、中文别名与内联艺术家关系候选）。

FORM: 既有管理后台应用内扩展页面（Operate 模式，code-led），采用顶部单容器快捷减负条 + 核心内容审核非均质结构化矩阵 + 内联轻量队列 + 发现/运维二三圈独立低噪分区 + 交互式子工作台 PJAX 清零接力模拟；seed: none (pinned) "沿用 DESIGN.md、tokens.css 与 shell.css 视觉体系的 Operate 模式管理总览扩展"。

FINISH: unreviewed and undocumented is unfinished; this build ends with the finish review, the verdict, DESIGN.md, and every shipping raster carrying its provenance
