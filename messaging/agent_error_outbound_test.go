package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

// 批 13 · N13-11：注入式全链验收。
//
// 硬要求（派单原文）：
//   - 断言必须落在**用户侧出站文本**（messaging/sender.go:133 那一层），不得落在
//     friendlyAgentError 的返回值上，也不得拿日志行当源码。
//   - (a) 出站不含六条模板句任一（needle 表逐条 !Contains）
//   - (b) 出站非空；本批选「静默 + 待发队列」方案 ⇒ 改为断 EnqueuePendingNotification 被调
//   - (c) 正对照：同一夹具改 200 ⇒ 出站是模型回复（没 (c) 则 (a) 恒绿＝假绿）
//   - 错误串必须含 `HTTP 503` 子串
//   - 覆盖两种重试形态：「首次即失败」与「重试后仍失败」

// agentErrorTemplateNeedles 是 friendlyAgentError 的六条模板句（needle 表）。
// 任何一条出现在用户侧出站文本里都算失败。
var agentErrorTemplateNeedles = []string{
	"模型这会儿被限流了，缓半分钟再试一次？",
	"这轮等太久了，我先停下了；稍后重试，或者换个模型试试？",
	"模型鉴权没过，管理员检查一下服务商 Key 吧。",
	"模型服务这会儿不太稳定，稍后再试一次？",
	"这轮上下文太长了，用 /new 开个新会话再试？",
	"这轮没跑通，错误已经记到日志里了；要不要再试一次？",
}

// outboundProbe 收集用户侧出站文本（ilink sendmessage 的 TextItem）。
type outboundProbe struct {
	mu    sync.Mutex
	texts []string
}

func (p *outboundProbe) add(text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.texts = append(p.texts, text)
}

func (p *outboundProbe) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.texts))
	copy(out, p.texts)
	return out
}

// newOutboundClient 起一个只收 sendmessage 的 ilink server，返回 client 与出站探针。
func newOutboundClient(t *testing.T) (*ilink.Client, *outboundProbe) {
	t.Helper()
	probe := &outboundProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ilink.SendMessageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			for _, item := range req.Msg.ItemList {
				if item.TextItem != nil {
					probe.add(item.TextItem.Text)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ret":0}`)
	}))
	t.Cleanup(server.Close)
	client := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: server.URL})
	return client, probe
}

// newAgentErrorHandler 造一个最小可跑 HandleMessage 的 handler，并把 HOME 指到临时目录
// （EnqueuePendingNotification / SaveContextToken 都写 ~/.weclaw，不能碰真实目录）。
func newAgentErrorHandler(t *testing.T, ag agent.Agent) *Handler {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	h := NewHandler(nil, nil)
	// 非零账号（A10：注入式夹具必须给非零可区分值，否则 account_id=0 恒成立，
	// 「带账号归属」这条就没被真正验到）。
	h.SetAccountID(7)
	h.SetAllowedUsers([]string{"user"})
	h.SetDefaultAgent("default", ag)
	return h
}

func plainUserMessage(text string) ilink.WeixinMessage {
	return ilink.WeixinMessage{
		MessageType:  ilink.MessageTypeUser,
		MessageState: ilink.MessageStateFinish,
		FromUserID:   "user",
		ContextToken: "ctx",
		ItemList: []ilink.MessageItem{
			{Type: ilink.ItemTypeText, TextItem: &ilink.TextItem{Text: text}},
		},
	}
}

func queueFilePath(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	return filepath.Join(home, ".weclaw", "pending-notifications.jsonl")
}

func assertNoTemplateNeedle(t *testing.T, texts []string) {
	t.Helper()
	for _, text := range texts {
		for _, needle := range agentErrorTemplateNeedles {
			if strings.Contains(text, needle) {
				t.Fatalf("用户侧出站文本含模板兜底句：%q（整条出站=%q）", needle, text)
			}
		}
	}
}

func assertQueued(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(queueFilePath(t))
	if err != nil {
		t.Fatalf("待发队列文件不存在（EnqueuePendingNotification 未被调）：%v", err)
	}
	if !strings.Contains(string(raw), agentRetryQueueText) {
		t.Fatalf("待发队列里没有补发文本 %q，实际内容=%q", agentRetryQueueText, string(raw))
	}
}

// TestAgentError503RetryThenStillFailsOutbound 是「重试后仍失败」形态：
// httptest 恒返 503 + 真实 agent.NewHTTPAgent，全链从 HandleMessage 进。
func TestAgentError503RetryThenStillFailsOutbound(t *testing.T) {
	agentServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"upstream unavailable"}}`)
	}))
	defer agentServer.Close()

	ag := agent.NewHTTPAgent(agent.HTTPAgentConfig{Endpoint: agentServer.URL, Model: "test", Name: "default"})
	client, probe := newOutboundClient(t)
	h := newAgentErrorHandler(t, ag)

	h.HandleMessage(context.Background(), client, plainUserMessage("你好"))

	texts := probe.snapshot()
	// (a) 出站不含六条模板句任一
	assertNoTemplateNeedle(t, texts)
	// (b) 批 13B R-6：即时出站 1 条静态人设短句（不等用户下次开口）；D-2 后成功即不入队
	if len(texts) != 1 || texts[0] != agentRetryInstantText {
		t.Fatalf("503 应即时出站 1 条静态短句，实际 %d 条：%q", len(texts), texts)
	}
	assertNotQueued(t)
}

// TestAgentError503FirstAttemptFailsOutbound 是「首次即失败」形态：
// agent 直接返回 *agent.HTTPStatusError{503}（不经重试），全链仍从 HandleMessage 进。
func TestAgentError503FirstAttemptFailsOutbound(t *testing.T) {
	ag := &erroringAgent{err: &agent.HTTPStatusError{Status: 503, Body: `{"error":{"message":"upstream unavailable"}}`}}
	client, probe := newOutboundClient(t)
	h := newAgentErrorHandler(t, ag)

	h.HandleMessage(context.Background(), client, plainUserMessage("你好"))

	texts := probe.snapshot()
	assertNoTemplateNeedle(t, texts)
	if len(texts) != 1 || texts[0] != agentRetryInstantText {
		t.Fatalf("503 应即时出站 1 条静态短句，实际 %d 条：%q", len(texts), texts)
	}
	assertNotQueued(t)
}

// TestAgentError503OutboundPositiveControl 是 (c) 正对照：同一夹具改 200 ⇒ 出站是模型回复。
// 没有这根，(a) 的 !Contains 断言在「出站本来就空」时恒绿。
func TestAgentError503OutboundPositiveControl(t *testing.T) {
	agentServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"我在呀，今天过得怎么样？"},"finish_reason":"stop"}]}`)
	}))
	defer agentServer.Close()

	ag := agent.NewHTTPAgent(agent.HTTPAgentConfig{Endpoint: agentServer.URL, Model: "test", Name: "default"})
	client, probe := newOutboundClient(t)
	h := newAgentErrorHandler(t, ag)

	h.HandleMessage(context.Background(), client, plainUserMessage("你好"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("正对照失败：200 时必须有出站（否则 (a) 是假绿）")
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, "我在呀") {
		t.Fatalf("正对照失败：出站不是模型回复：%q", joined)
	}
	assertNoTemplateNeedle(t, texts)
}

// TestAgentError503ErrorStringCarriesHTTP503 钉住派单的硬要求：错误串必须含 `HTTP 503`。
func TestAgentError503ErrorStringCarriesHTTP503(t *testing.T) {
	err := &agent.HTTPStatusError{Status: 503, Body: `{"error":{"message":"upstream unavailable"}}`}
	if !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("503 错误串不含 `HTTP 503`：%q", err.Error())
	}
	if !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatal("unreachable")
	}
}

// TestAgentErrorNonRetryableStillShowsNotice 是反向对照：
// 不可重试的错误（401）必须仍然给用户一句说明，不能被静默吞掉。
func TestAgentErrorNonRetryableStillShowsNotice(t *testing.T) {
	ag := &erroringAgent{err: &agent.HTTPStatusError{Status: 401}}
	client, probe := newOutboundClient(t)
	h := newAgentErrorHandler(t, ag)

	h.HandleMessage(context.Background(), client, plainUserMessage("你好"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("401 不可重试：必须仍然给用户一句说明，实际出站为空")
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, "鉴权") {
		t.Fatalf("401 应出鉴权句，实际出站=%q", joined)
	}
}

// erroringAgent 是一个只返回指定错误的 agent（用于「首次即失败」形态）。
type erroringAgent struct {
	fakeAgent
	err error
}

func (e *erroringAgent) Chat(context.Context, string, string) (string, error) {
	return "", e.err
}

// TestClassifyAgentErrorUsesTypeNotText 是 N13-10 的针：
// 旧的「按错误文本 contains」会把 body 里带 503 字样的 4xx 误判成上游故障。
func TestClassifyAgentErrorUsesTypeNotText(t *testing.T) {
	err := &agent.HTTPStatusError{Status: 400, Body: `{"error":{"message":"upstream 503 mentioned in message"}}`}
	if !strings.Contains(err.Error(), "503") {
		t.Fatalf("前提不成立：错误文本里应当带 503 字样，实际=%q", err.Error())
	}
	retryable, kind := classifyAgentError(err)
	if retryable {
		t.Fatalf("400 不得判为可重试（旧的文本 contains 判据会误判）：kind=%s", kind)
	}
	if kind != agent.AgentErrorClient {
		t.Fatalf("kind = %q, want %q", kind, agent.AgentErrorClient)
	}
	if got := friendlyAgentError(err); strings.Contains(got, "稳定") {
		t.Fatalf("400 不得出「服务不稳定」句，实际=%q", got)
	}
}

// TestAgentErrorChineseTimeoutIsClassified 是 N13-12：
// 自有超时串是中文，分类器的英文关键词永远落 default。
// 本批已把两处超时串改成 %w wrap context.DeadlineExceeded，本测试钉住修复后的行为。
func TestAgentErrorChineseTimeoutIsClassified(t *testing.T) {
	err := fmt.Errorf("模型响应超时，请稍后再试：%w", context.DeadlineExceeded)
	_, kind := classifyAgentError(err)
	if kind != agent.AgentErrorTimeout {
		t.Fatalf("中文超时串未被识别：kind=%q（修复前是 %q）", kind, agent.AgentErrorUnknown)
	}
	if got := friendlyAgentError(err); !strings.Contains(got, "等太久") {
		t.Fatalf("超时句没出来：%q", got)
	}
}

// TestAgentErrorPointWhitelist 是 A16 的①构造期必填：
// 表外点号必须当场 panic，不许运行期静默。
func TestAgentErrorPointWhitelist(t *testing.T) {
	for _, point := range agentErrorPoints {
		assertAgentErrorPoint(point) // 表内不 panic
	}
	for _, bad := range []string{"", "unknown_point", "merged-batch"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("表外点号 %q 未 panic", bad)
				}
			}()
			assertAgentErrorPoint(bad)
		}()
	}
}

// TestAgentErrorReplyRejectsUnknownPoint 是 A16 的②摘线红：
// 「点号漏传 / 传错」必须在 agentErrorReply **内部**当场 panic，而不是静默按默认走。
// 摘掉 agentErrorReply 里 assertAgentErrorPoint(point) 那一行 ⇒ 本用例红。
// （只测 assertAgentErrorPoint 函数本身不够 —— 那样摘掉调用点它照样绿。）
func TestAgentErrorReplyRejectsUnknownPoint(t *testing.T) {
	h := newAgentErrorHandler(t, &erroringAgent{})
	client, _ := newOutboundClient(t)
	msg := plainUserMessage("你好")

	defer func() {
		if recover() == nil {
			t.Fatal("agentErrorReply 收到表外点号未 panic（A16 构造期必填失效）")
		}
	}()
	h.agentErrorReply(context.Background(), client, msg, "bogus_point",
		&agent.HTTPStatusError{Status: 503})
}

// TestAgentErrorReplyHandlesRetryableAndNonRetryable 是 agentErrorReply 的两条分支正对照
// （A17：并列分支各自要有正对照）。
func TestAgentErrorReplyHandlesRetryableAndNonRetryable(t *testing.T) {
	h := newAgentErrorHandler(t, &erroringAgent{})
	client, probe := newOutboundClient(t)
	msg := plainUserMessage("你好")

	// 分支 1：retryable ⇒ handled=true、reply 为空、**当场已即时出站 1 条**（N13B-06 甲）＋入队
	handled, reply := h.agentErrorReply(context.Background(), client, msg, agentErrorPointDefaultAgent,
		&agent.HTTPStatusError{Status: 503})
	if !handled || reply != "" {
		t.Fatalf("retryable 分支：handled=%t reply=%q，want true/空", handled, reply)
	}
	if texts := probe.snapshot(); len(texts) != 1 || texts[0] != agentRetryInstantText {
		t.Fatalf("retryable 分支必须不等用户下次开口就出站 1 条静态短句，实际 %q", texts)
	}
	// D-2：即时成功 ⇒ 不入队（原先无条件 assertQueued 的旧口径已作废）。
	assertNotQueued(t)

	// 分支 2：非 retryable ⇒ handled=false、reply 是模板句
	handled, reply = h.agentErrorReply(context.Background(), client, msg, agentErrorPointDefaultAgent,
		&agent.HTTPStatusError{Status: 401})
	if handled {
		t.Fatalf("非 retryable 分支：handled=true，want false（reply=%q）", reply)
	}
	if !strings.Contains(reply, "鉴权") {
		t.Fatalf("非 retryable 分支：reply=%q，want 含「鉴权」", reply)
	}
}

// TestAgentErrorReplyEnqueuesWithAccountAttribution 钉住 A14 与入队口径：
//
// 队列的配对口径是 `item.Bot == botID && item.To == toUserID`，而
// FlushPendingNotifications 传的是 `msg.FromUserID`（裸 WeChat ID）。
// ⇒ 入队**必须**用裸 ID，账号隔离靠 `bot` 字段（每账号一个 bot）。
// 用 scoped ID 入队会永远 flush 不出去 —— 本测试用「真的调一次 flush」来钉这一点，
// 而不是只断队列文件里有什么。
//
// ⚠ 顺带登记一个**既有**缺陷（本批未修，越界）：`oxyz_proactive.go` 的
// `EnqueuePendingNotification(bot, user.UserID, text)` 用的是 `chat_archive.user_id`
// （scoped，形如 `account:7/user:user`），与 flush 的裸 ID 口径不配 ⇒ 主动引擎的
// 发送失败补发项可能永远 flush 不出去。
func TestAgentErrorReplyEnqueuesWithAccountAttribution(t *testing.T) {
	h := newAgentErrorHandler(t, &erroringAgent{})
	client, probe := newOutboundClient(t)
	msg := plainUserMessage("你好")

	// D-2 后入队只发生在即时那条发送失败时：这里用 500 的发送端触发入队。
	badClient := newFailingOutboundClient(t)
	handled, _ := h.agentErrorReply(context.Background(), badClient, msg, agentErrorPointImage,
		&agent.HTTPStatusError{Status: 503})
	if handled {
		t.Fatal("即时句没发出去时应退回友好错误文本，由调用点出站")
	}
	if h.AccountID() != 7 {
		t.Fatalf("夹具账号不是 7（account_id=%d），「带账号归属」没被真正验到", h.AccountID())
	}
	raw, err := os.ReadFile(queueFilePath(t))
	if err != nil {
		t.Fatalf("读队列失败：%v", err)
	}
	if !strings.Contains(string(raw), `"to":"user"`) {
		t.Fatalf("队列项 to 不是裸 WeChat ID（与 flush 口径不配就永远发不出去）：%q", string(raw))
	}
	if !strings.Contains(string(raw), `"bot":"bot"`) {
		t.Fatalf("队列项没有 bot 归属（账号隔离靠它）：%q", string(raw))
	}

	// 闭环：真的 flush 一次（用能发成功的 client），补发文本必须出站。
	FlushPendingNotifications(context.Background(), client, msg.FromUserID, msg.ContextToken)
	texts := probe.snapshot()
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, agentRetryQueueText) {
		t.Fatalf("flush 后补发文本没有出站（入队口径与 flush 不配）：出站=%q", joined)
	}
	assertNoTemplateNeedle(t, texts)
}

var _ = errors.New
var _ = time.Second
