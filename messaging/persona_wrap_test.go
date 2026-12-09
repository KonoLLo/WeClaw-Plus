package messaging

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
)

type personaFakeAgent struct {
	fakeAgent
	reply string
	err   error
}

func (f *personaFakeAgent) ChatWithPersona(context.Context, string, string) (string, error) {
	return f.reply, f.err
}

func newPersonaHandler(reply string, err error) *Handler {
	h := newTestHandler()
	h.defaultName = "fake"
	h.agents["fake"] = &personaFakeAgent{reply: reply, err: err}
	return h
}

func TestPersonaWrapKeepsBodyVerbatim(t *testing.T) {
	h := newPersonaHandler("先来一句吐槽\n===\n收尾卖个萌", nil)
	body := "查询：磁盘占用\n\n/dev/sda1 使用率 92%" // 正文必须逐字保留
	got := h.personaWrap(context.Background(), "wxid-u", body)
	if !strings.Contains(got, body) {
		t.Fatalf("body was altered:\n%s", got)
	}
	if !strings.HasPrefix(got, "先来一句吐槽") || !strings.HasSuffix(got, "收尾卖个萌") {
		t.Fatalf("wrapper words missing: %q", got)
	}
}

func TestPersonaWrapFallsBackToBody(t *testing.T) {
	body := "系统的正文"
	if got := newPersonaHandler("", errors.New("429")).personaWrap(context.Background(), "wxid-u", body); got != body {
		t.Fatalf("error should return body, got %q", got)
	}
	if got := newPersonaHandler("没有分隔符只有一句话", nil).personaWrap(context.Background(), "wxid-u", body); got != "没有分隔符只有一句话\n\n"+body {
		t.Fatalf("single line should become opener only, got %q", got)
	}
	plain := newTestHandler()
	plain.defaultName = "fake"
	plain.agents["fake"] = &fakeAgent{}
	if got := plain.personaWrap(context.Background(), "wxid-u", body); got != body {
		t.Fatalf("agent without persona call should return body, got %q", got)
	}
}

func TestSplitPersonaWrap(t *testing.T) {
	cases := []struct {
		in     string
		opener string
		closer string
	}{
		{"开场\n===\n收尾", "开场", "收尾"},
		{"开场白：哟\n===\n收尾白：走了", "哟", "走了"},
		{"只有一句", "只有一句", ""},
		{"", "", ""},
		{"```\n开场\n===\n收尾\n```", "开场", "收尾"},
	}
	for _, c := range cases {
		opener, closer := splitPersonaWrap(c.in)
		if opener != c.opener || closer != c.closer {
			t.Fatalf("split(%q) = (%q,%q), want (%q,%q)", c.in, opener, closer, c.opener, c.closer)
		}
	}
}

// TestEmptyReplyFallback 原样钉的是"让模型生成一句『你再说一遍』"——那正是 P0-10 里
// 用户被要求重讲的直接来源，批 13H 已把这条形状换掉（见 emptyReplyFallback 的注释）。
// 保留本用例只为留下"旧形状已死"的登记：新行为由 empty_fallback_13h_test.go 的
// N13H11/N13H12/N13H13 钉住，这里只断"绝不出现要求重讲的句子"。
func TestEmptyReplyFallback(t *testing.T) {
	h := newPersonaHandler("刚才走神了，你再说一遍？", nil)
	client, _ := newOutboundClient(t)
	got := h.emptyReplyFallback(context.Background(), client, plainUserMessage("你好"))
	if strings.Contains(got, "再说一遍") {
		t.Fatalf("兜底句仍在要求对方重讲：%q", got)
	}
	plain := newTestHandler()
	plainClient, _ := newOutboundClient(t)
	if got := plain.emptyReplyFallback(context.Background(), plainClient, plainUserMessage("你好")); strings.Contains(got, "再说一遍") {
		t.Fatalf("无 persona 的 handler 同样不得要求重讲：%q", got)
	}
}

// TestFriendlyAgentError 按**类型 + 状态码**构造错误（批 13 判据变更）。
// 旧版用裸文本（"HTTP 429 quota exceeded"）驱动，那是「按错误文本 contains」的产物；
// 判据换成类型后裸文本一律落 unknown，所以这里改用真实错误类型，而不是放宽断言。
func TestFriendlyAgentError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"429 限流", &agent.HTTPStatusError{Status: 429}, "限流"},
		{"deadline 超时", fmt.Errorf("模型响应超时，请稍后再试：%w", context.DeadlineExceeded), "等太久"},
		{"401 鉴权", &agent.HTTPStatusError{Status: 401}, "鉴权"},
		{"503 上游故障", &agent.HTTPStatusError{Status: 503}, "稳定"},
		{"无法归类", errors.New("some random failure"), "没跑通"},
	}
	for _, c := range cases {
		if got := friendlyAgentError(c.err); !strings.Contains(got, c.want) {
			t.Fatalf("%s: friendlyAgentError(%v) = %q, want contains %q", c.name, c.err, got, c.want)
		}
	}
	if friendlyAgentError(nil) != "" {
		t.Fatal("nil error should map to empty string")
	}
}

// P0-11b：人设包装必须把**会话 scope**传下去（account:N/user:M），
// 否则 GetAgentOrigin(account_id, "") 必 miss、降级成静态兜底。
type scopedPersonaFake struct {
	fakeAgent
	gotConv string
}

func (f *scopedPersonaFake) ChatWithPersona(_ context.Context, conversationID, _ string) (string, error) {
	f.gotConv = conversationID
	return "开头\n===\n结尾", nil
}

func TestPersonaWrapPassesConversationScope(t *testing.T) {
	h := newTestHandler()
	h.SetAccountID(2)
	h.defaultName = "fake"
	fake := &scopedPersonaFake{}
	h.agents["fake"] = fake
	got := h.personaWrap(context.Background(), "wxid-u", "系统正文")
	if want := "account:2/user:wxid-u"; fake.gotConv != want {
		t.Fatalf("conversationID = %q, want %q", fake.gotConv, want)
	}
	if !strings.Contains(got, "系统正文") {
		t.Fatalf("正文必须保留：%q", got)
	}
}
