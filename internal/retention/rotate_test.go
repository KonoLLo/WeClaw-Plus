package retention

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRotateWriterAt20MiB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.log")
	w, err := NewRotateWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })

	payload := bytes.Repeat([]byte("x"), int(LogMaxSize))
	n, err := w.Write(payload)
	if err != nil || n != len(payload) {
		t.Fatalf("Write = %d, %v", n, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != LogMaxSize {
		t.Fatalf("active size = %d, want %d", info.Size(), LogMaxSize)
	}
	if n, err := w.Write([]byte("next")); err != nil || n != 4 {
		t.Fatalf("rotating Write = %d, %v", n, err)
	}
	info, err = os.Stat(path + ".1")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != LogMaxSize {
		t.Fatalf("rotated size = %d, want %d", info.Size(), LogMaxSize)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != "next" {
		t.Fatalf("current = %q, err=%v", current, err)
	}
}

func TestRotateWriterKeepsSevenBackups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.log")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.Local)
	w, err := NewRotateWriter(path, RotateConfig{MaxSize: 1, MaxBackups: LogBackups, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })

	for i := 0; i < 9; i++ {
		if _, err := w.Write([]byte{byte('a' + i)}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	var backups []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "weclaw.log.") {
			backups = append(backups, entry.Name())
		}
	}
	if len(backups) != 7 {
		t.Fatalf("backups = %v, want 7", backups)
	}
	for i := 1; i <= 7; i++ {
		data, err := os.ReadFile(path + "." + strconv.Itoa(i))
		want := byte('a' + 8 - i)
		if err != nil || len(data) != 1 || data[0] != want {
			t.Fatalf("backup %d = %q, %v; want %q", i, data, err, want)
		}
	}
	if _, err := os.Stat(path + ".8"); !os.IsNotExist(err) {
		t.Fatalf("eighth backup still exists: %v", err)
	}
}

func TestRotateWriterCrossDate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.log")
	now := time.Date(2026, 11, 25, 23, 59, 59, 0, time.Local)
	w, err := NewRotateWriter(path, RotateConfig{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if _, err := w.Write([]byte("old")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	if _, err := w.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(path + ".1")
	if err != nil || string(old) != "old" {
		t.Fatalf("history = %q, %v", old, err)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != "new" {
		t.Fatalf("current = %q, %v", current, err)
	}
}

func TestRotateWriterConcurrentWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.log")
	w, err := NewRotateWriter(path, RotateConfig{MaxSize: 32 << 10})
	if err != nil {
		t.Fatal(err)
	}
	const (
		workers   = 16
		perWorker = 500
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
				if _, err := fmt.Fprintf(w, "g%02d-%04d\n", g, i); err != nil {
					errCh <- err
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent Write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	got := make(map[string]int, len(want))
	for i := 0; i <= LogBackups; i++ {
		name := path
		if i > 0 {
			name += "." + strconv.Itoa(i)
		}
		data, err := os.ReadFile(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.SplitAfter(string(data), "\n") {
			if line == "" {
				continue
			}
			if _, ok := want[line]; !ok {
				t.Fatalf("unexpected or partial log line %q", line)
			}
			got[line]++
		}
	}
	if len(got) != len(want) {
		t.Fatalf("got %d unique lines, want %d", len(got), len(want))
	}
	for line := range want {
		if got[line] != 1 {
			t.Fatalf("line %q occurred %d times", line, got[line])
		}
	}
}

func TestRotateWriterReturnsErrors(t *testing.T) {
	t.Run("constructor", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "directory")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := NewRotateWriter(path); err == nil {
			t.Fatal("expected constructor error")
		}
	})
	t.Run("closed", func(t *testing.T) {
		w, err := NewRotateWriter(filepath.Join(t.TempDir(), "weclaw.log"))
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("Write after Close = %v", err)
		}
	})
	t.Run("rotation", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "weclaw.log")
		w, err := NewRotateWriter(path, RotateConfig{MaxSize: 1})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		if _, err := w.Write([]byte("a")); err != nil {
			t.Fatal(err)
		}
		blocked := path + ".7"
		if err := os.MkdirAll(blocked, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(blocked, "child"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		n, err := w.Write([]byte("b"))
		if err == nil || n != 0 {
			t.Fatalf("Write = %d, %v; want 0 and rotation error", n, err)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil || string(data) != "a" {
			t.Fatalf("active log changed after failed rotation: %q, %v", data, readErr)
		}
		if _, err := w.Write([]byte("c")); err == nil {
			t.Fatal("rotation failure was silently bypassed")
		}
	})
}
