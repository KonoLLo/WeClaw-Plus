package messaging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func TestInboundMediaResendHintUsesLatestPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	rememberInboundMedia("test-bot-resend", ilink.WeixinMessage{FromUserID: "u-resend"}, path, "image/png", "shot.png")

	hint := inboundMediaResendHint("test-bot-resend", "u-resend")
	if !strings.Contains(hint, path) {
		t.Fatalf("hint missing media path: %q", hint)
	}
	if hint := inboundMediaResendHint("test-bot-resend", "other-user"); hint != "" {
		t.Fatalf("hint leaked to another user: %q", hint)
	}
	if _, ok := latestInboundMedia("test-bot-resend", "u-resend", time.Nanosecond); ok {
		t.Fatal("expired media should not resolve")
	}
}
