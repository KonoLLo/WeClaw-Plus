package main

// ------------------------------------------------- B4／P1-59 运行时权威源针 --
//
// 这一批针锁的是"运行时只认库"这一条形状，三处曾经的 config 读取全部退场：
//   · 入站白名单          cfg.AllowedUsers      → accounts.owner_user_id（cmd/start.go）
//   · server shell 门禁   cfg.ServerShell.Enabled → 账号三态闭包 + 库内 owner（shellGate）
//   · Vibe 装配与根目录   cfg.Vibe.{Enabled,Root} → vibeServiceEnabled / effectiveVibeRoot
// 期望值一律字面量；assertNotNil 之类不算数。摘线形状与逐根读数见
// 《2026-12-09-最后一批-摘线记录.md》§四八七。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	p159NoOwnerReason = "这个账号还没绑定微信主人（库里 accounts.owner_user_id 为空）"
	p159WindowsReason = "Windows 暂不支持安全降权"
	p159NoUserReason  = "server_shell.user is required — ordinary commands must run as an unprivileged user"
	p159ShellOnLog    = "[agent] server shell enabled for"
	p159ShellOffLog   = "[agent] server shell NOT enabled:"
	p159Linux         = "linux"
	p159AccountParent = "/home/vibework"
)

func p159On() bool  { return true }
func p159Off() bool { return false }

func p159ShellCfg(enabled bool, user string) *config.Config {
	return &config.Config{ServerShell: config.ServerShellConfig{Enabled: enabled, User: user}}
}

// N-P159-09（主针）：config 的 server_shell.enabled 不再参与门禁——决定装不装的是库里的
// 账号三态（shellAllowed 闭包）。摘线形状＝把 `!cfg.ServerShell.Enabled` 那行 AND 加回
// shellGate 或 accountShellChecker ⇒ 本针红（Windows 机也红，因为 goos 是传进来的）。
func TestP159ShellGateIgnoresConfigEnabled(t *testing.T) {
	reason, allow := shellGate(p159ShellCfg(false, "weclaw42"), p159Linux, "wx-owner-1", p159On)
	if allow != true || reason != "" {
		t.Fatalf("库里开关为开＋有主人＋Linux：shellGate = (%q, %v), want (\"\", true)——config 关着不该再压住库", reason, allow)
	}
	// 反向：config 写着 true，库里关着 ⇒ 不装，且原因是"库"而不是 config。
	reason, allow = shellGate(p159ShellCfg(true, "weclaw42"), p159Linux, "wx-owner-1", p159Off)
	if allow != false || reason != "" {
		t.Fatalf("库里开关为关：shellGate = (%q, %v), want (\"\", false)（关着＝静默，与改前 config 关着同形）", reason, allow)
	}
}

// N-P159-10（原因表）：三种"该装却没装"必须各有一句可 grep 的原因，且 owner 排在降权判定之前。
// 摘线形状＝把 owner 判据挪到 goos 之后（Windows 上永远看不到 owner 原因）⇒ 本针红。
func TestP159ShellGateReasons(t *testing.T) {
	cases := []struct {
		name       string
		cfg        *config.Config
		goos       string
		owner      string
		allowed    func() bool
		wantReason string
		wantAllow  bool
	}{
		{"库里没主人", p159ShellCfg(true, "weclaw42"), p159Linux, "", p159On, p159NoOwnerReason, false},
		{"主人只有空白", p159ShellCfg(true, "weclaw42"), "darwin", "   ", p159On, p159NoOwnerReason, false},
		// 归属判据必须排在降权判据之前：否则 Windows 机器上"没绑主人"永远看不见原因。
		{"Windows 且没主人", p159ShellCfg(true, "weclaw42"), "windows", "", p159On, p159NoOwnerReason, false},
		{"Windows 不降权", p159ShellCfg(true, "weclaw42"), "windows", "wx-owner-1", p159On, p159WindowsReason, false},
		{"缺降权身份", p159ShellCfg(true, "  "), p159Linux, "wx-owner-1", p159On, p159NoUserReason, false},
		{"无 cfg 也不放行", nil, p159Linux, "wx-owner-1", p159On, p159NoUserReason, false},
		{"齐备则放行", p159ShellCfg(false, "weclaw42"), p159Linux, "wx-owner-1", p159On, "", true},
	}
	for _, item := range cases {
		reason, allow := shellGate(item.cfg, item.goos, item.owner, item.allowed)
		if reason != item.wantReason || allow != item.wantAllow {
			t.Fatalf("%s：shellGate = (%q, %v), want (%q, %v)", item.name, reason, allow, item.wantReason, item.wantAllow)
		}
	}
}

// N-P159-11（屏幕层针）：owner 为空必须留下一行原因；库里关着必须一行都不打。
// 摘线形状＝createHTTPAgent 里无条件打印（哪怕原因是空）⇒ 第二段子断言红。
func TestP159AgentLogsMissingOwnerAndStaysSilentWhenSwitchOff(t *testing.T) {
	seen := captureLog(t)
	agCfg := config.AgentConfig{Type: "http", Endpoint: "https://example.invalid/v1/chat/completions", APIKey: "k", Model: "m"}
	if ag := createHTTPAgent(context.Background(), p159ShellCfg(true, "weclaw42"), "gemini", agCfg, nil, p159On, ""); ag == nil {
		t.Fatal("夹具本身不成立：agent 没构造出来")
	}
	logs := seen()
	if !strings.Contains(logs, p159ShellOffLog+" "+p159NoOwnerReason) {
		t.Fatalf("库里没主人时必须打印 owner 原因；实际日志：\n%s", logs)
	}
	if strings.Contains(logs, p159ShellOnLog) {
		t.Fatalf("owner 为空却启用了 server shell：\n%s", logs)
	}

	seen = captureLog(t)
	if ag := createHTTPAgent(context.Background(), p159ShellCfg(true, "weclaw42"), "gemini", agCfg, nil, nil, "wx-owner-1"); ag == nil {
		t.Fatal("夹具本身不成立：库开关未知时 agent 仍应构造出来")
	}
	if logs = seen(); strings.Contains(logs, p159ShellOffLog) {
		t.Fatalf("库里开关关着＝本来就没装这个功能，不该打任何 NOT enabled 行（旧形状在 config 关着时是静默的）：\n%s", logs)
	}
}

// N-P159-12（根目录唯一解析处）：非 Windows 只用账号根父目录，config.vibe.root 不参与；
// Windows 仍读 config。摘线形状＝effectiveVibeRoot 改回直接返回 cfg.Vibe.Root ⇒ 第一段红。
func TestP159EffectiveVibeRoot(t *testing.T) {
	cfg := &config.Config{Vibe: config.VibeConfig{Root: "/old/config/vibe"}}
	if got := effectiveVibeRoot(p159Linux, cfg); got != p159AccountParent {
		t.Fatalf("Linux 的 vibe 根 = %q, want %q（必须与 account.AccountRoot 同源）", got, p159AccountParent)
	}
	if got := effectiveVibeRoot("windows", cfg); got != "/old/config/vibe" {
		t.Fatalf("Windows 的 vibe 根 = %q, want config 里那串", got)
	}
	if got := effectiveVibeRoot("windows", nil); got != "" {
		t.Fatalf("无 config 时 = %q, want 空串", got)
	}
}

// N-P159-13（装配层）：装不装 VibeManager 只看库里的账号三态；显式关掉后即使
// config 写着 enabled:true 也不装。摘线形状＝start.go 把 vibeCfg.Enabled 改回 cfg.Vibe.Enabled
// ⇒ 本针红（这条同时是"顶层 enabled 运行时读取＝0"的行为证据）。
func TestP159VibeServiceFollowsStoredSwitch(t *testing.T) {
	services, accountID := newKeyAuthorityFixture(t)
	if vibeServiceEnabled(services.db) != true {
		t.Fatal("管理员账号的 vibe 列是 NULL ⇒ 身份默认开，这里却判定不装")
	}
	if err := services.db.SetAccountFeatureSwitch(accountID, "vibe", boolPtrForTest(false)); err != nil {
		t.Fatal(err)
	}
	if vibeServiceEnabled(services.db) != false {
		t.Fatal("库里已显式关掉 vibe，服务仍被装配＝config 那层没退场")
	}
	if vibeServiceEnabled((*store.DB)(nil)) != false {
		t.Fatal("没有库时不许装配（凭空创建 /home/vibework 是纯副作用）")
	}
}

// N-P159-14（权威源静态针）：cmd/ 的生产代码里不得再出现三处 config 权威读取。
// 只扫非 _test 文件、跳过整行注释（注释可以指代旧形状）。摘线形状＝任何一处把
// cfg.AllowedUsers / cfg.ServerShell.Enabled / cfg.Vibe.Enabled 读回运行时 ⇒ 本针红。
func TestP159CmdHasNoRuntimeConfigAuthorities(t *testing.T) {
	forbidden := []string{"cfg.AllowedUsers", "cfg.ServerShell.Enabled", "cfg.Vibe.Enabled"}
	names, err := filepath.Glob(filepath.Join(".", "*.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("扫不到 cmd/ 的源码文件（量具失效）：%v", err)
	}
	scanned := 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		for i, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			for _, needle := range forbidden {
				if strings.Contains(line, needle) {
					t.Fatalf("%s:%d 仍运行时读取 %s：%s", name, i+1, needle, strings.TrimSpace(line))
				}
			}
		}
	}
	if scanned < 10 {
		t.Fatalf("只扫到 %d 个非测试文件＝量具异常（cmd/ 生产文件应有几十份）", scanned)
	}
}

// N-P159-15（接线针，非行为针）：legacy 主 Handler 的白名单段与 vibe 主人那一步必须
// 落在库上。白名单装配是 runStart 里的内联语句，抽成函数会动到装配根形状，所以这里
// 按行锁定"这一段只读 legacyAccount.OwnerUserID"。摘线形状＝把 allowedUsers 改回
// append(cfg.AllowedUsers...) ⇒ 本针红。
func TestP159LegacyWiringReadsStoredOwner(t *testing.T) {
	raw, err := os.ReadFile("start.go")
	if err != nil {
		t.Fatalf("start.go 必须可读：%v", err)
	}
	lines := strings.Split(string(raw), "\n")
	start := -1
	end := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "var allowedUsers []string") {
			start = i
		}
		if start >= 0 && strings.Contains(line, "handler.SetAllowedUsers(allowedUsers)") {
			end = i
			break
		}
	}
	if start < 0 || end < start {
		t.Fatalf("找不到「var allowedUsers → SetAllowedUsers」这段装配（形状漂移）：start=%d end=%d", start, end)
	}
	block := strings.Join(lines[start:end+1], "\n")
	if !strings.Contains(block, "legacyAccount.OwnerUserID") {
		t.Fatalf("白名单装配段没读库里的 owner：\n%s", block)
	}
	if strings.Contains(block, "cfg.AllowedUsers") {
		t.Fatalf("白名单装配段仍读 config：\n%s", block)
	}
	if !strings.Contains(block, "var allowedUsers []string") {
		t.Fatal("白名单必须从空切片起，不许预置任何成员")
	}
	if !strings.Contains(string(raw), "vibeManager.SetLegacyOwner(legacyAccount.OwnerUserID)") {
		t.Fatal("vibe 的 owner 必须在库里 owner 定稿处赋值（B4／P1-59 已删 cfg.AllowedUsers[0] 那一步）")
	}
}

// boolPtrForTest 只为三态列造显式值（nil＝回身份默认，所以不能拿 &false 复用）。
func boolPtrForTest(v bool) *bool { return &v }
