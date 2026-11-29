package messaging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCronStoreCorruptFileIsBackedUpBeforeOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs.json")
	corrupt := `{"version":1,"jobs":[{"id":"a"`
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewCronStore(path)
	if err := store.Load(); err == nil {
		t.Fatal("corrupt store loaded without error")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("corrupt file should be moved aside, stat err=%v", err)
	}
	backups, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected one backup, got %v err=%v", backups, err)
	}
	data, err := os.ReadFile(backups[0])
	if err != nil || string(data) != corrupt {
		t.Fatalf("backup content changed: %q err=%v", data, err)
	}
	if err := store.Save(); err != nil {
		t.Fatalf("save after backup should work: %v", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(saved), `"jobs":[{"id":"a"`) {
		t.Fatalf("new store should not resurrect corrupt content: %q err=%v", saved, err)
	}
}
