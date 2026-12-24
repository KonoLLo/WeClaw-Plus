package agent

// B3-c-2 行为针（route C）：ACP 的"交结果型"协程在 panic／提前返回时必须补投结果，
// 且每轮等待有上限。摘线口径见每根用例注释；断言全部是超时型，不睡觉。

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func newB3CACP() *ACPAgent {
	ag := NewACPAgent(ACPAgentConfig{Command: "/usr/local/bin/codex"})
	ag.started = true
	ag.stdin = nopWriteCloser{Writer: io.Discard}
	ag.cmd = &exec.Cmd{Process: &os.Process{Pid: 4242}}
	ag.codexInitialized = true
	return ag
}

// C1 `acp_agent:ChatWithAttachmentsAndProgress` 的 prompt 协程 panic ⇒ 必须补投 error，
// 让外层 for-select 立刻收尾。摘线口径：把 `delivered := false` 改成 `true` ⇒ 3 秒超时红。
func TestB3C1PromptPanicDeliversError(t *testing.T) {
	ag := newB3CACP()
	ag.sessions["conv"] = "s1"
	ag.rpcCall = func(context.Context, string, interface{}) (json.RawMessage, error) {
		panic("prompt-爆炸")
	}
	type out struct {
		reply string
		err   error
	}
	done := make(chan out, 1)
	go func() {
		reply, err := ag.ChatWithAttachmentsAndProgress(context.Background(), "conv", "hi", nil, nil)
		done <- out{reply, err}
	}()
	select {
	case got := <-done:
		if got.err == nil || !strings.Contains(got.err.Error(), "本轮 prompt 中断（panic: prompt-爆炸）") {
			t.Fatalf("panic 未被补投成本轮错误，实得 err=%v reply=%q", got.err, got.reply)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("prompt 协程 panic 后 15 秒没返回——补投没生效")
	}
}

// C2 `acp_agent:chatCodexAppServer` 的 turn 协程 panic ⇒ 必须补投 error 事件。
// 摘线口径：把 `delivered := false` 改成 `true` ⇒ 3 秒超时红。
func TestB3C2TurnPanicDeliversErrorEvent(t *testing.T) {
	ag := newB3CACP()
	ag.protocol = protocolCodexAppServer
	ag.rpcCall = func(_ context.Context, method string, _ interface{}) (json.RawMessage, error) {
		switch method {
		case "thread/start":
			return json.RawMessage(`{"thread":{"id":"th-1"}}`), nil
		case "turn/start":
			panic("turn-爆炸")
		default:
			return nil, nil
		}
	}
	type out struct {
		reply string
		err   error
	}
	done := make(chan out, 1)
	go func() {
		reply, err := ag.ChatWithAttachmentsAndProgress(context.Background(), "conv", "hi", nil, nil)
		done <- out{reply, err}
	}()
	select {
	case got := <-done:
		if got.err == nil || !strings.Contains(got.err.Error(), "本轮 turn 中断（panic: turn-爆炸）") {
			t.Fatalf("panic 未被补投成 turn 错误事件，实得 err=%v reply=%q", got.err, got.reply)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("turn 协程 panic 后 15 秒没返回——补投没生效")
	}
}

// C3 readLoop 退出 ⇒ **所有**在途 rpc 必须拿到 error（不是只投一个）。
// 摘线口径：删掉 readLoop defer 里的 pending 投递循环 ⇒ 本用例读不到响应，红。
func TestB3C3ReadLoopExitFailsAllPendingRPCs(t *testing.T) {
	ag := NewACPAgent(ACPAgentConfig{Command: "/usr/local/bin/codex"})
	run := &acpProcess{ctx: context.Background(), scanner: bufio.NewScanner(strings.NewReader("")), done: make(chan struct{})}
	ag.run = run // 本地空 reader，无真实子进程

	chans := make([]chan *rpcResponse, 3)
	ag.pendingMu.Lock()
	for i := range chans {
		chans[i] = make(chan *rpcResponse, 1)
		ag.pending[int64(i+1)] = chans[i]
	}
	ag.pendingMu.Unlock()

	ag.readLoop(run)

	for i, ch := range chans {
		select {
		case resp := <-ch:
			if resp == nil || resp.Error == nil || resp.Error.Code != -32000 {
				t.Fatalf("pending[%d] 拿到的不是读循环退出错误：%#v", i+1, resp)
			}
		default:
			t.Fatalf("pending[%d] 没拿到退出错误（在途 rpc 会干等到 ctx 超时）", i+1)
		}
	}
}

// C4 每轮等待有上限：调用方没给 deadline 时，rpc 拿到的 ctx 必须已经有 deadline，
// 且量级来自 DefaultHTTPTimeout（不新造魔数）。
// 摘线口径：删掉 ChatWithAttachmentsAndProgress 开头的 WithTimeout 兜底 ⇒ 本用例红。
func TestB3C4PromptWaitIsBounded(t *testing.T) {
	ag := newB3CACP()
	ag.sessions["conv"] = "s1"
	var sawDeadline bool
	var remaining time.Duration
	ag.rpcCall = func(ctx context.Context, _ string, _ interface{}) (json.RawMessage, error) {
		if d, ok := ctx.Deadline(); ok {
			sawDeadline = true
			remaining = time.Until(d)
		}
		return nil, context.DeadlineExceeded
	}
	_, _ = ag.ChatWithAttachmentsAndProgress(context.Background(), "conv", "hi", nil, nil)
	if !sawDeadline {
		t.Fatal("无 deadline 的调用方进来后，rpc 的 ctx 仍然没有 deadline——整轮可无限挂住")
	}
	if remaining <= DefaultHTTPTimeout-time.Minute || remaining > DefaultHTTPTimeout {
		t.Fatalf("兜底上限不是来自 DefaultHTTPTimeout（剩余 %v，期望约 %v）", remaining, DefaultHTTPTimeout)
	}
}
