package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// fakeHome 把 weclawDir() 指到临时目录，避免测试写到真实 ~/.weclaw。
// Windows 的 os.UserHomeDir 取 USERPROFILE，Linux/macOS 取 HOME，两者都盖。
func fakeHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	return dir
}

var apiTokenPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// 针 1：缺 token 时自动生成、落盘、可复用。摘掉 ensureAPIToken 的接线＝本针红。
func TestEnsureAPITokenAutoProvisions(t *testing.T) {
	fakeHome(t)
	t.Setenv("WECLAW_API_TOKEN", "")

	if err := ensureAPIToken(); err != nil {
		t.Fatal(err)
	}
	first := os.Getenv("WECLAW_API_TOKEN")
	if !apiTokenPattern.MatchString(first) {
		t.Fatalf("令牌应为 40 位小写十六进制，实际 %q", first)
	}
	data, err := os.ReadFile(apiTokenFile())
	if err != nil {
		t.Fatalf("令牌未落盘：%v", err)
	}
	if strings.TrimSpace(string(data)) != first {
		t.Fatalf("落盘值与环境值不一致：file=%q env=%q", strings.TrimSpace(string(data)), first)
	}
	if _, err := hex.DecodeString(first); err != nil {
		t.Fatalf("令牌不是合法十六进制：%v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(apiTokenFile())
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("令牌文件权限应为 0600，实际 %v", info.Mode().Perm())
		}
	}

	// 第二次启动必须复用同一个令牌，否则 systemd 与手动启动会各执一词。
	t.Setenv("WECLAW_API_TOKEN", "")
	if err := ensureAPIToken(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("WECLAW_API_TOKEN") != first {
		t.Fatalf("令牌应复用已落盘值，实际重新生成为 %q", os.Getenv("WECLAW_API_TOKEN"))
	}
}

// 针 2：硬配额失败降为中文告警，不再终止启动。
// 期望值取 12-09 新机实测的 setquota 原文（台账 §四六八.8）。
func TestReconcileHardQuotasDegradesToWarning(t *testing.T) {
	restoreApplicable := hardQuotaApplicable
	restoreList := hardQuotaListAccounts
	restoreEnsure := hardQuotaEnsureUser
	restoreApply := hardQuotaApply
	t.Cleanup(func() {
		hardQuotaApplicable = restoreApplicable
		hardQuotaListAccounts = restoreList
		hardQuotaEnsureUser = restoreEnsure
		hardQuotaApply = restoreApply
	})
	hardQuotaApplicable = func() bool { return true }

	accounts := []store.Account{{ID: 1, Status: "active"}}
	hardQuotaListAccounts = func(*store.DB) ([]store.Account, error) { return accounts, nil }
	hardQuotaEnsureUser = func(int64) error { return nil }
	setquotaErr := errors.New(`setquota: Cannot open quotafile //aquota.user: No such file or directory`)
	hardQuotaApply = func(*storage.Manager, int64) error { return setquotaErr }

	warn := ReconcileHardQuotas(&store.DB{}, &storage.Manager{})
	if warn == "" {
		t.Fatal("配额失败必须返回告警文案，不得静默")
	}
	if !strings.Contains(warn, "账号 1 的磁盘硬配额未生效") {
		t.Fatalf("告警缺少账号归属： %q", warn)
	}
	if !strings.Contains(warn, "quotacheck -ugm /") || !strings.Contains(warn, "quotaon -av") {
		t.Fatalf("告警必须给出可执行的启用步骤： %q", warn)
	}
	if !strings.Contains(warn, setquotaErr.Error()) {
		t.Fatalf("告警应保留底层原文供排障： %q", warn)
	}

	// 配额生效＝空串（调用方据此不打印）。
	hardQuotaApply = func(*storage.Manager, int64) error { return nil }
	if got := ReconcileHardQuotas(&store.DB{}, &storage.Manager{}); got != "" {
		t.Fatalf("配额生效应返回空串，实际 %q", got)
	}

	// 非活跃账号不该被下发配额。
	calls := 0
	hardQuotaListAccounts = func(*store.DB) ([]store.Account, error) {
		return []store.Account{{ID: 2, Status: "disabled"}}, nil
	}
	hardQuotaApply = func(*storage.Manager, int64) error { calls++; return nil }
	if got := ReconcileHardQuotas(&store.DB{}, &storage.Manager{}); got != "" || calls != 0 {
		t.Fatalf("停用账号不应下发配额：warn=%q calls=%d", got, calls)
	}

	// 平台不适用＝空串，且不得触碰数据库。
	hardQuotaApplicable = func() bool { return false }
	hardQuotaListAccounts = func(*store.DB) ([]store.Account, error) {
		t.Fatal("非 Linux 不得读取账号表")
		return nil, nil
	}
	if got := ReconcileHardQuotas(&store.DB{}, &storage.Manager{}); got != "" {
		t.Fatalf("非 Linux 应返回空串，实际 %q", got)
	}
}

// 针 4：接线锚点。这几处改动只体现在"调用点的形态"上，跑不到单测的运行时，
// 因此按闸门②口径直接钉源码：把接线拆回原样（return err / 少调用）本针即红。
func TestFirstRunWiringAnchors(t *testing.T) {
	startSrc, err := os.ReadFile("start.go")
	if err != nil {
		t.Fatal(err)
	}
	wireSrc, err := os.ReadFile("wire.go")
	if err != nil {
		t.Fatal(err)
	}
	quotaStart := strings.Index(string(startSrc), `if warn := ReconcileHardQuotas(appStore, accountStorage); warn != "" {`)
	if quotaStart < 0 {
		t.Fatal("启动路径里找不到硬配额降级分支＝接线被拆")
	}
	quotaBlock := string(startSrc)[quotaStart : quotaStart+160]
	if !strings.Contains(quotaBlock, `log.Printf("[quota] %s", warn)`) || strings.Contains(quotaBlock, "return err") {
		t.Fatalf("硬配额必须降为告警而不是终止启动： %q", quotaBlock)
	}
	if !strings.Contains(string(wireSrc), "if err := ensureAPIToken(); err != nil {") {
		t.Fatal("buildApp 未调用 ensureAPIToken＝全新机仍会拒绝启动")
	}
	if strings.Contains(string(wireSrc), "requireAPIToken") || strings.Contains(string(startSrc), "func requireAPIToken") {
		t.Fatal("旧的拒绝式 token 闸门必须删除，不许双入口")
	}
	abortStart := strings.Index(string(startSrc), "defer func() { logStartupAbort(err) }()")
	if abortStart < 0 {
		t.Fatal("runStart 未把终止错误写进日志＝秒退继续零痕迹")
	}
	if !strings.Contains(string(startSrc[:abortStart]), "func runStart(cmd *cobra.Command, args []string) (err error)") {
		t.Fatal("runStart 必须用具名返回值 err，否则启动中止写不进日志")
	}
}

// 针 3：终止启动的错误必须进 weclaw.log，而不是只打 stderr。
func TestLogStartupAbortWritesLog(t *testing.T) {
	restore := log.Writer()
	t.Cleanup(func() { log.SetOutput(restore) })

	var buf bytes.Buffer
	log.SetOutput(&buf)
	logStartupAbort(nil)
	if buf.Len() != 0 {
		t.Fatalf("无错误时不该写日志，实际 %q", buf.String())
	}
	logStartupAbort(errors.New("初始化日志轮转失败：permission denied"))
	got := buf.String()
	if !strings.Contains(got, "[start] 启动中止：初始化日志轮转失败：permission denied") {
		t.Fatalf("缺少中文启动中止行： %q", got)
	}
}
