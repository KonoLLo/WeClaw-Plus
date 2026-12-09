package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 行为变更（批6 针B）：截断提示只进日志，不进用户可见正文（体验底线 §1「零提示」）。
// 原断言是"必须包含已截断"，现按新契约反转——测试保留并改写，不是删除。
func TestHTTPAgentSendsMaxTokensAndSuppressesTruncationNotice(t *testing.T) {
	var received float64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		received, _ = body["max_tokens"].(float64)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"部分输出"},"finish_reason":"length"}]}`))
	}))
	defer server.Close()
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", MaxOutputTokens: 1234})
	reply, err := ag.Chat(context.Background(), "u", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if received != 1234 {
		t.Fatalf("max_tokens = %.0f, want 1234", received)
	}
	if strings.Contains(reply, "已截断") || strings.Contains(reply, "输出达到上限") {
		t.Fatalf("截断提示进了用户可见正文: %q", reply)
	}
	if reply != "部分输出" {
		t.Fatalf("reply = %q, want 部分输出", reply)
	}
}

func TestHTTPAgentFallsBackWhenMaxTokensUnsupported(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if calls == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"max_tokens is not supported"}}`))
			return
		}
		if _, ok := body["max_tokens"]; ok {
			t.Error("max_tokens should be omitted on fallback")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test"})
	reply, err := ag.Chat(context.Background(), "u", "hello")
	if err != nil || reply != "ok" || calls != 2 {
		t.Fatalf("reply=%q err=%v calls=%d", reply, err, calls)
	}
}
