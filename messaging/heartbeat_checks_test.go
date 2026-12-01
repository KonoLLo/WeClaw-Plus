package messaging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHeartbeatLogIssuesIgnoresOwnShellRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.log")
	content := strings.Join([]string{
		"2026/12/01 09:47:26 [shell] requested: tail -n 500 /root/.weclaw/weclaw.log | grep -ciE 'panic|fatal'",
		"2026/12/01 09:47:27 [heartbeat] all clear",
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	panics, errors, err := heartbeatLogIssues(path, 500, 300)
	if err != nil {
		t.Fatal(err)
	}
	if panics != 0 || errors != 0 {
		t.Fatalf("self-reference must not count: panics=%d errors=%d", panics, errors)
	}
}

func TestHeartbeatLogIssuesFindsRealFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.log")
	content := strings.Join([]string{
		"2026/12/01 09:00:00 [handler] panic: boom",
		"2026/12/01 09:01:00 [monitor] GetUpdates error: timeout",
		"2026/12/01 09:02:00 [monitor] GetUpdates error: timeout",
		"2026/12/01 09:03:00 [monitor] GetUpdates error: timeout",
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	panics, errors, err := heartbeatLogIssues(path, 500, 300)
	if err != nil {
		t.Fatal(err)
	}
	if panics != 1 {
		t.Fatalf("panics = %d, want 1", panics)
	}
	if errors < 3 {
		t.Fatalf("errors = %d, want at least 3", errors)
	}
}

func TestHeartbeatReportIsPlainLanguage(t *testing.T) {
	text := formatHeartbeatReport([]string{
		"服务没有正常运行（当前状态：已停止）",
		"磁盘快满了：根目录已用 87%，超过 85% 的提醒线",
	})
	if !strings.Contains(text, "有 2 项") || !strings.Contains(text, "系统自动检查") {
		t.Fatalf("unexpected report: %q", text)
	}
	for _, technical := range []string{"配额", "命名空间", "server_shell", "依赖"} {
		if strings.Contains(text, technical) {
			t.Fatalf("report leaks technical wording %q: %q", technical, text)
		}
	}
}
