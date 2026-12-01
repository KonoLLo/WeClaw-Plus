package agent

import (
	"strings"
	"testing"
)

func TestSummaryPromptStyles(t *testing.T) {
	chat := summaryPrompt("", "对话内容")
	for _, want := range []string{"情绪感受", "默契", "约定"} {
		if !strings.Contains(chat, want) {
			t.Fatalf("chat summary prompt missing %q: %s", want, chat)
		}
	}
	if strings.Contains(chat, "重要文件路径") {
		t.Fatal("chat summary must not ask for file paths")
	}
	vibe := summaryPrompt("vibe", "对话内容")
	if !strings.Contains(vibe, "重要文件路径") || !strings.Contains(vibe, "未完成事项") {
		t.Fatalf("vibe summary prompt lost engineering details: %s", vibe)
	}
	if !strings.Contains(vibe, "对话内容") || !strings.Contains(chat, "对话内容") {
		t.Fatal("prompt must embed the conversation input")
	}
}
