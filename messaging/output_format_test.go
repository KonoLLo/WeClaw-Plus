package messaging

import (
	"context"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
)

func TestFormatCommandOutputLiteralShape(t *testing.T) {
	got := formatCommandOutput("测试标题", []string{"/命令一", "/命令二"})
	want := "## 测试标题\n\n```text\n/命令一\n/命令二\n```"
	if got != want {
		t.Fatalf("命令输出版式变了:\n got=%q\nwant=%q", got, want)
	}
	if !strings.Contains(got, "\n```text\n") || !strings.HasSuffix(got, "\n```") {
		t.Fatalf("围栏不是标题后独立代码块: %q", got)
	}
}

func TestModJoinUsesCommandOutputFormatter(t *testing.T) {
	got := modJoin([]string{"可选模型：", "1) a", "2) b"})
	want := "## 可选模型：\n\n```text\n1) a\n2) b\n```"
	if got != want {
		t.Fatalf("modJoin 仍在用旧拼法:\n got=%q\nwant=%q", got, want)
	}
}

// P1-42b：只取证，不改 MarkdownToPlainText。标题与围栏必须原样到达出站正文。
func TestP142bLiteralFencesReachOutbound(t *testing.T) {
	out := formatCommandOutput("出站标题", []string{"/一", "/二"})

	t.Run("markdown_send", func(t *testing.T) {
		client, probe := newOutboundClient(t)
		if err := SendMarkdownReply(context.Background(), client, "user", out, "ctx", "id"); err != nil {
			t.Fatal(err)
		}
		texts := probe.snapshot()
		if len(texts) == 0 {
			t.Fatal("markdown 路径没有出站")
		}
		got := texts[len(texts)-1]
		if got != out {
			t.Fatalf("SendMarkdownReply 后版式变了:\n got=%q\nwant=%q", got, out)
		}
	})

	t.Run("text_send", func(t *testing.T) {
		client, probe := newOutboundClient(t)
		if err := SendTextReply(context.Background(), client, "user", out, "ctx", "id"); err != nil {
			t.Fatal(err)
		}
		texts := probe.snapshot()
		if len(texts) == 0 {
			t.Fatal("text 路径没有出站")
		}
		got := texts[len(texts)-1]
		for _, want := range []string{"## 出站标题", "```text", "/一", "/二", "```"} {
			if !strings.Contains(got, want) {
				t.Fatalf("SendTextReply 丢了字面量 %q:\n%s", want, got)
			}
		}
	})
}

type p142ModelAgent struct {
	*fakeAgent
	models  []string
	current string
}

func (f *p142ModelAgent) Models() []string           { return f.models }
func (f *p142ModelAgent) CurrentModel() string       { return f.current }
func (f *p142ModelAgent) SetModel(name string) error { f.current = name; return nil }
func (f *p142ModelAgent) ProbeModels(context.Context) []agent.ModelProbe {
	return nil
}

func TestP142ModelOutputUsesLiteralFormat(t *testing.T) {
	ag := &p142ModelAgent{
		fakeAgent: &fakeAgent{infoName: "model-agent"},
		models:    []string{"a", "b"},
		current:   "a",
	}
	h := newAgentErrorHandler(t, ag)
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/模型"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("/模型 没有出站")
	}
	got := texts[len(texts)-1]
	want := "## 可选模型：\n\n```text\n1) a  ←当前\n2) b\n用 /模型 <编号> 切换，/模型 test 检测哪些现在能用\n```"
	if got != want {
		t.Fatalf("/模型 版式不是标题+代码块:\n got=%q\nwant=%q", got, want)
	}
}

func TestP142AgentListUsesLiteralFormat(t *testing.T) {
	h := newAgentErrorHandler(t, &fakeAgent{infoName: "assistant-a"})
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/助手"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("/助手 没有出站")
	}
	got := texts[len(texts)-1]
	if !strings.HasPrefix(got, "## 可用助手：\n\n```text\n") {
		t.Fatalf("/助手 缺标题+围栏: %q", got)
	}
	for _, want := range []string{"default（当前）", "用法：/agent <名称> 切换；@名称 消息 定向发送", "\n```"} {
		if !strings.Contains(got, want) {
			t.Fatalf("/助手 丢字面量 %q: %q", want, got)
		}
	}
}

type p141SearchStub struct{ answer string }

func (s *p141SearchStub) Name() string { return "搜索桩" }
func (s *p141SearchStub) Search(context.Context, string) (string, []agent.SearchResult, error) {
	return s.answer, nil, nil
}

func TestP141SearchProseOutsideFence(t *testing.T) {
	h := newAgentErrorHandler(t, &fakeAgent{chatReply: ""})
	h.SetWebSearch(&p141SearchStub{answer: "搜索答案正文"})
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/搜索 测试词"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("/搜索 没有出站")
	}
	got := texts[len(texts)-1]
	if strings.Contains(got, "```") {
		t.Fatalf("搜索正文被关进代码块: %q", got)
	}
	if !strings.HasPrefix(got, "## 查询：测试词\n\n") {
		t.Fatalf("/搜索 标题形状不对: %q", got)
	}
	if !strings.Contains(got, "搜索答案正文") || !strings.Contains(got, "搜索桩 · ") {
		t.Fatalf("/搜索 丢了正文或元信息: %q", got)
	}
}

func TestP141WebProseOutsideFence(t *testing.T) {
	old := fetchWebPage
	fetchWebPage = func(_ context.Context, rawURL string) (*webPage, error) {
		return &webPage{URL: rawURL, Title: "测试页面", Body: strings.Repeat("网页正文", 30)}, nil
	}
	defer func() { fetchWebPage = old }()

	h := newAgentErrorHandler(t, &fakeAgent{chatReply: "阅读摘要正文"})
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/阅读 http://example.com/page"))

	texts := probe.snapshot()
	if len(texts) == 0 {
		t.Fatal("/阅读 没有出站")
	}
	got := texts[len(texts)-1]
	if strings.Contains(got, "```") {
		t.Fatalf("阅读摘要被关进代码块: %q", got)
	}
	if !strings.HasPrefix(got, "## 《测试页面》\n\n") {
		t.Fatalf("/阅读 标题形状不对: %q", got)
	}
	if !strings.Contains(got, "阅读摘要正文") {
		t.Fatalf("/阅读 丢了摘要正文: %q", got)
	}
}

func TestP142WebNoTitleKeepsSummaryOutOfTitle(t *testing.T) {
	got := buildWebPageReply(&webPage{Title: ""}, "第一行摘要\n第二行摘要")
	if strings.HasPrefix(got, "## 第一行摘要") {
		t.Fatalf("无标题页面把首句摘要当成了标题: %q", got)
	}
	if !strings.HasPrefix(got, "## 网页摘要\n\n") || !strings.Contains(got, "第一行摘要") || !strings.Contains(got, "第二行摘要") {
		t.Fatalf("无标题页面未保留摘要正文: %q", got)
	}
	if strings.Contains(got, "```") {
		t.Fatalf("无标题页面摘要进了代码块: %q", got)
	}
}
