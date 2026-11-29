package messaging

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type personaFakeAgent struct {
	fakeAgent
	reply string
	err   error
}

func (f *personaFakeAgent) ChatWithPersona(context.Context, string) (string, error) {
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
	got := h.personaWrap(context.Background(), body)
	if !strings.Contains(got, body) {
		t.Fatalf("body was altered:\n%s", got)
	}
	if !strings.HasPrefix(got, "先来一句吐槽") || !strings.HasSuffix(got, "收尾卖个萌") {
		t.Fatalf("wrapper words missing: %q", got)
	}
}

func TestPersonaWrapFallsBackToBody(t *testing.T) {
	body := "系统的正文"
	if got := newPersonaHandler("", errors.New("429")).personaWrap(context.Background(), body); got != body {
		t.Fatalf("error should return body, got %q", got)
	}
	if got := newPersonaHandler("没有分隔符只有一句话", nil).personaWrap(context.Background(), body); got != "没有分隔符只有一句话\n\n"+body {
		t.Fatalf("single line should become opener only, got %q", got)
	}
	plain := newTestHandler()
	plain.defaultName = "fake"
	plain.agents["fake"] = &fakeAgent{}
	if got := plain.personaWrap(context.Background(), body); got != body {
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

func TestEmptyReplyFallback(t *testing.T) {
	h := newPersonaHandler("刚才走神了，你再说一遍？", nil)
	if got := h.emptyReplyFallback(context.Background()); got != "刚才走神了，你再说一遍？" {
		t.Fatalf("persona fallback = %q", got)
	}
	plain := newTestHandler()
	if got := plain.emptyReplyFallback(context.Background()); !strings.Contains(got, "走神") {
		t.Fatalf("neutral fallback = %q", got)
	}
}

func TestFriendlyAgentError(t *testing.T) {
	cases := map[string]string{
		"HTTP 429 quota exceeded":   "限流",
		"context deadline exceeded": "等太久",
		"401 unauthorized":          "鉴权",
		"503 bad gateway":           "稳定",
		"some random failure":       "没跑通",
	}
	for input, want := range cases {
		if got := friendlyAgentError(errors.New(input)); !strings.Contains(got, want) {
			t.Fatalf("friendlyAgentError(%q) = %q, want contains %q", input, got, want)
		}
	}
	if friendlyAgentError(nil) != "" {
		t.Fatal("nil error should map to empty string")
	}
}
