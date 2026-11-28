---
version: 1
slug: "prototypes-daily-discovery-html"
primary_target: "prototypes/daily-discovery.html"
related_targets: []
---

# 每日发掘原型

- Scope: `prototypes/daily-discovery.html`，静态、可交互的 Web 原型，不接真实服务。
- Visitor mode: Operate。
- Audience/job: 曲库所有者每天（或按需）快速扫一眼跨平台收听驱动的新歌提醒、库内未听与跨圈发掘简报，判断是否试听或直接经 Jackett/qBittorrent 搜种下载，管理待查发行与零默认值发掘配置。
- Content: 演示简报数据与复用 `prototypes/assets/` 本地专辑封面，明确标注为静态演示数据；设置表单严格保持零预设默认值。
- Constraints: 继承 `DESIGN.md` 中性灰界面、唯一紫色主操作色、深浅双主题、6px 柔角封面、1px 安静管理卡片与 032 固定播放器壳层；响应式（桌面/820px/移动端）、键盘可用、支持 `prefers-reduced-motion`。

## Direction contract

THESIS: 在 `/admin/discover` 顶层以“每日发掘 | 曲库补漏 | 获取中”并行组织两套发现，用按日归档的安静简报流呈现三通道（新歌提醒、库内未听、发掘新音乐）的核验依据、试听外链与一键搜种下载，拒绝把每日低噪简报塞成杂乱的通用大图网格或仪表盘。

OWN-WORLD: 严格延续 032 Music Server 中性灰底（浅色 `#fafafa` / 深色 `#111113`）、1px 细线平面卡（无阴影）、单一 Library Violet（`#5b47e0` / `#8d7dff`）仅作主操作与当前选中、墨色播放栏主播放键、`Inter` + 平台 CJK 字体栈与 6px 柔角正方形封面；三通道和旧单/常听标记使用低饱和填充徽标与语义色，不借侧边色条或霓虹装饰。

STORY: 用户进入“发现”默认看到按日期归档的今日与历史发掘简报，无需等待本地 RG 身份重建即可直接点流媒体试听或点“获取”在右侧抽屉完成 JPopsuki 人工选种下发 qBittorrent，并在“获取中”看到无 RG 任务下载完成即进入“已下载”终态；同时可随时切换“即将发行/待查”、点“今天再挖一批”、或在零默认值的“发掘设置”抽屉中填写 ListenBrainz、MusicButler 与别名等价组，也能无缝切回既有“曲库补漏”。

FIRST VIEWPORT: 左侧固定 032 主导航（高亮“发现”）与右侧当前播放栏、底部 80px 播放栏；主区顶部为页头与“每日发掘 | 曲库补漏 | 获取中”顶层标签，紧接安静的一行状态与操作条（上次更新、今天再挖一批、刷新简报、发掘设置）、子视图/通道筛选胶囊，以及首屏直接展开的“2026-11-28 · 今日简报”新歌提醒与三通道卡片（含封面、徽标、核验理由、试听外链与紫色“获取”主操作）。

FORM: 既有应用内扩展页面（Operate 模式，code-led），将 `/admin/discover` 全部三模式统一升级为与 032 专辑浏览器一致的封面优先大封面竖排卡片，提供同款桌面端「每行 2–8」列数调节滑块与视口宽度自适应上限提示（移动端 ≤600px 使用 104px 正方形侧封面），加右侧选种/设置抽屉与按日时间线分组；seed: none (pinned) "沿用 DESIGN.md 与 prototypes/discovery.html 视觉体系的 Operate 页面扩展"。

FINISH: unreviewed and undocumented is unfinished; this build ends with the finish review, the verdict, DESIGN.md, and every shipping raster carrying its provenance
