package main

// 批 11：OS 身份供给的间接层（accountEnsureUser）断言。
//
// 背景：P4 在测试机实测，cmd 包 5 项人设装配测试在**非 root** 下 FAIL，根因全是
// `chmod /home/weclaw1: operation not permitted` —— 那是 account.EnsureAccountUser
// 在要特权。总把关 19:28 判「测试自己要求特权」是缺陷，root 能过不算修好。
//
// 修法：把这一步换成「在 t.TempDir() 里建目录」的夹具（见 wire_test.go 的
// useTempAccountIdentity），生产默认仍是 account.EnsureAccountUser。
// 本文件钉住两件事，防止间接层变成「未启用」开关：
//   1. 默认值必须是生产函数本身（不是 nil / 空实现）。
//   2. accountAgentBaseConfig 必须真的调用它，且传对该账号 ID。

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/account"
)

// 钉住间接层的默认值：不得被换成空实现（否则生产侧 OS 身份供给静默消失，
// 而测试因为自己装了夹具照样全绿 —— 那就是 A10 那种「摘线仍绿」）。
func TestAccountEnsureUserDefaultsToProduction(t *testing.T) {
	production := reflect.ValueOf(account.EnsureAccountUser).Pointer()
	current := reflect.ValueOf(accountEnsureUser).Pointer()
	if current != production {
		t.Fatal("accountEnsureUser 的默认值必须是 account.EnsureAccountUser（批 11 的间接层不得被换成空实现）")
	}
}

// 钉住调用点：accountAgentBaseConfig 必须以该账号 ID 调用 OS 身份供给。
//
// ⚠ 不使用 t.Skip：Windows 上生产实现（identity_windows.go 是 no-op）**本来就不调**
// 供给函数并直接返回 clone，这是真实平台差异不是环境故障 ⇒ 两个分支各断一条真断言。
func TestAccountAgentBaseConfigEnsureUserWiring(t *testing.T) {
	original := accountEnsureUser
	t.Cleanup(func() { accountEnsureUser = original })
	var seen []int64
	accountEnsureUser = func(accountID int64) error {
		seen = append(seen, accountID)
		return nil
	}

	cfg := &config.Config{Agents: map[string]config.AgentConfig{
		"gemini": {Type: "http", Model: "m", SystemPrompt: "全局-config-人设"},
	}}
	clone, err := accountAgentBaseConfig(cfg, 7, true)
	if err != nil || clone == nil {
		t.Fatalf("accountAgentBaseConfig 失败：clone=%v err=%v", clone, err)
	}

	if runtime.GOOS == "windows" {
		if len(seen) != 0 {
			t.Fatalf("Windows 上不得调用 OS 身份供给（identity_windows.go 是 no-op），实际调用 %v", seen)
		}
		return
	}
	if len(seen) != 1 || seen[0] != 7 {
		t.Fatalf("accountAgentBaseConfig 必须以 accountID=7 调用 OS 身份供给一次，实际 %v", seen)
	}
	// 供给成功后才写 ServerShell 身份字段（生产形状，纯字符串）。
	if want := account.AccountUsername(7); clone.ServerShell.User != want {
		t.Fatalf("ServerShell.User = %q, want %q", clone.ServerShell.User, want)
	}
	if want := filepath.Join(account.AccountRoot(7), "shell"); clone.ServerShell.WorkDir != want {
		t.Fatalf("ServerShell.WorkDir = %q, want %q", clone.ServerShell.WorkDir, want)
	}
	if !clone.ServerShell.AllowPrivileged {
		t.Fatal("admin=true 时 AllowPrivileged 必须为 true")
	}
}

// 钉住夹具真的被装上了：newWiringServices 必须把 OS 身份供给换成临时目录版本。
// 摘掉 useTempAccountIdentity(t) 这一行 ⇒ 本测试必红（否则「非 root Linux 会 FAIL」
// 这件事在本机 Windows 上永远看不见，等于把缺陷藏起来）。
func TestWiringServicesInstallsTempIdentity(t *testing.T) {
	production := reflect.ValueOf(account.EnsureAccountUser).Pointer()
	newWiringServices(t)
	if reflect.ValueOf(accountEnsureUser).Pointer() == production {
		t.Fatal("newWiringServices 必须装上临时身份夹具（useTempAccountIdentity），否则人设装配测试会重新要求 OS 特权")
	}
}

// 钉住夹具本身不碰系统用户/属主：只在自己拿到的临时根下建目录。
func TestTempAccountIdentityFixtureStaysInTempDir(t *testing.T) {
	original := accountEnsureUser
	t.Cleanup(func() { accountEnsureUser = original })

	root := t.TempDir()
	if strings.HasPrefix(filepath.ToSlash(root), "/home") {
		t.Fatalf("夹具根目录不得落在 /home 下：%q", root)
	}
	accountEnsureUser = func(accountID int64) error {
		dir := filepath.Join(root, "account-"+strconv.FormatInt(accountID, 10))
		for _, name := range []string{"shell", "files", "projects"} {
			if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
				return err
			}
		}
		return nil
	}
	if err := accountEnsureUser(3); err != nil {
		t.Fatalf("夹具必须成功：%v", err)
	}
	for _, name := range []string{"shell", "files", "projects"} {
		p := filepath.Join(root, "account-3", name)
		info, err := os.Stat(p)
		if err != nil || !info.IsDir() {
			t.Fatalf("夹具必须在临时根下建出目录 %s：err=%v", p, err)
		}
	}
}
