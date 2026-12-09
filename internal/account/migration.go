package account

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/policy"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/secrets"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// MigrationResult reports what was copied from the legacy global config. It
// deliberately never deletes the source config so a failed migration remains
// inspectable.
type MigrationResult struct {
	Copied       []string
	Skipped      []string
	Existing     []string
	Unmapped     []string
	PrimaryAgent string
	// B2 起迁移器还写两类东西，各自单列登记（都不覆盖库里已有的显式值）：
	// Switches＝按 config 顶层 enabled 物化出来的账号三态，形如 "account-1/shell=0"；
	// SwitchSkipped＝库里已是显式三态 ⇒ 不碰；
	// DefaultAgentSet＝本次把 config.default_agent 落进库（仅当库里为空）。
	Switches        []string
	SwitchSkipped   []string
	DefaultAgentSet bool
	// B4／P1-59 起迁移器还负责把 config.allowed_users 落成账号主人（只填空列）。
	// OwnerSet＝本次真的写了；OwnerIgnored＝库里已有主人且与 config 不同 ⇒ config 那条被忽略；
	// OwnerSkipped＝老 config 里第 2 个以后的白名单成员（账号模型＝一账号一主人，
	// 它们自此不再参与授权，必须登记而不是静默丢弃）。
	OwnerSet     bool
	OwnerIgnored []string
	OwnerSkipped []string
}

// Applied 回答"这次真的写了东西吗"——`[migrate] …该段自此失效` 那行只在它为真时打，
// 免得每次重启都播一句迁移提示（迁移语义＝一次性）。
func (r MigrationResult) Applied() bool {
	return len(r.Copied) > 0 || len(r.Switches) > 0 || r.DefaultAgentSet || r.OwnerSet
}

// MigrateLegacyConfig 是启动期**唯一**的迁移入口（整改方案 §2.4）。
//
// 为什么要有这一层而不是让调用方分别调两个函数：这一段 config.json 的失效必须
// 是一个动作——Key、默认助手、能力开关若分两处迁，就会出现"Key 已迁入库、开关还读
// config"的半迁移态，那正是 1.7.1 双权威源的形状。
//
// 退役的段（一步收口，全部只在此处进库）：服务商与 image/video 的 api_key、
// 顶层 enabled 物化成的账号三态、default_agent，以及 **allowed_users → 微信主人**
// （B4／P1-59：入站白名单与 shell 门禁运行时只读 accounts.owner_user_id）。
func MigrateLegacyConfig(db *store.DB, secretVault *secrets.Vault, catalog *provider.Catalog, cfg *config.Config, accountID int64) (MigrationResult, error) {
	result, err := MigrateLegacyAgents(db, secretVault, catalog, cfg, accountID)
	if err != nil {
		return result, err
	}
	if err := migrateEnabledSwitches(db, cfg, &result); err != nil {
		return result, err
	}
	if err := migrateLegacyOwner(db, cfg, accountID, &result); err != nil {
		return result, err
	}
	return result, nil
}

// migrateLegacyOwner 把 config.allowed_users 落成账号主人（B4／P1-59）。
//
// 为什么必须落库而不是让运行时继续读 config：入站白名单从此只有一个权威源
// （accounts.owner_user_id），而运行时那三处读取（handler 白名单／vibe 主人／
// server shell 的"先绑微信"门禁）在 1.7.1 之前各自看 config，与库里已绑定的主人
// 打架——现网表现就是"库里明明绑了人，日志还在说 allowed_users is empty"。
//
// 只填空列：库里已有主人 ⇒ 那是用户在微信里扫码绑的，权威，config 那条进 OwnerIgnored。
// 老 config 里的第 2 个以后成员进 OwnerSkipped——账号模型是一账号一主人，
// 它们自此不再被授权，必须登记，不许静默丢弃。
func migrateLegacyOwner(db *store.DB, cfg *config.Config, accountID int64, result *MigrationResult) error {
	owners := make([]string, 0, len(cfg.AllowedUsers))
	for _, item := range cfg.AllowedUsers {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			owners = append(owners, trimmed)
		}
	}
	if len(owners) == 0 {
		return nil
	}
	current, ok, err := db.GetAccount(accountID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("账号 %d 不存在", accountID)
	}
	if bound := strings.TrimSpace(current.OwnerUserID); bound != "" {
		for _, item := range owners {
			if item != bound {
				result.OwnerIgnored = append(result.OwnerIgnored, item)
			}
		}
	} else {
		wrote, err := db.SetAccountOwnerIfEmpty(accountID, owners[0])
		if err != nil {
			return err
		}
		result.OwnerSet = wrote
	}
	if len(owners) > 1 {
		result.OwnerSkipped = append(result.OwnerSkipped, owners[1:]...)
	}
	return nil
}

func MigrateLegacyAgents(db *store.DB, secretVault *secrets.Vault, catalog *provider.Catalog, cfg *config.Config, accountID int64) (MigrationResult, error) {
	var result MigrationResult
	if db == nil || secretVault == nil || catalog == nil || cfg == nil || accountID <= 0 {
		return result, errors.New("账号配置迁移参数不完整")
	}
	if _, ok, err := db.GetAccount(accountID); err != nil {
		return result, err
	} else if !ok {
		return result, fmt.Errorf("账号 %d 不存在", accountID)
	}
	names := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		agent := cfg.Agents[name]
		if agent.Type != "http" || strings.TrimSpace(agent.APIKey) == "" {
			continue
		}
		inferred, ok := catalog.MatchEndpoint(agent.Endpoint)
		providerID := strings.ToLower(strings.TrimSpace(name))
		protocol := inferred.Protocol
		endpoint := agent.Endpoint
		if ok {
			providerID = inferred.ID
			if protocol == "" {
				protocol = inferred.Protocol
			}
		}
		if protocol == "" {
			protocol = provider.ProtocolOpenAI
		}
		chatURL, err := provider.NormalizeChatEndpoint(providerID, endpoint)
		if err != nil {
			result.Unmapped = append(result.Unmapped, name)
			continue
		}
		models := append([]string(nil), agent.Models...)
		if agent.Model != "" {
			models = append([]string{agent.Model}, models...)
		}
		outcome, err := writeProviderKey(db, secretVault, accountID, providerID, chatURL, protocol, agent.APIKey, models, agent.Model)
		if err != nil {
			return result, err
		}
		switch outcome {
		case outcomeExisting:
			result.Existing = append(result.Existing, providerID)
		case outcomeSkipped:
			result.Skipped = append(result.Skipped, providerID)
		case outcomeUnmapped:
			result.Unmapped = append(result.Unmapped, name)
		default:
			result.Copied = append(result.Copied, providerID)
		}
		if result.PrimaryAgent == "" && name == cfg.DefaultAgent {
			result.PrimaryAgent = providerID
		}
	}
	// 生图/生视频是**独立的两把 Key**（config 的 image.api_key / video.api_key），
	// 但它们背后是同一个服务商（智谱），所以迁进同一条 account_secrets：
	// 谁的 Key 先到用谁的，后到的只会进 Existing（＝"库里已有，不覆盖"）。
	for _, gen := range generatorSources(cfg) {
		providerID, chatURL, protocol, ok := ResolveGeneratorProvider(catalog, gen.endpoint)
		if !ok {
			result.Unmapped = append(result.Unmapped, gen.feature)
			continue
		}
		outcome, err := writeProviderKey(db, secretVault, accountID, providerID, chatURL, protocol, gen.apiKey, nil, "")
		if err != nil {
			return result, err
		}
		switch outcome {
		case outcomeExisting:
			result.Existing = append(result.Existing, providerID)
		case outcomeSkipped:
			result.Skipped = append(result.Skipped, providerID)
		case outcomeUnmapped:
			result.Unmapped = append(result.Unmapped, gen.feature)
		default:
			result.Copied = append(result.Copied, providerID)
		}
	}
	if result.PrimaryAgent != "" {
		// P2-9：启动期迁移只写默认助手一个字段。整份 SetAccountSettings 会把
		// nil override 经 explicitOverride 物化成解析值（admin⇒1），使三态列的
		// NULL 语义每次启动被破坏。
		//
		// B2 再收一层：库里已有 default_agent 就**不再覆盖**——否则微信里换过
		// 默认助手的老用户每次重启都被 config.json 拽回去（双写者还在）。
		settings, err := db.GetAccountSettings(accountID)
		if err != nil {
			return result, err
		}
		if strings.TrimSpace(settings.DefaultAgent) == "" {
			if err := db.SetAccountDefaultAgent(accountID, result.PrimaryAgent); err != nil {
				return result, err
			}
			result.DefaultAgentSet = true
		}
	}
	return result, nil
}

// 三类写入结果（不用 ""/nil 表示"没做"，见施工规矩"禁止用 nil 表示未启用"）。
const (
	outcomeCopied   = "copied"
	outcomeExisting = "existing"
	outcomeSkipped  = "skipped"
	outcomeUnmapped = "unmapped"
)

// writeProviderKey 是"把一把 Key 落到 (账号, 服务商) 的三张表"的唯一写入口：
// agents[].api_key 与 image/video 的 Key 都走这里，幂等规则因此只有一份。
// 库里该服务商已有 Key ⇒ 返回 existing，**绝不覆盖密文**（AAD 绑了账号+服务商）。
// models 为空时只建服务商行、不写模型（生图/生视频 Key 不代表一个聊天模型）。
func writeProviderKey(db *store.DB, secretVault *secrets.Vault, accountID int64, providerID, chatURL, protocol, apiKey string, models []string, primaryModel string) (string, error) {
	_, has, err := db.GetAccountSecretFingerprint(accountID, providerID)
	if err != nil {
		return "", err
	}
	if has {
		return outcomeExisting, nil
	}
	material, err := secretVault.Encrypt(accountID, providerID, apiKey)
	if err != nil {
		return "", err
	}
	if err := db.SetAccountSecret(accountID, providerID, material); err != nil {
		var reused *store.SecretReuseError
		if errors.As(err, &reused) {
			// 同一把 Key 已绑在别的账号上：这是库里既有事实，不是失败，只登记跳过。
			return outcomeSkipped, nil
		}
		return "", err
	}
	if _, err := db.UpsertAccountProvider(accountID, providerID, chatURL, protocol, true); err != nil {
		return "", err
	}
	for _, model := range unique(models) {
		if _, err := db.AddAccountModel(accountID, providerID, model, "", "manual"); err != nil {
			return "", err
		}
	}
	if primaryModel != "" {
		if err := db.SetAccountModelSelection(accountID, providerID, primaryModel); err != nil {
			return "", err
		}
	}
	return outcomeCopied, nil
}

// generatorSource 是 config 里一段生图/生视频配置里"与 Key 有关"的部分。
// 注意：model/size/timeout 属调优项，方案 §2.1 没把它们列为权威源，故不迁。
type generatorSource struct {
	feature  string // 只用于 Unmapped 的登记名
	endpoint string
	apiKey   string
}

func generatorSources(cfg *config.Config) []generatorSource {
	var out []generatorSource
	if key := strings.TrimSpace(cfg.Image.APIKey); key != "" {
		out = append(out, generatorSource{feature: "image", endpoint: cfg.Image.Endpoint, apiKey: key})
	}
	if key := strings.TrimSpace(cfg.Video.APIKey); key != "" {
		out = append(out, generatorSource{feature: "video", endpoint: cfg.Video.Endpoint, apiKey: key})
	}
	return out
}

// ResolveGeneratorProvider 决定 image/video 那把 Key 属于哪个服务商。
//
// ⚠ 不能拿 cfg.Image.Endpoint 去 NormalizeChatEndpoint：那是 `…/images/generations`，
// 归一化会得到 `…/images/generations/chat/completions` 这种不存在的地址。
// 所以这里只**按 host 认服务商**，聊天地址用目录里的那一条。
// 认不出来（自建代理域名不在目录里）⇒ 不建服务商行，交回 Unmapped 由用户去 /setup 填。
//
// 导出（P1-61／B3）：迁移器**写入**哪个 providerID，运行时取键就必须读同一个 providerID。
// 两处各写一份判定＝同一事实两个权威源，漂移时表现为"Key 在库里但生图说没有"。
// 运行时的读入口见 cmd/account_runtime.go 的 generatorKey。
func ResolveGeneratorProvider(catalog *provider.Catalog, endpoint string) (providerID, chatURL, protocol string, ok bool) {
	if catalog == nil {
		return "", "", "", false
	}
	if p, matched := catalog.MatchEndpoint(endpoint); matched && p.ID != "custom" {
		return p.ID, p.Endpoint, p.Protocol, p.Endpoint != ""
	}
	if p, found := catalog.Lookup("zhipu"); found {
		return p.ID, p.Endpoint, p.Protocol, true
	}
	return "", "", "", false
}

// migrateEnabledSwitches 把 config.json 顶层的 enabled 翻译成**逐账号三态**。
//
// 为什么必须翻译而不是留着：旧路径是"全局 AND 账号三态"（accountShellChecker 第一行
// 读 cfg.ServerShell.Enabled），B4 要删掉那个读取。删除前不把今天的有效值写进库，
// 删完就等于把"管理员默认全开"的身份默认值硬塞给一台本来关着的机器。
//
// 三条规矩：
//  1. 只写**当前为 NULL** 的列（库里已是显式 0/1 ⇒ 说明用户在微信/CLI 里定过，那是权威，只登记不覆盖）；
//  2. 写入值＝`全局开关 && 身份默认`，与迁移前逐账号等值，**不放宽也不收紧**；
//  3. 只碰 server_shell / vibe 两列——`office.enabled` 与 `video_understanding.enabled`
//     在 account_settings 里**没有对应列**，本批无处可迁（B4 删读取的语义差记在台账）。
func migrateEnabledSwitches(db *store.DB, cfg *config.Config, result *MigrationResult) error {
	accounts, err := db.ListAccounts()
	if err != nil {
		return err
	}
	for _, account := range accounts {
		settings, err := db.GetAccountSettings(account.ID)
		if err != nil {
			return err
		}
		identity := policy.IdentityDefault(account.IsAdmin)
		for _, item := range []struct {
			feature string
			global  bool
			current *bool
		}{
			{feature: "shell", global: cfg.ServerShell.Enabled, current: settings.ShellOverride},
			{feature: "vibe", global: cfg.Vibe.Enabled, current: settings.VibeOverride},
		} {
			if item.current != nil {
				result.SwitchSkipped = append(result.SwitchSkipped,
					fmt.Sprintf("account-%d/%s=%d", account.ID, item.feature, boolOf(*item.current)))
				continue
			}
			value := item.global && identity
			if err := db.SetAccountFeatureSwitch(account.ID, item.feature, &value); err != nil {
				return err
			}
			result.Switches = append(result.Switches,
				fmt.Sprintf("account-%d/%s=%d", account.ID, item.feature, boolOf(value)))
		}
	}
	return nil
}

func boolOf(v bool) int {
	if v {
		return 1
	}
	return 0
}

func unique(values []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
