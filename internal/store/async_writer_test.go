package store

import (
	"testing"
	"time"
)

func TestAsyncWriterDrainsOnClose(t *testing.T) {
	db := openCompanionStore(t)
	for i := 0; i < 5; i++ {
		if err := db.SubmitUsage(UsageEvent{UserID: "account:1/user:u1", Agent: "a", Model: "m", Kind: "chat", Success: true, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	db.CloseAsync(3 * time.Second)
	var count int
	if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM usage_events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 5 {
		t.Fatalf("usage rows = %d, want 5 (queue must drain on close)", count)
	}
}

func TestAsyncWriterFallsBackAfterClose(t *testing.T) {
	db := openCompanionStore(t)
	db.CloseAsync(time.Second)
	if err := db.SubmitUsage(UsageEvent{UserID: "account:1/user:u1", Agent: "a", Model: "m", Kind: "chat", Success: true}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM usage_events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("post-close write should run synchronously, rows = %d", count)
	}
}

func TestAsyncArchiveLandsAfterDrain(t *testing.T) {
	db := openCompanionStore(t)
	db.AsyncAppendArchive(1, "u1", "user", "异步归档的冰淇淋记录", "m1", time.Now())
	db.CloseAsync(3 * time.Second)
	hits, err := db.RecallArchive(1, "u1", "冰淇淋", time.Time{}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("async archive not drained: %+v", hits)
	}
}
