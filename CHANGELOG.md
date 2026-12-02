# Changelog

本项目值得记录的更新都写在这里。格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循 [Semantic Versioning](https://semver.org/lang/zh-CN/)。

未单独发布到 GitHub 的本地迭代（1.4.3–1.4.24）已全部包含在 1.5.0 中。

## [1.6.2] - 2026-12-02

### Added

- v7 中英双语命令系统：主命令、更多命令、管理员命令全部切换为 v7 名称，旧命令不再注册。
- `/状态` / `/stat` 改为角色状态；`/诊断` / `/diag` 查看技术状态与上下文预算。
- `/发图` / `/resend`：重发最近一张入站图片。
- `/文件` / `/file` 管理员入口，统一分发导出、资料、产物与撤销。
- 17 家 `/setup` 服务商各保留一个短别名；`/agent` 列表显示当前账号可用别名。
- `/setup` 自定义模型支持一次输入多个，用逗号、分号、空格或换行分隔。
- Gemini 模型列表改用原生 `x-goog-api-key` 并解析 `models` 响应。

### Changed

- `/发我` / `/send`、`/复盘` / `/rev`、`/搜索源` / `/src` 改为斜杠命令。
- 修复账号 2 入站图片被模型回显后重复发送的问题；任务投递也会清理附件路径行。
- 旧命令只在内部 handler 复用，对外统一提示命令不存在。

### Fixed

- `/setup` 选择 Gemini 后查不到模型列表。
- 回复文本残留入站图片文件名。

## [1.6.10-dev] - 2026-12-01（已并入 1.6.2）


> 1.6.10-dev 开发记录已并入 1.6.2。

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
- Release 只构建并发布 Linux/Windows 的 amd64/arm64 裸二进制，不再生成 macOS 包；`install.sh` 在 macOS 上直接提示改用源码构建。
- 智能搜索（回复前自动联网）改为默认关闭：新账号默认关，已有账号启动时一次性迁移为关；`/search on` 手动开启后保持。
- 管理员账号不再使用历史遗留的配置人设/助手列表：`/agent` 只列数据库服务商；旧的 config `system_prompt` 首次启动迁入账号级人设，对全部服务商生效；启动默认助手读数据库，`/setup` 的选择重启后保持；`/cs` 可直接切到 custom。
- 主聊天 system prompt 默认加入合并后的【事实约束】：回复必须由本轮事实推演，不得自行添加额外事实；涉及双方的信息保留主体、对象、动作方向、条件和“请求/答应/计划/已完成”状态，降低编造、主语倒置和语气升级；记忆提取、空回复兜底和生图提示词路径不受影响。
- 主聊天 system prompt 增加【整体回应】：把本轮消息当整体理解，不把一句话里的多个分句拆成两轮分别回应，避免回复看起来像两段拼接。
- 主聊天 system prompt 增加【规则优先级】：事实约束、整体回应和回复长度优先于人设，人设不得覆盖这些规则；所有账号默认生效。
- 主聊天 system prompt 增加【场景推进】：连续场景中用户只给简短反馈时，助手可主动推进一小步，不替用户做决定；触发看当前对话，不要求声明“角色扮演”。
- 修复 z_plan 已在旧版本完成但 `life_profile` 缺失时当天不补日程的问题：夜间任务会补跑 profile/schedule，不重复写 Z 事件。
- 事件链快照补因果文案：后一节点按 `chain_id + step-1` 回查上一节点标题，拼成“（因为…）”；查不到不拼，不跨链猜测。
- z_plan 事件链 Prompt 增加正向/温情链优先要求，避免每天只生成生病、倒霉等负面链。
- 新增 P1-4 用户文本反向联动：仅存在开放事件链时做 1.5 秒语义分类；`heal/close` 关链并同事务恢复 Z/Y，`hurt` 扣 Y 并保留中性状态事实；无开放链零调用。
- 新增 P1-4 v1.1 复合联动（封版待发布，未部署）：`y_impulse_state` 提供 90 分钟短期心情余波（heal/close +0.08、hurt −0.08，刷新不累加）；`signal_highlights` 记录 heal/close/hurt 原话，日复盘由模型决定是否转为长期记忆，只有模型成功返回后才标记消费。关链、数值、impulse、高光同事务；hurt 冷却标记同事务回滚；日复盘顺带清理超过 30 天仍未消费的高光。
- 新增 P1-3-3 secret 解锁（本地完成，未部署）：关系 ≥ 熟络时，用户对开放事件链给出 `heal/close`，同一事务把最早一条 secret 心事降为 familiar；只改可见度，不写台词。夜间 z_plan 不能把已解锁心事重新标回 secret；解锁后 7 天内在 Go 层直接丢弃模型新造的 secret。
- 修复晚间日程断档：18:00–24:00 未被日程覆盖时补中性活动块；现代人类（modern_human）在“自由活动/吃晚饭/洗漱/看剧/散步/收拾房间”中按账号+用户+日期稳定轮换，其他世界用“自由活动/休息/收拾东西/发会儿呆”，避免每晚重复同一句。保存时落库、读取时也兜底，旧日程当晚即可生效；z_plan prompt 要求至少覆盖到 23:00。
- 新增无事件链低谷安慰（P2 #303，本地未部署）：无开放链但 Y ≤ -0.3 / energy < 20 / 破产 / 疲劳 ≥80 时，启用 1.5 秒轻量分类；只有 heal 成功才占用 30 分钟额度，hurt/none 不吞掉后续服软。heal 写 +0.08/90min impulse 和高光，当轮加中性事实“心情有了些许回暖”，不改基础 Y。夜间复盘高光 Prompt 兼容空 `chain_id`，明确“可能只是当时的低落”。
- 新增强示好时负面戏剧点让位（P2 #304，本地未部署）：有链 heal/close 或无链 heal 命中时，当轮生活快照跳过 broke/tight/fatigue/social/secret 戏剧点，保留 rich/holiday/block/private；不写“看到你很高兴”等结论。`private` 特意不压制，避免吞掉刚解锁的秘密心事。
- 补齐高光表保留期（P2 #298，本地未部署）：日复盘同时清理 30 天前未消费高光与 180 天前已消费高光；30/180 天内的记录分别保留，不影响已生成的长期记忆。
- 新增非人类世界专属节日（P2 #301，本地未部署）：z_plan 为非 modern_human 世界生成最多 3 个 `MM-DD` 固定节日并落 `life_profile.calendar_json`；已有非空日历不会被每晚覆盖，`02-30/04-31` 等非法日期直接丢弃。节日事实复用现有戏剧点/快照，不套用圣诞/国庆等现实节日。
- 新增世界观隔离与 calendar 兜底（P2 #305，本地未部署）：z_plan 要求按 `WorldDict.traits` 判断生理/社会结构，无法判断时只写抽象日常；非现代世界连续 3 天没有有效 calendar 时写入 `__none__` 锁定无节日，避免夜间反复生成。WorldDict 变化时在同一事务清空 calendar 与 calendar_missing 计数，防止哨兵死锁；网络/API 失败不进入缺失计数，缺失计数使用 z_plan 本轮时间戳。
- 新增 P3-1 heal 体力回弹与中性身体事实（本地未部署）：`y_impulse_state` 增加 energy，heal/close/无链 heal 写 `valence +0.08 / energy +15 / 90min`；P2-2 让位回合注入 `身体有些沉重/手头有点紧` 等中性事实，避免模型只看到低能量却不知道原因。旧库启动自动补 energy 列。
- OXYZ 状态层改为默认全开：未配置 `oxyz.enabled` 时启用，`thought`/一致性检查/记忆重述/主动消息/检索扩写子开关默认开；主动消息不再限管理员，对所有活跃账号生效；显式 `enabled:false` 仍可关闭。

### Fixed

- 升级兼容：旧 `z_event_pool` 缺少事件链字段时自动 `ALTER TABLE` 补齐，避免 `1.6.10-dev` 在旧库上启动失败。
- 夜间 retell JSON 解析容忍代码围栏与多余尾字符，避免旧事重述被静默跳过。
- 快照中的生活事实改为可观察事实，不注入“不要主动汇报”等指令词。
- 社交义务新增 `obligation_at`，只在 ±12h 内参与戏剧点；secret 氛围 24h 冷却；旧 secret 解密后不再阻塞新 secret。

### Pending

- P1-3-3 secret 解锁已封版，待与 P1-3-2/P1-4 同批发布。
- P1-3-2 因果文案、正向链 Prompt、P1-3-3、P1-4 v1 与 v1.1 均只在本地，未部署。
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
