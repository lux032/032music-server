# Proposal

## Why

当前「联网搜索候选头像」与后台 Tier 3 网页找图流水线对 VTuber、虚拟歌手、声优及日/中文艺人命中率偏低（例如 `フレン・E・ルスタリオ` 这类拥有官方主页与频道头像的 VTuber 仍返回空结果），且所有失败阶段都被静默吞并成一句「未找到符合身份锚点与画质要求的候选头像」。根因是 Tier 3 文本选图规则未与 VLM 同步放行 VTuber/角色企划立绘、搜索词强绑第一张专辑与全英文关键词导致搜偏主页、HTML 抓图受限于 256 KiB 截断与 `alt` 含 `icon` 误杀、LLM 仅选 1 张图且不回退、竖长立绘宽高比被 `0.35` 下限拒杀，以及手动搜图仅支持返回 1 张并直接写入全局待审队列。

## What Changes

- **统一多源搜图漏斗与 VTuber/二次元艺人兼容（A）**：
  - 同步 Tier 3 文本选图 Prompt 与 VLM/Audit 规则，明确允许 VTuber、虚拟歌手、角色企划（character-unit / Vocaloid / 歌い手）的官方立绘、事务所公式照与频道头像，将虚构角色防混淆约束限定于同名误匹配。
  - 将搜索策略升级为「主页优先 -> 作品锚点补充」两段式查询，去掉对单一专辑名的双引号强绑定并适配日/中文检索词；放宽单次扫描网页数与候选图池上限。
  - 将文本 LLM 选图从单一 `selectedImageIndex` 升级为有序 Top-K（最多 4 张）候选列表，下载、画质校验或 VLM 拒审失败时自动顺延下一候选。
  - 修复 `isLikelyJunkImageURL` 对 `alt` 含 `icon` 的误杀；将竖长立绘宽高比下限 `minAvatarAspect` 从 `0.35` 放宽至 `0.25`；为图片下载附带来源页 Origin 级 `Referer` 及优先 `image/webp,image/jpeg,image/png` 的 `Accept` 头以减少防盗链 403 与 AVIF 不兼容失败。
  - 引入结构化分阶段诊断（搜索无结果、抓页受限/无图、文本核验未通过、下载失败、画质/比例不合、VLM 拒审），记录结构化日志并反馈至前端提示及审核队列 `web_search_note`。
- **增强取图源与现代网页提取能力（B）**：
  - 在 `internal/websearch` 共享路由层扩展可选图片搜索能力：Tavily `/search` 支持 `include_images: true` 与 `include_image_descriptions: true` 零额外配额返回图片候选；在 `native_then_search` 路由策略下，若原生搜索网页扒图不足且已配置 Tavily Key，则按需补发一次 Tavily 图片搜索。
  - 强化 `internal/netfetch` 网页元数据抓图：单页读取上限由 `256 KiB` 提升至 `1 MiB`，支持 `<link rel="image_src">`、`srcset` 最高分辨率选图与 `data-original`/`data-lazy-src` 懒加载属性，提高 `<img>` 兜底覆盖率以兼容 YouTube 频道页、Wiki 与现代前端站点。
- **手动「联网搜索候选头像」多候选挑选体验（C）**：
  - 艺人编辑抽屉点击「联网搜索候选头像」时，合并结构化图源（Deezer / Bangumi / Wikipedia）与增强版网页/图片搜索结果去重，经本地校验与 VLM（过滤明确垃圾图并保留中/高置信候选供人眼决策）后一次返回最多 4 张候选图。
  - 手动搜图候选采用**会话级轻量预览与采纳机制**（复用本地候选预览缓存与受签/短期 token，不提前写入 `artist_image_candidates` 待审队列），点击任意候选的「采纳为头像」直接写入 `artist_image_cache` 并记为有效头像，避免未采纳候选堆积到 `/admin/matches?tab=avatars` 或将落选候选误写进拒绝黑名单。
  - 艺人编辑抽屉内渲染响应式候选头像网格（预览图、尺寸、来源域名、置信度/AI 说明、采纳按钮），无结果时展示具体失败阶段与诊断说明。

## Capabilities

### New Capabilities
- `artist-avatar-web-discovery`: 艺人头像联网多源发现、VTuber/虚拟艺人身份与立绘兼容、Top-K 顺延回退、分阶段失败诊断，以及艺人编辑抽屉内不污染全局待审队列的多候选交互式挑选与采纳能力。

### Modified Capabilities
- `web-search-routing`: 扩展共享联网搜索路由以支持 Tavily `include_images` 图片候选返回，以及在 `native_then_search` 策略下网页取图不足时的按需 Tavily 图片补检。
- `artist-avatar-ai-audit`: 在全量审查重抓与待审队列手动找图无果时，将具体分阶段诊断摘要持久化到 `web_search_note`，并在重抓链路复用升级后的 Tier 3 多源取图与 Top-K 回退能力。

## Impact

- **Backend (`internal/websearch`)**: `tavily.go`、`registry.go`、`websearch.go` 新增图片搜索结果类型与可选 `SearchWithImages` / 图片补检能力。
- **Backend (`internal/netfetch`)**: `page_meta.go`、`image.go` 增强 HTML 图片提取上限、属性解析、垃圾图过滤规则、宽高比基线与 `Referer`/`Accept` 下载选项。
- **Backend (`internal/enrichment`)**: `artist_image_ai.go`、`artist_image_sources.go`、`artist_image_search_queue.go` 重构 Tier 3 搜索词、Prompt、Top-K 候选评估与分阶段诊断，新增手动多候选发现与会话级采纳逻辑。
- **Backend (`internal/http`)**: `app.go`、`artist_image_backfill.go` 扩展 `POST /admin/artists/{id}/image/web-search` 响应结构（保留向后兼容字段并新增 `candidates` 数组与 `diagnostic`），新增会话级候选预览与采纳端点。
- **Frontend (`internal/http/templates/artist.html`, `internal/http/assets/admin.js`, `internal/http/assets/pages.css`)**: 艺人编辑抽屉渲染多候选头像网格与诊断提示，遵循 `DESIGN.md` 与 `web-wide-screen-layout` 约束（含 2560px/3840px 宽屏与 375px 移动端适配）。
- **Tests**: Go 单元测试（`websearch`、`netfetch`、`enrichment`、`http`）及 Playwright E2E（`tests/e2e/custom-image.spec.js` 等）。
