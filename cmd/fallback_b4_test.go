package main

// B4-①：空 fallback 不许静默——两个方向各一根针（摘掉日志必红／有 fallback 时不出现防噪）。
// B4-② 的跨账号借 Key 反例沿用既有 TestAccountAgentConfigNeverFallsBackToGlobalKey
// （正对照 TestAccountAgentConfigUsesOwnKeyModelAndState），本文件只补"账号路径也会打这行"。

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/provider"
)

func b4HTTPCfg() *config.Config {
	return &config.Config{Agents: map[string]config.AgentConfig{
		"gemini": {Type: "http", Endpoint: "https://example.invalid/v1/chat/completions", APIKey: "k1", Model: "m1"},
		"glm":    {Type: "http", Endpoint: "https://example.invalid/v1/chat/completions", APIKey: "k2", Model: "m2"},
	}}
}

func TestB4NoFallbackLineWhenEmpty(t *testing.T) {
	seen := captureLog(t)
	ag := createAgentByNameWithCwd(context.Background(), b4HTTPCfg(), "gemini", "", nil, "", false, legacyDefaultAccountID, nil, "")
	if ag == nil {
		t.Fatal("夹具本身不成立：gemini 没构造出 agent")
	}
	want := `[agent] no fallback configured (agent="gemini", account_id=1, providers=2)`
	if !strings.Contains(seen(), want) {
		t.Fatalf("空 fallback 必须留一行可 grep 的账；要 %q，实得：\n%s", want, seen())
	}
}

func TestB4NoFallbackLineSilentWhenFallbackExists(t *testing.T) {
	seen := captureLog(t)
	cfg := b4HTTPCfg()
	primary := cfg.Agents["gemini"]
	primary.FallbackAgents = []string{"glm"}
	cfg.Agents["gemini"] = primary
	if ag := createAgentByNameWithCwd(context.Background(), cfg, "gemini", "", nil, "", false, legacyDefaultAccountID, nil, ""); ag == nil {
		t.Fatal("夹具本身不成立：带 fallback 的 gemini 没构造出 agent")
	}
	logs := seen()
	if strings.Contains(logs, "no fallback configured") {
		t.Fatalf("有可用 fallback 时这行不许出现（否则变成噪音）：\n%s", logs)
	}
	if !strings.Contains(logs, `[agent] model fallback routing enabled for "gemini": [glm]`) {
		t.Fatalf("反向前提不成立：启用行没打出来：\n%s", logs)
	}
}

// 账号路径（DB provider）同样要能回答"谁在单点裸跑"：这行的 account_id 必须是该账号。
func TestB4NoFallbackLineOnAccountPath(t *testing.T) {
	skipIfNotRoot(t)
	seen := captureLog(t)
	mgr, db, secretVault := newRuntimeTestManager(t)
	if _, err := db.RegisterAccount("bot-admin", "wx-admin", "Admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterAccount("bot-two", "wx-two", "Two", time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	account, _, err := db.GetAccountByBotID("bot-two")
	if err != nil {
		t.Fatal(err)
	}
	material, err := secretVault.Encrypt(account.ID, "gemini", "own-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountSecret(account.ID, "gemini", material); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertAccountProvider(account.ID, "gemini", "https://example.test/v1/chat/completions", provider.ProtocolOpenAI, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddAccountModel(account.ID, "gemini", "gemini-own", "Gemini Own", "manual"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountModelSelection(account.ID, "gemini", "gemini-own"); err != nil {
		t.Fatal(err)
	}
	if ag := mgr.createAgent(context.Background(), account, "gemini"); ag == nil {
		t.Fatal("夹具本身不成立：已配置账号没构造出 agent")
	}
	want := `[agent] no fallback configured (agent="gemini", account_id=` + strconv.FormatInt(account.ID, 10) + `, providers=1)`
	if !strings.Contains(seen(), want) {
		t.Fatalf("账号路径必须打同一行、且 account_id 归该账号；要 %q，实得：\n%s", want, seen())
	}
}
