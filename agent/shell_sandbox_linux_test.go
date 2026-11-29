//go:build linux

package agent

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestSandboxLive exercises the real applyShellSandbox path on Linux. It is
// gated because it needs root, a weclaw account and bubblewrap, so run it with:
//
//	WECLAW_SANDBOX_LIVE=1 WECLAW_SANDBOX_WORK=/home/vibework/account-1/probe \
//	  ./agent.test -test.run TestSandboxLive -test.v
func TestSandboxLive(t *testing.T) {
	if os.Getenv("WECLAW_SANDBOX_LIVE") != "1" {
		t.Skip("set WECLAW_SANDBOX_LIVE=1 to run the live sandbox check")
	}
	work := os.Getenv("WECLAW_SANDBOX_WORK")
	if work == "" {
		t.Fatal("WECLAW_SANDBOX_WORK is required")
	}
	command := "echo ok >sandbox_w.txt && echo work-write-ok; " +
		"echo bad > /etc/sandbox_blocked 2>/dev/null || echo etc-readonly-ok; " +
		"echo uid=$(id -u); " +
		"echo home=$(test -w \"$HOME\" && echo write-ok || echo read-only); " +
		"python3 -c 'print(\"python-ok\")'"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := newShellCommand(ctx, command)
	configureShellProcessGroup(cmd)
	if err := configureShellIdentity(cmd, "weclaw1"); err != nil {
		t.Fatalf("configureShellIdentity: %v", err)
	}
	cmd.Dir = work
	if err := applyShellSandbox(cmd, command); err != nil {
		t.Fatalf("applyShellSandbox: %v", err)
	}
	output, err := cmd.CombinedOutput()
	text := string(output)
	t.Logf("sandbox output:\n%s", text)
	if err != nil {
		t.Fatalf("sandboxed command failed: %v", err)
	}
	for _, want := range []string{"work-write-ok", "etc-readonly-ok", "uid=999", "home=write-ok", "python-ok"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in sandbox output:\n%s", want, text)
		}
	}
}
