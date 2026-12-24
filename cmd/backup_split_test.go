package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func newSplitBackupFixture(t *testing.T) (store.Layout, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	core, err := store.DefaultDBPath()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Storage.Split = true
	cfg.Storage.Dir = filepath.Join(home, "split")
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	layout, err := store.SplitPaths(true, cfg.Storage.Dir, core)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenSplit(layout.Core, layout.Memory, layout.Logs)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{layout.Core, layout.Memory, layout.Logs} {
		writeSplitBackupMarker(t, path, "before")
	}
	backup, err := backupDatabase()
	if err != nil || backup == "" {
		t.Fatalf("backup=%q err=%v", backup, err)
	}
	return layout, backup
}

func writeSplitBackupMarker(t *testing.T, path, value string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO schema_meta(key,value) VALUES('split_backup_fixture',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, value); err != nil {
		t.Fatal(err)
	}
}

func readSplitBackupMarker(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var value string
	if err := db.QueryRow(`SELECT value FROM schema_meta WHERE key='split_backup_fixture'`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestSplitDatabaseBackupDetectsChangesOutsideCore(t *testing.T) {
	for _, kind := range []string{"memory", "logs"} {
		t.Run(kind, func(t *testing.T) {
			layout, backup := newSplitBackupFixture(t)
			if changed, err := databaseChangedSinceBackup(backup, layout.Core); err != nil || changed {
				t.Fatalf("unchanged split database: changed=%v err=%v", changed, err)
			}
			target := layout.Memory
			if kind == "logs" {
				target = layout.Logs
			}
			writeSplitBackupMarker(t, target, "after")
			if changed, err := databaseChangedSinceBackup(backup, layout.Core); err != nil || !changed {
				t.Errorf("%s change not detected: changed=%v err=%v", kind, changed, err)
			}
			if got := readSplitBackupMarker(t, layout.Core); got != "before" {
				t.Errorf("core marker changed unexpectedly: %q", got)
			}
		})
	}
}

func TestSplitDatabaseBackupRefusesUncertainLayout(t *testing.T) {
	t.Run("missing sibling snapshot", func(t *testing.T) {
		layout, backup := newSplitBackupFixture(t)
		if err := os.Remove(strings.TrimSuffix(backup, ".db") + ".logs.db"); err != nil {
			t.Fatal(err)
		}
		if changed, err := databaseChangedSinceBackup(backup, layout.Core); err == nil || !changed {
			t.Errorf("incomplete snapshot considered safe: changed=%v err=%v", changed, err)
		}
	})
	t.Run("changed storage mode", func(t *testing.T) {
		layout, backup := newSplitBackupFixture(t)
		cfg := config.DefaultConfig()
		if err := config.Save(cfg); err != nil {
			t.Fatal(err)
		}
		if changed, err := databaseChangedSinceBackup(backup, layout.Core); err == nil || !changed {
			t.Errorf("changed layout considered safe: changed=%v err=%v", changed, err)
		}
	})
	t.Run("incomplete live database set", func(t *testing.T) {
		layout, backup := newSplitBackupFixture(t)
		// Remove backups from this disposable test fixture so a same-second
		// filename collision cannot accidentally satisfy the test.
		base := strings.TrimSuffix(backup, ".db")
		for _, file := range []string{backup, base + ".memory.db", base + ".logs.db"} {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(file + ".state"); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Remove(backup + ".manifest.json"); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Remove(layout.Memory); err != nil {
			t.Fatal(err)
		}
		if _, err := backupDatabase(); err == nil {
			t.Error("incomplete live layout was accepted")
		}
		if _, err := os.Stat(layout.Memory); !os.IsNotExist(err) {
			t.Errorf("backup unexpectedly recreated a missing database: %v", err)
		}
	})
}

func TestSplitDatabaseRestoreValidatesAllSnapshotsBeforeWriting(t *testing.T) {
	layout, backup := newSplitBackupFixture(t)
	for _, path := range []string{layout.Core, layout.Memory, layout.Logs} {
		writeSplitBackupMarker(t, path, "current")
	}
	if err := os.WriteFile(strings.TrimSuffix(backup, ".db")+".memory.db", []byte("not a sqlite backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreDatabase(backup, layout.Core); err == nil {
		t.Error("restore accepted a corrupt memory snapshot")
	}
	for _, path := range []string{layout.Core, layout.Memory, layout.Logs} {
		if got := readSplitBackupMarker(t, path); got != "current" {
			t.Errorf("restore changed %s before validating all snapshots: %q", filepath.Base(path), got)
		}
	}
}

func TestSplitDatabaseRestoreRestoresAllSnapshots(t *testing.T) {
	layout, backup := newSplitBackupFixture(t)
	for _, path := range []string{layout.Core, layout.Memory, layout.Logs} {
		writeSplitBackupMarker(t, path, "current")
	}
	if err := restoreDatabase(backup, layout.Core); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{layout.Core, layout.Memory, layout.Logs} {
		if got := readSplitBackupMarker(t, path); got != "before" {
			t.Errorf("restore did not restore %s: %q", filepath.Base(path), got)
		}
	}
}
