package store

// ------------------------------------------------- B4／P1-59 owner 写侧唯一入口 --
//
// SetAccountOwnerIfEmpty 是 config.allowed_users 进库的唯一写入口：只在该账号还没绑过
// 主人时落一个 openid。摘线形状＝把 WHERE 里的 `TRIM(owner_user_id)=''` 去掉（无条件
// UPDATE）⇒ 下面第一根针红；去掉"输入为空就不动"的守卫 ⇒ 第二根针红。

import (
	"path/filepath"
	"testing"
	"time"
)

func newOwnerStore(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.EnsureDefaultAccount(); err != nil {
		t.Fatal(err)
	}
	return db
}

// N-P159-06（幂等／不覆盖）：第二次调用必须返回 false 且不改动已绑的主人。
func TestP159SetAccountOwnerIfEmptyWritesOnlyOnce(t *testing.T) {
	db := newOwnerStore(t)
	wrote, err := db.SetAccountOwnerIfEmpty(1, "  wx-first  ")
	if err != nil || wrote != true {
		t.Fatalf("首次写入 = (%v, %v), want (true, nil)", wrote, err)
	}
	account, ok, err := db.GetAccount(1)
	if err != nil || !ok {
		t.Fatalf("GetAccount ok=%v err=%v", ok, err)
	}
	if account.OwnerUserID != "wx-first" {
		t.Fatalf("owner = %q, want \"wx-first\"（首尾空白必须被裁掉）", account.OwnerUserID)
	}
	second, err := db.SetAccountOwnerIfEmpty(1, "wx-second")
	if err != nil {
		t.Fatal(err)
	}
	if second != false {
		t.Fatal("库里已有主人时第二次调用必须返回 false（否则运行时可能覆盖扫码绑定）")
	}
	after, _, err := db.GetAccount(1)
	if err != nil {
		t.Fatal(err)
	}
	if after.OwnerUserID != "wx-first" {
		t.Fatalf("owner 被改成 %q, want 仍为 \"wx-first\"", after.OwnerUserID)
	}
}

// N-P159-07（空输入不写）：owner 为空白或 accountID 非正 ⇒ (false, nil) 且不落任何行改动。
func TestP159SetAccountOwnerIfEmptyRejectsBlankInput(t *testing.T) {
	db := newOwnerStore(t)
	for _, item := range []struct {
		accountID int64
		owner     string
	}{
		{accountID: 1, owner: "   "},
		{accountID: 0, owner: "wx-x"},
		{accountID: -3, owner: "wx-x"},
	} {
		wrote, err := db.SetAccountOwnerIfEmpty(item.accountID, item.owner)
		if err != nil {
			t.Fatalf("accountID=%d owner=%q err=%v", item.accountID, item.owner, err)
		}
		if wrote != false {
			t.Fatalf("accountID=%d owner=%q 写了库, want 拒绝", item.accountID, item.owner)
		}
	}
	account, ok, err := db.GetAccount(1)
	if err != nil || !ok {
		t.Fatalf("GetAccount ok=%v err=%v", ok, err)
	}
	if account.OwnerUserID != "" {
		t.Fatalf("owner = %q, want 空串（空白输入不许落库）", account.OwnerUserID)
	}
}

// N-P159-08（按 id 精确命中）：多账号时只许写点名的那一个。
// 注意 RegisterAccount 会先消耗 bot_id=” 的默认占位行（账号 1），所以这里注册的
// 第一条是账号 1，第二条才是新行——用它验证"写 B 不动 A"。
func TestP159SetAccountOwnerIfEmptyTargetsOneAccount(t *testing.T) {
	db := newOwnerStore(t)
	if _, err := db.RegisterAccount("bot-a", "", "A", time.Now()); err != nil {
		t.Fatal(err)
	}
	second, err := db.RegisterAccount("bot-b", "", "B", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != 2 {
		t.Fatalf("夹具前提漂移：第二个账号 id = %d, want 2", second.ID)
	}
	wrote, err := db.SetAccountOwnerIfEmpty(second.ID, "wx-second-owner")
	if err != nil || !wrote {
		t.Fatalf("写入 = (%v, %v), want (true, nil)", wrote, err)
	}
	first, _, err := db.GetAccount(1)
	if err != nil {
		t.Fatal(err)
	}
	if first.OwnerUserID != "" {
		t.Fatalf("账号 1 的 owner 被写成 %q, want 空串（写串了行）", first.OwnerUserID)
	}
	target, _, err := db.GetAccount(second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if target.OwnerUserID != "wx-second-owner" {
		t.Fatalf("账号 %d 的 owner = %q, want \"wx-second-owner\"", second.ID, target.OwnerUserID)
	}
}
