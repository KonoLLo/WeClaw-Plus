package agent

import (
	"context"
	"strings"
	"testing"
)

func TestRecallChatToolDispatch(t *testing.T) {
	var gotConversation, gotQuery string
	var gotDays, gotLimit int
	a := &HTTPAgent{recall: func(_ context.Context, conversationID, query string, days, limit int) (string, error) {
		gotConversation, gotQuery, gotDays, gotLimit = conversationID, query, days, limit
		return "2026-11-29 21:30 用户：草莓冰淇淋", nil
	}}
	var call ToolCall
	call.Function.Name = "recall_chat"
	call.Function.Arguments = `{"query":"冰淇淋","days":7,"limit":3}`
	report := ToolExecutionReport{}
	out := a.runTool(context.Background(), "account:1/user:u1", call, &report)
	if !strings.Contains(out, "草莓冰淇淋") {
		t.Fatalf("tool output = %q", out)
	}
	if gotConversation != "account:1/user:u1" || gotQuery != "冰淇淋" || gotDays != 7 || gotLimit != 3 {
		t.Fatalf("handler args = %q %q %d %d", gotConversation, gotQuery, gotDays, gotLimit)
	}
}

func TestRecallChatToolDefaults(t *testing.T) {
	var gotDays, gotLimit int
	a := &HTTPAgent{recall: func(_ context.Context, _, _ string, days, limit int) (string, error) {
		gotDays, gotLimit = days, limit
		return "", nil
	}}
	var call ToolCall
	call.Function.Name = "recall_chat"
	call.Function.Arguments = `{"query":"冰淇淋"}`
	report := ToolExecutionReport{}
	out := a.runTool(context.Background(), "c", call, &report)
	if out != "没有检索到相关原话。" {
		t.Fatalf("empty result text = %q", out)
	}
	if gotDays != 30 || gotLimit != 5 {
		t.Fatalf("defaults = days %d limit %d", gotDays, gotLimit)
	}
}

func TestRecallChatToolRejectsEmptyQuery(t *testing.T) {
	a := &HTTPAgent{recall: func(context.Context, string, string, int, int) (string, error) {
		t.Fatal("handler must not run for empty query")
		return "", nil
	}}
	var call ToolCall
	call.Function.Name = "recall_chat"
	call.Function.Arguments = `{"query":"   "}`
	report := ToolExecutionReport{}
	if out := a.runTool(context.Background(), "c", call, &report); !strings.Contains(out, "为空") {
		t.Fatalf("empty query output = %q", out)
	}
}

func TestBuildRecallRewritePrompt(t *testing.T) {
	withEvidence := buildRecallRewritePrompt("上次那家店叫什么", "我记得是草莓店", "2026-11-20 用户：想吃草莓冰淇淋")
	for _, want := range []string{"上次那家店叫什么", "我记得是草莓店", "草莓冰淇淋", "不要逐字复述"} {
		if !strings.Contains(withEvidence, want) {
			t.Fatalf("prompt missing %q: %s", want, withEvidence)
		}
	}
	withoutEvidence := buildRecallRewritePrompt("上次那家店叫什么", "我记得是草莓店", "")
	if !strings.Contains(withoutEvidence, "没有找到") || !strings.Contains(withoutEvidence, "不要编造") {
		t.Fatalf("empty-evidence prompt = %s", withoutEvidence)
	}
	for _, p := range []string{withEvidence, withoutEvidence} {
		if strings.Contains(p, "系统提示") && strings.Contains(p, "工具调用") {
			t.Fatalf("prompt leaks internal wording: %s", p)
		}
	}
}
