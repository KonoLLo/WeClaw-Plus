package messaging

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	heartbeatDiskLimitPercent = 85
	heartbeatLogTailBytes     = 512 << 10
	heartbeatPanicWindow      = 500
	heartbeatErrorWindow      = 300
	heartbeatErrorThreshold   = 3
)

// checkHealth 只做只读检查，不经过 server_shell：避免 heartbeat 会话被配额校验和
// 凭据目录安全策略误伤，也避免日志里的命令行把 grep panic 变成自指误报。
func (r *HeartbeatRunner) checkHealth() []string {
	home, _ := os.UserHomeDir()
	stateDir := filepath.Join(home, ".weclaw")
	var problems []string

	status, statusErr := commandOutput("systemctl", "is-active", "weclaw")
	if status == "" && statusErr != nil {
		problems = append(problems, fmt.Sprintf("服务状态读不到（%s）", commandError(statusErr)))
	} else if status != "active" {
		problems = append(problems, fmt.Sprintf("服务没有正常运行（当前状态：%s）", humanServiceStatus(status)))
	}

	if percent, err := rootDiskUsedPercent(); err != nil {
		problems = append(problems, fmt.Sprintf("磁盘空间读不到（%s）", commandError(err)))
	} else if percent >= heartbeatDiskLimitPercent {
		problems = append(problems, fmt.Sprintf("磁盘快满了：根目录已用 %d%%，超过 %d%% 的提醒线", percent, heartbeatDiskLimitPercent))
	}

	if count, err := weclawProcessCount(); err != nil {
		problems = append(problems, fmt.Sprintf("进程状态读不到（%s）", commandError(err)))
	} else if count == 0 {
		problems = append(problems, "weclaw 进程没有在运行")
	}

	panics, errors, err := heartbeatLogIssues(filepath.Join(stateDir, "weclaw.log"), heartbeatPanicWindow, heartbeatErrorWindow)
	if err != nil {
		problems = append(problems, fmt.Sprintf("日志文件读不到（%s）", commandError(err)))
	} else {
		if panics > 0 {
			problems = append(problems, fmt.Sprintf("最近 %d 行日志里有 %d 条崩溃记录", heartbeatPanicWindow, panics))
		}
		if errors >= heartbeatErrorThreshold {
			problems = append(problems, fmt.Sprintf("最近 %d 行日志里有 %d 条连接或崩溃错误", heartbeatErrorWindow, errors))
		}
	}

	if err := checkDatabaseReadable(filepath.Join(stateDir, "weclaw.db")); err != nil {
		problems = append(problems, fmt.Sprintf("数据库打不开或读不出数据（%s）", commandError(err)))
	}

	return problems
}

func commandOutput(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(out)), err
}

func commandError(err error) string {
	if err == nil {
		return "未知错误"
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		if text := strings.TrimSpace(string(exitErr.Stderr)); text != "" {
			return text
		}
		return fmt.Sprintf("命令退出码 %d", exitErr.ExitCode())
	}
	return err.Error()
}

func humanServiceStatus(status string) string {
	switch status {
	case "":
		return "没有返回状态"
	case "inactive":
		return "已停止"
	case "failed":
		return "启动失败"
	case "activating":
		return "正在启动"
	case "deactivating":
		return "正在停止"
	default:
		return status
	}
}

func rootDiskUsedPercent() (int, error) {
	out, err := commandOutput("df", "-P", "/")
	if err != nil {
		return 0, err
	}
	lines := strings.Split(out, "\n")
	if len(lines) < 2 {
		return 0, fmt.Errorf("df 没有返回数据行")
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 5 {
		return 0, fmt.Errorf("df 输出格式不认识")
	}
	percent, err := strconv.Atoi(strings.TrimSuffix(fields[4], "%"))
	if err != nil {
		return 0, fmt.Errorf("df 的百分比读不出来：%s", fields[4])
	}
	return percent, nil
}

func weclawProcessCount() (int, error) {
	out, err := commandOutput("pgrep", "-f", "/usr/local/bin/weclaw start")
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return 0, nil
		}
		return 0, err
	}
	if out == "" {
		return 0, nil
	}
	return len(strings.Split(out, "\n")), nil
}

// heartbeatLogIssues 读日志尾部并排除 “[shell] requested:” 行，否则检查命令本身
// 会把 panic|fatal 字样写进日志，再被自己数出来。
func heartbeatLogIssues(path string, panicWindow, errorWindow int) (int, int, error) {
	text, err := readFileTail(path, heartbeatLogTailBytes)
	if err != nil {
		return 0, 0, err
	}
	lines := strings.Split(text, "\n")
	count := func(window int, match func(string) bool) int {
		start := 0
		if len(lines) > window {
			start = len(lines) - window
		}
		n := 0
		for _, line := range lines[start:] {
			if strings.TrimSpace(line) == "" || strings.Contains(line, "[shell] requested:") {
				continue
			}
			if match(line) {
				n++
			}
		}
		return n
	}
	panics := count(panicWindow, func(line string) bool {
		lower := strings.ToLower(line)
		return strings.Contains(lower, "panic") || strings.Contains(lower, "fatal")
	})
	errors := count(errorWindow, func(line string) bool {
		lower := strings.ToLower(line)
		return strings.Contains(lower, "getupdates error") || strings.Contains(lower, "[panic]") || strings.Contains(lower, "[fatal]")
	})
	return panics, errors, nil
}

func readFileTail(path string, maxBytes int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	offset := info.Size() - maxBytes
	if offset < 0 {
		offset = 0
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func checkDatabaseReadable(path string) error {
	db, err := store.OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()
	var one int
	if err := db.SQL().QueryRow("SELECT 1").Scan(&one); err != nil {
		return err
	}
	if one != 1 {
		return fmt.Errorf("数据库返回了意外的结果")
	}
	return nil
}

func formatHeartbeatReport(problems []string) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("[定时检查] 有 %d 项需要你看一下：\n", len(problems)))
	for i, problem := range problems {
		b.WriteString(fmt.Sprintf("%d. %s\n", i+1, problem))
	}
	b.WriteString("\n（系统自动检查，不需要回复）")
	return b.String()
}
