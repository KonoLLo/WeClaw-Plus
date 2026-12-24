package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileReplacesWithoutTempFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	if err := WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "new" {
		t.Fatalf("data = %q err=%v", data, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("temporary files were left behind: %+v", entries)
	}
}

func TestWriteFileFailedReplacementPreservesOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("fixture replacement failed")
	calls := 0
	err := writeFile(path, []byte("replacement"), 0o600, func(src, dst string) error {
		calls++
		if dst != path {
			t.Fatalf("unexpected replacement destination %s", dst)
		}
		if data, err := os.ReadFile(src); err != nil || string(data) != "replacement" {
			t.Fatalf("temporary data=%q err=%v", data, err)
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("error=%v want injected failure", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Errorf("original was lost: data=%q err=%v", data, err)
	}
	if calls != 1 {
		t.Errorf("replacement attempted %d times, want 1", calls)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Errorf("unexpected files=%+v err=%v", entries, err)
	}
}

func TestWriteFileFailedInitialInstallLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	failure := errors.New("fixture replacement failure")
	if err := writeFile(path, []byte("fixture"), 0o600, func(string, string) error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("error=%v want fixture failure", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("unexpected files after failed initial write: %+v err=%v", entries, err)
	}
}
