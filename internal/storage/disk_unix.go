//go:build unix

package storage

import "syscall"

func diskFree(path string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return availableBytes(uint64(stat.Bavail), uint64(stat.Bsize))
}
