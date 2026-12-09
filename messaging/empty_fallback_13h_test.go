package messaging

// 批 13H（P0-10）——messaging 侧的针。钉的是"重试仍空之后发生什么"：
//   · ③ 按账号打点（归属键＝隔离键；account_id 与 scoped user 都要出现在同一行）
//   · ② 不再让模型自己生成"请再说一遍"，改为「先应一声＋入补发队列」（复用 13D 常量）
//   · 接线层：两处调用点各自一根针（N13H14 行为针／N13H15 行为针／N13H16 结构兜底）
// 期望值一律字面量；每条都配正对照，防止"因为从不发送所以从不要求重讲"这种假绿。

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
)

// instantText13H 是 13D 定下的静态即时句（字面量，故意不引常量，改常量必须让针红）。
const instantText13H = "唔……模型那边刚刚卡了一下，我先应你一声，缓过来就接着说。"

// countingPersonaAgent13H 既能被 personaWrap 调用，又能数出被调了几次。
type countingPersonaAgent13H struct {
	fakeAgent
	mu    sync.Mutex
	calls int
}

func (c *countingPersonaAgent13H) ChatWithPersona(context.Context, string, string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return "走神了，你再说一遍？", nil
}

func (c *countingPersonaAgent13H) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// N13H11 打点归属＋出站文本形状：账号、scoped user、即时句、且**不得要求对方重讲**。
// 摘掉 log.Printf("[empty-fallback] account_id=%d user=%s", …) ⇒ 红。
func TestN13H11EmptyFallbackCarriesAccountAttribution(t *testing.T) {
	buf := captureLogs(t)
	h := newAgentErrorHandler(t, &fakeAgent{})
	client, _ := newOutboundClient(t)
	got := h.emptyReplyFallback(context.Background(), client, plainUserMessage("在吗"))
	if got != instantText13H {
		t.Fatalf("兜底句=%q, want 字面量 %q", got, instantText13H)
	}
	if strings.Contains(got, "再说一遍") || strings.Contains(got, "重新说") {
		t.Fatalf("P0-10 的旧形状又回来了（要求对方重讲）：%q", got)
	}
	line := "[empty-fallback] account_id=7 user=account:7/user:user" + "\n"
	if !strings.Contains(buf.String(), line) {
		t.Fatalf("缺少带账号归属的打点行 %q，实际日志：\n%s", line, buf.String())
	}
}

// N13H12（D-2 改写）补发队列只在即时那句发不出去时写入：
// 成功 ⇒ 不入队（否则用户下次开口收到同义双发）；失败 ⇒ 入队兜底。
func TestN13H12EmptyFallbackEnqueuesOnlyOnSendFailure(t *testing.T) {
	h := newAgentErrorHandler(t, &fakeAgent{})
	msg := plainUserMessage("在吗")

	// 正对照：发送成功 ⇒ 出站是兜底句、队列空。
	goodClient, probe := newOutboundClient(t)
	if err := h.sendReplyWithMedia(context.Background(), goodClient, msg, "default", "", "cid-13h"); err != nil {
		t.Fatalf("sendReplyWithMedia err=%v", err)
	}
	if texts := probe.snapshot(); len(texts) != 1 || texts[0] != instantText13H {
		t.Fatalf("兜底句没有出站：%q", texts)
	}
	assertNotQueued(t)

	// 失败分支：即时那句发不出去 ⇒ 入队。
	badClient := newFailingOutboundClient(t)
	if err := h.sendReplyWithMedia(context.Background(), badClient, msg, "default", "", "cid-13h"); err == nil {
		t.Fatal("发送服务 500 时应返回错误")
	}
	assertQueued(t)
}

// N13H13 空返回兜底**不得再调模型**：现网那半条"P0-10 让模型生成一句道歉"正是重讲压力的来源，
// 且空返回时打的是同一个 endpoint（同 13B R-6 的理由）。
// 正对照：personaWrap 走同一个假 agent 必须计数 ≥1，否则这个计数探针本身是哑的。
func TestN13H13EmptyFallbackNeverCallsTheModelAgain(t *testing.T) {
	h := newAgentErrorHandler(t, &countingPersonaAgent13H{})
	client, _ := newOutboundClient(t)
	h.emptyReplyFallback(context.Background(), client, plainUserMessage("在吗"))
	if n := h.getDefaultAgent().(*countingPersonaAgent13H).count(); n != 0 {
		t.Fatalf("兜底路径调了模型 %d 次，want 0（endpoint 刚刚空返回过）", n)
	}
	h.personaWrap(context.Background(), "wxid-u", "系统正文")
	if n := h.getDefaultAgent().(*countingPersonaAgent13H).count(); n < 1 {
		t.Fatalf("正对照失效：personaWrap 未调用 ChatWithPersona（计数探针是哑的，N13H13 的 0 不算证据）")
	}
}

// N13H14 **接线针（行为）**：handler.go 的 sendReplyWithMedia 里那一行空回复兜底。
// 摘掉 `reply = h.emptyReplyFallback(ctx, client, msg)` ⇒ 发出去的是空串，本用例红。
func TestN13H14FallbackWiredIntoSendReplyWithMedia(t *testing.T) {
	buf := captureLogs(t)
	h := newAgentErrorHandler(t, &fakeAgent{})
	client, probe := newOutboundClient(t)
	msg := plainUserMessage("在吗")
	if err := h.sendReplyWithMedia(context.Background(), client, msg, "default", "", "cid-13h"); err != nil {
		t.Fatalf("sendReplyWithMedia err=%v", err)
	}
	texts := probe.snapshot()
	if len(texts) != 1 || texts[0] != instantText13H {
		t.Fatalf("空回复必须被兜底句顶替后出站，实际出站=%q", texts)
	}
	if !strings.Contains(buf.String(), "[empty-fallback] account_id=7 user=account:7/user:user"+"\n") {
		t.Fatalf("调用点被摘：出站句对了但打点没走，实际日志：\n%s", buf.String())
	}
}

// N13H15 **接线针（行为）**：task_delivery.go 的 deliverChatTaskResult 同样一处兜底。
// ⚠ 诚实登记：taskID 为空时它转手就进 sendReplyWithMedia，所以摘掉 :100 这一行**可能不红**
// （被下游兜住）。本批交件会给出这一根的真实摘线读数，不拿"函数在"顶替"接线在"。
func TestN13H15FallbackWiredIntoDeliverChatTaskResult(t *testing.T) {
	h := newAgentErrorHandler(t, &fakeAgent{})
	client, probe := newOutboundClient(t)
	msg := plainUserMessage("在吗")
	h.deliverChatTaskResult(context.Background(), client, msg, "default", "", "cid-13h", "")
	texts := probe.snapshot()
	if len(texts) != 1 || texts[0] != instantText13H {
		t.Fatalf("deliverChatTaskResult 的空回复未兜底，实际出站=%q", texts)
	}
}

// N13H16 结构兜底（第二层，不单独作数）：两处调用点各命中一次，且没有残留旧签名调用。
func TestN13H16AssemblyCallSitesStillPresent(t *testing.T) {
	for _, rel := range []string{"messaging/handler.go", "messaging/task_delivery.go"} {
		src := readRepoFile13H(t, rel)
		if n := strings.Count(src, "h.emptyReplyFallback(ctx, client, msg)"); n != 1 {
			t.Fatalf("%s 里兜底调用点命中 %d 次，want 1", rel, n)
		}
		if n := strings.Count(src, "h.emptyReplyFallback(ctx)"); n != 0 {
			t.Fatalf("%s 里仍残留旧签名调用 %d 处（编译器逼出来的调用点没改全）", rel, n)
		}
	}
}

// readRepoFile13H 与 13G-2 的同族助手同形：先试 ../ 再试仓库根，取不到就跳过。
func readRepoFile13H(t *testing.T, rel string) string {
	t.Helper()
	for _, p := range []string{"../" + rel, rel} {
		if b, err := os.ReadFile(p); err == nil {
			return string(b)
		}
	}
	t.Skipf("读不到 %s（工作目录不在包目录下），结构针跳过", rel)
	return ""
}
