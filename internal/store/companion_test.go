package store

import (
	"testing"
	"time"
)

func openCompanionStore(t *testing.T) *DB {
	t.Helper()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestArchiveRecallTrigramAndShortFallback(t *testing.T) {
	db := openCompanionStore(t)
	now := time.Now()
	if err := db.AppendArchive(1, "u1", "user", "今天去西湖吃了草莓冰淇淋", "m1", now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendArchive(1, "u1", "assistant", "那家店在南山路，叫冰冰乐", "m2", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	hits, err := db.RecallArchive(1, "u1", "冰淇淋", now.Add(-24*time.Hour), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Text != "今天去西湖吃了草莓冰淇淋" || hits[0].Role != "user" {
		t.Fatalf("trigram hits = %+v", hits)
	}

	// 两字关键词触发 LIKE 兜底（trigram 至少需要三个字符）。
	hits, err = db.RecallArchive(1, "u1", "草莓", now.Add(-24*time.Hour), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID == 0 {
		t.Fatalf("short keyword fallback hits = %+v", hits)
	}
}

func TestArchiveIsolationByAccountAndWindow(t *testing.T) {
	db := openCompanionStore(t)
	now := time.Now()
	if err := db.AppendArchive(1, "u1", "user", "秘密冰淇淋", "m1", now); err != nil {
		t.Fatal(err)
	}
	if hits, _ := db.RecallArchive(2, "u1", "冰淇淋", time.Time{}, 5); len(hits) != 0 {
		t.Fatalf("other account must not see archive: %+v", hits)
	}
	if hits, _ := db.RecallArchive(1, "u2", "冰淇淋", time.Time{}, 5); len(hits) != 0 {
		t.Fatalf("other user must not see archive: %+v", hits)
	}
	if hits, _ := db.RecallArchive(1, "u1", "冰淇淋", now.Add(time.Hour), 5); len(hits) != 0 {
		t.Fatalf("future window must be empty: %+v", hits)
	}
}

func TestArchiveColdKeepsFTSEntry(t *testing.T) {
	db := openCompanionStore(t)
	now := time.Now()
	if err := db.AppendArchive(1, "u1", "user", "上次说的棉花糖店", "m1", now); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.SQL().QueryRow(`SELECT id FROM chat_archive LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	// 模拟冷存：清空文本但保留索引（没有 UPDATE 触发器）。
	if _, err := db.SQL().Exec(`UPDATE chat_archive SET text='', is_cold=1, cold_file_path='/tmp/x.gz' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	hits, err := db.RecallArchive(1, "u1", "棉花糖", time.Time{}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || !hits[0].IsCold || hits[0].ColdFile != "/tmp/x.gz" || hits[0].Text != "" {
		t.Fatalf("cold hit = %+v (FTS entry should survive text clearing)", hits)
	}
}

func TestUserActivityUpsert(t *testing.T) {
	db := openCompanionStore(t)
	first := time.Now().Add(-time.Hour).Truncate(time.Second)
	second := time.Now().Truncate(time.Second)
	if err := db.TouchActivity(1, "u1", first); err != nil {
		t.Fatal(err)
	}
	if err := db.TouchActivity(1, "u1", second); err != nil {
		t.Fatal(err)
	}
	seen, ok, err := db.LastActivity(1, "u1")
	if err != nil || !ok || !seen.Equal(second) {
		t.Fatalf("last activity = %v ok=%v err=%v", seen, ok, err)
	}
	if _, ok, _ := db.LastActivity(1, "missing"); ok {
		t.Fatal("unknown user should have no activity")
	}
}
