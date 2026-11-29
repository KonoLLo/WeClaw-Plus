//go:build linux

package agent

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var sandboxProbe = struct {
	sync.Once
	path string
	err  error
}{}

// sandboxBinary returns the bubblewrap path once, or an error when the host
// cannot provide a working sandbox.
func sandboxBinary() (string, error) {
	sandboxProbe.Do(func() {
		path, err := exec.LookPath("bwrap")
		if err != nil {
			sandboxProbe.err = fmt.Errorf("未安装 bubblewrap（bwrap）：%w", err)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := exec.CommandContext(ctx, path, "--version").Run(); err != nil {
			sandboxProbe.err = fmt.Errorf("bwrap 自检失败：%w", err)
			return
		}
		sandboxProbe.path = path
	})
	return sandboxProbe.path, sandboxProbe.err
}

func sandboxSupported() bool {
	_, err := sandboxBinary()
	return err == nil
}

// applyShellSandbox rewrites cmd to run the shell inside bubblewrap. The
// command string is passed unchanged as `sh -c`; the sandbox only changes
// which host paths and capabilities the shell can touch.
func applyShellSandbox(cmd *exec.Cmd, command string) error {
	bwrap, err := sandboxBinary()
	if err != nil {
		return err
	}
	workDir, err := filepath.Abs(cmd.Dir)
	if err != nil {
		return fmt.Errorf("沙箱工作区无效：%w", err)
	}
	if workDir == string(filepath.Separator) {
		return fmt.Errorf("沙箱工作区不能是根目录")
	}
	if info, statErr := os.Stat(workDir); statErr != nil || !info.IsDir() {
		return fmt.Errorf("沙箱工作区不存在或不是目录：%s", workDir)
	}
	username := shellEnvValue(cmd.Env, "USER")
	homeDir := sandboxHome(username, workDir)
	dirs := make([]string, 0, len(sandboxSystemDirs))
	for _, dir := range sandboxSystemDirs {
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			dirs = append(dirs, dir)
		}
	}
	args := buildShellSandboxArgs(workDir, homeDir, username, dirs, command)
	cmd.Path = bwrap
	cmd.Args = append([]string{bwrap}, args...)
	cmd.Env = sandboxProcessEnv(homeDir, username)
	cmd.Dir = workDir
	return nil
}

// sandboxHome keeps caches and dotfiles inside the account home so the sandbox
// never has to bind the project tree twice. Unusable homes fall back to the
// writable /tmp tmpfs, which only costs cache persistence.
func sandboxHome(username, workDir string) string {
	username = strings.TrimSpace(username)
	if username != "" {
		if u, err := user.Lookup(username); err == nil {
			home := strings.TrimSpace(u.HomeDir)
			if home != "" && home != string(filepath.Separator) {
				if info, statErr := os.Stat(home); statErr == nil && info.IsDir() {
					if err := ensureSandboxWritable(home); err != nil {
						log.Printf("[shell] 沙箱 HOME 不可写，回退 /tmp：%v", err)
					} else {
						return home
					}
				}
			}
		}
	}
	log.Printf("[shell] 沙箱未绑定用户 HOME（user=%q work=%q），使用 /tmp", username, workDir)
	return "/tmp"
}

// ensureSandboxWritable verifies the account home accepts a probe file. The
// daemon may be non-root or root; either way the write happens as the target
// identity because bubblewrap later drops to the account UID.
func ensureSandboxWritable(dir string) error {
	probe := filepath.Join(dir, ".weclaw-sandbox-probe")
	file, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_ = file.Close()
	return os.Remove(probe)
}

func sandboxProcessEnv(homeDir, username string) []string {
	if homeDir == "" {
		homeDir = "/tmp"
	}
	if username == "" {
		username = "nobody"
	}
	return cleanShellEnv(homeDir, username)
}
