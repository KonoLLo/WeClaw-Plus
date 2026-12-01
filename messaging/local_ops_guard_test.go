package messaging

import (
	"context"
	"errors"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
)

func TestRerunLocalOpsRequiresRealShellCall(t *testing.T) {
	h := NewHandler(nil, nil)
	report := agent.ToolExecutionReport{}
	report.Executed = 0 // fallback default

	okAgent := &fakeAgent{chatReply: "负载 0.1，内存充足，磁盘 30%。"}
	okReport := agent.ToolExecutionReport{}
	okReport.ByTool = map[string]agent.ToolStats{"server_shell": {Requested: 1, Executed: 1}}
	okReport.Executed = 1
	okAgent.toolReport = okReport
	if got, ok := h.rerunLocalOps(context.Background(), okAgent, "u1", "看看服务器状态"); !ok || got == "" {
		t.Fatalf("real execution should pass: %q ok=%v", got, ok)
	}

	noCall := &fakeAgent{chatReply: "服务器一切正常。"}
	noCall.toolReport = report
	if _, ok := h.rerunLocalOps(context.Background(), noCall, "u1", "看看服务器状态"); ok {
		t.Fatal("no shell execution must fail")
	}

	failing := &fakeAgent{chatErr: errors.New("offline")}
	if _, ok := h.rerunLocalOps(context.Background(), failing, "u1", "看看服务器状态"); ok {
		t.Fatal("chat error must fail")
	}
}
