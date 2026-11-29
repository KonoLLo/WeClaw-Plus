package messaging

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestTaskCenterPersistsAndStops(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	center := NewTaskCenter(db)
	ctx, finish, id := center.Begin(context.Background(), store.ScopedUserID(1, "u1"), "image", "生图", `{"prompt":"猫"}`, true, nil)
	if ctx.Err() != nil {
		t.Fatal("new task context is canceled")
	}
	task, ok, err := center.Get(store.ScopedUserID(1, "u1"), id)
	if err != nil || !ok || task.Status != taskStatusRunning {
		t.Fatalf("task=%#v ok=%v err=%v", task, ok, err)
	}
	labels := center.StopUser(store.ScopedUserID(1, "u1"))
	if len(labels) != 1 || labels[0] != "生图" {
		t.Fatalf("labels=%v", labels)
	}
	if ctx.Err() == nil {
		t.Fatal("stop should cancel task context")
	}
	task, _, _ = center.Get(store.ScopedUserID(1, "u1"), id)
	if task.Status != taskStatusCanceled {
		t.Fatalf("status=%q, want canceled", task.Status)
	}
	finish(taskStatusSucceeded, nil)
	task, _, _ = center.Get(store.ScopedUserID(1, "u1"), id)
	if task.Status != taskStatusCanceled {
		t.Fatalf("finish after stop changed status to %q", task.Status)
	}
}

func TestTaskCenterStopAndFinishRace(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 0; i < 100; i++ {
		center := NewTaskCenter(db)
		_, finish, id := center.Begin(context.Background(), store.ScopedUserID(1, "u1"), "chat", "AI 回复", "{}", true, nil)
		done := make(chan struct{})
		go func() {
			finish(taskStatusSucceeded, nil)
			close(done)
		}()
		labels := center.StopUser(store.ScopedUserID(1, "u1"))
		<-done
		task, _, _ := center.Get(store.ScopedUserID(1, "u1"), id)
		if len(labels) > 0 && task.Status != taskStatusCanceled {
			t.Fatalf("stop lost race: status=%q labels=%v", task.Status, labels)
		}
	}
}

func TestTaskCenterCleanupKeepsRecentHistory(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	center := NewTaskCenter(db)
	old := time.Now().Add(-40 * 24 * time.Hour).UTC()
	for i := 0; i < 205; i++ {
		if err := db.CreateTask(store.Task{
			ID:     fmt.Sprintf("task-%03d", i),
			UserID: store.ScopedUserID(1, "u1"), Kind: "chat", Label: "AI 回复", Status: taskStatusSucceeded,
			CreatedAt: old.Add(time.Duration(i) * time.Minute), UpdatedAt: old,
		}); err != nil {
			t.Fatal(err)
		}
	}
	center.Cleanup()
	var count int
	if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count > 200 {
		t.Fatalf("tasks remaining=%d, want <=200", count)
	}
}

func TestTaskCenterRetryCompletesOriginal(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	center := NewTaskCenter(db)
	userID := store.ScopedUserID(1, "retry-user")
	now := time.Now()
	if err := db.CreateTask(store.Task{ID: "old", UserID: userID, Kind: "chat", Status: "failed", Retryable: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if ok, err := center.ClaimRetry(userID, "old"); err != nil || !ok {
		t.Fatalf("claim=%v err=%v", ok, err)
	}
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx, finish, _ := center.Begin(context.WithValue(base, retryTaskIDKey{}, "old"), userID, "chat", "AI 回复", "{}", true, nil)
	if ctx.Err() != nil {
		t.Fatal("retry context canceled")
	}
	task, _, _ := center.Get(userID, "old")
	if task.Status != "retrying" {
		t.Fatalf("original task must stay retrying while the retry runs: %+v", task)
	}
	finish(taskStatusSucceeded, nil)
	task, _, _ = center.Get(userID, "old")
	if task.Status != taskStatusSucceeded || task.FinishedAt == nil {
		t.Fatalf("original retry not completed after child finished: %+v", task)
	}
}

func TestTaskCenterPersistenceFailureBlocksExecution(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	center := NewTaskCenter(db)
	center.lastCleanup = time.Now()
	ctx, finish, _ := center.Begin(context.Background(), store.ScopedUserID(1, "u1"), "image", "生图", "{}", true, nil)
	if ctx.Err() == nil {
		t.Fatal("execution must be canceled when task cannot be persisted")
	}
	finish(taskStatusSucceeded, nil)
}

func TestTaskCenterMarksInterruptedAndResolvesPrefix(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	center := NewTaskCenter(db)
	now := time.Now().UTC()
	if err := db.CreateTask(store.Task{ID: "abcdef12-3456", UserID: store.ScopedUserID(1, "u1"), Kind: "chat", Label: "AI 回复", Status: taskStatusRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	center.MarkInterrupted()
	task, ok, err := center.Resolve(store.ScopedUserID(1, "u1"), "abcdef12")
	if err != nil || !ok || task.Status != taskStatusInterrupted {
		t.Fatalf("task=%#v ok=%v err=%v", task, ok, err)
	}
	if _, ok, _ := center.Resolve("u2", "abcdef12"); ok {
		t.Fatal("task prefix leaked across users")
	}
}
