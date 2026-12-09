package envcheck

// 本文件是能力表里**唯一**允许写盘、装包、调 systemctl 的地方（B6）。
//
// 为什么单独成文件：包的整体承诺是"检测只读"——`weclaw wizard --check`、启动摘要、
// 失败回执三条消费路径都必须能在不碰机器的前提下跑完。写动作只存在于这里，
// 且只经由 Item.Fix.Apply 被 `weclaw wizard` 的修复段调用，摘掉注册即无处可达。

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/fastclaw-ai/weclaw/internal/atomicfile"
)

// 修复段写进单元的逐字指令。仓库里那份唯一模板 service/weclaw.service 必须与此同值，
// cmd/start_test.go 有交叉针：改这里不改模板（或反之）＝红。
const (
	ServiceStateDir     = "/root/.weclaw"
	ServiceLogPath      = ServiceStateDir + "/service.log"
	UnitHomeDirective   = "Environment=HOME=/root"
	UnitStdoutDirective = "StandardOutput=append:" + ServiceLogPath
	UnitStderrDirective = "StandardError=append:" + ServiceLogPath
	UnitMkdirPreStart   = "ExecStartPre=/bin/mkdir -p " + ServiceStateDir
)

// AccountVibeRoot 是账号工作目录的规范形态（方案 §2.1：工作目录唯一权威源是账号根）。
// accountID<=0 时返回带占位的形态，只用于屏幕文案，不用于建目录。
func AccountVibeRoot(accountID int64) string {
	if accountID <= 0 {
		return "/home/vibework/account-<id>"
	}
	return fmt.Sprintf("/home/vibework/account-%d", accountID)
}

func unitPathOrDefault(in Input) string {
	if strings.TrimSpace(in.UnitPath) != "" {
		return in.UnitPath
	}
	return DefaultUnitPath
}

// ensureUnitDirective 让一条指令在 [Service] 段里恰好成立：
// 逐字已有＝原样返回（幂等）；同键不同值＝整行替换；完全没有＝插到段内最后一条键值之后。
// 返回新文本与是否发生改动。没有 [Service] 段时不猜格式，交回调用方报错。
func ensureUnitDirective(text, directive string) (string, bool) {
	key, _, found := strings.Cut(directive, "=")
	if !found {
		return text, false
	}
	lines := strings.Split(text, "\n")
	inService := false
	anchor := -1
	for i, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		if line == "[Service]" {
			inService = true
			anchor = i
			continue
		}
		if !inService {
			continue
		}
		if strings.HasPrefix(line, "[") {
			break
		}
		if line == directive {
			return text, false
		}
		if strings.HasPrefix(line, key+"=") {
			lines[i] = directive + crOf(raw)
			return strings.Join(lines, "\n"), true
		}
		if line != "" {
			anchor = i
		}
	}
	if anchor < 0 {
		return text, false
	}
	tail := append([]string{directive + crOf(lines[anchor])}, lines[anchor+1:]...)
	replaced := append(lines[:anchor+1:anchor+1], tail...)
	return strings.Join(replaced, "\n"), true
}

// crOf 保住原文件的换行风格：单元若带 CRLF，插入的行也别只写 LF。
func crOf(raw string) string {
	if strings.HasSuffix(raw, "\r") {
		return "\r"
	}
	return ""
}

// patchUnit 就地修单元：全部指令已成立时一个字节都不写（幂等，且不触发 reload）。
func patchUnit(path string, directives ...string) (bool, error) {
	if _, err := os.Stat(path); err != nil {
		return false, fmt.Errorf("服务单元 %s 读不到：%v（服务从未装过时请先跑一键安装脚本，它写入的就是仓库里那唯一一份模板）", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("读不到服务单元 %s：%w", path, err)
	}
	text := string(data)
	changed := false
	for _, d := range directives {
		next, did := ensureUnitDirective(text, d)
		if did {
			text = next
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	if err := atomicfile.WriteFile(path, []byte(text), 0o644); err != nil {
		return false, fmt.Errorf("写回服务单元 %s 失败：%w（原文件保持不变）", path, err)
	}
	return true, nil
}

// reloadUnit 让改动生效。systemctl 是否存在走 Input.Host（与检测同一个探针），
// 否则单测会随构建机的 PATH 漂移。
func reloadUnit(in Input, changed bool) error {
	if !changed {
		return nil
	}
	if _, err := in.Host.LookPath("systemctl"); err != nil {
		return fmt.Errorf("单元已改，但本机没有 systemctl：请手动让改动生效（daemon-reload 后重启服务）")
	}
	if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload 失败：%v（%s）", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("systemctl", "try-restart", "weclaw").CombinedOutput(); err != nil {
		return fmt.Errorf("已重载单元，但服务未能自动重启：%v（%s）", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func fixUnitHome(in Input) error {
	changed, err := patchUnit(unitPathOrDefault(in), UnitHomeDirective)
	if err != nil {
		return err
	}
	return reloadUnit(in, changed)
}

func fixUnitLogFile(in Input) error {
	changed, err := patchUnit(unitPathOrDefault(in), UnitStdoutDirective, UnitStderrDirective, UnitMkdirPreStart)
	if err != nil {
		return err
	}
	return reloadUnit(in, changed)
}

// fixSandbox 代装 bubblewrap：这是安全边界项，缺了管理员等于裸奔（方案 §3.1 注）。
// 只用 apt-get，且没有 apt-get 时明确报错而不是猜一个包管理器。
func fixSandbox(in Input) error {
	if in.GOOS != "linux" {
		return fmt.Errorf("沙箱只在 Linux 上生效，当前系统判为 %s，无需安装", in.GOOS)
	}
	if _, err := in.Host.LookPath("bwrap"); err == nil {
		return nil
	}
	if _, err := in.Host.LookPath("apt-get"); err != nil {
		return fmt.Errorf("本机没有 apt-get：请按发行版自带包管理器安装 bubblewrap，再跑 weclaw wizard --check")
	}
	cmd := exec.Command("apt-get", "install", "-y", "bubblewrap")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("apt-get install bubblewrap 失败：%v（这一项需要 root，可 sudo 重跑本向导）", err)
	}
	return nil
}

// fixVibeRoot 建账号工作目录。vibe root 为空时按账号根规范形态补，
// 不写回 config——工作目录的权威源是账号根（方案 §2.1），config 里那份是待删读取点。
func fixVibeRoot(in Input) error {
	root := strings.TrimSpace(in.VibeRoot)
	if root == "" {
		root = AccountVibeRoot(in.AccountID)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("创建工作目录 %s 失败：%v（这一项可能需要 root）", root, err)
	}
	return nil
}
