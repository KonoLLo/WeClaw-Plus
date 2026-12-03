package cmd

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/api"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/account"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/retention"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/internal/vault"
	"github.com/fastclaw-ai/weclaw/messaging"
	"github.com/mdp/qrterminal/v3"
	"github.com/spf13/cobra"
)

var (
	foregroundFlag bool
	apiAddrFlag    string
)

func init() {
	startCmd.Flags().BoolVarP(&foregroundFlag, "foreground", "f", false, "Run in foreground (default is background)")
	startCmd.Flags().StringVar(&apiAddrFlag, "api-addr", "", "API server listen address (default 127.0.0.1:18011)")
	rootCmd.AddCommand(startCmd)
}

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "Start the WeChat message bridge (auto-login if needed)",
	RunE:  runStart,
}

func requireAPIToken() error {
	if strings.TrimSpace(os.Getenv("WECLAW_API_TOKEN")) == "" {
		return fmt.Errorf("WECLAW_API_TOKEN 未配置：API 需要认证，服务拒绝启动")
	}
	return nil
}

func runStart(cmd *cobra.Command, args []string) error {
	rotatingLog, err := retention.NewRotateWriter(logFile())
	if err != nil {
		return fmt.Errorf("初始化日志轮转失败：%w", err)
	}
	log.SetOutput(rotatingLog)
	defer rotatingLog.Close()
	if !foregroundFlag {
		if systemdServiceActive() {
			fmt.Println("weclaw.service is active; use 'systemctl restart weclaw' or 'weclaw restart'.")
			return nil
		}
		// Check if login is needed — if so, do it in foreground first, then daemon
		accounts, _ := ilink.LoadAllStoredCredentials()
		if len(accounts) == 0 {
			fmt.Println("No WeChat accounts found, starting login...")
			ctx, cancel := notifyContext(context.Background())
			creds, err := doLogin(ctx)
			cancel()
			if err != nil {
				return fmt.Errorf("login failed: %w", err)
			}
			if err := syncAccountRegistry([]ilink.StoredCredential{localStoredCredential(creds)}); err != nil {
				log.Printf("Warning: failed to sync account registry: %v", err)
			}
		}
		return runDaemon()
	}

	ctx, cancel := notifyContext(context.Background())
	defer cancel()

	// Load all accounts
	accounts, err := ilink.LoadAllStoredCredentials()
	if err != nil {
		return fmt.Errorf("failed to load credentials: %w", err)
	}

	// No accounts — trigger login
	if len(accounts) == 0 {
		log.Println("No WeChat accounts found, starting login...")
		creds, err := doLogin(ctx)
		if err != nil {
			return fmt.Errorf("login failed: %w", err)
		}
		accounts = append(accounts, localStoredCredential(creds))
	}

	// Load config and auto-detect agents
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	if err := requireAPIToken(); err != nil {
		return err
	}

	ilink.ConfigureChannel(cfg.Channel.BotAgent, cfg.Channel.RouteTag)
	ilink.ConfigureInbound(cfg.Inbound.DebounceMS, cfg.Inbound.MaxBatch, cfg.Inbound.AttachmentDebounceMS)
	messaging.ConfigureMediaDownload(cfg.Channel.MediaDownload.TimeoutMS, cfg.Channel.MediaDownload.IdleTimeoutMS)
	messaging.ConfigureErrorNotices(cfg.Channel.ErrorNotices)

	if config.DetectAndConfigure(cfg) {
		if err := config.Save(cfg); err != nil {
			log.Printf("Warning: failed to save auto-detected config: %v", err)
		} else {
			path, _ := config.ConfigPath()
			log.Printf("Auto-detected agents saved to %s", path)
		}
	}

	// Log all available agents
	if len(cfg.Agents) > 0 {
		names := make([]string, 0, len(cfg.Agents))
		for name := range cfg.Agents {
			names = append(names, name)
		}
		log.Printf("Available agents: %v (default: %s)", names, cfg.DefaultAgent)
	}

	// Serialize runtime config writes: /model and /search source can save from
	// separate message goroutines and must not interleave truncated writes.
	var cfgSaveMu sync.Mutex
	saveCfg := func(mutate func()) error {
		cfgSaveMu.Lock()
		defer cfgSaveMu.Unlock()
		mutate()
		return config.Save(cfg)
	}

	officeRoots := []string{messaging.DefaultAttachmentWorkspace()}
	if cfg.SaveDir != "" {
		officeRoots = append(officeRoots, cfg.SaveDir)
	}
	if cfg.Vibe.Root != "" {
		officeRoots = append(officeRoots, cfg.Vibe.Root)
	}
	if cfg.ServerShell.WorkDir != "" {
		officeRoots = append(officeRoots, cfg.ServerShell.WorkDir)
	}
	officeEditor, err := messaging.NewOfficeEditor(cfg.Office, officeRoots)
	if err != nil {
		log.Printf("[office] disabled: %v", err)
	} else if officeEditor != nil {
		log.Printf("[office] enabled roots=%v", officeRoots)
	}

	// Create handler with an agent factory for on-demand agent creation
	var runtimeServices accountRuntimeServices
	legacyAccount := store.Account{ID: legacyDefaultAccountID}
	handler := messaging.NewHandler(
		func(ctx context.Context, name string) agent.Agent {
			admin := false
			if runtimeServices.db != nil {
				if current, ok, err := runtimeServices.db.GetAccount(legacyDefaultAccountID); err == nil && ok {
					admin = current.IsAdmin
				}
			}
			baseCfg, err := accountAgentBaseConfig(cfg, legacyDefaultAccountID, admin)
			if err != nil {
				log.Printf("[account] 主账号 OS 身份不可用：%v", err)
				return nil
			}
			if runtime.GOOS != "windows" {
				baseCfg.ServerShell.User = account.AccountUsername(legacyDefaultAccountID)
				baseCfg.ServerShell.WorkDir = filepath.Join(account.AccountRoot(legacyDefaultAccountID), "shell")
			}
			persona, personaSet := accountPersona(runtimeServices, legacyDefaultAccountID)
			applyAccountPersonaConfig(baseCfg, persona, personaSet)
			baseCfg.ServerShell.PrivilegeChecker = func() bool { return accountIsAdminID(runtimeServices, legacyDefaultAccountID) }
			if runtimeServices.db != nil && runtimeServices.secrets != nil && runtimeServices.catalog != nil {
				if accountCfg, ok := accountAgentConfigFor(runtimeServices, legacyAccount, name); ok {
					return createHTTPAgent(ctx, baseCfg, name, accountCfg, accountOfficeFor(runtimeServices, legacyDefaultAccountID))
				}
			}
			return createAgentByName(ctx, baseCfg, name, accountOfficeFor(runtimeServices, legacyDefaultAccountID))
		},
		func(name string) error {
			return saveCfg(func() { cfg.DefaultAgent = name })
		},
	)
	handler.SetVideoAnalyzer(newGeminiVideoAnalyzer(cfg))
	location := time.Local
	tz := strings.TrimSpace(cfg.Timezone)
	if tz == "" {
		tz = strings.TrimSpace(cfg.Heartbeat.Timezone)
	}
	if tz != "" {
		if parsed, err := time.LoadLocation(tz); err == nil {
			location = parsed
		} else {
			log.Printf("[time] invalid timezone %q, using local: %v", tz, err)
		}
	}
	handler.SetTimeLocation(location)

	dbPath, err := store.DefaultDBPath()
	var taskCenter *messaging.TaskCenter
	var checkpointManager *messaging.CheckpointManager
	var knowledgeManager *messaging.KnowledgeManager
	var artifactManager *messaging.ArtifactManager
	var memoryStore *messaging.MemoryStore
	var appStore *store.DB
	var accountStorage *storage.Manager
	var accountVault *vault.Vault
	var accountRoots []string
	providerCatalog := provider.Default()
	splitPaths, splitErr := store.SplitPaths(cfg.Storage.Split, cfg.Storage.Dir, dbPath)
	if err != nil {
		return fmt.Errorf("无法定位账号数据库：%w", err)
	} else if splitErr != nil {
		return fmt.Errorf("拆库配置无效：%w", splitErr)
	} else if openedStore, err := store.OpenLayout(splitPaths); err != nil {
		return fmt.Errorf("无法打开账号数据库：%w", err)
	} else {
		appStore = openedStore
		accountStorage = newStorageManager(appStore)
		defer appStore.Close()
		go store.StartMaintenance(ctx, appStore)
		go messaging.StartArchiveColdStorage(ctx, appStore)
		go StartStorageRetention(ctx, appStore, accountStorage)
		if err := syncAccountsWithStore(appStore, accounts); err != nil {
			log.Printf("Warning: failed to sync account registry: %v", err)
		}
		migrateLegacyPersona(appStore, cfg, legacyDefaultAccountID)
		if runtime.GOOS != "windows" {
			registered, err := appStore.ListAccounts()
			if err != nil {
				return fmt.Errorf("读取账号注册表失败：%w", err)
			}
			for _, item := range registered {
				if item.Status != "active" {
					continue
				}
				if err := account.EnsureAccountUser(item.ID); err != nil {
					return fmt.Errorf("初始化账号 %d 的独立 OS 用户失败：%w", item.ID, err)
				}
				accountRoots = append(accountRoots, account.AccountRoot(item.ID))
				if officeEditor != nil {
					officeEditor.AddRoots(account.AccountRoot(item.ID))
				}
			}
		}
		secretVault, vaultErr := vault.Open(weclawDir())
		if vaultErr != nil {
			return fmt.Errorf("账号密钥库不可用，拒绝启动：%w", vaultErr)
		} else {
			accountVault = secretVault
			if accountID, hasAccount := legacyMigrationAccountID(appStore); hasAccount {
				result, migrateErr := account.MigrateLegacyAgents(appStore, accountVault, providerCatalog, cfg, accountID)
				if migrateErr != nil {
					log.Printf("Warning: legacy provider migration failed: %v", migrateErr)
				} else if len(result.Copied) > 0 || len(result.Existing) > 0 {
					log.Printf("[account] legacy providers migrated: copied=%v existing=%v unmapped=%v", result.Copied, result.Existing, result.Unmapped)
				}
			}
		}
		taskCenter = messaging.NewTaskCenter(appStore)
		taskCenter.MarkInterrupted()
		handler.SetTaskCenter(taskCenter)
		checkpointManager = messaging.NewCheckpointManager(appStore)
		if accountStorage != nil {
			checkpointManager.SetQuotaChecker(func(userID string, bytes int64) error {
				accountID, _, err := store.ParseScopedUserID(userID)
				if err != nil {
					return err
				}
				return accountStorage.CheckWrite(accountID, bytes)
			})
		}
		if runtime.GOOS != "windows" {
			checkpointManager.SetUserResolver(accountShellUser)
		}
		handler.SetCheckpointManager(checkpointManager)
		go checkpointManager.StartCleanup(ctx)
		handler.SetUsageStore(appStore)
		handler.SetSessionStore(appStore)
		handler.SetOXYZConfig(cfg.OXYZ)
		handler.SetLifeConfig(cfg.Life)
		agent.SetDefaultRecallHandler(handler.RecallChat)
		relationManager := messaging.NewRelationManager(appStore, location)
		if cfg.Relation.Enabled != nil && !*cfg.Relation.Enabled {
			relationManager.SetEnabled(false)
		}
		handler.SetRelationManager(relationManager)
		if cfg.Archive.Enabled != nil && !*cfg.Archive.Enabled {
			handler.SetArchiveEnabled(false)
		}
		if cfg.Memory.EvidenceGate != nil && !*cfg.Memory.EvidenceGate {
			handler.SetEvidenceGate(false)
		}
		knowledgeManager = messaging.NewKnowledgeManager(appStore)
		handler.SetKnowledgeManager(knowledgeManager)
		artifactManager = messaging.NewArtifactManager(appStore)
		handler.SetArtifactManager(artifactManager)
		messaging.InstallShellArtifactObserver(artifactManager)
		if legacyPath, err := messaging.DefaultLegacyMemoryStorePath(); err == nil {
			if migrated, err := appStore.MigrateMemoryJSON(legacyPath); err != nil {
				log.Printf("Warning: failed to migrate legacy memory: %v", err)
			} else if migrated {
				log.Printf("Memory store: migrated %s into %s", legacyPath, dbPath)
			}
		}
		if value, err := messaging.NewMemoryStoreWithDB(appStore); err != nil {
			log.Printf("Warning: failed to load memory store: %v", err)
		} else {
			memoryStore = value
			handler.SetMemoryStore(value)
			log.Printf("Memory store: %s", dbPath)
		}
	}

	if appStore != nil {
		handler.SetPersona(
			func() string { return effectiveAccountPersona(runtimeServices, legacyDefaultAccountID) },
			func(persona string) error { return appStore.SetAccountPersona(legacyDefaultAccountID, persona) },
		)
	}

	if img := newImageGen(cfg); img != nil {
		handler.SetImageGen(img)
	}
	if vg := newVideoGen(cfg); vg != nil {
		handler.SetVideoGen(vg)
	}
	var webSearch agent.Searcher
	if ws := newWebSearch(cfg); ws != nil {
		webSearch = ws
		handler.SetWebSearch(ws)
	}
	handler.SetAutoSearch(cfg.Search.AutoSearchEnabled())
	handler.SetAutoSearchSaver(func(on bool) error {
		disabled := !on
		return saveCfg(func() { cfg.Search.DisableAuto = &disabled })
	})
	var tts *agent.TTS
	if value := newTTS(); value != nil {
		tts = value
		handler.SetTTS(tts)
	}
	if appStore != nil && accountVault != nil {
		if err := appStore.MigrateLegacyUserScopes(); err != nil {
			// Keep the account namespace consistent even when migration fails:
			// falling back to the raw user ID made every scoped write fail.
			log.Printf("Warning: failed to migrate user namespaces: %v", err)
		}
		if err := appStore.MigrateAutoSearchDefaultOff(); err != nil {
			log.Printf("Warning: failed to turn auto search off for existing accounts: %v", err)
		}
		handler.SetAccountID(legacyDefaultAccountID)
		log.Printf("[account] main handler stores conversation state under account %d", legacyDefaultAccountID)
	}
	var vibeManager *messaging.VibeManager
	if vibe, err := messaging.NewVibeManager(cfg.Vibe, cfg.ServerShell.User, webSearch); err != nil {
		log.Printf("[vibe] disabled: %v", err)
	} else if vibe != nil {
		vibeManager = vibe
		handler.SetVibeManager(vibe)
		vibe.SetTaskCenter(taskCenter)
		vibe.SetCheckpointManager(checkpointManager)
		vibe.SetKnowledgeManager(knowledgeManager)
		vibe.SetArtifactManager(artifactManager)
		if len(cfg.AllowedUsers) > 0 {
			vibe.SetLegacyOwner(cfg.AllowedUsers[0])
		}
		go vibe.StartCleanup(ctx)
		log.Printf("[vibe] enabled root=%s", cfg.Vibe.Root)
		if runtime.GOOS != "windows" {
			vibe.SetShellUserResolver(accountShellUser)
		}
		vibe.SetPrivilegedResolver(func(userID string) bool {
			return accountIsAdmin(runtimeServices, userID)
		})
	}

	if err := ReconcileHardQuotas(appStore, accountStorage); err != nil {
		return err
	}
	handler.SetStorageManager(accountStorage)
	if accountStorage != nil && cfg.SaveDir == "" {
		handler.SetSaveDir(filepath.Join(accountStorage.AccountRoot(legacyDefaultAccountID), "files"))
	}
	if accountStorage != nil {
		accountStorage.OnExceeded = func(accountID int64) error {
			if vibeManager != nil {
				vibeManager.CleanupExpiredForAccount(accountID)
			}
			if artifactManager != nil {
				if _, err := artifactManager.CleanAccount(accountID); err != nil {
					return err
				}
			}
			return nil
		}
	}

	// Populate agent metas for /status
	var cronStore *messaging.CronStore
	if cronStorePath, err := messaging.DefaultCronStorePath(); err != nil {
		log.Printf("Warning: failed to resolve cron store path: %v", err)
	} else {
		cronStore = messaging.NewCronStore(cronStorePath)
		if err := cronStore.Load(); err != nil {
			log.Printf("Warning: failed to load cron store: %v", err)
		}
	}

	extraMonitorBots := make(map[string]struct{})
	var accountRuntimes *runtimeManager
	runtimeServices = accountRuntimeServices{
		cfg: cfg, db: appStore, secrets: accountVault, catalog: providerCatalog,
		office: officeEditor, searcher: webSearch, tts: tts, taskCenter: taskCenter,
		checkpoints: checkpointManager, knowledge: knowledgeManager, artifacts: artifactManager,
		storage: accountStorage,
		vibe:    vibeManager,
		memory:  memoryStore, cron: cronStore,
	}
	if appStore != nil && accountVault != nil {
		accountRuntimes = newRuntimeManager(runtimeServices)
		defer accountRuntimes.Close()
		if memoryStore != nil {
			if readDB, err := store.OpenReadOnly(splitPaths.ReadOnlyPath()); err != nil {
				log.Printf("[reflection] read-only handle unavailable: %v", err)
			} else {
				defer readDB.Close()
				// 复盘按账号路由：模型与通知都走该账号自己的 runtime，
				// 禁止一个账号使用另一个账号的 Key 或机器人身份。
				agentFor := func(accountID int64) agent.Agent {
					if accountID == legacyDefaultAccountID {
						return handler.DefaultAgent()
					}
					if rt := accountRuntimes.Get(accountID); rt != nil {
						return rt.handler.DefaultAgent()
					}
					return nil
				}
				botFor := func(accountID int64) string {
					if accountID == legacyDefaultAccountID && len(accounts) > 0 {
						return accounts[0].Credentials.ILinkBotID
					}
					if rt := accountRuntimes.Get(accountID); rt != nil && rt.creds != nil {
						return rt.creds.ILinkBotID
					}
					return ""
				}
				reflection := messaging.NewReflectionManager(appStore, readDB, memoryStore, agentFor, botFor, location, cfg.Reflection.DailyTokenBudget)
				handler.SetReflectionManager(reflection)
				go reflection.Start(ctx)
				budget := cfg.Reflection.DailyTokenBudget
				if budget <= 0 {
					budget = 20000
				}
				log.Printf("[reflection] scheduler started (day/week/month, budget=%d tokens)", budget)
				if cfg.OXYZ.EnabledOrDefault() {
					retellOn := cfg.OXYZ.Retell == nil || *cfg.OXYZ.Retell
					go messaging.StartOXYZNightly(ctx, appStore, agentFor, location, retellOn, cfg.Life)
					log.Printf("[oxyz] nightly scheduler started (retell=%v)", retellOn)
				}
				if cfg.OXYZ.EnabledOrDefault() && (cfg.OXYZ.Proactive == nil || *cfg.OXYZ.Proactive) {
					sendProactive := func(accountID int64, userID, text string) error {
						client := accountRuntimes.AccountClients()[accountID]
						if client == nil {
							return fmt.Errorf("账号客户端未就绪")
						}
						return messaging.SendTextReply(ctx, client, userID, text, "", messaging.NewClientID())
					}
					allowProactive := func(id int64) bool {
						account, ok, err := appStore.GetAccount(id)
						return err == nil && ok && account.Status == "active"
					}
					go messaging.StartOXYZProactive(ctx, appStore, agentFor, botFor, sendProactive,
						allowProactive, location)
					log.Printf("[oxyz] proactive engine started (all active accounts)")
				}
				messaging.StartDiskAlert(ctx, appStore, func() []messaging.DiskAlertTarget {
					targets := make([]messaging.DiskAlertTarget, 0, len(accounts))
					for _, acc := range accounts {
						if acc.Credentials == nil {
							continue
						}
						targets = append(targets, messaging.DiskAlertTarget{
							BotID: acc.Credentials.ILinkBotID, UserID: acc.Credentials.ILinkUserID,
						})
					}
					return targets
				})
			}
		}
		legacyAccount.OwnerUserID = accounts[0].Credentials.ILinkUserID
		installAccountPolicy(handler, runtimeServices, legacyDefaultAccountID)
		if dir := accountSaveDir(legacyDefaultAccountID); dir != "" {
			handler.SetSaveDir(dir)
		}
		handler.SetAccountSetup(accountSetupFor(runtimeServices, legacyAccount, handler))
		if allAccounts, err := appStore.ListAccounts(); err == nil {
			for _, item := range allAccounts {
				if item.ID == legacyDefaultAccountID || item.Status != "active" || item.BotID == "" {
					continue
				}
				extraMonitorBots[item.BotID] = struct{}{}
				account := item
				go accountRuntimes.RunMonitor(ctx, account)
				log.Printf("[account] started independent runtime for account %d (bot_id=%s)", item.ID, item.BotID)
			}
		}
		loginCallbacks := messaging.AccountLoginCallbacks{
			FetchQR: func(loginCtx context.Context) (string, string, error) {
				qr, err := ilink.FetchQRCode(loginCtx)
				if err != nil {
					return "", "", err
				}
				return qr.QRCodeImgContent, qr.QRCode, nil
			},
			Poll: ilink.PollQRStatus,
			SaveAndStart: func(creds *ilink.Credentials) (int64, error) {
				if creds == nil || strings.TrimSpace(creds.ILinkBotID) == "" {
					return 0, fmt.Errorf("扫码返回的凭据不完整")
				}
				if err := ilink.SaveCredentials(creds); err != nil {
					return 0, err
				}
				if err := syncAccountsWithStore(appStore, []ilink.StoredCredential{localStoredCredential(creds)}); err != nil {
					return 0, err
				}
				registered, ok, err := appStore.GetAccountByBotID(creds.ILinkBotID)
				if err != nil || !ok {
					return 0, fmt.Errorf("扫码账号未写入注册表")
				}
				if runtime.GOOS != "windows" {
					if err := account.EnsureAccountUser(registered.ID); err != nil {
						return 0, err
					}
					if accountStorage != nil {
						if err := accountStorage.ApplyHardQuota(registered.ID); err != nil {
							return 0, err
						}
					}
					artifactManager.AddRootsForAccount(registered.ID, account.AccountRoot(registered.ID))
					if officeEditor != nil {
						officeEditor.AddRoots(account.AccountRoot(registered.ID))
					}
				}
				if _, err := accountRuntimes.Start(ctx, registered); err != nil {
					return 0, err
				}
				go accountRuntimes.RunMonitor(ctx, registered)
				return registered.ID, nil
			},
		}
		handler.SetAccountLoginCallbacks(loginCallbacks)
		accountRuntimes.SetLoginCallbacks(loginCallbacks)
	}

	var metas []messaging.AgentMeta
	if runtimeServices.db != nil {
		metas = accountAgentMetas(runtimeServices, legacyAccount)
	} else {
		for name, agCfg := range cfg.Agents {
			command := agCfg.Command
			if agCfg.Type == "http" {
				command = agCfg.Endpoint
			}
			metas = append(metas, messaging.AgentMeta{Name: name, Type: agCfg.Type, Command: command, Model: agCfg.Model})
		}
	}
	workDirs := make(map[string]string, len(cfg.Agents))
	for name, agCfg := range cfg.Agents {
		if agCfg.Cwd != "" {
			workDirs[name] = agCfg.Cwd
		}
	}
	handler.SetAgentMetas(metas)
	handler.SetAgentWorkDirs(workDirs)

	// Load custom aliases from agent configs
	handler.SetCustomAliases(config.BuildAliasMap(cfg.Agents))

	// Set save directory for images/files if configured
	if cfg.SaveDir != "" && runtime.GOOS == "windows" {
		handler.SetSaveDir(cfg.SaveDir)
		log.Printf("Image save directory: %s", cfg.SaveDir)
	}

	// Initialize cron scheduler
	allowedUsers := append([]string(nil), cfg.AllowedUsers...)
	if len(allowedUsers) == 0 && legacyAccount.OwnerUserID != "" {
		allowedUsers = []string{legacyAccount.OwnerUserID}
	}
	handler.SetAllowedUsers(allowedUsers)
	if len(allowedUsers) == 0 {
		log.Printf("[handler] no bound WeChat user for account %d; incoming messages will be denied", legacyDefaultAccountID)
	}
	if cronStore != nil {
		handler.SetCronStore(cronStore)

		// Use the first account's client for sending cron messages
		firstClient := ilink.NewClient(accounts[0].Credentials)
		targetUser := cfg.Heartbeat.TargetUser

		mainAgent := func(name string) agent.Agent {
			if name == "" {
				return handler.GetDefaultAgent()
			}
			ag, err := handler.GetAgent(ctx, name)
			if err != nil {
				return nil
			}
			return ag
		}
		cronScheduler := messaging.NewCronScheduler(cronStore, firstClient, targetUser, mainAgent)
		cronScheduler.SetScopeResolver(func(botID, rawUserID string) string {
			if ref, ok := accountRuntimeBots(accountRuntimes)[botID]; ok {
				return ref.handler.ScopedUser(rawUserID)
			}
			return handler.ScopedUser(rawUserID)
		})
		cronScheduler.SetRouteResolver(func(botID string) (*ilink.Client, func(string) agent.Agent, bool) {
			if botID == firstClient.BotID() {
				return firstClient, mainAgent, true
			}
			ref, ok := accountRuntimeBots(accountRuntimes)[botID]
			if !ok {
				return nil, nil, false
			}
			owned := ref.handler
			return ref.client, func(name string) agent.Agent {
				if name == "" {
					return owned.GetDefaultAgent()
				}
				ag, err := owned.GetAgent(ctx, name)
				if err != nil {
					return nil
				}
				return ag
			}, true
		})
		go cronScheduler.Start(ctx)

		// Start heartbeat runner
		if cfg.Heartbeat.Enabled {
			hbRunner, err := messaging.NewHeartbeatRunner(cfg.Heartbeat, firstClient, targetUser, handler.GetDefaultAgent)
			if err != nil {
				log.Printf("Warning: failed to start heartbeat runner: %v", err)
			} else {
				go hbRunner.Start(ctx)
			}
		}
	}

	// Start default agent initialization in background so monitors can start immediately.
	// Capture both names now so later config mutations do not register the started
	// agent under the wrong key.
	configDefaultAgent := cfg.DefaultAgent
	initialDefaultAgent := configDefaultAgent
	if appStore != nil {
		if settings, err := appStore.GetAccountSettings(legacyDefaultAccountID); err == nil {
			if name := strings.TrimSpace(settings.DefaultAgent); name != "" {
				initialDefaultAgent = name
			}
		}
	}
	go func() {
		if initialDefaultAgent == "" {
			log.Println("No default agent configured, staying in echo mode")
			return
		}
		log.Printf("Initializing default agent %q in background...", initialDefaultAgent)
		ag, err := handler.GetAgent(ctx, initialDefaultAgent)
		if (err != nil || ag == nil) && initialDefaultAgent != configDefaultAgent && configDefaultAgent != "" {
			log.Printf("Default agent %q unavailable, falling back to config %q", initialDefaultAgent, configDefaultAgent)
			initialDefaultAgent = configDefaultAgent
			ag, err = handler.GetAgent(ctx, initialDefaultAgent)
		}
		if err != nil || ag == nil {
			log.Printf("Failed to initialize default agent %q, staying in echo mode", initialDefaultAgent)
		} else {
			handler.SetDefaultAgent(initialDefaultAgent, ag)
		}
	}()

	// Start HTTP API server for sending messages
	var clients []*ilink.Client
	botClients := make(map[string]*ilink.Client)
	for _, c := range accounts {
		client := ilink.NewClient(c.Credentials)
		clients = append(clients, client)
		botClients[c.Credentials.ILinkBotID] = client
	}
	// Resolve API addr: flag > env/config > default
	apiAddr := cfg.APIAddr // already includes env override from loadEnv
	if apiAddrFlag != "" {
		apiAddr = apiAddrFlag
	}
	apiServer := api.NewServer(clients, apiAddr)
	if appStore != nil {
		if defaultAccount, ok, err := appStore.GetAccount(legacyDefaultAccountID); err == nil && ok {
			apiServer.SetDefaultBot(defaultAccount.BotID)
		}
	}
	apiServer.SetContextTokens(handler.ContextTokens())
	apiServer.SetAccounts(func(botID string) (*ilink.Client, *sync.Map, bool) {
		if ref, ok := accountRuntimeBots(accountRuntimes)[botID]; ok {
			return ref.client, ref.handler.ContextTokens(), true
		}
		client, ok := botClients[botID]
		return client, handler.ContextTokens(), ok
	})
	go func() {
		if err := apiServer.Run(ctx); err != nil {
			log.Printf("API server error: %v", err)
		}
	}()

	for _, c := range clients {
		if err := c.NotifyStart(ctx); err != nil {
			log.Printf("[%s] notify start failed (advisory): %v", c.BotID(), err)
		}
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, c := range clients {
			if err := c.NotifyStop(stopCtx); err != nil {
				log.Printf("[%s] notify stop failed (advisory): %v", c.BotID(), err)
			}
		}
	}()

	// Start monitors immediately — they will use echo mode until agent is ready
	go handler.StartMediaCleanup(ctx)
	log.Printf("Starting message bridge for %d account(s)...", len(accounts))

	var wg sync.WaitGroup
	for _, creds := range accounts {
		if _, managed := extraMonitorBots[creds.Credentials.ILinkBotID]; managed {
			continue
		}
		wg.Add(1)
		go func(c *ilink.Credentials) {
			defer wg.Done()
			runMonitorWithRestart(ctx, c, handler)
		}(creds.Credentials)
	}

	wg.Wait()
	if appStore != nil {
		appStore.CloseAsync(5 * time.Second)
	}
	log.Println("All monitors stopped")
	return nil
}

// runMonitorWithRestart runs a monitor with automatic restart on failure.
func runMonitorWithRestart(ctx context.Context, creds *ilink.Credentials, handler *messaging.Handler) {
	const maxRestartDelay = 30 * time.Second
	restartDelay := 3 * time.Second

	for {
		log.Printf("[%s] Starting monitor...", creds.ILinkBotID)

		client := ilink.NewClient(creds)
		monitor, err := ilink.NewMonitorWithBatch(client, handler.HandleMessages)
		if err != nil {
			log.Printf("[%s] Failed to create monitor: %v", creds.ILinkBotID, err)
		} else {
			monitor.SetUrgentHandler(handler.HandleUrgentMessage)
			err = monitor.Run(ctx)
		}

		// If context is cancelled, exit
		if ctx.Err() != nil {
			return
		}

		log.Printf("[%s] Monitor stopped: %v, restarting in %s", creds.ILinkBotID, err, restartDelay)
		select {
		case <-time.After(restartDelay):
		case <-ctx.Done():
			return
		}

		// Exponential backoff for restarts, capped
		restartDelay *= 2
		if restartDelay > maxRestartDelay {
			restartDelay = maxRestartDelay
		}
	}
}

// newWebSearch builds the switchable search table. DuckDuckGo needs no key;
// every other provider is listed but unusable until a key exists, so /se can
// say why instead of hiding the option.
func newWebSearch(cfg *config.Config) agent.Searcher {
	ddg := agent.NewDuckDuckGo("", cfg.Search.MaxResults)
	providers := []agent.SearchProvider{
		{Name: "DuckDuckGo", Searcher: ddg},
	}
	key := cfg.Search.APIKey
	if key == "" {
		key = os.Getenv("TAVILY_API_KEY")
	}
	tavily := agent.SearchProvider{Name: "Tavily"}
	if key == "" {
		tavily.Unavailable = "没配 api_key"
	} else {
		tavily.Searcher = agent.NewWebSearch(key, cfg.Search.Endpoint, cfg.Search.MaxResults)
	}
	providers = append(providers, tavily)
	braveKey := strings.TrimSpace(cfg.Search.BraveKey)
	if braveKey == "" {
		braveKey = os.Getenv("BRAVE_API_KEY")
	}
	brave := agent.SearchProvider{Name: "Brave"}
	if braveKey == "" {
		brave.Unavailable = "没配 brave_api_key"
	} else {
		brave.Searcher = agent.NewBraveSearch(braveKey, "", cfg.Search.MaxResults)
	}
	providers = append(providers, brave)
	searxURL := strings.TrimSpace(cfg.Search.SearXNGURL)
	if searxURL == "" {
		searxURL = os.Getenv("SEARXNG_URL")
	}
	searxAuth := strings.TrimSpace(cfg.Search.SearXNGAuth)
	if searxAuth == "" {
		searxAuth = os.Getenv("SEARXNG_AUTH")
	}
	searx := agent.SearchProvider{Name: "SearXNG"}
	if searxURL == "" {
		searx.Unavailable = "没配 searxng_url"
		providers = append(providers, searx)
	} else {
		sx := agent.NewSearXNG(searxURL, searxAuth, cfg.Search.MaxResults)
		searx.Searcher = sx
		providers = append(providers, searx)
		// Merged source only makes sense when both halves exist.
		providers = append(providers, agent.SearchProvider{
			Name:     "合并",
			Searcher: agent.NewMergeSearch(sx, ddg, cfg.Search.MaxResults),
		})
	}
	pool := agent.NewSearchPool(providers, cfg.Search.Provider)
	log.Printf("[search] current engine: %s", pool.Name())
	return pool
}

// endpointHost normalizes a URL to its lowercase hostname for key matching.
func endpointHost(endpoint string) string {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// keyForGeneratorEndpoint picks an http agent key that belongs to the same
// provider as the generator endpoint. Zhipu's image/video APIs share the GLM
// agent's key, while the default agent (Gemini) key is rejected with 1000.
// Same-host agents win; the default agent key stays as the legacy fallback.
func keyForGeneratorEndpoint(cfg *config.Config, endpoint string) string {
	host := endpointHost(endpoint)
	if host != "" {
		if a, ok := cfg.Agents[cfg.DefaultAgent]; ok && a.Type == "http" && a.APIKey != "" && endpointHost(a.Endpoint) == host {
			return a.APIKey
		}
		names := make([]string, 0, len(cfg.Agents))
		for name := range cfg.Agents {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			a := cfg.Agents[name]
			if a.Type == "http" && a.APIKey != "" && endpointHost(a.Endpoint) == host {
				return a.APIKey
			}
		}
	}
	if a, ok := cfg.Agents[cfg.DefaultAgent]; ok && a.Type == "http" {
		return a.APIKey
	}
	return ""
}

// newImageGen builds the text-to-image generator. The key comes from the
// image section, else an agent on the same provider host, else the default
// http agent's key, else ZHIPU_API_KEY; with none of those the feature stays
// off rather than failing every draw.
func newImageGen(cfg *config.Config) *agent.ImageGen {
	ic := cfg.Image
	key := ic.APIKey
	if key == "" {
		endpoint := ic.Endpoint
		if endpoint == "" {
			endpoint = agent.DefaultImageEndpoint
		}
		key = keyForGeneratorEndpoint(cfg, endpoint)
	}
	if key == "" {
		key = os.Getenv("ZHIPU_API_KEY")
	}
	if key == "" {
		log.Printf("[image] no api_key; /image disabled")
		return nil
	}
	timeout := time.Duration(ic.TimeoutSeconds) * time.Second
	g := agent.NewImageGen(ic.Endpoint, key, ic.Model, timeout)
	g.SetSize(ic.Size)
	log.Printf("[image] text-to-image ready: model=%s size=%s", g.Model(), g.Size())
	return g
}

// newVideoGen builds the text-to-video generator. The key comes from the video
// section, else the image section, else an agent on the same provider host,
// else the default http agent's key, else ZHIPU_API_KEY; with none of those
// /视频 stays off.
func newVideoGen(cfg *config.Config) *agent.VideoGen {
	vc := cfg.Video
	key := vc.APIKey
	if key == "" {
		key = cfg.Image.APIKey
	}
	if key == "" {
		endpoint := vc.Endpoint
		if endpoint == "" {
			endpoint = agent.DefaultVideoEndpoint
		}
		key = keyForGeneratorEndpoint(cfg, endpoint)
	}
	if key == "" {
		key = os.Getenv("ZHIPU_API_KEY")
	}
	if key == "" {
		log.Printf("[video] no api_key; /视频 disabled")
		return nil
	}
	timeout := time.Duration(vc.TimeoutSeconds) * time.Second
	g := agent.NewVideoGen(vc.Endpoint, key, vc.Model, timeout)
	g.SetSize(vc.Size)
	g.SetQuality(vc.Quality)
	g.SetWithAudio(vc.WithAudio)
	log.Printf("[video] text-to-video ready: model=%s size=%s quality=%s", g.Model(), g.Size(), g.Quality())
	return g
}

// createAgentByName creates and starts an agent by its config name.
// Returns nil if the agent is not configured or fails to start.
func createAgentByName(ctx context.Context, cfg *config.Config, name string, office *messaging.OfficeEditor) agent.Agent {
	return createAgentByNameWithCwd(ctx, cfg, name, "", office)
}

func createAgentByNameWithCwd(ctx context.Context, cfg *config.Config, name, cwd string, office *messaging.OfficeEditor) agent.Agent {
	agCfg, ok := cfg.Agents[name]
	if !ok {
		log.Printf("[agent] %q not found in config", name)
		return nil
	}
	workDir := agCfg.Cwd
	if cwd != "" {
		workDir = cwd
	}

	switch agCfg.Type {
	case "acp":
		ag := agent.NewACPAgent(agent.ACPAgentConfig{
			Command:      agCfg.Command,
			Args:         agCfg.Args,
			Cwd:          workDir,
			Env:          agCfg.Env,
			User:         cfg.ServerShell.User,
			Model:        agCfg.Model,
			SystemPrompt: agCfg.SystemPrompt,
		})
		if err := ag.Start(ctx); err != nil {
			log.Printf("[agent] failed to start ACP agent %q: %v", name, err)
			return nil
		}
		log.Printf("[agent] started ACP agent: %s (command=%s, type=%s, model=%s)", name, agCfg.Command, agCfg.Type, agCfg.Model)
		return ag
	case "cli":
		ag := agent.NewCLIAgent(agent.CLIAgentConfig{
			Name:         name,
			Command:      agCfg.Command,
			Args:         agCfg.Args,
			Cwd:          workDir,
			Env:          agCfg.Env,
			User:         cfg.ServerShell.User,
			Model:        agCfg.Model,
			SystemPrompt: agCfg.SystemPrompt,
		})
		log.Printf("[agent] created CLI agent: %s (command=%s, type=%s, model=%s)", name, agCfg.Command, agCfg.Type, agCfg.Model)
		return ag
	case "http":
		primary := createHTTPAgent(ctx, cfg, name, agCfg, office)
		if primary == nil {
			return nil
		}
		fallbacks := make(map[string]*agent.HTTPAgent)
		for _, fallbackName := range agCfg.FallbackAgents {
			fallbackCfg, ok := cfg.Agents[fallbackName]
			if !ok || fallbackCfg.Type != "http" {
				continue
			}
			if fallback := createHTTPAgent(ctx, cfg, fallbackName, fallbackCfg, office); fallback != nil {
				fallbacks[fallbackName] = fallback
			}
		}
		if len(fallbacks) > 0 {
			log.Printf("[agent] model fallback routing enabled for %q: %v", name, agCfg.FallbackAgents)
			return agent.NewRoutingAgent(primary, fallbacks, agCfg.FallbackAgents)
		}
		return primary
	default:
		log.Printf("[agent] unknown type %q for %q", agCfg.Type, name)
		return nil
	}
}

func createHTTPAgent(ctx context.Context, cfg *config.Config, name string, agCfg config.AgentConfig, office *messaging.OfficeEditor) *agent.HTTPAgent {
	if agCfg.Endpoint == "" {
		log.Printf("[agent] HTTP agent %q has no endpoint", name)
		return nil
	}
	var shell *agent.ServerShell
	if cfg.ServerShell.Enabled {
		if len(cfg.AllowedUsers) == 0 {
			log.Printf("[agent] server shell NOT enabled: allowed_users is empty — fill in your own WeChat ID first")
		} else if runtime.GOOS == "windows" {
			log.Printf("[agent] server shell NOT enabled: Windows 暂不支持安全降权")
		} else if strings.TrimSpace(cfg.ServerShell.User) == "" {
			log.Printf("[agent] server shell NOT enabled: server_shell.user is required — ordinary commands must run as an unprivileged user")
		} else {
			shell = agent.NewServerShell(cfg.ServerShell.TimeoutSeconds, cfg.ServerShell.MaxOutputKB, cfg.ServerShell.User)
			shell.AllowPrivileged = cfg.ServerShell.AllowPrivileged
			shell.PrivilegeChecker = cfg.ServerShell.PrivilegeChecker
			shell.WorkDir = strings.TrimSpace(cfg.ServerShell.WorkDir)
			if err := shell.Validate(); err != nil {
				log.Printf("[agent] server shell NOT enabled: %v", err)
				shell = nil
			} else {
				log.Printf("[agent] server shell enabled for %q (identity=%q, work_dir=%q, timeout=%s, max_output=%dKB)", name, shell.User, shell.WorkDir, shell.Timeout, shell.MaxOutputBytes>>10)
			}
		}
	}
	stateKey := name
	if strings.TrimSpace(agCfg.StateKey) != "" {
		stateKey = agCfg.StateKey
	}
	ag := agent.NewHTTPAgent(agent.HTTPAgentConfig{
		Endpoint:            agCfg.Endpoint,
		Protocol:            strings.TrimSpace(agCfg.Protocol),
		APIKey:              agCfg.APIKey,
		Headers:             agCfg.Headers,
		Model:               agCfg.Model,
		SystemPrompt:        agCfg.SystemPrompt,
		MaxHistory:          agCfg.MaxHistory,
		Models:              agCfg.Models,
		Name:                stateKey,
		Timeout:             time.Duration(agCfg.TimeoutSeconds) * time.Second,
		Shell:               shell,
		Office:              office,
		MaxInputTokens:      agCfg.MaxInputTokens,
		MaxOutputTokens:     agCfg.MaxOutputTokens,
		HistoryBudgetTokens: agCfg.HistoryBudgetTokens,
		ReserveOutputTokens: agCfg.ReserveOutputTokens,
		RPM:                 agCfg.RequestsPerMinute,
		TPM:                 agCfg.TokensPerMinute,
		RPD:                 agCfg.RequestsPerDay,
		MaxConcurrency:      agCfg.MaxConcurrency,
		ModelLimits:         agCfg.ModelLimits,
		ToolResultBudget:    agent.DefaultToolResultBudget,
	})
	log.Printf("[agent] created HTTP agent: %s (endpoint=%s, model=%s)", name, agCfg.Endpoint, agCfg.Model)
	return ag
}

// doLogin runs the interactive QR login flow and returns credentials.
func doLogin(ctx context.Context) (*ilink.Credentials, error) {
	fmt.Println("Fetching QR code...")
	qr, err := ilink.FetchQRCode(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch QR code: %w", err)
	}

	fmt.Println("\nScan this QR code with WeChat:")
	fmt.Println()
	qrterminal.GenerateWithConfig(qr.QRCodeImgContent, qrterminal.Config{
		Level:          qrterminal.L,
		Writer:         os.Stdout,
		HalfBlocks:     true,
		BlackChar:      qrterminal.BLACK_BLACK,
		WhiteBlackChar: qrterminal.WHITE_BLACK,
		WhiteChar:      qrterminal.WHITE_WHITE,
		BlackWhiteChar: qrterminal.BLACK_WHITE,
		QuietZone:      1,
	})
	fmt.Printf("\nQR URL: %s\n", qr.QRCodeImgContent)
	fmt.Println("\nWaiting for scan...")

	lastStatus := ""
	creds, err := ilink.PollQRStatus(ctx, qr.QRCode, func(status string) {
		if status != lastStatus {
			lastStatus = status
			switch status {
			case "scaned":
				fmt.Println("QR code scanned! Please confirm on your phone.")
			case "confirmed":
				fmt.Println("Login confirmed!")
			case "expired":
				fmt.Println("QR code expired.")
			}
		}
	})
	if err != nil {
		return nil, err
	}

	if err := ilink.SaveCredentials(creds); err != nil {
		return nil, fmt.Errorf("failed to save credentials: %w", err)
	}

	dir, _ := ilink.CredentialsPath()
	fmt.Printf("\nLogin successful! Credentials saved to %s\n", dir)
	fmt.Printf("Bot ID: %s\n\n", creds.ILinkBotID)
	return creds, nil
}

// --- Account registry ---

func localStoredCredential(creds *ilink.Credentials) ilink.StoredCredential {
	dir, _ := ilink.AccountsDir()
	return ilink.StoredCredential{
		Credentials: creds,
		Path:        filepath.Join(dir, ilink.NormalizeAccountID(creds.ILinkBotID)+".json"),
		AddedAt:     time.Now(),
	}
}

func syncAccountRegistry(stored []ilink.StoredCredential) error {
	dbPath, err := store.DefaultDBPath()
	if err != nil {
		return err
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	return syncAccountsWithStore(db, stored)
}

func syncStoredAccounts(db *store.DB) error {
	stored, err := ilink.LoadAllStoredCredentials()
	if err != nil {
		return err
	}
	return syncAccountsWithStore(db, stored)
}

func legacyMigrationAccountID(db *store.DB) (int64, bool) {
	account, ok, err := db.GetAccount(legacyDefaultAccountID)
	if err != nil || !ok {
		return 0, false
	}
	return account.ID, true
}

func syncAccountsWithStore(db *store.DB, stored []ilink.StoredCredential) error {
	mapped := make([]store.SyncedCredential, 0, len(stored))
	for _, item := range stored {
		if item.Credentials == nil {
			continue
		}
		mapped = append(mapped, store.SyncedCredential{
			BotID:       item.Credentials.ILinkBotID,
			OwnerUserID: item.Credentials.ILinkUserID,
			CreatedAt:   item.AddedAt,
		})
	}
	return db.SyncAccounts(mapped)
}

// --- Daemon mode ---

func weclawDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".weclaw")
}

func pidFile() string {
	return filepath.Join(weclawDir(), "weclaw.pid")
}

func logFile() string {
	return filepath.Join(weclawDir(), "weclaw.log")
}

func systemdServiceActive() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	out, err := exec.Command("systemctl", "is-active", "weclaw").Output()
	return err == nil && strings.TrimSpace(string(out)) == "active"
}

// runDaemon spawns weclaw start (without --daemon) as a background process.
func runDaemon() error {
	// Kill any existing weclaw processes before starting a new one
	stopAllWeclaw()

	// Ensure log directory exists
	if err := os.MkdirAll(weclawDir(), 0o700); err != nil {
		return fmt.Errorf("create weclaw dir: %w", err)
	}

	// Re-exec ourselves without --daemon
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find executable: %w", err)
	}

	cmd := exec.Command(exe, "start", "-f")
	setSysProcAttr(cmd)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}

	// Save PID
	pid := cmd.Process.Pid
	os.WriteFile(pidFile(), []byte(fmt.Sprintf("%d", pid)), 0o644)

	// Detach — don't wait
	cmd.Process.Release()

	fmt.Printf("weclaw started in background (pid=%d)\n", pid)
	fmt.Printf("Log: %s\n", logFile())
	fmt.Printf("Stop: weclaw stop\n")
	return nil
}

func readPid() (int, error) {
	data, err := os.ReadFile(pidFile())
	if err != nil {
		return 0, err
	}
	var pid int
	if _, err := fmt.Sscanf(string(data), "%d", &pid); err != nil {
		return 0, err
	}
	return pid, nil
}

// stopAllWeclaw kills all running weclaw processes (by PID file and by process scan).
func stopAllWeclaw() {
	exe, err := os.Executable()
	if err != nil {
		log.Printf("[stop] cannot resolve current executable: %v", err)
		return
	}
	if pid, err := readPid(); err == nil && processExists(pid) {
		if processMatchesExecutable(pid, exe) {
			if p, err := os.FindProcess(pid); err == nil {
				_ = signalTerminate(p)
			}
		} else {
			log.Printf("[stop] PID %d does not belong to %s; refusing to terminate", pid, exe)
		}
	}
	os.Remove(pidFile())
	killByName(exe)
	time.Sleep(500 * time.Millisecond)
}

func newTTS() *agent.TTS {
	t := agent.NewTTS("")
	if !t.Available() {
		log.Printf("[tts] edge-tts not found; voice disabled")
		return nil
	}
	log.Printf("[tts] edge-tts ready: default=%s", t.Voice())
	return t
}
