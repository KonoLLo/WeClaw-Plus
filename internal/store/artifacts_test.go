package store

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestArtifactPathMigrationKeepsNewestDuplicate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	userID := ScopedUserID(1, "u1")
	accountID, err := scopedAccountID(userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`DROP INDEX idx_artifacts_account_user_path`); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"old", "new"} {
		if _, err := db.SQL().Exec(`INSERT INTO artifacts(account_id, id, user_id, name, path, created_at, expires_at)
			VALUES(?, ?, ?, 'report', '/tmp/report', ?, ?)`, accountID, id, userID, int64(i+1), int64(i+2)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatalf("reopen with duplicates: %v", err)
	}
	defer db.Close()
	artifact, ok, err := db.GetArtifact(userID, "new")
	if err != nil || !ok {
		t.Fatalf("newest duplicate missing: ok=%v err=%v", ok, err)
	}
	if artifact.CreatedAt.Unix() != 2 {
		t.Fatalf("created_at=%v, want newest row", artifact.CreatedAt)
	}
	if _, ok, err := db.GetArtifact(userID, "old"); err != nil || ok {
		t.Fatalf("old duplicate survived: ok=%v err=%v", ok, err)
	}
	items, err := db.ListArtifacts(userID, 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%#v err=%v", items, err)
	}
}

func TestArtifactConcurrentUpsertSamePath(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	userID := ScopedUserID(1, "u1")
	const workers = 24
	ids := make(chan string, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			saved, err := db.UpsertArtifact(Artifact{
				ID: fmt.Sprintf("artifact-%d", i), UserID: userID, Name: fmt.Sprintf("report-%d", i),
				Path: "/tmp/report", Source: fmt.Sprintf("worker-%d", i), CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
			})
			if err != nil {
				errs <- err
				return
			}
			ids <- saved.ID
		}(i)
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Errorf("concurrent upsert: %v", err)
	}
	returned := make(map[string]bool)
	for id := range ids {
		returned[id] = true
	}
	items, err := db.ListArtifacts(userID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || !returned[items[0].ID] || items[0].Path != "/tmp/report" {
		t.Fatalf("final rows=%#v, want one record returned by a worker", items)
	}
}

func TestArtifactUniqueConstraintSeparatesAccountAndUser(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	secondAccount, err := db.RegisterAccount("bot-b", "owner-b", "B", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, userID := range []string{ScopedUserID(1, "u1"), ScopedUserID(1, "u2"), ScopedUserID(secondAccount.ID, "u1")} {
		if _, err := db.UpsertArtifact(Artifact{ID: userID, UserID: userID, Name: "report", Path: "/tmp/report", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, userID := range []string{ScopedUserID(1, "u1"), ScopedUserID(1, "u2"), ScopedUserID(secondAccount.ID, "u1")} {
		items, err := db.ListArtifacts(userID, 10)
		if err != nil || len(items) != 1 {
			t.Fatalf("user=%s items=%#v err=%v", userID, items, err)
		}
	}
}

func TestArtifactMissingIDOperationsFail(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	userID := ScopedUserID(1, "u1")
	if err := db.MarkArtifactSent(userID, "missing"); err == nil {
		t.Fatal("MarkArtifactSent accepted a nonexistent ID")
	}
	if err := db.DeleteArtifact(userID, "missing"); err == nil {
		t.Fatal("DeleteArtifact accepted a nonexistent ID")
	}
}

func TestDeleteExpiredArtifactsReturnsRemovedRecords(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	userID := ScopedUserID(1, "u1")
	if _, err := db.UpsertArtifact(Artifact{ID: "expired", UserID: userID, Name: "report", Path: "/tmp/report", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	removed, err := db.DeleteExpiredArtifacts(userID)
	if err != nil || len(removed) != 1 || removed[0].ID != "expired" {
		t.Fatalf("removed=%#v err=%v", removed, err)
	}
	removed, err = db.DeleteExpiredArtifacts(userID)
	if err != nil || len(removed) != 0 {
		t.Fatalf("second cleanup removed=%#v err=%v", removed, err)
	}
}
