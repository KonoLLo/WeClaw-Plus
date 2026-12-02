package messaging

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func TestLatestInboundMediaUsesLatestPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	rememberInboundMedia("test-bot-resend", ilink.WeixinMessage{FromUserID: "u-resend"}, path, "image/png", "shot.png")

	record, ok := latestInboundMedia("test-bot-resend", "u-resend", time.Minute)
	if !ok || record.MediaPath != path {
		t.Fatalf("latest media = %+v, ok=%v", record, ok)
	}
	if _, ok := latestInboundMedia("test-bot-resend", "other-user", time.Minute); ok {
		t.Fatal("media leaked to another user")
	}
	if _, ok := latestInboundMedia("test-bot-resend", "u-resend", time.Nanosecond); ok {
		t.Fatal("expired media should not resolve")
	}
}
