package account

// ------------------------------------------------------- B4／P1-59 owner 针 --
//
// 形状要求：config.allowed_users 从此只是**迁移输入**，运行时三处授权（入站白名单／
// vibe 主人／server shell 门禁）一律读 accounts.owner_user_id。写侧只有
// MigrateLegacyConfig → migrateLegacyOwner 这一个入口，且只填空列。
// 期望值全部字面量；摘线形状见《2026-12-09-最后一批-摘线记录.md》。

import (
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/provider"
)

// N-P159-01（主针）：库里没主人 ⇒ config 的第一条落成 owner，且 Applied() 为真。
// 摘线形状＝migrateLegacyOwner 不再挂进 MigrateLegacyConfig ⇒ OwnerSet 恒 false，本针红。
func TestP159MigrateLegacyOwnerFillsEmptyColumn(t *testing.T) {
	db, vault := newMigrationFixture(t)
	if err := db.EnsureDefaultAccount(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{AllowedUsers: []string{"  wx-owner-1  ", ""}}
	result, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.OwnerSet != true {
		t.Fatalf("OwnerSet = %v, want true（库里 owner 为空且 config 有值）", result.OwnerSet)
	}
	if result.Applied() != true {
		t.Fatal("写完 owner 后 Applied() 必须为真，否则启动日志不会登记这次退役")
	}
	account, ok, err := db.GetAccount(1)
	if err != nil || !ok {
		t.Fatalf("GetAccount ok=%v err=%v", ok, err)
	}
	if account.OwnerUserID != "wx-owner-1" {
		t.Fatalf("库里 owner = %q, want \"wx-owner-1\"（去空白后的第一条）", account.OwnerUserID)
	}
}

// N-P159-02（权威方向针）：库里已绑过主人 ⇒ config 那条只登记、绝不覆盖。
// 摘线形状＝把 SetAccountOwnerIfEmpty 换成无条件 UPDATE ⇒ owner 被 config 拽回去，本针红。
func TestP159MigrateLegacyOwnerNeverOverwritesStoredOwner(t *testing.T) {
	db, vault := newMigrationFixture(t)
	item := mustRegister(t, db, "bot-bound", "wx-scanned", "Bound", 0)
	cfg := &config.Config{AllowedUsers: []string{"wx-config-stale"}}
	result, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result.OwnerSet != false {
		t.Fatal("库里已有主人时 OwnerSet 必须为 false（迁移不许覆盖扫码绑定的归属）")
	}
	if len(result.OwnerIgnored) != 1 || result.OwnerIgnored[0] != "wx-config-stale" {
		t.Fatalf("OwnerIgnored = %v, want [wx-config-stale]（被忽略的 config 值必须留账）", result.OwnerIgnored)
	}
	fresh, ok, err := db.GetAccount(item.ID)
	if err != nil || !ok {
		t.Fatalf("GetAccount ok=%v err=%v", ok, err)
	}
	if fresh.OwnerUserID != "wx-scanned" {
		t.Fatalf("库里 owner = %q, want \"wx-scanned\"（被 config 改写了）", fresh.OwnerUserID)
	}
}

// N-P159-03（登记针）：一账号一主人，config 里第 2 个以后的白名单成员必须进 OwnerSkipped。
// 摘线形状＝删掉 OwnerSkipped 那段 append ⇒ 静默丢授权名单，本针红。
func TestP159MigrateLegacyOwnerRegistersExtraWhitelistMembers(t *testing.T) {
	db, vault := newMigrationFixture(t)
	if err := db.EnsureDefaultAccount(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{AllowedUsers: []string{"wx-a", "wx-b", "wx-c"}}
	result, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.OwnerSkipped) != 2 || result.OwnerSkipped[0] != "wx-b" || result.OwnerSkipped[1] != "wx-c" {
		t.Fatalf("OwnerSkipped = %v, want [wx-b wx-c]", result.OwnerSkipped)
	}
	account, _, err := db.GetAccount(1)
	if err != nil {
		t.Fatal(err)
	}
	if account.OwnerUserID != "wx-a" {
		t.Fatalf("库里 owner = %q, want \"wx-a\"", account.OwnerUserID)
	}
}

// N-P159-04（静默针）：config 全是空白 ⇒ 三个 owner 字段都不许动，也不许把库里写成空串。
// 摘线形状＝去掉 owners 空判 ⇒ 无 allowed_users 的安装也被记成"这次迁过 owner"，本针红。
func TestP159MigrateLegacyOwnerStaysSilentOnBlankInput(t *testing.T) {
	db, vault := newMigrationFixture(t)
	if err := db.EnsureDefaultAccount(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{AllowedUsers: []string{"", "   "}}
	result, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.OwnerSet || len(result.OwnerIgnored) != 0 || len(result.OwnerSkipped) != 0 {
		t.Fatalf("空白输入读数 = (set=%v ignored=%v skipped=%v), want 全空/false",
			result.OwnerSet, result.OwnerIgnored, result.OwnerSkipped)
	}
	account, _, err := db.GetAccount(1)
	if err != nil {
		t.Fatal(err)
	}
	if account.OwnerUserID != "" {
		t.Fatalf("库里 owner = %q, want 空串（没配白名单就不许写）", account.OwnerUserID)
	}
}

// N-P159-05（幂等针）：同一个 config 重启第二次跑 ⇒ 一处都不再写、也不再登记忽略。
// 摘线形状＝写侧改成无条件 UPDATE 或忽略判定按"不等才登记"漂移 ⇒ 本针红。
func TestP159MigrateLegacyOwnerIsIdempotentAcrossRestarts(t *testing.T) {
	db, vault := newMigrationFixture(t)
	if err := db.EnsureDefaultAccount(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{AllowedUsers: []string{"wx-owner-1"}}
	first, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if first.OwnerSet != true {
		t.Fatal("首轮必须写入 owner，否则这条幂等针没有前提")
	}
	second, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if second.OwnerSet {
		t.Fatal("第二轮不许再写 owner（迁移语义＝一次性，重复写会盖掉后来的显式改动）")
	}
	if len(second.OwnerIgnored) != 0 {
		t.Fatalf("第二轮 OwnerIgnored = %v, want 空（与库里一致的值不该被当成冲突）", second.OwnerIgnored)
	}
}
