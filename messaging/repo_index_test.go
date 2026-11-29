package messaging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoIndexBuildAndSymbolSearch(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc HelloWorld() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := buildRepoIndex(root); err != nil {
		t.Fatal(err)
	}
	index, ok := loadRepoIndex(root)
	if !ok || len(index.Files) != 2 || len(index.Symbols) != 1 {
		t.Fatalf("index=%#v ok=%v", index, ok)
	}
	if index.Symbols[0].Name != "HelloWorld" || index.Symbols[0].Path != "main.go" {
		t.Fatalf("symbol=%#v", index.Symbols[0])
	}
	output, ok := searchRepoIndex(root, "hello", 10)
	if !ok || !strings.Contains(output, "main.go:3") || !strings.Contains(output, "HelloWorld") {
		t.Fatalf("search=%q ok=%v", output, ok)
	}
	if _, err := os.Stat(filepath.Join(root, repoIndexFileName)); err != nil {
		t.Fatalf("index file missing: %v", err)
	}
}
