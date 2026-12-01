# Changelog

本项目值得记录的更新都写在这里。格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循 [Semantic Versioning](https://semver.org/lang/zh-CN/)。

未单独发布到 GitHub 的本地迭代（1.4.3–1.4.24）已全部包含在 1.5.0 中。

## [Unreleased] - 2026-12-01

> `main` 分支开发版 `1.6.10-dev`：尚未评审、未创建 Release；latest Release 仍为 `v1.5.1`。

### Added

- OXYZ 陪伴状态：O 原点、X 记忆、Y 心情能量、Z 日程事件；事实快照（软 300 / 硬 480）、`<thought>` 内心戏、一致性复验、夜间演化、主动消息与事件随机采样。
- 人生底座 P0：`life_profile` / `life_schedule` / `life_state`；世界语义、日程块、当前时段、离线恢复、戏剧点、Y 轻联动。
- 人生底座 P1-1：`wealth_state`（rich/comfortable/tight/broke）、发薪日/月底结算、财富→Y 联动与短月/时区防呆；不做账本与负债。
- 人生底座 P1-2：`life_social_ties` / `life_private_facts`；按好感度阶段披露 public/familiar/close/secret；secret 只给氛围；7 天合并与已解决心事清理。
- 人生底座 P1-3-1：固定公历节日（元旦/情人节/劳动节/儿童节/国庆/圣诞），仅现代人类世界生效；节日软事实与戏剧点分离。
- 人生底座 P1-3-2（开发中）：`z_event_pool` 事件链字段、夜间因果延续、最多 3 节点/5 天、激活时 Z −5 / Y −0.05 只应用一次、`CloseEventChain` 闭合 API。
- heartbeat 改为进程内只读检查：服务/磁盘/进程/日志/数据库；正常静默，异常发直白中文；不再经模型或 server_shell。

### Changed

- 时间感知阈值从 8h 调整为 4h；当前生活时段随快照注入。
- 自动联网失败后 10 分钟熔断，避免 DNS 抖动叠加超时。
- 本机状态真实执行后若漏写「执行命令/输出结果」标题，程序按真实工具报告确定性补标题。
- Office worker 连续启动失败采用 1→2→4→8→16 分钟退避封顶，成功即重置。
- 部署备份目录纳入保留：最新 3 个且不超过 30 天。

### Fixed

- 升级兼容：旧 `z_event_pool` 缺少事件链字段时自动 `ALTER TABLE` 补齐，避免 `1.6.10-dev` 在旧库上启动失败。
- 夜间 retell JSON 解析容忍代码围栏与多余尾字符，避免旧事重述被静默跳过。
- 快照中的生活事实改为可观察事实，不注入“不要主动汇报”等指令词。
- 社交义务新增 `obligation_at`，只在 ±12h 内参与戏剧点；secret 氛围 24h 冷却；旧 secret 解密后不再阻塞新 secret。

### Pending

- P1-3-3 secret 解锁、事件链快照因果文案、用户文本反向联动的 Router 信号层尚未完成。
- `main` 当前不是正式发布版，未打 tag、未更新 Release。

## [1.5.1] - 2026-11-29

### Added

- Vibe 的 shell 在 Linux 上默认用 bubblewrap 沙箱执行（`vibe.sandbox=auto|required|off`）：系统目录只读，其他账号目录、`/root`、`/var` 不可见，进程与宿主隔离；缺少 bwrap 时 `auto` 回退降权执行、`required` 拒绝执行。
- Shell 删除审计：单轮删除超过 20 个文件或 10MB 时，Vibe 写入 DEVLOG 并通过微信提示可 `/undo` 回滚。
- 系统回执统一人设化包裹：文件回执、提醒回执、搜索/链接结果、错误与空回复由模型写一句开场白和收尾白，正文逐字保留。
- 本机运维问题识别：服务器、磁盘、内存、CPU、进程、端口、日志、systemd、docker 等问题优先交给模型执行 `server_shell`，不再误走联网搜索。
- 搜索子命令：`/search list`、`/search source <编号|名称>`、`/search on|off`、`/search time ...`。

### Changed

- 移除全部旧命令：`/mod`、`/mod-t`、`/modt`、`/word`、`/excel`、`/img`、`/voices`、`/s`、`/se`、`/sengine`、`/memory`、`/clear`、`/info`、`/cwd`；统一使用 `/model`、`/export`、`/search`、`/mem`、`/new`、`/status`、`/cd`。中文别名与助手名前缀（`/gm`、`/glm`、`/cc` 等）保留。
- 文件回执精简，只保留文件名、大小和读取状态，不再夹带生硬的引导语。
- `server_shell` 要求运维/诊断回复先给出执行的命令代码块，再附关键原始输出，最后解释结论。
- 文档：README 按标准结构重排；新增 CHANGELOG；ADVANCED 增加“切换服务商与模型”章节与 Vibe 沙箱说明。
- GitHub Actions 升级到 Node24 版本（checkout v7、setup-go v7、upload/download-artifact v7/v8、action-gh-release v3）。

### Fixed

- 修复任意消息触发已登记产出物批量重发的问题；登记时过滤 `.git`、`__pycache__`、`venv` 等可再生目录。
- 修复模型未就绪时的 `[echo]` 回显和服务器路径暴露，改为中性提示。
- 修复模型报错直接回显原始错误，改为按限流/超时/鉴权/5xx/上下文超长分类提示。
- 修复模型空回复导致静默无响应，先用人设补一句，仍失败则回中性提示。
- 修复收尾台词重复正文建议、链接摘要失败时冒充总结、非文本消息无提示等问题。
- 修复搜索引擎子命令被普通搜索检测提前截获（`/search list` 被当成搜索词）。

## [1.5.0] - 2026-11-29

### Security

- P0-1 附件与文件读取的跨账号越权与 TOCTOU：附件根按账号与用户收敛，改用 `os.OpenRoot` 句柄读写并复核路径。
- P0-2 Shell 身份退化与凭据路径绕过：root 下禁止空用户名执行，`/root` 前缀与通配/引号变形不再绕过保护名单。
- P0-3 收敛排除目录清单：Vibe 打包与扫描共用唯一名单，优先用 `git ls-files` 遵守项目 `.gitignore`。
- P0-4 Vibe 开关 Unicode 空白绕过：命令切分改用 `unicode.IsSpace`，全角空格与 Tab 不再绕过管理员开关。
- 危险命令确认门覆盖 `xargs`、`find -exec/-execdir` 包裹形态，并补充 `git clean`、`git reset --hard`、`git checkout --`、`git restore --`、`dd ... of=`。

### Fixed

- P1-A 管理员首次切换助手后被写 0，生图/视频/Vibe 功能被永久关闭。
- P1-B 产出物配额按实际文件大小检查，单个大文件不再绕过。
- P1-C 损坏的 `jobs.json` 先备份为 `.corrupt-<ts>`，不再用空列表覆盖。
- P1-D Vibe 重试竞态：`RunEpoch` + 原子 `running`，旧 goroutine 不再覆盖新轮状态。
- P1-E 工具轮次用尽时追加一次无工具总结，不再整轮丢弃。
- P1-F 主 agent 接入工具结果预算（24000），多轮输出不再无限增长。
- P1-G setup 草稿批次逐条处理，剩余消息不再被标记已读后丢失。
- P1-H iLink `ret`/`errcode` 任一非零即失败退避，消除无退避空转。
- P1-I 管理员降权时回收原管理员的生图/视频/Vibe 开关。
- P1-J 检查点快照写入后按实际大小校验配额。
- P1-K CLI resume 失败时清除失效会话并提示重发，不再每条消息都失败。
- P2-1 SQLite PRAGMA 改为 DSN 级，连接重建后仍生效。
- P2-2 媒体清理按账号执行，不再跨账号删除。
- P2-3 产出物登记冲突时刷新过期时间，活跃文件不会被提前清理。
- P2-4 Vibe 关闭后，裸“确认/执行”不再推进任务或批准特权命令。
- P2-5 限流等待不再占用并发槽，同模型其他会话不受阻塞。
- P2-6 限流器按 endpoint + key + model + 配额指纹跨实例共享。
- P2-7 重试父任务终态由子任务回写，不再提前标记成功。
- P2-8 消息已发送后投递状态写库失败只记日志，不回到 `sending` 二次认领。
- P2-9 Vibe `runTask` 使用入口快照，消除 pause→retry 窗口内的读写竞争。
- P2-10 Anthropic 重试后的传输层错误保留为网络错误，降级判断可识别。
- P2-11 monitor worker 退出前复查批次，消息不再滞留到下次发言。
- P2-12 上下文摘要截断保留最近尾部内容，不再从最旧内容开始裁。
- P2-13 待降级请求不被后续失败消息覆盖，`/retry` 重放用户原问题。
- P2-14 未配置配额检查时显式告警，不再静默无限制写入。
- P2-15 检查点清理按最旧优先分页，先删文件成功再删记录。
- P2-16 VACUUM 改为一次性切换增量模式，之后只做 `incremental_vacuum`。
- P2-17 配置增加 `config_version`，旧版程序拒绝加载更高版本配置。
- P2-18 去重时回收无引用的孤儿产出物文件。
- P2-19 Windows Office 根按账号派生，创建失败则禁用 Office，不再跨账号共享。
- P3 15 项：hermes 精确判定、sidecar 归属解析、Anthropic 400 下调 max_tokens 重试、CDN 读取超时按读重置、`NormalizeAccountID` 拒绝路径字符、CLI 流式行上限提升到 8MB、媒体扩展名补齐、pytest 前缀判定、主账号 scoped 命名、Vibe 审批边界、cron 身份与配额上下文等。

### Added

- 包含 1.4.3–1.4.24 的本地迭代：分层帮助（`/help`、`/help all`、`/help cn`）、Vibe 每用户单任务与 `/vibe pause|switch`、自动创建并维护 `DEVLOG.md`、Vibe 证据校验与系统代跑验证、零测试与空项目守卫、unittest 目录自动定位、重试重置熔断、多账号隔离（A–E 阶段与每账号 Linux 用户）、磁盘配额治理、任务中心、会话检查点、知识库、产出物文件库、Office 编辑、Windows 双击启动等。

### Changed

- 发行资产统一为 `WeClaw-Plus_*` 裸二进制及逐文件 `.sha256`，不再提供完整包、旧名别名或汇总校验文件。

## [1.4.2] - 2026-11-29

### Fixed

- GitHub Actions 事件未投递：重写仓库 Actions 权限后恢复 push/tag 触发。
- Linux 专属测试失败：空用户名下的 chown 不再调用 `user.Lookup`；Shell 超时测试改用前台等待进程组。

### Added

- Release 工作流支持 `workflow_dispatch` 与 `tag` 输入，可在 Actions 页面指定标签构建。
- README 新增 GitHub Actions 章节：fork 启用、触发方式、Artifact 下载与排障。

### Changed

- 版本号更新为 1.4.2，README、进阶文档与工作流示例同步。

## [1.4.1] - 2026-11-29

### Added

- 仓库更名为 `KonoLLo/WeClaw-Plus`，产品名统一为 **WeClaw·Plus**；新增个人定制版声明与 **KonoLLo × QoderCN** 联合创作署名。
- 新增 `ADVANCED.md` 进阶操作指南；重写标准 README。
- 发行资产改为 `WeClaw-Plus_*`，保留旧 `weclaw_*` 兼容别名与升级回退。

### Changed

- MIT 许可证增加 WeClaw·Plus 修改版权行。
- CI / Release 工作流与安装脚本同步新资产命名。

### Notes

- 当时的 GitHub Actions 未投递事件，v1.4.1 由本地构建后手动创建 Release；现网仍运行 1.4.0，未自动升级。
