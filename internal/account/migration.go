package account

import (
	"errors"
	"fmt"
	"strings"

	"github.com/fastclaw-ai/weclaw/config"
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
		material, err := secretVault.Encrypt(accountID, providerID, agent.APIKey)
		if err != nil {
			return result, err
		}
		_, has, fingerprintErr := db.GetAccountSecretFingerprint(accountID, providerID)
		if fingerprintErr != nil {
			return result, fingerprintErr
		}
		if has {
			result.Existing = append(result.Existing, providerID)
		} else {
			if err := db.SetAccountSecret(accountID, providerID, material); err != nil {
				var reused *store.SecretReuseError
				if errors.As(err, &reused) {
					result.Skipped = append(result.Skipped, providerID)
					continue
				}
				return result, err
			}
			result.Copied = append(result.Copied, providerID)
		}
		if _, err := db.UpsertAccountProvider(accountID, providerID, chatURL, protocol, true); err != nil {
			return result, err
		}
		models := append([]string(nil), agent.Models...)
		if agent.Model != "" {
			models = append([]string{agent.Model}, models...)
		}
		for _, model := range unique(models) {
			if _, err := db.AddAccountModel(accountID, providerID, model, "", "manual"); err != nil {
				return result, err
			}
		}
		if agent.Model != "" {
			if err := db.SetAccountModelSelection(accountID, providerID, agent.Model); err != nil {
				return result, err
			}
		}
		if result.PrimaryAgent == "" && name == cfg.DefaultAgent {
			result.PrimaryAgent = providerID
		}
	}
	if result.PrimaryAgent != "" {
		// P2-9：启动期迁移只写默认助手一个字段。整份 SetAccountSettings 会把
		// nil override 经 explicitOverride 物化成解析值（admin⇒1），使三态列的
		// NULL 语义每次启动被破坏。
		if err := db.SetAccountDefaultAgent(accountID, result.PrimaryAgent); err != nil {
			return result, err
		}
	}
	return result, nil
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
