package messaging

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// 批 13C 补针批（上线前置闸门）：只补针＋N-5 一处修正，不改其它行为。
// 题面＝《2026-12-04 批13B复验报告》§六；评审逐根单摘发现 13B 的 U1"三处全摘"
// 只能证明"至少一处有针"（C2/C3 单摘仍绿）⇒ 本批改成**每根装配线各自一根针**。

// originRowFor 给某个 scope 用户落一份可辨识的 origin。
func originRowFor(t *testing.T, db *store.DB, accountID int64, userID, raw string) {
	t.Helper()
	if err := db.SaveAgentOrigin(accountID, userID, store.AgentOrigin{
		RawInput:        raw,
		BaseTags:        `{"base":"怕打雷","traits":["说话很短"]}`,
		EvolvedTraits:   "[]",
		WorldDict:       `{"race":"白鲸娘","weakness":"怕打雷"}`,
		AbsoluteAnchors: `["绝不失信"]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
}

// N-1：`getAgent` 的**缓存命中**分支（handler.go:409）必须自己把身份入口接上。
// 构造＝agent 直接进 h.agents（绕过 SetDefaultAgent 那处装配），取用只走 getAgent。
func TestN13C01GetAgentCacheHitWiresIdentity(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)

	stub := &identityAgentStub{}
	h, db, userID := newIdentityHandler(t, stub)
	originRowFor(t, db, 7, userID, "她是一条怕打雷的白鲸")
	setPersonaFixture(h, "她是一条怕打雷的白鲸")

	ag, _ := newIdentityHTTPAgent(t, "")
	h.mu.Lock()
	h.agents["named"] = ag
	h.mu.Unlock()

	got, err := h.getAgent(context.Background(), "named")
	if err != nil {
		t.Fatalf("getAgent: %v", err)
	}
	if _, ok := got.(agent.Agent); !ok {
		t.Fatal("取回的 agent 类型不对")
	}
	if _, err := ag.Chat(context.Background(), userID, "在吗"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if src := readDumpIdentitySource(t, dir); src != "adapted" {
		t.Fatalf("R-1：getAgent 缓存命中分支没装配身份入口，identity_source=%q（want adapted）", src)
	}
}

// N-2：`getAgent` 的**按需启动**分支（handler.go:434）同样各自一根针，不与 N-1 合并。
func TestN13C02GetAgentOnDemandWiresIdentity(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WECLAW_PROMPT_DUMP", "1")
	t.Setenv("WECLAW_PROMPT_DUMP_DIR", dir)

	ag, _ := newIdentityHTTPAgent(t, "")
	factory := func(context.Context, string) agent.Agent { return ag }
	h := NewHandler(factory, nil)
	h.SetAccountID(7)
	h.SetAllowedUsers([]string{"user"})
	db, userRef := openIdentityStore(t)
	h.usage = db
	userID := store.ScopedUserID(7, "user")
	originRowFor(t, db, 7, userID, "她是一条怕打雷的白鲸")
	_ = userRef
	setPersonaFixture(h, "她是一条怕打雷的白鲸")

	got, err := h.getAgent(context.Background(), "lazy")
	if err != nil {
		t.Fatalf("getAgent 按需启动失败: %v", err)
	}
	h.mu.RLock()
	inMap := h.agents["lazy"]
	h.mu.RUnlock()
	if inMap == nil || got == nil {
		t.Fatal("按需启动分支没把 agent 放进表")
	}
	if _, err := ag.Chat(context.Background(), userID, "在吗"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if src := readDumpIdentitySource(t, dir); src != "adapted" {
		t.Fatalf("R-1：getAgent 按需启动分支没装配身份入口，identity_source=%q（want adapted）", src)
	}
}

func openIdentityStore(t *testing.T) (*store.DB, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(dir + "/weclaw.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, dir
}

// N-3：冷却键必须带账号归属（A14）——摘掉 accountID ⇒ 两个账号的同名用户互相顶掉冷却记录。
func TestN13C03OriginAttemptKeyCarriesAccount(t *testing.T) {
	sameUser := "wx-shared-user"
	persona := "她是一只高冷的鲸鱼娘，嘴硬心软，怕缺水。"
	keyA := originAttemptKey(7, sameUser, persona)
	keyB := originAttemptKey(8, sameUser, persona)
	if keyA == keyB {
		t.Fatalf("A14：账号 7 与账号 8 的提炼冷却键完全相同 ⇒ 会互相顶掉：%q", keyA)
	}
	if !strings.Contains(keyA, "7|"+sameUser) {
		t.Fatalf("冷却键里没有账号归属：%q", keyA)
	}
	if !strings.Contains(keyA, persona) {
		t.Fatalf("冷却键里没有素材本身（/人设 改过必须重抽）：%q", keyA)
	}
}

// N-4：retryable 的**第三个并列出口**——即时那句发不出去时不得变回整回合静默（A17 逐根）。
func TestN13C04InstantNoticeFailureFallsBackToTemplate(t *testing.T) {
	h := newAgentErrorHandler(t, &erroringAgent{})
	// 指向一个必定拒绝的地址：SendTextReply 当场失败。
	client := ilink.NewClient(&ilink.Credentials{BotToken: "token", ILinkBotID: "bot", BaseURL: "http://127.0.0.1:1"})
	msg := plainUserMessage("你好")

	handled, reply := h.agentErrorReply(context.Background(), client, msg, agentErrorPointDefaultAgent,
		&agent.HTTPStatusError{Status: 503})
	if handled {
		t.Fatalf("即时短句发不出去却判 handled=true ⇒ 这回合静默了（reply=%q）", reply)
	}
	if reply != "模型服务这会儿不太稳定，稍后再试一次？" {
		t.Fatalf("第三出口必须退回友好模板句，实际 reply=%q", reply)
	}
	assertQueued(t)
}

// N-5（A 案）：`/人设` 改后重抽，**演化特质不得被清零**。
func TestN13C05ReextractionKeepsEvolvedTraits(t *testing.T) {
	stub := &identityAgentStub{extractReply: `{"base":"简短","traits":["先说结论"]}`}
	h, db, userID := newIdentityHandler(t, stub)
	if err := db.SaveAgentOrigin(7, userID, store.AgentOrigin{
		RawInput:      "旧素材：她是一条鲸鱼",
		BaseTags:      `{"base":"温柔"}`,
		EvolvedTraits: `[{"text":"最近更愿意先说出自己的需要","weight":0.8}]`,
		WorldDict:     `{}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	setPersonaFixture(h, "她是一条怕打雷的白鲸，说话很短，但会记住约定。")
	old := oxyzOriginRetryCooldown
	oxyzOriginRetryCooldown = 0
	defer func() { oxyzOriginRetryCooldown = old }()

	h.ensureOriginFromPersona(userID)
	waitForOriginCondition(t, 3*time.Second, func() bool {
		origin, ok, _ := db.GetAgentOrigin(7, userID)
		return ok && strings.TrimSpace(origin.RawInput) == "她是一条怕打雷的白鲸，说话很短，但会记住约定。"
	})
	origin, _, err := db.GetAgentOrigin(7, userID)
	if err != nil {
		t.Fatal(err)
	}
	if traits := parseEvolvedTraits(origin.EvolvedTraits); len(traits) != 1 || traits[0].Text != "最近更愿意先说出自己的需要" {
		t.Fatalf("N-5：重抽把每晚累积的演化特质清零了：%q", origin.EvolvedTraits)
	}
}

// N-6：`/人设` 的准入判据改只看 savePersona ⇒ 两根针各钉一个出口（A17）。
func TestN13C06PersonaCommandAllowedWithoutGetter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	var saved string
	h := NewHandler(nil, nil)
	h.SetAccountID(7)
	h.SetAllowedUsers([]string{"user"})
	h.savePersona = func(text string) error { saved = text; return nil } // getPersona 留空
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 温柔一点"))

	if saved != "温柔一点" {
		texts := probe.snapshot()
		t.Fatalf("N-6：savePersona 在、只缺 getPersona 的账号被误拒（保存值=%q，出站=%q）", saved, texts)
	}
}

func TestN13C06bPersonaCommandRefusedWithoutSaver(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	h := NewHandler(nil, nil)
	h.SetAccountID(7)
	h.SetAllowedUsers([]string{"user"})
	h.getPersona = func() string { return "只读人设" } // 没有 savePersona
	client, probe := newOutboundClient(t)

	h.HandleMessage(context.Background(), client, plainUserMessage("/人设 温柔一点"))

	found := false
	for _, text := range probe.snapshot() {
		if strings.Contains(text, "当前账号未启用性格设置。") {
			found = true
		}
	}
	if !found {
		t.Fatalf("N-6 正对照：savePersona 缺失必须明确拒绝，实际出站 %q", probe.snapshot())
	}
}

// TestN13C05bShortMaterialKeepsEvolvedTraits 是 N5b（评审 23:2x 唯一没复现红的一根）：
// persona <8 字时在 oxyz_origin.go:174 **直接**落静态 origin，根本不进提炼链路，
// 所以 C05 那条靠提炼路径间接触发的针钉不到它。夹具＝账号非零＋已有演化条目＋素材 2 字。
// P0-12 起，短 persona 遇到“长 origin”会先撞 IDENTITY_SOURCE_CONFLICT 门；本用例改用短 origin
// 继续钉静态兜底保 traits，长 origin 冲突场景由 p012_origin_guard_test.go 覆盖。
func TestN13C05bShortMaterialKeepsEvolvedTraits(t *testing.T) {
	stub := &identityAgentStub{} // 不调模型：calls 必须恒 0
	h, db, userID := newIdentityHandler(t, stub)
	if err := db.SaveAgentOrigin(7, userID, store.AgentOrigin{
		RawInput:      "旧设",
		BaseTags:      `{"base":"温柔"}`,
		EvolvedTraits: `[{"text":"开始会主动说今天累不累","weight":0.7}]`,
		WorldDict:     `{}`, AbsoluteAnchors: `[]`,
	}, "test"); err != nil {
		t.Fatal(err)
	}
	setPersonaFixture(h, "傲娇") // 2 字 < originExtractMinRunes ⇒ 走 :174 那条静态落库
	h.ensureOriginFromPersona(userID)

	origin, ok, err := db.GetAgentOrigin(7, userID)
	if err != nil || !ok {
		t.Fatalf("短素材必须落一份 origin：ok=%v err=%v", ok, err)
	}
	if stub.calls() != 0 {
		t.Fatalf("2 字素材不应发起模型提炼，calls=%d", stub.calls())
	}
	traits := parseEvolvedTraits(origin.EvolvedTraits)
	if len(traits) != 1 || traits[0].Text != "开始会主动说今天累不累" {
		t.Fatalf("N5b：短素材重抽把演化条目清零了（oxyz_origin.go:174 那个写库点无针）：%q", origin.EvolvedTraits)
	}
	if !isStaticOrigin(origin) {
		t.Fatalf("短素材落库应带静态标记：%+v", origin)
	}
}
