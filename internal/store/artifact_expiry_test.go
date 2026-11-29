package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestUpsertArtifactRefreshesExpiry(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := db.RegisterAccount("bot-a", "wx-a", "A", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	userID := ScopedUserID(account.ID, "u1")
	now := time.Now().UTC()

	first := Artifact{
		ID: "first", UserID: userID, Name: "report.txt", Path: "/tmp/report.txt",
		Source: "test", CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour),
	}
	if _, err := db.UpsertArtifact(first); err != nil {
		t.Fatal(err)
	}

	second := Artifact{
		ID: "second", UserID: userID, Name: "report.txt", Path: "/tmp/report.txt",
		Source: "test", CreatedAt: now.Add(time.Minute), ExpiresAt: now.Add(48 * time.Hour),
	}
	saved, err := db.UpsertArtifact(second)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID != "first" {
		t.Fatalf("unexpired artifact should keep its id, got %q", saved.ID)
	}
	if got, want := saved.ExpiresAt.Unix(), second.ExpiresAt.Unix(); got != want {
		t.Fatalf("expiry not refreshed: got %d want %d", got, want)
	}
}
