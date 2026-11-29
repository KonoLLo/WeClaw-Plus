package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestAccountRegistryAssignsStableIDsAndOneAdmin(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.SyncAccounts([]SyncedCredential{
		{BotID: "bot-2", OwnerUserID: "wx-2", CreatedAt: time.Now().Add(-time.Hour)},
		{BotID: "bot-1", OwnerUserID: "wx-1", CreatedAt: time.Now().Add(-2 * time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	accounts, err := db.ListAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 {
		t.Fatalf("accounts=%d, want 2", len(accounts))
	}
	if accounts[0].ID != 1 || accounts[0].BotID != "bot-1" || !accounts[0].IsAdmin {
		t.Fatalf("first account=%#v", accounts[0])
	}
	if accounts[1].ID != 2 || accounts[1].BotID != "bot-2" || accounts[1].IsAdmin {
		t.Fatalf("second account=%#v", accounts[1])
	}

	if _, err := db.SetAdminAccount(2, &AccountAudit{ActorUserID: "wx-1", Action: "promote", TargetAccountID: int64Pointer(2), Success: true}); err != nil {
		t.Fatal(err)
	}
	admin, ok, err := db.GetAdminAccount()
	if err != nil || !ok || admin.ID != 2 {
		t.Fatalf("admin=%#v ok=%v err=%v", admin, ok, err)
	}
	old, _, _ := db.GetAccount(1)
	if old.IsAdmin {
		t.Fatal("old admin was not demoted")
	}
	if err := db.ClearAdminAccount(2, &AccountAudit{ActorUserID: "wx-1", Action: "demote", TargetAccountID: int64Pointer(2), Success: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.GetAdminAccount(); ok {
		t.Fatal("admin should be removable down to zero")
	}
	if err := db.SyncAccounts([]SyncedCredential{
		{BotID: "bot-1", OwnerUserID: "wx-1", CreatedAt: time.Now().Add(-2 * time.Hour)},
		{BotID: "bot-2", OwnerUserID: "wx-2", CreatedAt: time.Now().Add(-time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.GetAdminAccount(); ok {
		t.Fatal("sync must not undo an explicit demote")
	}
	if _, err := db.ListAccountAudit(10); err != nil {
		t.Fatal(err)
	}
}

func TestAccountRegistryReopenKeepsIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterAccount("bot-a", "wx-a", "A", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterAccount("bot-b", "wx-b", "B", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	accounts, err := db.ListAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 || accounts[0].BotID != "bot-a" || accounts[1].BotID != "bot-b" {
		t.Fatalf("accounts=%#v", accounts)
	}
}

func TestAccountRegistryPartialUniqueAdminIndex(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.SQL().Exec(`INSERT INTO accounts(id, bot_id, is_admin, status, created_at, updated_at)
		VALUES(900, 'duplicate', 1, 'active', 1, 1)`)
	if err == nil {
		t.Fatal("partial unique index allowed a second admin")
	}
}

func TestAccountMigrationAddsDefaultAccountColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`CREATE TABLE memory_entries (
		id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT NOT NULL, text TEXT NOT NULL,
		source TEXT NOT NULL DEFAULT '', category TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO memory_entries(user_id, text, created_at) VALUES('wx-1', '旧记忆', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(conn); err != nil {
		t.Fatal(err)
	}
	var accountID int64
	var text string
	if err := conn.QueryRow(`SELECT account_id, text FROM memory_entries WHERE user_id='wx-1'`).Scan(&accountID, &text); err != nil {
		t.Fatal(err)
	}
	if accountID != 1 || text != "旧记忆" {
		t.Fatalf("account_id=%d text=%q", accountID, text)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}

func int64Pointer(value int64) *int64 {
	return &value
}
