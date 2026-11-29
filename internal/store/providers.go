package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/vault"
)

type AccountProvider struct {
	AccountID  int64
	ProviderID string
	Endpoint   string
	Protocol   string
	Enabled    bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// SecretReuseError reports that the same API key is already bound elsewhere.
type SecretReuseError struct {
	HolderAccountID int64
}

func (e *SecretReuseError) Error() string {
	return fmt.Sprintf("这个 API Key 已绑定账号 %d，不能跨账号复用", e.HolderAccountID)
}

type AccountModel struct {
	AccountID   int64
	ProviderID  string
	Model       string
	DisplayName string
	Source      string
	Enabled     bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type AccountSettings struct {
	AccountID      int64
	DefaultAgent   string
	AutoSearch     bool
	SearchProvider string
	ImageEnabled   bool
	VideoEnabled   bool
	VibeEnabled    bool
	Persona        string
	PersonaSet     bool
	UpdatedAt      time.Time
}

func (d *DB) UpsertAccountProvider(accountID int64, providerID, endpoint, protocol string, enabled bool) (AccountProvider, error) {
	providerID = strings.TrimSpace(providerID)
	if accountID <= 0 || providerID == "" {
		return AccountProvider{}, errors.New("账号或服务商编号为空")
	}
	if protocol != "openai" && protocol != "anthropic" {
		return AccountProvider{}, fmt.Errorf("不支持的服务商协议：%s", protocol)
	}
	now := time.Now().UTC()
	tx, err := d.db.Begin()
	if err != nil {
		return AccountProvider{}, fmt.Errorf("保存服务商配置失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	if _, err := tx.Exec(`INSERT INTO account_providers(account_id, provider_id, endpoint, protocol, enabled, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, provider_id) DO UPDATE SET endpoint=excluded.endpoint, protocol=excluded.protocol,
			enabled=excluded.enabled, updated_at=excluded.updated_at`,
		accountID, providerID, strings.TrimSpace(endpoint), protocol, boolInt(enabled), unixTime(now), unixTime(now)); err != nil {
		return AccountProvider{}, fmt.Errorf("保存服务商配置失败：%w", err)
	}
	var out AccountProvider
	row := tx.QueryRow(`SELECT account_id, provider_id, endpoint, protocol, enabled, created_at, updated_at
		FROM account_providers WHERE account_id=? AND provider_id=?`, accountID, providerID)
	if err := scanAccountProvider(row, &out); err != nil {
		return AccountProvider{}, err
	}
	return out, tx.Commit()
}

func (d *DB) ListAccountProviders(accountID int64) ([]AccountProvider, error) {
	rows, err := d.db.Query(`SELECT account_id, provider_id, endpoint, protocol, enabled, created_at, updated_at
		FROM account_providers WHERE account_id=? ORDER BY provider_id`, accountID)
	if err != nil {
		return nil, fmt.Errorf("读取服务商配置失败：%w", err)
	}
	defer rows.Close()
	var out []AccountProvider
	for rows.Next() {
		var item AccountProvider
		if err := scanAccountProvider(rows, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (d *DB) GetAccountProvider(accountID int64, providerID string) (AccountProvider, bool, error) {
	row := d.db.QueryRow(`SELECT account_id, provider_id, endpoint, protocol, enabled, created_at, updated_at
		FROM account_providers WHERE account_id=? AND provider_id=?`, accountID, strings.TrimSpace(providerID))
	var item AccountProvider
	err := scanAccountProvider(row, &item)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountProvider{}, false, nil
	}
	if err != nil {
		return AccountProvider{}, false, err
	}
	return item, true, nil
}

func (d *DB) DeleteAccountProvider(accountID int64, providerID string) error {
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("删除服务商配置失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	if _, err := tx.Exec(`DELETE FROM account_model_selections WHERE account_id=? AND provider_id=?`, accountID, providerID); err != nil {
		return fmt.Errorf("删除模型选择失败：%w", err)
	}
	if _, err := tx.Exec(`DELETE FROM account_models WHERE account_id=? AND provider_id=?`, accountID, providerID); err != nil {
		return fmt.Errorf("删除模型配置失败：%w", err)
	}
	if _, err := tx.Exec(`DELETE FROM account_secrets WHERE account_id=? AND provider_id=?`, accountID, providerID); err != nil {
		return fmt.Errorf("删除服务商 Key 失败：%w", err)
	}
	if _, err := tx.Exec(`DELETE FROM account_providers WHERE account_id=? AND provider_id=?`, accountID, providerID); err != nil {
		return fmt.Errorf("删除服务商配置失败：%w", err)
	}
	return tx.Commit()
}

func (d *DB) SetAccountSecret(accountID int64, providerID string, material vault.Material) error {
	if accountID <= 0 || strings.TrimSpace(providerID) == "" {
		return errors.New("账号或服务商编号为空")
	}
	if len(material.Nonce) == 0 || len(material.Ciphertext) == 0 || material.Fingerprint == "" {
		return errors.New("API Key 加密结果无效")
	}
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("保存 API Key 失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	var holder int64
	err = tx.QueryRow(`SELECT account_id FROM account_secrets WHERE fingerprint=?`, material.Fingerprint).Scan(&holder)
	if err == nil && holder != accountID {
		return &SecretReuseError{HolderAccountID: holder}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("检查 API Key 指纹失败：%w", err)
	}
	_, err = tx.Exec(`INSERT INTO account_secrets(account_id, provider_id, nonce, ciphertext, key_version, fingerprint, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, provider_id) DO UPDATE SET nonce=excluded.nonce, ciphertext=excluded.ciphertext,
			key_version=excluded.key_version, fingerprint=excluded.fingerprint, updated_at=excluded.updated_at`,
		accountID, providerID, material.Nonce, material.Ciphertext, material.KeyVersion, material.Fingerprint, unixTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("保存 API Key 失败：%w", err)
	}
	return tx.Commit()
}

func (d *DB) GetAccountSecretRaw(accountID int64, providerID string) (vault.Material, bool, error) {
	var material vault.Material
	var version int
	err := d.db.QueryRow(`SELECT nonce, ciphertext, key_version FROM account_secrets WHERE account_id=? AND provider_id=?`,
		accountID, strings.TrimSpace(providerID)).Scan(&material.Nonce, &material.Ciphertext, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return vault.Material{}, false, nil
	}
	if err != nil {
		return vault.Material{}, false, fmt.Errorf("读取 API Key 失败：%w", err)
	}
	material.KeyVersion = version
	if material.KeyVersion == 0 {
		material.KeyVersion = 1
	}
	return material, true, nil
}

func (d *DB) GetAccountSecretFingerprint(accountID int64, providerID string) (string, bool, error) {
	var fingerprint string
	err := d.db.QueryRow(`SELECT fingerprint FROM account_secrets WHERE account_id=? AND provider_id=?`,
		accountID, strings.TrimSpace(providerID)).Scan(&fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("读取 API Key 指纹失败：%w", err)
	}
	return fingerprint, true, nil
}

func (d *DB) DeleteAccountSecret(accountID int64, providerID string) error {
	_, err := d.db.Exec(`DELETE FROM account_secrets WHERE account_id=? AND provider_id=?`, accountID, strings.TrimSpace(providerID))
	if err != nil {
		return fmt.Errorf("删除 API Key 失败：%w", err)
	}
	return nil
}

func (d *DB) AddAccountModel(accountID int64, providerID, model, displayName, source string) (AccountModel, error) {
	model = strings.TrimSpace(model)
	if accountID <= 0 || providerID == "" || model == "" {
		return AccountModel{}, errors.New("账号、服务商或模型名称为空")
	}
	if source != "manual" && source != "discovered" {
		source = "manual"
	}
	now := time.Now().UTC()
	_, err := d.db.Exec(`INSERT INTO account_models(account_id, provider_id, model, display_name, source, enabled, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT(account_id, provider_id, model) DO UPDATE SET display_name=excluded.display_name,
			source=excluded.source, enabled=1, updated_at=excluded.updated_at`,
		accountID, providerID, model, strings.TrimSpace(displayName), source, unixTime(now), unixTime(now))
	if err != nil {
		return AccountModel{}, fmt.Errorf("保存模型配置失败：%w", err)
	}
	return d.GetAccountModel(accountID, providerID, model)
}

func (d *DB) GetAccountModel(accountID int64, providerID, model string) (AccountModel, error) {
	row := d.db.QueryRow(`SELECT account_id, provider_id, model, display_name, source, enabled, created_at, updated_at
		FROM account_models WHERE account_id=? AND provider_id=? AND model=?`, accountID, providerID, model)
	var item AccountModel
	if err := scanAccountModel(row, &item); err != nil {
		return AccountModel{}, err
	}
	return item, nil
}

func (d *DB) ListAccountModels(accountID int64, providerID string) ([]AccountModel, error) {
	rows, err := d.db.Query(`SELECT account_id, provider_id, model, display_name, source, enabled, created_at, updated_at
		FROM account_models WHERE account_id=? AND provider_id=? ORDER BY model`, accountID, providerID)
	if err != nil {
		return nil, fmt.Errorf("读取模型列表失败：%w", err)
	}
	defer rows.Close()
	var out []AccountModel
	for rows.Next() {
		var item AccountModel
		if err := scanAccountModel(rows, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (d *DB) RemoveAccountModel(accountID int64, providerID, model string) error {
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("删除模型配置失败：%w", err)
	}
	defer rollbackUnlessCommitted(tx)
	if _, err := tx.Exec(`DELETE FROM account_models WHERE account_id=? AND provider_id=? AND model=?`, accountID, providerID, model); err != nil {
		return fmt.Errorf("删除模型配置失败：%w", err)
	}
	if _, err := tx.Exec(`DELETE FROM account_model_selections WHERE account_id=? AND provider_id=? AND model=?`, accountID, providerID, model); err != nil {
		return fmt.Errorf("删除模型选择失败：%w", err)
	}
	return tx.Commit()
}

func (d *DB) SetAccountModelSelection(accountID int64, providerID, model string) error {
	now := unixTime(time.Now().UTC())
	_, err := d.db.Exec(`INSERT INTO account_model_selections(account_id, provider_id, model, updated_at)
		VALUES(?, ?, ?, ?) ON CONFLICT(account_id, provider_id) DO UPDATE SET model=excluded.model, updated_at=excluded.updated_at`,
		accountID, providerID, strings.TrimSpace(model), now)
	if err != nil {
		return fmt.Errorf("保存模型选择失败：%w", err)
	}
	return nil
}

func (d *DB) GetAccountModelSelection(accountID int64, providerID string) (string, bool, error) {
	var model string
	err := d.db.QueryRow(`SELECT model FROM account_model_selections WHERE account_id=? AND provider_id=?`, accountID, providerID).Scan(&model)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("读取模型选择失败：%w", err)
	}
	return model, true, nil
}

func (d *DB) GetAccountSettings(accountID int64) (AccountSettings, error) {
	var item AccountSettings
	var autoSearch, imageEnabled, videoEnabled, vibeEnabled, personaSet int
	var updatedAt int64
	err := d.db.QueryRow(`SELECT account_id, default_agent, auto_search, search_provider,
		image_enabled, video_enabled, vibe_enabled, persona, persona_set, updated_at
		FROM account_settings WHERE account_id=?`, accountID).Scan(
		&item.AccountID, &item.DefaultAgent, &autoSearch, &item.SearchProvider,
		&imageEnabled, &videoEnabled, &vibeEnabled, &item.Persona, &personaSet, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		item.AccountID = accountID
		item.AutoSearch = true
		account, ok, accountErr := d.GetAccount(accountID)
		if accountErr != nil {
			return AccountSettings{}, accountErr
		}
		if ok && account.IsAdmin {
			item.ImageEnabled, item.VideoEnabled, item.VibeEnabled = true, true, true
		}
		return item, nil
	}
	if err != nil {
		return AccountSettings{}, fmt.Errorf("读取账号设置失败：%w", err)
	}
	item.AutoSearch = autoSearch == 1
	item.ImageEnabled = imageEnabled == 1
	item.VideoEnabled = videoEnabled == 1
	item.VibeEnabled = vibeEnabled == 1
	item.PersonaSet = personaSet == 1
	item.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return item, nil
}

// accountFeatureDefaults mirrors GetAccountSettings' no-row defaults. Inserting
// a settings row for another purpose must not silently disable the default
// capabilities of the admin account.
func (d *DB) accountFeatureDefaults(accountID int64) (image, video, vibe int) {
	account, ok, err := d.GetAccount(accountID)
	if err != nil || !ok {
		return 0, 0, 0
	}
	if account.IsAdmin {
		return 1, 1, 1
	}
	return 0, 0, 0
}

func (d *DB) SetAccountDefaultAgent(accountID int64, name string) error {
	image, video, vibe := d.accountFeatureDefaults(accountID)
	_, err := d.db.Exec(`INSERT INTO account_settings(account_id, default_agent, auto_search, search_provider,
		image_enabled, video_enabled, vibe_enabled, updated_at) VALUES(?, ?, 1, '', ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET default_agent=CASE WHEN excluded.default_agent<>'' THEN excluded.default_agent ELSE account_settings.default_agent END,
		updated_at=excluded.updated_at`, accountID, strings.TrimSpace(name), image, video, vibe, unixTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("保存默认助手失败：%w", err)
	}
	return nil
}

func (d *DB) SetAccountAutoSearch(accountID int64, enabled bool) error {
	image, video, vibe := d.accountFeatureDefaults(accountID)
	_, err := d.db.Exec(`INSERT INTO account_settings(account_id, default_agent, auto_search, search_provider,
		image_enabled, video_enabled, vibe_enabled, updated_at) VALUES(?, '', ?, '', ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET auto_search=excluded.auto_search, updated_at=excluded.updated_at`,
		accountID, boolInt(enabled), image, video, vibe, unixTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("保存自动搜索设置失败：%w", err)
	}
	return nil
}

func (d *DB) SetAccountFeatures(accountID int64, image, video, vibe bool) error {
	_, err := d.db.Exec(`INSERT INTO account_settings(account_id, default_agent, auto_search, search_provider,
		image_enabled, video_enabled, vibe_enabled, updated_at) VALUES(?, '', 1, '', ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET image_enabled=excluded.image_enabled,
		video_enabled=excluded.video_enabled, vibe_enabled=excluded.vibe_enabled, updated_at=excluded.updated_at`,
		accountID, boolInt(image), boolInt(video), boolInt(vibe), unixTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("保存账号功能权限失败：%w", err)
	}
	return nil
}

func (d *DB) SetAccountPersona(accountID int64, persona string) error {
	if accountID <= 0 {
		return fmt.Errorf("账号编号无效")
	}
	persona = strings.TrimSpace(persona)
	image, video, vibe := d.accountFeatureDefaults(accountID)
	_, err := d.db.Exec(`INSERT INTO account_settings(account_id, default_agent, auto_search, search_provider,
		image_enabled, video_enabled, vibe_enabled, persona, persona_set, updated_at)
		VALUES(?, '', 1, '', ?, ?, ?, ?, 1, ?)
		ON CONFLICT(account_id) DO UPDATE SET persona=excluded.persona, persona_set=1, updated_at=excluded.updated_at`,
		accountID, image, video, vibe, persona, unixTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("保存账号性格失败：%w", err)
	}
	return nil
}

func (d *DB) SetAccountSettings(accountID int64, settings AccountSettings) error {
	now := unixTime(time.Now().UTC())
	_, err := d.db.Exec(`INSERT INTO account_settings(account_id, default_agent, auto_search, search_provider,
		image_enabled, video_enabled, vibe_enabled, persona, persona_set, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET default_agent=CASE WHEN excluded.default_agent<>'' THEN excluded.default_agent ELSE account_settings.default_agent END,
			auto_search=excluded.auto_search, search_provider=CASE WHEN excluded.search_provider<>'' THEN excluded.search_provider ELSE account_settings.search_provider END,
			image_enabled=excluded.image_enabled, video_enabled=excluded.video_enabled, vibe_enabled=excluded.vibe_enabled,
			persona=excluded.persona, persona_set=excluded.persona_set,
			updated_at=excluded.updated_at`,
		accountID, settings.DefaultAgent, boolInt(settings.AutoSearch), settings.SearchProvider,
		boolInt(settings.ImageEnabled), boolInt(settings.VideoEnabled), boolInt(settings.VibeEnabled),
		settings.Persona, boolInt(settings.PersonaSet), now)
	if err != nil {
		return fmt.Errorf("保存账号设置失败：%w", err)
	}
	return nil
}

type sqlScanner interface {
	Scan(dest ...any) error
}

func scanAccountProvider(row sqlScanner, item *AccountProvider) error {
	var enabled int
	var createdAt, updatedAt int64
	if err := row.Scan(&item.AccountID, &item.ProviderID, &item.Endpoint, &item.Protocol, &enabled, &createdAt, &updatedAt); err != nil {
		return fmt.Errorf("读取服务商配置失败：%w", err)
	}
	item.Enabled = enabled == 1
	item.CreatedAt = time.Unix(createdAt, 0).UTC()
	item.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return nil
}

func scanAccountModel(row sqlScanner, item *AccountModel) error {
	var enabled int
	var createdAt, updatedAt int64
	if err := row.Scan(&item.AccountID, &item.ProviderID, &item.Model, &item.DisplayName, &item.Source, &enabled, &createdAt, &updatedAt); err != nil {
		return fmt.Errorf("读取模型配置失败：%w", err)
	}
	item.Enabled = enabled == 1
	item.CreatedAt = time.Unix(createdAt, 0).UTC()
	item.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return nil
}
