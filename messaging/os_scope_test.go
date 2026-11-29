package messaging

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestVibeShellUserResolverSeparatesAccounts(t *testing.T) {
	manager := &VibeManager{shellUser: "legacy"}
	manager.SetShellUserResolver(func(userID string) string {
		accountID, _, _ := store.ParseScopedUserID(userID)
		if accountID == 2 {
			return "weclaw2"
		}
		return "weclaw1"
	})
	if got := manager.shellUserFor(store.ScopedUserID(1, "same")); got != "weclaw1" {
		t.Fatalf("account 1 shell user=%q", got)
	}
	if got := manager.shellUserFor(store.ScopedUserID(2, "same")); got != "weclaw2" {
		t.Fatalf("account 2 shell user=%q", got)
	}
}

func TestVibeRepoWriteRejectsGitMetadata(t *testing.T) {
	handler := &vibeRepoHandler{manager: &VibeManager{}, root: t.TempDir(), userID: store.ScopedUserID(1, "wx-user")}
	if _, err := handler.FileWrite(context.Background(), ".git/config", "malicious"); err == nil {
		t.Fatal("repo tool must reject .git writes")
	}
}

func TestOfficeForRootsRejectsOtherAccountFiles(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "account-1")
	second := filepath.Join(dir, "account-2")
	for _, root := range []string{first, second} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	foreign := filepath.Join(second, "foreign.docx")
	if err := os.WriteFile(foreign, []byte("not a real docx"), 0o600); err != nil {
		t.Fatal(err)
	}
	editor, err := NewOfficeEditor(config.OfficeConfig{Enabled: true}, []string{first, second})
	if err != nil {
		t.Fatal(err)
	}
	scoped := editor.ForRoots([]string{first})
	if _, err := scoped.OfficeInspect(context.Background(), foreign); err == nil {
		t.Fatal("account-scoped Office editor accepted another account's path")
	}
}
