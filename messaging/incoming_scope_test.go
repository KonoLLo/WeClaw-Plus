package messaging

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIncomingMediaCleanupRemovesOnlyExpiredFiles(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetSaveDir(t.TempDir())
	dir := filepath.Join(h.mediaSaveDir(), "incoming", "user")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(dir, "old.png")
	newPath := filepath.Join(dir, "new.png")
	if err := os.WriteFile(oldPath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-incomingMediaRetention - time.Hour)
	if err := os.Chtimes(oldPath, old, old); err != nil {
		t.Fatal(err)
	}
	h.cleanupIncomingMedia()
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expired file still exists: %v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("fresh file removed: %v", err)
	}
}

func TestLegacyIncomingFileFallbackIsLimitedToAccountOne(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetSaveDir(t.TempDir())
	path := filepath.Join(h.mediaSaveDir(), "120000_aaaaaaaa_legacy.txt")
	if err := os.WriteFile(path, []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".sidecar.md", []byte("---\nfrom_user_id: u1\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, ok := h.findRecentIncomingFile(scopedU1); !ok || p.Content != "legacy" {
		t.Fatalf("account 1 should recover legacy upload: %#v ok=%v", p, ok)
	}
	if p, ok := h.findRecentIncomingFile("account:2/user:u1"); ok {
		t.Fatalf("account 2 recovered account 1 legacy upload: %#v", p)
	}
}

func TestRecentIncomingFileRecoveryIsAccountScoped(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetSaveDir(t.TempDir())
	write := func(userID, name, body string) {
		t.Helper()
		dir := h.mediaSaveDirForUser(userID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		sidecar := "---\nfrom_user_id: " + userID + "\n---\n"
		if err := os.WriteFile(path+".sidecar.md", []byte(sidecar), 0o600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(-time.Minute)
		_ = os.Chtimes(path, stamp, stamp)
	}
	write(scopedU1, "120000_aaaaaaaa_a.txt", "甲的文件")
	write(scopedU2, "120101_bbbbbbbb_b.txt", "乙的文件")
	first, ok := h.findRecentIncomingFile(scopedU1)
	if !ok || first.Content != "甲的文件" {
		t.Fatalf("first=%#v ok=%v", first, ok)
	}
	second, ok := h.findRecentIncomingFile(scopedU2)
	if !ok || second.Content != "乙的文件" {
		t.Fatalf("second=%#v ok=%v", second, ok)
	}
}
