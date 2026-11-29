package retention

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPruneBackupsCountsAgeAndExactMatching(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.Local)
	writeTestFile(t, filepath.Join(dir, "weclaw.db"), "active database")
	writeTestFile(t, filepath.Join(dir, "config.json"), "configuration")

	for _, days := range []int{45, 6, 5, 4, 3, 2, 1, 0} {
		at := now.Add(-time.Duration(days) * 24 * time.Hour)
		name := "weclaw-" + at.Format(backupStampLayout) + ".db"
		path := filepath.Join(dir, name)
		writeTestFile(t, path, name)
		writeTestFile(t, path+".state", "fingerprint")
		// Deliberately make mtime disagree with filename time.
		mtime := now.Add(time.Duration(days) * 24 * time.Hour)
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		at := now.Add(-time.Duration(i) * 24 * time.Hour)
		writeTestFile(t, filepath.Join(dir, "weclaw.exe.bak-"+at.Format(backupStampLayout)), "binary")
	}
	writeTestFile(t, filepath.Join(dir, "weclaw.db-wal.failed-"+now.Add(-8*24*time.Hour).Format(backupStampLayout)), "failed")
	boundary := "weclaw.db-wal.failed-" + now.Add(-7*24*time.Hour).Format(backupStampLayout)
	writeTestFile(t, filepath.Join(dir, boundary), "failed boundary")
	writeTestFile(t, filepath.Join(dir, "weclaw.db-shm.failed-"+now.Add(-6*24*time.Hour).Format(backupStampLayout+".123456789")), "failed recent")

	for _, name := range []string{
		"weclaw-production.db",
		"weclaw-20261125.db",
		"weclaw-20261301-120000.db",
		"weclaw-20261125-120000.db.tmp",
		"config.json.bak",
		"weclaw.exe.bak-latest",
		"weclaw.exe.bak-20261125",
		"weclaw.db.failed-latest",
		"weclaw.db.failed-20261301-120000",
		".failed-20260101-120000",
		".bak-20260101-120000",
		"orphan.db.state",
	} {
		writeTestFile(t, filepath.Join(dir, name), "must survive")
	}
	validDirectory := filepath.Join(dir, "weclaw-20200101-120000.db")
	if err := os.Mkdir(validDirectory, 0o700); err != nil {
		t.Fatal(err)
	}

	deleted, err := pruneBackupsAt(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 6 { // three databases, two binaries, one failed artifact
		entries, _ := os.ReadDir(dir)
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("deleted = %d, want 6; remaining: %v", deleted, names)
	}
	for _, days := range []int{45, 6, 5} {
		name := "weclaw-" + now.Add(-time.Duration(days)*24*time.Hour).Format(backupStampLayout) + ".db"
		assertNotExist(t, filepath.Join(dir, name))
		assertNotExist(t, filepath.Join(dir, name+".state"))
	}
	for _, days := range []int{0, 1, 2, 3, 4} {
		name := "weclaw-" + now.Add(-time.Duration(days)*24*time.Hour).Format(backupStampLayout) + ".db"
		assertTestContent(t, filepath.Join(dir, name), name)
		assertTestContent(t, filepath.Join(dir, name+".state"), "fingerprint")
	}
	for _, days := range []int{3, 4} {
		name := "weclaw.exe.bak-" + now.Add(-time.Duration(days)*24*time.Hour).Format(backupStampLayout)
		assertNotExist(t, filepath.Join(dir, name))
	}
	for _, days := range []int{0, 1, 2} {
		name := "weclaw.exe.bak-" + now.Add(-time.Duration(days)*24*time.Hour).Format(backupStampLayout)
		assertTestContent(t, filepath.Join(dir, name), "binary")
	}
	assertNotExist(t, filepath.Join(dir, "weclaw.db-wal.failed-"+now.Add(-8*24*time.Hour).Format(backupStampLayout)))
	assertTestContent(t, filepath.Join(dir, boundary), "failed boundary")
	assertTestContent(t, filepath.Join(dir, "weclaw.db-shm.failed-"+now.Add(-6*24*time.Hour).Format(backupStampLayout+".123456789")), "failed recent")

	assertTestContent(t, filepath.Join(dir, "weclaw.db"), "active database")
	assertTestContent(t, filepath.Join(dir, "config.json"), "configuration")
	for _, name := range []string{
		"weclaw-production.db", "weclaw-20261125.db",
		"weclaw-20261301-120000.db", "weclaw-20261125-120000.db.tmp",
		"config.json.bak", "weclaw.exe.bak-latest",
		"weclaw.exe.bak-20261125", "weclaw.db.failed-latest", "weclaw.db.failed-20261301-120000",
		".failed-20260101-120000", ".bak-20260101-120000", "orphan.db.state",
	} {
		assertTestContent(t, filepath.Join(dir, name), "must survive")
	}
	if info, err := os.Stat(validDirectory); err != nil || !info.IsDir() {
		t.Fatalf("matching directory was removed: %v", err)
	}
}

func TestPruneBackupsAgeAppliesBelowCountLimit(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.Local)
	for _, days := range []int{31, 32} {
		name := "weclaw-" + now.Add(-time.Duration(days)*24*time.Hour).Format(backupStampLayout) + ".db"
		writeTestFile(t, filepath.Join(dir, name), "old")
		writeTestFile(t, filepath.Join(dir, name+".state"), "state")
	}
	deleted, err := pruneBackupsAt(dir, now)
	if err != nil || deleted != 2 {
		t.Fatalf("deleted = %d, err=%v; want 2, nil", deleted, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("entries = %v, err=%v", entries, err)
	}
}

func TestPruneBackupsContinuesAndAggregatesErrors(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.Local)
	oldDB := filepath.Join(dir, "weclaw-"+now.Add(-40*24*time.Hour).Format(backupStampLayout)+".db")
	writeTestFile(t, oldDB, "old database")
	if err := os.Mkdir(oldDB+".state", 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(oldDB+".state", "child"), "blocks sidecar removal")
	oldFailed := filepath.Join(dir, "weclaw.db.failed-"+now.Add(-8*24*time.Hour).Format(backupStampLayout))
	writeTestFile(t, oldFailed, "old failed artifact")

	deleted, err := pruneBackupsAt(dir, now)
	if err == nil || !strings.Contains(err.Error(), "state sidecar") {
		t.Fatalf("err = %v, want sidecar error", err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2 despite sidecar error", deleted)
	}
	assertNotExist(t, oldDB)
	assertNotExist(t, oldFailed)
	if _, err := os.Stat(oldDB + ".state"); err != nil {
		t.Fatalf("blocked sidecar should remain: %v", err)
	}
	if _, err := PruneBackups(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing state directory should return an error")
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertTestContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("%s = %q, %v; want %q", path, data, err, want)
	}
}

func assertNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s still exists: %v", path, err)
	}
}
