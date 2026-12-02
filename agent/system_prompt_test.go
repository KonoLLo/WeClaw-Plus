package agent

import (
	"strings"
	"testing"
)

func TestSystemPromptTextIncludesFactBoundary(t *testing.T) {
	withPersona := (&HTTPAgent{systemPrompt: "鲸鱼娘"}).systemPromptText()
	for _, want := range []string{"鲸鱼娘", "【事实约束】", "【整体回应】", "【场景推进】", "【回复长度】", "自然展开", "保留必要的动作", "【规则优先级】", "简体中文"} {
		if !strings.Contains(withPersona, want) {
			t.Fatalf("system prompt missing %q: %s", want, withPersona)
		}
	}
	if strings.Contains(withPersona, "2–3 段以内") {
		t.Fatal("reply-length instruction should not hard-cap role-play to 2–3 paragraphs")
	}
	withoutPersona := (&HTTPAgent{}).systemPromptText()
	for _, want := range []string{"【事实约束】", "【整体回应】", "【场景推进】", "【回复长度】", "【规则优先级】", "简体中文"} {
		if !strings.Contains(withoutPersona, want) {
			t.Fatalf("empty persona prompt missing %q: %s", want, withoutPersona)
		}
	}
}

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
