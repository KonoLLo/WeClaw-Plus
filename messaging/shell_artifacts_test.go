package messaging

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func TestIsArtifactSendRequest(t *testing.T) {
	for _, text := range []string{"发给我", "把文件发给我", "把刚才的产出物发送给我", "发文件给我", "发送文件"} {
		if !isArtifactSendRequest(text) {
			t.Fatalf("send intent not recognized: %q", text)
		}
	}
	for _, text := range []string{"怎么发给我？", "如何发送文件", "为什么发给我？", "写一份文档"} {
		if isArtifactSendRequest(text) {
			t.Fatalf("non-command text recognized as send intent: %q", text)
		}
	}
}

func TestHandleArtifactSendRequestWithoutArtifacts(t *testing.T) {
	h := NewHandler(nil, nil)
	if h.handleArtifactSendRequest(context.Background(), nil, ilink.WeixinMessage{FromUserID: "no-artifacts"}, "client") {
		t.Fatal("request without artifacts should fall through to the model")
	}
}

func TestUnknownFormatIsSentAsFile(t *testing.T) {
	mediaType, itemType := classifyMedia("application/octet-stream", "result.customformat")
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
