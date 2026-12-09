package messaging

import (
	"context"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/commandnorm"
)

// 件 39 行为针：走真实入口 `/助手`，必须命中 /agent 分发并给出“可用助手”回执。
// 摘掉 v7_commands.go 的 "/助手" case ⇒ 归一化不再变 /agent，本针在回执断言处变红。
func TestP39AssistantAliasDispatchesToAgentCommand(t *testing.T) {
	h := newAgentErrorHandler(t, &fakeAgent{chatReply: "不该走到普通聊天"})
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/助手"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("`/助手` 没有任何出站回执")
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, "可用助手：") {
		t.Fatalf("`/助手` 没有命中 /agent 分发（回执=%q）", joined)
	}
	if !strings.Contains(joined, "default（当前）") {
		t.Fatalf("`/助手` 回执缺少当前助手字面量（回执=%q）", joined)
	}
	if !strings.Contains(joined, "用法：/agent <名称> 切换；@名称 消息 定向发送") {
		t.Fatalf("`/助手` 回执缺少用法字面量（回执=%q）", joined)
	}
	if got := commandnorm.Normalize("/助手"); got != "/agent" {
		t.Fatalf("commandnorm.Normalize(/助手) = %q, want /agent", got)
	}
}
