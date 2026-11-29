package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestMigrateLegacyUserScopes(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.RegisterAccount("bot-1", "wx-owner", "一号", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterAccount("bot-2", "wx-owner-2", "二号", time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.SQL().Exec(`INSERT INTO memory_entries(user_id,text,created_at) VALUES('wx-1','旧记忆',?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO tasks(id,user_id,kind,label,status,created_at,updated_at)
		VALUES('t1','wx-1','video','视频','succeeded',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO memory_entries(account_id,user_id,text,created_at) VALUES(2,'wx-1','其他账号',?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO kb_documents(account_id,id,user_id,name,created_at)
		VALUES(1,'d1','wx-1','旧资料',?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO kb_chunks_fts(account_id,user_id,document_id,chunk_index,content)
		VALUES(1,'wx-1','d1',0,'旧索引')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO kb_documents(account_id,id,user_id,name,created_at)
		VALUES(2,'d2','account:2/user:wx-1','二号资料',?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO kb_chunks_fts(account_id,user_id,document_id,chunk_index,content)
		VALUES(2,'account:2/user:wx-1','d2',0,'二号索引')`); err != nil {
		t.Fatal(err)
	}
	legacy, err := db.LegacyUserIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy) != 1 || legacy[0] != "wx-1" {
		t.Fatalf("legacy users=%v", legacy)
	}
	if err := db.MigrateLegacyUserScopes(); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`SELECT user_id FROM memory_entries WHERE account_id=1`,
		`SELECT user_id FROM tasks WHERE id='t1'`,
	} {
		var userID string
		if err := db.SQL().QueryRow(query).Scan(&userID); err != nil {
			t.Fatal(err)
		}
		if userID != "account:1/user:wx-1" {
			t.Fatalf("%s -> %q", query, userID)
		}
	}
	var other string
	if err := db.SQL().QueryRow(`SELECT user_id FROM memory_entries WHERE account_id=2`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if other != "wx-1" {
		t.Fatalf("other accounts must stay untouched: %q", other)
	}
	var ftsUser string
	if err := db.SQL().QueryRow(`SELECT user_id FROM kb_chunks_fts WHERE document_id='d1'`).Scan(&ftsUser); err != nil || ftsUser != "account:1/user:wx-1" {
		t.Fatalf("account 1 FTS user=%q err=%v", ftsUser, err)
	}
	if err := db.SQL().QueryRow(`SELECT user_id FROM kb_chunks_fts WHERE document_id='d2'`).Scan(&ftsUser); err != nil || ftsUser != "account:2/user:wx-1" {
		t.Fatalf("account 2 FTS was rewritten: %q err=%v", ftsUser, err)
	}
	if err := db.MigrateLegacyUserScopes(); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRow(`SELECT user_id FROM memory_entries WHERE account_id=1`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if other != "account:1/user:wx-1" {
		t.Fatalf("migration was not idempotent: %q", other)
	}
}
