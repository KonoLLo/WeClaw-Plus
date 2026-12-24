package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/envcheck"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/spf13/cobra"
)

func TestWizardDoesNotTreatLegacyHTTPKeyAsAuthority(t *testing.T) {
	cfg := &config.Config{Agents: map[string]config.AgentConfig{"legacy": {Type: "http", APIKey: "fixture-stale-key"}}}
	if hasChatAgent(cfg) {
		t.Fatal("legacy config key was treated as a configured account")
	}
}

func TestWizardDoesNotWriteNewPlaintextKeys(t *testing.T) {
	fakeHome(t)
	originalFG := foregroundFlag
	t.Cleanup(func() { foregroundFlag = originalFG })
	cfg := &config.Config{Agents: map[string]config.AgentConfig{}}
	var out bytes.Buffer
	err := runWizardFlow(cfg, envFixOptions{}, wizardFlowDeps{
		EnvInput: func(*config.Config) (envcheck.Input, func()) { return b6Input(b6Host(true)), nil },
		Fix:      envFixDeps{Out: &out, Choose: func(envcheck.Row) fixChoice { return choiceSkip }, Apply: func(envcheck.Item, envcheck.Input) error { t.Fatal("unexpected environment write"); return nil }},
		Stdin:    strings.NewReader("fixture-not-a-real-key\nfixture-other-key\n"),
		Start:    func(*cobra.Command, []string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range cfg.Agents {
		if agent.APIKey != "" {
			t.Fatal("wizard wrote plaintext key into config")
		}
	}
	path, _ := config.ConfigPath()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("wizard created a legacy key config: %v", err)
	}
}

func TestInstallerDoesNotStartOrClaimLogin(t *testing.T) {
	b, err := os.ReadFile("../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	if strings.Contains(script, `&& $SYSRUN systemctl enable --now weclaw; then`) {
		t.Error("installer starts systemd before explicit login")
	}
	if strings.Contains(script, "刚才扫码登录") {
		t.Error("installer falsely assumes login has completed")
	}
}

func TestWizardAccountConfigurationChecksEnabledProviderKeyAndModel(t *testing.T) {
	services, id := newKeyAuthorityFixture(t)
	db := services.db
	assertStatus := func(want, known bool) {
		t.Helper()
		got, ok := wizardAccountConfigured(db, id)
		if got != want || ok != known {
			t.Fatalf("configuration=(%v,%v), want (%v,%v)", got, ok, want, known)
		}
	}
	putStoredKey(t, services, id, "deepseek", "fixture-key-for-metadata")
	assertStatus(false, true)
	if _, err := db.UpsertAccountProvider(id, "deepseek", "https://example.invalid/chat/completions", "openai", false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddAccountModel(id, "deepseek", "fixture-model", "fixture", "manual"); err != nil {
		t.Fatal(err)
	}
	assertStatus(false, true)
	if _, err := db.UpsertAccountProvider(id, "deepseek", "https://example.invalid/chat/completions", "openai", true); err != nil {
		t.Fatal(err)
	}
	assertStatus(true, true)
	if _, err := db.SQL().Exec(`DELETE FROM account_models WHERE account_id=? AND provider_id='deepseek'`, id); err != nil {
		t.Fatal(err)
	}
	assertStatus(false, true)
	if _, err := db.SQL().Exec(`ALTER TABLE account_providers RENAME TO fixture_unavailable_providers`); err != nil {
		t.Fatal(err)
	}
	assertStatus(false, false)
	var absent *store.DB
	if got, known := wizardAccountConfigured(absent, id); got || known {
		t.Fatal("nil database treated as configured")
	}
}

func TestStartupLoginRequiresInteractiveTerminal(t *testing.T) {
	fakeHome(t)
	calls := 0
	login := func(context.Context) (*ilink.Credentials, error) {
		calls++
		return &ilink.Credentials{ILinkBotID: "fixture-bot"}, nil
	}
	empty := func() ([]ilink.StoredCredential, error) { return nil, nil }
	if _, _, err := loadStartupAccounts(context.Background(), false, empty, login); err == nil || !strings.Contains(err.Error(), "weclaw login") {
		t.Fatalf("non-interactive missing credentials error=%v", err)
	}
	if calls != 0 {
		t.Fatal("noninteractive service attempted QR login")
	}
	failed := func() ([]ilink.StoredCredential, error) { return nil, errors.New("fixture unreadable credentials") }
	if _, _, err := loadStartupAccounts(context.Background(), true, failed, login); err == nil {
		t.Fatal("credential read error ignored")
	}
	if calls != 0 {
		t.Fatal("read failure attempted new login")
	}
	loaded := func() ([]ilink.StoredCredential, error) {
		return []ilink.StoredCredential{{Credentials: &ilink.Credentials{ILinkBotID: "existing-fixture"}}}, nil
	}
	if got, newLogin, err := loadStartupAccounts(context.Background(), false, loaded, login); err != nil || newLogin || len(got) != 1 {
		t.Fatalf("existing credentials: %v %v %v", got, newLogin, err)
	}
	if got, newLogin, err := loadStartupAccounts(context.Background(), true, empty, login); err != nil || !newLogin || len(got) != 1 || calls != 1 {
		t.Fatalf("interactive fixture: %v %v %v calls=%d", got, newLogin, err, calls)
	}
}

func TestInstallerPlanOnlyPrintsLoginAndDoesNotWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell preview")
	}
	dir := filepath.Join(t.TempDir(), "not-installed")
	cmd := exec.Command("sh", "../install.sh", "--plan")
	cmd.Env = append(os.Environ(), "INSTALL_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("preview failed: %v %s", err, out)
	}
	if !strings.Contains(string(out), "login") || !strings.Contains(string(out), "未自动启动") || !strings.Contains(string(out), "账号数据库") {
		t.Fatalf("preview guidance missing: %s", out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("preview installed files: %v", err)
	}
}
