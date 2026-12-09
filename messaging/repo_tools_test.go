package messaging

import (
	"archive/zip"
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func testVibeShellUser(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return ""
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if current.Uid == "0" {
		t.Skip("repo tool tests need a non-root user for permission checks")
	}
	return current.Username
}

func TestVibeRepoImportTreeSearchRead(t *testing.T) {
	root := t.TempDir()
	zipPath := filepath.Join(root, "repo.zip")
	file, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	entry, _ := writer.Create("repo/main.go")
	_, _ = entry.Write([]byte("package main\n\nfunc main() {}\n"))
	_ = writer.Close()
	_ = file.Close()

	manager := &VibeManager{shellUser: testVibeShellUser(t)}
	handler := newVibeRepoHandler(manager, &vibeTask{}, scopedU1, root)
	result, err := handler.WorkspaceImport(context.Background(), "", zipPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "source") {
		t.Fatalf("import result=%q", result)
	}
	tree, err := handler.RepoTree(context.Background(), "source", 2)
	if err != nil || !strings.Contains(tree, "main.go") {
		t.Fatalf("tree=%q err=%v", tree, err)
	}
	if strings.Contains(tree, repoIndexFileName) {
		t.Fatalf("index file leaked into tree: %q", tree)
	}
	found, err := handler.RepoSearch(context.Background(), "source", "func main", 10)
	if err != nil || !strings.Contains(found, "main.go:3") {
		t.Fatalf("search=%q err=%v", found, err)
	}
	content, err := handler.RepoRead(context.Background(), "source/main.go", 1, 3)
	if err != nil || !strings.Contains(content, "package main") {
		t.Fatalf("read=%q err=%v", content, err)
	}
	if _, err := handler.RepoRead(context.Background(), "../outside.go", 1, 2); err == nil {
		t.Fatal("path escape was accepted")
	}
}

func TestVibeRepoFileWriteCreatesCheckpoint(t *testing.T) {
	skipIfNoRealHome(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "Test"}, {"config", "user.email", "test@example.com"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("initial"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", root, "add", "README.md")
	_, _ = cmd.CombinedOutput()
	cmd = exec.Command("git", "-C", root, "commit", "-q", "-m", "initial")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, output)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := &VibeManager{shellUser: testVibeShellUser(t), checkpoints: NewCheckpointManager(db)}
	task := &vibeTask{meta: vibeProjectMeta{ID: "p1", WorkDir: root, Status: "executing"}}
	handler := newVibeRepoHandler(manager, task, scopedU1, root)
	if _, err := handler.FileWrite(context.Background(), "src/main.go", "package main\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "src", "main.go"))
	if err != nil || string(data) != "package main\n" {
		t.Fatalf("written=%q err=%v", data, err)
	}
	if task.meta.CheckpointID == "" || len(task.meta.ModifiedFiles) != 1 {
		t.Fatalf("task meta=%#v", task.meta)
	}
}

func TestVibeRepoTestRunRejectsUnsafeCommand(t *testing.T) {
	handler := &vibeRepoHandler{manager: &VibeManager{}, root: t.TempDir(), userID: scopedU1}
	if _, err := handler.TestRun(context.Background(), "rm -rf /"); err == nil {
		t.Fatal("unsafe test command was accepted")
	}
}
