package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const legacyMemoryFixture = `{"version":1,"users":{"u1":[{"id":7,"text":"old statement","created_at":"2026-01-01T00:00:00Z"}]}}`

func TestMigrateMemoryJSONSplitDoesNotResurrectForgottenMemory(t *testing.T) {
	dir := t.TempDir()
	core, mem, logs := filepath.Join(dir, "weclaw.db"), filepath.Join(dir, "memory.db"), filepath.Join(dir, "logs.db")
	legacyPath := filepath.Join(dir, "memory.json")
	if err := os.WriteFile(legacyPath, []byte(legacyMemoryFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := OpenSplit(core, mem, logs)
	if err != nil {
		t.Fatal(err)
	}
	if migrated, err := db.MigrateMemoryJSON(legacyPath); err != nil || !migrated {
		t.Fatalf("initial split migration: migrated=%v err=%v", migrated, err)
	}
	// Modify the real entry, reopen the databases and leave the historical
	// JSON in place, just as a later service start would.
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	if _, err := db.SyncMemoryEntries(ScopedUserID(1, "u1"), []MemoryEntry{{ID: 7, Text: "corrected statement", CreatedAt: now}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = OpenSplit(core, mem, logs)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if migrated, err := db.MigrateMemoryJSON(legacyPath); err != nil || migrated {
		t.Errorf("second migration after reopening: migrated=%v err=%v", migrated, err)
	}
	records, err := db.ListMemoryEntries()
	if err != nil || len(records) != 1 || records[0].Entry.Text != "corrected statement" {
		t.Errorf("corrected memory not preserved: records=%v err=%v", records, err)
	}
	if _, err := db.SyncMemoryEntries(ScopedUserID(1, "u1"), nil, []int64{7}); err != nil {
		t.Fatal(err)
	}
	if migrated, err := db.MigrateMemoryJSON(legacyPath); err != nil || migrated {
		t.Errorf("migration after forgetting: migrated=%v err=%v", migrated, err)
	}
	if count, err := db.CountMemoryEntries(); err != nil || count != 0 {
		t.Errorf("forgotten memory resurrected: count=%d err=%v", count, err)
	}
}

func TestMigrateMemoryJSONHonorsSingleFileCompletionAfterSplit(t *testing.T) {
	dir := t.TempDir()
	core := filepath.Join(dir, "weclaw.db")
	splitDir := filepath.Join(dir, "split")
	legacyPath := filepath.Join(dir, "memory.json")
	if err := os.WriteFile(legacyPath, []byte(legacyMemoryFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(core)
	if err != nil {
		t.Fatal(err)
	}
	if migrated, err := db.MigrateMemoryJSON(legacyPath); err != nil || !migrated {
		t.Fatalf("single-file migration: migrated=%v err=%v", migrated, err)
	}
	if _, err := db.SyncMemoryEntries(ScopedUserID(1, "u1"), nil, []int64{7}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := SplitDatabase(SplitOptions{Source: core, Dir: splitDir}); err != nil {
		t.Fatal(err)
	}
	split, err := OpenSplit(core, filepath.Join(splitDir, "memory.db"), filepath.Join(splitDir, "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer split.Close()
	if migrated, err := split.MigrateMemoryJSON(legacyPath); err != nil || migrated {
		t.Fatalf("legacy completed marker ignored after split: migrated=%v err=%v", migrated, err)
	}
	if count, err := split.CountMemoryEntries(); err != nil || count != 0 {
		t.Fatalf("forgotten memory resurrected: count=%d err=%v", count, err)
	}
}

func TestMigrateMemoryJSONRefusesExistingIDConflict(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "memory.json")
	if err := os.WriteFile(legacyPath, []byte(legacyMemoryFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.SyncMemoryEntries(ScopedUserID(1, "u1"), []MemoryEntry{{ID: 7, Text: "new statement", CreatedAt: time.Now()}}, nil); err != nil {
		t.Fatal(err)
	}
	if migrated, err := db.MigrateMemoryJSON(legacyPath); err == nil || migrated {
		t.Errorf("existing memory conflict should reject import: migrated=%v err=%v", migrated, err)
	}
	records, err := db.ListMemoryEntries()
	if err != nil || len(records) != 1 || records[0].Entry.Text != "new statement" {
		t.Errorf("existing memory overwritten: records=%v err=%v", records, err)
	}
	if value, ok, err := db.GetMeta("memory_json_migrated"); err != nil || (ok && value == "1") {
		t.Errorf("failed import was marked complete: ok=%v err=%v", ok, err)
	}
}
