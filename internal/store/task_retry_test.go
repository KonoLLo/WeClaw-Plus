package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestTaskDeliveryClaimIsExclusive(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	userID := ScopedUserID(1, "delivery-user")
	now := time.Now()
	if err := db.CreateTask(Task{ID: "delivery", UserID: userID, Kind: "chat", Status: "succeeded", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetTaskDelivery(userID, "delivery", "failed", `{}`, "offline"); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.ClaimTaskDelivery(userID, "delivery"); err != nil || !ok {
		t.Fatalf("first claim=%v err=%v", ok, err)
	}
	if ok, err := db.ClaimTaskDelivery(userID, "delivery"); err != nil || ok {
		t.Fatalf("concurrent claim=%v err=%v", ok, err)
	}
	if _, err := db.SQL().Exec(`UPDATE tasks SET updated_at=? WHERE id='delivery'`, time.Now().Add(-3*time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.ClaimTaskDelivery(userID, "delivery"); err != nil || ok {
		t.Fatalf("stale timestamp alone must not reclaim an active delivery: %v %v", ok, err)
	}
	if n, err := db.RecoverInterruptedTaskDeliveries(); err != nil || n != 1 {
		t.Fatalf("startup recovery=%d err=%v", n, err)
	}
	if ok, err := db.ClaimTaskDelivery(userID, "delivery"); err != nil || !ok {
		t.Fatalf("recovered claim=%v err=%v", ok, err)
	}
}

func TestTaskRetryCompletesAndTimesOut(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	userID := ScopedUserID(1, "retry-user")
	now := time.Now()
	for _, id := range []string{"ok", "stale"} {
		if err := db.CreateTask(Task{ID: id, UserID: userID, Kind: "chat", Status: "failed", Retryable: true, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.ClaimTaskRetry(userID, id); err != nil || !ok {
			t.Fatalf("claim %s: %v %v", id, ok, err)
		}
	}
	if err := db.CompleteTaskRetry(userID, "ok", "succeeded", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteTaskRetry(userID, "ok", "failed", "late"); err != nil {
		t.Fatal(err)
	}
	task, _, _ := db.GetTask(userID, "ok")
	if task.Status != "succeeded" || task.FinishedAt == nil {
		t.Fatalf("late result changed completed retry: %+v", task)
	}
	if _, err := db.SQL().Exec(`UPDATE tasks SET updated_at=? WHERE id='stale'`, time.Now().Add(-31*time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CleanupTasks(30*24*time.Hour, 200); err != nil {
		t.Fatal(err)
	}
	task, _, _ = db.GetTask(userID, "stale")
	if task.Status != "interrupted" {
		t.Fatalf("stale retry status=%q", task.Status)
	}
	if _, err := db.MarkInterruptedTasks(); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateTask(userID, "missing", "failed", "", nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing update error=%v", err)
	}
}
