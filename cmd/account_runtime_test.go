package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/secrets"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func newRuntimeTestManager(t *testing.T) (*runtimeManager, *store.DB, *secrets.Vault) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	secretVault, err := secrets.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Agents: map[string]config.AgentConfig{
		"gemini": {Type: "http", Endpoint: "https://example.invalid/v1/chat/completions", APIKey: "global-key", Model: "gemini-legacy", SystemPrompt: "legacy persona"},
	}}
	mgr := newRuntimeManager(accountRuntimeServices{cfg: cfg, db: db, secrets: secretVault, catalog: provider.Default()})
	return mgr, db, secretVault
}

func TestLegacyAccountPersonaComesFromAccountSettingsOnly(t *testing.T) {
	mgr, db, _ := newRuntimeTestManager(t)
	mgr.services.cfg.DefaultAgent = "gemini"
	if got := effectiveAccountPersona(mgr.services, legacyDefaultAccountID); got != "" {
		t.Fatalf("config prompt must not leak into persona: %q", got)
	}
	if err := db.SetAccountPersona(legacyDefaultAccountID, "account persona"); err != nil {
		t.Fatal(err)
	}
	if got := effectiveAccountPersona(mgr.services, legacyDefaultAccountID); got != "account persona" {
		t.Fatalf("account persona=%q", got)
	}
	if err := db.SetAccountPersona(legacyDefaultAccountID, ""); err != nil {
		t.Fatal(err)
	}
	if got := effectiveAccountPersona(mgr.services, legacyDefaultAccountID); got != "" {
		t.Fatalf("cleared persona=%q", got)
	}
}

func TestMigrateLegacyPersonaSeedsOnce(t *testing.T) {
	mgr, db, _ := newRuntimeTestManager(t)
	mgr.services.cfg.DefaultAgent = "gemini"
	migrateLegacyPersona(db, mgr.services.cfg, legacyDefaultAccountID)
	settings, err := db.GetAccountSettings(legacyDefaultAccountID)
	if err != nil || !settings.PersonaSet || settings.Persona != "legacy persona" {
		t.Fatalf("migrated persona=%#v err=%v", settings, err)
	}
	if err := db.SetAccountPersona(legacyDefaultAccountID, ""); err != nil {
		t.Fatal(err)
	}
	migrateLegacyPersona(db, mgr.services.cfg, legacyDefaultAccountID)
	settings, err = db.GetAccountSettings(legacyDefaultAccountID)
	if err != nil || !settings.PersonaSet || settings.Persona != "" {
		t.Fatalf("cleared persona must not be re-seeded: %#v err=%v", settings, err)
	}
}

func TestLegacyProviderPersonaComesFromAccountSettingsOnly(t *testing.T) {
	mgr, db, secretVault := newRuntimeTestManager(t)
	account, ok, err := db.GetAccount(legacyDefaultAccountID)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	material, err := secretVault.Encrypt(account.ID, "custom", "custom-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountSecret(account.ID, "custom", material); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertAccountProvider(account.ID, "custom", "https://example.invalid/v1/chat/completions", provider.ProtocolOpenAI, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddAccountModel(account.ID, "custom", "free-model", "Free", "manual"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountModelSelection(account.ID, "custom", "free-model"); err != nil {
		t.Fatal(err)
	}
	resolved, ok := mgr.accountAgentConfig(account, "custom")
	if !ok {
		t.Fatal("configured legacy provider should resolve")
	}
	if resolved.SystemPrompt != "" {
		t.Fatalf("config gemini prompt leaked into custom provider: %q", resolved.SystemPrompt)
	}
	if err := db.SetAccountPersona(account.ID, "账号人设"); err != nil {
		t.Fatal(err)
	}
	resolved, ok = mgr.accountAgentConfig(account, "custom")
	if !ok || resolved.SystemPrompt != "账号人设" {
		t.Fatalf("account persona not applied to custom provider: %#v ok=%v", resolved, ok)
	}
	metas := accountAgentMetas(mgr.services, account)
	if len(metas) != 1 || metas[0].Name != "custom" || metas[0].Model != "free-model" {
		t.Fatalf("metas=%#v", metas)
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
