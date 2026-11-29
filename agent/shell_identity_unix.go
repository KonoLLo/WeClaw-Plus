//go:build !windows

package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

func newShellCommand(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", command)
}

func cleanShellEnv(home, username string) []string {
	if home == "" {
		home = "/tmp"
	}
	return []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=" + home,
		"USER=" + username,
		"LOGNAME=" + username,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"TZ=UTC",
	}
}

func CleanShellEnv(home, username string) []string {
	return cleanShellEnv(home, username)
}

func configureShellIdentity(cmd *exec.Cmd, username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		// Running the model's shell as the daemon user is a privilege escalation
		// foot-gun: when the daemon runs as root that is unrestricted host access.
		if os.Geteuid() == 0 {
			return fmt.Errorf("server_shell.user 不能为空：root 运行时必须以低权限账号执行命令")
		}
		cmd.Env = cleanShellEnv(mustUserHome(), currentUsername())
		return nil
	}
	u, err := user.Lookup(username)
	if err != nil {
		return fmt.Errorf("server_shell.user %q 不存在：%w", username, err)
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return fmt.Errorf("server_shell.user %q 的 UID 无效：%w", username, err)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return fmt.Errorf("server_shell.user %q 的 GID 无效：%w", username, err)
	}
	if uid == 0 {
		return fmt.Errorf("server_shell.user 不能是 root")
	}
	if u.HomeDir == "" || u.HomeDir == "/" {
		return fmt.Errorf("server_shell.user %q 没有可用的 HOME", username)
	}
	info, err := os.Stat(u.HomeDir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("server_shell.user %q 的 HOME 不存在或不是目录：%s", username, u.HomeDir)
	}
	if os.Geteuid() == 0 {
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.Credential = &syscall.Credential{
			Uid:    uint32(uid),
			Gid:    uint32(gid),
			Groups: []uint32{uint32(gid)},
		}
	} else if uint32(uid) != uint32(os.Geteuid()) {
		return fmt.Errorf("当前进程不是 root，无法切换到 server_shell.user %q", username)
	}
	cmd.Dir = u.HomeDir
	cmd.Env = cleanShellEnv(u.HomeDir, u.Username)
	return nil
}

func configureShellProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
}

func PrepareShellDirectory(username, path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("目录路径为空")
	}
	username = strings.TrimSpace(username)
	if username != "" {
		u, err := user.Lookup(username)
		if err != nil {
			return fmt.Errorf("server_shell.user %q 不存在：%w", username, err)
		}
		uid, err := strconv.ParseUint(u.Uid, 10, 32)
		if err != nil {
			return err
		}
		gid, err := strconv.ParseUint(u.Gid, 10, 32)
		if err != nil {
			return err
		}
		if uid == 0 {
			return fmt.Errorf("server_shell.user 不能是 root")
		}
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("目录不存在、不是目录或是软链：%s", path)
		}
		if os.Geteuid() == 0 {
			if err := os.Chown(path, int(uid), int(gid)); err != nil {
				return err
			}
		} else if uint32(uid) != uint32(os.Geteuid()) {
			return fmt.Errorf("当前进程不是 root，无法授权目录给 %q", username)
		}
		return nil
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
	return cleanShellEnv("/root", "root")
}

func mustUserHome() string {
	home, _ := os.UserHomeDir()
	return home
}

func currentUsername() string {
	u, _ := user.Current()
	if u == nil {
		return ""
	}
	return u.Username
}
