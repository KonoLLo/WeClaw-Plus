package retention

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneDeploymentBackupsKeepsNewestThreeWithinThirtyDays(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	for _, days := range []int{40, 20, 10, 3, 1} {
		dir := filepath.Join(root, now.Add(-time.Duration(days)*24*time.Hour).Format(backupStampLayout))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "weclaw"), "binary")
	}
	for _, name := range []string{"pre-split-20261130-154252", "purge-20261130-154146", "20261130-154252.tmp"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(root, "20200101-000000"), "regular file")

	deleted, err := pruneDeploymentBackupsAt(root, now)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2", deleted)
	}
	entries, _ := os.ReadDir(root)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	for _, name := range []string{
		"pre-split-20261130-154252", "purge-20261130-154146", "20261130-154252.tmp", "20200101-000000",
		now.Add(-1 * 24 * time.Hour).Format(backupStampLayout),
		now.Add(-3 * 24 * time.Hour).Format(backupStampLayout),
		now.Add(-10 * 24 * time.Hour).Format(backupStampLayout),
	} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("expected %s to survive: %v (remaining %v)", name, err, names)
		}
	}
	for _, days := range []int{20, 40} {
		name := now.Add(-time.Duration(days) * 24 * time.Hour).Format(backupStampLayout)
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be pruned, err=%v", name, err)
		}
	}
}

func TestPruneDeploymentBackupsMissingRootIsNotAnError(t *testing.T) {
	deleted, err := pruneDeploymentBackupsAt(filepath.Join(t.TempDir(), "missing"), time.Now())
	if err != nil || deleted != 0 {
		t.Fatalf("deleted=%d err=%v", deleted, err)
	}
}
