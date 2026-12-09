package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// removeDirCommand renders a destructive-but-legitimate cleanup for the host
// platform, so the staging test can later run the same string for real.
func removeDirCommand(dir string) string {
	if runtime.GOOS == "windows" {
		return `rmdir /s /q "` + dir + `"`
	}
	return "rm -rf " + dir
}

func TestServerShellRunsCommand(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	sh := NewServerShell(0, 0)
	command := `printf hello`
	if runtime.GOOS == "windows" {
		command = `echo hello`
	}
	out, err := sh.Run(context.Background(), command)
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if !strings.Contains(out, "hello") {
		t.Fatalf("output = %q, want to contain hello", out)
	}
}

func TestServerShellRejectsEmptyCommand(t *testing.T) {
	sh := NewServerShell(0, 0)
	if _, err := sh.Run(context.Background(), "   "); err == nil {
		t.Fatal("expected error for empty command")
	}
}

func TestServerShellBlocksDangerousCommands(t *testing.T) {
	sh := NewServerShell(0, 0)
	for _, command := range []string{
		"rm -rf /",
		"rm -rf /*",
		"mkfs.ext4 /dev/sda1",
		"dd if=/dev/zero of=/dev/sda",
		"shutdown -h now",
		"reboot",
		"userdel someone",
	} {
		if _, err := sh.Run(context.Background(), command); err == nil || !strings.Contains(err.Error(), "安全策略") {
			t.Fatalf("command %q was not blocked: %v", command, err)
		}
	}
}

func TestServerShellAllowsServiceCommands(t *testing.T) {
	for _, command := range []string{
		"docker ps -a",
		"systemctl status weclaw",
		"journalctl -u weclaw -n 20",
		"df -h",
		"rm -rf ./tmp-cache",
	} {
		for _, re := range blockedShellPatterns {
			if re.MatchString(command) {
				t.Fatalf("command %q was blocked by %v", command, re)
			}
		}
	}
}

func TestServerShellStagesCleanupCommandForConfirmation(t *testing.T) {
	sh := NewServerShell(0, 0)
	dir := t.TempDir()
	target := filepath.Join(dir, "cache.txt")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer ClearShellPending("u-stage")

	out, err := sh.RunFor(context.Background(), "u-stage", removeDirCommand(dir))
	if err != nil {
		t.Fatalf("RunFor returned error: %v", err)
	}
	if !strings.Contains(out, "确认") {
		t.Fatalf("staging hint missing: %q", out)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("file must survive until the owner confirms: %v", err)
	}

	if peeked, _, ok := PeekShellPending("u-stage"); !ok || peeked != removeDirCommand(dir) {
		t.Fatalf("peek = %q ok=%v, want the staged command", peeked, ok)
	}
	if peeked, _, ok := PeekShellPending("u-stage"); !ok || peeked != removeDirCommand(dir) {
		t.Fatalf("peek must not consume the command")
	}

	command, ok := TakeShellPending("u-stage")
	if !ok || command != removeDirCommand(dir) {
		t.Fatalf("pending = %q ok=%v, want the staged command", command, ok)
	}
	if _, ok := TakeShellPending("u-stage"); ok {
		t.Fatal("pending must be consumed once")
	}
}

func TestServerShellRunsConfirmedCommand(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	sh := NewServerShell(0, 0)
	dir := t.TempDir()
	target := filepath.Join(dir, "cache.txt")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.RunConfirmed(context.Background(), removeDirCommand(dir)); err != nil {
		t.Fatalf("RunConfirmed returned error: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("file should be gone after confirmation, stat err=%v", err)
	}
}

func TestServerShellPendingQueueKeepsEveryCommand(t *testing.T) {
	defer ClearShellPending("u-queue")
	stageShellPending("u-queue", "rm -rf ./one")
	stageShellPending("u-queue", "rm -rf ./two")
	commands, _, ok := PeekShellPendingCommands("u-queue")
	if !ok || len(commands) != 2 || commands[0] != "rm -rf ./one" || commands[1] != "rm -rf ./two" {
		t.Fatalf("pending queue = %q ok=%v", commands, ok)
	}
	first, ok := TakeShellPending("u-queue")
	if !ok || first != "rm -rf ./one" {
		t.Fatalf("first = %q ok=%v", first, ok)
	}
	second, ok := TakeShellPending("u-queue")
	if !ok || second != "rm -rf ./two" {
		t.Fatalf("second = %q ok=%v", second, ok)
	}
	if _, ok := TakeShellPending("u-queue"); ok {
		t.Fatal("queue should be empty")
	}
}

func TestServerShellStagedCommandExpires(t *testing.T) {
	defer ClearShellPending("u-expire")
	stageShellPending("u-expire", "rm -rf ./old")
	shellPendingStore.Lock()
	items := shellPendingStore.items["u-expire"]
	items[0].CreatedAt = time.Now().Add(-pendingShellTTL - time.Minute)
	shellPendingStore.items["u-expire"] = items
	shellPendingStore.Unlock()

	if _, ok := TakeShellPending("u-expire"); ok {
		t.Fatal("expired pending command must not be takeable")
	}
}

func TestServerShellRefusesProtectedTargets(t *testing.T) {
	sh := NewServerShell(0, 0)
	for _, command := range []string{
		"rm -rf /root/.weclaw",
		"rm -rf ~/.weclaw/accounts",
		"rm -rf /opt/qzsz",
		"systemctl stop qzsz-server",
		"systemctl restart mariadb",
		"systemctl disable sing-box",
		"pkill -f weclaw",
		"truncate -s 0 /var/lib/mysql/ibdata1",
		"sed -i 's/a/b/' /opt/qzsz/config.txt",
		"find /opt/qzsz -delete",
		"cp /tmp/new /opt/qzsz/config.txt",
		"tee /opt/qzsz/config.txt",
		"rm -rf /opt/./qzsz",
	} {
		if _, err := sh.RunFor(context.Background(), "u-protect", command); err == nil || !strings.Contains(err.Error(), "受保护") {
			t.Fatalf("command %q was not refused: %v", command, err)
		}
	}
	if _, ok := TakeShellPending("u-protect"); ok {
		t.Fatal("protected commands must never be staged")
	}
}

func TestServerShellRejectsWholeHostDeletion(t *testing.T) {
	sh := NewServerShell(0, 0)
	if _, err := sh.RunFor(context.Background(), "u-host", "find / -delete"); err == nil || !strings.Contains(err.Error(), "安全策略") {
		t.Fatalf("whole-host deletion was not refused: %v", err)
	}
}

func TestServerShellRejectsCredentialReads(t *testing.T) {
	sh := NewServerShell(0, 0)
	for _, command := range []string{
		"cat /root/.weclaw/config.json",
		"cat /root/./.weclaw/config.json",
		"ls ~/.weclaw/accounts",
		"cat /proc/1/environ",
	} {
		if _, err := sh.RunFor(context.Background(), "u-secret", command); err == nil || !strings.Contains(err.Error(), "凭据") {
			t.Fatalf("credential read %q was not refused: %v", command, err)
		}
	}
}

func TestServerShellAllowsStatusOfProtectedService(t *testing.T) {
	sh := NewServerShell(0, 0)
	defer ClearShellPending("u-status")
	_, err := sh.RunFor(context.Background(), "u-status", "systemctl status qzsz-server")
	if err != nil && strings.Contains(err.Error(), "受保护") {
		t.Fatalf("read-only status was refused: %v", err)
	}
}

func TestServerShellTimeout(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	sh := &ServerShell{Timeout: 300 * time.Millisecond, MaxOutputBytes: 1024}
	command := "sleep 3"
	if runtime.GOOS == "windows" {
		command = "ping -n 4 127.0.0.1"
	}
	if _, err := sh.Run(context.Background(), command); err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("expected timeout error, got %v", err)
	}
}

func TestServerShellQuotaGateRejectsBeforeStartingProcess(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "marker.txt")
	command := `printf created > "` + marker + `"`
	if runtime.GOOS == "windows" {
		command = `echo created > "` + marker + `"`
	}
	calls := 0
	sh := NewServerShell(0, 0)
	sh.QuotaChecker = func(userID string) error {
		calls++
		if userID != "account:7/user:owner" {
			t.Fatalf("quota userID=%q", userID)
		}
		return errors.New("账号配额不足")
	}
	ctx := WithQuotaUserID(context.Background(), "account:7/user:owner")
	if _, err := sh.RunFor(ctx, "conversation", command); err == nil || !strings.Contains(err.Error(), "磁盘配额不足/数据盘预留不足") {
		t.Fatalf("quota error=%v", err)
	}
	if calls != 1 {
		t.Fatalf("quota calls=%d, want 1", calls)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("rejected command created a file: %v", err)
	}
}

func TestServerShellQuotaGateReportsPostExecutionExceeded(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	marker := filepath.Join(t.TempDir(), "marker.txt")
	command := `printf created > "` + marker + `"`
	if runtime.GOOS == "windows" {
		command = `echo created > "` + marker + `"`
	}
	calls := 0
	sh := NewServerShell(0, 0)
	sh.QuotaChecker = func(string) error {
		calls++
		if calls == 2 {
			return errors.New("数据盘预留空间不足")
		}
		return nil
	}
	out, err := sh.RunFor(context.Background(), "account:7/user:owner", command)
	if err == nil || !strings.Contains(err.Error(), "磁盘配额不足/数据盘预留不足") {
		t.Fatalf("post-execution quota error=%v out=%q", err, out)
	}
	if calls != 2 {
		t.Fatalf("quota calls=%d, want pre and post checks", calls)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("test command did not run: %v", err)
	}
}

func TestServerShellQuotaGateAllowsNormalCommand(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	calls := 0
	sh := NewServerShell(0, 0)
	sh.QuotaChecker = func(string) error {
		calls++
		return nil
	}
	command := `printf hello`
	if runtime.GOOS == "windows" {
		command = `echo hello`
	}
	out, err := sh.RunFor(context.Background(), "account:7/user:owner", command)
	if err != nil || !strings.Contains(out, "hello") || calls != 2 {
		t.Fatalf("out=%q err=%v quota calls=%d", out, err, calls)
	}
}

func TestServerShellQuotaGateDoesNotStageRejectedCommand(t *testing.T) {
	defer ClearShellPending("account:7/user:owner")
	sh := NewServerShell(0, 0)
	sh.QuotaChecker = func(string) error { return errors.New("账号配额不足") }
	dir := t.TempDir()
	if _, err := sh.RunFor(context.Background(), "account:7/user:owner", removeDirCommand(dir)); err == nil {
		t.Fatal("expected quota rejection")
	}
	if _, _, ok := PeekShellPending("account:7/user:owner"); ok {
		t.Fatal("quota-rejected command was staged")
	}
}

func TestTruncateShellOutputKeepsHeadAndTail(t *testing.T) {
	out := strings.Repeat("a", 100) + strings.Repeat("z", 100)
	got := truncateShellOutput(out, 40)
	if !strings.HasPrefix(got, strings.Repeat("a", 20)) {
		t.Fatalf("head missing: %q", got)
	}
	if !strings.HasSuffix(got, strings.Repeat("z", 20)) {
		t.Fatalf("tail missing: %q", got)
	}
	if !strings.Contains(got, "截断") {
		t.Fatalf("truncation marker missing: %q", got)
	}
}
