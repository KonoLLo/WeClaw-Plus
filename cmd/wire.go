package main

// 装配根骨架（阶段①第 3 批，2026-12-04）。
//
// 本批只做「抽函数」，不改控制流、不改求值顺序、不改行为：
//   - buildApp    = 原 runStart 的配置加载段（符号 runStart 内的 config.Load → wireDeps 调用；
//                   搬前在 cmd/start.go:104-134）+ cfgSaveMu/saveCfg（搬前 :136-144）
//                   + 调用 wireDeps；尚未包含 App.Run（App 类型属第 4 批 Deps/Noop 批次）。
//   - wireDeps    = 原 runStart 的 office / legacy Handler / location 装配段
//                   （搬前在 cmd/start.go:146-210）。
//   - buildAccount= 原 runtimeManager.newHandler 的函数体（符号 runtimeManager.newHandler；
//                   搬前在 cmd/account_runtime.go:119-189）。
//
// ⚠ 批 11：以上行号一律是**搬前**位置，只作辅助；判读请以符号名为准（行号必漂）。
//
// 逐字等价口径：被搬段落的语句、条件、错误处理、日志文案与顺序全部原样；
// 差异只有三种形态——函数边界（return err ⇒ return nil, err / 调用点 if err != nil）、
// 返回值（跨段共享变量改为 appDeps 字段）、接收者（runtimeServices 由局部变量改为指针参数，
// 闭包内解引用 *runtimeServices 取到与原来相同的「最新已赋值」值）。
//
// 红线（2026-12-04 18:2x 按现状重写，批 8 第一件）：
// 仍然不做 —— ① 合并两处 NewHandler（start.go 的 legacy 与 account_runtime.go 的每账号，
//             属后面的批）；② 给非主账号补 SetTimeLocation（legacy 独有，账号侧搬前不调）；
//             ③ 统一密钥优先级（B3，不可逆项，只写方案不开工）；④ 删 SetXxx 系列。
// 已经做了 —— **账号路径的生活引擎配置已在批 9 L1 补件接上**：
//             `cmd/deps.go` 的 `applyDeps` 里调 `h.SetLifeConfigFrom(d.Life, "account")`
//             （符号名为主、行号为辅——行号必漂，批 8 已把 SetLifeConfig 升级为
//             SetLifeConfigFrom）。同形照抄 v1 的 `_server/cmd/account_runtime.go`
//             里的 `handler.SetLifeConfig(m.services.cfg.Life)`。
//             旧注释写的「不给非主账号补 SetLifeConfig」**已过期且与事实相反**，
//             留着会让下一批读者误以为账号路径不该接生活引擎——故整段重写。
//             依据：必读第 0 份 §5 红线「账号 2/3 生活引擎：开」；不接的代价是
//             `messaging/life.go` 的 `advanceLife` 里 `!h.lifeSettings().Enabled` 短路让该账号
//             永远没有生活事实，重构版上线会把 v1 刚修好的东西弄没。
//             ⚠ 阶段① B1「搬包不得顺手改行为」这条约束本身**仍然有效**——
//             它约束的是搬包时不得顺手改，不是永远不许接；批 9 是显式接线批。

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/account"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/messaging"
)

// appDeps 是装配根的产物集合：runStart 后续段落读取的就是这些值。
// 本批只收口 buildApp/wireDeps 抽出的那几个，尚未扩成设计 §0.2 的全接口 Deps（第 4 批）。
type appDeps struct {
	cfg          *config.Config
	saveCfg      func(mutate func()) error
	officeEditor *messaging.OfficeEditor
	handler      *messaging.Handler
	location     *time.Location
}

// buildApp 加载配置并构造依赖集。
// ctx 本批未被所搬段落使用（区间内无 ctx 依赖），保留以对齐设计 §0.2 的 buildApp(ctx, …) 形态，
// 第 4 批接 App.Run 时会真正用到。
func buildApp(ctx context.Context, runtimeServices *accountRuntimeServices, legacyAccount *store.Account) (*appDeps, error) {
	_ = ctx
	// Load config and auto-detect agents
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}
	if err := ensureAPIToken(); err != nil {
		return nil, err
	}

	ilink.ConfigureChannel(cfg.Channel.BotAgent, cfg.Channel.RouteTag)
	ilink.ConfigureInbound(cfg.Inbound.DebounceMS, cfg.Inbound.MaxBatch, cfg.Inbound.AttachmentDebounceMS)
	// B10③：上传文件的回捞窗口与 monitor 的 attachment_debounce 同一个配置源，0 走默认 5s。
	messaging.ConfigureIncomingFileWait(time.Duration(cfg.Inbound.AttachmentDebounceMS) * time.Millisecond)
	messaging.ConfigureMediaDownload(cfg.Channel.MediaDownload.TimeoutMS, cfg.Channel.MediaDownload.IdleTimeoutMS)
	// P1-62：失败回执默认开，config 里只有显式写 error_notices=false 才静音。
	if cfg.Channel.ErrorNotices != nil {
		messaging.ConfigureErrorNotices(*cfg.Channel.ErrorNotices)
	}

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

	deps, err := wireDeps(ctx, cfg, saveCfg, runtimeServices, legacyAccount)
	if err != nil {
		return nil, err
	}
	deps.cfg = cfg
	deps.saveCfg = saveCfg
	return deps, nil
}

// wireDeps 构造 office 编辑器、legacy 主 Handler 与时区。
//
// legacyAccount 以指针传入（阶段①第 4 批 C4）：原实现里 factory 闭包捕获的是 runStart 的
// 局部变量本身，runStart 后续会在 start.go 给它写 OwnerUserID；按值传参会让闭包读到快照，
// 与原实现不等价。指针 + 闭包内 *legacyAccount 保持「读到最新已赋值」语义。
//
// ⚠ 约束：闭包只读 legacyAccount 的 ID 与 OwnerUserID。B4／P1-59 之后 shellGate 需要 owner，
// 于是这里新增了一处 OwnerUserID 读取，等价性核对如下（12-09 现读）：owner 在 start.go:492
// 由 legacyOwnerUserID 定稿，早于任何一次 agent 构造——handler.getDefaultAgent 在
// defaultName 为空时直接返回 nil（handler.go:457）不碰工厂，而 defaultName 直到 start.go:661
// 的 SetDefaultAgent 才被赋值；cron(:621)/heartbeat(:629) 都在 492 之后。
// 所以闭包读到的永远是已定稿的 owner，"指针读到最新值"这条在这里是想要的语义。
// runtimeServices 以指针传入：原实现里 factory 闭包捕获的是 runStart 的局部变量，
// 该变量在 runStart 后续段落才被赋值；指针 + 闭包内 *runtimeServices 保持「读到最新已赋值」语义。
func wireDeps(ctx context.Context, cfg *config.Config, saveCfg func(mutate func()) error, runtimeServices *accountRuntimeServices, legacyAccount *store.Account) (*appDeps, error) {
	_ = ctx
	officeRoots := []string{messaging.DefaultAttachmentWorkspace()}
	if cfg.SaveDir != "" {
		officeRoots = append(officeRoots, cfg.SaveDir)
	}
	// B4／P1-59：office 可见的 vibe 根与 vibe 实际用的根必须同一个解析处算出来，
	// 否则会出现"项目在账号根父目录、office 却只允许 config 那个旧路径"的读不到文件。
	if root := effectiveVibeRoot(runtime.GOOS, cfg); root != "" {
		officeRoots = append(officeRoots, root)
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
			// 批 8 R9：不再整体覆写 baseCfg.Agents，改由消费点统一写入。
			persona, personaSet := accountPersona(*runtimeServices, legacyDefaultAccountID)
			baseCfg.ServerShell.PrivilegeChecker = func() bool { return accountIsAdminID(*runtimeServices, legacyDefaultAccountID) }
			if runtimeServices.db != nil && runtimeServices.secrets != nil && runtimeServices.catalog != nil {
				if accountCfg, ok := accountAgentConfigFor(*runtimeServices, *legacyAccount, name); ok {
					created := createHTTPAgent(ctx, baseCfg, name, accountCfg, accountOfficeFor(*runtimeServices, legacyDefaultAccountID), accountShellChecker(*runtimeServices, legacyDefaultAccountID), legacyAccount.OwnerUserID)
					if created != nil {
						logNoFallbackConfigured(name, legacyDefaultAccountID, enabledProviderCount(runtimeServices.db, legacyDefaultAccountID))
					}
					return created
				}
			}
			return createAgentByName(ctx, baseCfg, name, accountOfficeFor(*runtimeServices, legacyDefaultAccountID), persona, personaSet, legacyDefaultAccountID, accountShellChecker(*runtimeServices, legacyDefaultAccountID), legacyAccount.OwnerUserID)
		},
		func(name string) error {
			return saveCfg(func() { cfg.DefaultAgent = name })
		},
	)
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
	// 第 5 批：注入点收口到 applyDeps。legacy 路径搬前只调 SetVideoAnalyzer /
	// SetTimeLocation 两个 setter，故 Unconditional 全 false（见 deps.go 文件头第 4 条）。
	applyDeps(handler, Deps{
		VideoAnalyzer: newGeminiVideoAnalyzer(cfg),
		Location:      location,
	})
	return &appDeps{officeEditor: officeEditor, handler: handler, location: location}, nil
}

// buildAccount 是单账号 Handler 的装配（原 runtimeManager.newHandler 函数体逐字搬入）。
// 本批不与 legacy 主 Handler 合并（第 4 批），仅把函数体搬到装配根文件。
func buildAccount(m *runtimeManager, account store.Account) *messaging.Handler {
	factory := func(ctx context.Context, name string) agent.Agent {
		return m.createAgent(ctx, account, name)
	}
	saveDefault := func(name string) error {
		return m.services.db.SetAccountDefaultAgent(account.ID, name)
	}
	handler := messaging.NewHandler(factory, saveDefault)

	// 第 5 批：注入点收口到 applyDeps。以下读取在搬前分散在注入过程中，
	// 现提前到构造 Deps 时——全部是只读计算（DB 读 / 纯函数），求值顺序变化不改变结果。
	m.mu.Lock()
	login := m.services.login
	m.mu.Unlock()
	settings, err := m.services.db.GetAccountSettings(account.ID)
	if err != nil {
		log.Printf("[account] 读取账号设置失败（账号 %d），能力开关按全关处理：%v", account.ID, err)
	}

	// Each bot serves only the WeChat user who scanned it. An empty owner denies
	// all messages instead of inheriting another account's allowlist.
	var allowedUsers []string
	if account.OwnerUserID != "" {
		allowedUsers = []string{account.OwnerUserID}
	}

	d := Deps{
		DB:          m.services.db,
		Searcher:    m.services.searcher,
		Storage:     m.services.storage,
		TTS:         m.services.tts,
		Memory:      m.services.memory,
		Cron:        m.services.cron,
		Vibe:        m.services.vibe,
		TaskCenter:  m.services.taskCenter,
		Checkpoints: m.services.checkpoints,
		Knowledge:   m.services.knowledge,
		Artifacts:   m.services.artifacts,
		Login:       &login,
		AccountID:   account.ID,
		OXYZ:        m.services.cfg.OXYZ,
		// 批 9 补件：同形照抄 v1（_server/cmd/account_runtime.go:144）。
		Life:    m.services.cfg.Life,
		SaveDir: m.services.cfg.SaveDir,

		SaveDirOverride: accountSaveDir(account.ID),
		DefaultName:     settings.DefaultAgent,
		AutoSearch:      settings.AutoSearch,
		AutoSearchSaver: func(on bool) error {
			return m.services.db.SetAccountAutoSearch(account.ID, on)
		},
		AllowedUsers:  allowedUsers,
		AgentMetas:    accountAgentMetas(m.services, account),
		CustomAliases: config.BuildAliasMap(m.services.cfg.Agents),
		Unconditional: Unconditional{
			AccountID: true, Storage: true, SaveDir: true, Setup: true,
			DefaultName: true, AutoSearch: true, AutoSearchSaver: true,
			AllowedUsers: true, AgentMetas: true, CustomAliases: true,
		},
		Persona: PersonaDeps{
			Get:  func() string { return effectiveAccountPersona(m.services, account.ID) },
			Save: func(persona string) error { return m.services.db.SetAccountPersona(account.ID, persona) },
		},
		PolicyFor: func(h *messaging.Handler) { installAccountPolicy(h, m.services, account.ID) },
		SetupFor:  func(h *messaging.Handler) *messaging.AccountSetup { return m.setupFor(account, h) },
	}
	if err := validateDeps(d); err != nil {
		// 构造期必填断言（评审裁定 2）：缺必填依赖就 panic，不是静默跳过。
		// 搬前 db==nil 时会在 GetAccountSettings 处 nil deref panic，语义一致、信息更清晰。
		panic(err)
	}
	applyDeps(handler, d)
	return handler
}
