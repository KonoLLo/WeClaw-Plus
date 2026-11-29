package storage

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type testQuotaSource struct {
	configured int64
	isAdmin    bool
	err        error
}

func (s testQuotaSource) StorageQuota(int64) (int64, bool, error) {
	return s.configured, s.isAdmin, s.err
}

func TestCheckWriteCleansExpiredDataBeforeRejecting(t *testing.T) {
	dir := t.TempDir()
	m := Manager{RootParent: dir, HomeParent: filepath.Join(dir, "homes"), QuotaSource: testQuotaSource{configured: 10}}
	root := m.AccountRoot(1)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "expired")
	if err := os.WriteFile(path, []byte("12345678901"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleaned := false
	m.OnExceeded = func(int64) error {
		cleaned = true
		return os.Remove(path)
	}
	if err := m.CheckWrite(1, 1); err != nil {
		t.Fatalf("write rejected after cleanup: %v", err)
	}
	if !cleaned {
		t.Fatal("quota cleanup callback was not called")
	}
}

func TestUsageIncludesSharedFilesWithoutDoubleCounting(t *testing.T) {
	dir := t.TempDir()
	m := Manager{RootParent: dir, HomeParent: filepath.Join(dir, "homes")}
	root := m.AccountRoot(1)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "inside")
	if err := os.WriteFile(inside, []byte("1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(dir, "shared")
	if err := os.WriteFile(shared, []byte("123456"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.SharedFiles = func(int64) ([]string, error) { return []string{inside, shared, shared}, nil }
	used, err := m.Usage(1)
	if err != nil || used != 10 {
		t.Fatalf("usage=%d err=%v, want 10", used, err)
	}
}

func TestQuotaDefaultsAndOverrides(t *testing.T) {
	tests := []struct {
		name       string
		source     QuotaSource
		configured int64
		isAdmin    bool
		want       int64
	}{
		{name: "未配置来源使用普通配额", want: DefaultUserQuotaBytes},
		{name: "管理员默认配额", source: testQuotaSource{isAdmin: true}, want: DefaultAdminQuotaBytes},
		{name: "普通用户默认配额", source: testQuotaSource{}, want: DefaultUserQuotaBytes},
		{name: "正数覆盖管理员配额", source: testQuotaSource{configured: 123, isAdmin: true}, want: 123},
		{name: "正数覆盖普通配额", source: testQuotaSource{configured: 456}, want: 456},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manager := Manager{QuotaSource: test.source}
			got, err := manager.quotaBytes(1)
			if err != nil {
				t.Fatalf("读取配额失败：%v", err)
			}
			if got != test.want {
				t.Fatalf("配额为 %d，期望 %d", got, test.want)
			}
		})
	}
}

func TestAccountPathsUseDefaults(t *testing.T) {
	manager := Manager{}
	if got, want := manager.AccountRoot(42), filepath.Join(DefaultRootParent, "account-42"); got != want {
		t.Fatalf("账号工作目录为 %q，期望 %q", got, want)
	}
	if got, want := manager.AccountHome(42), filepath.Join(DefaultHomeParent, "weclaw42"); got != want {
		t.Fatalf("账号主目录为 %q，期望 %q", got, want)
	}
	if manager.AccountRoot(0) != "" || manager.AccountHome(-1) != "" {
		t.Fatal("无效账号编号应返回空目录路径")
	}
}

func TestEnsureAccountDirs(t *testing.T) {
	base := t.TempDir()
	manager := Manager{
		RootParent: filepath.Join(base, "数据", "vibework"),
		HomeParent: filepath.Join(base, "主目录"),
	}
	if err := manager.EnsureAccountDirs(7); err != nil {
		t.Fatalf("创建账号目录失败：%v", err)
	}
	for _, path := range []string{manager.AccountRoot(7), manager.AccountHome(7)} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("读取账号目录失败：%v", err)
		}
		if !info.IsDir() {
			t.Fatalf("账号目录 %s 不是目录", path)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
			t.Fatalf("账号目录 %s 权限为 %o，期望 700", path, info.Mode().Perm())
		}
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(manager.AccountRoot(7), 0o755); err != nil {
			t.Fatalf("修改目录权限失败：%v", err)
		}
		if err := manager.EnsureAccountDirs(7); err != nil {
			t.Fatalf("重复创建账号目录失败：%v", err)
		}
		info, err := os.Stat(manager.AccountRoot(7))
		if err != nil {
			t.Fatalf("读取账号目录失败：%v", err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("重复创建后权限为 %o，期望 700", info.Mode().Perm())
		}
	}
}

func TestUsageDeduplicatesOverlappingRoots(t *testing.T) {
	base := t.TempDir()
	rootParent := filepath.Join(base, "root")
	manager := Manager{
		RootParent: rootParent,
		HomeParent: filepath.Join(rootParent, "account-9", "嵌套"),
	}
	if err := manager.EnsureAccountDirs(9); err != nil {
		t.Fatalf("创建账号目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(manager.AccountRoot(9), "工作文件"), []byte("abc"), 0o600); err != nil {
		t.Fatalf("写入工作文件失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(manager.AccountHome(9), "主目录文件"), []byte("12345"), 0o600); err != nil {
		t.Fatalf("写入主目录文件失败：%v", err)
	}
	got, err := manager.Usage(9)
	if err != nil {
		t.Fatalf("统计用量失败：%v", err)
	}
	if got != 8 {
		t.Fatalf("统计用量为 %d，期望 8（重叠根目录不能重复统计）", got)
	}
}

func TestUsageDoesNotFollowSymlinks(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "外部文件")
	if err := os.WriteFile(outsideFile, make([]byte, 4096), 0o600); err != nil {
		t.Fatalf("写入外部文件失败：%v", err)
	}

	manager := Manager{
		RootParent: filepath.Join(base, "root"),
		HomeParent: filepath.Join(base, "home"),
	}
	if err := manager.EnsureAccountDirs(3); err != nil {
		t.Fatalf("创建账号目录失败：%v", err)
	}
	insideFile := filepath.Join(manager.AccountRoot(3), "内部文件")
	if err := os.WriteFile(insideFile, []byte("1234567"), 0o600); err != nil {
		t.Fatalf("写入内部文件失败：%v", err)
	}
	if err := os.Symlink(outside, filepath.Join(manager.AccountRoot(3), "目录软链接")); err != nil {
		t.Skipf("当前环境不能创建目录软链接：%v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(manager.AccountHome(3), "文件软链接")); err != nil {
		t.Skipf("当前环境不能创建文件软链接：%v", err)
	}

	got, err := manager.Usage(3)
	if err != nil {
		t.Fatalf("统计用量失败：%v", err)
	}
	if got != 7 {
		t.Fatalf("统计用量为 %d，期望 7（不能跟随软链接）", got)
	}
}

func TestUsageMissingRoots(t *testing.T) {
	manager := Manager{RootParent: t.TempDir(), HomeParent: t.TempDir()}
	got, err := manager.Usage(1)
	if err != nil {
		t.Fatalf("不存在的账号目录应按零用量处理：%v", err)
	}
	if got != 0 {
		t.Fatalf("不存在目录的用量为 %d，期望 0", got)
	}
}

func TestUsageReportsPermissionErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 权限语义不适用于本测试")
	}
	manager := Manager{RootParent: t.TempDir(), HomeParent: t.TempDir()}
	if err := manager.EnsureAccountDirs(1); err != nil {
		t.Fatalf("创建账号目录失败：%v", err)
	}
	if err := os.Chmod(manager.AccountRoot(1), 0); err != nil {
		t.Fatalf("修改目录权限失败：%v", err)
	}
	defer func() {
		if err := os.Chmod(manager.AccountRoot(1), 0o700); err != nil {
			t.Errorf("恢复目录权限失败：%v", err)
		}
	}()
	if _, err := manager.Usage(1); err == nil {
		t.Skip("当前用户仍可读取无权限目录")
	} else if !strings.Contains(err.Error(), "失败") {
		t.Fatalf("权限错误缺少中文说明：%v", err)
	}
}

func TestCheckWriteAccountQuota(t *testing.T) {
	base := t.TempDir()
	free, err := DiskFree(base)
	if err != nil {
		t.Fatalf("查询磁盘可用空间失败：%v", err)
	}
	if free < 5 {
		t.Skip("磁盘可用空间不足以运行配额测试")
	}
	manager := Manager{
		RootParent:   filepath.Join(base, "root"),
		HomeParent:   filepath.Join(base, "home"),
		ReserveBytes: 1,
		QuotaSource:  testQuotaSource{configured: 4},
	}
	if err := manager.EnsureAccountDirs(1); err != nil {
		t.Fatalf("创建账号目录失败：%v", err)
	}
	if err := os.WriteFile(filepath.Join(manager.AccountRoot(1), "已用文件"), []byte("abc"), 0o600); err != nil {
		t.Fatalf("写入测试文件失败：%v", err)
	}
	if err := manager.CheckWrite(1, 1); err != nil {
		t.Fatalf("恰好达到配额时不应拒绝：%v", err)
	}
	err = manager.CheckWrite(1, 2)
	if !errors.Is(err, ErrAccountQuotaExceeded) {
		t.Fatalf("账号超限错误为 %v，期望 ErrAccountQuotaExceeded", err)
	}
}

func TestCheckWriteDiskReserve(t *testing.T) {
	base := t.TempDir()
	free, err := DiskFree(base)
	if err != nil {
		t.Fatalf("查询磁盘可用空间失败：%v", err)
	}
	reserve := int64(math.MaxInt64)
	if free == math.MaxInt64 {
		reserve = free
	}
	manager := Manager{
		RootParent:   filepath.Join(base, "root"),
		HomeParent:   filepath.Join(base, "home"),
		ReserveBytes: reserve,
		QuotaSource:  testQuotaSource{configured: math.MaxInt64},
	}
	err = manager.CheckWrite(1, 1)
	if !errors.Is(err, ErrDiskReserveInsufficient) {
		t.Fatalf("数据盘预留不足错误为 %v，期望 ErrDiskReserveInsufficient", err)
	}
}

func TestCheckWriteReportsUsageFailure(t *testing.T) {
	base := t.TempDir()
	manager := Manager{
		RootParent:  base,
		HomeParent:  filepath.Join(base, "home"),
		QuotaSource: testQuotaSource{configured: math.MaxInt64},
	}
	if err := os.WriteFile(manager.AccountRoot(1), []byte("不是目录"), 0o600); err != nil {
		t.Fatalf("创建测试文件失败：%v", err)
	}
	err := manager.CheckWrite(1, 0)
	if !errors.Is(err, ErrUsageStatisticsFailed) {
		t.Fatalf("统计失败错误为 %v，期望 ErrUsageStatisticsFailed", err)
	}
}

func TestCheckWriteRejectsNegativeBytes(t *testing.T) {
	manager := Manager{}
	if err := manager.CheckWrite(1, -1); err == nil {
		t.Fatal("负数写入字节数应报错")
	}
}

func TestDiskFreeFindsExistingParent(t *testing.T) {
	base := t.TempDir()
	missing := filepath.Join(base, "不存在", "更深层", "数据文件")
	free, err := DiskFree(missing)
	if err != nil {
		t.Fatalf("查询不存在路径的磁盘空间失败：%v", err)
	}
	if free < 0 {
		t.Fatalf("磁盘可用空间为负数：%d", free)
	}
	if _, err := DiskFree(""); err == nil {
		t.Fatal("空磁盘路径应报错")
	}
}
