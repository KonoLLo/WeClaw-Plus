package messaging

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

// Two bots chatting with the same WeChat contact must not share any state:
// the scoped data key is what separates memory, usage, tasks and pending files.
func TestAccountsIsolateSameWeChatUser(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	base := time.Now()
	if _, err := db.RegisterAccount("bot-a", "wx-9", "A", base); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterAccount("bot-b", "wx-9", "B", base.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	first := NewHandler(nil, nil)
	first.SetAccountID(1)
	second := NewHandler(nil, nil)
	second.SetAccountID(2)
	keyA, keyB := first.dataUser("wx-9"), second.dataUser("wx-9")
	if keyA == keyB {
		t.Fatalf("both accounts resolved the same data key %q", keyA)
	}

	if err := db.RecordUsage(store.UsageEvent{UserID: keyA, Agent: "deepseek", Kind: "chat", InputTokens: 100, Success: true}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := db.RecordUsage(store.UsageEvent{UserID: keyB, Agent: "gemini", Kind: "chat", InputTokens: 7, Success: true}); err != nil {
			t.Fatal(err)
		}
	}
	summaryA, err := db.UsageSummarySince(keyA, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	summaryB, err := db.UsageSummarySince(keyB, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if summaryA.Requests != 1 || summaryB.Requests != 3 {
		t.Fatalf("usage leaked across accounts: a=%d b=%d", summaryA.Requests, summaryB.Requests)
	}
	if summaryA.InputTokens != 100 || summaryB.InputTokens != 21 {
		t.Fatalf("token totals wrong: a=%d b=%d", summaryA.InputTokens, summaryB.InputTokens)
	}

	first.pendingFiles.Store(keyA, pendingIncomingFile{Path: "/tmp/a.png"})
	if _, ok := second.pendingFiles.Load(keyB); ok {
		t.Fatal("pending upload must not be visible to another account")
	}
}
