package agent

import (
	"os/user"
	"testing"
)

func runningAsRoot() bool {
	u, err := user.Current()
	return err == nil && u.Uid == "0"
}

// root 下 NewServerShell(0,0) 会触发“server_shell.user 不能为空”的降权保护；
// 这些针需要非 root 身份才能构造出可执行的 shell。
func skipIfRootWithoutLowPrivShell(t *testing.T) {
	t.Helper()
	if runningAsRoot() {
		t.Skip("root 下 server_shell.user 为空会触发降权保护；本针需非 root 身份")
	}
}
