package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// 批 13B R-1（N13B-02）：同一账号在运行时的身份**只能有一份可调用**。
// 两条字面量各自独占，便于在实发串里一眼看出进的是哪一份。
const (
	rawPersonaLiteral    = "独占原文串PERSONARAW"
	adaptedOriginLiteral = "独占适配串ORIGINADAPTED"
)

type captureUpstream struct {
	mu       sync.Mutex
	messages []ChatMessage
}

func (c *captureUpstream) systemText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, m := range c.messages {
		if m.Role == "system" {
			if text, ok := m.Content.(string); ok {
				out = append(out, text)
			}
		}
	}
	return strings.Join(out, "\n")
}

func (c *captureUpstream) add(msgs []ChatMessage) {
	c.mu.Lock()
	c.messages = append([]ChatMessage(nil), msgs...)
	c.mu.Unlock()
}

type upstreamPayload struct {
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

func newCaptureUpstream(t *testing.T) (*httptest.Server, *captureUpstream) {
	t.Helper()
	rec := &captureUpstream{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload upstreamPayload
		if err := json.Unmarshal(body, &payload); err == nil {
			msgs := make([]ChatMessage, 0, len(payload.Messages))
			for _, item := range payload.Messages {
				var text string
				_ = json.Unmarshal(item.Content, &text)
				msgs = append(msgs, ChatMessage{Role: item.Role, Content: text})
			}
			rec.add(msgs)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"收到"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(server.Close)
	return server, rec
}

// TestOutboundCarriesOnlyOneIdentitySource 是 N13B-02：
// 构造"同一账号两份可调用"（构造期原文 ＋ provider 的提炼适配版）⇒ 出站里必须只有一份。
// 改前的形状（provider 不参与 system 段、身份只取 `a.systemPrompt`）在这里红。
func TestOutboundCarriesOnlyOneIdentitySource(t *testing.T) {
	server, rec := newCaptureUpstream(t)
	ag := NewHTTPAgent(HTTPAgentConfig{
		Endpoint:            server.URL,
		Model:               "test",
		Name:                "default",
		SystemPrompt:        rawPersonaLiteral,
		MaxInputTokens:      5000,
		HistoryBudgetTokens: 1000,
	})
	ag.SetSystemPromptProvider(func(string) string { return adaptedOriginLiteral })

	if _, err := ag.Chat(context.Background(), "account:7/user:u", "在吗"); err != nil {
		t.Fatalf("Chat: %v", err)
	}

	system := rec.systemText()
	if !strings.Contains(system, adaptedOriginLiteral) {
		t.Fatalf("R-1：适配版没进出站 system 段：%q", system)
	}
	if strings.Contains(system, rawPersonaLiteral) {
		t.Fatalf("R-1：同一账号两份可调用身份来源同时进了出站串：%q", system)
	}
	if got := ag.systemIdentitySource("account:7/user:u"); got != "adapted" {
		t.Fatalf("身份来源归属读数 = %q, want adapted", got)
	}
}

// TestLegacyAgentWithoutProviderKeepsConfigPersona 是上一根的正对照（A17：并列出口各自要有针）：
// provider 没装配（单账号 legacy 路径、ACP/CLI 型）时，构造期原文照常进 system 段，
// 不能被改成人人裸挂。
func TestLegacyAgentWithoutProviderKeepsConfigPersona(t *testing.T) {
	server, rec := newCaptureUpstream(t)
	ag := NewHTTPAgent(HTTPAgentConfig{
		Endpoint:            server.URL,
		Model:               "test",
		Name:                "default",
		SystemPrompt:        rawPersonaLiteral,
		MaxInputTokens:      5000,
		HistoryBudgetTokens: 1000,
	})
	if _, err := ag.Chat(context.Background(), "account:7/user:u", "在吗"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if !strings.Contains(rec.systemText(), rawPersonaLiteral) {
		t.Fatalf("未装配 provider 时原文必须照常进 system 段：%q", rec.systemText())
	}
	if got := ag.systemIdentitySource("account:7/user:u"); got != "legacy_persona_raw" {
		t.Fatalf("身份来源归属读数 = %q, want legacy_persona_raw", got)
	}
}
