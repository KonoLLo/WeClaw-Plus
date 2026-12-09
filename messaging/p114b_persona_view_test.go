package messaging

import (
	"context"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func p114bViewOrigin() store.AgentOrigin {
	return store.AgentOrigin{
		RawInput:        "原话：她是一只怕打雷的鲸鱼娘。",
		BaseTags:        `{"base":"鲸鱼娘","traits":["嘴硬心软","惜力"]}`,
		EvolvedTraits:   `[{"text":"最近更黏人","weight":0.8}]`,
		CoreFear:        "怕被忽视",
		WorldDict:       `{"race":"深海鲸鱼","weakness":"缺水","traits":["尾巴会晃"]}`,
		AbsoluteAnchors: `["绝不提分手","绝不拿沉默当惩罚"]`,
	}
}

func p114bViewOBlock(t *testing.T, view string) string {
	t.Helper()
	const marker = "## 快照 O 段实际下发\n\n"
	i := strings.Index(view, marker)
	if i < 0 {
		t.Fatalf("视图缺少 O 段标题：%q", view)
	}
	return strings.TrimSpace(view[i+len(marker):])
}

// M3：生产文本必须逐字保持旧行序；换序/漏行都在这里红。
func TestP114bOriginIdentityTextKeepsLiteralOrder(t *testing.T) {
	got := originIdentityText(p114bViewOrigin())
	want := "她是深海鲸鱼 鲸鱼娘，弱点是缺水。\n" +
		"性格：嘴硬心软、惜力、最近更黏人。\n" +
		"生理与社会特征：尾巴会晃。\n" +
		"绝对底线：绝不提分手；绝不拿沉默当惩罚。\n" +
		"她心里有个没说出口的害怕：怕被忽视。"
	if got != want {
		t.Fatalf("生产身份文本变了：\n got=%q\nwant=%q", got, want)
	}
}

// M1：视图过滤 core_fear；system 侧仍保留。
func TestP114bReadOnlyViewHidesCoreFearOnly(t *testing.T) {
	origin := p114bViewOrigin()
	view := originReadOnlyView(origin)
	if !strings.HasPrefix(view, "## 她实际读到的\n\n") {
		t.Fatalf("视图没有以标题起头：%q", view)
	}
	if strings.Contains(view, "```") {
		t.Fatalf("身份正文被关进代码块：%q", view)
	}
	if strings.Contains(view, "怕被忽视") || strings.Contains(view, "没说出口的害怕") {
		t.Fatalf("视图泄漏 core_fear：%q", view)
	}
	if !strings.Contains(originIdentityText(origin), "怕被忽视") {
		t.Fatal("system 侧 core_fear 被误删")
	}
	if !strings.Contains(view, "绝对底线：绝不提分手；绝不拿沉默当惩罚。") {
		t.Fatalf("视图漏了可见字段：%q", view)
	}
}

// M2：O 段必须走生产截断；写死或绕开 truncateAtSentence 都会在第二组夹具红。
func TestP114bReadOnlyViewOUsesProductionTruncation(t *testing.T) {
	cases := []struct {
		name   string
		origin store.AgentOrigin
		wantO  string
	}{
		{
			name:   "full_line_under_slack",
			origin: p114bViewOrigin(),
			wantO:  "O:深海鲸鱼·缺水 鲸鱼娘（嘴硬心软、惜力、最近更黏人），底线：绝不提分手、绝不拿沉默当惩罚。",
		},
		{
			name: "sentence_cut_inside_base",
			origin: store.AgentOrigin{
				BaseTags:        `{"base":"鲸鱼娘。很懒很懒很懒很懒很懒很懒很懒很懒很懒很懒","traits":["嘴硬"]}`,
				EvolvedTraits:   "[]",
				WorldDict:       `{"race":"深海鲸鱼"}`,
				AbsoluteAnchors: `["绝不提分手"]`,
			},
			wantO: "O:深海鲸鱼 鲸鱼娘。",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			view := originReadOnlyView(c.origin)
			if got := p114bViewOBlock(t, view); got != c.wantO {
				t.Fatalf("O 段不是生产那串：\n got=%q\nwant=%q", got, c.wantO)
			}
		})
	}
}

func TestP114cPersonaCommandDefaultsToRefinedView(t *testing.T) {
	h, db, userID := newIdentityHandler(t, &identityAgentStub{})
	const raw = "用户原文独有串：她是一只怕打雷的鲸鱼娘。"
	setPersonaFixture(h, raw)
	if err := db.SaveAgentOrigin(7, userID, p114bViewOrigin(), "test"); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("无参 /人设 没有出站")
	}
	body := texts[len(texts)-1]
	for _, needle := range []string{
		"她实际读到的",
		"快照 O 段实际下发",
		"O:深海鲸鱼·缺水 鲸鱼娘（嘴硬心软、惜力、最近更黏人），底线：绝不提分手、绝不拿沉默当惩罚。",
	} {
		if !strings.Contains(body, needle) {
			t.Fatalf("出站缺 %q：\n%s", needle, body)
		}
	}
	if strings.Contains(body, raw) || strings.Contains(body, "当前账号性格：") {
		t.Fatalf("无参 /人设 仍回显原文：\n%s", body)
	}
	if strings.Contains(body, "怕被忽视") {
		t.Fatalf("出站视图泄漏 core_fear：\n%s", body)
	}
}

func TestP114cPersonaCommandRawFlagShowsOriginal(t *testing.T) {
	h, db, userID := newIdentityHandler(t, &identityAgentStub{})
	const raw = "用户原文独有串：她是一只怕打雷的鲸鱼娘。"
	setPersonaFixture(h, raw)
	if err := db.SaveAgentOrigin(7, userID, p114bViewOrigin(), "test"); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 原文"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("/人设 原文 没有出站")
	}
	body := texts[len(texts)-1]
	if !strings.Contains(body, raw) || !strings.Contains(body, "当前账号性格：") {
		t.Fatalf("/人设 原文 没回显原文：\n%s", body)
	}
	if strings.Contains(body, "她实际读到的") || strings.Contains(body, "快照 O 段实际下发") {
		t.Fatalf("/人设 原文 不应带视图：\n%s", body)
	}
	if got := personaFixtureValue(h); got != raw {
		t.Fatalf("/人设 原文 误写 persona：%q", got)
	}
}

func TestP114cPersonaCommandNoOriginFallsBackToRaw(t *testing.T) {
	h, _, _ := newIdentityHandler(t, &identityAgentStub{})
	const raw = "只有原文"
	setPersonaFixture(h, raw)
	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("无 origin 时没有出站")
	}
	body := texts[len(texts)-1]
	if !strings.Contains(body, "尚未提炼成，以下是您写的原文：") || !strings.Contains(body, raw) {
		t.Fatalf("无 origin 兜底缺原文/说明：%q", body)
	}
	if strings.Contains(body, "她实际读到的") || strings.Contains(body, "快照 O 段实际下发") {
		t.Fatalf("无 origin 时追加了空视图：%q", body)
	}
}

// P1-44：/人设 后面跟只读意图词时必须回到只读视图，不能落库。
// 反向对照放在同一根针里：真正的描述仍必须写入。
func TestP144PersonaReadOnlyIntentDoesNotSave(t *testing.T) {
	h, db, userID := newIdentityHandler(t, &identityAgentStub{})
	raw := "她是一条怕打雷的白鲸，说话很短，但会记住约定。"
	originRowFor(t, db, 7, userID, raw)
	setPersonaFixture(h, raw)

	var saved []string
	h.savePersona = func(text string) error {
		saved = append(saved, text)
		return nil
	}
	client, probe := newOutboundClient(t)

	origin, ok, err := db.GetAgentOrigin(7, userID)
	if err != nil || !ok {
		t.Fatalf("取 origin: ok=%v err=%v", ok, err)
	}
	wantView := MarkdownToPlainText(sanitizeUserReply(originReadOnlyView(origin)))
	if wantView == "" {
		t.Fatal("测试夹具的只读视图为空，针不可用")
	}

	for _, word := range []string{"查看", "看看", "详情", "现状", "列表", "看下", "show", "view", "list", "info", "help"} {
		h.HandleMessage(context.Background(), client, plainUserMessage("/人设 "+word))
		if len(saved) != 0 {
			t.Fatalf("/人设 %s 调了 savePersona，保存值=%q", word, saved)
		}
		texts := strings.Join(probe.snapshot(), "\n")
		if !strings.Contains(texts, wantView) {
			t.Fatalf("/人设 %s 没回只读视图，出站=%q", word, texts)
		}
	}

	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 温柔一点"))
	if len(saved) != 1 || saved[0] != "温柔一点" {
		t.Fatalf("反向对照：/人设 温柔一点 必须写入，实际=%q", saved)
	}
}

// P1-44 同族：/目录 跟只读词时看当前目录，不改 cwd、不重置会话。
func TestP144CwdReadOnlyIntentKeepsCurrentDir(t *testing.T) {
	ag := &fakeAgent{infoName: "dir-agent"}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/目录 查看"))

	texts := strings.Join(probe.snapshot(), "\n")
	if !strings.Contains(texts, "工作目录：请在助手配置中查看") || !strings.Contains(texts, "助手：dir-agent") {
		t.Fatalf("/目录 查看 没回当前目录视图，出站=%q", texts)
	}
	if ag.lastCwd != "" {
		t.Fatalf("/目录 查看 改了 cwd: %q", ag.lastCwd)
	}
	if len(ag.resetConversationIDs) != 0 {
		t.Fatalf("/目录 查看 重置了会话: %v", ag.resetConversationIDs)
	}
}

// P1-42c：真实 /人设 入口的只读视图是自然语言正文，不得再关进代码块。
func TestP142cPersonaViewProseOutsideFence(t *testing.T) {
	h, db, userID := newIdentityHandler(t, &identityAgentStub{})
	if err := db.SaveAgentOrigin(7, userID, p114bViewOrigin(), "test"); err != nil {
		t.Fatal(err)
	}
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/人设"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("/人设 没有出站")
	}
	body := texts[len(texts)-1]
	if strings.Contains(body, "```") {
		t.Fatalf("/人设 视图仍含围栏：\n%s", body)
	}
	if !strings.HasPrefix(body, "## 她实际读到的\n\n") {
		t.Fatalf("/人设 视图没有以标题起头：\n%s", body)
	}
	want := "## 她实际读到的\n\n" +
		"她是深海鲸鱼 鲸鱼娘，弱点是缺水。\n" +
		"性格：嘴硬心软、惜力、最近更黏人。\n" +
		"生理与社会特征：尾巴会晃。\n" +
		"绝对底线：绝不提分手；绝不拿沉默当惩罚。\n\n" +
		"## 快照 O 段实际下发\n\n" +
		"O:深海鲸鱼·缺水 鲸鱼娘（嘴硬心软、惜力、最近更黏人），底线：绝不提分手、绝不拿沉默当惩罚。"
	if body != want {
		t.Fatalf("/人设 视图字节不符:\n got=%q\nwant=%q", body, want)
	}
}
