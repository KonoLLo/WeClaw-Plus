package cmd

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/internal/vault"
)

func newRuntimeTestManager(t *testing.T) (*runtimeManager, *store.DB, *vault.Vault) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	secretVault, err := vault.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Agents: map[string]config.AgentConfig{
		"gemini": {Type: "http", Endpoint: "https://example.invalid/v1/chat/completions", APIKey: "global-key", Model: "gemini-legacy", SystemPrompt: "legacy persona"},
	}}
	mgr := newRuntimeManager(accountRuntimeServices{cfg: cfg, db: db, secrets: secretVault, catalog: provider.Default()})
	return mgr, db, secretVault
}

func TestLegacyAccountPersonaFallbackCanBeCleared(t *testing.T) {
	mgr, db, _ := newRuntimeTestManager(t)
	mgr.services.cfg.DefaultAgent = "gemini"
	if got := effectiveAccountPersona(mgr.services, legacyDefaultAccountID); got != "legacy persona" {
		t.Fatalf("legacy persona=%q", got)
	}
	if err := db.SetAccountPersona(legacyDefaultAccountID, ""); err != nil {
		t.Fatal(err)
	}
	if got := effectiveAccountPersona(mgr.services, legacyDefaultAccountID); got != "" {
		t.Fatalf("cleared legacy persona=%q", got)
	}
}

func TestAccountAgentConfigNeverFallsBackToGlobalKey(t *testing.T) {
	mgr, db, _ := newRuntimeTestManager(t)
	if _, err := db.RegisterAccount("bot-admin", "wx-admin", "Admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterAccount("bot-new", "wx-new", "New", time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	account, ok, err := db.GetAccountByBotID("bot-new")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if account.ID == legacyDefaultAccountID {
		t.Fatal("expected a non-legacy account id")
	}
	if _, resolved := mgr.accountAgentConfig(account, "gemini"); resolved {
		t.Fatal("unconfigured account must not receive the global fallback agent")
	}
	if got := mgr.createAgent(nil, account, "gemini"); got != nil {
		t.Fatal("unconfigured account must not build an agent")
	}
}

func TestAccountAgentConfigUsesOwnKeyModelAndState(t *testing.T) {
	mgr, db, secretVault := newRuntimeTestManager(t)
	if _, err := db.RegisterAccount("bot-first", "wx-first", "First", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterAccount("bot-new", "wx-new", "New", time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	account, _, err := db.GetAccountByBotID("bot-new")
	if err != nil {
		t.Fatal(err)
	}
	material, err := secretVault.Encrypt(account.ID, "gemini", "account-own-key")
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
	resolved, ok := mgr.accountAgentConfig(account, "gemini")
	if !ok {
		t.Fatal("configured account should resolve an agent config")
	}
	if resolved.APIKey != "account-own-key" {
		t.Fatalf("api key leaked or wrong: %q", resolved.APIKey)
	}
	if resolved.Model != "gemini-own" || resolved.Protocol != provider.ProtocolOpenAI {
		t.Fatalf("resolved=%#v", resolved)
	}
	if resolved.StateKey != "account-2-provider-gemini" {
		t.Fatalf("state key=%q", resolved.StateKey)
	}
	if resolved.SystemPrompt != "" {
		t.Fatalf("new account inherited legacy persona: %q", resolved.SystemPrompt)
	}
	if err := db.SetAccountPersona(account.ID, "说话简洁。"); err != nil {
		t.Fatal(err)
	}
	resolved, ok = mgr.accountAgentConfig(account, "gemini")
	if !ok || resolved.SystemPrompt != "说话简洁。" {
		t.Fatalf("custom persona not applied: %#v ok=%v", resolved, ok)
	}
	if err := db.SetAccountPersona(account.ID, ""); err != nil {
		t.Fatal(err)
	}
	resolved, ok = mgr.accountAgentConfig(account, "gemini")
	if !ok || resolved.SystemPrompt != "" {
		t.Fatalf("cleared persona should stay empty: %#v ok=%v", resolved, ok)
	}
	metas := accountAgentMetas(mgr.services, account)
	if len(metas) != 1 || metas[0].Model != "gemini-own" {
		t.Fatalf("metas=%#v", metas)
	}
}
