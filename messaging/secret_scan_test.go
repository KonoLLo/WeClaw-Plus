package messaging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanAndQuarantineSecrets(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("TOKEN=secret-value-1234567890"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nconst key = \"sk-abcdefghijklmnopqrstuvwxyz\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	previous := secretQuarantineBase
	secretQuarantineBase = func() string { return base }
	t.Cleanup(func() { secretQuarantineBase = previous })

	got, err := scanAndQuarantineSecrets(root, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !strings.Contains(strings.Join(got, ","), ".env") || !strings.Contains(strings.Join(got, ","), "main.go") {
		t.Fatalf("quarantined=%v", got)
	}
	if _, err := os.Stat(filepath.Join(root, "README.md")); err != nil {
		t.Fatal("safe file was removed")
	}
	if _, err := os.Stat(filepath.Join(root, ".env")); !os.IsNotExist(err) {
		t.Fatal(".env was not quarantined")
	}
	matches, _ := filepath.Glob(filepath.Join(base, "quarantine", "*", "*", "main.go"))
	if len(matches) != 1 {
		t.Fatalf("quarantine copy missing: %v", matches)
	}
}
