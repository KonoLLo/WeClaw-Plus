package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

// P0-11 验收（行为针）：工具轮的**每一轮实发请求**里，system 段必须同时含
// provider 身份与五条约束——不是"函数被调"。
func TestToolRoundsKeepIdentityAndFiveConstraints(t *testing.T) {
	var systems []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) > 0 && req.Messages[0].Role == "system" {
			systems = append(systems, req.Messages[0].Content)
		}
		w.Header().Set("Content-Type", "application/json")
		if len(systems) == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"server_shell","arguments":"{\"command\":\"echo hi\"}"}}]},"finish_reason":"tool_calls"}],"usage":{}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"好的"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", SystemPrompt: "构造期人设", Endpoint: server.URL, MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	ag.SetSystemPromptProvider(func(string) string { return "适配身份" })
	ag.tools = []map[string]any{{"type": "function", "function": map[string]any{"name": "server_shell", "parameters": map[string]any{"type": "object"}}}}

	if _, err := ag.Chat(context.Background(), "u", "执行命令"); err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	if len(systems) != 2 {
		t.Fatalf("工具轮应有 2 次实发，实得 %d", len(systems))
	}
	for i, system := range systems {
		for _, want := range []string{"适配身份", "【事实约束】", "【整体回应】", "【回复长度】", "【规则优先级】", "与用户交流时请使用简体中文"} {
			if !strings.Contains(system, want) {
				t.Fatalf("第 %d 轮实发 system 缺少 %q：\n%s", i+1, want, system)
			}
		}
		if strings.Contains(system, "【场景推进】") {
			t.Fatalf("第 %d 轮实发 system 混进了场景推进：\n%s", i+1, system)
		}
	}
	if systems[0] != systems[1] {
		t.Fatalf("工具轮 system 不应在轮间变化（旧 bug 是第 0 轮就被覆盖）：\n1=%q\n2=%q", systems[0], systems[1])
	}
}

// B6：anthropic 出口的实发 bytes 也要有 dump（离线构造证据，现网无 anthropic 行）。
// 断言两件事：请求体里两条 system 已按 anthropic 形状合并成顶层 system 字段；
// dump 记录的 body_sha256/body_bytes 与这条实发体同源。
func TestAnthropicOutboundIsDumpedAtSendPoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)
	resetDumpCountersForTest()

	var served map[string]any
	var servedRaw []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		servedRaw, _ = io.ReadAll(r.Body)
		_ = json.Unmarshal(servedRaw, &served)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`))
	}))
	defer server.Close()

	ag := NewHTTPAgent(HTTPAgentConfig{Model: "claude-test", Protocol: "anthropic", Endpoint: server.URL, APIKey: "k", SystemPrompt: "你是她", MaxInputTokens: 5000, HistoryBudgetTokens: 1000})
	if _, err := ag.Chat(context.Background(), "u", "hi"); err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	system, _ := served["system"].(string)
	if !strings.Contains(system, "【事实约束】") || !strings.Contains(system, "你是她") {
		t.Fatalf("anthropic 顶层 system 未合并身份与五条：%q", system)
	}
	records := readPromptDumpRecords(t, dir)
	if len(records) != 1 {
		t.Fatalf("dump 记录数 = %d, want 1", len(records))
	}
	if records[0].BodyBytes != len(servedRaw) || records[0].BodySHA256 != dumpSHA256(string(servedRaw)) {
		t.Fatalf("dump 的实发 bytes 指纹与真实请求体不符: dump=%d/%s served=%d", records[0].BodyBytes, records[0].BodySHA256, len(servedRaw))
	}
}
