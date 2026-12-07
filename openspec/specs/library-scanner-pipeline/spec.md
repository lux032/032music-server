# library-scanner-pipeline Specification

## Purpose

Defines single-pass library discovery, snapshot-driven incremental change detection, bounded concurrent file preparation, and fault-isolated batched persistence for the music library scanner.

## Requirements

### Requirement: Single-pass filesystem discovery avoids redundant stat and missing-LRC probes
Library discovery SHALL capture each discovered audio file's size and modification timestamp alongside the set of `.lrc` files encountered in the directory walk, avoiding repeated per-file `os.Stat` calls and skipping external `.lrc` probes when no matching `.lrc` file exists in the discovered directory set.

#### Scenario: Discovery captures audio metadata and skips absent LRC checks
- **WHEN** a scan walks a library containing audio files where most tracks have no sibling `.lrc` file
- **THEN** each discovered audio file carries its size and modification time from the directory walk without a second `os.Stat`, and external `.lrc` file reads run only for tracks whose sibling `.lrc` path was observed during discovery (still rejecting empty or BOM-only `.lrc` files)

### Requirement: Incremental scans classify unchanged files from a single library snapshot without per-file writes
Incremental scans SHALL preload the library's existing audio file snapshot in a single query and classify unchanged files, pending audio probes, and external `.lrc` changes in memory. Completely unchanged available files SHALL NOT trigger per-file database `SELECT` or `UPDATE` write transactions.

#### Scenario: Zero-change incremental scan avoids per-file audio_files writes
- **WHEN** an incremental scan runs on an already-indexed library with no added, modified, removed, unprobed, or `.lrc`-changed files
- **THEN** all discovered files are counted as skipped, zero per-file `audio_files` write transactions are executed, and all tracks remain available

#### Scenario: Incremental scan applies only probe backfill and LRC deltas on unchanged audio
- **WHEN** an incremental scan encounters unchanged audio files where a legacy track requires audio probing or a sibling `.lrc` file was added or removed
- **THEN** only the tracks requiring probe backfill or `.lrc` status changes are updated in storage, existing tracks remain available even if an audio probe update fails, and scan counters (`skipped`, `failed`, `processed`) match existing semantics

### Requirement: Scan preparation runs concurrently while track persistence commits in fault-isolated batches
For new, changed, or full-scan files, the scanner SHALL prepare metadata reading, audio probing, and artwork hashing/caching across a bounded concurrent worker pool while a single database writer commits prepared tracks in bounded batches with per-track savepoint isolation.

#### Scenario: Concurrent preparation deduplicates folder and artwork I/O safely
- **WHEN** a full or multi-album incremental scan processes multiple tracks sharing folder covers or identical embedded artwork concurrently
- **THEN** folder artwork lookup and artwork cache writes are thread-safe and deduplicated without data races, and every imported track receives its artwork metadata accurately

#### Scenario: Single failing track inside an import batch does not roll back sibling tracks
- **WHEN** a batch of tracks is imported and one track fails due to a database constraint or write error while sibling tracks in the same batch are valid
- **THEN** only the failing track rolls back via its savepoint, a scan error is recorded and `failed` is incremented for that track, and all valid sibling tracks in the batch commit normally

### Requirement: Scan safety guards and job accounting semantics remain intact
The optimized scanner SHALL preserve empty-discovery and >50% missing-ratio (S1) mount-loss guards, shutdown cancellation safety (never marking unseen files missing on cancelled scans), legacy creator conversion, identity rebuild (`StartIdentityRebuild`), and post-scan completion callbacks.

#### Scenario: Cancelled or unmounted scan never marks existing tracks missing
- **WHEN** a scan is cancelled mid-flight or discovers zero files (or fewer than half of previously available files) on a populated library
- **THEN** the scan job finishes with status `failed`, no previously available files are marked missing, and orphan cleanup is not executed

### Requirement: 被删除规则屏蔽的文件按跳过记账并在扫描状态中明确提示
因专辑规则键命中活跃 `delete` 规则或文件路径命中活跃单曲屏蔽规则（`track_delete_rules`）而被跳过的文件 SHALL NOT 计入 `processed`（已处理），也不得单独触发扫描后的孤儿清理。系统 SHALL 将每个被规则屏蔽的文件同时计入 `skipped` 与持久化的 `rule_skipped_files` 计数，在扫描完成日志中输出该计数，并在 `rule_skipped_files > 0` 时于控制台扫描状态中明确展示被屏蔽文件数及前往规则管理页的直达链接。

#### Scenario: 规则屏蔽文件计入跳过与规则跳过计数而非已处理
- **WHEN** 增量或完整扫描遇到命中活跃专辑 `delete` 规则或活跃单曲屏蔽规则的文件以及曲库中未变更的文件，且本次扫描没有新入库、标记缺失或永久清理的文件
- **THEN** 每个被规则屏蔽的文件同时递增 `skipped` 与 `rule_skipped_files`，`processed` 保持为 `0`，满足 `discovered == processed + skipped + failed`，且扫描结束后跳过孤儿清理

#### Scenario: 控制台在扫描期间与结束后展示规则跳过数量及跳转链接
- **WHEN** 最近一次扫描任务的 `rule_skipped_files > 0`
- **THEN** 服务端渲染的控制台页面与 `/admin/status` 轮询接口均返回 `ruleSkippedFiles`，并在页面上明确提示有多少文件被删除屏蔽规则跳过以及跳转至规则管理页的链接

### Requirement: 扫描阶段在读标签与音频探针前预过滤被屏蔽单曲文件并在导入层保留兜底校验
曲库扫描器 SHALL 在分类阶段预加载当前曲库的 `track_delete_rules` 相对路径集合，命中时在进入元数据解析与音频探针工作池前直接跳过并计入 `skipped` 与 `rule_skipped_files`；同时 `importTrackTx` SHALL 在写事务内保留对 `track_delete_rules` 的兜底校验，确保并发写入或直接调用导入接口时被屏蔽文件也不会重新入库。

#### Scenario: 命中单曲屏蔽规则的文件在扫描预过滤阶段跳过且不触发元数据读取
- **WHEN** 增量或完整扫描遍历到其 `relative_path` 存在于 `track_delete_rules` 的音频文件
- **THEN** 扫描器不调用该文件的元数据读取与音频探针函数，直接将其计入 `skipped` 与 `rule_skipped_files`，且该文件仍计入 `discovered` 以避免误触发 S1 缺失保护

#### Scenario: 直接调用或并发执行 ImportTrack 时仍被单曲屏蔽规则拦截
- **WHEN** 某文件在扫描预过滤后、入库提交前被管理员从曲库移除，或测试/调用方直接调用 `ImportTrack` / `ImportTrackBatchDetailed` 导入已存在于 `track_delete_rules` 的路径
- **THEN** `importTrackTx` 检测到该路径存在于 `track_delete_rules`，返回 `RuleSkipped: true` 且不写入 `audio_files`、`tracks` 或 `albums`

### Requirement: 控制台常规曲库扫描区分任务类型、展示作业级报错并在诊断面板分页查看失败文件
系统 SHALL 基于 `scanner.go` 既有持续写入的 `scan_errors`，在控制台（`/admin`）与 `/admin/status` 补齐受认证保护的分页读取及经 `LEFT JOIN release_group_rebuild` 区分常规扫描与 RG 重建的类型去重；当前失败文件以最近一次已完成常规扫描为准，作业级 `error_message` 以 `danger` 展示在扫描卡，文件级失败通过 `.diag-rail` 查看，侧栏不得再提示「请查看控制台日志」。

#### Scenario: 常规扫描出现单文件读取或导入失败时在诊断面板分页查看
- **WHEN** 最近一次已完成常规曲库扫描存在 2 个记录于 `scan_errors` 的失败文件（如 `metadata_failed` 与 `import_failed`），管理员访问 `/admin` 并点击扫描卡片中的「查看」入口
- **THEN** 右栏 `.diag-rail`（移动端为底部弹出面板）按需请求 `/admin/scan/jobs/{id}/errors.json` 展示这 2 个文件的相对路径、中文错误分类、可读原因、折叠原始错误与发生时间，并显示总数与「加载更多」分页状态

#### Scenario: 常规扫描当前失败文件以最近一次已完成常规扫描为准且与 RG 重建去重不重复报警
- **WHEN** 曲库执行了关联 `release_group_rebuild.scan_job_id` 的发行组身份重建并产生 135 条文件读取失败，而最近一次已完成常规扫描为 0 失败
- **THEN** 控制台常规扫描卡片与扫描历史通过 `LEFT JOIN release_group_rebuild` 准确标识 RG 重建类型，常规扫描当前失败文件不重复计入该 RG 重建失败，杜绝同一批失败在扫描卡与 RG 卡重复报警

#### Scenario: 扫描触发空目录或缺失过半保护中止时以 danger 语义展示原因并消除侧栏死链
- **WHEN** 曲库扫描因挂载异常触发 S1 保护并以 `status='failed'` 结束（`scan_jobs.error_message` 非空）
- **THEN** 控制台扫描卡片以 `danger` 语义直接展示作业级错误原因与处理建议，同步归零常规计数；侧边栏健康行 `#sidebar-scan` 同步指示失败状态并点击直达控制台/打开扫描诊断面板，不再出现「请查看控制台日志」死链文案

#### Scenario: 后续成功常规扫描刷新当前状态后旧失败记录仍保留于默认折叠的扫描历史
- **WHEN** 此前一次常规扫描存在 3 个失败文件，随后新一次常规扫描全部成功（`failed_files = 0`）
- **THEN** 控制台主扫描卡片恢复健康零噪音态（不再展示过期文件失败入口），管理员仍可展开默认折叠的「最近扫描记录」查看历史列表（含扫描类型、起止时间、耗时与状态），并点击旧任务的「失败 3」在 `.diag-rail` 查看该次扫描的 `scan_errors` 明细

### Requirement: 发行组身份重建失败文件清单显式展示总数并支持诊断面板分页
控制台 MusicBrainz Release Group 身份重建卡片展示读取失败文件清单时，SHALL 显式返回总失败数并在 `.diag-rail` 中以 `offset` +「加载更多」（`limit <= 100`）分页加载，不得静默截断前 100 条却仅按当前切片长度显示总数，且在 `2560px`/`3840px` 宽屏与 `375px` 移动端保持无溢出与零状态静默。

#### Scenario: 发行组身份重建失败文件超过 100 个时明确提示总数并可加载至尾页
- **WHEN** 某次发行组身份重建共产生 135 条 `scan_errors` 失败记录，管理员在控制台点击 RG 卡片的失败文件「查看」入口
- **THEN** `.diag-rail` 明确标注总计 `135` 个失败文件，通过「加载更多」依次拉取后续页直至完整展示第 131–135 条真实文件路径，且错误代码以可读中文分类呈现

#### Scenario: 宽屏与移动端下控制台扫描诊断与零状态保持无溢出排布
- **WHEN** 管理员在 `2560px`/`3840px` 宽屏与 `375px` 移动端打开 `/admin` 查看常规扫描或 RG 诊断面板，或处于零失败健康态
- **THEN** 页面继续遵循 `#app-main` 无固定 `max-width` 与 `.admin-wrap` 居中宽画布，长文件路径自动断行不撑破面板与视口，全页无横向溢出（`scrollWidth <= innerWidth`）；零失败时不渲染空失败提示噪音

### Requirement: 曲库扫描精确识别本次全新入库的曲目与专辑增量并对非日常扫描静默
曲库扫描管线在提交入库结果时 SHALL 区分全新插入的曲目与已有曲目的重扫、标签更新或缺失恢复，仅将真正新创建的曲目按所属专辑聚合成完成扫描的新增增量（含新增曲目数及专辑是否为本次新建）。对于扫描前曲库为空的首次建库、发行组身份重建（`StartIdentityRebuild`）、旧创作者转换扫描，以及被中止或失败的扫描，系统 SHALL 不产出常规新增入库通知增量。

#### Scenario: 日常增量扫描区分全新曲目与已有曲目更新
- **WHEN** 已有曲库执行一次增量扫描，其中 `3` 个文件为全新音频文件、`2` 个文件为既有曲目修改标签触发重扫、`1` 个文件为此前 `missing` 文件恢复可用、`1` 个文件命中屏蔽规则被跳过
- **THEN** 扫描完成增量仅包含该 `3` 首全新曲目及其所属专辑归属，不包含修改标签、缺失恢复或规则跳过的文件

#### Scenario: 首次空库建库、发行组重建与旧创作者转换扫描静默不产出新增增量
- **WHEN** 扫描前曲库没有任何既有音频文件（首次建库），或管理员启动发行组身份重建（`StartIdentityRebuild`）或旧创作者转换扫描并成功完成
- **THEN** 曲库正常入库与完成常规后处理，但不向新音乐入库通知消费者派发新增增量

#### Scenario: 扫描中途取消或触发 S1 保护失败时不派发新增增量
- **WHEN** 扫描在导入部分全新文件后因服务停机取消或触发 S1 缺失过半保护而以失败结束
- **THEN** 扫描不触发完成后的新增入库通知派发
