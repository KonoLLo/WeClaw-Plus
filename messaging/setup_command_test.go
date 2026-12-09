package messaging

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/secrets"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func newSetupStore(t *testing.T) (*store.DB, *secrets.Vault) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	secretVault, err := secrets.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return db, secretVault
}

func TestSetupDraftStateIdentifiesSecretsAndContendedAccess(t *testing.T) {
	h := NewHandler(nil, nil)
	userID := h.dataUser("owner")
	if active, secret := h.setupDraftState(userID); active || secret {
		t.Fatalf("empty draft active=%v secret=%v", active, secret)
	}
	h.saveSetupDraft(userID, &setupDraft{step: setupStepEndpoint})
	if active, secret := h.setupDraftState(userID); !active || secret {
		t.Fatalf("endpoint draft active=%v secret=%v", active, secret)
	}
	h.saveSetupDraft(userID, &setupDraft{step: setupStepKey})
	if active, secret := h.setupDraftState(userID); !active || !secret {
		t.Fatalf("key draft active=%v secret=%v", active, secret)
	}
	h.setupMu.Lock()
	if active, secret := h.setupDraftState(userID); !active || !secret {
		t.Fatalf("contended access must fail closed: active=%v secret=%v", active, secret)
	}
	h.setupMu.Unlock()
}

func TestParseSetupModelChoicesMultiple(t *testing.T) {
	models := []provider.Model{
		{ID: "glm-4.7-flash", DisplayName: "GLM 4.7"},
		{ID: "glm-4.5-flash", DisplayName: "GLM 4.5"},
	}
	choices, invalid := parseSetupModelChoices("1, manual-model，glm-4.7-flash\n999", models)
	if len(choices) != 2 {
		t.Fatalf("choices = %+v", choices)
	}
	if choices[0].id != "glm-4.7-flash" || choices[0].source != "discovered" {
		t.Fatalf("first choice = %+v", choices[0])
	}
	if choices[1].id != "manual-model" || choices[1].source != "manual" {
		t.Fatalf("second choice = %+v", choices[1])
	}
	if len(invalid) != 1 || invalid[0] != "999" {
		t.Fatalf("invalid = %v", invalid)
	}
}

func TestMatchSetupProvider(t *testing.T) {
	catalog := provider.Default()
	entries := catalog.List()
	if len(entries) < 4 {
		t.Fatalf("catalog too small: %d", len(entries))
	}
	if got, ok := matchSetupProvider(catalog, "2"); !ok || got.ID != entries[1].ID {
		t.Fatalf("number match=%#v ok=%v", got, ok)
	}
	if _, ok := matchSetupProvider(catalog, "999"); ok {
		t.Fatal("out-of-range numbers must not match")
	}
	if got, ok := matchSetupProvider(catalog, entries[0].ID); !ok || got.ID != entries[0].ID {
		t.Fatalf("id match=%#v ok=%v", got, ok)
	}
	if got, ok := matchSetupProvider(catalog, entries[0].DisplayName); !ok || got.ID != entries[0].ID {
		t.Fatalf("display match=%#v ok=%v", got, ok)
	}
	if len(entries[0].Aliases) > 0 {
		alias := strings.TrimSpace(entries[0].Aliases[0])
		if got, ok := matchSetupProvider(catalog, alias); !ok || got.ID != entries[0].ID {
			t.Fatalf("alias match=%#v ok=%v", got, ok)
		}
	}
	if _, ok := matchSetupProvider(catalog, "不存在的服务商"); ok {
		t.Fatal("unknown provider must not match")
	}
}

func TestAccountSetupSaveKeyIsScopedToAccount(t *testing.T) {
	db, secretVault := newSetupStore(t)
	first, err := db.RegisterAccount("bot-1", "wx-1", "一号", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.RegisterAccount("bot-2", "wx-2", "二号", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	setup := &AccountSetup{DB: db, Vault: secretVault, Catalog: provider.Default(), AccountID: first.ID, Owner: "wx-1"}
	entry, endpoint, err := setup.saveKey("deepseek", "", "sk-abcdefghijklmnopqrstuvwxyz")
	if err != nil {
		t.Fatal(err)
	}
	if entry.ID != "deepseek" {
		t.Fatalf("entry=%#v", entry)
	}
	if !strings.HasPrefix(endpoint, "https://") || !strings.HasSuffix(endpoint, "/chat/completions") {
		t.Fatalf("endpoint=%q", endpoint)
	}
	stored, ok, err := db.GetAccountProvider(first.ID, "deepseek")
	if err != nil || !ok || stored.Endpoint != endpoint {
		t.Fatalf("stored=%#v ok=%v err=%v", stored, ok, err)
	}
	raw, ok, err := db.GetAccountSecretRaw(first.ID, "deepseek")
	if err != nil || !ok {
		t.Fatalf("secret ok=%v err=%v", ok, err)
	}
	decrypted, err := secretVault.Decrypt(first.ID, "deepseek", raw)
	if err != nil || decrypted != "sk-abcdefghijklmnopqrstuvwxyz" {
		t.Fatalf("decrypt=%q err=%v", decrypted, err)
	}

	other := &AccountSetup{DB: db, Vault: secretVault, Catalog: provider.Default(), AccountID: second.ID, Owner: "wx-2"}
	_, _, err = other.saveKey("deepseek", "", "sk-abcdefghijklmnopqrstuvwxyz")
	var reuse *store.SecretReuseError
	if !errors.As(err, &reuse) {
		t.Fatalf("shared key must be rejected across accounts, got %v", err)
	}
	if _, _, err := other.saveKey("deepseek", "", "sk-0987654321zyxwvutsrqponm"); err != nil {
		t.Fatalf("distinct key should save: %v", err)
	}
}

func TestSetupDraftExpires(t *testing.T) {
	h := NewHandler(nil, nil)
	h.SetAccountID(2)
	userID := h.dataUser("wx-1")
	h.saveSetupDraft(userID, &setupDraft{step: setupStepKey})
	if _, ok := h.setupDraft(userID); !ok {
		t.Fatal("fresh draft should be active")
	}
	if _, ok := h.setupDraft(h.dataUser("wx-2")); ok {
		t.Fatal("another user must not see this draft")
	}
	h.setupDrafts.Store(userID, &setupDraft{step: setupStepKey, expires: time.Now().Add(-time.Minute)})
	if _, ok := h.setupDraft(userID); ok {
		t.Fatal("expired draft must be dropped")
	}
}

func TestHandleSetupWithoutConfigurationDoesNotSwallowChat(t *testing.T) {
	h := NewHandler(nil, nil)
	if h.handleSetupCommand(nil, nil, ilink.WeixinMessage{FromUserID: "wx-1"}, "随便聊点什么", "") {
		t.Fatal("plain chat must reach the agent when setup is unavailable")
	}
}
