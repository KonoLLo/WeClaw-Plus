package messaging

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func TestVideoClearsStalePendingFile(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	client, _ := newOutboundClient(t)
	userID := h.dataUser("owner")
	h.pendingFiles.Store(userID, pendingIncomingFile{Name: "old.txt", Path: "/tmp/old.txt"})
	// P1-62 后这条路径会先发一条失败回执，nil client 不再是合法入参。
	h.handleVideoMessage(context.Background(), client, ilink.WeixinMessage{FromUserID: "owner"}, "", &ilink.VideoItem{})
	if _, ok := h.pendingFiles.Load(userID); ok {
		t.Fatal("video left a stale pending file")
	}
}

func TestWriteAccountMediaCreatesFileBeforeOwnership(t *testing.T) {
	skipIfNotRoot(t)
	h := NewHandler(nil, nil)
	h.SetAccountID(1)
	path := filepath.Join(t.TempDir(), "nested", "image.jpg")
	if err := h.writeAccountMedia(1, path, []byte("image")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "image" {
		t.Fatalf("data=%q err=%v", data, err)
	}
}
