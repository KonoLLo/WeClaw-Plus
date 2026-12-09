package messaging

// B3／P0-8 的**真行为针**：不是测 safego 函数本身（那在 internal/safego 里已经钉过），
// 而是走**生产启动点**，让那条 goroutine 的依赖当场 panic，断言：
//   ① 进程活着（测试继续跑）；② 日志出现 `[panic-guard] name=<该站点>`（归属对得上）；
//   ③ 一次 panic 不带走别的任务（同批并发的另一条必须照常跑完）。
// 摘线口径：把对应站点改回裸 `go` ⇒ 该用例变成"测试进程被 panic 打死"（exit≠0，红）。
//
// ⚠ 口径登记：卡片点名的 reflection／oxyz_nightly／oxyz_proactive 三处**没有**做成真行为针——
// 它们的循环体首行就是 ticker，且首轮要跑完整业务（夜间推进要先有归档用户、主动引擎要过时段判定），
// 在本批"只搬不改行为"的范围里注不进确定性 panic。这三处交的是逐根锚点针（见 cmd/safego_enum_b3_test.go
// 的 E5），并把"要不要为它们加数据种子/首轮缝"留给评审裁。

import (
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/safego"
)

func guardWait(t *testing.T, buf *syncBuffer, name string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.Contains(line, safego.PanicGuardLogPrefix) && strings.Contains(line, "name="+name) {
				return line
			}
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatalf("3 秒内没等到 [panic-guard] name=%s 这一行；实际日志：\n%s", name, buf.String())
	return ""
}

// captureGuard 复用包内既有的**带锁**缓冲 syncBuffer：guard 协程写日志与本用例轮询
// 读日志是并发的，裸 bytes.Buffer 在 -race 下会让量具自己判红（B3 首轮 22 条 DATA RACE
// 全是这个形状，不是生产代码的竞态）。
func captureGuard(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	oldW, oldF := log.Writer(), log.Flags()
	log.SetOutput(buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(oldW); log.SetFlags(oldF) })
	return buf
}

// H1 `task_center:stopOne`：abort 回调 panic ⇒ 防护吞掉并归属到该站点，且 stopOne 的
// 后续收尾（task 标记完成）不受影响。
func TestB3H1StopOnePanicContained(t *testing.T) {
	buf := captureGuard(t)
	tc := NewTaskCenter(nil)
	_, _, id := tc.Begin(context.Background(), "account:7/user:u1", "vibe", "标签", "{}", false, func(context.Context) {
		panic("abort-爆炸")
	})
	if !tc.stopOne(id, "stopped", "手动停") {
		t.Fatalf("stopOne 未认领该任务（id=%s）", id)
	}
	line := guardWait(t, buf, "task_center:stopOne")
	if !strings.Contains(line, "panic=abort-爆炸") {
		t.Fatalf("guard 行没带上 panic 内容：%s", line)
	}
}

// H2 **隔离针**：两条并发的 stopOne，一条 panic，另一条必须照常跑完。
// 这条就是卡片里"一次 panic 不得带走其它账号"的形状（同进程内两个账号的两个任务）。
func TestB3H2PanicDoesNotTakeOutSiblingTasks(t *testing.T) {
	captureGuard(t)
	tc := NewTaskCenter(nil)
	var mu sync.Mutex
	survived := map[string]bool{}
	_, _, idA := tc.Begin(context.Background(), "account:7/user:uA", "vibe", "A", "{}", false, func(context.Context) {
		panic("A 崩了")
	})
	_, _, idB := tc.Begin(context.Background(), "account:9/user:uB", "vibe", "B", "{}", false, func(context.Context) {
		mu.Lock()
		survived["B"] = true
		mu.Unlock()
	})
	if !tc.stopOne(idA, "stopped", "x") || !tc.stopOne(idB, "stopped", "x") {
		t.Fatal("两条任务未被同时认领")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := survived["B"]
		mu.Unlock()
		if ok {
			return
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatal("A 的 panic 把 B 一起带走了（或未跑完）：B 的 abort 没执行")
}

// panicAgentB3 的 Chat 直接炸：用来在**生产站点** handler:broadcastToAgents 上注入 panic。
type panicAgentB3 struct{ fakeAgent }

func (p *panicAgentB3) Chat(context.Context, string, string) (string, error) {
	panic("broadcast-agent-炸")
}

func (p *panicAgentB3) ChatWithPersona(context.Context, string, string) (string, error) {
	panic("origin-agent-炸")
}

// H3 `handler:broadcastToAgents`（Run1 站点）：某一路 agent panic ⇒ 防护吞掉并归属到该站点，
// 且**本回合必须照样收尾**——外层是 `for range names { r := <-ch }`，旧形状下那条 goroutine
// 崩了就不再投递，外层**永远等不到**（B3 把"进程崩"换成了"这条消息静默挂住"）。
// 批 B3-b：body 里补了 deferred 兜底交付（panic 那一路交 silent、不补发文本），本用例用
// **超时型断言**验"必须返回"，不再把"挂住"当成已知形状放过。
func TestB3H3BroadcastPanicDoesNotHangTheTurn(t *testing.T) {
	buf := captureGuard(t)
	h := newAgentErrorHandler(t, &panicAgentB3{})
	h.SetDefaultAgent("healthy", &fakeAgent{chatReply: "好的"})
	client, probe := newOutboundClient(t)
	msg := plainUserMessage("你好")

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.broadcastToAgents(context.Background(), client, msg, []string{"default", "healthy"}, "你好")
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("某一路 panic 后 broadcastToAgents 15 秒没返回（外层仍在等 ch）——兜底交付没生效")
	}
	texts := probe.snapshot()
	if len(texts) != 1 || !strings.Contains(texts[0], "好的") {
		t.Fatalf("健康那一路必须照常出站、panic 那一路必须保持静默，实得 %q", texts)
	}
	line := guardWait(t, buf, "handler:broadcastToAgents")
	if !strings.Contains(line, "panic=broadcast-agent-炸") {
		t.Fatalf("guard 行缺 panic 内容：%s", line)
	}
}

// H4 `handler:sendToDefaultAgent`：wrapped body 里第一件事就是给 ilink 发 typing 状态，
// client 传 nil ⇒ 当场 nil deref。防护必须把它吞在这一条站点上，且**不影响调用方 goroutine**。
func TestB3H4TypingStatePanicContained(t *testing.T) {
	buf := captureGuard(t)
	h := newAgentErrorHandler(t, &fakeAgent{})
	done := make(chan struct{})
	safego.SafeGo("test:send-shell", func() {
		h.sendToDefaultAgent(context.Background(), nil, plainUserMessage("你好"), "你好", "cid-b3")
		close(done)
	})
	line := guardWait(t, buf, "handler:sendToDefaultAgent")
	if !strings.Contains(line, "panic=") {
		t.Fatalf("guard 行缺 panic：%s", line)
	}
	// 不断言"调用方跑完"：sendToDefaultAgent 的后半段要走完整回合（agent／任务中心），
	// 在这个夹具里本来就不该期待它秒回——**这条不是本针要钉的东西**，硬等只会造成假红。
	// 进程存活由"测试继续跑到这里"本身证明；站点级隔离另有 H2。
	close(done)
}

// H5 站点名与文件对得上（防止把 name 写成别的站点，导致日志归属张冠李戴）。
func TestB3H5SiteNamesMatchFiles(t *testing.T) {
	for _, c := range []struct{ file, name string }{
		{"task_center.go", "task_center:stopOne"},
		{"heartbeat.go", "heartbeat:Start"},
		{"oxyz_nightly.go", "oxyz_nightly:StartOXYZNightly"},
		{"oxyz_proactive.go", "oxyz_proactive:StartOXYZProactive"},
		{"cron.go", "cron:Start"},
	} {
		raw, err := os.ReadFile(c.file)
		if err != nil {
			t.Skipf("读不到 %s：%v", c.file, err)
			continue
		}
		if strings.Count(string(raw), `("`+c.name+`"`) != 1 {
			t.Fatalf("%s 里 name=%q 的站点数≠1（归属张冠李戴）", c.file, c.name)
		}
	}
}

// H6 常驻循环"退出即打点"（批 B3-b，评审限定形状＝只对 C 类循环）：
// heartbeat 的首轮协程在 ctx 已取消时立刻返回 ⇒ 必须留下一行 [loop-exit]。
// 摘线口径：把 SafeGoLoop 里的 `defer LogLoopExit(name)` 摘掉 ⇒ 本用例必红。
func TestB3B04HeartbeatLoopExitIsLogged(t *testing.T) {
	buf := captureGuard(t)
	r, err := NewHeartbeatRunner(config.HeartbeatConfig{}, nil, "user", func() agent.Agent { return nil })
	if err != nil {
		t.Fatalf("构造 HeartbeatRunner：%v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.Start(ctx)
	want := "[loop-exit] name=heartbeat:Start exited"
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), want) {
			return
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatalf("3 秒内没等到 %q（退出打点没生效）；实得：\n%s", want, buf.String())
}
