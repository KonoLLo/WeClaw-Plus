package messaging

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestSnapshotCheckpointRestoreKeepsNewFiles(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "a.txt")
	if err := os.WriteFile(file, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &CheckpointManager{db: db, dir: t.TempDir()}
	checkpoint, err := manager.Create(context.Background(), scopedU1, root, "before", true)
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.Kind != "snapshot" {
		t.Fatalf("kind=%q, want snapshot", checkpoint.Kind)
	}
	if err := os.WriteFile(file, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "extra.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.Restore(context.Background(), checkpoint); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(file)
	if string(data) != "old" {
		t.Fatalf("restored content=%q, want old", data)
	}
	if _, err := os.Stat(filepath.Join(root, "extra.txt")); err != nil {
		t.Fatalf("unrelated new file was removed: %v", err)
	}
}

func TestRestoreRejectsSymlinkParent(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skip("symlink not available")
	}
	snapshot := filepath.Join(t.TempDir(), "malicious.zip")
	file, err := os.Create(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	entry, err := writer.Create("link/escaped.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = entry.Write([]byte("bad"))
	_ = writer.Close()
	_ = file.Close()
	if err := restoreWorkspaceZip(root, snapshot, ""); err == nil {
		t.Fatal("restore should reject symlink parent")
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("file escaped workspace: %v", err)
	}
}

func TestGitCheckpointRejectsLocalFilters(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "Test"}, {"config", "user.email", "test@example.com"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "a.txt"}, {"commit", "-q", "-m", "initial"}, {"config", "filter.test.clean", "exit 0"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".gitattributes"), []byte("*.txt filter=test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := gitCheckpoint(context.Background(), root); err == nil || !strings.Contains(err.Error(), "过滤器") {
		t.Fatalf("local filter should disable git checkpoint, got %v", err)
	}
}

func TestGitCheckpointRestore(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	file := filepath.Join(root, "a.txt")
	if err := os.WriteFile(file, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", root, "add", "a.txt")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, output)
	}
	cmd = exec.Command("git", "-C", root, "commit", "-q", "-m", "initial")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, output)
	}
	manager := &CheckpointManager{db: db, dir: t.TempDir()}
	if _, err := gitCheckpoint(context.Background(), root); err != nil {
		t.Fatalf("git checkpoint precondition: %v", err)
	}
	checkpoint, err := manager.Create(context.Background(), scopedU1, root, "before", true)
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.Kind != "git" {
		t.Fatalf("kind=%q, want git", checkpoint.Kind)
	}
	if err := os.WriteFile(file, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "extra.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tracked-later.txt"), []byte("keep tracked"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "tracked-later.txt"}, {"commit", "-q", "-m", "later"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	if err := manager.Restore(context.Background(), checkpoint); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(file)
	if string(data) != "old" {
		t.Fatalf("restored content=%q, want old", data)
	}
	if _, err := os.Stat(filepath.Join(root, "extra.txt")); err != nil {
		t.Fatalf("untracked file was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tracked-later.txt")); err != nil {
		t.Fatalf("file tracked after checkpoint was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".git", "HEAD")); err != nil {
		t.Fatalf("original git metadata was not retained: %v", err)
	}
}

func TestRestoreWorkspaceZipAtomicSuccess(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(filepath.Join(root, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "extra.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(t.TempDir(), "snapshot.zip")
	writeCheckpointTestZip(t, snapshot, []checkpointTestZipEntry{
		{name: "a.txt", body: "restored", mode: 0o640},
		{name: ".hidden", body: "secret", mode: 0o600},
		{name: "private/", mode: 0o700},
		{name: "private/b.txt", body: "nested", mode: 0o644},
	})
	if err := restoreWorkspaceZip(root, snapshot, ""); err != nil {
		t.Fatal(err)
	}
	assertCheckpointFile(t, filepath.Join(root, "a.txt"), "restored")
	assertCheckpointFile(t, filepath.Join(root, ".hidden"), "secret")
	assertCheckpointFile(t, filepath.Join(root, "private", "b.txt"), "nested")
	assertCheckpointFile(t, filepath.Join(root, "extra.txt"), "keep")
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(root, "a.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o640 {
			t.Fatalf("mode=%o, want 640", info.Mode().Perm())
		}
	}
}

func TestRestoreWorkspaceZipFailuresLeaveTargetUntouched(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(string) []byte
	}{
		{name: "bad zip", build: func(string) []byte { return []byte("not a zip") }},
		{name: "decompression failure", build: func(snapshot string) []byte {
			writeCheckpointTestZip(t, snapshot, []checkpointTestZipEntry{{name: "bad.txt", body: "unique-payload", mode: 0o600, method: zip.Store}})
			data, err := os.ReadFile(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			i := bytes.Index(data, []byte("unique-payload"))
			if i < 0 {
				t.Fatal("payload not found")
			}
			data[i] ^= 0xff
			return data
		}},
		{name: "zip slip", build: func(string) []byte {
			var buf bytes.Buffer
			w := zip.NewWriter(&buf)
			entry, _ := w.Create("../escaped.txt")
			_, _ = entry.Write([]byte("bad"))
			_ = w.Close()
			return buf.Bytes()
		}},
		{name: "symlink entry", build: func(string) []byte {
			var buf bytes.Buffer
			w := zip.NewWriter(&buf)
			header := &zip.FileHeader{Name: "link", Method: zip.Store}
			header.SetMode(os.ModeSymlink | 0o777)
			entry, _ := w.CreateHeader(header)
			_, _ = entry.Write([]byte("../outside"))
			_ = w.Close()
			return buf.Bytes()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "workspace")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".hidden"), []byte("hidden"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := checkpointTestTree(t, root)
			snapshot := filepath.Join(t.TempDir(), "snapshot.zip")
			if err := os.WriteFile(snapshot, tc.build(snapshot), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := restoreWorkspaceZip(root, snapshot, ""); err == nil {
				t.Fatal("restore should fail")
			}
			after := checkpointTestTree(t, root)
			if before != after {
				t.Fatalf("target changed on failure:\nbefore=%s\nafter=%s", before, after)
			}
		})
	}
}

func TestGitRestoreInstallFailureRollsBack(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	runCheckpointTestGit(t, root, "init", "-q")
	runCheckpointTestGit(t, root, "config", "user.name", "Test")
	runCheckpointTestGit(t, root, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	runCheckpointTestGit(t, root, "add", "a.txt")
	runCheckpointTestGit(t, root, "commit", "-q", "-m", "initial")
	commit := strings.TrimSpace(runCheckpointTestGit(t, root, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "extra.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := checkpointTestTree(t, root)
	configBefore, err := os.ReadFile(filepath.Join(root, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	failingRename := func(old, new string) error {
		if new == root && strings.Contains(filepath.Base(old), ".weclaw-git-restore-") && !strings.HasSuffix(filepath.Base(old), "-backup") {
			return errors.New("injected install failure")
		}
		return os.Rename(old, new)
	}
	if err := gitRestoreWithRename(context.Background(), root, commit, "", failingRename); err == nil {
		t.Fatal("restore should fail")
	}
	assertCheckpointFile(t, filepath.Join(root, "a.txt"), "dirty")
	assertCheckpointFile(t, filepath.Join(root, "extra.txt"), "keep")
	configAfter, err := os.ReadFile(filepath.Join(root, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(configBefore, configAfter) {
		t.Fatal("git config changed")
	}
	if after := checkpointTestTree(t, root); before != after {
		t.Fatalf("git target changed on failure:\nbefore=%s\nafter=%s", before, after)
	}
}

type checkpointTestZipEntry struct {
	name   string
	body   string
	mode   os.FileMode
	method uint16
}

func writeCheckpointTestZip(t *testing.T, path string, entries []checkpointTestZipEntry) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for _, item := range entries {
		header := &zip.FileHeader{Name: item.name, Method: item.method}
		header.SetMode(item.mode)
		entry, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(item.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func runCheckpointTestGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return string(output)
}

func assertCheckpointFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Fatalf("%s=%q, want %q", path, data, want)
	}
}

func checkpointTestTree(t *testing.T, root string) string {
	t.Helper()
	var out strings.Builder
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&out, "%s|%s|%o\n", rel, info.Mode(), info.Mode().Perm())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&out, "%x\n", data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}
