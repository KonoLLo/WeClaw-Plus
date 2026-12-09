package messaging

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestArtifactCleanIsUserScoped(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	path := filepath.Join(root, "shared.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewArtifactManager(db)
	manager.AddRootsForAccount(1, root)
	first, err := manager.Register(store.ScopedUserID(1, "u1"), path, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.Register(store.ScopedUserID(1, "u2"), path, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`UPDATE artifacts SET expires_at=?`, time.Now().Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	count, err := manager.Clean(store.ScopedUserID(1, "u1"))
	if err != nil || count != 1 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	if _, ok, _ := db.GetArtifact(store.ScopedUserID(1, "u1"), first.ID); ok {
		t.Fatal("u1 artifact was not cleaned")
	}
	if _, ok, _ := db.GetArtifact(store.ScopedUserID(1, "u2"), second.ID); !ok {
		t.Fatal("u2 artifact was cleaned by u1")
	}
}

func TestArtifactUserRootsAreIsolated(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	path := filepath.Join(root, "vibe-output.txt")
	if err := os.WriteFile(path, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewArtifactManager(db)
	firstUser := store.ScopedUserID(1, "u1")
	secondUser := store.ScopedUserID(1, "u2")
	manager.AddRootsForUser(firstUser, root)
	if _, err := manager.Register(firstUser, path, "vibe", ""); err != nil {
		t.Fatalf("owner should register project artifact: %v", err)
	}
	if _, err := manager.Register(secondUser, path, "vibe", ""); err == nil || !strings.Contains(err.Error(), "不在允许") {
		t.Fatalf("another user must not register the same project path: %v", err)
	}
}

func TestArtifactImportUsesPerUserDirectory(t *testing.T) {
	skipIfNotRoot(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	db, err := store.Open(filepath.Join(home, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := NewArtifactManager(db)
	firstAccount, err := db.RegisterAccount("bot-a", "same", "A", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	secondAccount, err := db.RegisterAccount("bot-b", "same", "B", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	firstUser := store.ScopedUserID(firstAccount.ID, "same")
	secondUser := store.ScopedUserID(secondAccount.ID, "same")
	source := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(source, []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := manager.Import(firstUser, source, "test")
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.Import(secondUser, source, "test")
	if err != nil {
		t.Fatal(err)
	}
	if first.Path == second.Path {
		t.Fatal("different accounts must not import into the same artifact path")
	}
	if !strings.Contains(first.Path, artifactUserDirName(firstUser)) {
		t.Fatalf("first artifact path is not account-scoped: %s", first.Path)
	}
	if artifactDisplayName(first.Name) != "report.txt" {
		t.Fatalf("artifact name leaked internal UUID: %q", first.Name)
	}
}

func TestArtifactDisplayNameStripsLegacyUUID(t *testing.T) {
	name := "585c6bcd-a84b-4363-ab9c-0eff892af447_表格.xlsx"
	if got := artifactDisplayName(name); got != "表格.xlsx" {
		t.Fatalf("artifactDisplayName() = %q", got)
	}
}

func TestArtifactManagerRegisterResolveAndClean(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	path := filepath.Join(root, "report.xlsx")
	if err := os.WriteFile(path, []byte("xlsx"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewArtifactManager(db)
	manager.AddRootsForAccount(1, root)
	artifact, err := manager.Register(store.ScopedUserID(1, "u1"), path, "office", "")
	if err != nil {
		t.Fatal(err)
	}
	items, err := manager.List(store.ScopedUserID(1, "u1"), 10)
	if err != nil || len(items) != 1 || items[0].ID != artifact.ID {
		t.Fatalf("items=%#v err=%v", items, err)
	}
	resolved, ok, err := manager.Resolve(store.ScopedUserID(1, "u1"), artifact.ID[:8])
	if err != nil || !ok || resolved.Path != path {
		t.Fatalf("resolved=%#v ok=%v err=%v", resolved, ok, err)
	}
	if _, ok, _ := manager.Resolve(store.ScopedUserID(1, "u2"), artifact.ID[:8]); ok {
		t.Fatal("artifact leaked across users")
	}
	if _, err := db.SQL().Exec(`UPDATE artifacts SET expires_at=? WHERE id=?`, time.Now().Add(-time.Hour).Unix(), artifact.ID); err != nil {
		t.Fatal(err)
	}
	count, err := manager.Clean(store.ScopedUserID(1, "u1"))
	if err != nil || count != 1 {
		t.Fatalf("clean count=%d err=%v", count, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("clean removed source file: %v", err)
	}
}

func TestArtifactManagerConcurrentRegisterSamePath(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	path := filepath.Join(root, "report.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewArtifactManager(db)
	manager.AddRootsForAccount(1, root)
	userID := store.ScopedUserID(1, "u1")
	const workers = 24
	ids := make(chan string, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			artifact, err := manager.Register(userID, path, fmt.Sprintf("worker-%d", i), "")
			if err != nil {
				errs <- err
				return
			}
			ids <- artifact.ID
		}(i)
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Errorf("concurrent register: %v", err)
	}
	returned := make(map[string]bool)
	for id := range ids {
		returned[id] = true
	}
	items, err := db.ListArtifacts(userID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("registered %d artifacts for the same path, want 1", len(items))
	}
	if !returned[items[0].ID] || items[0].Path != path {
		t.Fatalf("final record was not returned by a registration: %#v", items[0])
	}
}

func TestArtifactCleanReportsManagedFileResidue(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	db, err := store.Open(filepath.Join(home, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	userID := store.ScopedUserID(1, "u1")
	path := filepath.Join(DefaultAttachmentWorkspace(), "artifacts", artifactUserDirName(userID), "blocked.txt")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewArtifactManager(db)
	artifact, err := manager.Register(userID, path, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "residue"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`UPDATE artifacts SET expires_at=? WHERE id=?`, time.Now().Add(-time.Hour).Unix(), artifact.ID); err != nil {
		t.Fatal(err)
	}
	count, err := manager.Clean(userID)
	if err == nil || count != 1 {
		t.Fatalf("count=%d err=%v, want one DB deletion and a file error", count, err)
	}
	if !strings.Contains(err.Error(), "已删除 1 条数据库记录") || !strings.Contains(err.Error(), "仍有残留") || !strings.Contains(err.Error(), path) {
		t.Fatalf("error does not distinguish DB deletion from file residue: %v", err)
	}
	if _, ok, getErr := db.GetArtifact(userID, artifact.ID); getErr != nil || ok {
		t.Fatalf("DB record should already be deleted: ok=%v err=%v", ok, getErr)
	}
	if _, statErr := os.Stat(filepath.Join(path, "residue")); statErr != nil {
		t.Fatalf("test residue unexpectedly disappeared: %v", statErr)
	}
}

type artifactTestQuotaSource struct{}

func (artifactTestQuotaSource) StorageQuota(int64) (int64, bool, error) {
	return 4, false, nil
}

func TestArtifactQuotaGateRejectsRegisterAndImportBeforeWrites(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	db, err := store.Open(filepath.Join(home, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	source := filepath.Join(root, "report.txt")
	if err := os.WriteFile(source, []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewArtifactManager(db)
	storageManager := &storage.Manager{
		RootParent: filepath.Join(t.TempDir(), "root"), HomeParent: t.TempDir(),
		ReserveBytes: 1, QuotaSource: artifactTestQuotaSource{},
	}
	if err := os.MkdirAll(storageManager.AccountRoot(1), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storageManager.AccountRoot(1), "used"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Match cmd startup order: the artifact manager is attached before storage.
	handler := NewHandler(nil, nil)
	handler.SetArtifactManager(manager)
	handler.SetStorageManager(storageManager)
	defer handler.SetStorageManager(nil)
	userID := store.ScopedUserID(1, "owner")
	manager.AddRootsForAccount(1, root)
	if _, err := manager.Register(userID, source, "test", ""); err == nil || !strings.Contains(err.Error(), quotaExceededMessage) {
		t.Fatalf("Register quota error=%v", err)
	}
	items, err := db.ListArtifacts(userID, 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("rejected Register wrote artifacts: items=%#v err=%v", items, err)
	}
	if _, err := manager.Import(userID, source, "test"); err == nil || !strings.Contains(err.Error(), quotaExceededMessage) {
		t.Fatalf("Import quota error=%v", err)
	}
	artifactRoot := filepath.Join(DefaultAttachmentWorkspace(), "artifacts")
	if _, err := os.Stat(artifactRoot); !os.IsNotExist(err) {
		t.Fatalf("rejected Import created artifact directories: %v", err)
	}
}

func TestArtifactManagerMarkSentMissing(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := NewArtifactManager(db).MarkSent(store.ScopedUserID(1, "u1"), "missing"); err == nil {
		t.Fatal("MarkSent accepted a nonexistent artifact")
	}
}

func TestOpenAttachmentWithinRootsRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if file, _, err := openAttachmentWithinRoots(link, []string{root}); err == nil {
		file.Close()
		t.Fatal("symlink pointing outside the root was opened")
	}

	inside := filepath.Join(root, "ok.txt")
	if err := os.WriteFile(inside, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, info, err := openAttachmentWithinRoots(inside, []string{root})
	if err != nil {
		t.Fatalf("regular file inside root was rejected: %v", err)
	}
	defer file.Close()
	if info.Size() != 2 {
		t.Fatalf("unexpected size %d", info.Size())
	}
}

type fixedQuotaSource int64

func (q fixedQuotaSource) StorageQuota(int64) (int64, bool, error) {
	return int64(q), false, nil
}

func TestArtifactRegisterRejectsOversizedFileUnderQuota(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	db, err := store.Open(filepath.Join(home, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	root := t.TempDir()
	path := filepath.Join(root, "big.bin")
	if err := os.WriteFile(path, make([]byte, 200), 0o600); err != nil {
		t.Fatal(err)
	}
	storageManager := &storage.Manager{
		RootParent: filepath.Join(t.TempDir(), "root"), HomeParent: t.TempDir(),
		ReserveBytes: 1, QuotaSource: fixedQuotaSource(100),
	}
	if err := os.MkdirAll(storageManager.AccountRoot(1), 0o700); err != nil {
		t.Fatal(err)
	}
	manager := NewArtifactManager(db)
	manager.AddRootsForAccount(1, root)
	manager.SetStorageManager(storageManager)

	if _, err := manager.Register(store.ScopedUserID(1, "u"), path, "test", ""); err == nil || !strings.Contains(err.Error(), quotaExceededMessage) {
		t.Fatalf("oversized file under quota must be rejected: %v", err)
	}
}

func TestArtifactAllowedRootsAreAccountScoped(t *testing.T) {
	manager := NewArtifactManager(nil)
	rootA := t.TempDir()
	rootB := t.TempDir()
	manager.AddRootsForAccount(1, rootA)
	manager.AddRootsForAccount(2, rootB)

	userA := store.ScopedUserID(1, "u")
	rootsA := manager.allowedRoots(userA)
	if !containsString(rootsA, rootA) {
		t.Fatalf("account 1 root missing: %v", rootsA)
	}
	for _, root := range rootsA {
		if root == rootB {
			t.Fatalf("account 1 can reach account 2 root: %v", root)
		}
	}
	for _, root := range manager.allowedRoots(store.ScopedUserID(2, "u")) {
		if root == rootA {
			t.Fatalf("account 2 can reach account 1 root: %v", root)
		}
	}
}
