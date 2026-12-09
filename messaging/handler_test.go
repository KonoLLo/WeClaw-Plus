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
	names, msg := h.parseCommand("/gemini explain this code")
	if len(names) != 1 || names[0] != "gemini" {
		t.Errorf("expected [gemini], got %v", names)
	}
	if msg != "explain this code" {
		t.Errorf("expected 'explain this code', got %q", msg)
	}
}

func TestParseCommand_AtPrefix(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("@gemini explain this code")
	if len(names) != 1 || names[0] != "gemini" {
		t.Errorf("expected [gemini], got %v", names)
	}
	if msg != "explain this code" {
		t.Errorf("expected 'explain this code', got %q", msg)
	}
}

func TestParseCommand_MultiAgent(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("@gm @glm hello")
	if len(names) != 2 || names[0] != "gemini" || names[1] != "zhipu" {
		t.Errorf("expected [gemini zhipu], got %v", names)
	}
	if msg != "hello" {
		t.Errorf("expected 'hello', got %q", msg)
	}
}

func TestParseCommand_MultiAgentDedup(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("@gm @gm hello")
	if len(names) != 1 || names[0] != "gemini" {
		t.Errorf("expected [gemini] (deduped), got %v", names)
	}
	if msg != "hello" {
		t.Errorf("expected 'hello', got %q", msg)
	}
}

func TestParseCommand_SwitchOnly(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("/gemini")
	if len(names) != 1 || names[0] != "gemini" {
		t.Errorf("expected [gemini], got %v", names)
	}
	if msg != "" {
		t.Errorf("expected empty message, got %q", msg)
	}
}

func TestParseCommand_Alias(t *testing.T) {
	h := newTestHandler()
	names, msg := h.parseCommand("/gm write a function")
	if len(names) != 1 || names[0] != "gemini" {
		t.Errorf("expected [gemini] from /gm alias, got %v", names)
	}
	if msg != "write a function" {
		t.Errorf("expected 'write a function', got %q", msg)
	}
}

func TestParseCommand_BuiltinProviderAliases(t *testing.T) {
	h := newTestHandler()
	cases := map[string]string{
		"/gm 你好":  "gemini",
		"/glm 你好": "zhipu",
		"/ds 你好":  "deepseek",
		"@gm 你好":  "gemini",
		"@cs 你好":  "custom",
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
	h.customAliases = map[string]string{"ai": "gemini", "g": "gemini"}
	names, msg := h.parseCommand("/ai hello")
	if len(names) != 1 || names[0] != "gemini" {
		t.Errorf("expected [gemini] from custom alias, got %v", names)
	}
	if msg != "hello" {
		t.Errorf("expected 'hello', got %q", msg)
	}
}

func TestResolveAlias(t *testing.T) {
	h := newTestHandler()
	tests := map[string]string{
		"gm":   "gemini",
		"glm":  "zhipu",
		"ds":   "deepseek",
		"kimi": "moonshot",
		"qw":   "qwen",
		"sf":   "siliconflow",
		"gpt":  "openai",
		"cc":   "anthropic",
		"cs":   "custom",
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

func TestHelpRegistryHidesDisabledFeatures(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{})
	text := h.buildAccountHelp("all")
	if text == "" {
		t.Fatal("help text is empty")
	}
	for _, hidden := range []string{"/vibe", "/img", "/vid", "/acct", "/file", "/job", "/diag"} {
		if strings.Contains(text, hidden) {
			t.Errorf("disabled feature/admin command should be hidden: %s", hidden)
		}
	}
	for _, shown := range []string{"/new", "/stat", "/mem", "/note", "/forget", "/mod", "/web", "/read", "/say", "/rem", "/send", "/resend", "/rev", "/src"} {
		if !strings.Contains(text, shown) {
			t.Errorf("ordinary help should mention %s", shown)
		}
	}
	if strings.Contains(text, "未开启") {
		t.Error("disabled commands should be hidden, not marked as disabled")
	}
	if !strings.Contains(text, "## 主命令") || !strings.Contains(text, "```text") {
		t.Error("help should use section headings with fenced command blocks")
	}
}

func TestHelpRegistryShowsEnabledFeatures(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{Image: true, Video: true, Vibe: true})
	text := h.buildAccountHelp("all")
	for _, shown := range []string{"/vibe", "/img", "/vid"} {
		if !strings.Contains(text, shown) {
			t.Errorf("enabled feature command should be shown: %s", shown)
		}
	}
	for _, hidden := range []string{"/acct", "/file", "/job", "/diag"} {
		if strings.Contains(text, hidden) {
			t.Errorf("admin command should stay hidden for ordinary accounts: %s", hidden)
		}
	}
}

func TestHelpRegistryAdminSeesAll(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{Admin: true})
	text := h.buildAccountHelp("all")
	for _, shown := range []string{"/vibe", "/img", "/vid", "/acct", "/file", "/job", "/disk", "/relation", "/diag"} {
		if !strings.Contains(text, shown) {
			t.Errorf("admin help should mention %s", shown)
		}
	}
}

func TestHelpRegistryChineseFiltersPolicy(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{})
	text := h.buildAccountHelp("cn")
	for _, hidden := range []string{"/项目", "/画图", "/视频", "/账号", "/文件", "/诊断"} {
		if strings.Contains(text, hidden) {
			t.Errorf("disabled feature/admin command should be hidden in Chinese help: %s", hidden)
		}
	}
	for _, shown := range []string{"/新会话", "/状态", "/记住", "/记忆", "/忘记", "/模型", "/语音", "/发我", "/发图", "/复盘", "/搜索源"} {
		if !strings.Contains(text, shown) {
			t.Errorf("Chinese help should mention %s", shown)
		}
	}
	if !strings.Contains(text, "## 主命令") || !strings.Contains(text, "```text") {
		t.Error("Chinese help should use section headings with fenced command blocks")
	}
}

func TestHelpRegistryFormatsSectionsAsHeadingsAndCodeBlocks(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{Admin: true, Image: true, Video: true, Vibe: true})
	text := h.buildAccountHelp("all")
	if !strings.HasPrefix(text, "## WeClaw·Plus 完整命令") {
		t.Fatalf("help should start with a level-2 title, got:\n%s", text)
	}
	for _, want := range []string{"## 帮助", "## 主命令", "## 更多", "## 管理员"} {
		if !strings.Contains(text, want) {
			t.Errorf("help should contain section heading %q", want)
		}
	}
	if strings.Count(text, "```text") != 4 || strings.Count(text, "```") != 8 {
		t.Errorf("each help section should be its own fenced block, got %d opening / %d total fences", strings.Count(text, "```text"), strings.Count(text, "```"))
	}
}

func TestHelpRegistryEnglishEntryUsesEnglishDescriptions(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountPolicy(AccountPolicy{Admin: true})
	text := h.buildAccountHelp("all")
	for _, en := range []string{"show this menu", "start a new conversation", "show her current state", "background and scheduled tasks", "technical status and context budget"} {
		if !strings.Contains(text, en) {
			t.Errorf("English help entry should use English description: %s", en)
		}
	}
	for _, token := range []string{"/help", "/new", "/stat", "/job", "/diag"} {
		if !strings.Contains(text, token) {
			t.Errorf("English help entry should keep command token %s", token)
		}
	}
	for _, banned := range []string{"查看命令菜单", "开始新会话", "查看角色当前状态", "后台任务与定时任务", "技术状态与上下文预算"} {
		if strings.Contains(text, banned) {
			t.Errorf("English help entry should not contain Chinese description: %s", banned)
		}
	}

	cn := h.buildAccountHelp("cn")
	if !strings.Contains(cn, "查看命令菜单") {
		t.Errorf("Chinese help should keep Chinese descriptions")
	}
	if strings.Contains(cn, "show this menu") {
		t.Errorf("Chinese help should not use English descriptions")
	}
}

func TestUnknownSlashCommandDetection(t *testing.T) {
	h := newTestHandler()
	h.agents["claude"] = &fakeAgent{}
	if !h.shouldRejectUnknownSlash("/nope", nil) {
		t.Error("unknown slash without an agent token should be rejected")
	}
	if !h.shouldRejectUnknownSlash("/nope hi", []string{"nope"}) {
		t.Error("unknown slash agent token should be rejected")
	}
	if h.shouldRejectUnknownSlash("/claude hi", []string{"claude"}) {
		t.Error("known agent route must not be rejected")
	}
	if h.shouldRejectUnknownSlash("hello", nil) {
		t.Error("plain chat must not be treated as an unknown command")
	}
	h.defaultName = "hermes"
	if h.shouldRejectUnknownSlash("/nope", nil) {
		t.Error("Hermes native slash commands must pass through")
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
