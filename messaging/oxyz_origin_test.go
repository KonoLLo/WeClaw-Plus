package messaging

import (
	"strings"
	"testing"
)

func TestParseOriginExtract(t *testing.T) {
	raw := `{"base":"傲娇","traits":["嘴硬心软","偶尔黏人"],"race":"鲸鱼娘","weakness":"缺水","world_traits":["气泡音"],"core_fear":"被丢下","anchors":["绝不提分手"]}`
	parsed, err := parseOriginExtract("前缀 " + raw + " 后缀")
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Base != "傲娇" || parsed.Race != "鲸鱼娘" || len(parsed.Traits) != 2 || len(parsed.Anchors) != 1 {
		t.Fatalf("parsed = %+v", parsed)
	}
	if _, err := parseOriginExtract(`{"base":"猫娘","anchors":["无法拥抱"]}`); err == nil {
		t.Fatal("intimacy-blocking anchor must be rejected")
	}
	if _, err := parseOriginExtract("没有 JSON"); err == nil {
		t.Fatal("missing JSON must fail")
	}
}

func TestOriginSummaryAndConfirm(t *testing.T) {
	summary := originSummary(originExtract{Base: "傲娇", Race: "鲸鱼娘", Weakness: "缺水", Anchors: []string{"绝不提分手"}})
	for _, want := range []string{"鲸鱼娘", "傲娇", "缺水", "绝不提分手", "确认"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q: %s", want, summary)
		}
	}
	if !isOriginConfirm("确认") || !isOriginConfirm(" 好 ") || isOriginConfirm("再补充一点") {
		t.Fatal("confirm detection wrong")
	}
}
