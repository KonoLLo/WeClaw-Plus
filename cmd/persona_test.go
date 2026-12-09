package main

// 批 8 R9：人设单构造点断言。
//
// 目标不变式：一个人设值从存储读进来后，**只有一个地方**决定最终塞给 agent 的
// system prompt —— withAccountPersona（cmd/account_runtime.go）。
//
// ⚠ A10 形状防御（批 9 §10.2 抓到的静默漏接）：夹具必须给**非零可区分值**，
// 且断言必须是**值断言**。若人设为空或与全局 config 相同，摘掉唯一构造点
// 测试仍会绿。

import (
	"context"
	"reflect"
	"testing"
	"unsafe"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// personaOfAgent 读出 agent 实际持有的人设（systemPrompt 是未导出字段）。
func personaOfAgent(t *testing.T, ag agent.Agent) string {
	t.Helper()
	h, ok := ag.(*agent.HTTPAgent)
	if !ok {
		t.Fatalf("期望 *agent.HTTPAgent，实际 %T", ag)
	}
	v := reflect.ValueOf(h).Elem().FieldByName("systemPrompt")
	if !v.IsValid() {
		t.Fatal("agent.HTTPAgent 无 systemPrompt 字段（结构已变，本测试需同步）")
	}
	return reflect.NewAt(v.Type(), unsafe.Pointer(v.UnsafeAddr())).Elem().String()
}

// TestPersonaSingleConstructionPointAccount 钉住账号路径的人设生效值。
//
// 摘掉 withAccountPersona 里的 `agCfg.SystemPrompt = persona` ⇒ 本测试必红
// （这是 R9 的核心摘线针：唯一构造点断开 ⇒ 实发 system 段缺人设）。
func TestPersonaSingleConstructionPointAccount(t *testing.T) {
	services, account := newWiringServices(t)
	mgr := newRuntimeManager(services)

	// 夹具：账号级人设必须是**非空且与全局 config 人设不同**的字面量。
	const wantPersona = "账号级人设-应优先" // newWiringServices 已写入（wire_test.go）
	if err := services.db.SetAccountPersona(account.ID, wantPersona); err != nil {
		t.Fatalf("seed persona: %v", err)
	}
	if global := services.cfg.Agents["gemini"].SystemPrompt; global == wantPersona {
		t.Fatalf("夹具必须让账号人设与全局 config 人设不同，否则摘线仍绿（全局=%q）", global)
	}

	ag := mgr.createAgent(context.Background(), account, "gemini")
	if ag == nil {
		t.Fatal("createAgent 返回 nil")
	}
	if got := personaOfAgent(t, ag); got != wantPersona {
		t.Fatalf("账号路径人设生效值不符：实际 %q，期望 %q", got, wantPersona)
	}
}

// TestPersonaSingleConstructionPointLegacy 钉住 legacy factory 真正创建出来的
// agent 拿到的是账号人设。
//
// ⚠ 批 8 摘线实测：原版本只比较 accountPersona() 的返回值，**根本没走 wireDeps
// 的 factory** ⇒ 摘掉 legacy 传参测试仍绿（与批 9 §5-② 同形）。本版本通过
// handler.GetAgent 真正触发 factory。
func TestPersonaSingleConstructionPointLegacy(t *testing.T) {
	services, account := newWiringServices(t)
	const wantPersona = "账号级人设-legacy"
	if err := services.db.SetAccountPersona(legacyDefaultAccountID, wantPersona); err != nil {
		t.Fatalf("seed persona: %v", err)
	}
	if wantPersona == services.cfg.Agents["gemini"].SystemPrompt {
		t.Fatal("夹具必须让账号人设与全局 config 人设不同（A10），否则摘线仍绿")
	}

	deps, err := wireDeps(context.Background(), services.cfg,
		func(func()) error { return nil },
		&accountRuntimeServices{db: services.db, secrets: services.secrets, catalog: services.catalog},
		&store.Account{ID: legacyDefaultAccountID})
	if err != nil {
		t.Fatalf("wireDeps: %v", err)
	}
	ag, err := deps.handler.GetAgent(context.Background(), "gemini")
	if err != nil || ag == nil {
		t.Fatalf("GetAgent 失败：ag=%v err=%v", ag, err)
	}
	if got := personaOfAgent(t, ag); got != wantPersona {
		t.Fatalf("legacy factory 的人设生效值不符：实际 %q，期望 %q", got, wantPersona)
	}
	_ = account
}

// TestPersonaNotSetKeepsGlobalFallback 钉住 persona_set=0 的**现状语义不得改**。
//
// 实测现状（收口前后一致）：夹具账号没有账号级 provider 配置 ⇒ accountAgentConfigFor
// 返回 false ⇒ 主账号走 createAgentByNameWithCwd 读 baseCfg.Agents ⇒
// `withAccountPersona(agCfg, "", false)` 原样返回 ⇒ **保留全局 config 的人设**。
// 这就是队长点名的「persona_set=0 走全局 config 的 legacy 兜底」，改它等于改用户体验。
//
// ⚠ 未覆盖的另一半（未验证，见阶段文档）：**有账号级 provider** 时 persona_set=0 ⇒
// 走 accountAgentConfigFor，cfg 新建且不含 SystemPrompt ⇒ 整段没有 system 段
// （台账 §17.10 结论）。本批未构造账号级 provider 夹具，该分支**未实测**。
func TestPersonaNotSetKeepsGlobalFallback(t *testing.T) {
	services, account := newWiringServices(t)
	if _, err := services.db.SQL().Exec(
		`UPDATE account_settings SET persona_set=0, persona='' WHERE account_id=?`, account.ID); err != nil {
		t.Fatalf("置 persona_set=0 失败：%v", err)
	}
	settings, err := services.db.GetAccountSettings(account.ID)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if settings.PersonaSet {
		t.Fatal("夹具未能把 persona_set 置 0，本测试失去意义")
	}
	globalPersona := services.cfg.Agents["gemini"].SystemPrompt
	if globalPersona == "" {
		t.Fatal("夹具的全局 config 人设为空，本测试失去意义（A10：零值与未传同形）")
	}
	mgr := newRuntimeManager(services)
	ag := mgr.createAgent(context.Background(), account, "gemini")
	if ag == nil {
		t.Fatal("createAgent 返回 nil")
	}
	if got := personaOfAgent(t, ag); got != globalPersona {
		t.Fatalf("persona_set=0 必须保留全局 config 人设（legacy 兜底）：实际 %q，期望 %q", got, globalPersona)
	}
}

// TestWithAccountPersonaIsTheOnlyWriter 直接钉住唯一写入点的语义：
// set==false ⇒ 原样返回（保留全局 legacy 兜底）；set==true ⇒ 覆写。
func TestWithAccountPersonaIsTheOnlyWriter(t *testing.T) {
	const globalPersona = "全局-config-人设"
	const accountPersonaValue = "账号级人设-R9"

	base := config.AgentConfig{SystemPrompt: globalPersona, Model: "m"}

	// set==false：保留原有 SystemPrompt（现状语义）
	got := withAccountPersona(base, accountPersonaValue, false)
	if got.SystemPrompt != globalPersona {
		t.Fatalf("set=false 必须保留原 SystemPrompt：实际 %q，期望 %q", got.SystemPrompt, globalPersona)
	}
	// set==true：覆写
	got = withAccountPersona(base, accountPersonaValue, true)
	if got.SystemPrompt != accountPersonaValue {
		t.Fatalf("set=true 必须写入账号人设：实际 %q，期望 %q", got.SystemPrompt, accountPersonaValue)
	}
	// 纯函数：不得改到入参
	if base.SystemPrompt != globalPersona {
		t.Fatalf("withAccountPersona 改到了入参：%q", base.SystemPrompt)
	}
}

// TestBaseCfgAgentsNeverPatched 钉住「整体覆写 cfg.Agents」这个旧构造点已消失：
// 收口后 baseCfg.Agents 保持全局 config 的原值，人设只在消费点写入。
func TestBaseCfgAgentsNeverPatched(t *testing.T) {
	services, account := newWiringServices(t)
	const wantPersona = "账号级人设-应优先"
	if err := services.db.SetAccountPersona(account.ID, wantPersona); err != nil {
		t.Fatalf("seed persona: %v", err)
	}
	globalPersona := services.cfg.Agents["gemini"].SystemPrompt
	baseCfg, err := accountAgentBaseConfig(services.cfg, account.ID, account.IsAdmin)
	if err != nil {
		t.Fatalf("baseCfg: %v", err)
	}
	// 收口前这里会被 applyAccountPersonaConfig 全量覆写成账号人设。
	if got := baseCfg.Agents["gemini"].SystemPrompt; got != globalPersona {
		t.Fatalf("baseCfg.Agents 不得被整体覆写：实际 %q，期望保留全局 %q", got, globalPersona)
	}
	// 但消费点仍必须拿到账号人设。
	mgr := newRuntimeManager(services)
	ag := mgr.createAgent(context.Background(), account, "gemini")
	if ag == nil {
		t.Fatal("createAgent 返回 nil")
	}
	if got := personaOfAgent(t, ag); got != wantPersona {
		t.Fatalf("消费点必须拿到账号人设：实际 %q，期望 %q", got, wantPersona)
	}
}

// TestPersonaAppliesToFallbackAgents 钉住 fallback agent 也走唯一写入点。
//
// 批 8 摘线实测：夹具原本没有 FallbackAgents ⇒ 摘掉 fallback 那行测试仍绿
// （结构性不可达）。本测试自带 fallback 夹具，让那条接线可被覆盖。
func TestPersonaAppliesToFallbackAgents(t *testing.T) {
	services, _ := newWiringServices(t)
	const wantPersona = "账号级人设-fallback"
	if err := services.db.SetAccountPersona(1, wantPersona); err != nil {
		t.Fatalf("seed persona: %v", err)
	}

	cfg := &config.Config{
		Agents: map[string]config.AgentConfig{
			"gemini": {
				Type: "http", Endpoint: "https://example.invalid/a", APIKey: "k", Model: "m",
				FallbackAgents: []string{"glm"},
			},
			"glm": {
				Type: "http", Endpoint: "https://example.invalid/b", APIKey: "k2", Model: "m2",
				SystemPrompt: "全局-fallback-人设",
			},
		},
	}

	ag := createAgentByNameWithCwd(context.Background(), cfg, "gemini", "", nil, wantPersona, true, legacyDefaultAccountID, nil, "")
	if ag == nil {
		t.Fatal("createAgentByNameWithCwd 返回 nil")
	}
	// RoutingAgent 内部持有 primary 与 fallbacks；逐个断言人设。
	routing, ok := ag.(*agent.RoutingAgent)
	if !ok {
		t.Fatalf("期望 *agent.RoutingAgent（配了 FallbackAgents），实际 %T", ag)
	}
	// primary / fallbacks 是未导出字段，用 reflect 读（与 personaOfAgent 同手法）。
	rv := reflect.ValueOf(routing).Elem()
	primaryField := reflect.NewAt(rv.FieldByName("primary").Type(),
		unsafe.Pointer(rv.FieldByName("primary").UnsafeAddr())).Elem()
	primary, _ := primaryField.Interface().(*agent.HTTPAgent)
	if primary == nil {
		t.Fatal("RoutingAgent.primary 为 nil")
	}
	if got := personaOfAgent(t, primary); got != wantPersona {
		t.Fatalf("primary 人设不符：实际 %q，期望 %q", got, wantPersona)
	}
	fbField := reflect.NewAt(rv.FieldByName("fallbacks").Type(),
		unsafe.Pointer(rv.FieldByName("fallbacks").UnsafeAddr())).Elem()
	fallbacks, _ := fbField.Interface().(map[string]*agent.HTTPAgent)
	if len(fallbacks) == 0 {
		t.Fatal("夹具的 fallbacks 为空，本测试失去意义（摘线仍绿）")
	}
	for name, fb := range fallbacks {
		if got := personaOfAgent(t, fb); got != wantPersona {
			t.Fatalf("fallback %q 人设不符：实际 %q，期望 %q", name, got, wantPersona)
		}
	}
}

// TestPersonaOnAccountProviderBranch 钉住**账号级 provider 分支**的人设写入。
//
// 批 8 摘线实测：夹具原本没有账号级 provider ⇒ accountAgentConfigFor 返回 false
// ⇒ 摘掉 `cfg = withAccountPersona(cfg, persona, set)` 测试仍绿（结构性不可达，
// 与批 9 §10.2 的 L1b 同形）。本测试自带 provider + 密钥 + 模型选择夹具。
func TestPersonaOnAccountProviderBranch(t *testing.T) {
	services, account := newWiringServices(t)
	const wantPersona = "账号级人设-provider分支"
	if err := services.db.SetAccountPersona(account.ID, wantPersona); err != nil {
		t.Fatalf("seed persona: %v", err)
	}
	if _, err := services.db.UpsertAccountProvider(account.ID, "gemini",
		"https://example.invalid/acct", "openai", true); err != nil {
		t.Fatalf("upsert provider: %v", err)
	}
	material, err := services.secrets.Encrypt(account.ID, "gemini", "test-key")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if err := services.db.SetAccountSecret(account.ID, "gemini", material); err != nil {
		t.Fatalf("set secret: %v", err)
	}
	if err := services.db.SetAccountModelSelection(account.ID, "gemini", "gemini-flash"); err != nil {
		t.Fatalf("set model: %v", err)
	}

	cfg, ok := accountAgentConfigFor(services, account, "gemini")
	if !ok {
		t.Fatal("夹具未能让 accountAgentConfigFor 返回 ok，本测试失去意义（摘线仍绿）")
	}
	if cfg.SystemPrompt != wantPersona {
		t.Fatalf("账号 provider 分支人设不符：实际 %q，期望 %q", cfg.SystemPrompt, wantPersona)
	}
}

// TestPersonaNotSetWithAccountProvider 钉住「有账号级 provider 且 persona_set=0」
// 的**现状事实**：该账号整段没有 system 段（台账 §17.10）。
//
// ⚠ 批 8 补件五：**只钉现状，不得顺手给账号引入全局回落**——
// 那属产品口径（P0-9 / R7 线），由队长另批交用户拍。
func TestPersonaNotSetWithAccountProvider(t *testing.T) {
	services, account := newWiringServices(t)
	if _, err := services.db.UpsertAccountProvider(account.ID, "gemini",
		"https://example.invalid/acct", "openai", true); err != nil {
		t.Fatalf("upsert provider: %v", err)
	}
	material, err := services.secrets.Encrypt(account.ID, "gemini", "test-key")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if err := services.db.SetAccountSecret(account.ID, "gemini", material); err != nil {
		t.Fatalf("set secret: %v", err)
	}
	if err := services.db.SetAccountModelSelection(account.ID, "gemini", "gemini-flash"); err != nil {
		t.Fatalf("set model: %v", err)
	}
	if _, err := services.db.SQL().Exec(
		`UPDATE account_settings SET persona_set=0, persona='' WHERE account_id=?`, account.ID); err != nil {
		t.Fatalf("置 persona_set=0 失败：%v", err)
	}
	settings, err := services.db.GetAccountSettings(account.ID)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if settings.PersonaSet {
		t.Fatal("夹具未能把 persona_set 置 0，本测试失去意义")
	}

	// 账号级 provider 分支必须真的被走到（否则本测试测的是另一条路）。
	if _, ok := accountAgentConfigFor(services, account, "gemini"); !ok {
		t.Fatal("夹具未能让 accountAgentConfigFor 返回 ok，本测试失去意义")
	}

	mgr := newRuntimeManager(services)
	ag := mgr.createAgent(context.Background(), account, "gemini")
	if ag == nil {
		t.Fatal("createAgent 返回 nil")
	}
	if got := personaOfAgent(t, ag); got != "" {
		t.Fatalf("有账号级 provider 且 persona_set=0 的现状是整段没有 system 段，实际 systemPrompt=%q", got)
	}
}
