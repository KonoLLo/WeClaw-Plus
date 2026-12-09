package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/secrets"
)

func TestAccountProviderAndSecretIsolation(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.RegisterAccount("bot-a", "wx-a", "A", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterAccount("bot-b", "wx-b", "B", time.Now()); err != nil {
		t.Fatal(err)
	}
	secretVault, err := secrets.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	material, err := secretVault.Encrypt(1, "gemini", "shared-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountSecret(1, "gemini", material); err != nil {
		t.Fatal(err)
	}
	sameAccountOtherProvider, err := secretVault.Encrypt(1, "openai", "shared-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountSecret(1, "openai", sameAccountOtherProvider); err != nil {
		t.Fatalf("same account should be able to reuse a key across providers: %v", err)
	}
	if _, err := db.UpsertAccountProvider(1, "gemini", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", "openai", true); err != nil {
		t.Fatal(err)
	}
	other, err := secretVault.Encrypt(2, "gemini", "shared-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountSecret(2, "gemini", other); err == nil {
		t.Fatal("same API key must not be reusable across accounts")
	}

	stored, ok, err := db.GetAccountSecretRaw(1, "gemini")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	plain, err := secretVault.Decrypt(1, "gemini", stored)
	if err != nil || plain != "shared-key" {
		t.Fatalf("plain=%q err=%v", plain, err)
	}
	if _, ok, err := db.GetAccountSecretRaw(2, "gemini"); err != nil || ok {
		t.Fatalf("account 2 leaked account 1 secret: ok=%v err=%v", ok, err)
	}
}

func TestAccountModelPersistence(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.AddAccountModel(1, "zhipu", "glm-free-1", "免费一号", "manual"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddAccountModel(1, "zhipu", "glm-free-1", "免费一号改", "discovered"); err != nil {
		t.Fatal(err)
	}
	models, err := db.ListAccountModels(1, "zhipu")
	if err != nil || len(models) != 1 {
		t.Fatalf("models=%#v err=%v", models, err)
	}
	if models[0].Source != "discovered" || models[0].DisplayName != "免费一号改" {
		t.Fatalf("unexpected model=%#v", models[0])
	}
	if err := db.SetAccountModelSelection(1, "zhipu", "glm-free-1"); err != nil {
		t.Fatal(err)
	}
	selection, ok, err := db.GetAccountModelSelection(1, "zhipu")
	if err != nil || !ok || selection != "glm-free-1" {
		t.Fatalf("selection=%q ok=%v err=%v", selection, ok, err)
	}
	if err := db.RemoveAccountModel(1, "zhipu", "glm-free-1"); err != nil {
		t.Fatal(err)
	}
	_, ok, err = db.GetAccountModelSelection(1, "zhipu")
	if err != nil || ok {
		t.Fatalf("selection should be removed: ok=%v err=%v", ok, err)
	}
}

func TestAdminTransferRevokesOldAdminFeatures(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	first, err := db.RegisterAccount("bot-1", "wx-1", "First", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetAdminAccount(first.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountFeatures(first.ID, true, true, true); err != nil {
		t.Fatal(err)
	}

	second, err := db.RegisterAccount("bot-2", "wx-2", "Second", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetAdminAccount(second.ID, nil); err != nil {
		t.Fatal(err)
	}

	oldSettings, err := db.GetAccountSettings(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if oldSettings.ImageEnabled || oldSettings.VideoEnabled || oldSettings.VibeEnabled {
		t.Fatalf("demoted admin kept feature flags: %#v", oldSettings)
	}
	newSettings, err := db.GetAccountSettings(second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !newSettings.ImageEnabled || !newSettings.VideoEnabled || !newSettings.VibeEnabled {
		t.Fatalf("new admin missing default features: %#v", newSettings)
	}
}

func TestSetAccountDefaultAgentKeepsAdminFeatureDefaults(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	admin, err := db.RegisterAccount("bot-admin", "wx-admin", "Admin", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetAdminAccount(admin.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountDefaultAgent(admin.ID, "gemini"); err != nil {
		t.Fatal(err)
	}
	settings, err := db.GetAccountSettings(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.ImageEnabled || !settings.VideoEnabled || !settings.VibeEnabled {
		t.Fatalf("admin defaults lost after setting agent: %#v", settings)
	}

	ordinary, err := db.RegisterAccount("bot-user", "wx-user", "User", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountDefaultAgent(ordinary.ID, "gemini"); err != nil {
		t.Fatal(err)
	}
	settings, err = db.GetAccountSettings(ordinary.ID)
	if err != nil {
		t.Fatal(err)
	}
	if settings.ImageEnabled || settings.VideoEnabled || settings.VibeEnabled {
		t.Fatalf("ordinary account must default to disabled features: %#v", settings)
	}
}
