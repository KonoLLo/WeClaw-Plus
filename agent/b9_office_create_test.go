package agent

// B9（P1-65 办公新建能力）在 agent 层的两根针：
//   · 挂了 office 的实例，实发请求的 tools[] 里必须有 office_create（注册面）；
//   · 模型真的调用它时，分派必须落到 OfficeCreate、计入 ToolExecutionReport，
//     并把产出登记进 TakeOfficeArtifacts（同一条出站通道），且回填给模型的
//     工具结果里不得出现服务器绝对路径。
// 摘掉 officeTools 里的 office_create 条目 ⇒ 第一根红；摘掉 http_agent.go 的
// office_create 分派分支 ⇒ 第二根红。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type b9OfficeStub struct {
	mu        sync.Mutex
	specs     []OfficeCreateSpec
	markerDir string
	failWith  string
}

func (s *b9OfficeStub) OfficeInspect(_ context.Context, path string) (string, error) {
	return `{"type": "excel"}`, nil
}

func (s *b9OfficeStub) OfficeApplyEdits(_ context.Context, path, output string, edits []map[string]any) (string, error) {
	return "已修改", nil
}

func (s *b9OfficeStub) OfficeCreate(_ context.Context, spec OfficeCreateSpec) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.specs = append(s.specs, spec)
	if s.failWith != "" {
		return "", &b9Error{message: s.failWith}
	}
	return "[[office-file:" + s.markerDir + "/" + spec.Filename + "]]", nil
}

func (s *b9OfficeStub) calls() []OfficeCreateSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]OfficeCreateSpec(nil), s.specs...)
}

type b9Error struct{ message string }

func (e *b9Error) Error() string { return e.message }

// b9ToolScript 起一个假 OpenAI 兼容服务：第 1 轮返 tool_call，第 2 轮返正文，
// 并把每一轮实发的请求体原样记下来。
func b9ToolScript(t *testing.T, toolName, arguments string) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "application/json")
		if len(bodies) == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"` +
				toolName + `","arguments":` + strconv.Quote(arguments) + `}}]},"finish_reason":"tool_calls"}],"usage":{}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"表格做好了，发你了。"},"finish_reason":"stop"}],"usage":{}}`))
	}))
	t.Cleanup(server.Close)
	return server, &bodies
}

func b9ToolNames(body map[string]any) []string {
	var names []string
	tools, _ := body["tools"].([]any)
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		fn, _ := tool["function"].(map[string]any)
		if name, _ := fn["name"].(string); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func b9ToolMessageContents(body map[string]any) string {
	messages, _ := body["messages"].([]any)
	var out strings.Builder
	for _, item := range messages {
		message, _ := item.(map[string]any)
		if role, _ := message["role"].(string); role == "tool" {
			content, _ := message["content"].(string)
			out.WriteString(content)
			out.WriteString("\n")
		}
	}
	return out.String()
}

// B9 ①：office_create 必须出现在实发工具列表里（不注册＝模型永远只能反问）。
func TestB9OfficeCreateIsAdvertisedToModel(t *testing.T) {
	stub := &b9OfficeStub{markerDir: "/srv/files"}
	server, bodies := b9ToolScript(t, "office_create", `{"kind":"xlsx","filename":"记账表.xlsx","headers":["日期","项目","金额"],"rows":[["2026-12-09","地铁",12.0]]}`)
	ag := NewHTTPAgent(HTTPAgentConfig{
		Model: "test", SystemPrompt: "人设", Endpoint: server.URL,
		MaxInputTokens: 5000, HistoryBudgetTokens: 1000, Office: stub,
	})

	if _, err := ag.Chat(context.Background(), "u1", "帮我做一张记账表发我"); err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	if len(*bodies) == 0 {
		t.Fatal("没有捕获到实发请求")
	}
	names := b9ToolNames((*bodies)[0])
	found := false
	for _, name := range names {
		if name == "office_create" {
			found = true
		}
	}
	if !found {
		t.Fatalf("实发 tools[] = %v, want 含 office_create", names)
	}
}

// B9 ②：模型调用 office_create ⇒ 落到 OfficeCreate、Executed 计 1、产出登记为待发附件。
func TestB9OfficeCreateDispatchRecordsArtifact(t *testing.T) {
	stub := &b9OfficeStub{markerDir: "/srv/accounts/account-9/files"}
	server, bodies := b9ToolScript(t, "office_create", `{"kind":"xlsx","filename":"记账表.xlsx","title":"12月记账","headers":["日期","项目","金额"],"rows":[["2026-12-09","地铁",12.0],["2026-12-09","午饭",23.5]]}`)
	ag := NewHTTPAgent(HTTPAgentConfig{
		Model: "test", SystemPrompt: "人设", Endpoint: server.URL,
		MaxInputTokens: 5000, HistoryBudgetTokens: 1000, Office: stub,
	})

	reply, err := ag.Chat(context.Background(), "u1", "帮我做一张记账表发我")
	if err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	if reply != "表格做好了，发你了。" {
		t.Fatalf("最终回复 = %q", reply)
	}
	specs := stub.calls()
	if len(specs) != 1 {
		t.Fatalf("OfficeCreate 调用次数 = %d, want 恰 1", len(specs))
	}
	if specs[0].Kind != "xlsx" || specs[0].Filename != "记账表.xlsx" || len(specs[0].Headers) != 3 || len(specs[0].Rows) != 2 {
		t.Fatalf("透传的参数被改动： %+v", specs[0])
	}
	report, _ := ag.TakeToolReport("u1")
	if got := report.ForTool("office_create").Executed; got != 1 {
		t.Fatalf("office_create Executed = %d, want 1", got)
	}
	if got := report.ForTool("office_create").Failed; got != 0 {
		t.Fatalf("office_create Failed = %d, want 0", got)
	}
	paths := ag.TakeOfficeArtifacts("u1")
	if len(paths) != 1 || paths[0] != "/srv/accounts/account-9/files/记账表.xlsx" {
		t.Fatalf("待出站附件 = %v, want 侧车产出的那一个路径", paths)
	}
	if len(*bodies) < 2 {
		t.Fatalf("工具轮应有第 2 次实发，实得 %d 次", len(*bodies))
	}
	toolOutput := b9ToolMessageContents((*bodies)[1])
	if !strings.Contains(toolOutput, "文件已生成：记账表.xlsx") {
		t.Fatalf("回填给模型的短回执不对：\n%s", toolOutput)
	}
	if strings.Contains(toolOutput, "/srv/accounts") {
		t.Fatalf("服务器绝对路径被回灌给模型（她会复述出来）：\n%s", toolOutput)
	}
}

// B9 ②b：新建失败必须计入 Failed，而不是假装执行过（计数型验收的正反两侧）。
func TestB9OfficeCreateFailureCountsAsFailed(t *testing.T) {
	stub := &b9OfficeStub{failWith: "同名文件已存在，请换一个文件名"}
	server, _ := b9ToolScript(t, "office_create", `{"kind":"docx","filename":"周报.docx","title":"周报","paragraphs":["本周完成 B7"]}`)
	ag := NewHTTPAgent(HTTPAgentConfig{
		Model: "test", SystemPrompt: "人设", Endpoint: server.URL,
		MaxInputTokens: 5000, HistoryBudgetTokens: 1000, Office: stub,
	})

	if _, err := ag.Chat(context.Background(), "u1", "写一份周报发我"); err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	report, _ := ag.TakeToolReport("u1")
	if got := report.ForTool("office_create").Executed; got != 0 {
		t.Fatalf("失败的新建仍被记为 Executed=%d", got)
	}
	if got := report.ForTool("office_create").Failed; got != 1 {
		t.Fatalf("office_create Failed = %d, want 1", got)
	}
	if paths := ag.TakeOfficeArtifacts("u1"); len(paths) != 0 {
		t.Fatalf("失败的新建不该登记附件：%v", paths)
	}
}
