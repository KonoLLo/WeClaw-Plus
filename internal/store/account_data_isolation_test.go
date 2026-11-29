package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestUserDataIsScopedByAccountAndUser(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	first, err := db.RegisterAccount("bot-a", "wx-same", "A", now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.RegisterAccount("bot-b", "wx-same", "B", now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	keyA := ScopedUserID(first.ID, "wx-same")
	keyB := ScopedUserID(second.ID, "wx-same")

	if err := db.ReplaceMemoryEntries(keyA, []MemoryEntry{{ID: 1, Text: "甲的记忆", CreatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceMemoryEntries(keyB, []MemoryEntry{{ID: 2, Text: "乙的记忆", CreatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	var accountID int64
	if err := db.SQL().QueryRow(`SELECT account_id FROM memory_entries WHERE text='乙的记忆'`).Scan(&accountID); err != nil || accountID != second.ID {
		t.Fatalf("memory account_id=%d err=%v", accountID, err)
	}

	docA := Document{ID: "doc-a", UserID: keyA, Name: "甲资料", CreatedAt: now}
	docB := Document{ID: "doc-b", UserID: keyB, Name: "乙资料", CreatedAt: now}
	if err := db.CreateDocument(docA, []KnowledgeChunk{{DocumentID: docA.ID, Content: "共同关键词 甲"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateDocument(docB, []KnowledgeChunk{{DocumentID: docB.ID, Content: "共同关键词 乙"}}); err != nil {
		t.Fatal(err)
	}
	hits, err := db.SearchChunks(keyA, "共同关键词", 5)
	if err != nil || len(hits) != 1 || hits[0].DocumentID != docA.ID {
		t.Fatalf("account A hits=%#v err=%v", hits, err)
	}
	if err := db.DeleteDocument(keyA, docB.ID); err != nil {
		t.Fatal(err)
	}
	if count, err := db.CountDocuments(keyB); err != nil || count != 1 {
		t.Fatalf("cross-account delete removed B document: count=%d err=%v", count, err)
	}

	task := Task{ID: "shared-task-id", UserID: keyB, Kind: "chat", Label: "乙任务", Status: "succeeded", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateTask(task); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.GetTask(keyA, task.ID); err != nil || ok {
		t.Fatalf("cross-account task read ok=%v err=%v", ok, err)
	}
	if err := db.UpdateTask(keyA, task.ID, "failed", "越权", &now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-account task update error=%v, want no rows", err)
	}
	gotTask, ok, err := db.GetTask(keyB, task.ID)
	if err != nil || !ok || gotTask.Status != "succeeded" {
		t.Fatalf("cross-account task update changed status: %#v ok=%v err=%v", gotTask, ok, err)
	}

	artifact := Artifact{ID: "shared-artifact-id", UserID: keyB, Name: "乙文件", Path: "/tmp/b", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := db.CreateArtifact(artifact); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.GetArtifact(keyA, artifact.ID); err != nil || ok {
		t.Fatalf("cross-account artifact read ok=%v err=%v", ok, err)
	}
	if err := db.MarkArtifactSent(keyA, artifact.ID); err == nil {
		t.Fatal("cross-account artifact update should report no matching row")
	}
	gotArtifact, ok, err := db.GetArtifact(keyB, artifact.ID)
	if err != nil || !ok || gotArtifact.SentAt != nil {
		t.Fatalf("cross-account artifact update leaked: %#v ok=%v err=%v", gotArtifact, ok, err)
	}

	if err := db.RecordUsage(UsageEvent{UserID: keyA, Kind: "chat", Success: true, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordUsage(UsageEvent{UserID: keyB, Kind: "chat", Success: true, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordUsage(UsageEvent{UserID: keyB, Kind: "chat", Success: true, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	summaryA, _ := db.UsageSummarySince(keyA, time.Time{})
	summaryB, _ := db.UsageSummarySince(keyB, time.Time{})
	if summaryA.Requests != 1 || summaryB.Requests != 2 {
		t.Fatalf("usage leaked: a=%d b=%d", summaryA.Requests, summaryB.Requests)
	}

	if _, err := db.ListDocuments("wx-same", 10); err == nil {
		t.Fatal("raw WeChat ID must be rejected at the store boundary")
	}
	if _, _, err := db.GetTask("wx-same", task.ID); err == nil {
		t.Fatal("raw task lookup must be rejected")
	}
}

func TestOpenMigratesLegacyFTSToAccountScopedIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "weclaw.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`DROP TABLE kb_chunks_fts`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`CREATE VIRTUAL TABLE kb_chunks_fts USING fts5(
		user_id UNINDEXED, document_id UNINDEXED, chunk_index UNINDEXED, content, tokenize='trigram')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO kb_documents(id,account_id,user_id,name,created_at)
		VALUES('legacy-doc',1,?,?,?)`, ScopedUserID(1, "wx-1"), "旧资料", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO kb_chunks_fts(user_id,document_id,chunk_index,content)
		VALUES(?,?,?,?)`, ScopedUserID(1, "wx-1"), "legacy-doc", 0, "旧索引内容"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetMeta("schema_version", "3"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hasAccountColumn int
	if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM pragma_table_info('kb_chunks_fts') WHERE name='account_id'`).Scan(&hasAccountColumn); err != nil || hasAccountColumn != 1 {
		t.Fatalf("legacy FTS was not upgraded: count=%d err=%v", hasAccountColumn, err)
	}
	hits, err := db.SearchChunks(ScopedUserID(1, "wx-1"), "旧索引内容", 5)
	if err != nil || len(hits) != 1 || hits[0].DocumentID != "legacy-doc" {
		t.Fatalf("migrated FTS hits=%#v err=%v", hits, err)
	}
}
