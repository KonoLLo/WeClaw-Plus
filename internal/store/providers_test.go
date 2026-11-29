package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/vault"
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
	secretVault, err := vault.Open(t.TempDir())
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
