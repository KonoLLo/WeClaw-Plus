package messaging

import (
	"strings"
	"testing"
)

// P1-54b：聊天热路径改走 modelOutboundText 后的两条语义各钉一根针。
// 期望值全部字面量；收口被摘或语义被改时这里必红。

// 针 A：无标签 + oxyzThought=true ⇒ 原样通过，不得截短或改写。
func TestP1_54bChatPlainReplyPassesThrough(t *testing.T) {
	raw := "今天外面下雨，出门记得带伞，别又淋成落汤鸡。"
	visible, thought, stripped := modelOutboundText(raw)
	if visible != raw || thought != "" || stripped {
		t.Fatalf("无标签文本被收口改写：visible=%q thought=%q stripped=%v", visible, thought, stripped)
	}
	h := &Handler{}
	if got := h.stripInnerMonologue("u", raw, true); got != raw {
		t.Fatalf("oxyzThought=true 时正常回复被改动：%q", got)
	}
}

// 针 B：有标签但剥完无正文 ⇒ 走默认兜底句，且不外泄标签或独白。
func TestP1_54bChatTagOnlyFallsBack(t *testing.T) {
	h := &Handler{}
	got := h.stripInnerMonologue("u", "<thought>只有内心独白，没有给用户的话。</thought>", true)
	want := "（沉默了一拍）等我理理思路再回你。"
	if got != want {
		t.Fatalf("剥完为空未走默认兜底：got %q want %q", got, want)
	}
	for _, leak := range []string{"thought", "reply", "内心独白"} {
		if strings.Contains(got, leak) {
			t.Fatalf("兜底回执泄露了 %q：%q", leak, got)
		}
	}
}

// 针 C：salvageThoughtReply 生效时必须留下可机检日志行（P1-54 收口时丢失）。
func TestP1_54bSalvageLogKept(t *testing.T) {
	logs := captureLogs(t)
	visible, _, stripped := modelOutboundText("<thought>心里想着他<reply>可见的话</reply>")
	if !stripped || visible != "可见的话" {
		t.Fatalf("salvage 前置不成立：visible=%q stripped=%v", visible, stripped)
	}
	if !strings.Contains(logs.String(), "[oxyz] salvaged reply") {
		t.Fatalf("salvage 生效但没有日志：%q", logs.String())
	}
}
