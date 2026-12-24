# WeClaw·Plus

把微信消息接入 AI Agent 的个人增强版桥接服务：搜索、文件、记忆、定时任务、多账号、服务器运维和自动化项目都能在微信里完成。

[![License](https://img.shields.io/github/license/KonoLLo/WeClaw-Plus)](LICENSE)
[![Release](https://img.shields.io/github/v/release/KonoLLo/WeClaw-Plus)](https://github.com/KonoLLo/WeClaw-Plus/releases)
[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go)](go.mod)
[![Platform](https://img.shields.io/badge/platform-Linux%20%7C%20Windows-lightgrey)](#系统要求)

> **个人定制版声明**：本仓库是个人维护的增强版，基于 [fastclaw-ai/weclaw](https://github.com/fastclaw-ai/weclaw) 二次开发，**不是上游官方版本**。请使用本仓库的 Release 和 `weclaw upgrade` 升级，不要用手动下载的官方二进制覆盖。
>
> **联合创作署名**：本项目由 **KonoLLo**（项目所有者：需求、产品决策、部署与验收）与 **QoderCN**（AI 协作者：架构设计、代码实现、测试与文档）联合创作。
>
> 当前版本：**1.7.2** · 最新 Release：**v1.7.2** · 更新记录：[CHANGELOG](CHANGELOG.md) · 许可证：[MIT](LICENSE)
>
> 1.7.2 收干净两件让人抓狂的事：**同一件事两处说了算**——能力开关、白名单、取密钥统一只认账号数据库一处，命令行改完聊天里立刻一致；**出了事不吭声**——发图、发视频、传文件失败都会用中文说清卡在哪一步，重跑任务不再白烧额度，办公文档可以直接新建。另外 `accounts feature <编号> shell on`（以及 `all on`）现在会提示「重启服务后装备生效」。
>
> 1.7.1 修的是「装完就能用」：未配 API 令牌时自动生成并落盘、Linux 磁盘配额未就绪时降级为中文告警并继续运行、启动中止的错误一律写进日志、`install.sh` 直接把系统服务装好。
>
> 1.7.0 为重构版：装配与权威源收口到单点、出站文本统一收口（不再泄露内心戏）、提醒与定时任务生命周期完善、补发通知显示真实产生时间。1.6.3 的 OXYZ 陪伴状态、人生底座、事件生命周期、复盘归属约束、短期记忆可见性、v7 中英双语命令系统与 `/setup` 多模型配置全部保留。

## 简介

WeClaw·Plus 把微信作为 AI Agent 的统一入口。它在微信机器人与多种模型/Agent 之间提供消息桥接，并补齐长期使用所需的任务、文件、记忆、知识库、多账号隔离和运维能力。

适合以下场景：

- 在微信里随时调用大模型，切换模型或助手。
- 让 Agent 读取网页、搜索资料、接收图片/语音/视频和 Office 文件。
- 管理长期记忆、知识库、定时提醒和后台任务。
- 直接编辑 DOCX/XLSX 并回传，不依赖 Microsoft Office。
- 在受控服务器上执行 Shell、运行自动化项目并打包交付。
- 同一进程绑定多个微信机器人，按账号隔离配置、数据、文件和 Linux 用户。

## 核心能力

| 方向 | 能力 |
| --- | --- |
| 消息与模型 | 文本、图片、语音、视频理解；引用消息；连续消息合并；`/模型` 模型切换；`/助手` 助手切换 |
| 搜索与阅读 | 自动判断是否需要联网（默认关闭，`/搜索 on` 开启）；多检索词、读网页正文；DuckDuckGo / Tavily / Brave / SearXNG 可切换；本机运维问题优先交给模型实际执行命令 |
| 文件与 Office | Word/Excel 原文件编辑，保留样式、表格和公式；`/文件 export` 生成 DOCX/XLSX；不支持 PDF |
| 内容生成 | 生图、生视频、文字转语音；多档尺寸和中文音色 |
| 长期能力 | 长期记忆、SQLite FTS5 知识库、产出物文件库、会话检查点 |
| 陪伴与生活 | OXYZ 状态快照、关系阶段、日程/身体/财富/社会关系/隐私、事件链与固定公历节日 |
| 自动化 | 自然语言定时提醒、后台任务中心、Vibe 自动项目流程；每用户同时只运行一个 Vibe 项目，可暂停后切换 |
| 多账号 | 独立服务商 Key、模型、性格、记忆、配额和 Linux UID；管理员统一分配功能权限 |
| 运维 | 受控 `server_shell`、危险命令二次确认、磁盘配额、自动清理、systemd/Docker 部署、健康检查与升级回滚 |
| 用户体验 | 微信内全中文回执；系统回执与错误由模型用人设台词包裹；`/help` 默认权限帮助、`/help all` 完整命令、`/help cn` 完整中文命令，命令说明统一中文 |

## 系统要求

- Linux 或 Windows。不提供 macOS 预编译包；macOS 用户如有需要可自行从源码构建（不保证验收）。
- 源码构建需要 Go 1.25+。
- 一个微信 iLink 机器人账号。
- 至少一个 AI Agent：OpenAI/Anthropic 兼容 HTTP 接口，或 ACP/CLI Agent。
- 可选依赖：`git`、`edge-tts`、`ffmpeg`（语音和视频理解）、Python 3（Office sidecar）。

## 快速开始

### 下载发行版

Linux：

```bash
curl -fLO https://github.com/KonoLLo/WeClaw-Plus/releases/download/v1.7.2/WeClaw-Plus_linux_amd64
curl -fLO https://github.com/KonoLLo/WeClaw-Plus/releases/download/v1.7.2/WeClaw-Plus_linux_amd64.sha256
sha256sum -c WeClaw-Plus_linux_amd64.sha256
sudo install -m 0755 WeClaw-Plus_linux_amd64 /usr/local/bin/weclaw
weclaw version
weclaw login
weclaw start -f
```

Windows：下载 `WeClaw-Plus_windows_amd64.exe` 和同名 `.sha256`，先用 `Get-FileHash` 或 `certutil -hashfile` 核对 SHA256，再双击 exe 或运行：

```bat
WeClaw-Plus_windows_amd64.exe version
WeClaw-Plus_windows_amd64.exe login
WeClaw-Plus_windows_amd64.exe start -f
```

### 安装脚本

Linux：

```bash
curl -fsSL https://raw.githubusercontent.com/KonoLLo/WeClaw-Plus/main/install.sh | sh
```

Windows PowerShell：

```powershell
irm https://raw.githubusercontent.com/KonoLLo/WeClaw-Plus/main/install.ps1 | iex
```

脚本会校验 Release 的 SHA256，并保留旧二进制。Linux 上还会写入 `/etc/systemd/system/weclaw.service`（已存在则先备份为 `.bak.*`）但本次安装不自动登录、启动、启用或重启服务。新装 systemd 服务请先在交互终端以同一运行身份扫码，完成后再启动；没有 systemd 的环境按下方手动流程运行。可用 `sh install.sh --plan` 只预览流程。API 令牌无需手工准备，见`安全与权限`一节。

### 从源码构建

```bash
git clone https://github.com/KonoLLo/WeClaw-Plus.git
cd WeClaw-Plus
go build -trimpath -ldflags "-s -w -X main.Version=1.7.2" -o weclaw ./cmd
sudo install -m 0755 weclaw /usr/local/bin/weclaw
```

只执行 `go build -o weclaw ./cmd` 时版本显示 `dev`，功能不受影响。

### 首次配置

手动方式（Linux/Windows 同一用户）：

```bash
weclaw login      # 交互终端微信扫码；已登录则跳过
weclaw start -f   # 前台运行，便于查看日志
```

Linux 安装脚本创建的 systemd 单元使用 root 的 HOME，与普通用户数据目录不同。首次启用：

```bash
sudo weclaw login
sudo systemctl enable --now weclaw
```

已有服务且已登录的升级，确认后执行 `sudo systemctl restart weclaw`。本次安装不会自行停止手动实例，请先处理重复实例。非交互式启动缺凭据时会报错并提示先执行 `login`，不会在后台输出扫码二维码。

启动后可在微信发送：

```text
/help
/help all
/help cn
/setup
```

`/帮助` 显示中文命令菜单；`/help` 显示英文命令、中文说明；管理员默认显示完整菜单。

**必须先配服务商，否则普通聊天不会回复**（本地命令如 `/帮助` 仍会回）：在微信发送 `/配置服务商`（即 `/setup`），在专用配置流程中选择服务商并设置 Key 与模型。也可在与服务相同系统用户的交互终端运行 `weclaw accounts list` 查看编号，再运行 `weclaw accounts setup <编号>`，按隐藏输入提示填写 Key。服务商 Key 与模型以账号数据库为准；换 Key 仍使用这一入口，不修改历史 `config.json` 的 `api_key`。

## 常用命令（v7）

| 中文 | 英文 | 作用 |
| --- | --- | --- |
| `/新会话` | `/new` | 开始新会话 |
| `/继续会话` | `/cont` | 查看并继续旧会话 |
| `/人设 [内容\|清空]` | `/char [内容\|clear]` | 查看、设置或清空人设 |
| `/状态` | `/stat` | 查看她当前在做什么、心情/体力、关系状态 |
| `/记忆`、`/记住`、`/忘记` | `/mem`、`/note`、`/forget` | 长期记忆 |
| `/停止` | `/stop` | 停止当前任务 |
| `/帮助` | `/help` | 命令菜单 |
| `/模型 [名称\|编号]`、`/模型 测试` | `/mod [名称\|编号]`、`/mod t` | 查看/切换/测试模型 |
| `/配置服务商` | `/setup` | 配置服务商与模型 |
| `/搜索`、`/阅读` | `/web`、`/read` | 联网搜索、读取网页 |
| `/画图`、`/视频`、`/语音` | `/img`、`/vid`、`/say` | 生图、生视频、文字转语音 |
| `/提醒`、`/发我`、`/发图` | `/rem`、`/send`、`/resend` | 提醒、发送产物、重发入站图片 |
| `/复盘`、`/搜索源` | `/rev`、`/src` | 复盘状态、搜索源 |
| `/项目` | `/vibe` | Vibe 长任务 |
| `/任务`、`/文件`、`/账号` | `/job`、`/file`、`/acct` | 管理员：任务、文件、账号 |
| `/诊断` | `/diag` | 管理员：技术状态与上下文预算 |

旧命令已移除，不再保留兼容别名。

完整命令、配置项和边界说明见 [进阶操作指南](ADVANCED.md)。

## 安全与隔离

- 多账号按 `账号 + 微信用户` 隔离；每个账号拥有独立目录、数据库作用域、服务商密钥、模型和功能权限。
- Linux 使用独立 UID、`0700` 账号目录、`/home/vibework` 父目录 `0711` 和 ext4 用户硬配额（配额未就绪时中文告警并继续启动）；Windows 使用应用层配额。
- 普通账号默认只使用基础能力；生图、生视频、Vibe 需要管理员通过 `/accounts feature` 开启。
- API 默认只监听本机并强制认证：未配置 `WECLAW_API_TOKEN` 时首次启动自动生成随机令牌到 `~/.weclaw/api_token`（`0600`），无需手工准备。
- `server_shell` 默认关闭；开启后仍受保护名单、危险命令二次确认、账号身份降权和输出/超时限制约束。
- Vibe 的 shell 在 Linux 上默认用 bubblewrap 沙箱执行：只暴露项目目录和账号 HOME，系统目录只读，宿主进程与其他账号不可见；可用 `vibe.sandbox` 调整。
- 升级先校验 SHA256，备份旧二进制和数据库；启动失败自动回滚。
- 本项目仅用于个人学习与自用，请自行评估第三方模型、搜索和部署服务的安全边界。

## 发行与升级

Release 只提供 `WeClaw-Plus` 裸二进制及必需的逐文件 `.sha256` 校验文件，不再提供完整包、旧名别名或汇总校验文件。

| 资产 | 用途 |
| --- | --- |
| `WeClaw-Plus_<goos>_<goarch>` | Linux 裸二进制 |
| `WeClaw-Plus_windows_<goarch>.exe` | Windows 裸二进制 |
| 同名 `.sha256` | 升级器和安装脚本的完整性校验 |

升级：

```bash
weclaw upgrade
```

升级器从本仓库最新 Release 下载，先比较版本，再校验 SHA256、备份二进制和数据库；systemd 模式下自动重启，失败自动恢复旧版本。

> 如果当前仍是 **1.4.0 或更早版本**，仓库改名可能导致旧升级器无法处理双重跳转而报 `unexpected redirect URL`。请先手动下载并安装 v1.6.3 或更新版本；新版本已改用 `KonoLLo/WeClaw-Plus`，后续 `weclaw upgrade` 正常。

发行包由 GitHub Actions 自动构建并发布，命名规则与旧升级通道兼容。

## 项目结构

```text
.
├── agent/          # Agent 适配、HTTP/ACP/CLI、搜索、媒体、Office 工具
├── api/            # 本机 HTTP API
├── cmd/            # CLI 命令、启动、升级、账号、登录
├── config/         # 配置结构与读写
├── ilink/          # 微信 iLink 协议客户端
├── internal/       # 存储、账号、配额、Vault、原子文件等内部模块
├── messaging/      # 微信消息处理、命令、任务、知识库、Vibe、Office
├── service/        # systemd 示例
├── .github/        # CI 与 Release 工作流
├── install.sh      # Linux 安装脚本
├── install.ps1     # Windows 安装脚本
├── ADVANCED.md     # 进阶操作指南
├── CHANGELOG.md    # 版本更新记录
└── README.md       # 项目说明
```

## 开发与测试

```bash
go test ./...
go vet ./...
go test -race ./...
```

交叉构建：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o weclaw ./cmd
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o weclaw.exe ./cmd
```

### GitHub Actions

仓库自带两套工作流：

- `.github/workflows/ci.yml`：分支推送或 Pull Request 时运行 `go build`、`go test`、`go vet`，并生成预发布构建。
- `.github/workflows/release.yml`：推送 `v*` 标签时构建 Linux/Windows 的 amd64/arm64 裸二进制，为每个文件生成 `.sha256`，并创建 GitHub Release。

Fork 后启用 Actions：

1. Fork 本仓库。
2. 打开自己仓库的 **Actions** 页面；若提示 fork 未启用 Actions，点击启用。
3. 进入 **Settings → Actions → General**，确认 **Allow all actions and reusable workflows**。
4. 不需要配置 PAT 或额外 Secret；工作流使用 GitHub 自动提供的 `GITHUB_TOKEN`，并已声明 `permissions: contents: write`。

触发发布：

```bash
git tag -a v1.7.2 -m "WeClaw·Plus 1.7.2"
git push origin v1.7.2
```

也可以在 Actions 页面手动运行 Release 工作流（目标标签必须已存在）：

```bash
gh workflow run Release -R <你的用户名>/<仓库名> --ref main -f tag=v1.7.2
```

排障：

- **Actions 页面显示 0 次运行**：先在 Settings → Actions → General 中临时关闭再重新开启 Actions；fork 仓库可能出现开关显示开启但事件未投递的情况。
- **Release 没有生成**：检查标签是否匹配 `v*`，以及 **Actions → Release → Run workflow** 是否可用。
- **没有权限创建 Release**：确认工作流权限允许写入，且仓库 Actions 未被组织策略禁用。
- **只想构建、不发布**：使用 CI 工作流的 Artifact，或 Fork 后不推送 `v*` 标签，只在 Actions 页面手动运行并下载产物。

## 文档

- [进阶操作指南](ADVANCED.md)：每个功能的详细命令、配置、边界和排障。
- [CHANGELOG](CHANGELOG.md)：版本更新记录。
- [LICENSE](LICENSE)：MIT 许可证。

## 致谢

- 上游项目：[fastclaw-ai/weclaw](https://github.com/fastclaw-ai/weclaw)
- 参考实现：[@tencent-weixin/openclaw-weixin](https://npmx.dev/package/@tencent-weixin/openclaw-weixin)
- 联合创作：**KonoLLo × QoderCN**

## 许可证

本项目继续遵守 [MIT License](LICENSE)。上游版权归原项目作者所有；本仓库的定制修改按同一许可证发布。
