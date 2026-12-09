//go:build !windows

package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestServerShellTimeoutKillsChildProcessGroup(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	sh := NewServerShell(0, 0)
	sh.Timeout = 150 * time.Millisecond
	started := time.Now()
	_, err := sh.Run(context.Background(), "sleep 30 & wait")
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("expected timeout, got %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took too long: %s", elapsed)
	}
}
