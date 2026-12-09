package main

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/messaging"
)

// D-1 装配针：cron 路由三层（managed runtime → 全部有效凭据 → false），
// 并复现现网形状：firstClient=账号 2 的凭据，账号 1 只走 unmanaged。

type d1StubAgent struct{ id string }

func (a *d1StubAgent) Chat(context.Context, string, string) (string, error) { return "", nil }
func (a *d1StubAgent) ResetSession(context.Context, string) (string, error) { return "", nil }
func (a *d1StubAgent) Info() agent.AgentInfo                                { return agent.AgentInfo{Name: a.id} }
func (a *d1StubAgent) SetCwd(string)                                        {}

func newD1Client(botID string) *ilink.Client {
	return ilink.NewClient(&ilink.Credentials{ILinkBotID: botID, BotToken: "t"})
}

func TestResolveCronRouteThreeLayers(t *testing.T) {
	// 现网夹具：三条凭据按 mtime 排序后第一条是账号 2（c228…）。
	firstClient := newD1Client("c22833d2632c@im.bot")
	botClients := map[string]*ilink.Client{
		"c22833d2632c@im.bot": firstClient,
		"5f419b1fe1f9@im.bot": newD1Client("5f419b1fe1f9@im.bot"),
		"bdf0c1740e0c@im.bot": newD1Client("bdf0c1740e0c@im.bot"),
	}
	legacyAgent := &d1StubAgent{id: "legacy"}
	mainAgent := func(string) agent.Agent { return legacyAgent }

	ownedAgent := &d1StubAgent{id: "owned"}
	ownedHandler := messaging.NewHandler(nil, nil)
	ownedHandler.SetDefaultAgent("d1", ownedAgent)
	runtimes := newRuntimeManager(accountRuntimeServices{})
	runtimes.items[2] = &boundRuntime{
		account: store.Account{ID: 2, BotID: "5f419b1fe1f9@im.bot"},
		client:  botClients["5f419b1fe1f9@im.bot"],
		handler: ownedHandler,
	}

	// 已注册的独立账号：managed 集合里 runtime 没起来时不许 legacy 兜底。
	managed := map[string]bool{"c22833d2632c@im.bot": true, "5f419b1fe1f9@im.bot": true}
	isManaged := func(botID string) bool { return managed[botID] }
	resolve := resolveCronRoute(context.Background(), firstClient, runtimes, botClients, isManaged, mainAgent)

	// 第 1 层：managed runtime 命中 ⇒ 用该账号自己的 client 与 handler 的 agent。
	client, agentFactory, ok := resolve("5f419b1fe1f9@im.bot")
	if !ok || client.BotID() != "5f419b1fe1f9@im.bot" {
		t.Fatalf("runtime 层未命中：ok=%v bot=%q", ok, client.BotID())
	}
	if got := agentFactory(""); got != agent.Agent(ownedAgent) {
		t.Fatalf("runtime 层没返回该 handler 的默认 agent：%T %v", got, got)
	}

	// 第 2 层：只走 unmanaged 的账号（现网账号 1）⇒ 仍能从全部凭据里拿到 client，
	// agent 用 legacy handler 的工厂。这一条就是 19:21 那四次 route unavailable 的反面。
	client, agentFactory, ok = resolve("bdf0c1740e0c@im.bot")
	if !ok || client != botClients["bdf0c1740e0c@im.bot"] {
		t.Fatalf("botClients 兜底未命中：ok=%v", ok)
	}
	if client.BotID() != "bdf0c1740e0c@im.bot" {
		t.Fatalf("兜底 client 的 bot=%q", client.BotID())
	}
	if got := agentFactory(""); got != agent.Agent(legacyAgent) {
		t.Fatalf("unmanaged 层没走 legacy agent 工厂：%T %v", got, got)
	}

	// 第 3 层：两层都没有 ⇒ false，且日志带三段定位字段。
	var logs bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()
	if _, _, ok := resolve("missing@im.bot"); ok {
		t.Fatal("两层都查不到时不应返回 true")
	}
	line := logs.String()
	for _, want := range []string{`bot="missing@im.bot"`, `firstClient="c22833d2632c@im.bot"`, "botClients=3", "managedFallbackRefused=false"} {
		if !strings.Contains(line, want) {
			t.Fatalf("route unavailable 日志缺 %q：%q", want, line)
		}
	}

	// 第 2b 层（风险针）：已注册账号的凭据在表里、runtime 却没起来 ⇒ 必须 false，
	// 不能拿账号 1 的人设/助手借它的 bot 发出去。
	// c228… 是 managed 集合成员，但 runtimes 里只有 account 2（5f41…）。
	if _, _, ok := resolve("c22833d2632c@im.bot"); ok {
		t.Fatal("managed 账号缺 runtime 时不得回落到 legacy handler")
	}
	if !strings.Contains(logs.String(), "managedFallbackRefused=true") {
		t.Fatalf("拒绝兜底没有留痕：%q", logs.String())
	}
}

// 任务 1：默认身份选择逻辑的 3 针（命中／DB 空⇒回落+Warning／无凭据⇒报错）。
func TestResolveLegacyClient(t *testing.T) {
	account1 := ilink.StoredCredential{Credentials: &ilink.Credentials{ILinkBotID: "bdf0c1740e0c@im.bot", BotToken: "t1"}}
	account2 := ilink.StoredCredential{Credentials: &ilink.Credentials{ILinkBotID: "c22833d2632c@im.bot", BotToken: "t2"}}
	ordered := []ilink.StoredCredential{account2, account1} // 第一条是账号 2（现网形状）

	var logs bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()

	client, err := resolveLegacyClient(ordered, "bdf0c1740e0c@im.bot", 1)
	if err != nil {
		t.Fatalf("命中分支报错：%v", err)
	}
	if client.BotID() != "bdf0c1740e0c@im.bot" {
		t.Fatalf("未按 DB bot_id 命中：bot=%q", client.BotID())
	}
	// 上线冒烟主针字面量：启动行必须指向 DB 解析出的 bot，而不是第一条凭据。
	if !strings.Contains(logs.String(), `[start] legacy default account 1 routed via bot "bdf0c1740e0c@im.bot"`) {
		t.Fatalf("缺少 routed via bot 启动行：%q", logs.String())
	}

	client, err = resolveLegacyClient(ordered, "", 1)
	if err != nil {
		t.Fatalf("DB 未绑定时应回落：%v", err)
	}
	if client.BotID() != "c22833d2632c@im.bot" {
		t.Fatalf("回落没取第一条：bot=%q", client.BotID())
	}
	if !strings.Contains(logs.String(), `Warning: legacy default account has no bound credential (db_bot_id="")`) {
		t.Fatalf("回落没有 Warning：%q", logs.String())
	}

	if _, err := resolveLegacyClient(nil, "bdf0c1740e0c@im.bot", 1); err == nil || err.Error() != "没有可用的机器人凭据" {
		t.Fatalf("无凭据应报错，实际 err=%v", err)
	}
}

// 任务 3：主动搭话的 client 解析与 cron 同源（账号 1 未纳管也能发）。
func TestResolveProactiveClientUsesCredentialTable(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/weclaw.db")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.Close()
	if _, err := db.SQL().Exec(`UPDATE accounts SET bot_id='bdf0c1740e0c@im.bot', status='active' WHERE id=1`); err != nil {
		t.Fatalf("准备账号 1：%v", err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO accounts(id, bot_id, is_admin, status, created_at, updated_at)
		VALUES(2, '5f419b1fe1f9@im.bot', 0, 'active', 0, 0)`); err != nil {
		t.Fatalf("准备账号 2：%v", err)
	}
	botClients := map[string]*ilink.Client{
		"bdf0c1740e0c@im.bot": newD1Client("bdf0c1740e0c@im.bot"),
		"5f419b1fe1f9@im.bot": newD1Client("5f419b1fe1f9@im.bot"),
	}
	client, botID := resolveProactiveClient(db, 1, botClients)
	if client == nil || client.BotID() != "bdf0c1740e0c@im.bot" || botID != "bdf0c1740e0c@im.bot" {
		t.Fatalf("账号 1 主动搭话没拿到自己的 client：bot=%q client=%v", botID, client)
	}
	if got, _ := resolveProactiveClient(db, 99, botClients); got != nil {
		t.Fatalf("不存在的账号不应解析出 client")
	}
}

// 任务3 装配针：工厂真把消息发到账号自己的 bot 上（不是只 resolve 了一下）。
func TestProactiveSenderHitsAccountBot(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/weclaw.db")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.Close()
	if _, err := db.SQL().Exec(`UPDATE accounts SET bot_id='bdf0c1740e0c@im.bot', status='active' WHERE id=1`); err != nil {
		t.Fatalf("准备账号 1：%v", err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO accounts(id, bot_id, is_admin, status, created_at, updated_at)
		VALUES(2, '5f419b1fe1f9@im.bot', 0, 'active', 0, 0)`); err != nil {
		t.Fatalf("准备账号 2：%v", err)
	}

	hits := map[string]*int{}
	newServer := func(botID string) *httptest.Server {
		n := new(int)
		hits[botID] = n
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*n++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ret":0}`))
		}))
	}
	server1 := newServer("bdf0c1740e0c@im.bot")
	defer server1.Close()
	server2 := newServer("5f419b1fe1f9@im.bot")
	defer server2.Close()
	botClients := map[string]*ilink.Client{
		"bdf0c1740e0c@im.bot": ilink.NewClient(&ilink.Credentials{ILinkBotID: "bdf0c1740e0c@im.bot", BotToken: "t1", BaseURL: server1.URL}),
		"5f419b1fe1f9@im.bot": ilink.NewClient(&ilink.Credentials{ILinkBotID: "5f419b1fe1f9@im.bot", BotToken: "t2", BaseURL: server2.URL}),
	}
	sender := newProactiveSender(context.Background(), db, botClients)

	if err := sender(1, "user", "主动搭话"); err != nil {
		t.Fatalf("账号 1 发送失败：%v", err)
	}
	if *hits["bdf0c1740e0c@im.bot"] != 1 || *hits["5f419b1fe1f9@im.bot"] != 0 {
		t.Fatalf("账号 1 的消息没有走自己的 bot：hits=%v", *hits["bdf0c1740e0c@im.bot"])
	}
	if err := sender(2, "user", "主动搭话"); err != nil {
		t.Fatalf("账号 2 发送失败：%v", err)
	}
	if *hits["5f419b1fe1f9@im.bot"] != 1 {
		t.Fatalf("账号 2 的消息没有走自己的 bot")
	}
	if err := sender(99, "user", "x"); err == nil || !strings.Contains(err.Error(), `account=99 bot=""`) {
		t.Fatalf("不存在的账号应报错并带 account/bot：%v", err)
	}
}

// 任务2 装配针：buildCronRouteDeps 内装的 isManaged 判定生效。
func TestBuildCronRouteDepsRefusesManagedFallback(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/weclaw.db")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.Close()
	if _, err := db.SQL().Exec(`UPDATE accounts SET bot_id='bdf0c1740e0c@im.bot', status='active' WHERE id=1`); err != nil {
		t.Fatalf("准备账号 1：%v", err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO accounts(id, bot_id, is_admin, status, created_at, updated_at)
		VALUES(2, '5f419b1fe1f9@im.bot', 0, 'active', 0, 0)`); err != nil {
		t.Fatalf("准备账号 2：%v", err)
	}
	managedClient := newD1Client("5f419b1fe1f9@im.bot")
	legacyClient := newD1Client("bdf0c1740e0c@im.bot")
	botClients := map[string]*ilink.Client{
		"5f419b1fe1f9@im.bot": managedClient,
		"bdf0c1740e0c@im.bot": legacyClient,
	}
	legacyAgent := &d1StubAgent{id: "legacy"}
	deps := buildCronRouteDeps(context.Background(), legacyClient, newRuntimeManager(accountRuntimeServices{}), botClients, db, 1,
		func(string) agent.Agent { return legacyAgent })

	if _, _, ok := deps("5f419b1fe1f9@im.bot"); ok {
		t.Fatal("已注册账号的 runtime 缺失时工厂仍放行 legacy 兜底")
	}
	client, factory, ok := deps("bdf0c1740e0c@im.bot")
	if !ok || client.BotID() != "bdf0c1740e0c@im.bot" {
		t.Fatalf("legacy 账号（未纳管）应走凭据兜底：ok=%v", ok)
	}
	if got := factory(""); got != agent.Agent(legacyAgent) {
		t.Fatalf("兜底 agent 工厂不是 legacy 工厂：%T", got)
	}
	if _, _, ok := deps("missing@im.bot"); ok {
		t.Fatal("两层都查不到时应 false")
	}
}

// P1-23 装配针：真正喂给 resolveLegacyClient 的 bot_id 必须来自 DB（账号绑定），
// 而不是零值/第一条凭据。构造器就是生产路径的唯一装配入口。
func TestResolveLegacySenderUsesDBBotID(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/weclaw.db")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer db.Close()
	if _, err := db.SQL().Exec(`UPDATE accounts SET bot_id='bdf0c1740e0c@im.bot', owner_user_id='wx-owner-1', status='active' WHERE id=1`); err != nil {
		t.Fatalf("准备账号 1：%v", err)
	}
	account2 := ilink.StoredCredential{Credentials: &ilink.Credentials{ILinkBotID: "c22833d2632c@im.bot", BotToken: "t2"}}
	account1 := ilink.StoredCredential{Credentials: &ilink.Credentials{ILinkBotID: "bdf0c1740e0c@im.bot", BotToken: "t1"}}
	ordered := []ilink.StoredCredential{account2, account1} // 第一条是账号 2（现网 mtime 形状）

	var logs bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()

	legacy := store.Account{ID: 1} // 生产现场的零值构造
	client, err := resolveLegacySender(db, &legacy, ordered)
	if err != nil {
		t.Fatalf("resolveLegacySender: %v", err)
	}
	if client.BotID() != "bdf0c1740e0c@im.bot" {
		t.Fatalf("喂给解析器的 bot_id 不是 DB 值：client=%q", client.BotID())
	}
	if legacy.BotID != "bdf0c1740e0c@im.bot" || legacy.OwnerUserID != "wx-owner-1" {
		t.Fatalf("DB 账号字段没有装进 legacyAccount：%+v", legacy)
	}
	if !strings.Contains(logs.String(), `[start] legacy default account 1 routed via bot "bdf0c1740e0c@im.bot"`) {
		t.Fatalf("启动行没指向 DB bot：%q", logs.String())
	}
	if strings.Contains(logs.String(), `db_bot_id=""`) {
		t.Fatalf("DB 明明有 bot_id 却打出了空值 Warning：%q", logs.String())
	}
}

// P1-23 盲区针（M3）：复盘与主动搭话的发送身份必须取实际发送 client 的 bot。
// DB 字段为零值或干扰值时都不许退回 legacyAccount.BotID（那正是 P1-23 的形状）。
func TestLegacyBotForUsesSenderIdentity(t *testing.T) {
	firstClient := newD1Client("bdf0c1740e0c@im.bot")
	interference := store.Account{ID: legacyDefaultAccountID, BotID: "ffffffffffff@im.bot"}
	runtimes := newRuntimeManager(accountRuntimeServices{})

	if got := legacyBotFor(firstClient, interference, runtimes, legacyDefaultAccountID); got != "bdf0c1740e0c@im.bot" {
		t.Fatalf("默认账号的 bot 没取实际发送身份：%q", got)
	}
	if got := legacyBotFor(firstClient, store.Account{ID: legacyDefaultAccountID}, runtimes, legacyDefaultAccountID); got != "bdf0c1740e0c@im.bot" {
		t.Fatalf("DB bot 为空时退回了零值：%q", got)
	}

	runtimes.items[2] = &boundRuntime{account: store.Account{ID: 2, BotID: "5f419b1fe1f9@im.bot"}, creds: &ilink.Credentials{ILinkBotID: "5f419b1fe1f9@im.bot"}}
	if got := legacyBotFor(firstClient, interference, runtimes, 2); got != "5f419b1fe1f9@im.bot" {
		t.Fatalf("非默认账号没取自身 runtime 凭据：%q", got)
	}
	if got := legacyBotFor(firstClient, interference, newRuntimeManager(accountRuntimeServices{}), 2); got != "" {
		t.Fatalf("非默认账号没有 runtime 时应返回空：%q", got)
	}
}

// P1-23 盲区针（M5）：入站白名单的主人 openid 必须与发送身份同源。
// 方向一：DB 缺主人 ⇒ 取实际发送 bot 那条凭据，不能拿“第一条凭据”。
// 方向二：DB 已给主人 ⇒ 原样保留，不被凭据回落覆盖。
func TestLegacyOwnerUserIDFollowsSender(t *testing.T) {
	account2 := ilink.StoredCredential{Credentials: &ilink.Credentials{ILinkBotID: "c22833d2632c@im.bot", ILinkUserID: "wx-owner-2"}}
	account1 := ilink.StoredCredential{Credentials: &ilink.Credentials{ILinkBotID: "bdf0c1740e0c@im.bot", ILinkUserID: "wx-owner-1"}}
	ordered := []ilink.StoredCredential{account2, account1} // 第一条是账号 2（现网 mtime 形状）
	sender := newD1Client("bdf0c1740e0c@im.bot")
	interference := store.Account{ID: legacyDefaultAccountID, BotID: "ffffffffffff@im.bot"}

	if got := legacyOwnerUserID(interference, ordered, sender); got != "wx-owner-1" {
		t.Fatalf("缺主人时没跟发送身份对号：%q", got)
	}
	withOwner := interference
	withOwner.OwnerUserID = "wx-db-owner"
	if got := legacyOwnerUserID(withOwner, ordered, sender); got != "wx-db-owner" {
		t.Fatalf("DB 主人被凭据回落覆盖：%q", got)
	}
}

// D-6：isManaged=nil 是装配错误，必须拒绝兜底（不许 fail-open）。
func TestResolveCronRouteNilIsManagedRefuses(t *testing.T) {
	firstClient := newD1Client("c22833d2632c@im.bot")
	botClients := map[string]*ilink.Client{"bdf0c1740e0c@im.bot": newD1Client("bdf0c1740e0c@im.bot")}
	legacyAgent := &d1StubAgent{id: "legacy"}
	resolve := resolveCronRoute(context.Background(), firstClient, newRuntimeManager(accountRuntimeServices{}), botClients, nil,
		func(string) agent.Agent { return legacyAgent })

	var logs bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()

	if _, _, ok := resolve("bdf0c1740e0c@im.bot"); ok {
		t.Fatal("isManaged=nil 时不得借 legacy 身份兜底（fail-open）")
	}
	if !strings.Contains(logs.String(), "reason=nil_isManaged") {
		t.Fatalf("拒绝兜底没有 reason 定位字段：%q", logs.String())
	}
}
