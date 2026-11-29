//go:build windows

package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func newShellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: "cmd /C " + command}
	return cmd
}

func cleanShellEnv(home, username string) []string {
	env := []string{
		"HOME=" + home,
		"USER=" + username,
		"LOGNAME=" + username,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"TZ=UTC",
	}
	for _, key := range []string{"PATH", "PATHEXT", "SystemRoot", "ComSpec", "TEMP", "TMP", "USERPROFILE"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func configureShellProcessGroup(_ *exec.Cmd) {}

func PrepareShellDirectory(username, path string) error {
	if strings.TrimSpace(username) != "" {
		return fmt.Errorf("Windows 暂不支持 server_shell.user 降权")
	}
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("目录路径为空")
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("目录不存在、不是目录或是软链：%s", path)
	}
	return nil
}

func privilegedShellEnv() []string {
	home, _ := os.UserHomeDir()
	return cleanShellEnv(home, os.Getenv("USERNAME"))
}

func configureShellIdentity(cmd *exec.Cmd, username string) error {
	if strings.TrimSpace(username) != "" {
		return fmt.Errorf("Windows 暂不支持 server_shell.user 降权")
	}
	home, _ := os.UserHomeDir()
	cmd.Env = cleanShellEnv(home, os.Getenv("USERNAME"))
	return nil
}
