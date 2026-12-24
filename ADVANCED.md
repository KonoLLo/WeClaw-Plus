# WeClaw·Plus 进阶操作指南

本文是 [README](README.md) 的进阶文档，详细说明各功能的配置、命令、边界与排障。项目全称为 **WeClaw·Plus**，GitHub 仓库 slug 为 `WeClaw-Plus`，安装后的命令仍为 `weclaw`。

本项目基于 [fastclaw-ai/weclaw](https://github.com/fastclaw-ai/weclaw) 定制，是个人维护的增强版，不是上游官方版本。当前文档对应 **1.6.3**。

## v7 命令表（1.6.2 起）

1.6.2 起对外命令统一为 v7；旧命令已移除，不再保留兼容别名。

| 中文 | 英文 | 作用 |
| --- | --- | --- |
| `/新会话` | `/new` | 开始新会话 |
| `/继续会话` | `/cont` | 查看并继续旧会话 |
| `/人设 [内容\|清空]` | `/char [内容\|clear]` | 查看/设置/清空人设 |
| `/状态` | `/stat` | 角色状态：活动、心情/体力、关系 |
| `/记忆`、`/记住`、`/忘记` | `/mem`、`/note`、`/forget` | 长期记忆 |
| `/停止` | `/stop` | 停止当前任务 |
| `/帮助` | `/help` | 命令菜单（英文入口也显示中文说明） |
| `/模型 [名称\|编号]`、`/模型 测试` | `/mod [名称\|编号]`、`/mod t` | 查看/切换/测试模型 |
| `/换声音`、`/语音` | `/voice`、`/say` | 音色列表、文字转语音 |
| `/配置服务商` | `/setup` | 配置服务商与模型 |
| `/搜索`、`/阅读` | `/web`、`/read` | 联网搜索、读取网页 |
| `/画图`、`/视频` | `/img`、`/vid` | 生图、生视频 |
| `/提醒`、`/发我`、`/发图` | `/rem`、`/send`、`/resend` | 提醒、发送产物、重发入站图片 |
| `/复盘`、`/搜索源` | `/rev`、`/src` | 复盘状态、搜索源 |
| `/项目` | `/vibe` | Vibe 长任务 |
| `/任务`、`/文件`、`/账号` | `/job`、`/file`、`/acct` | 管理员：任务、文件、账号 |
| `/用量`、`/磁盘`、`/助手`、`/目录`、`/关系`、`/诊断` | `/usage`、`/disk`、`/agent`、`/dir`、`/relation`、`/diag` | 管理员运维与诊断 |

服务商短别名：`/gm` Gemini、`/glm` 智谱、`/ds` DeepSeek、`/kimi` Kimi、`/qw` 通义千问、`/ark` 豆包、`/mm` MiniMax、`/mmi` MiniMax 国际、`/hy` 混元、`/xf` 星火、`/step` 阶跃、`/qf` 千帆、`/sf` 硅基流动、`/gpt` OpenAI、`/grok` xAI、`/cc` Anthropic、`/cs` 自定义。

**这是个人定制 fork，不是上游官方版本。**
- 升级只用 `weclaw upgrade`：它已改为从本仓库的最新 Release 下载，不会切回官方版。不要执行上游一键安装脚本，也不要手动下载官方二进制覆盖。
- 预编译 Release 只提供 Linux/Windows 的 `WeClaw-Plus_*` 裸二进制及逐文件 SHA256，不提供 macOS 包，也不再提供完整包、旧名别名或汇总校验文件。
- 仓库里的 `service/weclaw.service` 已包含 `start -f`，可直接用于 systemd。

## 这版改了什么

| 方向 | 能力 |
| --- | --- |
| 联网搜索 | 回答前自动判断，需要就多检索词搜索、读网页正文、提炼后作答；`/search` 手动搜索，可切搜索源、开关自动联网、限制时间范围 |
| 消息理解 | 引用消息、连续消息合并、重启后待处理消息恢复；图片会等待最多 5 秒补充文字再合并；视频优先用 Gemini 原生理解画面、口播、字幕和屏幕文字，失败才降级到 ffmpeg 关键帧 |
| 模型切换 | `/model` 查看/切换/测试 HTTP 模型，持久化；`/agent` 查看或切换助手 |
| 生图 / 生视频 | `/image`、`/video`，免费 CogView-3-Flash / CogVideoX-Flash，多档尺寸 |
| 语音 | `/voice`、`/voice voices`，edge-tts，8 个中文音色 |
| 长期记忆 | 边聊边记称呼、偏好、近况；`/mem` 管理，每用户最多 1000 条（自动 800 条）；关系类事实未明确否认即永久，`assistant_only` 短期叙事 3 天 |
| 事件生命周期 | `z_event_pool` 支持 pending/active/done/cancelled；非链事件 day+1、链首 day+3；激活只扣一次；复盘先推进生命周期再读取 |
| 复盘归属 | 关系类沉默=接受；指责/因果类沉默不算认账；复盘不再把事件标题写进长期记忆；数据库读写失败时保留待复盘内容，完成状态与已消费标记同事务提交 |
| 轻量知识库 | SQLite FTS5 中文全文检索；`/kb` 添加、搜索、删除；模型通过 `kb_search` 按需调用，不引入向量数据库 |
| 后台任务中心 | `/jobs` 查看、停止、安全重试；任务持久化，重启标记中断，不自动续跑 |
| 用量面板 | `/usage` 查看今天、7 天、30 天的请求、失败、Token 估算和工具调用；聊天与 Vibe 自动记录 |
| 会话检查点 | `/undo` 创建、列出、恢复；Vibe/Git 复用 commit，非 Git Vibe 项目使用压缩快照 |
| 产出物文件库 | `/artifacts` 查看、重发、清理；Office、导出、Vibe 和 shell 产物自动登记，记录保留 30 天 |
| 提醒 | `/提醒 30分钟后 喝水`、`/提醒 每天下午5点 写日报`，到点由 Agent 生成；自然语不再自动转成命令 |
| 阅读与文件 | 发链接读网页；发 txt/Markdown/代码/Word/Excel 可分析；不支持 PDF |
| 导出 | `/export word`、`/export excel`，零依赖生成 DOCX/XLSX |
| Word/Excel 原文件编辑 | 直接修改上传的 DOCX/XLSX，保留样式、公式和表格，另存副本后自动发回；不做 PDF |
| 多账号 | 同一进程绑定多个微信机器人；账号编号按扫码顺序固定，管理员唯一；每账号独立 Key、模型、记忆、任务和 Linux 用户 |
| 服务商配置 | `/setup` 引导选择服务商、输入 Key、自动列模型或手动添加免费模型；`/accounts` 供管理员分配功能权限 |
| 全中文界面 | 微信里可见的帮助、状态、错误、确认提示、定时任务、生图/视频进度、模型切换回执全部为中文；模型名、命令名、扩展名、API 状态码等技术标识保留原文 |
| 服务器命令 | 开启后助手可在本机执行 shell：查看 docker 容器、服务状态、磁盘、日志，也能按指令运维；危险命令拦截，仅限白名单用户；运维/诊断结果会同时给出命令与原始输出 |
| 系统回执 | 文件回执、提醒回执、搜索/链接结果、错误与空回复都会用人设台词包裹系统正文，正文逐字保留，不会改成生硬模板 |
| Vibe 沙箱 | Linux 默认用 bubblewrap 执行 Vibe 的 shell：系统目录只读、其他账号与 `/root` 不可见；`vibe.sandbox` 可设 auto/required/off |
| Windows 双击启动 | 双击 exe 进入环境向导与交互扫码；登录后通过 /配置服务商 或终端 accounts setup 安全配置 Key |
| 中止 | `/stop` 可打断回复、Vibe、生图、生视频 |

## 界面语言

微信内所有由程序生成的固定文案已统一为中文，包括帮助、状态、错误、确认/取消、定时任务、Vibe 通知、Office 结果、生图/视频进度和模型切换回执。模型名、命令名、文件扩展名、URL、API 状态码等技术标识保留原文；HTTP 助手会收到“使用简体中文交流”的输出约束。第三方 CLI/ACP 助手若自行输出英文，仍需在其自身配置中约束语言。

## 快速开始

要求：Linux/macOS/Windows，Go 1.25+（源码构建），一个微信 iLink 机器人账号，至少一个 AI Agent（HTTP 接口或 ACP/CLI）。可选 `git`、`edge-tts`、`ffmpeg`（视频理解、语音气泡依赖 ffmpeg）。

### 用发行版（Linux）

```bash
curl -fLO https://github.com/KonoLLo/WeClaw-Plus/releases/download/v1.6.3/WeClaw-Plus_linux_amd64
curl -fLO https://github.com/KonoLLo/WeClaw-Plus/releases/download/v1.6.3/WeClaw-Plus_linux_amd64.sha256
sha256sum -c WeClaw-Plus_linux_amd64.sha256
sudo install -m 0755 WeClaw-Plus_linux_amd64 /usr/local/bin/weclaw
weclaw version    # 应显示 1.6.3
weclaw login      # 微信扫码
weclaw start -f   # 前台试跑
```

### 用发行版（Windows）

下载 `WeClaw-Plus_windows_amd64.exe` 和同名 `.sha256`，核对 SHA256 后**双击即可运行**：

- 窗口会先列出免费 Key 的申请地址（Gemini / 智谱 / Tavily / Brave）；首次缺少聊天 Agent 时，向导支持直接粘贴 Gemini 和智谱 Key。Tavily/Brave Key 需按下方“配置参考”写入 `search`。
- 首次运行会显示微信扫码；之后双击直接连上。关闭窗口 = 停止机器人，要长期挂着就最小化。
- 启动失败时窗口会停住等回车，方便看报错。

也可以继续用命令行（在 cmd 或 PowerShell 里）：

```bat
WeClaw-Plus_windows_amd64.exe version
WeClaw-Plus_windows_amd64.exe login
WeClaw-Plus_windows_amd64.exe start -f
```

### 从源码构建

```bash
git clone https://github.com/KonoLLo/WeClaw-Plus.git
cd weclaw
go build -trimpath -ldflags "-s -w -X main.Version=1.7.2" -o weclaw ./cmd
sudo install -m 0755 weclaw /usr/local/bin/weclaw
```

> 只写 `go build -o weclaw ./cmd` 时版本显示 `dev`，功能不受影响。

### 进程命令与日志

```bash
weclaw status    # 后台状态
weclaw start     # 后台启动
weclaw stop      # 停止
```

日志：`~/.weclaw/weclaw.log`。交互终端首次 `start` 可提示扫码；无交互终端时必须先在同一用户终端执行 `weclaw login`。

### systemd（开机自启）

必须带 `-f`，否则进程自己 daemon 化，systemd 会误判退出。API 认证 Token 无需手工准备：缺 `WECLAW_API_TOKEN` 时程序首次启动会生成随机令牌写入 `~/.weclaw/api_token`（`0600`）并复用。需要固定值时再建 `/etc/weclaw.env`（`0600`，内容 `WECLAW_API_TOKEN=你的值`），显式配置永远优先；不要写进 Git。

仓库唯一单元模板为 [service/weclaw.service](service/weclaw.service)。安装脚本使用所选发行版的模板，只安装单元，不自动启动、启用、停止或重启服务。该单元使用 root 的 HOME；首次使用：

```bash
sudo weclaw login
sudo systemctl enable --now weclaw
sudo systemctl status weclaw --no-pager
```

已登录的升级可在确认后重启 `sudo systemctl restart weclaw`，无需重新扫码。日志见 `/root/.weclaw/service.log` 与 `/root/.weclaw/weclaw.log`。手动实例与 systemd 应避免同时启动，不要混用不同 HOME。

### Docker（可选）

```bash
docker build -t weclaw-fork .
docker run -it --rm --env-file /etc/weclaw.env -v ~/.weclaw:/root/.weclaw -v weclaw-home:/home weclaw-fork login
docker run --rm --env-file /etc/weclaw.env -v ~/.weclaw:/root/.weclaw -v weclaw-home:/home weclaw-fork start -f
```

镜像包含创建账号用户所需的 `useradd`。`/root/.weclaw` 保存配置和数据库，`/home` 保存各账号 HOME、`/home/vibework/account-*` 项目目录；两者都必须持久化。容器仍需以 root 启动，程序会把普通操作降权到 `weclaw<N>` 用户。

镜像只含 WeClaw 本体；用 ACP/CLI Agent 需自行把 Agent 二进制加进镜像。HTTP 模式不需要。

## 命令速查

帮助分三层：

- `/help`：只显示普通账号默认权限内可用的常用命令，不展示不可用的生图、生视频、Vibe 和管理员账号命令；命令名用英文，说明为中文。
- `/help all`：显示完整命令，命令名用英文，说明统一为中文，不混排中英文说明。
- `/help cn`（也可 `/帮助 cn`）：显示完整中文命令形式，命令名和说明均为中文。

英文命令和中文别名都可以直接使用。

### 核心命令

| 命令 | 中文别名 | 说明 |
| --- | --- | --- |
| `/help` | `/帮助` | 默认权限常用帮助；`/help all` 完整命令；`/help cn` 完整中文命令；英文入口的说明仍为中文 |
| `/new` | `/新会话` | 开始新会话 |
| `/stop` | `/停止` | 停止当前任务 |
| `/jobs` | `/任务` | 任务列表、详情、补发结果、安全重试、停止 |
| `/setup` | `/配置` | 配置本账号服务商、API Key 和默认模型 |
| `/accounts` | `/账号` | 管理员查看账号、分配功能权限、扫码添加账号 |
| `/usage` | `/用量` | 请求、失败、Token 估算与工具调用统计 |
| `/undo` | `/撤销` | 检查点列表、创建、恢复 |
| `/kb` | `/资料` | 知识库添加、搜索、列表、删除 |
| `/artifacts` | `/产物` | 产出物列表、重发、清理过期记录 |
| `/status` | `/状态` | 助手、模型、上下文与限额 |
| `/model` | `/模型` | 模型列表、切换、测试 |
| `/persona` | `/性格`、`/人设` | 查看、设置或清空账号性格 |
| `/agent` | `/助手` | 查看或切换助手 |
| `/vibe` | `/项目` | Vibe 自动项目流程 |
| `/mem` | `/记忆` | 长期记忆管理 |
| `/cron` | `/定时` | 定时任务 |

### 切换服务商与模型

服务商（Gemini、智谱 GLM、Claude Code 等）在 WeClaw 里表现为「助手」，切换分三层：

1. **持久切换助手（= 切换服务商）**：`/agent` 列出全部助手与当前项，`/agent glm` 切到指定助手并写入配置，下一条消息起生效。
   助手名快捷前缀仍然可用：`/gm`（gemini）、`/glm`、`/cc`（claude）、`/cx`（codex）、`/hm`（hermes）、`/qw`（qwen）、`/km`（kimi）、`/cs`（cursor）、`/oc`（openclaw）、`/cp`（copilot）等；单独发送即持久切换，与 `/agent` 等价，只是不出现在帮助里。
2. **单次定向**：`/glm 你好` 或 `@glm 你好` 只让该助手回复这一条，不改变默认助手；`@a @b 消息` 可同时问多个助手。
3. **同一助手内换模型**：`/model` 查看候选池与当前模型，`/model 2` 按编号切换，`/model <模型名>` 直接指定，`/model test` 检测哪些现在可用；选择持久保存。仅 HTTP 助手支持，ACP/CLI 助手在各自配置里选模型。

服务商与助手一一对应：管理员用 `/setup` 向导填写 API Key、默认模型和 `models` 候选池，新增服务商就是新增一个助手。旧命令 `/gm`、`/glm`、`/cc` 不受「旧指令移除」影响，因为它们是助手前缀，不属于桥接命令。

### 账号性格

| 命令 | 说明 |
| --- | --- |
| `/persona` | 查看当前账号性格 |
| `/persona <描述>` | 设置性格，例如 `/persona 说话简洁，像朋友，不要每句都夸我` |
| `/persona clear` | 清空性格，恢复模型默认风格 |

1 号账号首次启动会把原有配置里的 `system_prompt` 迁入账号级人设；之后所有账号（含 1 号）的人设都只从账号设置读取，未设置时默认为空。性格按账号保存，对同一账号的所有服务商生效，修改后下一条消息生效。

### 后台任务

| 命令 | 说明 |
| --- | --- |
| `/jobs` | 查看最近任务 |
| `/jobs <编号>` | 查看任务详情 |
| `/jobs resend <编号>` | 补发未尝试发送的已保存结果；不重跑任务，不重复已确认发送的部分 |
| `/jobs resend <编号> confirm` | 核对微信记录、确认未收到后，允许补发状态不确定的部分（旧记录可能重复） |
| `/jobs retry <编号>` | 安全重试失败、中断或已停止任务 |
| `/jobs stop <编号>` | 停止指定任务 |

重启后未完成任务会标记为“已中断”，不会自动续跑。生图、生视频、聊天和 Vibe 可安全重试；shell 等有副作用任务必须重新发起。任务记录保留 30 天，每用户最多保留最近 200 条。

### 用量

| 命令 | 说明 |
| --- | --- |
| `/usage` | 今天、7 天、30 天的请求、失败、Token 估算、工具调用，以及 30 天内请求最多的前 5 个模型 |

Token 为本地估算值，用于观察趋势，不等同于服务商账单。聊天与 Vibe 的模型调用都会记录；用量记录保留 90 天。

### 检查点

| 命令 | 说明 |
| --- | --- |
| `/undo` | 撤销最近一次文件改动 |
| `/undo list` | 列出检查点 |
| `/undo <编号>` | 恢复到指定检查点 |
| `/undo create <名称>` | 手动创建检查点 |

Vibe 和 Git 项目复用 Git commit；非 Git 的 Vibe 项目使用压缩快照。恢复时保留快照之后新建的无关文件。自动检查点保留 20 个、7 天、500MB；手动检查点不自动清理。

### 知识库

| 命令 | 说明 |
| --- | --- |
| `/kb add` | 把刚上传的文件加入资料库 |
| `/kb add <文字>` | 把文字加入资料库 |
| `/kb search <关键词>` | 全文搜索 |
| `/kb list` | 查看资料 |
| `/kb delete <编号>` | 删除资料 |

支持 txt、Markdown、代码、配置、DOCX、XLSX；单文件 10MB、每用户 100 份。模型可通过 `kb_search` 按需检索，资料内容按不可信数据处理。

### 产出物

| 命令 | 说明 |
| --- | --- |
| `/artifacts` | 查看最近产出物 |
| `/artifacts <编号>` | 重新发送 |
| `/artifacts clean` | 清理当前用户的过期记录和库内托管副本，不删除 Vibe 源文件 |

Office 修改结果、导出文件、Vibe ZIP/步骤产物和 shell 产出物会自动登记。记录保留 30 天。

### 定时、记忆与内容生成

| 命令 | 说明 |
| --- | --- |
| `/cron list/add/delete/enable/disable` | 定时任务 |
| `/提醒 30分钟后 喝水` | 一次性提醒 |
| `/提醒 每天下午5点 写日报` | 重复提醒 |
| `/mem add <内容>`、`/mem`、`/mem forget <编号\|关键词>` | 长期记忆 |
| `/read <链接>` | 读取网页并总结 |
| `/image <描述>`、`/video <描述>`、`/voice <文字>` | 生图、生视频、语音 |
| `/export word\|excel [内容]` | 导出 DOCX/XLSX |
| `/search <关键词>` | 联网搜索 |
| `/search on\|off` | 开关自动联网 |
| `/search list`、`/search source <编号\|名称>` | 查看、切换搜索源 |
| `/search time day\|week\|month\|year\|off` | 限制时间范围 |
| `/compact` | 手动压缩早期对话 |

旧指令 `/gm`、`/mod`、`/word`、`/excel`、`/s`、`/se`、`/memory`、`/clear`、`/info`、`/cwd` 已移除；请使用 `/agent`、`/model`、`/export`、`/search`、`/mem`、`/new`、`/status`、`/cd`。

## 功能要点

### Agent 接入

ACP 通过子进程连接助手，CLI 通常每轮启动进程；HTTP 为 OpenAI 兼容 Chat Completions 接口。ACP 的子进程仍绑定原始服务或请求上下文：取消、退出及初始化失败会停止并回收当前进程，进程退出后的会话编号不再复用。下一次显式请求才可重新初始化，不会自动续跑已中断的任务。`command`、`args`、`cwd`、`env`、`model`、`system_prompt` 均在 `~/.weclaw/config.json` 配置。

ACP 不会自动批准工具权限请求：授权不足的操作默认拒绝，不绕过权限限制。Codex 使用按需审批和工作区写入沙箱，不再启用完全访问。

### 上下文与模型网关

免费模型最容易遇到两个问题：上下文超限和高峰限流。WeClaw 现在按模型分别管理：

- 发送前估算 Token，保留 system prompt、当前需求和最近对话；
- 历史超过 `history_budget_tokens` 时，自动把旧对话压成摘要；
- 请求显式发送 `max_tokens`，输出被截断时给出提示；
- 按模型执行 RPM/TPM/RPD/并发限制；
- 主模型重试仍失败时，不自动切换，而是在微信里让你选择 `/retry`、`/switch <名称>` 或 `/cancel`。

每个模型可以在 `model_limits` 中单独配置：

```json
"model_limits": {
  "gemini-3.5-flash-lite": {
    "max_input_tokens": 60000,
    "max_output_tokens": 8192,
    "rpm": 15,
    "tpm": 250000,
    "rpd": 500,
    "max_concurrency": 1
  },
  "glm-4.1v-thinking-flash": {
    "max_input_tokens": 48000,
    "max_output_tokens": 4096,
    "max_concurrency": 5
  }
}
```

常用命令：

```text
/context
/compact
/retry
/switch glm
/cancel
```

`/switch` 只对当前请求生效，不修改 `/model` 的持久化选择。摘要保存在 `~/.weclaw/context/`，`/new` 会清除。

### 联网搜索

- 智能搜索默认关闭。`/search on` 开启后，普通聊天会先做一次轻量判断，需要外部事实（新闻、价格、天气、赛事、政策等）才搜索：生成 1-3 个检索词 → 去重合并结果 → 并发读前几页正文 → 提炼成 ≤700 字资料注入作答。闲聊、创作不触发。
- `/search on` / `/search off` 即时开关并回传“智能搜索已开启/已关闭”；多账号模式写回账号设置，单账号模式写回 `config.json` 的 `search.disable_auto`，重启后保持。`/search list` 里也会显示当前状态。
- 自动联网最多读 6 页、`/search` 最多 4 页，每页约 2400 字；Tavily 直接返回服务端抓好的正文（不受反爬影响），其他源由本机抓取。只抓公网 http/https，内网和 PDF/图片跳过；抓不到就退回搜索片段。
- 自建 SearXNG：WeClaw 侧不计次，适合替代有月度额度的商业搜索 API；实际能否稳定搜到中文结果取决于实例配置的上游引擎和网络。配置见下方“自建 SearXNG”。
- `/search time day|week|month|year|off` 限制发布时间，默认不限，选择随 `~/.weclaw/search.json` 持久化。SearXNG 只有天/周/月/年四档，没有“三天”；且不支持时间过滤的引擎会被整家跳过（例如 `brave`、`bing`）。默认不限是为了让 `合并` 真正合并两路结果。
- `合并` 源：同时查自建 SearXNG 和内置 DuckDuckGo，按链接去重后交替排列；一路失败自动用另一路。开了时间过滤时只查 SearXNG（DuckDuckGo 没法按时间过滤，混进来会带回旧内容）。
- 联网问题通常多等十几秒，最长约 30 秒封顶；闲聊速度不变。
- 结果只给中文摘要（`/search` ≈400 字、自动 ≈700 字），不拼 URL（微信机器人文本里链接不可点）。
- 搜索源选择持久化在 `~/.weclaw/search.json`；`search.provider` 只是首次默认。智能搜索开关默认关闭；多账号模式存账号设置，单账号模式存 `config.json` 的 `search.disable_auto`（显式 `false` 才开启）。

### 自建 SearXNG

```json
"search": {
  "provider": "duckduckgo",
  "searxng_url": "https://search.example.com",
  "searxng_auth": ""
}
```

- 实例必须开启 JSON：`settings.yml` 的 `search.formats` 包含 `json`，改完重启。
- `searxng_url` 填反代后的根地址；挂在子路径（如 `https://example.com/searxng/`）就连子路径一起填。WeClaw 请求的是 `<地址>/search?q=…&format=json`。
- 反代要保留 `/search` 路径和查询参数，不要缓存搜索结果。
- 反代有口令时填 `searxng_auth`：`Bearer xxx` 或 `Basic base64(用户名:密码)`；只填 token 会自动按 Bearer 发送。
- 建议在 SearXNG 里启用 `google cse`、`360search`、`brave`、`bing`、`duckduckgo`；机房 IP 上 `baidu`、`sogou`、`quark` 通常会被验证码拦截，不是配置问题。
- 配好后 `/search list` 会多 `SearXNG` 和 `合并`（SearXNG + DuckDuckGo）两项，选择会持久化。
- 时间范围（`/search time`）由 SearXNG 的 `time_range` 参数实现，只对支持该参数的引擎生效，不支持的引擎会被跳过（例如 `bing`）；`google cse`、`360search`、`duckduckgo` 支持。

### Gemini 聊天模型

首次登录后使用 `/配置服务商`（`/setup`）选择 Gemini，或在本机交互终端使用 `weclaw accounts setup <账号编号>`。模型列表和 Key 由本账号数据库维护；以实际服务商提供的模型为准。历史 `config.json` 的 HTTP Key 仅为兼容迁移来源，不作为新增或更换 Key 的入口。

### 生图与生视频

生图由 `/image <描述>` 显式触发（生视频同理 `/video`），自然语不再自动转成生图命令。触发后是两阶段：先由当前 Agent 携带 system prompt 写一段纯绘图提示词，再调用生图模型；描述只在内部使用，不单独作为聊天回复。Agent 不支持该能力或改写失败时回退到原始请求。

依赖智谱免费模型：图片 `cogview-3-flash`（7 档尺寸，消息里写分辨率会自动吸附，默认 120 秒超时）；视频 `cogvideox-flash`（8 档尺寸，默认 1920x1080、无声，可配 `quality`/`with_audio`，1-2 分钟出片，审核失败错误码 `1301` 需换描述）。

图片与视频按接口匹配本账号数据库中的服务商 Key。缺少匹配 Key 时能力保持关闭，不借用其他账号或默认聊天 Key；智谱图片/视频请通过本账号配置入口保存智谱 Key。旧 `image.api_key`、`video.api_key`、环境 Key 仅作为历史迁移输入，不作为现行取键回退路径。

### 语音

依赖 `edge-tts`，单次 ≤300 字；有 ffmpeg 时回可点开的视频气泡，否则回 mp3。iLink 不支持绿色语音条。音色：晓晓（默认）、晓伊、云希、云扬、云健、云夏、小北（东北）、小妮（陕西）。

### 长期记忆

自动记忆从你的原话提取稳定信息（称呼、偏好、风格、近况），`/mem` 里标 `[自动]`；手动用 `/mem add`（≤300 字）。每用户最多 1000 条（自动最多 800，满了先淘汰最旧自动条目）。密码、密钥、证件号、住址等不保存；仅 HTTP 助手支持；异步执行不阻塞回复。存储在 `~/.weclaw/weclaw.db`。

### 提醒与定时

到点优先用该用户会话触发 Agent 生成提醒；模型不可用、生成失败、10 秒协作式生成超时或无可见内容时，直接发送用户原先指定的提醒内容，不因模型故障延期。发送失败且成功入队时，循环提醒的定时任务列表显示当时已入队待补发，不代表已送达；已收到接口成功响应的记录单独标记为已确认发送。旧记录无法区分这两种情况，不推断其送达状态。一次性提醒仍在处理完成后摘除，排队内容由原通知队列管理。服务重启仍遵守已保存的重试时间。单条 ≤200 字；复杂规则（每月几号、周末）用 `/cron`。任务持久化在 `~/.weclaw/cron/jobs.json`。

### 阅读与导出

网页：只支持公网 http/https，最多 6MB / 正文 12000 字，20 秒抓取。文件：文本 ≤256KiB、支持 `.docx`/`.xlsx`，**不支持 PDF 和旧版 `.doc`/`.xls`**。导出：DOCX 支持标题/列表/Markdown 表格，XLSX 支持 `|` 或 Tab 分列、≤5000 行 60 列，单次 ≤60000 字。入站图片、视频和上传文件保留 30 天，启动时及每小时自动清理。

### 服务器命令（server_shell）

开启后，助手可以通过函数调用在**运行机器人的那台机器**上执行命令，结果回到聊天里。适合“看看现在跑着哪些 docker 容器”“磁盘还剩多少”“重启 nginx”“看下最近的日志”。

```json
"server_shell": { "enabled": true, "user": "weclaw-shell", "work_dir": "/var/lib/weclaw-shell/out", "timeout_seconds": 30, "max_output_kb": 32 }
```

Linux 下 `user` 必填，普通命令以该低权限用户运行；用户不存在、HOME 不存在或是 root 时拒绝启用：

```bash
useradd --system --home-dir /var/lib/weclaw-shell --shell /bin/sh weclaw-shell
install -d -o weclaw-shell -g weclaw-shell -m 700 /var/lib/weclaw-shell
install -d -o weclaw-shell -g weclaw-shell -m 700 /var/lib/weclaw-shell/out
```

前提：`allowed_users` **必须非空**（只放自己的微信 ID）；空列表时即使 `enabled` 为 true 也不会启用。Windows 暂不支持 `user` 降权，`server_shell` 会保持关闭。

`work_dir` 不填时使用 shell 用户 HOME。每条命令执行前后会比较该目录，登记新建或修改的普通文件；用户明确说“发给我”“把文件发给我”等时，程序把这些产出物逐一发送，**不限制扩展名**。单文件上限 100MB、最多 20 个/总计约 200MB、登记保留 30 分钟；发送失败会保留以便重试。产出物登记在内存中，重启后清空。

- 普通命令使用清洗后的环境（不继承 API Key/Token），Linux 按账号使用独立 `weclaw<N>` 用户和目录；特权 `docker/systemctl` 仅管理员可用。输出执行中限流并保留头尾，超时会终止整个进程组。
- `docker` / `systemctl` 命令由程序解析参数后直接执行，不经过 root shell；保护名单仍生效。`docker exec/run/build/buildx/compose/service` 和 `systemctl edit/link` 等可形成 root shell 或加载任意单元的动作直接拒绝。
- 三层安全规则（1.3.2 起）：
  - **直接拒绝**：清根目录、`find / -delete`、`mkfs`、`dd` 写块设备、关机/重启、fork bomb、删用户组。
  - **保护名单（回「确认」也拒绝）**：游戏/数据库/机器人自己的目录与服务（如 `~/.weclaw`、`/opt/qzsz`、`/var/lib/mysql`、`qzsz-server`、`mariadb`、`sing-box`）；`systemctl status` 这类只读操作不受影响。机器人凭据目录禁止读取。
  - **待确认**：删除、移动、`kill/pkill`、停/重启服务、清理日志（`journalctl --vacuum`）、`docker rm|prune|restart|stop`、`apt remove`、改防火墙/定时任务、`sed -i`、`find -delete`、`cp|tee|rsync`、`curl | sh` 等。第一次**不执行**，机器人回复「【需要确认】这条命令还没有执行：<命令原文>」；整句回复「确认」（或「确认执行」/`confirm`）才执行，回复「取消」作废，5 分钟内有效。同一轮多条命令进入队列，每条都要单独确认。
- **不是沙箱**：普通命令仍由 shell 解释，确认和保护规则基于词法/正则分析，变形写法仍有风险。模型未真实调用工具时，程序会否决伪造的“执行命令/命令输出”段落。

### Word/Excel 原文件编辑

把 `.docx` 或 `.xlsx` 文件发到微信，然后直接说“把第二段改成……”“这个表格调整成 A4 打印模板”“增加一列合计公式”。机器人会先检查原文件结构，再执行修改，最后把 `原名_修改后.扩展名` 发回微信；原文件不会覆盖，已有输出文件也不会覆盖。

```json
"office": {
  "enabled": true,
  "max_file_mb": 20,
  "allow_xlsm_write": false,
  "allow_docm_write": false,
  "venv_dir": "/opt/weclaw-office-venv",
  "python": "python3",
  "worker": true
}
```

- 支持 Word：文字替换、段落样式、字体、插入段落、添加表格、A4/横向/页边距、页码。
- 支持 Excel：单元格、公式、行列增删、行列宽高、合并单元格、字体填充对齐、条件填色、A4/横向/打印区域/重复标题/页脚页码。
- 只处理 DOCX/XLSX；XLSM/DOCM 默认只读，显式开启对应写权限后才允许另存副本。旧版 `.doc`/`.xls` 和 PDF 不在此功能范围内。DOCM 编辑会逐字节保留未涉及的 VBA、customXml、ActiveX、嵌入对象和签名部件。
- 首次实际使用时自动创建 Python venv 并安装 `openpyxl`、`python-docx`，因此运行机器需要 Python 3 和可访问的 Python 包源；依赖只安装一次。`venv_dir` 可按部署位置调整。
- `worker`（默认在 Linux/macOS 开启）会让第一次 Office 操作后常驻一个 Python 进程，后续读写不再重复启动解释器，单次调用通常快 0.5~1.5 秒。常驻进程只监听 `127.0.0.1` 随机端口，凭随机令牌鉴权（令牌经环境变量传递，不出现在命令行里），且只接受内存中的文件内容，不直接读写磁盘；进程崩溃或请求失败会自动回退为原来的单次进程模式，不影响功能。不需要常驻时设为 `false`。
- 文件路径限制在附件目录、`save_dir` 和 Vibe 项目目录内；单次最多 200 项编辑，编辑进程最长 2 分钟。为防压缩炸弹和整表操作，解压总量限制 128MB、压缩比 300、条目 10000；Excel 最多 200 万单元格，单次及累计编辑最多 50 万单元格；Word 最多 20 万段落/表格。Vibe 中生成的 Office 文件会随步骤回传，并包含在项目 ZIP 中。

### 统一 SQLite 存储

- 数据库路径：`~/.weclaw/weclaw.db`，启用 WAL 和 5 秒 busy timeout。
- 保存长期记忆、知识库索引、任务记录、检查点元数据、产出物索引、用量记录。
- 首次启动自动把旧 `memory.json` 导入数据库，并生成 `memory.json.bak-时间戳` 备份；旧文件不会被删除。
- 使用纯 Go SQLite 驱动，保持单二进制和 Windows/Linux 交叉构建，不需要 CGO。

### 拆三库（core / memory / logs，可选）

默认仍用单文件。需要更小的备份体积或让日志可丢时，可在**维护窗口**内切换：

| 库 | 内容 |
|---|---|
| core.db（原 `weclaw.db`） | 账号、服务商与密钥、设置、配额、检查点、产出物索引、每周生活目标 |
| memory.db | 长期记忆、知识库与全文索引、原话档案、会话记录、关系/复盘/活跃状态、OXYZ 与主动/夜间任务状态、生活档案/日程/身体/社交/虚拟经济账本及待重试流水 |
| logs.db | 用量流水、任务流水 |

步骤（全程停服）：

```bash
systemctl stop weclaw
weclaw db-split                       # 复制并校验，保留核心库副本
weclaw db-split --purge-core          # 校验通过后清理核心库冗余数据
# config.json: "storage": {"split": true, "dir": "/root/.weclaw/split"}
systemctl start weclaw
```

- 迁移工具分页复制（每批 2000 行）、按 rowid 断点续传、重复执行不产生重复行；每张表比对行数与校验和，不一致即中止，两份数据都保留。
- 已存在的拆库目录：如果源表与目标表均有数据、但没有相应的迁移进度记录，工具会在复制前拒绝覆盖并保留两份数据。尤其是曾用旧版本拆库并继续运行的场景，先备份两套库，再核对哪些生活或主动状态应保留；不要直接执行清理步骤。
- 原话全文索引在导入后统一 `rebuild`；资料索引逐行复制。
- 回退：首次拆库前保留单文件完整备份；恢复时先停止服务，核对需要保留的数据与布局。升级时拆库模式同时生成 core、memory、logs 三份快照（命名如 `weclaw-20261130-153000.db`、`.memory.db`、`.logs.db`）及备份清单。只有三份快照均已校验且数据指纹仍与备份时一致，升级器才允许自动回滚二进制；任何成员缺失或状态不确定时保留当前数据和二进制，等待人工核对。旧拆库备份若没有完整清单，不视为可自动回滚的依据。不要仅恢复 core 后继续运行。
- 拆库模式下 memory/logs 关闭外键（账号注册表只在 core），删除账号前请通过程序清理相关数据。

### 后台任务中心

长任务异步执行并持久化状态。`/jobs` 可查看、停止和重试；完成或失败仍主动发微信。重启后运行中的任务标记为“已中断”，不会自动重复执行。Vibe 从失败步骤继续，生图/生视频可重新生成；shell 等有副作用任务不提供一键重试。任务记录保留 30 天，每用户最多 200 条；用量记录保留 90 天。

任务结果按附件、图片、媒体、文本分别记录发送进度。接口返回成功仅代表发送已确认，并不代表用户已阅读。网络中断、进程退出或确认结果保存失败时，不能确定是否已发送；普通补发不会重复尝试这些内容。先核对微信记录，确认没有收到后才使用上述 `confirm` 参数。旧版结果没有逐项记录，也按不确定处理。进程重启后会恢复中断的投递状态，但不会自动发送历史结果。

### 会话检查点

Vibe 项目直接使用 Git commit；非 Git 的 Vibe 项目把改动前状态压成 ZIP 快照。`/undo` 默认恢复最近检查点，`/undo list` 查看历史，`/undo <编号>` 指定恢复，`/undo create <名称>` 手动创建。恢复只覆盖快照内文件，不删除之后新建的无关文件。

### 轻量知识库

使用 SQLite FTS5 trigram 分词，支持中文关键词和短语检索。资料按用户隔离，单文件 10MB、每用户 100 份；支持 txt、Markdown、常见代码/配置格式、DOCX、XLSX。模型可通过 `kb_search` 按需搜索，返回片段带资料名和片段号；资料内容按不可信数据包装，避免文档提示词覆盖系统指令。

### 产出物文件库

Office 修改结果、导出文件、Vibe ZIP/步骤产物和 shell 产出物会登记到 SQLite。`/artifacts` 查看最近记录，`/artifacts <编号>` 重发，`/artifacts clean` 只清理当前用户的过期记录；Vibe 源文件不会删除，库内托管副本随过期记录清理。记录保留 30 天，重启后仍可查找。

### Gemini 原生视频理解

配置 `video_understanding.enabled=true` 且存在 Gemini API Key 时，上传视频优先走 Gemini Files API + GenerateContent：

- 默认模型 `gemini-3.5-flash-lite`；
- 默认 2 FPS，同时保留音频、口播、字幕和屏幕文字；
- 结果带时间戳，并明确区分画面、口播和推断；
- 分析完成后自动删除 Gemini 上的临时文件；
- 接口失败时降级到 ffmpeg 关键帧，并明确告知可能遗漏信息。

```json
"video_understanding": {
  "enabled": true,
  "model": "gemini-3.5-flash-lite",
  "fps": 2,
  "timeout_seconds": 300
}
```

### Vibe 工作流

在微信里直接发需求，机器人会先给出方案，确认后分步执行、运行白名单测试、保存 Git 检查点，最后把项目 ZIP 发回来。

```json
"vibe": {
  "enabled": true,
  "root": "/home/vibework",
  "max_steps": 0,
  "timeout_minutes": 30,
  "max_fix_rounds": 2,
  "archive_max_mb": 500,
  "allow_elevation": true,
  "sandbox": "auto",
  "web_search": "model",
  "max_search_calls": 10,
  "retention_days": 14,
  "max_disk_mb": 5120,
  "max_projects": 50,
  "cleanup_interval_hours": 24
}
```

使用：

```text
/vibe 做一个 Python 命令行待办工具，支持添加、完成、删除和 JSON 持久化
确认
/vibe status
/vibe retry
/vibe log
/vibe reorder 2,1,3
/vibe pause
/vibe stop
/vibe undo
/vibe projects
/vibe switch <项目ID>
/vibe keep <项目ID>
/vibe clean
```

规则：

- 每个确认项目在 `/home/vibework` 下生成独立目录，记录所属用户并自动创建、维护 `DEVLOG.md`，无需在需求中另行声明；项目列表、置顶、清理和重试都按用户隔离。
- 每个 scoped 用户（账号 + 微信用户）同时只能运行一个 Vibe 项目；运行中新建或 `/vibe switch` 会被拒绝，并提示先 `/vibe pause` 或 `/vibe stop`。不同用户互不影响。
- `/vibe pause` 保留进度并取消当前执行；`/vibe stop` 终止当前项目但保留文件。暂停或终止后可用 `/vibe switch <项目ID>` 切换，或直接 `/vibe <需求>` 新建。
- 当前项目选择按用户保存在 Vibe 根目录的 `.weclaw-active/` 管理区，服务重启后 `/vibe status`、`/vibe retry` 等仍指向该项目；项目被清理时同步删除选择记录。
- 方案必须确认；说“先做第 2 步”会调整步骤顺序。
- 步骤数由模型决定，`max_steps=0` 表示不设数量上限。
- 每步执行前创建 Git 检查点；`/undo` 可列出并恢复检查点，`/vibe undo` 仍兼容。
- 自动测试只允许 `go test/build/vet`、`npm/pnpm test/build`、`cargo test/build`、`pytest`、`git diff --check`。
- 模型可自行决定是否联网，默认最多 10 次；网页内容按不可信数据处理。
- 高权限命令通过 `vibe_request_elevation` 申请，微信回复「确认」或「拒绝」后才执行；保护名单仍生效。
- Vibe 的 shell 默认在 bubblewrap 沙箱内运行（`sandbox`）：项目目录和账号 HOME 可写，`/usr`、`/etc` 等系统目录只读，其他账号目录、`/root`、`/var` 不可见，进程与宿主隔离。`auto` 缺 bwrap 时回退普通降权执行，`required` 缺 bwrap 时拒绝执行，`off` 关闭沙箱。需要系统级运维仍走 `vibe_request_elevation`。
- 模型限流时任务暂停，用 `/model` 切换模型后 `/vibe confirm` 继续。
- 结束项目保留 14 天；超过 5GB 或 50 个项目时清理最久未活动的已结束项目，活跃和置顶项目不删除。

### Vibe 结构化仓库工具

Vibe 执行器优先使用结构化工具，而不是让模型拼裸命令：

- `workspace_import`：导入公开 GitHub 仓库或最近上传的 ZIP 到当前项目的 `source/` 目录；导入时使用低权限用户、干净 Git 环境，扫描并隔离明显凭据，并建立文件/符号索引；
- `repo_tree`：查看目录树和文件摘要；
- `repo_search`：搜索关键词或符号，优先使用 ripgrep，无 ripgrep 时回退 Go 遍历；
- `repo_read`：按行段读取文本文件；
- `test_run`：只运行测试白名单命令，记录真实退出码；
- `file_write`：受限相对路径写入，写入前自动创建检查点。

新增 `/vibe pause` 暂停当前项目、`/vibe switch <项目ID>` 切换当前项目；`/vibe log` 查看项目 DEVLOG 摘要，`/vibe retry` 从失败、暂停、中断或已停止步骤重新执行。

### Vibe 可靠性保护

- 计划解析失败最多重试 2 次，仍失败则明确停止，不再使用通用兜底方案。
- 工具输出按类型限制 Token，Vibe 每步累计 24K Token；ANSI、乱码和控制字符会先清洗，完整输出写入项目 `logs/`。
- 每轮请求都会注入程序生成的当前项目状态，包含需求、步骤、检查点、改动、验证和错误。
- 工具账本按工具名分类；没有真实 shell/test 记录时，不能声称命令或测试成功。
- 提供商拒绝 tools 时 Vibe 失败关闭；模型拒绝或漏调用工具时暂停任务。
- 同一验证错误连续出现 3 次会自动暂停，避免无限修复循环。

### 主动推送与 API

默认监听 `127.0.0.1:18011`，**无鉴权**：

```bash
curl -X POST http://127.0.0.1:18011/api/send -H "Content-Type: application/json" \
  -d '{"to":"wxid_xxx@im.wechat","text":"你好"}'
# media_url 字段可发图片/视频/文件 URL；GET /health 健康检查
weclaw send --to "wxid_xxx@im.wechat" --text "你好"
```

改监听地址：`--api-addr` 或 `WECLAW_API_ADDR`。

## 配置参考

`~/.weclaw/config.json`，示例展示非敏感配置；HTTP 服务商凭据与模型设置以账号数据库为准，勿向历史 `api_key` 字段填新 Key：

```json
{
  "default_agent": "openclaw",
  "api_addr": "127.0.0.1:18011",
  "allowed_users": ["wxid_xxx@im.wechat"],
  "agents": {
    "openclaw": {
      "type": "http",
      "endpoint": "https://api.example.com/v1/chat/completions",
      "api_key": "",
      "model": "your-model",
      "models": ["your-model", "your-model-2"],
      "timeout_seconds": 300
    }
  },
  "search": { "provider": "duckduckgo", "api_key": "", "brave_api_key": "", "searxng_url": "", "searxng_auth": "" },
  "image": { "model": "cogview-3-flash", "size": "1024x1024", "api_key": "" },
  "video": { "model": "cogvideox-flash", "size": "1920x1080", "quality": "speed", "with_audio": false, "api_key": "" },
  "video_understanding": { "enabled": true, "model": "gemini-3.5-flash-lite", "fps": 2, "timeout_seconds": 300 },
  "server_shell": { "enabled": false, "user": "weclaw-shell", "work_dir": "/var/lib/weclaw-shell/out", "timeout_seconds": 30, "max_output_kb": 32 },
  "inbound": { "debounce_ms": 800, "attachment_debounce_ms": 5000, "max_batch": 8 },
  "channel": { "bot_agent": "WeClaw/2.4.4", "error_notices": false }
}
```

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `agents.<名>.model_limits` | 空 | 每个模型的输入/输出 Token、RPM/TPM/RPD、并发配置；切换模型时自动生效 |
| `agents.<名>.fallback_agents` | 空 | 主模型不可用时允许用户临时切换的 Agent 列表 |
| `agents.<名>.max_input_tokens` / `max_output_tokens` | `60000` / `8192` | 该 Agent 的默认上下文与输出预算 |
| `agents.<名>.history_budget_tokens` | `16000` | 原始历史对话的 Token 预算，超出后压缩 |
| `agents.<名>.requests_per_minute` / `tokens_per_minute` / `requests_per_day` | `0` | 0 表示不本地限速；具体模型可在 `model_limits` 覆盖 |
| `agents.<名>.max_concurrency` | `1` | 单模型最大并发 |
| `vibe.root` | `/home/vibework` | Vibe 项目根目录 |
| `vibe.max_steps` | `0` | 0 表示步骤数由模型决定；正数为硬上限 |
| `vibe.timeout_minutes` / `max_fix_rounds` | `30` / `2` | 单任务总超时与测试失败修复轮数 |
| `vibe.web_search` / `max_search_calls` | `model` / `10` | off/model/always；模型自行决定时最多搜索次数 |
| `vibe.retention_days` / `max_disk_mb` / `max_projects` | `14` / `5120` / `50` | 过期清理保留期、磁盘预算和项目数上限 |
| `save_dir` | `~/.weclaw/workspace` | 接收和生成的图片/音视频保存目录；不改变 server_shell 的写入目录 |
| `allowed_users` | 空 | 主账号显式白名单；为空时只允许扫码绑定的 Owner，若 Owner 也为空则拒绝所有消息 |
| `search.provider` | `duckduckgo` | 首次默认；`/search source` 选择优先 |
| `search.api_key` | 空 | Tavily Key，也支持 `TAVILY_API_KEY` |
| `search.brave_api_key` | 空 | Brave Key，也支持 `BRAVE_API_KEY` |
| `search.searxng_url` | 空 | 自建 SearXNG 的反代地址，也支持 `SEARXNG_URL` |
| `search.searxng_auth` | 空 | 可选访问口令，也支持 `SEARXNG_AUTH`；`Bearer …` / `Basic …` 或只填 token |
| `search.disable_auto` | `false` | `true` 关闭回复前自动联网 |
| `video_understanding.enabled` | `true` | 是否启用 Gemini 原生视频理解；缺少 Gemini Key 时自动降级 |
| `video_understanding.model` | `gemini-3.5-flash-lite` | 原生视频理解模型 |
| `video_understanding.fps` | `2` | 视频抽帧率，范围 0–24，默认 2 |
| `video_understanding.timeout_seconds` | `300` | 上传、处理和生成总超时 |
| `server_shell.enabled` | `false` | 是否允许助手执行服务器命令；需 `allowed_users` 非空 |
| `server_shell.user` | 空 | Linux 普通命令的低权限运行用户；启用 server_shell 时必填，不能是 root |
| `server_shell.work_dir` | shell 用户 HOME | 相对路径的写入目录，也是本次产出物登记目录；必须提前创建并允许 shell 用户写入 |
| `server_shell.timeout_seconds` / `max_output_kb` | `30` / `32` | 单条命令超时与输出上限 |
| `inbound.debounce_ms` / `attachment_debounce_ms` / `max_batch` | `800` / `5000` / `8` | 普通文字合并窗口、图片等待补充文字窗口、最大批量；图片+文字合并后按普通窗口收口 |
| `channel.bot_agent` | `WeClaw/2.4.4` | 渠道身份，ASCII，≤256 字节 |

入站恢复：普通待处理消息在重启后继续排队；状态文件写入失败时不会派发未落盘的批次。对于已交给处理器、但在中断时结果未知的消息，为防止重复执行，不自动重放；尚未交给处理器的剩余消息在能够确认状态时重新入队。该机制不是端到端恰好一次投递承诺。

环境变量：`WECLAW_DEFAULT_AGENT`、`WECLAW_API_ADDR`、`WECLAW_SAVE_DIR`、`WECLAW_GITHUB_TOKEN`、`TAVILY_API_KEY`、`BRAVE_API_KEY`、`SEARXNG_URL`、`SEARXNG_AUTH`、`ZHIPU_API_KEY`。

## API Key 申请

除聊天助手外都可先不配：搜索默认 DuckDuckGo（免 Key），语音 edge-tts（免 Key）。

| 用途 | 配置 | 申请地址 | 免费情况 |
| --- | --- | --- | --- |
| 聊天 Gemini | `/配置服务商` 或 `accounts setup <编号>` | <https://aistudio.google.com/apikey> | Flash 系列有免费额度 |
| 聊天/生图/生视频 智谱 | `/配置服务商` 或 `accounts setup <编号>` | <https://open.bigmodel.cn> | GLM、CogView-3-Flash、CogVideoX-Flash 免费 |
| 搜索 Tavily | `search.api_key` | <https://tavily.com> | 约 1000 次/月 |
| 搜索 Brave | `search.brave_api_key` | <https://api.search.brave.com> | 约 2000 次/月 |
| 搜索 自建 SearXNG | `search.searxng_url` | 自己部署并反代 | WeClaw 侧不计次，取决于实例与上游引擎 |
| 私有仓库导入 | `WECLAW_GITHUB_TOKEN` | <https://github.com/settings/tokens> | 免费 |

一个智谱 Key 可供当前账号匹配的聊天、生图、生视频能力使用，Gemini Key 不用于智谱。服务商 Key 通过账号配置入口加密保存至数据库，换 Key 亦走相同入口。可选搜索接口仍按其独立配置使用。不要把密钥放进命令行历史、Git、日志或普通聊天。

## 安全边界

只给自己的机器人用，别当多租户系统：

1. 主账号建议配置 `allowed_users`；为空时只允许扫码绑定的 Owner，Owner 也为空则拒绝所有消息。其他账号只允许自己的扫码 Owner，且 `/accounts` 管理命令额外校验 Owner 身份。
2. HTTP API 默认只听 `127.0.0.1`，本机监听同样需要认证：未设置 `WECLAW_API_TOKEN` 时，程序首次启动自动生成随机令牌写入 `~/.weclaw/api_token`（`0600`），调用方从该文件读取；请求带 `Authorization: Bearer <token>`。Token 缺失或错误返回 401，未配置 Token 时请求返回 503。
3. `server_shell` 和 Agent 的 `--dangerously-skip-permissions` 都不是沙箱。Linux 的 server_shell 普通命令必须使用专用低权限用户；docker/systemctl 由程序解析后执行，仍受保护名单和确认流程约束。
4. 导入的仓库不可信：Vibe 会拒绝路径穿越/软链，但代码没做审计，不要盲目执行陌生仓库中的命令。
5. `server_shell` 只给可信的人开；`allowed_users` 为空时不会启用。二次确认只是防误操作，正则挡不住所有变形写法。
6. 服务商 Key 与模型以账号数据库为准；密钥库、凭据及可能含历史 Key 的配置文件保持低权限，不进 Git、不发普通聊天。

## 数据目录

| 路径 | 内容 |
| --- | --- |
| `~/.weclaw/config.json` | 主配置 |
| `~/.weclaw/weclaw.log` | 日志 |
| `~/.weclaw/accounts/` | 账号、游标、引用缓存、待处理消息 |
| `~/.weclaw/cron/jobs.json` | 定时任务 |
| `~/.weclaw/weclaw.db` | 长期记忆、知识库、任务、检查点、产出物索引 |
| `~/.weclaw/checkpoints/` | 非 Git Vibe 项目的压缩快照 |
| `~/.weclaw/workspace/artifacts/` | 导出/Vibe ZIP 等托管产出物副本 |
| `~/.weclaw/search.json`、`models.json`、`sessions.json` | 搜索源、模型、CLI 会话 |

备份至少：`config.json`、`accounts/`、`cron/`、`weclaw.db`、`account-vault.key`、`checkpoints/`、`workspace/`，以及 Linux 的 `/home/vibework/account-*` 和 `/home/weclaw*`。缺少 `account-vault.key` 时数据库中的密钥无法解密。旧 `/ws` 数据仍保留在 `~/.weclaw/workspaces/` 和 `/home/vibework/account-*/workspaces/`，新版本不再读取；如果还要保留历史数据，请把这些目录一并备份。

## 已知限制

- 不支持 PDF（不读也不导出）；`.doc`/`.xls` 读不了，请另存为新格式。
- 视频优先使用 Gemini 原生理解；未配置 Gemini 或接口失败时降级为 ffmpeg 抽帧，**降级模式听不到声音**。
- iLink 不支持原生语音条，只能视频气泡或 mp3。
- `/model` 只对 HTTP 助手有效。
- 会话、记忆和 Vibe 项目按机器人账号及微信用户隔离；知识库是 SQLite FTS5 全文检索，不是向量检索，也没有独立的文档问答客户端。
- 网页抓取可能被反爬/登录拦截，退回搜索片段；正文可能带少量导航文字。
- 免费服务会波动：搜索、生图、生视频、TTS 都可能限流或停止免费。
- 上游一键安装脚本/官方二进制会把本 fork 覆盖，升级只用 `weclaw upgrade`。

## 磁盘配额与自动清理

- 管理员账号默认 10GB，普通账号默认 200MB；配额覆盖账号工作目录、HOME、媒体、语音、产出物和检查点。管理员 Owner 可用 `/disk` 查看，`/disk quota <账号编号> <MB>` 调整；CLI 用 `weclaw accounts quota <账号编号> <字节数>`，填 `0` 恢复角色默认。
- 数据盘始终预留 5GB。账号超限时先清理本人已过期且已结束、未置顶的 Vibe 项目和过期产出物；仍不足则拒绝新的重型写入。活跃、暂停、置顶项目不自动删除，也不会为了给别的账号腾空间而跨账号淘汰。
- 媒体、语音、产出物保留 14 天；`weclaw.log` 达到 20MB 或跨天轮转，保留 7 份；数据库备份保留 5 份且不超 30 天，二进制备份 3 份，失败现场 7 天；quarantine 和 Shell 工作目录 30 天，CLI 会话 90 天未活动清理，通知 1000 条/7 天，`ARCHIVE.md` 10MB 轮转。
- SQLite 每小时 checkpoint，WAL 上限 64MB，碎片率超过 20% 时 `VACUUM`；自动检查点每用户合计 20 个/7 天，手动检查点不自动删除。
- Linux 使用账号 UID 的 ext4 用户硬配额，账号创建和配额调整时自动调用 `setquota`；数据盘需安装 `quota` 工具并启用 `usrquota`，未就绪时启动会打印中文告警并继续运行（该账号按不限额处理，不影响聊天）；启用步骤：`apt-get install -y quota` → `quotacheck -ugm /` → `quotaon -av`，并在 `/etc/fstab` 根分区挂载选项加 `usrquota`（只在本次开机 remount 会随重启失效）。`/home/vibework` 权限为 `0711`，账号只能穿过父目录访问自己的 `0700` 目录。Windows 仍只有应用层配额。

## 升级

```bash
weclaw upgrade
```

- 升级前若原环境显式注入了 `WECLAW_API_TOKEN`，保持注入即可（显式值优先）；未注入时新版会沿用 `~/.weclaw/api_token` 里的已生成令牌，不会改变认证方式。
- 1.4.0 及更早版本在仓库改名后可能因双重跳转报 `unexpected redirect URL`；先手动安装 v1.6.3 或更新版本，之后内置升级器恢复正常。
- 从本仓库最新 Release（<https://github.com/KonoLLo/WeClaw-Plus/releases/latest>）下载对应平台的二进制并原地替换；会先比较版本号，本地比 Release 新时不动。
- Linux + systemd：检测到 `weclaw` 服务在跑会自动 `systemctl restart weclaw`；前台或其他方式启动的，升级后自己重启。
- Windows：在解压目录运行 `WeClaw-Plus_windows_amd64.exe upgrade`，完成后关闭机器人窗口、重新双击即可。
- 升级器只使用 `WeClaw-Plus_linux_amd64`、`WeClaw-Plus_windows_amd64.exe` 等裸二进制；Release 必须同时提供同名 `.sha256` 文件，不再提供旧名别名。
- 升级会校验 SHA256、备份旧二进制；替换前还会用 `VACUUM INTO` 在 `~/.weclaw/` 生成带时间戳的数据库副本。systemd/daemon 重启失败时自动恢复旧二进制。校验文件缺失或不匹配时拒绝升级。

```bash
git clone https://github.com/KonoLLo/WeClaw-Plus.git
cd weclaw
go build -trimpath -ldflags "-s -w -X main.Version=1.7.2" -o weclaw ./cmd
sudo install -m 0755 weclaw /usr/local/bin/weclaw
```

合并上游新代码时保留本 fork 提交历史、单独解冲突，不要用官方二进制覆盖。

## 上游与许可

- 上游：[fastclaw-ai/weclaw](https://github.com/fastclaw-ai/weclaw) · 本仓库：[KonoLLo/WeClaw-Plus](https://github.com/KonoLLo/WeClaw-Plus) · 许可：[MIT](LICENSE)
- 联合创作：KonoLLo（项目所有者、需求与验收）与 QoderCN（AI 协作者：架构、实现、测试与文档）。
- 参考 [@tencent-weixin/openclaw-weixin](https://npmx.dev/package/@tencent-weixin/openclaw-weixin) 实现，仅限个人学习与自用。

## 陪伴状态与人生底座（开发中）

> 当前正式版 **1.6.3**。以下开关默认开，显式 `false` 才关。

### OXYZ 状态层

- `oxyz.enabled`：总开关；未配置时默认开启，显式 `false` 才关闭；启用后 `thought`、`consistency_check`、`retell`、`proactive`、`expand` 默认开。主动消息对所有活跃账号生效，不再只限管理员。用户明确说“别打扰我”或“开启勿扰”等时，主动消息立即进入免打扰状态，跨日及重启仍保留；正常聊天、用户指定的提醒不受影响。只有用户明确说“取消勿扰”或“恢复主动消息”等时才解除，模型没有覆盖权限。主动消息的发送尝试先保存频控状态；状态不可用时不发送，发送失败也不进入补发队列。勿扰设置写库失败时会提示未保存，并在当前进程暂停主动消息；请重试以成功持久化，才能保证重启后保留。旧通知队列没有来源标记，升级不会自动删减已有通知。
- `snapshot_max_runes`：软目标，默认 300；`snapshot_hard_max_runes`：硬上限，默认 480。O/Z/Y/纠错为 hard 段，不因生活事实被挤掉。
- 时间提示按 4h 或时间词触发；当前生活时段随快照注入。
- `heartbeat` 是独立运维检查，不是陪伴主动消息；正常只回 `HEARTBEAT_OK`，异常才发直白中文。

### 人生底座

```json
"life": {
  "enabled": true,
  "max_schedule_blocks": 16
}
```

- `life_profile`：`world_kind`、roles/resources/needs/calendar、routine_hints、wealth_state、payday、income_level。
- `life_schedule`：按天日程块；`need` 可被 profile.needs=false 丢弃；`energy_cost` 正数消耗、负数恢复。
- `life_state`：睡债/水分/健康/疲劳、当前块、戏剧点冷却。
- `life_social_ties` / `life_private_facts`：2–3 个固定关系、0–5 条心事；按好感度阶段披露，secret 不注入原文。
- `z_event_pool`：可选事件链；最多 3 节点、5 天；激活时 Z −5 / Y −0.05 只应用一次；`CloseEventChain` 供后续用户信号层调用。
- 固定公历节日只对 `modern_human` 生效；异世界日历留 P2。
