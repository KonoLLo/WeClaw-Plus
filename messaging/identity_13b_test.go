package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 批 13B 验收针（题面＝接手包 §八；期望值全部字面量，不调生产函数现算）。

// ---------- 夹具 ----------

// identityAgentStub 同时实现 agent.Agent / CleanChatter / HistorySnapshotter，
// 用来把"`/人设` 之后 origin 变了没有"和"上下文塌没塌"两件事放在同一条链上看。
type identityAgentStub struct {
	mu           sync.Mutex
	extractCalls int
	extractFail  bool
	extractReply string
	restored     []int
	provider     func(string) string
}

func (s *identityAgentStub) Chat(context.Context, string, string) (string, error) { return "嗯", nil }
func (s *identityAgentStub) ResetSession(context.Context, string) (string, error) {
	return "", nil
}
func (s *identityAgentStub) Info() agent.AgentInfo { return agent.AgentInfo{} }
func (s *identityAgentStub) SetCwd(string)         {}

func (s *identityAgentStub) ChatClean(context.Context, string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.extractCalls++
	if s.extractFail {
		return "", fmt.Errorf("模型抖动")
	}
	return s.extractReply, nil
}

func (s *identityAgentStub) SnapshotHistory(conversationID string) []agent.ChatMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.restored) == 0 {
		return nil
	}
	return nil
}

func (s *identityAgentStub) RestoreHistory(conversationID string, messages []agent.ChatMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restored = append(s.restored, len(messages))
}

func (s *identityAgentStub) restoredLens() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int, len(s.restored))
	copy(out, s.restored)
	return out
}

func (s *identityAgentStub) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.extractCalls
}

// SetSystemPromptProvider 让夹具接住装配点挂上的唯一身份入口，供行为级预演读取
// "下一条消息实际会拿到的身份段"。
func (s *identityAgentStub) SetSystemPromptProvider(provider func(string) string) {
	s.mu.Lock()
	s.provider = provider
	s.mu.Unlock()
}

func (s *identityAgentStub) identity(conversationID string) string {
	s.mu.Lock()
	provider := s.provider
	s.mu.Unlock()
	if provider == nil {
		return ""
	}
	return provider(conversationID)
}

// newIdentityHandler 造一个带 usage＋session 库的 handler（账号 7，A10：非零可区分值）。
func newIdentityHandler(t *testing.T, stub *identityAgentStub) (*Handler, *store.DB, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := NewHandler(nil, nil)
	h.SetAccountID(7)
	h.SetAllowedUsers([]string{"user"})
	h.usage = db
	h.SetSessionStore(db)
	h.SetOXYZConfig(config.OXYZConfig{Enabled: boolPointer(true)})
	h.SetDefaultAgent("stub", stub)
	if stub != nil {
		h.SetPersona(func() string { return personaFixtureValue(h) }, func(text string) error { personaFixtureStore.Store(h, text); return nil })
	}
	return h, db, store.ScopedUserID(7, "user")
}

// personaFixture 用人设列本身当素材来源（避免测试里再造一份全局变量）。
var personaFixtureStore sync.Map // handler 指针 -> string

func personaFixtureValue(h *Handler) string {
	if raw, ok := personaFixtureStore.Load(h); ok {
		return raw.(string)
	}
	return ""
}

func setPersonaFixture(h *Handler, value string) { personaFixtureStore.Store(h, value) }

// ---------- N13B-01：`/人设` 一改即重抽，且不塌上下文 ----------

func TestN13B01PersonaCommandReextractsOriginAndKeepsHistory(t *testing.T) {
	stub := &identityAgentStub{extractReply: `{"base":"高冷","traits":["嘴硬心软"],"race":"鲸鱼娘","anchors":["绝不提分手"]}`}
	h, db, userID := newIdentityHandler(t, stub)
	// RefreshAgents 会清空默认实例；生产由工厂产新实例，这里补上同一工厂形状，
	// 否则重抽只会落到"模型还没准备好"，测不到真的提炼成功。
	h.factory = func(context.Context, string) agent.Agent { return stub }
	client, _ := newOutboundClient(t)
	setPersonaFixture(h, "她是一只高冷的鲸鱼娘，嘴硬心软，怕缺水。")

	// 先落一份与"旧素材"一致的已提炼 origin，模拟老用户。
	if err := db.SaveAgentOrigin(7, userID, store.AgentOrigin{
		RawInput: "旧素材：她是一条鲸鱼",
		BaseTags: `{"base":"温柔"}`, EvolvedTraits: "[]", WorldDict: `{}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}

	// 造 375 条历史（对应实测的 375→0 塌方读数），并让第一次装配把历史灌进 agent。
	session, err := db.CreateChatSession(7, userID, "最早的一条")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 375; i++ {
		if err := db.AppendChatSessionMessage(7, session.ID, "user", fmt.Sprintf("历史消息 %03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.prepareChatSession(userID, stub, "最早的一条"); got != session.ID {
		t.Fatalf("夹具会话没接上：%s", got)
	}
	before := stub.restoredLens()
	if len(before) != 1 || before[0] != 375 {
		t.Fatalf("改前上下文条数读数 = %v, want [375]", before)
	}

	// 走全链：/人设 → 别名归一 → handlePersonaCommand（A2：不许直接调 handler 方法）
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 她是一条怕打雷的白鲸，说话很短，但会记住约定。"))

	waitForOriginCondition(t, 3*time.Second, func() bool {
		origin, ok, _ := db.GetAgentOrigin(7, userID)
		return ok && strings.TrimSpace(origin.RawInput) == "她是一条怕打雷的白鲸，说话很短，但会记住约定。"
	})
	origin, ok, err := db.GetAgentOrigin(7, userID)
	if err != nil || !ok {
		t.Fatalf("origin 没落库：ok=%v err=%v", ok, err)
	}
	if origin.RawInput == "旧素材：她是一条鲸鱼" {
		t.Fatal("R-3：改了人设但 origin 仍是旧的")
	}

	// 刷新后的 agent 是新实例：必须重新灌历史，不许 375→0。
	after := h.prepareChatSession(userID, stub, "下一条")
	_ = after
	lens := stub.restoredLens()
	if len(lens) != 2 {
		t.Fatalf("R-4：RefreshAgents 后没有重新灌历史，RestoreHistory 调用序列 = %v（want 两次）", lens)
	}
	diff := lens[1] - lens[0]
	if diff < 0 {
		diff = -diff
	}
	if diff > 1 {
		t.Fatalf("N13B-01：上下文条数前后差 %d（%d → %d），超过 1", diff, lens[0], lens[1])
	}
}

// ---------- P1-17：`/人设` 后同一会话历史不得归零（生产形状：工厂产新实例） ----------
//
// 与 N13B-01 的区别：这里不把旧 stub 递给 prepareChatSession，而是让 getDefaultAgent
// 走 factory 产出一个全新 agent（生产 RefreshAgents 后的真实形状）。旧实现在
// sessionRestored 未清空时会早退、新实例永不 RestoreHistory ⇒ 375 → 0。
func TestP117PersonaRefreshKeepsHistoryOnFreshAgent(t *testing.T) {
	stub0 := &identityAgentStub{extractReply: `{"base":"温柔","traits":[],"race":"","anchors":[]}`}
	h, db, userID := newIdentityHandler(t, stub0)
	h.RefreshAgents()
	var mu sync.Mutex
	var created []*identityAgentStub
	h.factory = func(context.Context, string) agent.Agent {
		s := &identityAgentStub{extractReply: `{"base":"温柔","traits":[],"race":"","anchors":[]}`}
		mu.Lock()
		created = append(created, s)
		mu.Unlock()
		return s
	}
	h.SetDefaultName("stub")
	setPersonaFixture(h, "她是一只高冷的鲸鱼娘，嘴硬心软，怕缺水。")

	// 字面量期望值：375 条历史（与 12-03 现场塌方读数同规模）。
	session, err := db.CreateChatSession(7, userID, "最早的一条")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 375; i++ {
		if err := db.AppendChatSessionMessage(7, session.ID, "user", fmt.Sprintf("历史消息 %03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	first := h.getDefaultAgent()
	if first == nil {
		t.Fatal("工厂没有产出首个 agent")
	}
	if got := h.prepareChatSession(userID, first, "最早的一条"); got != session.ID {
		t.Fatalf("夹具会话没接上：%s", got)
	}

	client, _ := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 她是一条怕打雷的白鲸，说话很短，但会记住约定。"))

	second := h.getDefaultAgent()
	if second == nil {
		t.Fatal("改人设后没有产出新 agent")
	}
	if second == agent.Agent(first) {
		t.Fatal("改人设后 agent 没有被重建")
	}
	h.prepareChatSession(userID, second, "下一条")
	lens := second.(*identityAgentStub).restoredLens()
	if len(lens) != 1 || lens[0] != 375 {
		t.Fatalf("P1-17：新 agent 的历史恢复读数 = %v，want [375]（375→0 即塌方）", lens)
	}
}

// P1-17 行为级预演（E7）：改一次人设后，同一会话的历史条数不塌，
// 且下一条消息实际拿到的 system 身份段换成新 origin。
func TestP117PersonaChangeKeepsHistoryAndChangesIdentity(t *testing.T) {
	const oldPersona = "她是一只温柔的海獭，喜欢收集贝壳。"
	const newPersona = "她是一条怕打雷的白鲸，说话很短，但会记住约定。"

	stub0 := &identityAgentStub{extractReply: `{"base":"海獭","traits":["温柔"],"race":"海獭","anchors":[]}`}
	h, db, userID := newIdentityHandler(t, stub0)
	h.RefreshAgents()
	h.factory = func(context.Context, string) agent.Agent {
		return &identityAgentStub{extractReply: `{"base":"怕打雷的白鲸","traits":["说话很短","记约定"],"race":"白鲸","anchors":["绝不失信"]}`}
	}
	h.SetDefaultName("stub")
	setPersonaFixture(h, oldPersona)

	if err := db.SaveAgentOrigin(7, userID, store.AgentOrigin{
		RawInput:        oldPersona,
		BaseTags:        `{"base":"海獭","traits":["温柔"]}`,
		EvolvedTraits:   "[]",
		WorldDict:       `{"race":"海獭","weakness":""}`,
		AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}

	session, err := db.CreateChatSession(7, userID, "最早的一条")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 375; i++ {
		if err := db.AppendChatSessionMessage(7, session.ID, "user", fmt.Sprintf("历史消息 %03d", i)); err != nil {
			t.Fatal(err)
		}
	}

	first, ok := h.getDefaultAgent().(*identityAgentStub)
	if !ok || first == nil {
		t.Fatal("工厂没有产出首个 agent")
	}
	if got := h.prepareChatSession(userID, first, "最早的一条"); got != session.ID {
		t.Fatalf("夹具会话没接上：%s", got)
	}
	beforeLens := first.restoredLens()
	if len(beforeLens) != 1 || beforeLens[0] != 375 {
		t.Fatalf("改前历史读数 = %v, want [375]", beforeLens)
	}
	oldIdentity := first.identity(userID)

	client, _ := newOutboundClient(t)
	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 "+newPersona))
	waitForOriginCondition(t, 3*time.Second, func() bool {
		origin, ok, _ := db.GetAgentOrigin(7, userID)
		return ok && strings.TrimSpace(origin.RawInput) == newPersona
	})

	second, ok := h.getDefaultAgent().(*identityAgentStub)
	if !ok || second == nil {
		t.Fatal("改人设后没有产出新 agent")
	}
	if second == first {
		t.Fatal("改人设后 agent 没有被重建")
	}
	h.prepareChatSession(userID, second, "下一条")
	afterLens := second.restoredLens()
	if len(afterLens) != 1 || afterLens[0] != 375 {
		t.Fatalf("P1-17：改人设后历史读数 = %v, want [375]（375→0 即塌方）", afterLens)
	}
	newIdentity := second.identity(userID)
	if !strings.Contains(oldIdentity, "海獭") {
		t.Fatalf("改前身份段没有旧 origin（夹具失效）: %q", oldIdentity)
	}
	if newIdentity == oldIdentity || !strings.Contains(newIdentity, "白鲸") || strings.Contains(newIdentity, "海獭") {
		t.Fatalf("P1-17：下一条消息的身份段没换成新 origin: old=%q new=%q", oldIdentity, newIdentity)
	}
	t.Logf("P1-17 E7 行为读数: history=%d→%d, identity_changed=true（旧含海獭，新含白鲸）",
		beforeLens[0], afterLens[0])
}

// ---------- N13B-03：装配点必须真的把身份接进 system 段 ----------

// recordingAgentUpstream 起一个假的上游，记录实到请求体，返回正常回复。
func recordingAgentUpstream(t *testing.T) (string, *[]string) {
	t.Helper()
	var systemTexts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &payload); err == nil {
			for _, m := range payload.Messages {
				if m.Role == "system" {
					systemTexts = append(systemTexts, m.Content)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"我在"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(server.Close)
	return server.URL, &systemTexts
}

func newIdentityHTTPAgent(t *testing.T, persona string) (*agent.HTTPAgent, *[]string) {
	t.Helper()
	url, systems := recordingAgentUpstream(t)
	return agent.NewHTTPAgent(agent.HTTPAgentConfig{
		Endpoint:            url,
		Model:               "test",
		Name:                "default",
		SystemPrompt:        persona,
		MaxInputTokens:      5000,
		HistoryBudgetTokens: 1000,
	}), systems
}

// TestN13B03IdentityWiringReachesOutbound 钉的是**装配那一行**
// （messaging/handler.go 的 `h.attachIdentityProvider(ag)`）：摘掉它 ⇒ system 段里没有适配串 ⇒ 红。
// 只 assertNotNil 不算（A16 的②要落在出站内容上）。
func TestN13B03IdentityWiringReachesOutbound(t *testing.T) {
	stub := &identityAgentStub{}
	h, db, userID := newIdentityHandler(t, stub)
	if err := db.SaveAgentOrigin(7, userID, store.AgentOrigin{
		RawInput:        "她是一条怕打雷的白鲸",
		BaseTags:        `{"base":"怕打雷"}`,
		EvolvedTraits:   "[]",
		WorldDict:       `{"race":"白鲸","weakness":"怕打雷"}`,
		AbsoluteAnchors: `["绝不失信"]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	setPersonaFixture(h, "她是一条怕打雷的白鲸")

	ag, systems := newIdentityHTTPAgent(t, "构造期原文独占串PERSONARAW")
	h.SetDefaultAgent("default", ag)
	if _, err := ag.Chat(context.Background(), userID, "在吗"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	joined := strings.Join(*systems, "\n")
	if !strings.Contains(joined, "白鲸") || !strings.Contains(joined, "绝不失信") {
		t.Fatalf("R-5：origin 适配版没进 system 段（装配点被摘掉就是这个形状）：%q", joined)
	}
	if strings.Contains(joined, "构造期原文独占串PERSONARAW") {
		t.Fatalf("R-1：适配版与构造期原文同时进了出站串：%q", joined)
	}
}

// ---------- N13B-04：persona_set=0 的账号出站也必须有非空 system 段 ----------

func readDumpSystemSegments(t *testing.T, dir string) []struct {
	Role  string `json:"role"`
	Bytes int    `json:"bytes"`
	Text  string `json:"text"`
} {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "prompt-dump.jsonl"))
	if err != nil {
		t.Fatalf("读 prompt-dump 失败（量具没跑起来）: %v", err)
	}
	var out []struct {
		Role  string `json:"role"`
		Bytes int    `json:"bytes"`
		Text  string `json:"text"`
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record struct {
			Segments []struct {
				Role  string `json:"role"`
				Bytes int    `json:"bytes"`
				Text  string `json:"text"`
			} `json:"segments"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("解析 dump 行失败: %v", err)
		}
		out = append(out, record.Segments...)
	}
	return out
}

func TestN13B04PersonaSetZeroAccountHasSystemSegment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)

	stub := &identityAgentStub{}
	h, _, userID := newIdentityHandler(t, stub)
	_ = h
	// persona_set=0：既没写过人设，也没有 origin（newIdentityHandler 里 getPersona 恒返空串）。
	ag, _ := newIdentityHTTPAgent(t, "")
	h.SetDefaultAgent("default", ag)
	if _, err := ag.Chat(context.Background(), userID, "在吗"); err != nil {
		t.Fatalf("Chat: %v", err)
	}

	segments := readDumpSystemSegments(t, dir)
	if len(segments) == 0 {
		t.Fatal("dump 里没有 system 段——量具没跑起来，先别谈读数")
	}
	found := false
	for _, segment := range segments {
		if segment.Role == "system" && segment.Bytes > 0 && strings.Contains(segment.Text, "【事实约束】") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("R-5：persona_set=0 的账号出站字节里没有非空 system 段：%+v", segments)
	}
	// 同一条 dump 记录必须能回答"这轮身份来自哪一份"（A14 归属轴）。
	if src := readDumpIdentitySource(t, dir); src != "none" {
		t.Fatalf("persona_set=0 账号的 identity_source = %q, want none（system 段靠五条约束，不靠身份来源）", src)
	}
}

func readDumpIdentitySource(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "prompt-dump.jsonl"))
	if err != nil {
		t.Fatalf("读 prompt-dump 失败: %v", err)
	}
	last := ""
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record struct {
			IdentitySource string `json:"identity_source"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("解析 dump 行失败: %v", err)
		}
		last = record.IdentitySource
	}
	return last
}

// ---------- N13B-05：~900 字人设的 origin 首句不再断句 ----------

func longPersona() string {
	// 31 rune/句 × 29 句 ＝ 899 rune，落在"~900 字人设"的题面区间。
	return strings.Repeat("她喜欢在傍晚沿着海堤走一段路，回来煮一壶茶，把今天的事讲一遍。", 29)
}

func TestN13B05LongPersonaIdentityKeepsWholeSentences(t *testing.T) {
	persona := longPersona()
	if runes := utf8.RuneCountInString(persona); runes < 850 || runes > 950 {
		t.Fatalf("夹具人设长度 %d，不在 ~900 字区间", runes)
	}

	// 兜底路径（未提炼）：整句截断，绝不留半句，也不得出现"…"式硬切。
	static := staticIdentityText(persona)
	if runes := utf8.RuneCountInString(static); runes < 60 {
		t.Fatalf("R-7：静态兜底只剩 %d rune（旧形状 snapCapOrigin=40 的断句读数）", runes)
	}
	if strings.HasSuffix(static, "…") {
		t.Fatalf("R-2：静态兜底是硬切尾巴：%q", static[utf8.RuneCountInString(static)-6:])
	}

	// 提炼路径：适配版必须落在上限以内**且不硬切**（夹具自然长度 > 260，见下）。
	origin := store.AgentOrigin{
		RawInput:        persona,
		BaseTags:        `{"base":"安静","traits":["喜欢在傍晚沿着海堤走一段路再回来煮一壶茶","会把当天说过的话记很久并在第二天早上翻出来问","偶尔因为一句玩笑记仇两三天然后自己消化掉","说话时会先复述对方的关键词再回答","遇到开心的事会重复一遍对方的用词"]}`,
		EvolvedTraits:   `[{"text":"最近更愿意先说出自己的需要而不是等对方猜","weight":0.8},{"text":"开始会在道别前把明天要做的事讲一遍","weight":0.6}]`,
		WorldDict:       `{"race":"白鲸娘","weakness":"怕长时间待在干燥的空调房","traits":["水生","靠声呐认人","夜里听力更敏感"]}`,
		AbsoluteAnchors: `["绝不把约定当成随口一说，说了就一定做到","绝不拿沉默当惩罚，生气也会先说清楚","绝不在对方睡着之后翻旧账","绝不在对方明确说不的时候继续追问","绝不把对方没说过的事当成已经发生","绝不拿对方的秘密当玩笑材料"]`,
	}
	adapted := originIdentityText(origin)
	if runes := utf8.RuneCountInString(adapted); runes >= identitySystemCap {
		t.Fatalf("R-2：适配版 %d rune 没被截到上限 %d 以内（裸 rune 硬切就是这个读数）", runes, identitySystemCap)
	}
	if strings.HasSuffix(adapted, "…") {
		t.Fatalf("R-2：适配版是硬切尾巴：%q", adapted)
	}
	if first := strings.SplitN(adapted, "\n", 2)[0]; !strings.HasSuffix(first, "。") {
		t.Fatalf("R-2：origin 首句仍是断句：%q", first)
	}

	// 静态兜底落库之后，由它渲染的身份文本同样不能是断句（R-2×R-7 交叉处）。
	fallback := originIdentityText(staticOrigin(persona))
	if runes := utf8.RuneCountInString(fallback); runes < 20 {
		t.Fatalf("静态兜底渲染出的身份只剩 %d rune：%q", runes, fallback)
	}
	if strings.HasSuffix(fallback, "…") {
		t.Fatalf("静态兜底身份是硬切尾巴：%q", fallback)
	}

	// 快照那一节同样不能留半句（走生产快照函数）。
	h, db, userID := newIdentityHandler(t, &identityAgentStub{})
	if err := db.SaveAgentOrigin(7, userID, origin, "test"); err != nil {
		t.Fatal(err)
	}
	snapshot := h.oxyzSnapshot(userID, "")
	segments := strings.Split(strings.Trim(snapshot, "【】"), "；")
	originLine := ""
	for _, segment := range segments {
		if strings.HasPrefix(strings.TrimSpace(segment), "O:") {
			originLine = strings.TrimSpace(segment)
			break
		}
	}
	if originLine == "" {
		t.Fatalf("快照里没有 O: 节（身份整个没进）：%q", snapshot)
	}
	lineRunes := []rune(originLine)
	if len(lineRunes) > 100 {
		t.Fatalf("快照 O: 节长度 %d，超出 100 的量级：%q", len(lineRunes), originLine)
	}
	if !strings.ContainsRune("。！？；，、：", lineRunes[len(lineRunes)-1]) {
		t.Fatalf("R-2：快照 O: 节结尾不在任何停顿处（断句）：%q", originLine)
	}
}

// ---------- N13B-07（R-7）：提炼失败兜底按 A16 两条同钉 ----------

func TestN13B07StaticOriginRejectsEmptyMaterial(t *testing.T) {
	// A16 的①：构造期必填——空素材不得凭空建 origin。
	defer func() {
		if recover() == nil {
			t.Fatal("staticOrigin 收到空素材却未 panic（A16 构造期必填失效）")
		}
	}()
	_ = staticOrigin("   ")
}

func TestN13B07DeriveFailureStillWritesOrigin(t *testing.T) {
	// A16 的②：摘掉 deriveOriginWithFallback 里那句静态兜底写库 ⇒ 本用例红。
	stub := &identityAgentStub{extractFail: true}
	h, db, userID := newIdentityHandler(t, stub)
	setPersonaFixture(h, "她是一只高冷的鲸鱼娘，嘴硬心软，怕缺水。")
	old := oxyzOriginRetryCooldown
	oxyzOriginRetryCooldown = 0
	defer func() { oxyzOriginRetryCooldown = old }()

	h.ensureOriginFromPersona(userID)
	waitForOriginCondition(t, 2*time.Second, func() bool {
		_, ok, _ := db.GetAgentOrigin(7, userID)
		return ok
	})
	origin, _, err := db.GetAgentOrigin(7, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !isStaticOrigin(origin) {
		t.Fatalf("提炼失败应落静态兜底 origin：%+v", origin)
	}
	if text, source := h.identityForUser(userID); text == "" || source != identitySourceOrigin {
		t.Fatalf("R-7：兜底 origin 落库后身份仍取不到：%q/%s", text, source)
	}
}

// ---------- R-5 死锁链：短素材也建得出 origin ----------

func TestN13BShortPersonaStillGetsOrigin(t *testing.T) {
	stub := &identityAgentStub{}
	h, db, userID := newIdentityHandler(t, stub)
	setPersonaFixture(h, "傲娇") // 2 字 < originExtractMinRunes：改前"永不建 origin"
	h.ensureOriginFromPersona(userID)
	origin, ok, err := db.GetAgentOrigin(7, userID)
	if err != nil || !ok {
		t.Fatalf("短人设账号也必须有一份 origin：ok=%v err=%v", ok, err)
	}
	if !isStaticOrigin(origin) {
		t.Fatalf("短素材的 origin 应是静态适配版：%+v", origin)
	}
	if stub.calls() != 0 {
		t.Fatalf("2 字素材不该发起模型提炼，calls=%d", stub.calls())
	}
}

// ---------- R-1 逐账号维度（A14）：同一账号两个用户各自一份来源 ----------

func TestN13BIdentityIsResolvedPerUserScope(t *testing.T) {
	stub := &identityAgentStub{}
	h, db, _ := newIdentityHandler(t, stub)
	userA := store.ScopedUserID(7, "userA")
	userB := store.ScopedUserID(7, "userB")
	if err := db.SaveAgentOrigin(7, userA, store.AgentOrigin{
		RawInput: "白鲸素材", BaseTags: `{"base":"安静"}`, EvolvedTraits: "[]",
		WorldDict: `{"race":"白鲸"}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	setPersonaFixture(h, "全局人设素材独占串GLOBALPERSONA")

	textA, sourceA := h.identityForUser(userA)
	textB, sourceB := h.identityForUser(userB)
	if sourceA != identitySourceOrigin || !strings.Contains(textA, "白鲸") {
		t.Fatalf("账号内 userA 应取自己的 origin：%q/%s", textA, sourceA)
	}
	if sourceB != identitySourceStatic || strings.Contains(textB, "白鲸") {
		t.Fatalf("userB 借到了 userA 的身份（A14 跨用户串账）：%q/%s", textB, sourceB)
	}
	if !strings.Contains(textB, "全局人设素材独占串GLOBALPERSONA") {
		t.Fatalf("无 origin 的用户应回落账号级素材的静态适配版：%q", textB)
	}
}
