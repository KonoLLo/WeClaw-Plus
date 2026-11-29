package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMemoryEntriesPersistAndIsolate(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	entries := []MemoryEntry{
		{ID: 1, Text: "喜欢喝美式", CreatedAt: now},
		{ID: 2, Text: "对花生过敏", Source: "auto", Category: "profile", CreatedAt: now},
	}
	if err := db.ReplaceMemoryEntries(scopedU1, entries); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceMemoryEntries(scopedU2, []MemoryEntry{{ID: 3, Text: "周末爬山", CreatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	records, err := db.ListMemoryEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 3 {
		t.Fatalf("records = %d, want 3", len(records))
	}
	if records[0].UserID != scopedU1 || records[0].Entry.Text != "喜欢喝美式" {
		t.Fatalf("unexpected first record: %#v", records[0])
	}
	if err := db.ReplaceMemoryEntries(scopedU1, entries[:1]); err != nil {
		t.Fatal(err)
	}
	records, _ = db.ListMemoryEntries()
	if len(records) != 2 {
		t.Fatalf("records after replace = %d, want 2", len(records))
	}
}

func TestMigrateMemoryJSONCreatesBackup(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	legacyPath := filepath.Join(dir, "memory.json")
	legacy := `{"version":1,"users":{"u1":[{"id":7,"text":"旧记忆","created_at":"2026-01-01T00:00:00Z"}]}}`
	if err := os.WriteFile(legacyPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	migrated, err := db.MigrateMemoryJSON(legacyPath)
	if err != nil || !migrated {
		t.Fatalf("migrated=%v err=%v", migrated, err)
	}
	records, err := db.ListMemoryEntries()
	if err != nil || len(records) != 1 || records[0].Entry.ID != 7 || records[0].Entry.Text != "旧记忆" {
		t.Fatalf("records=%#v err=%v", records, err)
	}
	matches, err := filepath.Glob(legacyPath + ".bak-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("backup matches=%v err=%v", matches, err)
	}
	if migrated, err := db.MigrateMemoryJSON(legacyPath); err != nil || migrated {
		t.Fatalf("second migration=%v err=%v", migrated, err)
	}
	if _, err := db.SQL().Exec(`DELETE FROM memory_entries`); err != nil {
		t.Fatal(err)
	}
	if migrated, err := db.MigrateMemoryJSON(legacyPath); err != nil || migrated {
		t.Fatalf("migrated memories must not be resurrected: migrated=%v err=%v", migrated, err)
	}
	if count, err := db.CountMemoryEntries(); err != nil || count != 0 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestFTS5TrigramSupportsChinese(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.SQL().Exec(`INSERT INTO kb_chunks_fts(user_id, document_id, chunk_index, content)
		VALUES(?, ?, ?, ?)`, "u1", "d1", 0, "服务器备份流程：先停止服务，再复制配置和数据库。"); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"服务器", "备份流程", "配置和数据库"} {
		var count int
		if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM kb_chunks_fts
			WHERE user_id=? AND kb_chunks_fts MATCH ?`, "u1", `"`+query+`"`).Scan(&count); err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		if count != 1 {
			t.Fatalf("query %q matched %d rows, want 1", query, count)
		}
	}
}
