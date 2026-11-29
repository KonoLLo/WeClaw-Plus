package retention

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAppendArchivePreservesUTF8(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "ARCHIVE.md")
	if err := AppendArchive(path, "第一行 · 你好\n"); err != nil {
		t.Fatal(err)
	}
	if err := AppendArchive(path, "第二行 · café\n"); err != nil {
		t.Fatal(err)
	}
	assertTestContent(t, path, "第一行 · 你好\n第二行 · café\n")
}

func TestAppendArchiveRotatesOnlyAbove10MiB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ARCHIVE.md")
	initial := bytes.Repeat([]byte("a"), int(ArchiveMaxSize))
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AppendArchive(path, "甲"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Fatalf("exactly 10 MiB rotated prematurely: %v", err)
	}
	if err := AppendArchive(path, "乙"); err != nil {
		t.Fatal(err)
	}
	history, err := os.ReadFile(path + ".1")
	if err != nil || len(history) != int(ArchiveMaxSize)+len("甲") {
		t.Fatalf("history length = %d, err=%v", len(history), err)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != "乙" {
		t.Fatalf("current = %q, err=%v", current, err)
	}
	if _, err := os.Stat(path + ".2"); !os.IsNotExist(err) {
		t.Fatalf("more than one history file exists: %v", err)
	}
}

func TestAppendArchiveReplacesSingleHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ARCHIVE.md")
	writeTestFile(t, path, "1234")
	writeTestFile(t, path+".1", "previous history")
	if err := appendArchive(path, "x", 3); err != nil {
		t.Fatal(err)
	}
	assertTestContent(t, path+".1", "1234")
	assertTestContent(t, path, "x")
	if _, err := os.Stat(path + ".2"); !os.IsNotExist(err) {
		t.Fatalf("unexpected second history: %v", err)
	}
}

func TestAppendArchiveConcurrentAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ARCHIVE.md")
	const (
		workers   = 20
		perWorker = 25
	)
	want := make(map[string]int, workers*perWorker)
	for g := 0; g < workers; g++ {
		for i := 0; i < perWorker; i++ {
			want[fmt.Sprintf("g%02d-%04d\n", g, i)] = 0
		}
	}
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				if err := AppendArchive(path, fmt.Sprintf("g%02d-%04d\n", g, i)); err != nil {
					errCh <- err
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("AppendArchive: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if line == "" {
			continue
		}
		if _, ok := want[line]; !ok {
			t.Fatalf("unexpected or partial archive line %q", line)
		}
		want[line]++
	}
	for line, count := range want {
		if count != 1 {
			t.Fatalf("line %q occurred %d times", line, count)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".weclaw-archive-") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}
}

func TestAppendArchiveErrorsDoNotCorruptCurrentFile(t *testing.T) {
	t.Run("invalid UTF-8", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ARCHIVE.md")
		writeTestFile(t, path, "keep")
		if err := AppendArchive(path, string([]byte{0xff})); err == nil {
			t.Fatal("invalid UTF-8 should fail")
		}
		assertTestContent(t, path, "keep")
	})
	t.Run("rotation failure", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ARCHIVE.md")
		writeTestFile(t, path, "1234")
		if err := os.Mkdir(path+".1", 0o700); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(path+".1", "child"), "block history replacement")
		if err := appendArchive(path, "x", 3); err == nil {
			t.Fatal("expected rotation error")
		}
		assertTestContent(t, path, "1234")
		entries, err := os.ReadDir(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".weclaw-archive-") {
				t.Fatalf("temporary file left behind: %s", entry.Name())
			}
		}
	})
}
