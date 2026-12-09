package messaging

// B8（P1-63）的针。钉的三件事：
//   · 写死的空头承诺文案（让用户再发一次＋我马上查）已从源码里消失；
//   · a.shell == nil 时 rerunLocalOps 不被调用（计数针，期望值字面量 0／1）；
//   · 没挂 server_shell 的实例不再收到"本轮必须实际调用 server_shell"这道完不成的指令。

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
)

type b8OpsAgent struct {
	identityAgentStub
	mu              sync.Mutex
	convs           []string
	prompts         []string
	shell           *agent.ServerShell
	rerunReply      string
	reportOnRerunOK bool
}

func (a *b8OpsAgent) Chat(_ context.Context, conv, prompt string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.convs = append(a.convs, conv)
	a.prompts = append(a.prompts, prompt)
	if strings.HasSuffix(conv, "#opcheck") {
		if a.rerunReply == "" {
			return "", nil
		}
		return a.rerunReply, nil
	}
	return "服务器负载 0.05，内存充足，磁盘用了 40%。", nil
}

func (a *b8OpsAgent) Info() agent.AgentInfo { return agent.AgentInfo{Name: "fake", Type: "http"} }

// TakeToolReport：主回合报"一次 shell 都没请求"（正是伪造回答的形状），
// 重跑回合按 reportOnRerunOK 决定是否真的执行过。
func (a *b8OpsAgent) TakeToolReport(conv string) (agent.ToolExecutionReport, bool) {
	if !strings.HasSuffix(conv, "#opcheck") {
		return agent.ToolExecutionReport{}, true
	}
	if !a.reportOnRerunOK {
		return agent.ToolExecutionReport{}, true
	}
	report := agent.ToolExecutionReport{Requested: 1, Executed: 1}
	report.ByTool = map[string]agent.ToolStats{"server_shell": {Requested: 1, Executed: 1}}
	return report, true
}

// Shell() 让夹具能表达"这个实例到底挂没挂 server_shell"，与 HTTPAgent 同形状。
func (a *b8OpsAgent) Shell() *agent.ServerShell { return a.shell }

func (a *b8OpsAgent) opcheckCalls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, conv := range a.convs {
		if strings.HasSuffix(conv, "#opcheck") {
			n++
		}
	}
	return n
}

func (a *b8OpsAgent) mainPrompt() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, conv := range a.convs {
		if !strings.HasSuffix(conv, "#opcheck") {
			return a.prompts[i]
		}
	}
	return ""
}

// B8 ①：兜底文案里不许再出现那句兑现不了的承诺。
// 断言串故意拆成两段拼接：本批的机检是 grep -c "<那句原文>" messaging/ ＝ 0，
// 针自己写出整串会让这个机检永远红。
func TestB8NoEmptyPromiseFallbackTextInSources(t *testing.T) {
	forbidden := "你再发一次" + "，我马上查"
	for _, literal := range []string{localOpsRerunFailedReply, localOpsNoShellReply} {
		if strings.Contains(literal, forbidden) {
			t.Fatalf("兜底文案仍含空头承诺：%q", literal)
		}
	}
}

// B8 ②（主针）：a.shell == nil ⇒ rerunLocalOps 一次都不被调用（期望值字面量 0）。
// 摘掉 handler.go 里的 agentHasShellTool 前置 ⇒ 计数变 1 ⇒ 本针红。
func TestB8RerunSkippedWhenAgentHasNoShell(t *testing.T) {
	ag := &b8OpsAgent{shell: nil, rerunReply: "真实输出：负载 0.11。"}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("看看服务器状态"))

	if n := ag.opcheckCalls(); n != 0 {
		t.Fatalf("无 shell 能力时重跑次数 = %d, want 0", n)
	}
	texts := probe.snapshot()
	if len(texts) != 1 || !strings.Contains(texts[0], "没接上服务器命令的通道") {
		t.Fatalf("屏幕出站 = %q, want 恰 1 条说明命令通道未接上", texts)
	}
	if strings.Contains(ag.mainPrompt(), localOpsToolHint) {
		t.Fatalf("无 shell 能力的实例仍收到「本轮必须实际调用 server_shell」这道完不成的指令：\n%s", ag.mainPrompt())
	}
}

// B8 ②b（正对照）：挂了 shell ⇒ 重跑恰 1 次（期望值字面量 1），且用真实输出替换伪造回答。
func TestB8RerunRunsOnceWhenShellEquipped(t *testing.T) {
	sh := agent.NewServerShell(0, 0)
	ag := &b8OpsAgent{shell: sh, rerunReply: "执行命令：uptime\n输出结果：load average: 0.11", reportOnRerunOK: true}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("看看服务器状态"))

	if n := ag.opcheckCalls(); n != 1 {
		t.Fatalf("有 shell 能力时重跑次数 = %d, want 1", n)
	}
	if !strings.Contains(ag.mainPrompt(), "server_shell") {
		t.Fatalf("有 shell 能力时主回合应带工具提示：\n%s", ag.mainPrompt())
	}
	texts := probe.snapshot()
	if len(texts) != 1 || !strings.Contains(texts[0], "load average: 0.11") {
		t.Fatalf("屏幕出站 = %q, want 恰 1 条真实输出", texts)
	}
}

// B8 ②c：挂了 shell 但重跑仍没真执行 ⇒ 走"没拿到真实输出"那句，而不是"你再发一次"。
func TestB8RerunFailureUsesHonestLine(t *testing.T) {
	ag := &b8OpsAgent{shell: agent.NewServerShell(0, 0), rerunReply: "", reportOnRerunOK: false}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("看看服务器状态"))

	if n := ag.opcheckCalls(); n != 1 {
		t.Fatalf("重跑次数 = %d, want 1", n)
	}
	texts := probe.snapshot()
	if len(texts) != 1 || !strings.Contains(texts[0], "还是没拿到真实输出") {
		t.Fatalf("屏幕出站 = %q, want 恰 1 条如实说明没拿到真实输出", texts)
	}
}
