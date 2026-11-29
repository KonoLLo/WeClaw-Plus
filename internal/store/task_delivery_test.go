package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestTaskDeliveryStatusDoesNotChangeExecutionStatus(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := db.RegisterAccount("bot-delivery", "wx-delivery", "Delivery", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	userID := ScopedUserID(account.ID, "wx-user")
	now := time.Now()
	if err := db.CreateTask(Task{ID: "task-1", UserID: userID, Kind: "image", Label: "生图", Status: "succeeded", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetTaskDelivery(userID, "task-1", "failed", `{"text":"结果"}`, "network down"); err != nil {
		t.Fatal(err)
	}
	task, ok, err := db.GetTask(userID, "task-1")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if task.Status != "succeeded" || task.DeliveryStatus != "failed" || task.Result != `{"text":"结果"}` || task.DeliveryError != "network down" {
		t.Fatalf("task=%#v", task)
	}
	if err := db.SetTaskDelivery(ScopedUserID(account.ID, "other-user"), "task-1", "sent", "", ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-user delivery error=%v, want no rows", err)
	}
	task, _, _ = db.GetTask(userID, "task-1")
	if task.DeliveryStatus != "failed" {
		t.Fatal("another user changed delivery status")
	}
	if err := db.CreateTask(Task{ID: "task-retry", UserID: userID, Kind: "image", Label: "生图", Status: "failed", Retryable: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimTaskRetry(userID, "task-retry")
	if err != nil || !claimed {
		t.Fatalf("first claim=%v err=%v", claimed, err)
	}
	claimed, err = db.ClaimTaskRetry(userID, "task-retry")
	if err != nil || claimed {
		t.Fatalf("second claim=%v err=%v", claimed, err)
	}
	task, _, _ = db.GetTask(userID, "task-retry")
	if task.Status != "retrying" {
		t.Fatalf("claimed task status=%q", task.Status)
	}
}
