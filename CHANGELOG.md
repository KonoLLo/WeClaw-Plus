# Changelog

本项目所有值得记录的更新都写在这里。格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循 [Semantic Versioning](https://semver.org/lang/zh-CN/)。

## [1.5.1] - 2026-11-29

### Added

- Vibe 的 shell 在 Linux 上默认用 bubblewrap 沙箱执行（`vibe.sandbox=auto|required|off`）：系统目录只读，其他账号目录、`/root`、`/var` 不可见，进程与宿主隔离。
- 系统回执统一人设化包裹：文件回执、提醒回执、搜索/链接结果、错误与空回复都由模型写一句开场白和收尾白，正文逐字保留。
- 本机运维问题识别：服务器、磁盘、内存、CPU、进程、端口、日志、systemd、docker 等问题优先交给模型执行 `server_shell`，不再误走联网搜索。
- 新增 `/search list`、`/search source <编号|名称>`、`/search on|off`、`/search time ...` 子命令形式。

### Changed

- 移除全部旧命令：`/mod`、`/mod-t`、`/word`、`/excel`、`/img`、`/voices`、`/s`、`/se`、`/sengine`、`/memory`、`/clear`、`/info`、`/cwd`；统一使用 `/model`、`/export`、`/search`、`/mem`、`/new`、`/status`、`/cd`。
- 文件回执精简，只保留文件名、大小和读取状态，不再夹带生硬的引导语。
- `server_shell` 要求运维/诊断回复先给出执行的命令代码块，再附关键原始输出，最后解释结论。
- GitHub Actions 升级到 Node24 版本（checkout v7、setup-go v7、upload/download-artifact v7/v8、action-gh-release v3）。

### Fixed

- 修复任意消息触发已登记产出物批量重发的问题；登记时过滤 `.git`、`__pycache__`、`venv` 等可再生目录。
- 修复模型未就绪时的 `[echo]` 回显和服务器路径暴露，改为中性提示。
- 修复模型报错直接回显原始错误，改为按限流/超时/鉴权/5xx/上下文超长分类提示。
- 修复模型空回复导致静默无响应，先用人设补一句，仍失败则回中性提示。
- 修复收尾台词重复正文建议、链接摘要失败时冒充总结等问题。

## [1.5.0] - 2026-11-29

### Security

- 完成全量安全与稳定性审计（P0～P3 共 47 项）：附件与文件读取的跨账号隔离与 TOCTOU 加固、Shell 身份与凭据路径保护、危险命令确认门覆盖 `xargs`/`find -exec` 形态、Vibe 证据校验与重试竞态、记忆差量同步、数据库连接级 PRAGMA、配额与清理策略、Windows Office 目录隔离。

### Changed

- 发行资产统一为 `WeClaw-Plus_*` 裸二进制及逐文件 `.sha256`。
