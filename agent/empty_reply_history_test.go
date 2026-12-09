package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// P1-30(e)：空回复的兜底句只进进程内 history，返回值仍是空串，
// 这样 messaging 的归档条件（非空才写 chat_archive）不会把兜底句写进持久化。
// 摘掉 chatWithLimit 里新增的 assistant append ⇒ 本针红。
func TestHTTPAgentEmptyReplyFallbackStaysInHistoryOnly(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		// 空 content 会触发 completeMeta 的两次补试；三次都空才落到上层兜底。
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{
		Model:    "test",
		Endpoint: server.URL,
		// 不配 shell/office：completeWithToolsLimit 直接走 completeMeta，避免工具分支。
	})
	reply, err := ag.Chat(context.Background(), "account:1/user:u1", "在吗")
	if err != nil {
		t.Fatalf("Chat err=%v", err)
	}
	if strings.TrimSpace(reply) != "" {
		t.Fatalf("空回复的返回值必须保持空串（否则会被 chat_archive 归档），got %q", reply)
	}
	if calls != 1+emptyRetryAttempts {
		t.Fatalf("模型调用次数=%d，want %d（首次+两次补试）", calls, 1+emptyRetryAttempts)
	}

	history := ag.SnapshotHistory("account:1/user:u1")
	if len(history) != 2 {
		t.Fatalf("history 条数=%d，want 2（user + 兜底 assistant）：%#v", len(history), history)
	}
	if history[0].Role != "user" || history[0].Content != "在吗" {
		t.Fatalf("history[0]=%#v，want user 原话", history[0])
	}
	if history[1].Role != "assistant" || history[1].Content != EmptyReplyFallbackText {
		t.Fatalf("history[1]=%#v，want assistant 兜底句 %q", history[1], EmptyReplyFallbackText)
	}
}

// 正对照：有回复时 history 仍写真实 assistant，不能把兜底句混进去。
func TestHTTPAgentNonEmptyReplyHistoryKeepsRealReply(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"在呢"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", Endpoint: server.URL})
	reply, err := ag.Chat(context.Background(), "u1", "在吗")
	if err != nil {
		t.Fatalf("Chat err=%v", err)
	}
	if reply != "在呢" {
		t.Fatalf("reply=%q", reply)
	}
	history := ag.SnapshotHistory("u1")
	if len(history) != 2 || history[1].Content != "在呢" {
		t.Fatalf("history=%#v", history)
	}
}
