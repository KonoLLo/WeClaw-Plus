package messaging

import (
	"os"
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

// 这两类夹具要 chown 到固定 UID 或创建 /home 下的账号目录，非 root 无法执行。
func skipIfNotRoot(t *testing.T) {
	t.Helper()
	if !runningAsRoot() {
		t.Skip("夹具需要 root 执行 chown/创建账号目录；非 root 身份跳过")
	}
}

// 该针用当前用户身份运行 shell；passwd 里的 HOME 不存在时夹具不成立。
func skipIfNoRealHome(t *testing.T) {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skipf("无法解析当前用户 HOME：%v", err)
	}
	if fi, err := os.Stat(u.HomeDir); err != nil || !fi.IsDir() {
		t.Skipf("当前用户 HOME 不存在或不是目录：%s", u.HomeDir)
	}
}
