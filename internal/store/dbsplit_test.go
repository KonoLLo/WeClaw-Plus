package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSplitDatabaseMigratesAndVerifies(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "weclaw.db")
	db, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.AppendArchive(1, "account:1/user:u1", "user", "我喜欢冰淇淋，也喜欢棉花糖", "", now); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordUsage(UsageEvent{
		UserID: "account:1/user:u1", Agent: "http", Model: "m", Kind: "chat", Success: true, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateTask(Task{
		ID: "task-1", UserID: "account:1/user:u1", Kind: "chat", Label: "聊天",
		Status: "done", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	session, err := db.CreateChatSession(1, "account:1/user:u1", "你好呀")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AppendChatSessionMessage(1, session.ID, "user", "你好呀"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO kb_chunks_fts(account_id,user_id,document_id,chunk_index,content)
		VALUES(1,'account:1/user:u1',9,0,'服务器迁移演练资料')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	report, err := SplitDatabase(SplitOptions{Source: source, Dir: filepath.Join(dir, "split"), PurgeCore: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Purged {
		t.Fatal("purge requested but not reported")
	}
	byTable := map[string]int64{}
	for _, item := range report.Tables {
		byTable[item.Table] = item.TargetRows
	}
	if byTable["chat_archive"] != 1 || byTable["usage_events"] != 1 || byTable["tasks"] != 1 || byTable["chat_sessions"] != 1 {
		t.Fatalf("migrated rows = %+v", byTable)
	}

	split, err := OpenSplit(source, filepath.Join(dir, "split", "memory.db"), filepath.Join(dir, "split", "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer split.Close()

	hits, err := split.RecallArchive(1, "account:1/user:u1", "冰淇淋", time.Time{}, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("recall after split = %+v err=%v", hits, err)
	}
	summary, err := split.UsageSummarySince("account:1/user:u1", now.Add(-time.Hour))
	if err != nil || summary.Requests != 1 {
		t.Fatalf("usage after split = %+v err=%v", summary, err)
	}
	if _, ok, err := split.GetTask("account:1/user:u1", "task-1"); err != nil || !ok {
		t.Fatalf("task after split ok=%v err=%v", ok, err)
	}
	if current, ok, err := split.CurrentChatSession(1, "account:1/user:u1"); err != nil || !ok || current.ID != session.ID {
		t.Fatalf("session after split = %+v ok=%v err=%v", current, ok, err)
	}
	// 核心库仍保留账号注册表与口令表。
	var accounts int
	if err := split.SQL().QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&accounts); err != nil || accounts == 0 {
		t.Fatalf("core accounts lost: %d err=%v", accounts, err)
	}
	// 冗余表已从核心库清理。
	var leftover int
	_ = split.SQL().QueryRow(`SELECT COUNT(*) FROM chat_archive`).Scan(&leftover)
	if leftover != 0 {
		t.Fatalf("core archive not purged: %d", leftover)
	}

	// 幂等：重复执行不产生重复行。
	if err := split.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := SplitDatabase(SplitOptions{Source: source, Dir: filepath.Join(dir, "split")}); err != nil {
		t.Fatal(err)
	}
	again, err := OpenSplit(source, filepath.Join(dir, "split", "memory.db"), filepath.Join(dir, "split", "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if hits, _ := again.RecallArchive(1, "account:1/user:u1", "冰淇淋", time.Time{}, 10); len(hits) != 1 {
		t.Fatalf("rerun duplicated rows: %+v", hits)
	}
}
