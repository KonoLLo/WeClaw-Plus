package account

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/internal/vault"
)

func TestMigrateLegacyAgentsCopiesToAccountOne(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.RegisterAccount("bot-1", "wx-1", "Owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	secretVault, err := vault.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{DefaultAgent: "glm", Agents: map[string]config.AgentConfig{
		"glm":    {Type: "http", Endpoint: "https://open.bigmodel.cn/api/paas/v4/chat/completions", APIKey: "zhipu-key", Model: "glm-free", Models: []string{"glm-free"}},
		"gemini": {Type: "http", Endpoint: "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", APIKey: "gemini-key", Model: "gemini-flash"},
	}}
	result, err := MigrateLegacyAgents(db, secretVault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Copied) != 2 {
		t.Fatalf("copied=%v", result.Copied)
	}
	for _, providerID := range []string{"zhipu", "gemini"} {
		material, ok, err := db.GetAccountSecretRaw(1, providerID)
		if err != nil || !ok {
			t.Fatalf("provider=%s ok=%v err=%v", providerID, ok, err)
		}
		key, err := secretVault.Decrypt(1, providerID, material)
		if err != nil {
			t.Fatal(err)
		}
		if providerID == "zhipu" && key != "zhipu-key" {
			t.Fatalf("zhipu key=%q", key)
		}
		if providerID == "gemini" && key != "gemini-key" {
			t.Fatalf("gemini key=%q", key)
		}
		item, ok, err := db.GetAccountProvider(1, providerID)
		if err != nil || !ok || !item.Enabled {
			t.Fatalf("provider=%#v ok=%v err=%v", item, ok, err)
		}
	}
	selection, ok, err := db.GetAccountModelSelection(1, "zhipu")
	if err != nil || !ok || selection != "glm-free" {
		t.Fatalf("selection=%q ok=%v err=%v", selection, ok, err)
	}
	settings, err := db.GetAccountSettings(1)
	if err != nil || settings.DefaultAgent != "zhipu" {
		t.Fatalf("settings=%#v err=%v", settings, err)
	}
}

func TestMigrateLegacyAgentsIsIdempotent(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.RegisterAccount("bot-1", "wx-1", "Owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	secretVault, err := vault.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Agents: map[string]config.AgentConfig{
		"deepseek": {Type: "http", Endpoint: "https://api.deepseek.com/v1/chat/completions", APIKey: "same", Model: "deepseek-chat"},
	}}
	if _, err := MigrateLegacyAgents(db, secretVault, provider.Default(), cfg, 1); err != nil {
		t.Fatal(err)
	}
	result, err := MigrateLegacyAgents(db, secretVault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Copied) != 0 || len(result.Existing) != 1 {
		t.Fatalf("second migration=%#v", result)
	}
}
