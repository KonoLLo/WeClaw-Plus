package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestRestoreDatabaseReplacesMigratedSchema(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "weclaw.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO schema_meta(key,value) VALUES('rollback_test','before')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	backup := filepath.Join(dir, "backup.db")
	if err := backupDatabaseTo(dbPath, backup); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`UPDATE schema_meta SET value='after' WHERE key='rollback_test'`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if err := restoreDatabase(backup, dbPath); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	value, _, err := db.GetMeta("rollback_test")
	if err != nil || value != "before" {
		t.Fatalf("restored value=%q err=%v", value, err)
	}
}

func TestDatabaseChangedSinceBackup(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "weclaw.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.db")
	if err := backupDatabaseTo(dbPath, backup); err != nil {
		t.Fatal(err)
	}
	changed, err := databaseChangedSinceBackup(backup, dbPath)
	if err != nil || changed {
		t.Fatalf("unchanged database changed=%v err=%v", changed, err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO schema_meta(key, value) VALUES('after_backup', '1')`); err != nil {
		t.Fatal(err)
	}
	changed, err = databaseChangedSinceBackup(backup, dbPath)
	if err != nil || !changed {
		t.Fatalf("new write not detected: changed=%v err=%v", changed, err)
	}
	_ = db.Close()
}

func TestRestoreDatabaseRejectsInvalidBackupWithoutTouchingCurrent(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "weclaw.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO schema_meta(key,value) VALUES('rollback_test','current')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	backup := filepath.Join(dir, "broken.db")
	if err := os.WriteFile(backup, []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreDatabase(backup, dbPath); err == nil {
		t.Fatal("invalid backup must be rejected")
	}
	db, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	value, ok, err := db.GetMeta("rollback_test")
	if err != nil || !ok || value != "current" {
		t.Fatalf("current database changed: value=%q ok=%v err=%v", value, ok, err)
	}
}

func TestBackupDatabaseTo(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "weclaw.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO schema_meta(key,value) VALUES('backup_test','ok')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	backup := filepath.Join(dir, "backup.db")
	if err := backupDatabaseTo(dbPath, backup); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(backup); err != nil || info.Size() == 0 {
		t.Fatalf("backup missing or empty: %v", err)
	}
	restored, err := store.Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	value, ok, err := restored.GetMeta("backup_test")
	if err != nil || !ok || value != "ok" {
		t.Fatalf("value=%q ok=%v err=%v", value, ok, err)
	}
}
