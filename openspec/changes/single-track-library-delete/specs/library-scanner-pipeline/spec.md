# Spec Delta

## MODIFIED Requirements

### Requirement: 被删除规则屏蔽的文件按跳过记账并在扫描状态中明确提示
因专辑规则键命中活跃 `delete` 规则或文件路径命中活跃单曲屏蔽规则（`track_delete_rules`）而被跳过的文件 SHALL NOT 计入 `processed`（已处理），也不得单独触发扫描后的孤儿清理。系统 SHALL 将每个被规则屏蔽的文件同时计入 `skipped` 与持久化的 `rule_skipped_files` 计数，在扫描完成日志中输出该计数，并在 `rule_skipped_files > 0` 时于控制台扫描状态中明确展示被屏蔽文件数及前往规则管理页的直达链接。

#### Scenario: 规则屏蔽文件计入跳过与规则跳过计数而非已处理
- **WHEN** 增量或完整扫描遇到命中活跃专辑 `delete` 规则或活跃单曲屏蔽规则的文件以及曲库中未变更的文件，且本次扫描没有新入库、标记缺失或永久清理的文件
- **THEN** 每个被规则屏蔽的文件同时递增 `skipped` 与 `rule_skipped_files`，`processed` 保持为 `0`，满足 `discovered == processed + skipped + failed`，且扫描结束后跳过孤儿清理

#### Scenario: 控制台在扫描期间与结束后展示规则跳过数量及跳转链接
- **WHEN** 最近一次扫描任务的 `rule_skipped_files > 0`
- **THEN** 服务端渲染的控制台页面与 `/admin/status` 轮询接口均返回 `ruleSkippedFiles`，并在页面上明确提示有多少文件被删除屏蔽规则跳过以及跳转至规则管理页的链接

## ADDED Requirements

### Requirement: 扫描阶段在读标签与音频探针前预过滤被屏蔽单曲文件并在导入层保留兜底校验
曲库扫描器 SHALL 在分类阶段预加载当前曲库的 `track_delete_rules` 相对路径集合，命中时在进入元数据解析与音频探针工作池前直接跳过并计入 `skipped` 与 `rule_skipped_files`；同时 `importTrackTx` SHALL 在写事务内保留对 `track_delete_rules` 的兜底校验，确保并发写入或直接调用导入接口时被屏蔽文件也不会重新入库。

#### Scenario: 命中单曲屏蔽规则的文件在扫描预过滤阶段跳过且不触发元数据读取
- **WHEN** 增量或完整扫描遍历到其 `relative_path` 存在于 `track_delete_rules` 的音频文件
- **THEN** 扫描器不调用该文件的元数据读取与音频探针函数，直接将其计入 `skipped` 与 `rule_skipped_files`，且该文件仍计入 `discovered` 以避免误触发 S1 缺失保护

#### Scenario: 直接调用或并发执行 ImportTrack 时仍被单曲屏蔽规则拦截
- **WHEN** 某文件在扫描预过滤后、入库提交前被管理员从曲库移除，或测试/调用方直接调用 `ImportTrack` / `ImportTrackBatchDetailed` 导入已存在于 `track_delete_rules` 的路径
- **THEN** `importTrackTx` 检测到该路径存在于 `track_delete_rules`，返回 `RuleSkipped: true` 且不写入 `audio_files`、`tracks` 或 `albums`
