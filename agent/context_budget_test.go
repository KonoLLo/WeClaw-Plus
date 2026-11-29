package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

func TestEstimateTokens(t *testing.T) {
	if got := EstimateTokens("你好世界"); got < 3 || got > 5 {
		t.Fatalf("Chinese token estimate = %d", got)
	}
	if got := EstimateTokens("hello world"); got < 2 || got > 4 {
		t.Fatalf("English token estimate = %d", got)
	}
}

func TestBuildMessagesCompactsOldHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"用户正在开发一个待办工具，已完成数据模型，下一步补测试。"}}]}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{
		Endpoint:            server.URL,
		Model:               "test",
		SystemPrompt:        "你是编程助手",
		MaxInputTokens:      1200,
		MaxOutputTokens:     256,
		HistoryBudgetTokens: 300,
		ReserveOutputTokens: 64,
	})
	for i := 0; i < 12; i++ {
		ag.history["u"] = append(ag.history["u"],
			ChatMessage{Role: "user", Content: "这是较早的需求和讨论内容，需要保留目标、文件路径与未完成事项。"},
			ChatMessage{Role: "assistant", Content: "这是较早的回复，包含一些实现细节和决定。"})
	}
	messages, err := ag.buildMessagesWithBudget(context.Background(), "u", "现在继续")
	if err != nil {
		t.Fatal(err)
	}
	if estimateMessagesTokens(messages) > 1200-64 {
		t.Fatalf("messages exceed budget: %d", estimateMessagesTokens(messages))
	}
	foundSummary := false
	for _, message := range messages {
		if message.Role == "system" && strings.Contains(message.Content.(string), "早期对话摘要") {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("compacted summary missing: %+v", messages)
	}
	if len(messages) >= len(ag.history["u"])+2 {
		t.Fatalf("history was not reduced: messages=%d history=%d", len(messages), len(ag.history["u"]))
	}
}

func TestBuildMessagesWithinBudgetDoesNotCompact(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	ag.history["u"] = []ChatMessage{{Role: "user", Content: "你好"}, {Role: "assistant", Content: "你好"}}
	messages, err := ag.buildMessagesWithBudget(context.Background(), "u", "继续")
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(messages))
	}
	if summary := ag.loadSummary("u"); summary != "" {
		t.Fatalf("unexpected summary: %q", summary)
	}
}
