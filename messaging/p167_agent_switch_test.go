package messaging

// P1-67（整改方案 B11）：切换助手后同一会话的历史不得归零。
//
// 现网取证（2026-12-09）：同一账号同一会话，`[snapshot] ... kept=N fetched=N` 一路
// 8/10/12/14/16/18/20/22，用户 19:13:50 发 `/agent gm` 后，19:23:23 变成 kept=0 fetched=0，
// 而 SQLite 里该会话仍有 26 行 ⇒ 纯内存丢失：默认助手换了实例，而 sessionRestored
// 还留着旧实例的 session id，prepareChatSession 早退，新实例等不到 RestoreHistory。
//
// 形状照抄 P1-17（`/人设`→RefreshAgents 不清标记，见 identity_13b_test.go 的
// TestP117PersonaRefreshKeepsHistoryOnFreshAgent）：命令走全链 HandleMessage，
// 期望值是写死的字面量 3，不调生产函数现算。

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// ---------- 夹具 ----------

// switchAgentStub 是一个"能切模型"的最小 agent：同时实现 agent.Agent、
// agent.HistorySnapshotter 与 mod_command.go 的 modelSwitcher。
type switchAgentStub struct {
	mu        sync.Mutex
	name      string
	model     string
	restored  []int
	modelSets []string
}

func (s *switchAgentStub) Chat(context.Context, string, string) (string, error) { return "嗯", nil }
func (s *switchAgentStub) ResetSession(context.Context, string) (string, error) {
	return "", nil
}
func (s *switchAgentStub) Info() agent.AgentInfo {
	return agent.AgentInfo{Name: s.name, Type: "http", Model: s.CurrentModel()}
}
func (s *switchAgentStub) SetCwd(string) {}

func (s *switchAgentStub) SnapshotHistory(string) []agent.ChatMessage { return nil }

func (s *switchAgentStub) RestoreHistory(_ string, messages []agent.ChatMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restored = append(s.restored, len(messages))
}

func (s *switchAgentStub) restoredLens() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.restored...)
}

// modelSwitcher（messaging/mod_command.go:15）：/模型 走的就是这四个方法。
func (s *switchAgentStub) Models() []string { return []string{"glm-4.6", "glm-4.5-air"} }
func (s *switchAgentStub) CurrentModel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.model == "" {
		return "glm-4.6"
	}
	return s.model
}
func (s *switchAgentStub) SetModel(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.model = name
	s.modelSets = append(s.modelSets, name)
	return nil
}
func (s *switchAgentStub) ProbeModels(context.Context) []agent.ModelProbe { return nil }

func (s *switchAgentStub) setCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.modelSets)
}

// newSwitchHandler 造一个带会话库的 handler（账号 7，与 identity 夹具同口径）。
func newSwitchHandler(t *testing.T, first *switchAgentStub) (*Handler, *store.DB, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	db, err := store.Open(filepath.Join(t.TempDir(), "p167.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := NewHandler(nil, nil)
	h.SetAccountID(7)
	h.SetAllowedUsers([]string{"user"})
	h.usage = db
	h.SetSessionStore(db)
	h.SetDefaultAgent("小美", first)
	return h, db, store.ScopedUserID(7, "user")
}

// seedSession 写 3 条会话历史，返回 session id（字面量条数＝判据里的 ">=3"）。
func seedSession(t *testing.T, db *store.DB, userID string) string {
	t.Helper()
	session, err := db.CreateChatSession(7, userID, "最早的一条")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		if err := db.AppendChatSessionMessage(7, session.ID, "user", fmt.Sprintf("历史消息 %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	return session.ID
}

// ---------- N-P167-01：/agent 现造的新实例必须重灌历史 ----------

func TestP167AgentSwitchRefillsHistoryOnFreshAssistant(t *testing.T) {
	first := &switchAgentStub{name: "小美"}
	h, db, userID := newSwitchHandler(t, first)
	h.factory = func(_ context.Context, name string) agent.Agent {
		return &switchAgentStub{name: name}
	}
	sessionID := seedSession(t, db, userID)

	if got := h.prepareChatSession(userID, first, "最早的一条"); got != sessionID {
		t.Fatalf("夹具会话没接上：%s", got)
	}
	if lens := first.restoredLens(); len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("改前基线读数 = %v, want [3]", lens)
	}
	if got := h.sessionRestoredValue(userID, first); got != sessionID {
		t.Fatalf("夹具没标记已恢复：%q, want %q", got, sessionID)
	}

	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/agent gm"))

	// "gm" 是 agentAliases 里 gemini 的短别名（handler.go:512），与现网 19:13:50 同一条命令。
	waitForSwitchReply(t, probe, "已切换到助手 gemini")
	next := h.getDefaultAgent()
	if next == nil {
		t.Fatal("切助手后没有产出新实例")
	}
	if next == agent.Agent(first) {
		t.Fatal("夹具没换成新实例，测不到失忆")
	}
	if got := h.prepareChatSession(userID, next, "下一条"); got != sessionID {
		t.Fatalf("切换后还在旧会话里：%s, want %s", got, sessionID)
	}
	lens := next.(*switchAgentStub).restoredLens()
	if len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("P1-67：切助手后新实例的历史恢复读数 = %v, want [3]（22→0 即失忆）", lens)
	}
}

// ---------- N-P167-02：切到"早就跑着的"助手（现网形状） ----------

func TestP167SwitchToRegisteredAssistantRefillsHistory(t *testing.T) {
	first := &switchAgentStub{name: "小美"}
	// 现网 account 1 同时挂着多家服务商，`gemini` 是已在 h.agents 里、但没为这个用户
	// 灌过历史的实例：这条针锁的就是"实例没新建、但内存同样为空"的漏项。
	second := &switchAgentStub{name: "gemini"}
	h, db, userID := newSwitchHandler(t, first)
	h.mu.Lock()
	h.agents["gemini"] = agent.Agent(second)
	h.mu.Unlock()

	sessionID := seedSession(t, db, userID)
	if got := h.prepareChatSession(userID, first, "最早的一条"); got != sessionID {
		t.Fatalf("夹具会话没接上：%s", got)
	}

	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/agent gm"))
	waitForSwitchReply(t, probe, "已切换到助手 gemini")

	if h.getDefaultAgent() != agent.Agent(second) {
		t.Fatal("默认助手没换成夹具里的 gemini 实例")
	}
	if lens := second.restoredLens(); len(lens) != 0 {
		t.Fatalf("夹具实例不该自己灌过历史：%v", lens)
	}
	h.prepareChatSession(userID, second, "下一条")
	lens := second.restoredLens()
	if len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("P1-67：切到已注册助手后恢复读数 = %v, want [3]（fetched=0 即失忆）", lens)
	}
}

// ---------- N-P167-03：旧会话的内存不被"顺手清空"，且 /模型 不牵连 ----------

func TestP167ModelSwitchKeepsMemoryAndDoesNotClearMark(t *testing.T) {
	first := &switchAgentStub{name: "小美"}
	h, db, userID := newSwitchHandler(t, first)
	sessionID := seedSession(t, db, userID)

	if got := h.prepareChatSession(userID, first, "最早的一条"); got != sessionID {
		t.Fatalf("夹具会话没接上：%s", got)
	}
	if lens := first.restoredLens(); len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("改前基线读数 = %v, want [3]", lens)
	}

	client, probe := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/模型 2"))
	waitForSwitchReply(t, probe, "已切到 glm-4.5-air")
	if got := first.setCalls(); got != 1 {
		t.Fatalf("/模型 没有落到 SetModel：调用次数 = %d, want 1", got)
	}
	// /模型 只换模型不换实例：标记必须留着（清它＝白读一遍库），内存历史不许塌。
	if got := h.sessionRestoredValue(userID, first); got != sessionID {
		t.Fatalf("/模型 后标记被清：got %q, want %q", got, sessionID)
	}
	h.prepareChatSession(userID, first, "下一条")
	if lens := first.restoredLens(); len(lens) != 1 || lens[0] != 3 {
		t.Fatalf("/模型 后不该重灌：读数 = %v, want [3]", lens)
	}
}

// waitForSwitchReply 等命令回执（HandleMessage 内命令派发是同步的，出站写库
// 与发送落盘可能稍后到，这里只等"回执文本出现"这一个确定条件，不绑赛跑胜者）。
func waitForSwitchReply(t *testing.T, probe *outboundProbe, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		for _, got := range probe.snapshot() {
			if strings.Contains(got, want) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("3s 内没看到出站回执 %q，实到：%q", want, probe.snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
