package messaging

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

func TestIsArtifactSendCommand(t *testing.T) {
	for _, text := range []string{"/send", "/发我", " /send "} {
		if !isArtifactSendCommand(text) {
			t.Fatalf("slash send command not recognized: %q", text)
		}
	}
	for _, text := range []string{"发给我", "把文件发给我", "把刚才的产出物发送给我", "写一份文档", "/mod", "/model", "/status", "/help"} {
		if isArtifactSendCommand(text) {
			t.Fatalf("natural language must not be a send command: %q", text)
		}
	}
}

func TestHandleArtifactSendRequestWithoutArtifacts(t *testing.T) {
	got := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request ilink.SendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err == nil && len(request.Msg.ItemList) > 0 && request.Msg.ItemList[0].TextItem != nil {
			got <- request.Msg.ItemList[0].TextItem.Text
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ret":0}`)
	}))
	defer server.Close()
	client := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: server.URL})
	h := NewHandler(nil, nil)
	msg := ilink.WeixinMessage{FromUserID: "no-artifacts", ContextToken: "ctx"}
	if !h.handleArtifactSendRequest(context.Background(), client, msg, "client", "/send") {
		t.Fatal("explicit /send must be handled even without artifacts")
	}
	select {
	case text := <-got:
		if !strings.Contains(text, "没有可发送的产出物") {
			t.Fatalf("unexpected empty-artifact reply: %q", text)
		}
	case <-time.After(time.Second):
		t.Fatal("empty-artifact reply was not sent")
	}
}

func TestArtifactSendRequiresSlashCommand(t *testing.T) {
	h := NewHandler(nil, nil)
	msg := ilink.WeixinMessage{FromUserID: "artifact-intent-user"}
	work := t.TempDir()
	_, err := agent.CaptureShellArtifacts("artifact-intent-user", work, func() error {
		return os.WriteFile(filepath.Join(work, "result.txt"), []byte("hi"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, text := range []string{"发给我", "/mod"} {
		if h.handleArtifactSendRequest(context.Background(), nil, msg, "client", text) {
			t.Fatalf("non-send command must not trigger artifact resend: %q", text)
		}
	}
	artifacts := agent.TakeShellArtifacts("artifact-intent-user")
	if len(artifacts) != 1 {
		t.Fatalf("registration should stay untouched, got %d", len(artifacts))
	}
	agent.TakeShellArtifacts("artifact-intent-user")
}

// B5b：真实执行链产出文件 → /send → 出站消息里必须看到这个文件（用户屏幕那一层）。
func TestArtifactSendDeliversFileToUser(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	const conv = "conv-b5b-send"
	agent.TakeShellArtifacts(conv) // 清掉可能残留的登记
	defer agent.TakeShellArtifacts(conv)

	dir := t.TempDir()
	sh := agent.NewServerShell(0, 0)
	sh.WorkDir = dir
	sh.CapabilityChecker = func() bool { return true }
	if _, err := sh.RunFor(context.Background(), conv, "echo hi > out.txt"); err != nil {
		t.Fatalf("shell command failed: %v", err)
	}

	var uploaded []byte
	var sent ilink.SendMessageRequest
	var serverURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ilink/bot/getuploadurl":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ret":0,"upload_full_url":"`+serverURL+`/upload"}`)
		case "/upload":
			uploaded, _ = io.ReadAll(r.Body)
			w.Header().Set("X-Encrypted-Param", "dl-param")
			w.WriteHeader(http.StatusOK)
		default:
			_ = json.NewDecoder(r.Body).Decode(&sent)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ret":0}`)
		}
	}))
	defer server.Close()
	serverURL = server.URL

	client := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: server.URL})
	h := NewHandler(nil, nil)
	msg := ilink.WeixinMessage{FromUserID: conv, ContextToken: "ctx"}
	if !h.handleArtifactSendRequest(context.Background(), client, msg, "client", "/send") {
		t.Fatal("/send must be handled")
	}
	if len(uploaded) == 0 {
		t.Fatal("文件内容没有上传到 CDN（用户收不到文件）")
	}
	if len(sent.Msg.ItemList) == 0 || sent.Msg.ItemList[0].FileItem == nil {
		t.Fatalf("出站消息里没有文件项：%+v", sent.Msg.ItemList)
	}
	if got := sent.Msg.ItemList[0].FileItem.FileName; got != "out.txt" {
		t.Fatalf("出站文件名 = %q, want out.txt", got)
	}
	if got := sent.Msg.ItemList[0].FileItem.Media.EncryptQueryParam; got != "dl-param" {
		t.Fatalf("媒体下载参数 = %q, want dl-param", got)
	}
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
