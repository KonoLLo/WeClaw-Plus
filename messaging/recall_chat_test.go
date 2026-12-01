package messaging

import (
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func newRecallHandler(t *testing.T) (*Handler, *store.DB) {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h := NewHandler(nil, nil)
	h.usage = db
	return h, db
}

func TestRecallChatReturnsArchivedLines(t *testing.T) {
	h, db := newRecallHandler(t)
	userID := "account:1/user:u1"
	now := time.Now()
	if err := db.AppendArchive(1, userID, "user", "今天去西湖吃了草莓冰淇淋", "m1", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendArchive(1, userID, "assistant", "那家店在南三路", "m2", now); err != nil {
		t.Fatal(err)
	}
	out, err := h.RecallChat(context.Background(), userID, "冰淇淋", 30, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "用户：今天去西湖吃了草莓冰淇淋") {
		t.Fatalf("recall output = %q", out)
	}
	if other, _ := h.RecallChat(context.Background(), "account:1/user:u2", "冰淇淋", 30, 5); other != "" {
		t.Fatalf("other user must see nothing: %q", other)
	}
}

func TestRecallChatDecompressesColdRows(t *testing.T) {
	h, db := newRecallHandler(t)
	userID := "account:1/user:u1"
	if err := db.AppendArchive(1, userID, "user", "上次说的棉花糖店", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	coldPath := filepath.Join(t.TempDir(), "cold.gz")
	file, err := os.Create(coldPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(file)
	if _, err := zw.Write([]byte("上次说的棉花糖店（冷存原文）")); err != nil {
		t.Fatal(err)
	}
	zw.Close()
	file.Close()
	if _, err := db.SQL().Exec(`UPDATE chat_archive SET text='', is_cold=1, cold_file_path=?`, coldPath); err != nil {
		t.Fatal(err)
	}
	out, err := h.RecallChat(context.Background(), userID, "棉花糖", 30, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "冷存原文") {
		t.Fatalf("cold recall output = %q", out)
	}
}
