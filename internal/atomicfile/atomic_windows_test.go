package atomicfile

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// Hold a real Windows handle without FILE_SHARE_DELETE to force replacement
// to fail, then verify the original is unchanged and a later write succeeds.
func TestWriteFileLockedDestinationPreserved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	wpath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(wpath, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = windows.CloseHandle(handle)
		}
	}()
	if err := WriteFile(path, []byte("replacement"), 0o600); err == nil {
		t.Fatal("replacement should fail while destination disallows delete sharing")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Fatalf("original was not preserved: data=%q err=%v", data, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("unexpected files=%+v err=%v", entries, err)
	}
	if err := windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	closed = true
	if err := WriteFile(path, []byte("replacement"), 0o600); err != nil {
		t.Fatalf("replacement after unlocking failed: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "replacement" {
		t.Fatalf("replacement was not installed: data=%q err=%v", data, err)
	}
}
