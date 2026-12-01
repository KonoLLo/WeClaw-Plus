package store

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestColdArchiveCandidatesAndMark(t *testing.T) {
	db := openCompanionStore(t)
	old := time.Now().AddDate(0, 0, -200)
	if err := db.AppendArchive(1, "u1", "user", "很久以前的冰淇淋记录", "", old); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendArchive(1, "u1", "user", "今天的冰淇淋记录", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	rows, err := db.ColdArchiveCandidates(time.Now().AddDate(0, 0, -180), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Text != "很久以前的冰淇淋记录" {
		t.Fatalf("candidates = %+v", rows)
	}
	path := filepath.Join(t.TempDir(), "1.gz")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(file)
	zw.Write([]byte(rows[0].Text))
	zw.Close()
	file.Close()
	if err := db.MarkArchiveCold(rows[0].ID, path, "很久以前的冰淇淋记录"); err != nil {
		t.Fatal(err)
	}

	hits, err := db.RecallArchive(1, "u1", "冰淇淋", time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	hasCold := false
	for _, hit := range hits {
		if hit.IsCold && hit.Text == "" && hit.ColdFile == path {
			hasCold = true
		}
	}
	if !hasCold {
		t.Fatalf("cold row must stay searchable: %+v", hits)
	}

	// 关键词删除必须能通过 FTS 定位冷存行。
	delRows, err := db.ListArchiveForDelete(1, "u1", "很久以前", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(delRows) != 1 || !delRows[0].IsCold {
		t.Fatalf("keyword delete must find cold rows via FTS: %+v", delRows)
	}
	// 1 个字的关键词 trigram 匹配不到，必须靠内联预览命中冷存行（热行也会命中）。
	shortRows, err := db.ListArchiveForDelete(1, "u1", "冰", false)
	if err != nil {
		t.Fatal(err)
	}
	foundCold := false
	for _, row := range shortRows {
		if row.ID == rows[0].ID && row.IsCold {
			foundCold = true
		}
	}
	if !foundCold {
		t.Fatalf("single-rune keyword must hit cold rows via preview: %+v", shortRows)
	}
	if err := db.DeleteArchiveRow(delRows[0].ID, rows[0].Text); err != nil {
		t.Fatal(err)
	}
	hits, _ = db.RecallArchive(1, "u1", "很久以前", time.Time{}, 10)
	if len(hits) != 0 {
		t.Fatalf("deleted cold row still searchable: %+v", hits)
	}
}

func TestPurgeArchiveRemovesAllRows(t *testing.T) {
	db := openCompanionStore(t)
	now := time.Now()
	db.AppendArchive(1, "u1", "user", "第一条冰淇淋", "", now)
	db.AppendArchive(1, "u1", "assistant", "第二条棉花糖", "", now)
	db.AppendArchive(2, "u1", "user", "别账号的冰淇淋", "", now)
	rows, err := db.ListArchiveForDelete(1, "u1", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("purge rows = %d", len(rows))
	}
	for _, row := range rows {
		if err := db.DeleteArchiveRow(row.ID, ""); err != nil {
			t.Fatal(err)
		}
	}
	if hits, _ := db.RecallArchive(1, "u1", "冰淇淋", time.Time{}, 10); len(hits) != 0 {
		t.Fatalf("purged rows still searchable: %+v", hits)
	}
	if hits, _ := db.RecallArchive(2, "u1", "冰淇淋", time.Time{}, 10); len(hits) != 1 {
		t.Fatalf("other account must survive purge: %+v", hits)
	}
}
