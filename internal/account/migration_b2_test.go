package account

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/secrets"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// ------------------------------------------------------------------ B2 针 --
//
// B2 的形状要求：启动期迁移器是 config.json 那一段的**唯一**收口动作，且必须幂等——
// 库里已有的 Key / 已显式设过的三态 / 已选过的默认助手，一个都不许被 config 拽回去。
// 摘掉 MigrateLegacyConfig 里的任何一段（生图 Key、开关物化、default_agent 保护），
// 下面对应针必红。

const zhipuChatURL = "https://open.bigmodel.cn/api/paas/v4/chat/completions"

func newMigrationFixture(t *testing.T) (*store.DB, *secrets.Vault) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	vault, err := secrets.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return db, vault
}

func mustRegister(t *testing.T, db *store.DB, botID, owner, name string, offset time.Duration) store.Account {
	t.Helper()
	item, err := db.RegisterAccount(botID, owner, name, time.Now().Add(offset))
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func decryptKey(t *testing.T, db *store.DB, vault *secrets.Vault, accountID int64, providerID string) string {
	t.Helper()
	material, ok, err := db.GetAccountSecretRaw(accountID, providerID)
	if err != nil || !ok {
		t.Fatalf("secret ok=%v err=%v", ok, err)
	}
	key, err := vault.Decrypt(accountID, providerID, material)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func putKey(t *testing.T, db *store.DB, vault *secrets.Vault, accountID int64, providerID, key string) {
	t.Helper()
	material, err := vault.Encrypt(accountID, providerID, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountSecret(accountID, providerID, material); err != nil {
		t.Fatal(err)
	}
}

// 针 B2-1：只有 image/video 两段 Key（一个 agent 都没有）也必须被迁进 zhipu。
// 摘掉 MigrateLegacyAgents 里 generatorSources 那段循环 ⇒ Copied 为空，本针红。
func TestMigrateLegacyConfigCopiesGeneratorKeys(t *testing.T) {
	db, vault := newMigrationFixture(t)
	mustRegister(t, db, "bot-1", "wx-1", "Owner", 0)
	cfg := &config.Config{
		Image: config.ImageConfig{APIKey: "img-key", Endpoint: "https://open.bigmodel.cn/api/paas/v4/images/generations", Model: "cogview-3-flash"},
		Video: config.VideoConfig{APIKey: "vid-key", Model: "cogvideox-flash"},
	}
	result, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 两段 Key 属同一服务商：先到者写入，后到者只能登记"库里已有"。
	if len(result.Copied) != 1 || result.Copied[0] != "zhipu" {
		t.Fatalf("copied=%v，期望 [zhipu]", result.Copied)
	}
	if len(result.Existing) != 1 || result.Existing[0] != "zhipu" {
		t.Fatalf("existing=%v，期望 [zhipu]（video 段不许覆盖 image 段）", result.Existing)
	}
	if got := decryptKey(t, db, vault, 1, "zhipu"); got != "img-key" {
		t.Fatalf("落库的 Key = %q，期望 img-key", got)
	}
	item, ok, err := db.GetAccountProvider(1, "zhipu")
	if err != nil || !ok || !item.Enabled {
		t.Fatalf("provider=%#v ok=%v err=%v", item, ok, err)
	}
	// ⚠ 存的是目录里的聊天地址，不是 …/images/generations（归一化会得到不存在的 URL）。
	if item.Endpoint != zhipuChatURL {
		t.Fatalf("provider endpoint = %q，期望 %q", item.Endpoint, zhipuChatURL)
	}
	if !result.Applied() {
		t.Fatal("Applied()=false，但本次确实写了 Key（失效提示会被吞掉）")
	}
}

// 针 B2-2：库里已有同 provider 的 Key ⇒ 绝不覆盖，只累计跳过数；跑两遍结果同形。
// 把 writeProviderKey 里"has ⇒ return existing"那段摘掉 ⇒ 密文被 config 覆盖，本针红。
func TestMigrateLegacyConfigNeverOverwritesStoredKey(t *testing.T) {
	db, vault := newMigrationFixture(t)
	mustRegister(t, db, "bot-1", "wx-1", "Owner", 0)
	putKey(t, db, vault, 1, "zhipu", "setup-key")
	cfg := &config.Config{
		DefaultAgent: "glm",
		Agents: map[string]config.AgentConfig{
			"glm": {Type: "http", Endpoint: zhipuChatURL, APIKey: "config-key", Model: "glm-4.5-flash"},
		},
		Image: config.ImageConfig{APIKey: "config-image-key"},
	}
	for round := 1; round <= 2; round++ {
		result, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
		if err != nil {
			t.Fatalf("第 %d 轮：%v", round, err)
		}
		if len(result.Copied) != 0 {
			t.Fatalf("第 %d 轮 copied=%v，期望空（不许重复写入）", round, result.Copied)
		}
		if len(result.Existing) != 2 {
			t.Fatalf("第 %d 轮 existing=%v，期望 2 条（agent glm→zhipu 与 image 段各登记一次跳过；video 段没给 Key 不算）", round, result.Existing)
		}
		if got := decryptKey(t, db, vault, 1, "zhipu"); got != "setup-key" {
			t.Fatalf("第 %d 轮库里的 Key 被覆盖成 %q，期望保持 setup-key", round, got)
		}
	}
}

// 针 B2-3：顶层 enabled 逐账号物化成"今天的有效值"，且不碰 image/video 两列。
// 摘掉 migrateEnabledSwitches 的接线 ⇒ Switches 为空、普通账号 shell=1（身份默认漏下来），本针红。
func TestMigrateLegacyConfigMaterializesEnabledSwitches(t *testing.T) {
	db, vault := newMigrationFixture(t)
	admin := mustRegister(t, db, "bot-1", "wx-1", "Owner", 0)
	normal := mustRegister(t, db, "bot-2", "wx-2", "Two", time.Second)
	if !admin.IsAdmin || normal.IsAdmin {
		t.Fatalf("夹具前提不成立：admin=%v normal=%v", admin.IsAdmin, normal.IsAdmin)
	}
	cfg := &config.Config{ServerShell: config.ServerShellConfig{Enabled: true}, Vibe: config.VibeConfig{Enabled: false}}
	result, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 全局 AND 身份默认：迁移前后逐账号等值（普通用户今天也拿不到 shell）。
	wantSwitches := []string{"account-1/shell=1", "account-1/vibe=0", "account-2/shell=0", "account-2/vibe=0"}
	if len(result.Switches) != len(wantSwitches) {
		t.Fatalf("switches=%v，期望 %v", result.Switches, wantSwitches)
	}
	for i, want := range wantSwitches {
		if result.Switches[i] != want {
			t.Fatalf("switches[%d]=%q，期望 %q", i, result.Switches[i], want)
		}
	}
	for _, tc := range []struct {
		accountID   int64
		shell, vibe bool
	}{
		{admin.ID, true, false},
		{normal.ID, false, false},
	} {
		s, err := db.GetAccountSettings(tc.accountID)
		if err != nil {
			t.Fatal(err)
		}
		if s.ShellOverride == nil || *s.ShellOverride != tc.shell {
			t.Fatalf("账号 %d shell_override=%v，期望显式 %v", tc.accountID, s.ShellOverride, tc.shell)
		}
		if s.VibeOverride == nil || *s.VibeOverride != tc.vibe {
			t.Fatalf("账号 %d vibe_override=%v，期望显式 %v", tc.accountID, s.VibeOverride, tc.vibe)
		}
		// P2-9 形状不许被 B2 破掉：没被点名的两列保持 NULL。
		if s.ImageOverride != nil || s.VideoOverride != nil {
			t.Fatalf("账号 %d 的 image/video override 被物化了：%v %v", tc.accountID, s.ImageOverride, s.VideoOverride)
		}
	}
}

// 针 B2-4：库里已是显式三态 ⇒ 权威在库，只登记跳过；第二遍重启一个都不再写。
// 摘掉 `item.current != nil ⇒ continue` 这道闸 ⇒ 用户设的 shell=1 被全局 false 拽回 0，本针红。
func TestMigrateLegacyConfigRespectsExplicitSwitches(t *testing.T) {
	db, vault := newMigrationFixture(t)
	admin := mustRegister(t, db, "bot-1", "wx-1", "Owner", 0)
	normal := mustRegister(t, db, "bot-2", "wx-2", "Two", time.Second)
	on := true
	if err := db.SetAccountFeatureSwitch(normal.ID, "shell", &on); err != nil {
		t.Fatal(err)
	}
	// 全局是关的（config 默认），但用户在库里显式开过 ⇒ 迁移不得反向覆盖。
	cfg := &config.Config{ServerShell: config.ServerShellConfig{Enabled: false}, Vibe: config.VibeConfig{Enabled: true}}
	result, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	s, err := db.GetAccountSettings(normal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s.ShellOverride == nil || !*s.ShellOverride {
		t.Fatalf("用户显式设的 shell=1 被迁移覆盖：%v", s.ShellOverride)
	}
	wantSkipped := "account-2/shell=1"
	found := false
	for _, got := range result.SwitchSkipped {
		if got == wantSkipped {
			found = true
		}
	}
	if !found {
		t.Fatalf("switch_skipped=%v，期望含 %q", result.SwitchSkipped, wantSkipped)
	}

	// 第二遍（模拟重启）：所有列都已显式化 ⇒ 不再写任何开关，Applied 只剩 Key 部分。
	second, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Switches) != 0 {
		t.Fatalf("第二遍仍写了开关：%v（幂等失败）", second.Switches)
	}
	if len(second.SwitchSkipped) != 4 {
		t.Fatalf("第二遍 skipped=%v，期望 4 条（2 账号 × shell/vibe）", second.SwitchSkipped)
	}
	_ = admin
}

// 针 B2-5：default_agent 只在库里为空时落，落过之后不再被 config 拽回。
// 摘掉 `settings.DefaultAgent == ""` 这道闸 ⇒ 微信里换过默认助手每次重启被改回 zhipu，本针红。
func TestMigrateLegacyConfigDoesNotRestompDefaultAgent(t *testing.T) {
	db, vault := newMigrationFixture(t)
	mustRegister(t, db, "bot-1", "wx-1", "Owner", 0)
	cfg := &config.Config{
		DefaultAgent: "glm",
		Agents: map[string]config.AgentConfig{
			"glm": {Type: "http", Endpoint: zhipuChatURL, APIKey: "zhipu-key", Model: "glm-4.5-flash"},
		},
	}
	first, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !first.DefaultAgentSet {
		t.Fatal("首启没把 config.default_agent 落库")
	}
	s, err := db.GetAccountSettings(1)
	if err != nil {
		t.Fatal(err)
	}
	if s.DefaultAgent != "zhipu" {
		t.Fatalf("default_agent=%q，期望 zhipu（agent 名 glm 映射到目录 ID）", s.DefaultAgent)
	}

	// 用户在微信里改成 gemini，且 config 仍写着 glm：重启不得改回。
	if err := db.SetAccountDefaultAgent(1, "gemini"); err != nil {
		t.Fatal(err)
	}
	second, err := MigrateLegacyConfig(db, vault, provider.Default(), cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	if second.DefaultAgentSet {
		t.Fatal("库里已有 default_agent，迁移仍判为已写入")
	}
	s, err = db.GetAccountSettings(1)
	if err != nil {
		t.Fatal(err)
	}
	if s.DefaultAgent != "gemini" {
		t.Fatalf("default_agent 被 config 拽回 %q，期望保持 gemini", s.DefaultAgent)
	}
}

// 针 B2-6：`Applied()` 是"这句提示只打一次"的唯一判据。
// 只写 Existing（Key 早就在库里）时不得算作已迁。
func TestMigrationResultAppliedIsOneShot(t *testing.T) {
	if (MigrationResult{Existing: []string{"zhipu"}}).Applied() {
		t.Fatal("只登记 existing 也算 Applied ⇒ 失效提示会每次重启刷屏")
	}
	if (MigrationResult{Skipped: []string{"zhipu"}}).Applied() {
		t.Fatal("只登记 skipped 也算 Applied")
	}
	if !(MigrationResult{Switches: []string{"account-1/shell=0"}}).Applied() {
		t.Fatal("写了开关却没算 Applied ⇒ 首启漏打提示")
	}
	if (MigrationResult{}).Applied() {
		t.Fatal("空结果也算 Applied")
	}
}
