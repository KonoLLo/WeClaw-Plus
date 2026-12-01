package messaging

import (
	"context"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

func TestBatchNeedsSequentialForFeatureRequests(t *testing.T) {
	h := NewHandler(nil, nil)
	for _, text := range []string{"/提醒 一分钟后 喝水", "/图 一只猫", "/视频 生成一段视频", "/搜 今天的新闻"} {
		msg := ilink.WeixinMessage{ItemList: []ilink.MessageItem{{Type: ilink.ItemTypeText, TextItem: &ilink.TextItem{Text: text}}}}
		if !h.batchNeedsSequential([]ilink.WeixinMessage{msg}) {
			t.Fatalf("feature request should not be merged: %q", text)
		}
	}
	msg := ilink.WeixinMessage{ItemList: []ilink.MessageItem{{Type: ilink.ItemTypeText, TextItem: &ilink.TextItem{Text: "你好"}}}}
	if h.batchNeedsSequential([]ilink.WeixinMessage{msg}) {
		t.Fatal("ordinary chat should still be mergeable")
	}
}

type fakeAgent struct {
	resetConversationIDs []string
	lastCwd              string
	infoName             string
	chatReply            string
	chatErr              error
	lastPrompt           string
	toolReport           agent.ToolExecutionReport
}

func (f *fakeAgent) Chat(_ context.Context, _ string, prompt string) (string, error) {
	f.lastPrompt = prompt
	return f.chatReply, f.chatErr
}

func (f *fakeAgent) TakeToolReport(string) (agent.ToolExecutionReport, bool) {
	return f.toolReport, true
}

func (f *fakeAgent) ResetSession(_ context.Context, conversationID string) (string, error) {
	f.resetConversationIDs = append(f.resetConversationIDs, conversationID)
	return "reset-session", nil
}

func (f *fakeAgent) Info() agent.AgentInfo {
	name := f.infoName
	if name == "" {
		name = "fake"
	}
	return agent.AgentInfo{Name: name}
}

func (f *fakeAgent) SetCwd(cwd string) {
	f.lastCwd = cwd
}

func newTestHandler() *Handler {
	return &Handler{agents: make(map[string]agent.Agent)}
}

func TestParseCommand_NoPrefix(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("hello world")
	if len(names) != 0 {
		t.Errorf("expected nil names, got %v", names)
	}
	if msg != "hello world" {
		t.Errorf("expected full text, got %q", msg)
	}
}

func TestParseCommand_SlashWithAgent(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("/claude explain this code")
	if len(names) != 1 || names[0] != "claude" {
		t.Errorf("expected [claude], got %v", names)
	}
	if msg != "explain this code" {
		t.Errorf("expected 'explain this code', got %q", msg)
	}
}

func TestParseCommand_AtPrefix(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("@claude explain this code")
	if len(names) != 1 || names[0] != "claude" {
		t.Errorf("expected [claude], got %v", names)
	}
	if msg != "explain this code" {
		t.Errorf("expected 'explain this code', got %q", msg)
	}
}

func TestParseCommand_MultiAgent(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("@cc @cx hello")
	if len(names) != 2 || names[0] != "claude" || names[1] != "codex" {
		t.Errorf("expected [claude codex], got %v", names)
	}
	if msg != "hello" {
		t.Errorf("expected 'hello', got %q", msg)
	}
}

func TestParseCommand_MultiAgentDedup(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("@cc @cc hello")
	if len(names) != 1 || names[0] != "claude" {
		t.Errorf("expected [claude] (deduped), got %v", names)
	}
	if msg != "hello" {
		t.Errorf("expected 'hello', got %q", msg)
	}
}

func TestParseCommand_SwitchOnly(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("/claude")
	if len(names) != 1 || names[0] != "claude" {
		t.Errorf("expected [claude], got %v", names)
	}
	if msg != "" {
		t.Errorf("expected empty message, got %q", msg)
	}
}

func TestParseCommand_Alias(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("/cc write a function")
	if len(names) != 1 || names[0] != "claude" {
		t.Errorf("expected [claude] from /cc alias, got %v", names)
	}
	if msg != "write a function" {
		t.Errorf("expected 'write a function', got %q", msg)
	}
}

func TestParseCommand_BuiltinProviderAliases(t *testing.T) {
	h := newTestHandler()
	cases := map[string]string{
		"/gm 你好":  "gemini",
		"/glm 你好": "glm",
		"@gm 你好":  "gemini",
		"@cc 你好":  "claude",
	}
	for input, want := range cases {
		names, msg := h.parseCommand(input)
		if len(names) != 1 || names[0] != want || msg != "你好" {
			t.Errorf("parseCommand(%q) = (%v,%q), want ([%s],你好)", input, names, msg, want)
		}
	}
	if names, msg := h.parseCommand("/gm"); len(names) != 1 || names[0] != "gemini" || msg != "" {
		t.Errorf("/gm should switch to gemini, got (%v,%q)", names, msg)
	}
}

func TestParseCommand_CustomAlias(t *testing.T) {
	h := newTestHandler()
	h.customAliases = map[string]string{"ai": "claude", "c": "claude"}
	names, msg := h.parseCommand("/ai hello")
	if len(names) != 1 || names[0] != "claude" {
		t.Errorf("expected [claude] from custom alias, got %v", names)
	}
	if msg != "hello" {
		t.Errorf("expected 'hello', got %q", msg)
	}
}

func TestResolveAlias(t *testing.T) {
	h := newTestHandler()
	tests := map[string]string{
		"cc":  "claude",
		"cx":  "codex",
		"oc":  "openclaw",
		"cs":  "cursor",
		"km":  "kimi",
		"gm":  "gemini",
		"ocd": "opencode",
	}
	for alias, want := range tests {
		got := h.resolveAlias(alias)
		if got != want {
			t.Errorf("resolveAlias(%q) = %q, want %q", alias, got, want)
		}
	}
	if got := h.resolveAlias("unknown"); got != "unknown" {
		t.Errorf("resolveAlias(unknown) = %q, want %q", got, "unknown")
	}
	h.customAliases = map[string]string{"cc": "custom-claude"}
	if got := h.resolveAlias("cc"); got != "custom-claude" {
		t.Errorf("resolveAlias(cc) with custom = %q, want custom-claude", got)
	}
}

func TestEmptyAllowlistDeniesMessages(t *testing.T) {
	h := NewHandler(nil, nil)
	called := false
	h.factory = func(context.Context, string) agent.Agent {
		called = true
		return nil
	}
	client := ilink.NewClient(&ilink.Credentials{ILinkBotID: "bot-a"})
	msg := ilink.WeixinMessage{
		MessageType:  ilink.MessageTypeUser,
		MessageState: ilink.MessageStateFinish,
		FromUserID:   "unbound-user",
		ItemList:     []ilink.MessageItem{{Type: ilink.ItemTypeText, TextItem: &ilink.TextItem{Text: "hello"}}},
	}
	h.HandleMessage(context.Background(), client, msg)
	if called {
		t.Fatal("empty allowlist must deny before invoking an agent")
	}
}

func TestDefaultAgentLazyCreationAndRefresh(t *testing.T) {
	h := newTestHandler()
	created := 0
	h.factory = func(context.Context, string) agent.Agent {
		created++
		return &fakeAgent{infoName: "fake"}
	}
	h.SetDefaultName("fake")
	if ag := h.getDefaultAgent(); ag == nil || created != 1 {
		t.Fatalf("first lazy creation ag=%v created=%d", ag, created)
	}
	if ag := h.getDefaultAgent(); ag == nil || created != 1 {
		t.Fatalf("cached agent ag=%v created=%d", ag, created)
	}
	h.RefreshAgents()
	if h.defaultName != "fake" {
		t.Fatalf("refresh cleared default name: %q", h.defaultName)
	}
	if ag := h.getDefaultAgent(); ag == nil || created != 2 {
		t.Fatalf("recreated agent ag=%v created=%d", ag, created)
	}
}

func TestBuildHelpText(t *testing.T) {
	text := buildHelpText()
	if text == "" {
		t.Error("help text is empty")
	}
	for _, cmd := range []string{"/help cn", "/new", "/stop", "/jobs", "/undo", "/kb", "/artifacts", "/status", "/model", "/agent", "/mem", "/cron", "/search", "/read", "/voice", "/export"} {
		if !strings.Contains(text, cmd) {
			t.Errorf("help text should mention %s", cmd)
		}
	}
	for _, hidden := range []string{"/vibe", "/image", "/video", "/accounts", "/cd", "/ws"} {
		if strings.Contains(text, hidden) {
			t.Errorf("default-permission help should hide %s", hidden)
		}
	}
	for _, alias := range []string{"/帮助", "/项目", "/模型", "/图", "/视频", "/账号", "/目录"} {
		if strings.Contains(text, alias) {
			t.Errorf("canonical help should not show Chinese alias %s", alias)
		}
	}
	if !strings.Contains(text, "WeClaw·Plus 常用命令") {
		t.Error("help text should use the customized product name")
	}
	if strings.Contains(strings.ReplaceAll(text, "\n\n", ""), "\n") {
		t.Error("help text must separate every line with a blank line for WeChat")
	}
}

func TestBuildAdvancedHelpText(t *testing.T) {
	text := buildAdvancedHelpText()
	for _, cmd := range []string{"/search", "/read", "/image", "/video", "/voice", "/export", "/kb search", "/artifacts", "/vibe confirm", "/vibe pause", "/vibe switch", "/model test", "/disk quota", "/cd"} {
		if !strings.Contains(text, cmd) {
			t.Errorf("advanced help should mention %s", cmd)
		}
	}
	for _, alias := range []string{"/帮助", "/项目", "/模型", "/图", "/视频", "/账号", "/目录"} {
		if strings.Contains(text, alias) {
			t.Errorf("advanced help should not show Chinese alias %s", alias)
		}
	}
	if strings.Contains(text, "/ws") {
		t.Error("removed workspace command must not appear in advanced help")
	}
	if strings.Contains(strings.ReplaceAll(text, "\n\n", ""), "\n") {
		t.Error("advanced help must separate every line with a blank line for WeChat")
	}
}

func TestBuildChineseHelpText(t *testing.T) {
	text := buildChineseHelpText()
	for _, cmd := range []string{"/帮助", "/新会话", "/状态", "/停止", "/任务", "/撤销", "/助手", "/模型", "/配置", "/性格", "/资料", "/产物", "/项目 confirm", "/项目 pause", "/项目 switch", "/搜索", "/读", "/图", "/视频", "/语音", "/音色", "/导出", "/记忆", "/定时", "/目录"} {
		if !strings.Contains(text, cmd) {
			t.Errorf("Chinese help should mention %s", cmd)
		}
	}
	for _, canonical := range []string{"/status", "/model", "/agent", "/vibe", "/image", "/video", "/kb", "/artifacts"} {
		if strings.Contains(text, canonical) {
			t.Errorf("Chinese help should not show canonical command %s", canonical)
		}
	}
	if strings.Contains(strings.ReplaceAll(text, "\n\n", ""), "\n") {
		t.Error("Chinese help must separate every line with a blank line for WeChat")
	}
}

func TestHandleCwdResetsRunningAgentSession(t *testing.T) {
	tempDir := t.TempDir()
	h := newTestHandler()
	ag := &fakeAgent{}
	h.agents["copilot"] = ag

	reply := h.handleCwd(context.Background(), "wechat-user", "/cd "+tempDir)

	if reply != "工作目录已切换到："+tempDir {
		t.Fatalf("handleCwd() reply = %q, want %q", reply, "工作目录已切换到："+tempDir)
	}
	if ag.lastCwd != tempDir {
		t.Fatalf("agent cwd = %q, want %q", ag.lastCwd, tempDir)
	}
	if len(ag.resetConversationIDs) != 1 || ag.resetConversationIDs[0] != "wechat-user" {
		t.Fatalf("reset conversation IDs = %v, want [wechat-user]", ag.resetConversationIDs)
	}
}

func TestSetDefaultAgentDoesNotClobberNewerDefault(t *testing.T) {
	h := newTestHandler()
	codex := &fakeAgent{infoName: "codex"}
	copilot := &fakeAgent{infoName: "copilot"}

	h.defaultName = "codex"
	h.agents["codex"] = codex

	h.SetDefaultAgent("copilot", copilot)

	if h.defaultName != "codex" {
		t.Fatalf("defaultName = %q, want %q", h.defaultName, "codex")
	}
	if got := h.agents["codex"]; got != codex {
		t.Fatalf("codex agent overwritten: got %#v, want %#v", got, codex)
	}
	if got := h.agents["copilot"]; got != copilot {
		t.Fatalf("copilot agent not registered: got %#v, want %#v", got, copilot)
	}
}
