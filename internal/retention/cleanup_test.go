package retention

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanupTreeMissingRootIsNoop(t *testing.T) {
	count, err := CleanupTree(filepath.Join(t.TempDir(), "missing"), time.Hour)
	if err != nil || count != 0 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestCleanupTreeAgeAndRoot(t *testing.T) {
	root := t.TempDir()
	now := time.Now().Add(48 * time.Hour)
	old := now.Add(-2 * time.Hour)
	recent := now.Add(-30 * time.Minute)
	boundary := now.Add(-time.Hour)

	oldFile := filepath.Join(root, "old.txt")
	recentFile := filepath.Join(root, "recent.txt")
	boundaryFile := filepath.Join(root, "boundary.txt")
	writeTestFile(t, oldFile, "old")
	writeTestFile(t, recentFile, "recent")
	writeTestFile(t, boundaryFile, "boundary")
	setTestTime(t, oldFile, old)
	setTestTime(t, recentFile, recent)
	setTestTime(t, boundaryFile, boundary)

	oldDir := filepath.Join(root, "old-dir")
	if err := os.Mkdir(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(oldDir, "fresh-child.txt"), "removed with old directory")
	setTestTime(t, oldDir, old)

	recentDir := filepath.Join(root, "recent-dir")
	if err := os.Mkdir(recentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldChild := filepath.Join(recentDir, "old-child.txt")
	freshChild := filepath.Join(recentDir, "fresh-child.txt")
	writeTestFile(t, oldChild, "old")
	writeTestFile(t, freshChild, "fresh")
	setTestTime(t, oldChild, old)
	setTestTime(t, freshChild, recent)
	setTestTime(t, recentDir, recent)
	setTestTime(t, root, old)

	deleted, err := cleanupTreeAt(root, time.Hour, now)
	if err != nil || deleted != 3 {
		t.Fatalf("deleted = %d, err=%v; want 3, nil", deleted, err)
	}
	assertNotExist(t, oldFile)
	assertNotExist(t, oldDir)
	assertNotExist(t, oldChild)
	assertTestContent(t, recentFile, "recent")
	assertTestContent(t, boundaryFile, "boundary")
	assertTestContent(t, freshChild, "fresh")
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		t.Fatalf("root was removed: %v", err)
	}
}

func TestCleanupTreeDoesNotFollowSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "target.txt")
	writeTestFile(t, target, "outside")
	now := time.Now().Add(48 * time.Hour)
	old := now.Add(-2 * time.Hour)

	oldLink := filepath.Join(root, "old-link")
	if err := os.Symlink(target, oldLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	oldDir := filepath.Join(root, "old-dir")
	if err := os.Mkdir(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkInDir := filepath.Join(oldDir, "link")
	if err := os.Symlink(outside, linkInDir); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	setTestTime(t, oldDir, old)

	deleted, err := cleanupTreeAt(root, time.Hour, now)
	if err != nil || deleted != 2 {
		t.Fatalf("deleted = %d, err=%v; want 2, nil", deleted, err)
	}
	assertNotExist(t, oldLink)
	assertNotExist(t, oldDir)
	assertTestContent(t, target, "outside")
}

func TestCleanupTreeRejectsInvalidInput(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "file")
	writeTestFile(t, path, "keep")
	if _, err := CleanupTree(root, -time.Second); err == nil {
		t.Fatal("negative maxAge should fail")
	}
	assertTestContent(t, path, "keep")
}

func setTestTime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}
