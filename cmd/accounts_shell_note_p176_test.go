package main

// ------------------------------------------------- 退修③：shell 文案的装备时机 --
//
// 形状要求：`weclaw accounts feature <编号> shell on` 打的是"库里已设为 on"，但 server_shell
// 工具是 **agent 构造期** 按 shellGate 装备的（cmd/start.go:1250），所以"关→开"当轮不生效、
// 要重启；反向"开→关"当轮就生效（执行前每次重读库，agent/server_shell.go:150）。
// 文案不许承诺结构上当下兑现不了的动作 ⇒ on 分支必须带「（重启服务后装备生效）」。
//
// 摘线形状＝把 shell 分支的 `tail = shellEquipNote + "。"` 改回 `"。"` ⇒ 本文件第一根针红。
// 期望值全部字面量，不用生产函数现算。

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

const p176ShellRestartNote = "（重启服务后装备生效）"

// seedShellFeatureHome 把账号库指到临时 home，并备好"1＝管理员、2＝普通用户"两行。
// 走的是生产同一条 openAccountStore()，免得针测的是另一份库。
func seedShellFeatureHome(t *testing.T) string {
	t.Helper()
	home := fakeHome(t)
	db, err := openAccountStore()
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.RegisterAccount("bot-seed-1", "wx-seed-1", "SeedOne", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.RegisterAccount("bot-seed-2", "wx-seed-2", "SeedTwo", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// 夹具前提：账号 1 消耗了管理员占位行，账号 2 才是"能被开关管"的普通用户。
	if !first.IsAdmin || first.ID != legacyDefaultAccountID {
		t.Fatalf("夹具前提不成立：账号 1 admin=%v id=%d", first.IsAdmin, first.ID)
	}
	if second.IsAdmin || second.ID != 2 {
		t.Fatalf("夹具前提不成立：账号 2 admin=%v id=%d", second.IsAdmin, second.ID)
	}
	return home
}

func runAccountsFeature(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	accountsFeatureCmd.SetOut(&out)
	t.Cleanup(func() { accountsFeatureCmd.SetOut(nil) })
	if err := accountsFeatureCmd.RunE(accountsFeatureCmd, args); err != nil {
		t.Fatalf("accounts feature %v 返回错误：%v", args, err)
	}
	return out.String()
}

// 针 P1-76-1（主针）：开 shell 的 CLI 输出必须逐字带上装备时机那句。
func TestP176ShellFeatureOnMentionsRestart(t *testing.T) {
	seedShellFeatureHome(t)
	want := "账号 2 的 shell 已设为 on" + p176ShellRestartNote + "。\n"
	if got := runAccountsFeature(t, "2", "shell", "on"); got != want {
		t.Fatalf("开 shell 的 CLI 输出 = %q, want %q（缺装备时机说明＝文案承诺了当轮兑现不了的动作）", got, want)
	}
}

// 针 P1-76-2（反向针）：关是当轮生效的，不许把重启那句也播出去。
func TestP176ShellFeatureOffStaysSilentAboutRestart(t *testing.T) {
	seedShellFeatureHome(t)
	got := runAccountsFeature(t, "2", "shell", "off")
	if got != "账号 2 的 shell 已设为 off。\n" {
		t.Fatalf("关 shell 的 CLI 输出 = %q, want %q", got, "账号 2 的 shell 已设为 off。\n")
	}
	if strings.Contains(got, p176ShellRestartNote) {
		t.Fatalf("关 shell 当轮即生效（执行前重读库），不该再提重启：%q", got)
	}
}

// 针 P1-76-3（副作用针）：文案之外库里三态确实写了，防"只改文案不改行为"。
// 摘掉 db.SetAccountShellSwitch ⇒ 本针红，前两针仍绿。
func TestP176ShellFeatureWritesTheStoredSwitch(t *testing.T) {
	seedShellFeatureHome(t)
	runAccountsFeature(t, "2", "shell", "on")
	db, err := openAccountStore()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	settings, err := db.GetAccountSettings(2)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.ShellEnabled {
		t.Fatal("CLI 报了已设为 on，但库里 shell_enabled 仍为假")
	}
}

// 针·退修④：`all` 里含 shell，所以那句装备时机必须与 shell 分支同一串；
// 反向 all off 当轮生效，不许带括注。两条都是整串相等，不是 Contains。
// 摘线形状：删掉 all 分支的 `if enabled { tail = shellEquipNote + "。" }` ⇒ on 腿红；
// 把 tail 改成无条件带括注 ⇒ off 腿红；把 shellEquipNote 常量本身改成别的写法 ⇒ 本文件两根 on 腿红；
// 只把 all 分支改成另一串字面量（输出不变）＝本文件全绿，那种漂移由 accounts_wiring_p177_test.go 咬。
func TestP176AllFeatureOnMentionsRestartAndOffStaysSilent(t *testing.T) {
	seedShellFeatureHome(t)
	onWant := "账号 2 的 image/video/vibe/shell 已全部设为 on" + p176ShellRestartNote + "。\n"
	if got := runAccountsFeature(t, "2", "all", "on"); got != onWant {
		t.Fatalf("all on 的 CLI 输出 = %q, want %q（缺装备时机说明＝文案承诺了当轮兑现不了的动作）", got, onWant)
	}
	offWant := "账号 2 的 image/video/vibe/shell 已全部设为 off。\n"
	if got := runAccountsFeature(t, "2", "all", "off"); got != offWant {
		t.Fatalf("all off 的 CLI 输出 = %q, want %q（关是当轮生效的，不该提重启）", got, offWant)
	}
	if strings.Contains(runAccountsFeature(t, "2", "all", "off"), p176ShellRestartNote) {
		t.Fatal("all off 不该出现装备时机那句")
	}
}
