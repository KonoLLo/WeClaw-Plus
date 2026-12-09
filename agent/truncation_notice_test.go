package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

func newLengthTruncationServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"正文内容"},"finish_reason":"length"}]}`))
	}))
}

func assertNoTruncationNotice(t *testing.T, reply string) {
	t.Helper()
	if strings.Contains(reply, "输出达到上限") || strings.Contains(reply, "已截断") {
		t.Fatalf("截断提示进了用户可见正文: %q", reply)
	}
	if reply != "正文内容" {
		t.Fatalf("reply = %q, want 正文内容", reply)
	}
}

// 针 (B)-1：无工具路径（complete）。
func TestLengthTruncationNoticeNeverReachesUser(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	server := newLengthTruncationServer(t)
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test"})
	reply, err := ag.Chat(context.Background(), "u", "hi")
	if err != nil {
		t.Fatal(err)
	}
	assertNoTruncationNotice(t, reply)
}

// 针 (B)-2：工具循环路径（completeWithToolsLimit）。
func TestLengthTruncationNoticeNeverReachesUserInToolLoop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	server := newLengthTruncationServer(t)
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", Shell: NewServerShell(0, 0)})
	reply, err := ag.Chat(context.Background(), "u", "hi")
	if err != nil {
		t.Fatal(err)
	}
	assertNoTruncationNotice(t, reply)
}
