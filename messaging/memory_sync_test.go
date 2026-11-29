package messaging

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestMemoryStoresDoNotOverwriteEachOther(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account, err := db.RegisterAccount("bot-mem", "wx-mem", "Mem", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	userID := store.ScopedUserID(account.ID, "u1")

	first, err := NewMemoryStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewMemoryStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := first.Add(userID, "第一条记忆"); err != nil {
		t.Fatal(err)
	}
	// The second store still holds the snapshot from before the first write.
	// A whole-set replace would delete the first note here.
	if _, err := second.Add(userID, "第二条记忆"); err != nil {
		t.Fatal(err)
	}

	fresh, err := NewMemoryStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	list := fresh.List(userID)
	var texts []string
	for _, entry := range list {
		texts = append(texts, entry.Text)
	}
	joined := strings.Join(texts, "|")
	if len(list) != 2 || !strings.Contains(joined, "第一条记忆") || !strings.Contains(joined, "第二条记忆") {
		t.Fatalf("stale snapshot overwrote a note: %v", texts)
	}
}
