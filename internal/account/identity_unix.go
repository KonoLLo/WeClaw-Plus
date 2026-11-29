//go:build !windows

package account

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
)

// EnsureAccountUser provisions the immutable Unix identity for one account.
// It fails closed when a non-root process cannot create the requested user.
func EnsureAccountUser(accountID int64) error {
	username := AccountUsername(accountID)
	home := AccountHome(accountID)
	if username == "" {
		return fmt.Errorf("账号编号无效")
	}
	u, err := user.Lookup(username)
	if err != nil {
		if os.Geteuid() != 0 {
			return fmt.Errorf("需要 root 创建账号用户 %s：%w", username, err)
		}
		cmd := exec.Command("useradd", "--system", "--user-group", "--create-home", "--home-dir", home, "--shell", "/bin/sh", username)
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("创建账号用户 %s 失败：%w %s", username, err, output)
		}
		u, err = user.Lookup(username)
		if err != nil {
			return fmt.Errorf("读取新账号用户 %s 失败：%w", username, err)
		}
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil || uid == 0 {
		return fmt.Errorf("账号用户 %s 的 UID 无效或为 root", username)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return fmt.Errorf("账号用户 %s 的 GID 无效：%w", username, err)
	}
	if u.HomeDir != home {
		return fmt.Errorf("账号用户 %s 的 HOME 应为 %s，实际为 %s", username, home, u.HomeDir)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(home, int(uid), int(gid)); err != nil {
			return err
		}
	}
	if err := os.Chmod(home, 0o700); err != nil {
		return err
	}
	root := AccountRoot(accountID)
	parent := filepath.Dir(root)
	if err := os.MkdirAll(parent, 0o711); err != nil {
		return err
	}
	parentInfo, err := os.Lstat(parent)
	if err != nil || !parentInfo.IsDir() || parentInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("账号根目录父路径不是普通目录：%s", parent)
	}
	if err := os.Chmod(parent, 0o711); err != nil {
		return err
	}
	for _, name := range []string{"shell", "files", "projects"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			return err
		}
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(root, int(uid), int(gid)); err != nil {
			return err
		}
		for _, name := range []string{"shell", "files", "projects"} {
			if err := os.Chown(filepath.Join(root, name), int(uid), int(gid)); err != nil {
				return err
			}
		}
	}
	return os.Chmod(root, 0o700)
}
