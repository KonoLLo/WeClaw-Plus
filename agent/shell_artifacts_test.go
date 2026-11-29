package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordShellArtifactsTracksNewAndModifiedFiles(t *testing.T) {
	defer ClearShellArtifactsForTest("u-artifacts")
	root := t.TempDir()
	unchanged := filepath.Join(root, "unchanged.txt")
	modified := filepath.Join(root, "modified.txt")
	if err := os.WriteFile(unchanged, []byte("same"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modified, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := snapshotShellFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	created := filepath.Join(root, "result.customformat")
	if err := os.WriteFile(created, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modified, []byte("new content"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(modified, future, future)
	after, err := snapshotShellFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	recordShellArtifacts("u-artifacts", root, before, after)
	artifacts := TakeShellArtifacts("u-artifacts")
	if len(artifacts) != 2 {
		t.Fatalf("artifacts = %+v, want created and modified only", artifacts)
	}
	seen := map[string]bool{}
	for _, artifact := range artifacts {
		seen[artifact.Path] = true
		if artifact.Root != root {
			t.Fatalf("artifact root = %q, want %q", artifact.Root, root)
		}
	}
	if !seen[created] || !seen[modified] || seen[unchanged] {
		t.Fatalf("unexpected artifact paths: %+v", seen)
	}
}

func TestTakeShellArtifactsDropsExpired(t *testing.T) {
	defer ClearShellArtifactsForTest("u-expired-artifacts")
	shellArtifactStore.Lock()
	shellArtifactStore.items["u-expired-artifacts"] = []ShellArtifact{{Path: "/tmp/old", Root: "/tmp", createdAt: time.Now().Add(-shellArtifactTTL - time.Minute)}}
	shellArtifactStore.Unlock()
	if artifacts := TakeShellArtifacts("u-expired-artifacts"); len(artifacts) != 0 {
		t.Fatalf("expired artifacts returned: %+v", artifacts)
	}
}

func TestServerShellValidateWorkDir(t *testing.T) {
	sh := NewServerShell(0, 0)
	sh.WorkDir = t.TempDir()
	if err := sh.Validate(); err != nil {
		t.Fatalf("valid work_dir rejected: %v", err)
	}
	sh.WorkDir = filepath.Join(t.TempDir(), "missing")
	if err := sh.Validate(); err == nil {
		t.Fatal("missing work_dir accepted")
	}
}

func ClearShellArtifactsForTest(conversationID string) {
	shellArtifactStore.Lock()
	delete(shellArtifactStore.items, conversationID)
	shellArtifactStore.Unlock()
}
