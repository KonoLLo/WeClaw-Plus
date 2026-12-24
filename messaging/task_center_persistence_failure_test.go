package messaging

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestTaskCenterPersistenceFailureReleasesPublishedTask(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	center := NewTaskCenter(db)
	center.lastCleanup = time.Now()
	if _, err := db.SQL().Exec(`CREATE TRIGGER reject_fixture_task BEFORE INSERT ON tasks BEGIN SELECT RAISE(ABORT, 'fixture rejects task'); END`); err != nil {
		t.Fatal(err)
	}
	// Prevent the insert from reaching the trigger until the active task is
	// published. Keep a reference as a concurrent stop request would.
	tx, err := db.SQL().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO schema_meta(key,value) VALUES('fixture_task_write_lock','1')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan context.Context, 1)
	userID := store.ScopedUserID(1, "fixture")
	go func() {
		ctx, _, _ := center.Begin(context.Background(), userID, "chat", "fixture", "{}", true, nil)
		done <- ctx
	}()
	var task *activeTask
	deadline := time.Now().Add(3 * time.Second)
	for task == nil && time.Now().Before(deadline) {
		center.mu.Lock()
		for _, candidate := range center.active {
			task = candidate
		}
		center.mu.Unlock()
		if task == nil {
			time.Sleep(time.Millisecond)
		}
	}
	if task == nil {
		t.Fatal("could not observe task during blocked insert")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case ctx := <-done:
		if ctx.Err() == nil {
			t.Error("persistence failure did not cancel execution")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("failed Begin did not return")
	}
	if !task.mu.TryLock() {
		t.Fatal("published task lock was never released; a concurrent stop could block")
	}
	defer task.mu.Unlock()
	if !task.finished || task.finalStatus != taskStatusFailed {
		t.Errorf("failed task has inconsistent terminal state: finished=%v status=%q", task.finished, task.finalStatus)
	}
}
