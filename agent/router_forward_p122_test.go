package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func p122FastRetry(t *testing.T) {
	t.Helper()
	old := httpRetryDelay
	httpRetryDelay = time.Millisecond
	t.Cleanup(func() { httpRetryDelay = old })
}

func p122SystemFromRequest(r *http.Request) string {
	body, _ := io.ReadAll(r.Body)
	var payload struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	for _, msg := range payload.Messages {
		if msg.Role == "system" {
			return msg.Content
		}
	}
	return ""
}

func p122ReplyOK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
}

// M1/M5：RestoreHistory 必须把 N 条灌到备用；SnapshotHistory 必须返回实际条数。
func TestP122RoutingAgentForwardsHistoryToFallback(t *testing.T) {
	p122FastRetry(t)
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p122ReplyOK(w)
	}))
	defer fallback.Close()

	primaryAgent := NewHTTPAgent(HTTPAgentConfig{Endpoint: primary.URL, Model: "gemini", MaxHistory: 100})
	fallbackAgent := NewHTTPAgent(HTTPAgentConfig{Endpoint: fallback.URL, Model: "glm", MaxHistory: 100})
	router := NewRoutingAgent(primaryAgent, map[string]*HTTPAgent{"glm": fallbackAgent}, []string{"glm"})

	messages := make([]ChatMessage, 0, 30)
	for i := 0; i < 30; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		messages = append(messages, ChatMessage{Role: role, Content: fmt.Sprintf("历史 %02d", i)})
	}
	router.RestoreHistory("u", messages)
	if got := len(router.SnapshotHistory("u")); got != 30 {
		t.Fatalf("RoutingAgent.SnapshotHistory=%d, want 30", got)
	}
	if got := len(fallbackAgent.SnapshotHistory("u")); got != 30 {
		t.Fatalf("备用 SnapshotHistory=%d, want 30（RestoreHistory 没转发）", got)
	}

	if _, err := router.Chat(context.Background(), "u", "hello"); err == nil {
		t.Fatal("主 provider 503 时应返回 FallbackRequiredError")
	} else {
		var fallbackErr *FallbackRequiredError
		if !errors.As(err, &fallbackErr) {
			t.Fatalf("503 没进入降级审批：%v", err)
		}
	}
	if got := len(fallbackAgent.SnapshotHistory("u")); got != 30 {
		t.Fatalf("切到备用前备用 SnapshotHistory=%d, want 30（RestoreHistory 没转发）", got)
	}
	reply, err := router.ResolveFallback(context.Background(), "u", "switch", "glm")
	if err != nil || reply != "ok" {
		t.Fatalf("切到备用后重发失败：reply=%q err=%v", reply, err)
	}
	// 重发成功会追加本轮 user+assistant 两条，故 30 → 32。
	if got := len(fallbackAgent.SnapshotHistory("u")); got != 32 {
		t.Fatalf("降级重发后备用 SnapshotHistory=%d, want 32（30＋本轮两条）", got)
	}
}

// M4：SetSystemPromptProvider 必须转发到主/备用；改返回值后出站 system 段跟着变。
func TestP122RoutingAgentForwardsSystemPromptProvider(t *testing.T) {
	p122FastRetry(t)
	var primaryCalls int32
	var mu sync.Mutex
	var primarySystems, fallbackSystems []string
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		system := p122SystemFromRequest(r)
		mu.Lock()
		primarySystems = append(primarySystems, system)
		mu.Unlock()
		if atomic.AddInt32(&primaryCalls, 1) <= 2 {
			p122ReplyOK(w)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		system := p122SystemFromRequest(r)
		mu.Lock()
		fallbackSystems = append(fallbackSystems, system)
		mu.Unlock()
		p122ReplyOK(w)
	}))
	defer fallback.Close()

	primaryAgent := NewHTTPAgent(HTTPAgentConfig{Endpoint: primary.URL, Model: "gemini", SystemPrompt: "构造期人设"})
	fallbackAgent := NewHTTPAgent(HTTPAgentConfig{Endpoint: fallback.URL, Model: "glm", SystemPrompt: "构造期人设"})
	router := NewRoutingAgent(primaryAgent, map[string]*HTTPAgent{"glm": fallbackAgent}, []string{"glm"})

	current := "身份A"
	router.SetSystemPromptProvider(func(string) string { return current })
	if _, err := router.Chat(context.Background(), "u", "hi"); err != nil {
		t.Fatal(err)
	}
	current = "身份B"
	if _, err := router.Chat(context.Background(), "u", "hi"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	gotPrimary := append([]string(nil), primarySystems...)
	mu.Unlock()
	if len(gotPrimary) < 2 {
		t.Fatalf("主 provider 请求数=%d，want ≥2", len(gotPrimary))
	}
	if !strings.Contains(gotPrimary[0], "身份A") || strings.Contains(gotPrimary[0], "构造期人设") {
		t.Fatalf("第一次出站 system 没跟着 provider：%q", gotPrimary[0])
	}
	if !strings.Contains(gotPrimary[1], "身份B") || strings.Contains(gotPrimary[1], "构造期人设") {
		t.Fatalf("改 provider 后出站 system 没变：%q", gotPrimary[1])
	}

	if _, err := router.Chat(context.Background(), "u", "hi"); err == nil {
		t.Fatal("主 provider 503 时应进入降级审批")
	}
	if _, err := router.ResolveFallback(context.Background(), "u", "switch", "glm"); err != nil {
		t.Fatalf("切到备用失败：%v", err)
	}
	mu.Lock()
	gotFallback := append([]string(nil), fallbackSystems...)
	mu.Unlock()
	if len(gotFallback) == 0 {
		t.Fatal("备用 provider 没收到请求")
	}
	if !strings.Contains(gotFallback[0], "身份B") || strings.Contains(gotFallback[0], "构造期人设") {
		t.Fatalf("备用出站 system 没跟着 provider：%q", gotFallback[0])
	}
}
