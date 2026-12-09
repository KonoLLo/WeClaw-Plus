package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// P0-9 B：none 身份日志必须在**真正出站后**出现，且每个请求恰好一条。
// 先在装配期调 PromptAssembler.Build（0 条），再 Chat（1 条）；
// 计数精确到 1，既抓“缺行”也抓“多行”。
func TestP09NoneIdentityLogOnePerRequest(t *testing.T) {
	logs := captureAgentLog13H(t)
	server := newP09ReplyServer()
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", Endpoint: server.URL})
	_ = assembleChatForTest(t, ag, "account:7/user:u", "在吗").Messages
	if got := countP09NoneIdentityLog(logs.String()); got != 0 {
		t.Fatalf("装配期不得打 none 日志，got=%d\n%s", got, logs.String())
	}

	if _, err := ag.Chat(context.Background(), "account:7/user:u", "在吗"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got := countP09NoneIdentityLog(logs.String()); got != 1 {
		t.Fatalf("身份缺失时本请求出站日志条数=%d，want 1（每请求一条；缺行/多行都算失败）\n%s", got, logs.String())
	}
}

// 正对照：有身份时不得打 none 日志。
func TestP09NoneIdentityLogAbsentWhenIdentityPresent(t *testing.T) {
	logs := captureAgentLog13H(t)
	server := newP09ReplyServer()
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", Endpoint: server.URL})
	ag.SetSystemPromptProvider(func(string) string { return "她是一条白鲸。" })
	if _, err := ag.Chat(context.Background(), "account:7/user:u", "在吗"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got := countP09NoneIdentityLog(logs.String()); got != 0 {
		t.Fatalf("有身份时不得打 none 日志，got=%d\n%s", got, logs.String())
	}
}

// Anthropic 是另一条真实发送路径；同一根针必须对它也敏感，不能只让 OpenAI 半条路径有观测。
func TestP09NoneIdentityLogOnePerAnthropicRequest(t *testing.T) {
	logs := captureAgentLog13H(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stop_reason":"end_turn","content":[{"type":"text","text":"在呢"}]}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{
		Endpoint: server.URL,
		Protocol: "anthropic",
		APIKey:   "secret",
		Model:    "claude-test",
		Timeout:  5e9,
	})
	if _, err := ag.Chat(context.Background(), "account:7/user:u", "在吗"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got := countP09NoneIdentityLog(logs.String()); got != 1 {
		t.Fatalf("Anthropic 本请求出站日志条数=%d，want 1（每请求一条）\n%s", got, logs.String())
	}
}

func newP09ReplyServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"在呢"},"finish_reason":"stop"}],"usage":{}}`))
	}))
}

func countP09NoneIdentityLog(logs string) int {
	count := 0
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "[identity]") &&
			strings.Contains(line, "account_id=7") &&
			strings.Contains(line, "identity_source=none") {
			count++
		}
	}
	return count
}
