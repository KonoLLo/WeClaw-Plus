package messaging

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestRetryParentStatusFollowsNewTask(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := db.RegisterAccount("bot-retry", "wx-retry", "Retry", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	userID := store.ScopedUserID(account.ID, "u1")
	now := time.Now().UTC()
	if err := db.CreateTask(store.Task{
		ID: "parent", UserID: userID, Kind: "chat", Label: "parent",
		Status: taskStatusFailed, Retryable: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	center := NewTaskCenter(db)
	if ok, err := center.ClaimRetry(userID, "parent"); err != nil || !ok {
		t.Fatalf("claim retry ok=%v err=%v", ok, err)
	}

	retryCtx := context.WithValue(context.Background(), retryTaskIDKey{}, "parent")
	_, finish, _ := center.Begin(retryCtx, userID, "chat", "child", "", false, nil)

	parent, ok, err := center.Resolve(userID, "parent")
	if err != nil || !ok {
		t.Fatalf("resolve parent ok=%v err=%v", ok, err)
	}
	if parent.Status != "retrying" {
		t.Fatalf("parent must stay retrying while child runs, got %q", parent.Status)
	}

	finish(taskStatusFailed, errors.New("boom"))
	parent, _, _ = center.Resolve(userID, "parent")
	if parent.Status != taskStatusFailed {
		t.Fatalf("parent should follow child failure, got %q", parent.Status)
	}
}
