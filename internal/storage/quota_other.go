//go:build !linux

package storage

import (
	"fmt"
	"runtime"
)

func ApplyHardQuota(string, int64, string) error {
	return fmt.Errorf("%s 不支持 Linux 文件系统硬配额", runtime.GOOS)
}
