package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRecordLifeSocialEventIsIdempotent(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "social-events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 4, 20, 0, 0, 0, time.Local)
	created, err := db.RecordLifeSocialEvent(1, "u1", "2026-12-04", "小鱼", "meet", "一起去市集", "plan", now)
	if err != nil || !created {
		t.Fatalf("first insert created=%v err=%v", created, err)
	}
	created, err = db.RecordLifeSocialEvent(1, "u1", "2026-12-04", "小鱼", "meet", "一起去市集", "plan", now)
	if err != nil || created {
		t.Fatalf("duplicate insert created=%v err=%v", created, err)
	}
	if _, err := db.RecordLifeSocialEvent(1, "u1", "2026-12-05", "阿岚", "help", "帮她搬了花盆", "plan", now); err != nil {
		t.Fatal(err)
	}
	events, err := db.ListLifeSocialEventsBetween(1, "u1", "2026-12-04", "2026-12-05", 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	if events[0].Day != "2026-12-05" || events[0].TieName != "阿岚" {
		t.Fatalf("newest first expected, got %#v", events[0])
	}
}

func TestRecordLifeSocialEventSkipsEmptySummary(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "social-empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	created, err := db.RecordLifeSocialEvent(1, "u1", "2026-12-04", "小鱼", "meet", "   ", "plan", time.Now())
	if err != nil || created {
		t.Fatalf("empty summary created=%v err=%v", created, err)
	}
}
