package store

import (
	"path/filepath"
	"testing"
)

func TestAccountCountersUpsertAndScope(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.IncrAccountCounter("2026-12-05", 1, "proactive.sent", 1); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrAccountCounter("2026-12-05", 1, "proactive.sent", 1); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrAccountCounter("2026-12-05", 2, "proactive.sent", 1); err != nil {
		t.Fatal(err)
	}
	if err := db.IncrAccountCounter("2026-12-04", 1, "proactive.sent", 5); err != nil {
		t.Fatal(err)
	}
	if n, err := db.AccountCounter("2026-12-05", 1, "proactive.sent"); err != nil || n != 2 {
		t.Fatalf("acct1 today=%d err=%v, want 2", n, err)
	}
	if n, err := db.AccountCounter("2026-12-05", 2, "proactive.sent"); err != nil || n != 1 {
		t.Fatalf("acct2 today=%d err=%v, want 1", n, err)
	}
	if n, err := db.AccountCounter("2026-12-04", 1, "proactive.sent"); err != nil || n != 5 {
		t.Fatalf("acct1 yesterday=%d err=%v, want 5", n, err)
	}
	if n, err := db.AccountCounter("2026-12-05", 0, "proactive.sent"); err != nil || n != 0 {
		t.Fatalf("global bucket=%d err=%v, want 0（不许归到账号0）", n, err)
	}
	// 交件口径：今天"吞/发"了几条 = 一条 SQL 可答，不依赖进程内计数。
	var total int64
	if err := db.SQL().QueryRow(`SELECT COALESCE(SUM(count),0) FROM account_counters WHERE day=? AND kind=?`,
		"2026-12-05", "proactive.sent").Scan(&total); err != nil || total != 3 {
		t.Fatalf("one-SELECT total=%d err=%v, want 3", total, err)
	}
}

func TestDisabledAccountIDs(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.SQL().Exec(`UPDATE accounts SET status='disabled' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	ids, err := db.DisabledAccountIDs()
	if err != nil {
		t.Fatal(err)
	}
	if !ids[1] {
		t.Fatalf("disabled 集合=%v，应含 1", ids)
	}
	if len(ids) != 1 {
		t.Fatalf("disabled 集合=%v，应只有 1", ids)
	}
}
