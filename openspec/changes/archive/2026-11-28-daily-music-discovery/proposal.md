# Proposal

## Why

现有的「发现新音乐」能力定位为**本地曲库补漏**：以本地已入库艺人的 MusicBrainz ID、本地作品的 Bangumi 关联及本地播放信号为锚点，要求完成发行组（Release Group）身份重建，且下载任务强绑定 RGID 与入库文件证据。这无法覆盖跨平台真实收听轨迹下的三类高频发现需求：及时的新歌提醒（MusicButler 关注流）、已听非核心艺人的近 6 个月漏听新作、以及陌生相似圈层艺人的低噪发掘；同时，流媒体首发新歌往往在 MusicBrainz 尚未编目，强依赖 RGID 会阻断直接搜种下载。

本变更在完整保留现有「曲库补漏」能力的前提下，于 `032music-server` 内新增一套以 **ListenBrainz 跨平台收听记录 + MusicButler 发行流 + 免费结构化目录与站内 AI 辅助** 驱动的**「每日发掘」**能力，并与站内 Jackett + qBittorrent 下载链路解耦对接，实现 Web 面板浏览推荐并一键搜种下载，下载完成即可交由外部刮削器（如 MusicAutoTagger）整理入库。

## What Changes

- **保留既有能力不变**：现有基于 MusicBrainz Release Group 与 Bangumi 作品映射的「曲库补漏」发现及 RG 入库对账流程完整保留。
- **新增「每日发掘」发现引擎与数据模型**：
  - 扩展 `internal/listenbrainz` 补充公开只读 API 客户端（`week`/`quarter`/`all_time` 艺人统计、`listens` 时间窗翻页、ListenBrainz Labs 相似艺人），仅需公开用户名即可工作。
  - 新增 MusicButler 私人 RSS/XML 发行流直读与解析（Feed URL 视为敏感凭据进行脱敏存储与备份恢复保留）。
  - 实现艺人多名义归并（自动复用本地艺人合并链/别名，并支持在设置页自行维护外部名义等价组），动态计算 Top 30 常听艺人及近期上升艺人，不预设任何个人默认值。
  - 实现三条发掘通道（方案 A）：
    1. **新歌提醒**（不占额度）：MusicButler Feed 交叉 ListenBrainz `listens` 剔除已听，标注常听/上升与本地曲库是否已有。
    2. **库内未听**（与通道 3 共享默认 0–3 条/期额度）：从 ListenBrainz 非 Top 30 已听艺人中轮询抽查，经 iTunes / Apple Music 公开目录（JP）及 MusicBrainz/ListenBrainz 核验近 6 个月真实发行，并用 `listens` 核实 0 播放。
    3. **发掘新音乐**（共享 0–3 条/期额度，宁缺毋滥）：结合 ListenBrainz Labs 相似艺人、MusicBrainz 关联与站内 `aiclient` 扩圈，经确定性核验 0/极低播放及真实发行目录（缺失时由 `websearch` 兜底）后，由 LLM 筛选并生成一句口味关联理由。
  - 自动化持久化状态管理：已报/已听/已忽略/已下单永久去重；未来发行日自动归入「即将发行/待查」（支持手工添加）并在到期日复核浮出；基于目录曲目表自动识别专辑收录旧单曲，避免旧单重报并标注未听新曲数。
- **解耦获取（Acquisition）对 RGID 的强依赖**：
  - 扩展 `internal/acquisition` 及对应 SQLite 存储，支持无 RGID 的通用获取目标（以 `target_key` 区分曲库补漏 RG 目标与每日发掘条目目标），共用既有 Jackett 搜种弹窗、15 分钟结果快照、bencode InfoHash 冲突锁、qBittorrent multipart 上传与同一 Category 设置。
  - 无 RGID 的获取任务追踪至 qBittorrent 下载完成即进入终态 `DOWNLOADED`（不再进入 `AWAITING_LIBRARY` 等待 RG 文件证据，不触发 72 小时入库超时告警），刮削与入库交由外部刮削器与曲库扫描处理。
- **Web 界面与样式原型前置**：
  - 先交付静态 HTML 交互样式原型 `prototypes/daily-discovery.html` 供确认样式与布局。
  - 正式页面挂在 `/admin/discover` 顶层切换下（`每日发掘` | `曲库补漏` | `获取中`），「每日发掘」不受本地 RG 身份未就绪（`ErrIdentityNotReady`）门禁阻断；默认按每日定时生成一期简报按日期归档，同时提供手动刷新与「今天再挖一批」按钮。
  - 所有用户专属配置项（ListenBrainz 公开用户名、MusicButler Feed URL、外部别名等价组、定时开关等）均不预设个人默认值，留空由用户在设置界面自行填写。
- **明确非目标（Out of Scope）**：
  - 本期不实现任何外部主动消息推送（Telegram / Bark / Webhook / Email / 对外 RSS 等），仅以 Web 简报面板浏览与直接搜种下载为主。
  - 不使用 Last.fm，不引入 MusicAutoTagger API 对接或做种管理。

## Capabilities

### New Capabilities
- `daily-music-discovery`: 基于 ListenBrainz 跨平台收听记录、MusicButler 发行流、免费结构化目录与站内 AI 辅助的每日音乐发掘简报、待查与旧单去重管理、Web 面板展示及无 RGID 解耦的 Jackett/qBittorrent 引导下载能力。

### Modified Capabilities
<!-- 现有 recommendation-and-discovery-engine、web-search-routing、sqlite-storage-foundation 等规范的既有需求保持不变，不引入破坏性修改。 -->

## Impact

- **数据库**：新增 SQLite 迁移（从 `097` 起），包含每日发掘设置与密钥保护、艺人外部别名等价组、发掘期次与条目、历史去重与待查清单、以及对 `acquisition_searches` / `acquisition_tasks` 的向后兼容扩展（允许无 RGID 的通用获取目标与 `DOWNLOADED` 终态，保留既有全部索引与 RG 任务行为）。
- **后端模块**：
  - 扩展 `internal/listenbrainz`（公开统计、listens 翻页、Labs 相似艺人只读接口）；
  - 新增 `internal/dailydiscovery`（MusicButler RSS 抓取、iTunes/Apple Music 公开目录客户端、三通道引擎、曲目表旧单识别、待查调度与定时任务）；
  - 扩展 `internal/acquisition` 与 `internal/storage/acquisition_*.go`（支持 RG 可选目标、`DOWNLOADED` 状态及统一任务视图）；
  - 复用 `internal/sourcegate`、`internal/netfetch`、`internal/aiclient`、`internal/websearch` 及备份恢复凭据保留机制（`preserveCredentials`）。
- **Web 与路由**：扩展 `internal/http/discovery.go`、`internal/http/acquisition.go`、`internal/http/templates/discover.html`、`internal/http/assets/discovery.{js,css}`，并新增每日发掘设置与简报 API 路由；实施前先产出 `prototypes/daily-discovery.html`。
