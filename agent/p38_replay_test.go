package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
)

// P38 改前/改后同输入重放：dump 读数必须是改前那组字面量。
func TestP38ReplayDump(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"收到"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{
		Endpoint:            server.URL,
		Model:               "test",
		SystemPrompt:        "构造期原文P38",
		MaxInputTokens:      5000,
		HistoryBudgetTokens: 1000,
	})
	ag.SetSystemPromptProvider(func(string) string { return "适配身份P38" })
	ag.history["u"] = []ChatMessage{
		{Role: "user", Content: "历史用户P38"},
		{Role: "assistant", Content: "历史回复P38"},
	}
	ag.mu.Lock()
	ag.summaries["u"] = summaryState{Text: "记忆摘要P38"}
	ag.mu.Unlock()

	content := "【O:快照P38；Y:心情0.5】\n\n今天"
	if _, err := ag.Chat(context.Background(), "u", content); err != nil {
		t.Fatalf("chat: %v", err)
	}
	records := readPromptDumpRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("dump records = %d, want 1", len(records))
	}
	r := records[0]
	if r.SentSystemSHA != "48a0bc3b66ced7514a460e034696cfe0e64eb2095aa5bb184aa2399d62faf4b2" {
		t.Fatalf("SentSystemSHA 变了: %s", r.SentSystemSHA)
	}
	if r.WholeSHA256 != "ee78974abe9369e9afe52e6266c7891f4bb81dfc5a75202dd452e9541dcdaaf1" {
		t.Fatalf("WholeSHA256 变了: %s", r.WholeSHA256)
	}
	if !r.EstimateEqualsSent {
		t.Fatalf("EstimateEqualsSent = false，估算与实发不一致")
	}
	if len(r.Segments) == 0 || r.Segments[0].Bytes != 2008 {
		t.Fatalf("system 段字节数变了: %+v", r.Segments)
	}
	if r.WholeBytes != 2162 {
		t.Fatalf("WholeBytes 变了: %d", r.WholeBytes)
	}
	if r.SegmentCount != 5 {
		t.Fatalf("SegmentCount 变了: %d", r.SegmentCount)
	}
}
