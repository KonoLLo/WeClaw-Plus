//go:build !windows

package messaging

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/fastclaw-ai/weclaw/agent"
)

func chownWorkspacePath(path, username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil
	}
	u, err := user.Lookup(username)
	if err != nil {
		return err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return err
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return err
	}
	return filepath.WalkDir(path, func(current string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		return os.Chown(current, int(uid), int(gid))
	})
}

func chownWorkspaceFile(file *os.File, username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil
	}
	u, err := user.Lookup(username)
	if err != nil {
		return err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return err
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return err
	}
	return file.Chown(int(uid), int(gid))
}

func configureWorkspaceCommand(cmd *exec.Cmd, username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		cmd.Env = append(agent.CleanShellEnv("", ""),
			"GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat", "NO_COLOR=1", "TERM=dumb", "CLICOLOR=0")
		return nil
	}
	u, err := user.Lookup(username)
	if err != nil {
		return err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return err
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if os.Geteuid() == 0 {
		cmd.SysProcAttr.Setpgid = true
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{uint32(gid)}}
	} else if uint32(os.Geteuid()) != uint32(uid) {
		return fmt.Errorf("当前进程不是 root，无法切换到低权限用户 %q", username)
	}
	cmd.Env = agent.CleanShellEnv(u.HomeDir, u.Username)
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return nil
}
