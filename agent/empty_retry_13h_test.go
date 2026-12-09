package agent

// 批 13H（P0-10 上游空返回被吞）——agent 侧的针。
// 三条判据各自的形状：
//   ① 白名单加 malformed_response（移植现网 fix.3-①）→ N13H01/N13H02/N13H03
//   ③ 空返回按 finish 打点、白名单外也可见            → N13H03/N13H04
//   ② 重试仍空不得丢用户原话（fix.3 明确不修的那半）  → N13H05/N13H06
// 期望值一律写字面量，不用现场算出的变量；每条都配正对照（N13H03 vs N13H02、N13H06 vs N13H05）。

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// syncLog13H 是**带锁**的日志缓冲：B3-b 的用例会在 goroutine 写日志时轮询读取，
// 裸 bytes.Buffer 在 -race 下会把量具自己判红（messaging 侧 B3 首轮就吃过 22 条）。
type syncLog13H struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLog13H) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLog13H) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureAgentLog13H 接管标准 logger（agent 包此前没有日志捕获助手，名字带批次后缀避免撞名）。
func captureAgentLog13H(t *testing.T) *syncLog13H {
	t.Helper()
	buf := &syncLog13H{}
	oldWriter := log.Writer()
	oldFlags := log.Flags()
	oldPrefix := log.Prefix()
	log.SetOutput(buf)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
		log.SetPrefix(oldPrefix)
	})
	return buf
}

// emptyServer 按脚本逐次应答；脚本用尽后重复最后一条。
func emptyServer13H(t *testing.T, bodies ...string) (*httptest.Server, *int) {
	t.Helper()
	// dumpEmptyCompletion 写 os.UserHomeDir()/.weclaw/empty-replies.log，不隔离会污染真实家目录。
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx := calls
		if idx >= len(bodies) {
			idx = len(bodies) - 1
		}
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(bodies[idx]))
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

const (
	bodyEmptyMalformed = `{"choices":[{"message":{"content":""},"finish_reason":"malformed_response"}]}`
	bodyEmptyFilter    = `{"choices":[{"message":{"content":""},"finish_reason":"content_filter"}]}`
	bodyRecovered      = `{"choices":[{"message":{"content":"这次接上了"},"finish_reason":"stop"}]}`
)

// N13H01 白名单本体针：表驱动，期望值全是字面量。
// 摘掉 `|| reason == "malformed_response"` ⇒ malformed_response 那行红。
func TestN13H01RetryableEmptyWhitelistIncludesMalformedResponse(t *testing.T) {
	cases := []struct {
		in   string
		want bool
		why  string
	}{
		{"", true, "旧形状：无 finish 的空包"},
		{"stop", true, "旧形状：正常结束但无内容"},
		{"malformed_response", true, "现网 12-05 当日 8/8 的真实形状（fix.3-①）"},
		{"  MALFORMED_RESPONSE ", true, "大小写＋首尾空格同样进白名单（归一化在 retryableEmpty 内）"},
		{"content_filter", false, "上游主动拒绝：重试只会白烧间隔"},
		{"length", false, "截断另有处置，不进空返回补试"},
		{"tool_calls", false, "带工具调用的响应不该被当成空补试"},
	}
	for _, c := range cases {
		if got := retryableEmpty(c.in); got != c.want {
			t.Fatalf("retryableEmpty(%q)=%t, want %t（%s）", c.in, got, c.want, c.why)
		}
	}
}

// N13H02 接线层：malformed_response 在真实 completeWithToolsLimit 里**确实进入补试**并拿回内容。
// 旧白名单下这条必然红（calls 只会是 1）——这正是现网 `recovered by retry` 计数 0 的形状。
func TestN13H02MalformedResponseActuallyRetried(t *testing.T) {
	server, calls := emptyServer13H(t, bodyEmptyMalformed, bodyRecovered)
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", Shell: NewServerShell(0, 0)})
	reply, err := ag.completeWithToolsLimit(context.Background(), "u1", []ChatMessage{{Role: "user", Content: "在吗"}}, 3)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if reply != "这次接上了" {
		t.Fatalf("reply=%q, want 字面量「这次接上了」", reply)
	}
	if *calls != 2 {
		t.Fatalf("calls=%d, want 2（malformed_response 必须被补试一次）", *calls)
	}
}

// N13H03 content_filter 必**不**补试，但必须**可见**（①的独立处置＝不静默）。
// 与 N13H02 构成同一条判据的正反两面：证明"calls 计数"这个量具本身有效。
func TestN13H03ContentFilterNotRetriedButLogged(t *testing.T) {
	buf := captureAgentLog13H(t)
	server, calls := emptyServer13H(t, bodyEmptyFilter, bodyRecovered)
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", Shell: NewServerShell(0, 0)})
	reply, err := ag.completeWithToolsLimit(context.Background(), "u1", []ChatMessage{{Role: "user", Content: "在吗"}}, 3)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if reply != "" {
		t.Fatalf("reply=%q, want 空串（content_filter 不补试）", reply)
	}
	if *calls != 1 {
		t.Fatalf("calls=%d, want 1（补试 content_filter 只是白烧 300ms/600ms）", *calls)
	}
	if got := buf.String(); !strings.Contains(got, "[agent] empty completion skipped finish=content_filter conv=u1 retried=0") {
		t.Fatalf("白名单外的空返回必须留下一行可 grep 的打点，实际日志：\n%s", got)
	}
}

// N13H04 补试两次仍空 ⇒ 一行带 finish／conv／次数的 unrecovered 打点，交上层兜底。
// 摘掉 unrecovered 那行 log.Printf ⇒ 本用例红。
func TestN13H04ExhaustedRetryIsLoggedWithAttribution(t *testing.T) {
	buf := captureAgentLog13H(t)
	server, calls := emptyServer13H(t, bodyEmptyMalformed)
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", Shell: NewServerShell(0, 0)})
	reply, err := ag.completeWithToolsLimit(context.Background(), "u1", []ChatMessage{{Role: "user", Content: "在吗"}}, 3)
	if err != nil {
		t.Fatalf("err=%v, want nil（空返回不是错误，兜底在 messaging 层）", err)
	}
	if reply != "" {
		t.Fatalf("reply=%q, want 空串", reply)
	}
	if *calls != 3 {
		t.Fatalf("calls=%d, want 3（1 次原始＋emptyRetryAttempts=2 次补试）", *calls)
	}
	if got := buf.String(); !strings.Contains(got, "[agent] empty completion unrecovered finish=malformed_response conv=u1 retried=2") {
		t.Fatalf("补试耗尽必须打一行归属完整的日志，实际：\n%s", got)
	}
}

// N13H05 ②的行为断言（不是 assertNotNil）：空回合之后，**下一轮历史里仍含该句**，
// 且历史里不再出现"空的 assistant 记录"那个洞。
// P1-30(e) 起兜底句也作为 assistant 行留在进程内历史（用户下一轮不会重讲），
// 摘掉 chatWithLimit 里新增的 assistant append ⇒ 本用例红。
func TestN13H05EmptyTurnKeepsUserMessageInHistory(t *testing.T) {
	server, _ := emptyServer13H(t, bodyEmptyMalformed)
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", Shell: NewServerShell(0, 0)})
	const userSentence = "这条我必须被记住，别让我重讲"
	reply, err := ag.Chat(context.Background(), "u1", userSentence)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if reply != "" {
		t.Fatalf("reply=%q, want 空串（走兜底；返回值保持空，避免被 chat_archive 归档）", reply)
	}
	hist := ag.SnapshotHistory("u1")
	if len(hist) != 2 {
		t.Fatalf("history 长度=%d，want 2（用户原话＋兜底句）；实际=%+v", len(hist), hist)
	}
	if hist[0].Role != "user" {
		t.Fatalf("第一条 role=%q, want user", hist[0].Role)
	}
	if got, _ := hist[0].Content.(string); got != userSentence {
		t.Fatalf("用户原话丢失/改写：history=%q want %q", got, userSentence)
	}
	if hist[1].Role != "assistant" {
		t.Fatalf("第二条 role=%q, want assistant 兜底行", hist[1].Role)
	}
	if got, _ := hist[1].Content.(string); got != EmptyReplyFallbackText {
		t.Fatalf("兜底行=%q, want %q", got, EmptyReplyFallbackText)
	}
	for _, m := range hist {
		if m.Role == "assistant" {
			if s, _ := m.Content.(string); strings.TrimSpace(s) == "" {
				t.Fatalf("历史里仍有空的 assistant 记录（下一轮会出现「说了一半」的洞）：%+v", hist)
			}
		}
	}
}

// N13H06 正对照：正常回合必须**成对**写入历史。
// 没有这条，N13H05 可以由"这条路径从不写历史"顶出来——那是假绿。
func TestN13H06NonEmptyTurnStillWritesBothRoles(t *testing.T) {
	server, _ := emptyServer13H(t, bodyRecovered)
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", Shell: NewServerShell(0, 0)})
	reply, err := ag.Chat(context.Background(), "u1", "正常的的一句")
	if err != nil || reply != "这次接上了" {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
	hist := ag.SnapshotHistory("u1")
	if len(hist) != 2 {
		t.Fatalf("history 长度=%d, want 2（user＋assistant 成对）；实际=%+v", len(hist), hist)
	}
	if hist[0].Role != "user" || hist[1].Role != "assistant" {
		t.Fatalf("role 次序错：%+v", hist)
	}
	if got, _ := hist[1].Content.(string); got != "这次接上了" {
		t.Fatalf("assistant 记录=%q, want 「这次接上了」", got)
	}
}

// N13H07 ctx 在"拿到空返回、准备补试"那一刻取消 ⇒ 不再空转补试，且打点要说清放弃在第几次。
// 取消必须发生在首包**之后**：首包之前就取消会连一次 HTTP 都发不出去，钉不到这条分支。
func TestN13H07ContextCancelAbandonIsAttributed(t *testing.T) {
	buf := captureAgentLog13H(t)
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	calls := 0
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(bodyEmptyMalformed))
	}))
	t.Cleanup(server.Close)
	ag := NewHTTPAgent(HTTPAgentConfig{Endpoint: server.URL, Model: "test", Shell: NewServerShell(0, 0)})
	// 直接钉 retryEmptyCompletion 这条分支：取消发生在"空返回已到手、补试还没发出"之间。
	// 走完整 Chat 路径不行——ctx 一取消，首包本身就会以错误收场，测不到 abandoned 那条。
	cancel()
	first := completion{content: "", finishReason: "malformed_response"}
	got, ok := ag.retryEmptyCompletion(ctx, []ChatMessage{{Role: "user", Content: "在吗"}}, false, "u1", first)
	if ok {
		t.Fatalf("ctx 已取消却报 recovered=true")
	}
	if got.content != "" || got.finishReason != "malformed_response" {
		t.Fatalf("应原样交回首包，实际 finish=%s content=%q", got.finishReason, got.content)
	}
	if calls != 0 {
		t.Fatalf("calls=%d, want 0（ctx 已取消不得再补试）", calls)
	}
	if buf.String() == "" {
		t.Fatalf("日志捕获探针是哑的（后续 0 命中不算证据）")
	}
	if got := buf.String(); !strings.Contains(got, "[agent] empty completion abandoned finish=malformed_response conv=u1 retried=0") {
		t.Fatalf("取消路径必须留下 abandoned 打点，实际：\n%s", got)
	}
}
