package main

import (
	"context"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/account"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/secrets"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/messaging"
)

type accountRuntimeServices struct {
	cfg         *config.Config
	db          *store.DB
	secrets     *secrets.Vault
	catalog     *provider.Catalog
	office      *messaging.OfficeEditor
	searcher    agent.Searcher
	tts         *agent.TTS
	taskCenter  *messaging.TaskCenter
	checkpoints *messaging.CheckpointManager
	knowledge   *messaging.KnowledgeManager
	artifacts   *messaging.ArtifactManager
	storage     *storage.Manager
	vibe        *messaging.VibeManager
	memory      *messaging.MemoryStore
	cron        *messaging.CronStore
	login       messaging.AccountLoginCallbacks
}

type boundRuntime struct {
	account  store.Account
	handler  *messaging.Handler
	client   *ilink.Client
	creds    *ilink.Credentials
	searcher agent.Searcher
	imageGen *agent.ImageGen
	videoGen *agent.VideoGen
	analyzer agent.VideoAnalyzer
	cancel   context.CancelFunc
}

type runtimeManager struct {
	services accountRuntimeServices
	mu       sync.Mutex
	items    map[int64]*boundRuntime
}

func newRuntimeManager(services accountRuntimeServices) *runtimeManager {
	return &runtimeManager{services: services, items: make(map[int64]*boundRuntime)}
}

// Get returns the running runtime for one account (nil when not started).
func (m *runtimeManager) Get(accountID int64) *boundRuntime {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.items[accountID]
}

func (m *runtimeManager) Start(parent context.Context, account store.Account) (*boundRuntime, error) {
	m.mu.Lock()
	if item := m.items[account.ID]; item != nil {
		m.mu.Unlock()
		return item, nil
	}
	m.mu.Unlock()

	creds, err := ilink.LoadCredential(account.BotID)
	if err != nil {
		return nil, err
	}
	handler := m.newHandler(account)
	safego.SafeGoLoop("account_runtime:Start:StartMediaCleanup", func() { handler.StartMediaCleanup(parent) })
	if m.services.db != nil {
		if settings, err := m.services.db.GetAccountSettings(account.ID); err == nil && settings.DefaultAgent != "" {
			safego.Run1("account_runtime:Start", settings.DefaultAgent, func(name string) {
				if ag, err := handler.GetAgent(parent, name); err == nil && ag != nil {
					handler.SetDefaultAgent(name, ag)
				}
			})
		}
	}
	imageGen := newImageGenForAccount(m.services, account.ID)
	videoGen := newVideoGenForAccount(m.services, account.ID)
	analyzer := newVideoAnalyzerForAccount(m.services, account.ID)
	if imageGen != nil {
		handler.SetImageGen(imageGen)
	}
	if videoGen != nil {
		handler.SetVideoGen(videoGen)
	}
	handler.SetVideoAnalyzer(analyzer)
	client := ilink.NewClient(creds)
	_, cancel := context.WithCancel(parent)
	item := &boundRuntime{account: account, handler: handler, client: client, creds: creds, searcher: m.services.searcher, imageGen: imageGen, videoGen: videoGen, analyzer: analyzer}
	item.cancel = cancel
	m.mu.Lock()
	m.items[account.ID] = item
	m.mu.Unlock()
	return item, nil
}

func (m *runtimeManager) newHandler(account store.Account) *messaging.Handler {
	// 阶段①第 3 批：函数体逐字搬到 cmd/wire.go 的 buildAccount（唯一装配根文件），
	// 本方法保留为薄入口；行为与原来完全一致。
	return buildAccount(m, account)
}

func (m *runtimeManager) accountOffice(accountID int64) *messaging.OfficeEditor {
	return accountOfficeFor(m.services, accountID)
}

func accountOfficeFor(services accountRuntimeServices, accountID int64) *messaging.OfficeEditor {
	if services.office == nil {
		return nil
	}
	root := account.AccountRoot(accountID)
	if runtime.GOOS == "windows" {
		// AccountRoot uses the Linux /home/vibework layout; on Windows derive a
		// per-account directory instead of falling back to the shared office roots
		// (which would expose every account's documents).
		home, err := os.UserHomeDir()
		if err != nil {
			log.Printf("[office] windows account root unavailable, office disabled: %v", err)
			return nil
		}
		root = filepath.Join(home, ".weclaw", "accounts", fmt.Sprintf("account-%d", accountID))
		if err := os.MkdirAll(root, 0o700); err != nil {
			log.Printf("[office] failed to create windows account root %s: %v", root, err)
			return nil
		}
	}
	if root == "" {
		return nil
	}
	return services.office.ForRoots([]string{
		root,
		filepath.Join(root, "files"),
		filepath.Join(root, "projects"),
		filepath.Join(root, "shell"),
	})
}

func (m *runtimeManager) shellChecker(accountID int64) func() bool {
	return accountShellChecker(m.services, accountID)
}

func (m *runtimeManager) createAgent(ctx context.Context, account store.Account, requested string) agent.Agent {
	baseCfg, err := accountAgentBaseConfig(m.services.cfg, account.ID, account.IsAdmin)
	if err != nil {
		fmt.Printf("[account] 账号 %d 的 OS 身份不可用：%v\n", account.ID, err)
		return nil
	}
	// 批 8 R9：人设只在消费点由 withAccountPersona 写入（唯一构造点），
	// baseCfg.Agents 不再被整体覆写。persona/ personaSet 原样传下去。
	persona, personaSet := accountPersona(m.services, account.ID)
	baseCfg.ServerShell.PrivilegeChecker = func() bool { return accountIsAdminID(m.services, account.ID) }
	if agentConfig, ok := m.accountAgentConfig(account, requested); ok {
		primary := createHTTPAgent(ctx, baseCfg, requested, agentConfig, m.accountOffice(account.ID), m.shellChecker(account.ID))
		if primary == nil {
			return nil
		}
		// requested 可能是目录别名；备用集必须按**实际选中的 provider ID** 排除主 provider。
		primaryProviderID := strings.TrimPrefix(agentConfig.StateKey, fmt.Sprintf("account-%d-provider-", account.ID))
		fallbackConfigs, fallbackOrder := accountFallbackAgentConfigs(m.services, account, primaryProviderID)
		fallbacks := make(map[string]*agent.HTTPAgent, len(fallbackConfigs))
		builtOrder := make([]string, 0, len(fallbackOrder))
		for _, name := range fallbackOrder {
			fallback := createHTTPAgent(ctx, baseCfg, name, fallbackConfigs[name], m.accountOffice(account.ID), m.shellChecker(account.ID))
			if fallback == nil {
				continue
			}
			fallbacks[name] = fallback
			builtOrder = append(builtOrder, name)
		}
		if len(fallbacks) > 0 {
			log.Printf("[agent] model fallback routing enabled for %q: %v (account_id=%d)", requested, builtOrder, account.ID)
			return agent.NewRoutingAgent(primary, fallbacks, builtOrder)
		}
		logNoFallbackConfigured(requested, account.ID, enabledProviderCount(m.services.db, account.ID))
		return primary
	}
	if account.ID == legacyDefaultAccountID {
		return createAgentByNameWithCwd(ctx, baseCfg, requested, "", m.accountOffice(account.ID), persona, personaSet, account.ID, m.shellChecker(account.ID))
	}
	fmt.Printf("[account] 账号 %d 尚未配置服务商 %s，不会回退到其他账号或全局 Key\n", account.ID, requested)
	return nil
}

func (m *runtimeManager) accountAgentConfig(account store.Account, requested string) (config.AgentConfig, bool) {
	return accountAgentConfigFor(m.services, account, requested)
}

// accountAgentConfigFor resolves the provider an account configured through
// /setup or the CLI. It never falls back to another account's key.
func accountAgentConfigFor(services accountRuntimeServices, account store.Account, requested string) (config.AgentConfig, bool) {
	if services.db == nil {
		return config.AgentConfig{}, false
	}
	requested = strings.ToLower(strings.TrimSpace(requested))
	providers, err := services.db.ListAccountProviders(account.ID)
	if err != nil || len(providers) == 0 {
		return config.AgentConfig{}, false
	}
	selected := ""
	for _, item := range providers {
		if !item.Enabled {
			continue
		}
		if normalizeProviderName(item.ProviderID) == requested {
			selected = item.ProviderID
			break
		}
		if catalog, ok := services.catalog.Lookup(requested); ok && normalizeProviderName(catalog.ID) == normalizeProviderName(item.ProviderID) {
			selected = item.ProviderID
			break
		}
	}
	if selected == "" {
		return config.AgentConfig{}, false
	}
	for _, item := range providers {
		if item.ProviderID == selected {
			return accountProviderAgentConfig(services, account, item)
		}
	}
	return config.AgentConfig{}, false
}

// accountProviderAgentConfig 是账号 provider 的唯一配置构造点：主 provider 与
// fallback 都走这里，保证 key/endpoint/model/stateKey 都归属同一个 account。
func accountProviderAgentConfig(services accountRuntimeServices, account store.Account, item store.AccountProvider) (config.AgentConfig, bool) {
	key, ok, err := services.accountKey(account.ID, item.ProviderID)
	if err != nil || !ok {
		return config.AgentConfig{}, false
	}
	protocol := item.Protocol
	if protocol == "" {
		protocol = provider.ProtocolOpenAI
	}
	model, _, _ := services.db.GetAccountModelSelection(account.ID, item.ProviderID)
	entries, _ := services.db.ListAccountModels(account.ID, item.ProviderID)
	models := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Enabled {
			models = append(models, entry.Model)
		}
	}
	if model == "" && len(models) > 0 {
		model = models[0]
	}
	if model == "" {
		return config.AgentConfig{}, false
	}
	cfg := config.AgentConfig{Type: "http", Protocol: protocol, Endpoint: item.Endpoint, APIKey: key,
		Model: model, Models: models, TimeoutSeconds: 300,
		StateKey: fmt.Sprintf("account-%d-provider-%s", account.ID, item.ProviderID)}
	if legacy, ok := services.cfg.Agents[item.ProviderID]; ok {
		copyLegacyAgentLimits(&cfg, legacy)
	}
	// 批 8 R9：改走唯一写入点（原来这里是三处构造点之一）。
	persona, set := accountPersona(services, account.ID)
	cfg = withAccountPersona(cfg, persona, set)
	return cfg, true
}

// accountFallbackAgentConfigs 只从**本账号** enabled provider 里取备用集；
// 没有 key/model 的条目跳过并留日志，绝不回落到全局或别的账号的 Key。
func accountFallbackAgentConfigs(services accountRuntimeServices, account store.Account, primaryProviderID string) (map[string]config.AgentConfig, []string) {
	if services.db == nil {
		return nil, nil
	}
	providers, err := services.db.ListAccountProviders(account.ID)
	if err != nil {
		return nil, nil
	}
	primary := normalizeProviderName(primaryProviderID)
	out := make(map[string]config.AgentConfig)
	order := make([]string, 0, len(providers))
	for _, item := range providers {
		if !item.Enabled || normalizeProviderName(item.ProviderID) == primary {
			continue
		}
		cfg, ok := accountProviderAgentConfig(services, account, item)
		if !ok {
			log.Printf("[agent] account fallback skipped (account_id=%d, provider=%q): no usable key/model", account.ID, item.ProviderID)
			continue
		}
		out[item.ProviderID] = cfg
		order = append(order, item.ProviderID)
	}
	return out, order
}

func accountPersona(services accountRuntimeServices, accountID int64) (string, bool) {
	if services.db == nil {
		return "", false
	}
	settings, err := services.db.GetAccountSettings(accountID)
	if err != nil {
		// 不许静默：读失败时人设会整段缺席，必须能从这里查到原因（P0-10）。
		log.Printf("[account] 读取账号设置失败（账号 %d），人设按未设置处理：%v", accountID, err)
		return "", false
	}
	return settings.Persona, settings.PersonaSet
}

func effectiveAccountPersona(services accountRuntimeServices, accountID int64) string {
	if persona, set := accountPersona(services, accountID); set {
		return persona
	}
	return ""
}

// migrateLegacyPersona seeds account 1's account-level persona from the old
// config system prompt once. persona_set keeps a later /persona clear from
// being re-seeded on restart.
func migrateLegacyPersona(db *store.DB, cfg *config.Config, accountID int64) {
	if db == nil {
		return
	}
	settings, err := db.GetAccountSettings(accountID)
	if err != nil || settings.PersonaSet {
		return
	}
	prompt := legacyAgentPrompt(cfg)
	if prompt == "" {
		return
	}
	if err := db.SetAccountPersona(accountID, prompt); err != nil {
		log.Printf("Warning: failed to migrate legacy persona: %v", err)
		return
	}
	log.Printf("[account] migrated legacy persona into account %d (%d chars)", accountID, len([]rune(prompt)))
}

func legacyAgentPrompt(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if item, ok := cfg.Agents[cfg.DefaultAgent]; ok && strings.TrimSpace(item.SystemPrompt) != "" {
		return strings.TrimSpace(item.SystemPrompt)
	}
	names := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if prompt := strings.TrimSpace(cfg.Agents[name].SystemPrompt); prompt != "" {
			return prompt
		}
	}
	return ""
}

// withAccountPersona 是**人设的唯一写入点**（批 8 R9）。
//
// 收口前有三处各自写人设：accountAgentConfigFor 直接赋 cfg.SystemPrompt、
// applyAccountPersonaConfig 全量覆写 baseCfg.Agents、legacy factory 再覆写一次。
// 三处一旦不同步，同一个账号在不同分支上会拿到不同人设——而测试抓不到，
// 因为它们各自「看起来都对」。
//
// ⚠ 语义与旧 applyAccountPersonaConfig 逐字一致：set==false ⇒ 原样返回
// （即保留 AgentConfig 里原有的 SystemPrompt，也就是全局 config 的 legacy 兜底）。
// 这条现状语义**不得改**：`persona_set=0` 的账号今天就靠它，改了等于改用户体验。
func withAccountPersona(agCfg config.AgentConfig, persona string, set bool) config.AgentConfig {
	if !set {
		return agCfg
	}
	agCfg.SystemPrompt = persona
	return agCfg
}

func (m *runtimeManager) accountKey(accountID int64, providerID string) (string, bool, error) {
	material, ok, err := m.services.db.GetAccountSecretRaw(accountID, providerID)
	if err != nil || !ok {
		return "", false, err
	}
	key, err := m.services.secrets.Decrypt(accountID, providerID, material)
	return key, err == nil, err
}

func (m *runtimeManager) RunMonitor(ctx context.Context, account store.Account) {
	item, err := m.Start(ctx, account)
	if err != nil {
		log.Printf("[account] 启动账号 %d 失败：%v\n", account.ID, err)
		return
	}
	runMonitorWithRestart(ctx, item.creds, item.handler)
}

func (m *runtimeManager) Clients() []*ilink.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*ilink.Client, 0, len(m.items))
	for _, item := range m.items {
		out = append(out, item.client)
	}
	return out
}

func (m *runtimeManager) AccountClients() map[int64]*ilink.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[int64]*ilink.Client, len(m.items))
	for id, item := range m.items {
		out[id] = item.client
	}
	return out
}

// BotsByAccount maps each started account's bot ID to its own client and
// handler, so callers such as the HTTP API can reply through the right account.
func (m *runtimeManager) BotsByAccount() map[string]boundRuntimeRef {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]boundRuntimeRef, len(m.items))
	for _, item := range m.items {
		if item.account.BotID == "" || item.client == nil {
			continue
		}
		out[item.account.BotID] = boundRuntimeRef{client: item.client, handler: item.handler}
	}
	return out
}

type boundRuntimeRef struct {
	client  *ilink.Client
	handler *messaging.Handler
}

func accountRuntimeBots(m *runtimeManager) map[string]boundRuntimeRef {
	if m == nil {
		return nil
	}
	return m.BotsByAccount()
}

func (m *runtimeManager) Handler(accountID int64) *messaging.Handler {
	m.mu.Lock()
	defer m.mu.Unlock()
	if item := m.items[accountID]; item != nil {
		return item.handler
	}
	return nil
}

func (m *runtimeManager) Wait(ctx context.Context, accounts []store.Account) {
	var wg sync.WaitGroup
	for _, account := range accounts {
		wg.Add(1)
		safego.Run1("account_runtime:Wait", account, func(account store.Account) {
			defer wg.Done()
			m.RunMonitor(ctx, account)
		})
	}
	wg.Wait()
}

func (m *runtimeManager) SetLoginCallbacks(callbacks messaging.AccountLoginCallbacks) {
	m.mu.Lock()
	m.services.login = callbacks
	items := make([]*boundRuntime, 0, len(m.items))
	for _, item := range m.items {
		items = append(items, item)
	}
	m.mu.Unlock()
	for _, item := range items {
		item.handler.SetAccountLoginCallbacks(callbacks)
	}
}

func (m *runtimeManager) Close() {
	m.mu.Lock()
	items := make([]*boundRuntime, 0, len(m.items))
	for _, item := range m.items {
		items = append(items, item)
	}
	m.items = make(map[int64]*boundRuntime)
	m.mu.Unlock()
	for _, item := range items {
		if item.cancel != nil {
			item.cancel()
		}
	}
}

// accountEnsureUser 是 account.EnsureAccountUser 的间接层（批 11）。
//
// 生产默认仍是 account.EnsureAccountUser，**行为不变**：非 Windows 下
// accountAgentBaseConfig 照旧在返回配置前供给该账号的 OS 身份。
// 存在的唯一理由：EnsureAccountUser 要 root（或一个已存在且属主可改的系统用户），
// 装配类单测（人设单构造点等）在非 root 的 Linux 上会因
// `chmod /home/weclaw1: operation not permitted` 直接 FAIL —— 那是**测试自己要求特权**，
// 属测试侧缺陷，不是可豁免的环境差异。
//
// ⚠ 不得把它当"未启用"开关：默认值必须是 account.EnsureAccountUser 本身，
// 由 TestAccountEnsureUserDefaultsToProduction 钉住；调用点由
// TestAccountAgentBaseConfigCallsEnsureUser 钉住（摘掉调用必红）。
var accountEnsureUser = account.EnsureAccountUser

func accountAgentBaseConfig(cfg *config.Config, accountID int64, admin bool) (*config.Config, error) {
	if cfg == nil {
		return nil, fmt.Errorf("配置为空")
	}
	clone := *cfg
	if runtime.GOOS == "windows" {
		return &clone, nil
	}
	if err := accountEnsureUser(accountID); err != nil {
		return nil, err
	}
	clone.ServerShell.AllowPrivileged = admin
	clone.ServerShell.User = account.AccountUsername(accountID)
	clone.ServerShell.WorkDir = filepath.Join(account.AccountRoot(accountID), "shell")
	return &clone, nil
}

func accountSaveDir(accountID int64) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	return filepath.Join(account.AccountRoot(accountID), "files")
}

func accountShellUser(userID string) string {
	accountID, _, err := store.ParseScopedUserID(userID)
	if err != nil || runtime.GOOS == "windows" {
		return ""
	}
	return account.AccountUsername(accountID)
}

func accountIsAdmin(services accountRuntimeServices, userID string) bool {
	accountID, _, err := store.ParseScopedUserID(userID)
	if err != nil {
		return false
	}
	return accountIsAdminID(services, accountID)
}

func accountIsAdminID(services accountRuntimeServices, accountID int64) bool {
	if services.db == nil {
		return false
	}
	item, ok, err := services.db.GetAccount(accountID)
	return err == nil && ok && item.IsAdmin
}

func accountPolicyFor(services accountRuntimeServices, account store.Account) messaging.AccountPolicy {
	if services.db == nil {
		return messaging.AccountPolicy{}
	}
	settings, err := services.db.GetAccountSettings(account.ID)
	if err != nil {
		log.Printf("[account] 读取账号设置失败（账号 %d），能力开关按全关处理：%v", account.ID, err)
	}
	return messaging.AccountPolicy{
		Admin: account.IsAdmin,
		Image: settings.ImageEnabled,
		Video: settings.VideoEnabled,
		Vibe:  settings.VibeEnabled,
	}
}

func installAccountPolicy(handler *messaging.Handler, services accountRuntimeServices, accountID int64) {
	if handler == nil || services.db == nil {
		return
	}
	load := func() (messaging.AccountPolicy, bool) {
		account, ok, err := services.db.GetAccount(accountID)
		if err != nil || !ok {
			return messaging.AccountPolicy{}, false
		}
		return accountPolicyFor(services, account), true
	}
	handler.SetAccountPolicyLoader(load)
	handler.SetAccountStore(services.db)
	if policy, ok := load(); ok {
		handler.SetAccountPolicy(policy)
	}
}

func (m *runtimeManager) setupFor(account store.Account, handler *messaging.Handler) *messaging.AccountSetup {
	return accountSetupFor(m.services, account, handler)
}

// accountSetupFor wires the WeChat /setup wizard to one account's rows. After a
// change the cached agents are dropped so the next message uses the new key.
func accountSetupFor(services accountRuntimeServices, account store.Account, handler *messaging.Handler) *messaging.AccountSetup {
	if services.db == nil || services.secrets == nil || services.catalog == nil {
		return nil
	}
	return &messaging.AccountSetup{
		DB:        services.db,
		Vault:     services.secrets,
		Catalog:   services.catalog,
		AccountID: account.ID,
		Owner:     account.OwnerUserID,
		OnChanged: func() {
			handler.RefreshAgents()
			handler.SetAgentMetas(accountAgentMetas(services, account))
		},
	}
}

func accountAgentMetas(services accountRuntimeServices, account store.Account) []messaging.AgentMeta {
	providers, _ := services.db.ListAccountProviders(account.ID)
	metas := make([]messaging.AgentMeta, 0, len(providers))
	for _, item := range providers {
		if !item.Enabled {
			continue
		}
		model, _, _ := services.db.GetAccountModelSelection(account.ID, item.ProviderID)
		display := item.ProviderID
		if catalog, ok := services.catalog.Lookup(item.ProviderID); ok {
			display = catalog.DisplayName
		}
		metas = append(metas, messaging.AgentMeta{Name: item.ProviderID, Type: "http", Command: display, Model: model})
	}
	if account.ID == legacyDefaultAccountID && len(metas) == 0 {
		names := make([]string, 0, len(services.cfg.Agents))
		for name := range services.cfg.Agents {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			agentCfg := services.cfg.Agents[name]
			command := agentCfg.Command
			if agentCfg.Type == "http" {
				command = agentCfg.Endpoint
			}
			metas = append(metas, messaging.AgentMeta{Name: name, Type: agentCfg.Type, Command: command, Model: agentCfg.Model})
		}
	}
	return metas
}

func normalizeProviderName(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	raw = strings.ReplaceAll(raw, " ", "")
	raw = strings.ReplaceAll(raw, "_", "-")
	return raw
}

// copyLegacyAgentLimits borrows tuning from the config.json agent with the same
// name. Only empty fields are filled so an account that already selected a
// model keeps its own endpoint defaults instead of a foreign prompt or a zero
// timeout.
func copyLegacyAgentLimits(target *config.AgentConfig, source config.AgentConfig) {
	intFields := []*int{
		&target.MaxHistory, &target.TimeoutSeconds, &target.MaxInputTokens,
		&target.MaxOutputTokens, &target.HistoryBudgetTokens, &target.ReserveOutputTokens,
		&target.RequestsPerMinute, &target.TokensPerMinute, &target.RequestsPerDay,
		&target.MaxConcurrency,
	}
	sourceInts := []int{
		source.MaxHistory, source.TimeoutSeconds, source.MaxInputTokens,
		source.MaxOutputTokens, source.HistoryBudgetTokens, source.ReserveOutputTokens,
		source.RequestsPerMinute, source.TokensPerMinute, source.RequestsPerDay,
		source.MaxConcurrency,
	}
	for i, dst := range intFields {
		if *dst == 0 && sourceInts[i] > 0 {
			*dst = sourceInts[i]
		}
	}
	if len(target.Models) == 0 {
		target.Models = source.Models
	}
	if len(target.ModelLimits) == 0 {
		target.ModelLimits = source.ModelLimits
	}
}

func newImageGenForAccount(services accountRuntimeServices, accountID int64) *agent.ImageGen {
	if accountID == legacyDefaultAccountID {
		if gen := newImageGen(services.cfg); gen != nil {
			return gen
		}
	}
	key, ok, err := services.accountKey(accountID, "zhipu")
	if err != nil || !ok {
		return nil
	}
	gen := agent.NewImageGen("", key, services.cfg.Image.Model, 0)
	gen.SetSize(services.cfg.Image.Size)
	return gen
}

func newVideoGenForAccount(services accountRuntimeServices, accountID int64) *agent.VideoGen {
	if accountID == legacyDefaultAccountID {
		if gen := newVideoGen(services.cfg); gen != nil {
			return gen
		}
	}
	key, ok, err := services.accountKey(accountID, "zhipu")
	if err != nil || !ok {
		return nil
	}
	return agent.NewVideoGen("", key, services.cfg.Video.Model, 0)
}

func newVideoAnalyzerForAccount(services accountRuntimeServices, accountID int64) agent.VideoAnalyzer {
	if accountID == legacyDefaultAccountID {
		if analyzer := newGeminiVideoAnalyzer(services.cfg); analyzer != nil {
			return analyzer
		}
	}
	key, ok, err := services.accountKey(accountID, "gemini")
	if err != nil || !ok {
		return nil
	}
	cfg := services.cfg.VideoUnderstanding
	cfg.APIKey = key
	return newGeminiVideoAnalyzer(&config.Config{VideoUnderstanding: cfg, Agents: services.cfg.Agents})
}

func (s accountRuntimeServices) accountKey(accountID int64, providerID string) (string, bool, error) {
	material, ok, err := s.db.GetAccountSecretRaw(accountID, providerID)
	if err != nil || !ok {
		return "", false, err
	}
	key, err := s.secrets.Decrypt(accountID, providerID, material)
	return key, err == nil, err
}
