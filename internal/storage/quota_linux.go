//go:build linux

package storage

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var usernamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]*[$]?$`)
var runSetQuota = func(username string, softKiB, hardKiB int64, mountPoint string) error {
	cmd := exec.Command("setquota", "-u", username, strconv.FormatInt(softKiB, 10), strconv.FormatInt(hardKiB, 10), "0", "0", mountPoint)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("setquota 失败：%w：%s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func ApplyHardQuota(username string, quotaBytes int64, mountPoint string) error {
	username = strings.TrimSpace(username)
	if !usernamePattern.MatchString(username) {
		return errors.New("硬配额用户名无效")
	}
	if quotaBytes <= 0 {
		return errors.New("硬配额必须大于 0")
	}
	resolved, err := quotaMountPoint(mountPoint)
	if err != nil {
		return err
	}
	hardKiB := (quotaBytes + 1023) / 1024
	softKiB := hardKiB * 9 / 10
	if softKiB < 1 {
		softKiB = 1
	}
	return runSetQuota(username, softKiB, hardKiB, resolved)
}

func quotaMountPoint(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("解析硬配额路径失败：%w", err)
	}
	candidate := absolute
	for {
		if _, err := os.Stat(candidate); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("检查硬配额路径失败：%w", err)
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return "", errors.New("硬配额路径及其父目录均不存在")
		}
		candidate = parent
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", fmt.Errorf("读取挂载信息失败：%w", err)
	}
	best := ""
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mount := decodeMountPath(fields[4])
		if pathWithin(mount, candidate) && len(mount) > len(best) {
			best = mount
		}
	}
	if best == "" {
		return "", fmt.Errorf("路径 %s 没有可用挂载点", path)
	}
	return best, nil
}

func decodeMountPath(value string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(value)
}
