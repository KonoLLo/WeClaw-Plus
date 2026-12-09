package agent

import (
	"context"
	"strings"
	"testing"
)

// P1-13：账号开关关 ⇒ 命令必须拿到可见的拒绝回执（不静默）；开 ⇒ 照常执行。
func TestShellCapabilityOffRefusesVisibly(t *testing.T) {
	sh := NewServerShell(0, 0)
	sh.CapabilityChecker = func() bool { return false }
	_, err := sh.Run(context.Background(), "echo hello")
	if err == nil || !strings.Contains(err.Error(), "该账号未开启服务器命令能力") {
		t.Fatalf("关闭时必须给可见拒绝，实得 err=%v", err)
	}
	if _, err := sh.RunConfirmed(context.Background(), "echo hello"); err == nil || !strings.Contains(err.Error(), "该账号未开启服务器命令能力") {
		t.Fatalf("确认路径也必须拒绝，实得 err=%v", err)
	}
	// 文案分层：模型可见句不得带运维指令（会被转述给普通用户）；开启方法只进日志。
	if _, err := sh.Run(context.Background(), "echo hello"); strings.Contains(err.Error(), "accounts feature") {
		t.Fatalf("模型可见拒绝串不许含运维指令，实得 err=%v", err)
	}
}

func TestShellCapabilityOnRunsCommand(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	sh := NewServerShell(0, 0)
	sh.CapabilityChecker = func() bool { return true }
	out, err := sh.Run(context.Background(), "echo hello")
	if err != nil {
		t.Fatalf("开启时必须放行：%v", err)
	}
	if !strings.Contains(out, "hello") {
		t.Fatalf("output=%q", out)
	}
}
