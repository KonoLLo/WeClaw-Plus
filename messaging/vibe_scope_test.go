package messaging

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestVibeProjectDirsAreAccountScoped(t *testing.T) {
	root := t.TempDir()
	manager := &VibeManager{cfg: config.VibeConfig{Root: root}}
	firstID := store.ScopedUserID(1, "wx-same")
	secondID := store.ScopedUserID(2, "wx-same")
	firstDir := filepath.Join(root, vibeUserDirName(firstID), "project-a")
	secondDir := filepath.Join(root, vibeUserDirName(secondID), "project-b")
	for dir, meta := range map[string]vibeProjectMeta{
		firstDir:  {ID: "a", UserID: firstID, WorkDir: firstDir},
		secondDir: {ID: "b", UserID: secondID, WorkDir: secondDir},
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "project.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first := manager.projectDirs(firstID)
	if len(first) != 1 || first[0] != firstDir {
		t.Fatalf("account 1 projects=%v", first)
	}
	second := manager.projectDirs(secondID)
	if len(second) != 1 || second[0] != secondDir {
		t.Fatalf("account 2 projects=%v", second)
	}
}

func TestVibeArtifactManagerRestoresOwnerProjectRoot(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "project-a")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(vibeProjectMeta{ID: "a", UserID: scopedU1, Status: "paused", WorkDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "project.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	artifacts := NewArtifactManager(nil, nil)
	manager := &VibeManager{cfg: config.VibeConfig{Root: root}}
	manager.SetArtifactManager(artifacts)
	if got := artifacts.allowedRoots(scopedU1); len(got) == 0 || got[len(got)-1] != dir {
		t.Fatalf("owner project root missing: %v", got)
	}
	if got := artifacts.allowedRoots("account:1/user:other"); len(got) != 1 {
		t.Fatalf("project root leaked to another user: %v", got)
	}
}

func TestVibeProjectReadsRejectSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("root-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "DEVLOG.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if data, err := readVibeProjectFile(root, "DEVLOG.md"); err == nil {
		t.Fatalf("symlink read escaped root: %s", data)
	}
	if err := appendVibeProjectFile(root, "DEVLOG.md", "overwrite"); err == nil {
		t.Fatal("symlink append should be rejected")
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "root-secret" {
		t.Fatalf("outside file changed: %q err=%v", data, err)
	}
}

func TestVibeProjectDirsReadLegacyFlatLayout(t *testing.T) {
	root := t.TempDir()
	manager := &VibeManager{cfg: config.VibeConfig{Root: root}}
	userID := store.ScopedUserID(1, "wx-legacy")
	dir := filepath.Join(root, "legacy-project")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(vibeProjectMeta{ID: "legacy", UserID: userID, WorkDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "project.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := manager.projectDirs(userID); len(got) != 1 || got[0] != dir {
		t.Fatalf("legacy projects=%v", got)
	}
}
