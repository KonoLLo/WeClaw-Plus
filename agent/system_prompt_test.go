package agent

import "testing"

func TestApplySystemPromptReplacesEachRound(t *testing.T) {
	ag := &HTTPAgent{}
	state := "状态一"
	ag.systemPromptProvider = func() string { return "系统提示\n" + state }
	messages := []ChatMessage{{Role: "system", Content: "旧提示"}, {Role: "user", Content: "问题"}}
	messages = ag.applySystemPrompt(messages)
	if messages[0].Content != "系统提示\n状态一" {
		t.Fatalf("system prompt=%q", messages[0].Content)
	}
	state = "状态二"
	messages = ag.applySystemPrompt(messages)
	if messages[0].Content != "系统提示\n状态二" {
		t.Fatalf("system prompt did not refresh: %q", messages[0].Content)
	}
}
