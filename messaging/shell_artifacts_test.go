package messaging

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

func TestIsArtifactSendRequest(t *testing.T) {
	for _, text := range []string{"发给我", "把文件发给我", "把刚才的产出物发送给我", "发文件给我", "发送文件"} {
		if !isArtifactSendRequest(text) {
			t.Fatalf("send intent not recognized: %q", text)
		}
	}
	for _, text := range []string{"怎么发给我？", "如何发送文件", "为什么发给我？", "写一份文档", "/mod", "/model", "/status", "/help"} {
		if isArtifactSendRequest(text) {
			t.Fatalf("non-command text recognized as send intent: %q", text)
		}
	}
}

func TestHandleArtifactSendRequestWithoutArtifacts(t *testing.T) {
	h := NewHandler(nil, nil)
	if h.handleArtifactSendRequest(context.Background(), nil, ilink.WeixinMessage{FromUserID: "no-artifacts"}, "client", "发给我") {
		t.Fatal("request without artifacts should fall through to the model")
	}
}

func TestArtifactSendRequiresExplicitIntent(t *testing.T) {
	h := NewHandler(nil, nil)
	msg := ilink.WeixinMessage{FromUserID: "artifact-intent-user"}
	work := t.TempDir()
	err := agent.CaptureShellArtifacts("artifact-intent-user", work, func() error {
		return os.WriteFile(filepath.Join(work, "result.txt"), []byte("hi"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}

	if h.handleArtifactSendRequest(context.Background(), nil, msg, "client", "/mod") {
		t.Fatal("a stray command must not trigger artifact resend")
	}
	artifacts := agent.TakeShellArtifacts("artifact-intent-user")
	if len(artifacts) != 1 {
		t.Fatalf("registration should stay untouched, got %d", len(artifacts))
	}
	agent.TakeShellArtifacts("artifact-intent-user")
}

func TestUnknownFormatIsSentAsFile(t *testing.T) {
	mediaType, itemType := classifyMedia("application/octet-stream", "result.customformat", nil)
	if mediaType != ilink.CDNMediaTypeFile || itemType != ilink.ItemTypeFile {
		t.Fatalf("unknown format classified as media=%d item=%d", mediaType, itemType)
	}
}

func TestSendMediaFromPathRejectsOversizedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.bin")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, mediaDownloadMaxBytes+1); err != nil {
		t.Fatal(err)
	}
	err := SendMediaFromPath(context.Background(), nil, "user", path, "token")
	if err == nil || !strings.Contains(err.Error(), "超过") {
		t.Fatalf("oversized file error = %v", err)
	}
}
