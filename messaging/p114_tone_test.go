package messaging

import (
	"context"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func p114ToneBaseTags(tone string) string {
	if tone == "" {
		return `{"base":"鲸鱼娘","traits":["嘴硬心软"]}`
	}
	return `{"base":"鲸鱼娘","traits":["嘴硬心软"],"tone":"` + tone + `"}`
}

func p114ToneOrigin(tone string) store.AgentOrigin {
	return store.AgentOrigin{
		BaseTags:        p114ToneBaseTags(tone),
		EvolvedTraits:   "[]",
		CoreFear:        "怕被忽视",
		WorldDict:       `{"race":"深海鲸鱼"}`,
		AbsoluteAnchors: `["绝不提分手"]`,
	}
}

// N1：抽取 schema 输出 tone 后，落库 origin 的精炼版必须出现整句口吻行。
func TestP114ToneExtractionPersistsAndRenders(t *testing.T) {
	const extract = `{"base":"鲸鱼娘","traits":["嘴硬心软"],"tone":"爱用歪理打趣、被夸会追一嘴","race":"深海鲸鱼","core_fear":"怕被忽视","anchors":["绝不提分手"]}`
	h, db, userID := newIdentityHandler(t, &identityAgentStub{extractReply: extract})
	origin, _, err := h.extractOrigin(context.Background(), "原话：她是一只怕打雷的鲸鱼娘。")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(origin.BaseTags, `"tone":"爱用歪理打趣、被夸会追一嘴"`) {
		t.Fatalf("tone 没进 BaseTags：%s", origin.BaseTags)
	}
	if err := db.SaveAgentOrigin(7, userID, origin, "test"); err != nil {
		t.Fatal(err)
	}
	stored, ok, err := db.GetAgentOrigin(7, userID)
	if err != nil || !ok {
		t.Fatalf("origin 没落库：ok=%v err=%v", ok, err)
	}

	want := "她是深海鲸鱼 鲸鱼娘。\n" +
		"性格：嘴硬心软。\n" +
		"她说话的方式：爱用歪理打趣、被夸会追一嘴。\n" +
		"绝对底线：绝不提分手。\n" +
		"她心里有个没说出口的害怕：怕被忽视。"
	if got := originIdentityText(stored); got != want {
		t.Fatalf("带 tone 的生产文本不对：\n got=%q\nwant=%q", got, want)
	}
	view := originReadOnlyView(stored)
	if !strings.Contains(view, "她说话的方式：爱用歪理打趣、被夸会追一嘴。") {
		t.Fatalf("视图没显示 tone：%q", view)
	}
	if strings.Contains(view, "怕被忽视") {
		t.Fatalf("视图泄漏 core_fear：%q", view)
	}
}

// N2：口吻行必须真的接在 originIdentityLines 上；摘掉就红。
func TestP114ToneLineIsWired(t *testing.T) {
	found := ""
	for _, line := range originIdentityLines(p114ToneOrigin("爱用歪理打趣、被夸会追一嘴")) {
		if line.field == originLineTone {
			found = line.text
		}
	}
	if found != "她说话的方式：爱用歪理打趣、被夸会追一嘴。" {
		t.Fatalf("tone 行没接线：%q", found)
	}
}

// N3：旧 BaseTags 没有 tone 时，精炼版逐字保持件 34 的形状。
func TestP114ToneMissingKeepsLegacyText(t *testing.T) {
	h, _, _ := newIdentityHandler(t, &identityAgentStub{
		extractReply: `{"base":"鲸鱼娘","traits":["嘴硬心软"],"race":"深海鲸鱼","core_fear":"怕被忽视","anchors":["绝不提分手"]}`,
	})
	origin, _, err := h.extractOrigin(context.Background(), "原话：她是一只怕打雷的鲸鱼娘。")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(origin.BaseTags, `"tone"`) {
		t.Fatalf("无 tone 的抽取仍写了 tone 键：%s", origin.BaseTags)
	}
	want := "她是深海鲸鱼 鲸鱼娘。\n" +
		"性格：嘴硬心软。\n" +
		"绝对底线：绝不提分手。\n" +
		"她心里有个没说出口的害怕：怕被忽视。"
	if got := originIdentityText(origin); got != want {
		t.Fatalf("旧 JSON 兼容被污染：\n got=%q\nwant=%q", got, want)
	}
}

// O 段不取 tone：同字段下有无 tone，O 行必须逐字相同。
func TestP114ToneDoesNotEnterOSegment(t *testing.T) {
	without := p114ToneOrigin("")
	with := p114ToneOrigin("爱用歪理打趣、被夸会追一嘴")
	const wantO = "O:深海鲸鱼 鲸鱼娘（嘴硬心软），底线：绝不提分手。"
	if got := originOSegmentLine(with); got != wantO {
		t.Fatalf("O 段被 tone 污染：%q, want %q", got, wantO)
	}
	if originOSegmentLine(with) != originOSegmentLine(without) {
		t.Fatal("有无 tone 改变了 O 段")
	}
}

// 抽取 schema 必须带 tone，且解析侧只留两条、压到 14 rune。
func TestP114TonePromptAndNormalize(t *testing.T) {
	if !strings.Contains(originExtractPrompt, `"tone"`) {
		t.Fatal("抽取 prompt 没有 tone 字段")
	}
	parsed, err := parseOriginExtract(`{"base":"鲸鱼娘","traits":[],"tone":"甲、乙、丙"}`)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Tone != "甲、乙" {
		t.Fatalf("tone 没限到两条：%q", parsed.Tone)
	}
	long, err := parseOriginExtract(`{"base":"鲸鱼娘","traits":[],"tone":"一二三四五六七八九十一二三四五六"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := []rune(long.Tone); len(got) != 14 {
		t.Fatalf("tone 没压到 14 rune：%d %q", len(got), long.Tone)
	}
}

// W6：tone 也必须在限制亲密条款的拒绝扇描里；合法 tone 不能被误拒。
func TestP114ToneBannedPhraseRejected(t *testing.T) {
	if _, err := parseOriginExtract(`{"base":"鲸鱼娘","traits":[],"tone":"无法拥抱、爱打趣"}`); err == nil {
		t.Fatal("tone 含限制亲密条款却没有报错")
	} else if err.Error() != "设定里出现了限制亲密的条款" {
		t.Fatalf("错误信息不是既有字面量：%q", err.Error())
	}
	if _, err := parseOriginExtract(`{"base":"鲸鱼娘","traits":[],"tone":"爱打趣"}`); err != nil {
		t.Fatalf("合法 tone 被误拒：%v", err)
	}
}
