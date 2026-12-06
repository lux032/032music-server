# Spec Delta

## ADDED Requirements

### Requirement: 扫描完成后自动清理已消失文件对应的僵尸单曲屏蔽规则
当曲库扫描未取消且通过空发现与超过 50% 缺失比例（S1）挂载保护后，对于 `track_delete_rules` 中任意单曲屏蔽规则，若其 `relative_path` 在本次扫描中未出现在磁盘发现文件集合内，且该文件所在目录及其任意上级目录未因文件系统读取错误被跳过，系统 SHALL 自动删除该条过期的单曲屏蔽规则；磁盘上仍存在的被屏蔽文件对应的规则 SHALL 保持不变，且无过期规则时不获取数据库写锁。

#### Scenario: 被屏蔽单曲的磁盘文件被移走后自动清理僵尸规则
- **WHEN** 某首单曲此前被从曲库移除并写入 `track_delete_rules`，之后对应音频文件从磁盘删除或移走，且一次正常扫描发现了曲库中其他文件并通过 S1 挂载保护
- **THEN** 系统自动删除该条过期单曲屏蔽规则，后续若在相同路径放回音频文件，增量扫描可正常入库

#### Scenario: 被屏蔽单曲仍留在磁盘上时保留规则且不重新入库
- **WHEN** 被移除单曲的音频文件仍位于磁盘原路径
- **THEN** 后续增量与完整扫描均保留该条 `track_delete_rules` 记录，该单曲不会重新入库

#### Scenario: 扫描取消、触发挂载保护或目录不可读时绝不清理单曲屏蔽规则
- **WHEN** 扫描被中途取消、发现文件数为 0、触发超过 50% 缺失比例（S1）保护，或该文件路径所在目录及上级目录位于 `unreadableDirs`
- **THEN** 系统保留所有受影响的 `track_delete_rules` 记录不做清理

### Requirement: 管理员可在规则管理页与控制台查看并解除单曲屏蔽规则
管理后台规则页（`/admin/library/rules`）SHALL 展示全部已存储的单曲屏蔽规则（`track_delete_rules`），呈现歌曲标题、原所属专辑标题、文件相对路径与创建时间，并在通过管理员鉴权与 CSRF 校验后支持单条或批量解除（可选解除后立即触发增量扫描）；控制台总览（`/admin`）SHALL 将单曲屏蔽规则数量纳入规则摘要统计。

#### Scenario: 管理员在规则页查看单曲屏蔽规则并解除恢复入库
- **WHEN** 已登录管理员打开 `/admin/library/rules` 并携带有效 CSRF 令牌提交 `POST /admin/library/rules/tracks/delete` 解除选中的单曲屏蔽规则（含 `rescan=1`）
- **THEN** 选中的 `track_delete_rules` 记录被删除，系统立即启动增量扫描，对应磁盘文件在扫描后恢复入库

#### Scenario: 解除单曲屏蔽规则严格校验管理员登录态与 CSRF 令牌
- **WHEN** 未登录请求或缺失/无效 CSRF 令牌的请求提交 `POST /admin/library/rules/tracks/delete`
- **THEN** 系统拒绝该请求且不修改任何 `track_delete_rules` 记录

#### Scenario: 控制台总览展示包含单曲屏蔽在内的规则总数与分项计数
- **WHEN** 数据库中存在专辑屏蔽规则、单曲屏蔽规则与专辑合并规则，管理员访问 `/admin`
- **THEN** 控制台规则卡片准确展示专辑屏蔽、单曲屏蔽与合并三项计数及总计，并链接至 `/admin/library/rules`

#### Scenario: 宽屏、移动端与零状态下规则管理页单曲区块保持规范排布
- **WHEN** 管理员在 `2560px`/`3840px` 宽屏与 `375px` 移动端打开 `/admin/library/rules`（分别在存在长路径单曲规则与零单曲规则两种状态下）
- **THEN** 页面维持 `#app-main` 无固定 `max-width` 与 `.admin-wrap` 居中宽画布，长相对路径正常断行不撑破表格或视口（`scrollWidth <= innerWidth`），无单曲屏蔽规则时以规范 `.zero-state` 展示空状态提示
