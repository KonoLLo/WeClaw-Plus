package messaging

import (
	"path/filepath"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

type p127bMetaRestoreStub struct {
	session string
	history []agent.ChatMessage
	meta    []agent.HistoryMessageMeta
	called  bool
}

func (s *p127bMetaRestoreStub) SnapshotHistory(string) []agent.ChatMessage { return nil }
func (s *p127bMetaRestoreStub) RestoreHistory(string, []agent.ChatMessage) {
	s.called = true
}
func (s *p127bMetaRestoreStub) RestoreHistoryWithMeta(_ string, sessionID string, messages []agent.ChatMessage, meta []agent.HistoryMessageMeta) {
	s.called = true
	s.session = sessionID
	s.history = append([]agent.ChatMessage(nil), messages...)
	s.meta = append([]agent.HistoryMessageMeta(nil), meta...)
}

func TestRestoreSessionHistoryReadsMetaFromDB(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	session, err := db.CreateChatSession(1, "account:1/user:u", "真库会话")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AppendChatSessionMessage(1, session.ID, "user", "第一句"); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendChatSessionMessage(1, session.ID, "assistant", "第二句"); err != nil {
		t.Fatal(err)
	}
	messages, err := db.ChatSessionMessages(1, "account:1/user:u", session.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("DB messages = %d, want 2", len(messages))
	}

	stub := &p127bMetaRestoreStub{}
	restoreSessionHistory(stub, "account:1/user:u", session.ID, messages)
	if !stub.called || stub.session != session.ID || len(stub.meta) != 2 {
		t.Fatalf("restore 未收到 DB 元数据: %+v", stub)
	}
	if stub.meta[0].ID <= 0 || stub.meta[0].CreatedAt <= 0 ||
		stub.meta[1].ID <= stub.meta[0].ID || stub.meta[1].CreatedAt <= 0 {
		t.Fatalf("DB 列→结构体→meta 身份缺失: %+v", stub.meta)
	}
}

func TestRestoreSessionHistoryPassesMessageMeta(t *testing.T) {
	stub := &p127bMetaRestoreStub{}
	messages := []store.ChatSessionMessage{
		{ID: 7, Role: "user", Text: "旧事", CreatedAt: 123},
		{ID: 8, Role: "assistant", Text: "记得", CreatedAt: 124},
	}
	restoreSessionHistory(stub, "account:1/user:u", "sess-1", messages)
	if !stub.called || stub.session != "sess-1" {
		t.Fatalf("meta restorer not called with session: %+v", stub)
	}
	if len(stub.history) != 2 || len(stub.meta) != 2 {
		t.Fatalf("history/meta lengths = %d/%d", len(stub.history), len(stub.meta))
	}
	if stub.meta[0].ID != 7 || stub.meta[0].CreatedAt != 123 ||
		stub.meta[1].ID != 8 || stub.meta[1].CreatedAt != 124 {
		t.Fatalf("meta = %+v", stub.meta)
	}
}
