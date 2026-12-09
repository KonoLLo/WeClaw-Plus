package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
)

// B7-lite：budget_class 必须从调用方 ctx 一路传到实发 dump。
// 摘线口径：去掉 completeMeta 里的赋值 ⇒ 本针红（dump 行缺 budget_class）。
func TestDumpRecordsBudgetClassFromContext(t *testing.T) {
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
		var req struct {
			Messages []ChatMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"好"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "你是她", Endpoint: server.URL, MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	gateCtx := WithBudgetClass(context.Background(), "gate")
	if _, err := ag.Chat(gateCtx, "u-gate", "帮我记住周三交报告"); err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	if _, err := ag.Chat(context.Background(), "u-chat", "今天怎么样"); err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	records := readPromptDumpRecords(t, dir)
	if len(records) != 2 {
		t.Fatalf("dump 记录数 = %d, want 2", len(records))
	}
	if records[0].BudgetClass != "gate" {
		t.Fatalf("gate 轮 budget_class = %q, want \"gate\"（ctx→dump 的传递断了）", records[0].BudgetClass)
	}
	if records[1].BudgetClass != "" {
		t.Fatalf("未挂档位的轮次 budget_class 必须为空串，实际 %q", records[1].BudgetClass)
	}
}

// B7-lite 补针（评审 13:5x M2 覆盖面）：带工具出口的 tool_loop 与空返回补试 empty_retry
// 两处 meta 也必须带 budget_class。只钓 completeMeta 一根会让这两处静默失效。
func TestDumpRecordsBudgetClassOnToolLoopAndEmptyRetry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()

	server, _ := emptyServer13H(t, bodyEmptyMalformed, bodyRecovered)
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", Shell: NewServerShell(0, 0), MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	ctx := WithBudgetClass(context.Background(), "gate")
	if _, err := ag.completeWithToolsLimit(ctx, "u-tool", []ChatMessage{{Role: "user", Content: "在吗"}}, 3); err != nil {
		t.Fatalf("tools chat failed: %v", err)
	}
	records := readPromptDumpRecords(t, dir)
	got := map[string]string{}
	for _, record := range records {
		got[record.Exit] = record.BudgetClass
	}
	for _, exit := range []string{"tool_loop", "empty_retry"} {
		class, ok := got[exit]
		if !ok {
			t.Fatalf("缺出口 %q 的 dump 行（实得出口：%v）", exit, got)
		}
		if class != "gate" {
			t.Fatalf("出口 %q 的 budget_class = %q, want \"gate\"（meta 未带档位）", exit, class)
		}
	}
}
