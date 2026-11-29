// Package storage 提供账号目录、存储配额和数据盘预留空间检查。
package storage

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

const (
	DefaultRootParent   = "/home/vibework"
	DefaultHomeParent   = "/home"
	DefaultReserveBytes = int64(5 << 30)

	DefaultAdminQuotaBytes = int64(10 << 30)
	DefaultUserQuotaBytes  = int64(200 << 20)

	privateDirMode fs.FileMode = 0o700
)

var (
	// ErrAccountQuotaExceeded 表示账号已用空间与本次写入之和超过配额。
	ErrAccountQuotaExceeded = errors.New("账号配额不足")
	// ErrDiskReserveInsufficient 表示写入后数据盘可用空间低于预留值。
	ErrDiskReserveInsufficient = errors.New("数据盘预留空间不足")
	// ErrUsageStatisticsFailed 表示无法完成账号存储用量统计。
	ErrUsageStatisticsFailed = errors.New("存储用量统计失败")
)

// QuotaSource 返回账号配置的配额及管理员标记；配置值为零时使用默认配额。
type QuotaSource interface {
	StorageQuota(accountID int64) (configuredBytes int64, isAdmin bool, err error)
}

var checkWriteMu sync.Mutex

// Manager 管理账号存储目录和配额。零值 Manager 可直接使用。
type Manager struct {
	RootParent   string
	HomeParent   string
	ReserveBytes int64
	QuotaSource  QuotaSource
	SharedFiles  func(accountID int64) ([]string, error)
	OnExceeded   func(accountID int64) error
}

// AccountRoot 返回账号工作目录；无效账号编号返回空字符串。
func (m Manager) AccountRoot(accountID int64) string {
	if accountID <= 0 {
		return ""
	}
	return filepath.Join(m.rootParent(), "account-"+strconv.FormatInt(accountID, 10))
}

// AccountHome 返回账号主目录；无效账号编号返回空字符串。
func (m Manager) AccountHome(accountID int64) string {
	if accountID <= 0 {
		return ""
	}
	return filepath.Join(m.homeParent(), "weclaw"+strconv.FormatInt(accountID, 10))
}

// EnsureAccountDirs 创建账号工作目录和主目录，并将两者权限设为 0700。
func (m Manager) EnsureAccountDirs(accountID int64) error {
	if accountID <= 0 {
		return fmt.Errorf("账号编号无效")
	}
	for _, path := range []string{m.AccountRoot(accountID), m.AccountHome(accountID)} {
		if err := ensurePrivateDir(path); err != nil {
			return err
		}
	}
	return nil
}

// Usage 统计账号工作目录和主目录中普通文件的逻辑字节数，不跟随软链接。
// 不存在的目录按零用量处理，重叠的目录只统计一次。
func (m Manager) Usage(accountID int64) (int64, error) {
	if accountID <= 0 {
		return 0, fmt.Errorf("账号编号无效")
	}

	roots, err := usageRoots(m.AccountRoot(accountID), m.AccountHome(accountID))
	if err != nil {
		return 0, fmt.Errorf("整理账号目录路径失败：%w", err)
	}

	var total int64
	for _, root := range roots {
		used, err := walkUsage(root)
		if err != nil {
			return 0, err
		}
		if used > math.MaxInt64-total {
			return 0, fmt.Errorf("账号 %d 的存储用量超出可统计范围", accountID)
		}
		total += used
	}
	if m.SharedFiles != nil {
		paths, err := m.SharedFiles(accountID)
		if err != nil {
			return 0, fmt.Errorf("读取账号共享存储文件失败：%w", err)
		}
		shared, err := sharedFileUsage(paths, roots)
		if err != nil {
			return 0, err
		}
		if shared > math.MaxInt64-total {
			return 0, fmt.Errorf("账号 %d 的存储用量超出可统计范围", accountID)
		}
		total += shared
	}
	return total, nil
}

func (m Manager) Limit(accountID int64) (int64, error) {
	return m.quotaBytes(accountID)
}

func (m Manager) ApplyHardQuota(accountID int64) error {
	limit, err := m.Limit(accountID)
	if err != nil {
		return err
	}
	return ApplyHardQuota("weclaw"+strconv.FormatInt(accountID, 10), limit, m.rootParent())
}

// CheckWrite 检查本次写入是否同时满足账号配额和数据盘预留空间要求。
func (m Manager) CheckWrite(accountID int64, bytes int64) error {
	checkWriteMu.Lock()
	defer checkWriteMu.Unlock()
	return m.checkWrite(accountID, bytes)
}

func (m Manager) WriteWithQuota(accountID int64, bytes int64, write func() error) error {
	if write == nil {
		return fmt.Errorf("写入操作不能为空")
	}
	checkWriteMu.Lock()
	defer checkWriteMu.Unlock()
	if err := m.checkWrite(accountID, bytes); err != nil {
		return err
	}
	return write()
}

func (m Manager) checkWrite(accountID int64, bytes int64) error {
	if bytes < 0 {
		return fmt.Errorf("本次写入字节数不能为负数")
	}
	if accountID <= 0 {
		return fmt.Errorf("账号编号无效")
	}
	if m.ReserveBytes < 0 {
		return fmt.Errorf("数据盘预留空间不能为负数")
	}

	quota, err := m.quotaBytes(accountID)
	if err != nil {
		return err
	}
	used, err := m.Usage(accountID)
	if err != nil {
		return fmt.Errorf("%w：账号 %d：%w", ErrUsageStatisticsFailed, accountID, err)
	}
	if used > quota || bytes > quota-used {
		if m.OnExceeded != nil {
			if err := m.OnExceeded(accountID); err != nil {
				return fmt.Errorf("清理账号 %d 过期数据失败：%w", accountID, err)
			}
			used, err = m.Usage(accountID)
			if err != nil {
				return fmt.Errorf("%w：清理后账号 %d：%w", ErrUsageStatisticsFailed, accountID, err)
			}
		}
		if used <= quota && bytes <= quota-used {
			return m.checkDiskReserve(bytes)
		}
		return fmt.Errorf("%w：账号 %d 已用 %d 字节，本次写入 %d 字节，配额 %d 字节",
			ErrAccountQuotaExceeded, accountID, used, bytes, quota)
	}

	return m.checkDiskReserve(bytes)
}

func (m Manager) checkDiskReserve(bytes int64) error {
	free, err := DiskFree(m.rootParent())
	if err != nil {
		return err
	}
	reserve := m.ReserveBytes
	if reserve == 0 {
		reserve = DefaultReserveBytes
	}
	if bytes > free {
		return fmt.Errorf("%w：数据盘可用 %d 字节，本次写入 %d 字节，需预留 %d 字节",
			ErrDiskReserveInsufficient, free, bytes, reserve)
	}
	if remaining := free - bytes; remaining < reserve {
		return fmt.Errorf("%w：本次写入 %d 字节后可用 %d 字节，需预留 %d 字节",
			ErrDiskReserveInsufficient, bytes, remaining, reserve)
	}
	return nil
}

// DiskFree 返回路径所在数据盘可供当前调用者使用的字节数。
// 路径不存在时，自动查询最近存在的父目录。
func DiskFree(path string) (int64, error) {
	if path == "" {
		return 0, fmt.Errorf("磁盘路径不能为空")
	}
	candidate, err := filepath.Abs(path)
	if err != nil {
		return 0, fmt.Errorf("解析磁盘路径 %s 失败：%w", path, err)
	}

	for {
		info, statErr := os.Stat(candidate)
		if statErr == nil {
			if !info.IsDir() {
				parent := filepath.Dir(candidate)
				if parent != candidate {
					candidate = parent
					continue
				}
			}
			free, freeErr := diskFree(candidate)
			if freeErr != nil {
				return 0, fmt.Errorf("查询数据盘 %s 可用空间失败：%w", candidate, freeErr)
			}
			return free, nil
		}
		if !errors.Is(statErr, fs.ErrNotExist) {
			return 0, fmt.Errorf("检查磁盘路径 %s 失败：%w", candidate, statErr)
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return 0, fmt.Errorf("未找到磁盘路径 %s 及其可用的父目录", path)
		}
		candidate = parent
	}
}

func (m Manager) rootParent() string {
	if m.RootParent == "" {
		return DefaultRootParent
	}
	return m.RootParent
}

func (m Manager) homeParent() string {
	if m.HomeParent == "" {
		return DefaultHomeParent
	}
	return m.HomeParent
}

func (m Manager) quotaBytes(accountID int64) (int64, error) {
	if accountID <= 0 {
		return 0, fmt.Errorf("账号编号无效")
	}
	if m.QuotaSource == nil {
		return DefaultUserQuotaBytes, nil
	}
	configured, isAdmin, err := m.QuotaSource.StorageQuota(accountID)
	if err != nil {
		return 0, fmt.Errorf("读取账号 %d 存储配额失败：%w", accountID, err)
	}
	if configured < 0 {
		return 0, fmt.Errorf("账号 %d 的存储配额不能为负数", accountID)
	}
	if configured > 0 {
		return configured, nil
	}
	if isAdmin {
		return DefaultAdminQuotaBytes, nil
	}
	return DefaultUserQuotaBytes, nil
}

func ensurePrivateDir(path string) error {
	if path == "" {
		return fmt.Errorf("账号目录路径不能为空")
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("账号目录 %s 不能是软链接", path)
		}
		if !info.IsDir() {
			return fmt.Errorf("账号目录 %s 不是目录", path)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("检查账号目录 %s 失败：%w", path, err)
	}

	if err := os.MkdirAll(path, privateDirMode); err != nil {
		return fmt.Errorf("创建账号目录 %s 失败：%w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("检查账号目录 %s 失败：%w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("账号目录 %s 不是普通目录", path)
	}
	if err := os.Chmod(path, privateDirMode); err != nil {
		return fmt.Errorf("设置账号目录 %s 权限失败：%w", path, err)
	}
	return nil
}

func usageRoots(paths ...string) ([]string, error) {
	roots := make([]string, 0, len(paths))
	for _, path := range paths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		absolute = filepath.Clean(absolute)
		roots = append(roots, absolute)
	}

	unique := make([]string, 0, len(roots))
	for _, root := range roots {
		redundant := false
		for _, kept := range unique {
			if pathWithin(kept, root) {
				redundant = true
				break
			}
		}
		if redundant {
			continue
		}
		keptRoots := unique[:0]
		for _, kept := range unique {
			if !pathWithin(root, kept) {
				keptRoots = append(keptRoots, kept)
			}
		}
		unique = append(keptRoots, root)
	}
	return unique, nil
}

func pathWithin(parent, child string) bool {
	if runtime.GOOS == "windows" {
		parent = strings.ToLower(parent)
		child = strings.ToLower(child)
	}
	relative, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." &&
		!strings.HasPrefix(relative, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(relative))
}

func walkUsage(root string) (int64, error) {
	info, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("检查账号目录 %s 失败：%w", root, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, nil
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("账号目录 %s 不是目录", root)
	}

	var total int64
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("统计账号目录 %s 失败：%w", path, walkErr)
		}
		if entry.Type()&os.ModeSymlink != 0 || entry.IsDir() {
			return nil
		}
		entryInfo, err := entry.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("读取文件 %s 信息失败：%w", path, err)
		}
		if !entryInfo.Mode().IsRegular() {
			return nil
		}
		if entryInfo.Size() > math.MaxInt64-total {
			return fmt.Errorf("账号目录 %s 的存储用量超出可统计范围", root)
		}
		total += entryInfo.Size()
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

func sharedFileUsage(paths []string, roots []string) (int64, error) {
	seen := make(map[string]struct{}, len(paths))
	var total int64
	for _, path := range paths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return 0, fmt.Errorf("解析共享存储路径失败：%w", err)
		}
		absolute = filepath.Clean(absolute)
		key := absolute
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		insideAccountRoot := false
		for _, root := range roots {
			if pathWithin(root, absolute) {
				insideAccountRoot = true
				break
			}
		}
		if insideAccountRoot {
			continue
		}
		info, err := os.Lstat(absolute)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("读取共享存储文件 %s 失败：%w", absolute, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > math.MaxInt64-total {
			return 0, fmt.Errorf("共享存储用量超出可统计范围")
		}
		total += info.Size()
	}
	return total, nil
}

func availableBytes(available, unit uint64) (int64, error) {
	if unit == 0 || available > uint64(math.MaxInt64)/unit {
		return 0, fmt.Errorf("磁盘可用空间超出可表示范围")
	}
	return int64(available * unit), nil
}
