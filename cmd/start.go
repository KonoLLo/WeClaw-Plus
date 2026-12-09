package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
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
	"github.com/fastclaw-ai/weclaw/internal/policy"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/retention"
	"github.com/fastclaw-ai/weclaw/internal/secrets"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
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

// apiTokenFile 是 API 认证令牌的落盘位置。
func apiTokenFile() string {
	return filepath.Join(weclawDir(), "api_token")
}

// ensureAPIToken 保证 WECLAW_API_TOKEN 一定有值，优先级：显式环境配置 >
// 已落盘的随机串 > 新生成并写盘。API 只监听本机，缺的只是一个随机串，
// 不是只有用户才能提供的东西，因此拒绝启动只会让全新机装完就起不来。
// 生成失败（建目录/写盘被拒）才判致命，此时 API 无法认证。
func ensureAPIToken() error {
	if strings.TrimSpace(os.Getenv("WECLAW_API_TOKEN")) != "" {
		return nil
	}
	path := apiTokenFile()
	if data, err := os.ReadFile(path); err == nil {
		if token := strings.TrimSpace(string(data)); token != "" {
			return os.Setenv("WECLAW_API_TOKEN", token)
		}
	}
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Errorf("生成 API 令牌失败：%w", err)
	}
	token := hex.EncodeToString(buf)
	if err := os.MkdirAll(weclawDir(), 0o700); err != nil {
		return fmt.Errorf("创建 weclaw 目录失败：%w", err)
	}
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("写入 API 令牌失败：%w", err)
	}
	if err := os.Setenv("WECLAW_API_TOKEN", token); err != nil {
		return fmt.Errorf("设置 WECLAW_API_TOKEN 失败：%w", err)
	}
	log.Printf("[api] 未配置 WECLAW_API_TOKEN，已生成随机令牌写入 %s（权限 0600）", path)
	return nil
}

// logStartupAbort 把「终止启动」的错误同时写进 weclaw.log。
// runDaemon 派生的子进程 stdout/stderr 无人接管，只靠 cobra 打印会让
// 开机秒退在日志里留下零痕迹（12-09 新机排障即栽在此）。
func logStartupAbort(err error) {
	if err != nil {
		log.Printf("[start] 启动中止：%v", err)
	}
}

func runStart(cmd *cobra.Command, args []string) (err error) {
	rotatingLog, err := retention.NewRotateWriter(logFile())
	if err != nil {
		return fmt.Errorf("初始化日志轮转失败：%w", err)
	}
	log.SetOutput(rotatingLog)
	defer rotatingLog.Close()
	defer func() { logStartupAbort(err) }()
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

	var runtimeServices accountRuntimeServices
	legacyAccount := store.Account{ID: legacyDefaultAccountID}
	deps, err := buildApp(ctx, &runtimeServices, &legacyAccount)
	if err != nil {
		return err
	}
	cfg := deps.cfg
	saveCfg := deps.saveCfg
	officeEditor := deps.officeEditor
	handler := deps.handler
	location := deps.location

	// 全部有效凭据的 client 表：cron/heartbeat/主动搭话/API 四处共用这一份权威源。
	// 必须在第一个 engine goroutine 启动之前建好。
	var clients []*ilink.Client
	botClients := make(map[string]*ilink.Client)
	for _, c := range accounts {
		client := ilink.NewClient(c.Credentials)
		clients = append(clients, client)
		botClients[c.Credentials.ILinkBotID] = client
	}
	// legacy 默认身份在 DB 打开、账号同步之后由 resolveLegacySender 单一入口解析。
	var firstClient *ilink.Client

	dbPath, err := store.DefaultDBPath()
	var taskCenter *messaging.TaskCenter
	var checkpointManager *messaging.CheckpointManager
	var knowledgeManager *messaging.KnowledgeManager
	var artifactManager *messaging.ArtifactManager
	var memoryStore *messaging.MemoryStore
	var appStore *store.DB
	var accountStorage *storage.Manager
	var accountVault *secrets.Vault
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
		safego.SafeGoLoop("start:runStart:StartMaintenance", func() { store.StartMaintenance(ctx, appStore) })
		safego.SafeGoLoop("start:runStart:StartArchiveColdStorage", func() { messaging.StartArchiveColdStorage(ctx, appStore) })
		safego.SafeGoLoop("start:runStart:StartStorageRetention", func() { StartStorageRetention(ctx, appStore, accountStorage) })
		if err := syncAccountsWithStore(appStore, accounts); err != nil {
			log.Printf("Warning: failed to sync account registry: %v", err)
		}
		migrateLegacyPersona(appStore, cfg, legacyDefaultAccountID)
		firstClient, err = resolveLegacySender(appStore, &legacyAccount, accounts)
		if err != nil {
			return err
		}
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
		secretVault, vaultErr := secrets.Open(weclawDir())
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
		safego.SafeGoLoop("start:runStart:checkpointManager.StartCleanup", func() { checkpointManager.StartCleanup(ctx) })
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
		if err := appStore.MigrateCapabilityOverrides(); err != nil {
			log.Printf("Warning: failed to migrate capability overrides: %v", err)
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
		safego.SafeGoLoop("start:runStart:vibe.StartCleanup", func() { vibe.StartCleanup(ctx) })
		log.Printf("[vibe] enabled root=%s", cfg.Vibe.Root)
		if runtime.GOOS != "windows" {
			vibe.SetShellUserResolver(accountShellUser)
		}
		vibe.SetPrivilegedResolver(func(userID string) bool {
			return accountIsAdmin(runtimeServices, userID)
		})
	}

	// 硬配额失败只告警不终止：见 ReconcileHardQuotas 的口径说明。
	if warn := ReconcileHardQuotas(appStore, accountStorage); warn != "" {
		log.Printf("[quota] %s", warn)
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
	// 批 13G-2（方案 A）：启动存活的装配收口到 monitorAssembly。
	// 上一版五根针全是"本体针"——把 :674/:681/:685 三段接线整块摘掉，套件照样全绿。
	// 守卫与 wg 的**接线**搬进本类型后，摘任一段都有针会红。判据与字面量逐字不改，
	// 所以上线认件（双向 A/B）不用重跑。
	monitors := &monitorAssembly{
		closeStore: func() {
			if appStore != nil {
				appStore.CloseAsync(5 * time.Second)
			}
		},
	}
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
					return legacyBotFor(firstClient, legacyAccount, accountRuntimes, accountID)
				}
				reflection := messaging.NewReflectionManager(appStore, readDB, memoryStore, agentFor, botFor, location, cfg.Reflection.DailyTokenBudget)
				handler.SetReflectionManager(reflection)
				safego.SafeGoLoop("start:runStart:reflection.Start", func() { reflection.Start(ctx) })
				budget := cfg.Reflection.DailyTokenBudget
				if budget <= 0 {
					budget = 20000
				}
				log.Printf("[reflection] scheduler started (day/week/month, budget=%d tokens)", budget)
				if cfg.OXYZ.EnabledOrDefault() {
					retellOn := cfg.OXYZ.Retell == nil || *cfg.OXYZ.Retell
					// 批 12（P1-23b）：签名收口为每账号 resolver；此处仍对所有账号返回同一个 cfg.Life
					// ⇒ 行为与改前逐字相同。P2-1 落地时必须换成与聊天侧同一个三层解析 resolver，不得各写一份。
					safego.SafeGoLoop("start:runStart:StartOXYZNightly", func() {
						messaging.StartOXYZNightly(ctx, appStore, agentFor, location, retellOn,
							func(int64) config.LifeConfig { return cfg.Life })
					})
					log.Printf("[oxyz] nightly scheduler started (retell=%v)", retellOn)
				}
				if cfg.OXYZ.EnabledOrDefault() && (cfg.OXYZ.Proactive == nil || *cfg.OXYZ.Proactive) {
					sendProactive := newProactiveSender(ctx, appStore, botClients)
					allowProactive := func(id int64) bool {
						account, ok, err := appStore.GetAccount(id)
						return err == nil && ok && account.Status == "active"
					}
					safego.SafeGoLoop("start:runStart:StartOXYZProactive", func() {
						messaging.StartOXYZProactive(ctx, appStore, agentFor, botFor, sendProactive,
							allowProactive, location, cfg.OXYZ)
					})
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
		// 同上：默认账号的微信主人按 DB 的 bot_id 对号，不能拿"第一条凭据"顶替。
		// DB 已给出主人时以 DB 为准；DB 缺主人才按"实际发送身份"回落同一条凭据，
		// 保证 client 与 openid 归属同源。
		if strings.TrimSpace(legacyAccount.OwnerUserID) == "" {
			legacyAccount.OwnerUserID = legacyOwnerUserID(legacyAccount, accounts, firstClient)
		}
		installAccountPolicy(handler, runtimeServices, legacyDefaultAccountID)
		if dir := accountSaveDir(legacyDefaultAccountID); dir != "" {
			handler.SetSaveDir(dir)
		}
		handler.SetAccountSetup(accountSetupFor(runtimeServices, legacyAccount, handler))
		if allAccounts, err := appStore.ListAccounts(); err == nil {
			monitors.wireIndependentRuntimes(ctx, allAccounts, legacyDefaultAccountID, extraMonitorBots, accountRuntimes.RunMonitor)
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
				monitors.startManaged(ctx, registered, accountRuntimes.RunMonitor)
				return registered.ID, nil
			},
		}
		handler.SetAccountLoginCallbacks(loginCallbacks)
		accountRuntimes.SetLoginCallbacks(loginCallbacks)
	}
	if firstClient == nil {
		return fmt.Errorf("legacy 默认身份未解析（账号数据库不可用？）")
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
		cronScheduler.SetRouteResolver(buildCronRouteDeps(ctx, firstClient, accountRuntimes, botClients, appStore, legacyDefaultAccountID, mainAgent))
		safego.SafeGoLoop("start:runStart:cronScheduler.Start", func() { cronScheduler.Start(ctx) })

		// Start heartbeat runner
		if cfg.Heartbeat.Enabled {
			hbRunner, err := messaging.NewHeartbeatRunner(cfg.Heartbeat, firstClient, targetUser, handler.GetDefaultAgent)
			if err != nil {
				log.Printf("Warning: failed to start heartbeat runner: %v", err)
			} else {
				safego.SafeGoLoop("start:runStart:hbRunner.Start", func() { hbRunner.Start(ctx) })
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
	safego.SafeGo("start:runStart", func() {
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
	})

	// Start HTTP API server for sending messages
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
	safego.SafeGo("start:runStart+2", func() {
		if err := apiServer.Run(ctx); err != nil {
			log.Printf("API server error: %v", err)
		}
	})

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
	safego.SafeGoLoop("start:runStart:StartMediaCleanup", func() { handler.StartMediaCleanup(ctx) })
	log.Printf("Starting message bridge for %d account(s)...", len(accounts))

	for _, creds := range accounts {
		if _, managed := extraMonitorBots[creds.Credentials.ILinkBotID]; managed {
			continue
		}
		monitors.startUnmanaged(creds.Credentials, func(c *ilink.Credentials) { runMonitorWithRestart(ctx, c, handler) })
	}
	if err := monitors.await(ctx, len(accounts)); err != nil {
		return err
	}
	log.Println("All monitors stopped")
	return nil
}

// resolveCronRoute 是 cron/heartbeat 路由的唯一解析点：
// 先 managed runtime（账号自己的 handler），再全部有效凭据（未纳管账号走
// legacy handler），两者都没有才判不可用。顺序与 API 层同一权威源。
func resolveCronRoute(ctx context.Context, firstClient *ilink.Client, runtimes *runtimeManager, botClients map[string]*ilink.Client, isManaged func(string) bool, mainAgent func(string) agent.Agent) func(string) (*ilink.Client, func(string) agent.Agent, bool) {
	return func(botID string) (*ilink.Client, func(string) agent.Agent, bool) {
		if ref, ok := accountRuntimeBots(runtimes)[botID]; ok {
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
		}
		// 兜底只服务"本来就未纳管"的账号。已注册的独立账号若 runtime 没起来，
		// 借用 legacy handler 等于拿账号 1 的人设/助手、用别人的 bot 发出去；
		// 宁可让这条失败落账（F2 有 3 次上限），也不跨账号借身份。
		// isManaged=nil 是装配错误（未知归属），同样按拒绝处理，不允许 fail-open。
		refused, reason := false, "unavailable"
		if client, ok := botClients[botID]; ok {
			if isManaged != nil && !isManaged(botID) {
				return client, mainAgent, true
			}
			refused = true
			if isManaged == nil {
				reason = "nil_isManaged"
			} else {
				reason = "managed_missing_runtime"
			}
		}
		runtimeKeys := make([]string, 0)
		for key := range accountRuntimeBots(runtimes) {
			runtimeKeys = append(runtimeKeys, key)
		}
		sort.Strings(runtimeKeys)
		firstBot := ""
		if firstClient != nil {
			firstBot = firstClient.BotID()
		}
		log.Printf("[cron] route unavailable: bot=%q firstClient=%q runtimeKeys=%v botClients=%d managedFallbackRefused=%t reason=%s",
			botID, firstBot, runtimeKeys, len(botClients), refused, reason)
		return nil, nil, false
	}
}

// legacyBotFor 是默认账号发送身份的单一判定：复盘与主动搭话都靠它拿 bot。
// 必须用实际发送 client（firstClient）的身份；firstClient 未就绪才退回 DB 身份。
// 读 legacyAccount.BotID 零值正是 P1-23 的形状，此函数是防回归针的落点。
func legacyBotFor(firstClient *ilink.Client, legacyAccount store.Account, runtimes *runtimeManager, accountID int64) string {
	if accountID == legacyDefaultAccountID {
		if firstClient != nil {
			return firstClient.BotID()
		}
		return legacyAccount.BotID
	}
	if runtimes != nil {
		if rt := runtimes.Get(accountID); rt != nil && rt.creds != nil {
			return rt.creds.ILinkBotID
		}
	}
	return ""
}

// legacyOwnerUserID 决定入站白名单兜底用的主人 openid：DB 已给出主人必须保留；
// DB 缺主人才按实际发送 client 的 bot 在凭据表里对号取 openid，
// 保证 client 与 openid 归属同源，禁止拿“第一条凭据”猜主人。
func legacyOwnerUserID(legacyAccount store.Account, accounts []ilink.StoredCredential, sender *ilink.Client) string {
	if strings.TrimSpace(legacyAccount.OwnerUserID) != "" {
		return legacyAccount.OwnerUserID
	}
	if len(accounts) == 0 || accounts[0].Credentials == nil {
		return ""
	}
	ownerCreds := accounts[0].Credentials
	if sender != nil {
		for _, c := range accounts {
			if c.Credentials != nil && c.Credentials.ILinkBotID == sender.BotID() {
				ownerCreds = c.Credentials
				break
			}
		}
	}
	return ownerCreds.ILinkUserID
}

// resolveLegacySender 是 legacy 默认身份的单一装配入口：
// 先从 DB 装载默认账号（BotID/OwnerUserID 的唯一权威源），再解析发送 client。
// 禁止在别处零值构造后再各自补字段——那正是 P1-23 的形状。
func resolveLegacySender(db *store.DB, account *store.Account, accounts []ilink.StoredCredential) (*ilink.Client, error) {
	if db != nil {
		if current, ok, err := db.GetAccount(account.ID); err == nil && ok {
			*account = current
		}
	}
	return resolveLegacyClient(accounts, account.BotID, account.ID)
}

// resolveLegacyClient 决定 legacy 默认身份的发送 client：
// 先按 DB 默认账号的 bot_id 在凭据表里对号；DB 未绑定才回落第一条凭据（必打 Warning）。
// 启动行 `[start] legacy default account %d routed via bot %q` 也在这里打，
// 它是上线冒烟的最快判据。
func resolveLegacyClient(accounts []ilink.StoredCredential, legacyBotID string, legacyAccountID int64) (*ilink.Client, error) {
	if legacyBotID != "" {
		for _, c := range accounts {
			if c.Credentials != nil && c.Credentials.ILinkBotID == legacyBotID {
				client := ilink.NewClient(c.Credentials)
				log.Printf("[start] legacy default account %d routed via bot %q", legacyAccountID, client.BotID())
				return client, nil
			}
		}
	}
	if len(accounts) == 0 || accounts[0].Credentials == nil {
		return nil, fmt.Errorf("没有可用的机器人凭据")
	}
	log.Printf("Warning: legacy default account has no bound credential (db_bot_id=%q); falling back to first stored credential %q",
		legacyBotID, accounts[0].Credentials.ILinkBotID)
	client := ilink.NewClient(accounts[0].Credentials)
	log.Printf("[start] legacy default account %d routed via bot %q", legacyAccountID, client.BotID())
	return client, nil
}

// buildCronRouteDeps 是 cron 路由的实参装配点（唯一）：把 isManaged 的判定
// 与三层解析一起收进来，测试直接打这个构造，改错实参即红。
func buildCronRouteDeps(ctx context.Context, firstClient *ilink.Client, runtimes *runtimeManager, botClients map[string]*ilink.Client, db *store.DB, legacyAccountID int64, mainAgent func(string) agent.Agent) func(string) (*ilink.Client, func(string) agent.Agent, bool) {
	isManaged := func(botID string) bool {
		if db == nil {
			return false
		}
		account, ok, err := db.GetAccountByBotID(botID)
		return err == nil && ok && account.Status == "active" && account.ID != legacyAccountID
	}
	return resolveCronRoute(ctx, firstClient, runtimes, botClients, isManaged, mainAgent)
}

// newProactiveSender 是主动搭话的发送工厂（唯一）：与 cron 共用凭据表。
func newProactiveSender(ctx context.Context, db *store.DB, botClients map[string]*ilink.Client) func(accountID int64, userID, text string) error {
	return func(accountID int64, userID, text string) error {
		client, botID := resolveProactiveClient(db, accountID, botClients)
		if client == nil {
			return fmt.Errorf("账号客户端未就绪（account=%d bot=%q）", accountID, botID)
		}
		return messaging.SendTextReply(ctx, client, userID, text, "", messaging.NewClientID())
	}
}

// resolveProactiveClient 与 cron 同一权威源：按账号的 bot_id 查全部凭据，
// 不再只看 managed runtime（未纳管账号的主动搭话此前必然"客户端未就绪"）。
func resolveProactiveClient(db *store.DB, accountID int64, botClients map[string]*ilink.Client) (*ilink.Client, string) {
	if db == nil {
		return nil, ""
	}
	account, ok, err := db.GetAccount(accountID)
	if err != nil || !ok {
		return nil, ""
	}
	return botClients[account.BotID], account.BotID
}

// monitorAssembly 是"启动存活"这条链的单一装配点（批 13G-2 方案 A）。
// 里面装 1.6.3-fix.1 的全部判据：两类 monitor 的登记、守卫 1、启动行、wg.Wait、守卫 2、脏退出关库。
// 搬动只改位置，**判据与字面量逐字同 v1** ⇒ 现网取证与二进制认件（双向 A/B）不必重跑。
type monitorAssembly struct {
	wg        sync.WaitGroup
	managed   int
	unmanaged int
	// closeStore 在守卫命中（脏退出）与正常收尾时都必须被调用。
	// 注入而非直调 appStore：否则"守卫红了但库没关"这种脏退出无针可查（13G-2 第六根针）。
	closeStore func()
}

// startManaged 把一个独立账号 runtime 纳入 wg（fix.1 ②③ 的收口点，两个调用点共用）。
// 运行期打点 `managed monitor added` 是给登录回调那个调用点用的替身防线：
// 启动期那行 waiting 汇总只打一次，登录账号进没进 wg 在那行上看不出来（评审 13G-2 指出）。
func (a *monitorAssembly) startManaged(ctx context.Context, account store.Account, run func(context.Context, store.Account)) {
	a.wg.Add(1)
	a.managed++
	log.Printf("[start] managed monitor added (account=%d, total=%d)", account.ID, a.managed)
	safego.Run1("start:startManaged", account, func(acct store.Account) {
		defer a.wg.Done()
		run(ctx, acct)
	})
}

// startUnmanaged 把一条未被独立 runtime 接管的凭据纳入 wg（fix.1 ③）。
// ctx 由调用方在 run 闭包里绑好（runMonitorWithRestart 需要 handler，签名不收 ctx）。
func (a *monitorAssembly) startUnmanaged(creds *ilink.Credentials, run func(*ilink.Credentials)) {
	a.wg.Add(1)
	a.unmanaged++
	safego.Run1("start:startUnmanaged", creds, func(c *ilink.Credentials) {
		defer a.wg.Done()
		run(c)
	})
}

// wireIndependentRuntimes 是启动期"给已有账号补独立 runtime"那段循环的装配（fix.1 ②）。
// 抽出来是为了让"这里改成裸 goroutine"这种回退**能被针打到**；跳过条件与日志文案原样保留。
func (a *monitorAssembly) wireIndependentRuntimes(ctx context.Context, accounts []store.Account, skipAccountID int64, extra map[string]struct{}, run func(context.Context, store.Account)) int {
	added := 0
	for _, item := range accounts {
		if item.ID == skipAccountID || item.Status != "active" || item.BotID == "" {
			continue
		}
		extra[item.BotID] = struct{}{}
		account := item
		a.startManaged(ctx, account, run)
		log.Printf("[account] started independent runtime for account %d (bot_id=%s)", item.ID, item.BotID)
		added++
	}
	return added
}

// await 是三段守卫的**接线**：守卫 1 → 启动行 → wg.Wait → 守卫 2 → 收尾关库。
// 任何一段被摘，13G-2 的接线针必须红（13G 那版只有本体针，摘整块接线照样绿）。
func (a *monitorAssembly) await(ctx context.Context, credentials int) error {
	// 守卫 1（fix.1 ④）：无 monitor 可跑时必须可见 FATAL ＋ 非 0 退出码，
	// 否则进程静默秒退，而 unit 是 Restart=always ⇒ 变成看不见的重启循环。
	if err := noMonitorToRunError(a.managed, a.unmanaged, credentials); err != nil {
		log.Printf("[start] FATAL: %v", err)
		a.closeStore()
		return err
	}
	log.Print(waitingOnMonitorsLine(a.managed, a.unmanaged))
	a.wg.Wait()
	// 守卫 2（fix.1 ⑥）：wg 全部返回但 ctx 没被取消 ⇒ 不是正常停服，是 monitor 集体退出。
	if err := monitorsExitedWithoutShutdown(ctx, a.managed, a.unmanaged); err != nil {
		log.Printf("[start] FATAL: %v", err)
		a.closeStore()
		return err
	}
	a.closeStore()
	return nil
}

// noMonitorToRunError 是 fix.1 守卫 1 的判据本体。字面量必须与 v1 逐字同形：
// 现网取证与二进制认件（字面量双向 A/B）都按这几串搜。
func noMonitorToRunError(managed, unmanaged, credentials int) error {
	if managed+unmanaged != 0 {
		return nil
	}
	return fmt.Errorf("no monitor to run (managed=%d, credentials=%d)", managed, credentials)
}

// monitorsExitedWithoutShutdown 是 fix.1 守卫 2 的判据本体。
func monitorsExitedWithoutShutdown(ctx context.Context, managed, unmanaged int) error {
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("all monitors exited without shutdown request (managed=%d, unmanaged=%d)", managed, unmanaged)
}

// waitingOnMonitorsLine 把启动期的"有多少 monitor 在跑"落成一行可读日志（fix.1 ⑤）。
func waitingOnMonitorsLine(managed, unmanaged int) string {
	return fmt.Sprintf("[start] waiting on %d managed-account monitor(s) + %d unmanaged credential(s)", managed, unmanaged)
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

// logNoFallbackConfigured 是 B4-① 的唯一出口：哪些账号在单点裸跑必须一条 grep 可答。
func logNoFallbackConfigured(agentName string, accountID int64, providers int) {
	log.Printf("[agent] no fallback configured (agent=%q, account_id=%d, providers=%d)", agentName, accountID, providers)
}

func enabledProviderCount(db *store.DB, accountID int64) int {
	if db == nil {
		return 0
	}
	providers, err := db.ListAccountProviders(accountID)
	if err != nil {
		return 0
	}
	n := 0
	for _, p := range providers {
		if p.Enabled {
			n++
		}
	}
	return n
}

// accountShellChecker 是 P1-13 的三层解析：全局"装没装" AND（账号三态 → 身份默认）。
// 返回的闭包给 ServerShell.CapabilityChecker 用：false 时命令被显式拒绝、回执可见。
func accountShellChecker(services accountRuntimeServices, accountID int64) func() bool {
	return func() bool {
		if services.cfg == nil || !services.cfg.ServerShell.Enabled {
			return false
		}
		if services.db == nil {
			return policy.IdentityDefault(accountIsAdminID(services, accountID))
		}
		settings, err := services.db.GetAccountSettings(accountID)
		if err != nil {
			return policy.IdentityDefault(accountIsAdminID(services, accountID))
		}
		return settings.ShellEnabled
	}
}

func countHTTPAgents(cfg *config.Config) int {
	n := 0
	for _, c := range cfg.Agents {
		if c.Type == "http" {
			n++
		}
	}
	return n
}

// createAgentByName creates and starts an agent by its config name.
// Returns nil if the agent is not configured or fails to start.
// 批 8 R9：persona/personaSet 由调用方传入，在这里——**最终消费点**——由
// withAccountPersona 统一写入。收口前人设是在 baseCfg.Agents 上整体覆写的
// （applyAccountPersonaConfig），与账号路径的 cfg.SystemPrompt 是两个构造点。
// ⚠ 传 ("", false) 表示「未设置」，此时保留 AgentConfig 原有的 SystemPrompt
// （全局 config 的 legacy 兜底），与收口前 set==false 的行为逐字一致。
func createAgentByName(ctx context.Context, cfg *config.Config, name string, office *messaging.OfficeEditor, persona string, personaSet bool, accountID int64, shellAllowed func() bool) agent.Agent {
	return createAgentByNameWithCwd(ctx, cfg, name, "", office, persona, personaSet, accountID, shellAllowed)
}

func createAgentByNameWithCwd(ctx context.Context, cfg *config.Config, name, cwd string, office *messaging.OfficeEditor, persona string, personaSet bool, accountID int64, shellAllowed func() bool) agent.Agent {
	agCfg, ok := cfg.Agents[name]
	if !ok {
		log.Printf("[agent] %q not found in config", name)
		return nil
	}
	agCfg = withAccountPersona(agCfg, persona, personaSet)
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
		primary := createHTTPAgent(ctx, cfg, name, agCfg, office, shellAllowed)
		if primary == nil {
			return nil
		}
		fallbacks := make(map[string]*agent.HTTPAgent)
		for _, fallbackName := range agCfg.FallbackAgents {
			fallbackCfg, ok := cfg.Agents[fallbackName]
			if !ok || fallbackCfg.Type != "http" {
				continue
			}
			// 批 8 R9：fallback agent 也必须走唯一写入点——旧实现是整体覆写
			// baseCfg.Agents，覆盖面包含 fallback；只套主 agent 会让 fallback
			// 拿不到人设（行为变更）。
			fallbackCfg = withAccountPersona(fallbackCfg, persona, personaSet)
			if fallback := createHTTPAgent(ctx, cfg, fallbackName, fallbackCfg, office, shellAllowed); fallback != nil {
				fallbacks[fallbackName] = fallback
			}
		}
		if len(fallbacks) > 0 {
			log.Printf("[agent] model fallback routing enabled for %q: %v", name, agCfg.FallbackAgents)
			return agent.NewRoutingAgent(primary, fallbacks, agCfg.FallbackAgents)
		}
		// 空集必须留痕：否则"配了 fallback 却一个都没构造出来"与"根本没配"在日志上不可区分。
		logNoFallbackConfigured(name, accountID, countHTTPAgents(cfg))
		return primary
	default:
		log.Printf("[agent] unknown type %q for %q", agCfg.Type, name)
		return nil
	}
}

func createHTTPAgent(ctx context.Context, cfg *config.Config, name string, agCfg config.AgentConfig, office *messaging.OfficeEditor, shellAllowed func() bool) *agent.HTTPAgent {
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
			shell.CapabilityChecker = shellAllowed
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
