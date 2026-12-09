package main

// 阶段①第 5 批：注入点收口（不做两路径归一）。
//
// 本文件让 `handler.SetXxx(...)` 在**装配路径上只由 applyDeps 一处调用**：
//   - buildAccount（每账号）与 wireDeps（legacy 主账号）各自构造自己的 Deps 值，
//     **注入集合逐项不变**——本批不给非主账号新增 Relation / AutoSearch / 任何能力。
//   - 「归一」（两条路径共用同一构造）**不属于本批**。
//
// ⚠ 已知限制（登记，不当绿灯）：
//  1. `runStart` 后续段（cmd/start.go 的 37 个注入点）**未收口**——其中
//     `SetSaveDir` 被调用 3 次（后者覆盖前者）、`SetDefaultAgent` 在后台 goroutine 里、
//     多数注入分散在条件分支内；搬进同一个 applyDeps 会改变求值顺序与覆盖语义。
//     收口条件：先把 runStart 的装配段整体抽进 wire.go（后续批次）。
//  2. 17 个 setter 的参数是**具体指针类型**（*RelationManager / *TaskCenter / …），
//     Go 无法为其注 Noop ⇒ `Deps` 里的可选能力仍用 nil 表达「未启用」，
//     与第 4 批 §8.1 登记的六条 `!= nil` 守卫同源。**这是豁免，不是绿灯**：
//     收口批次 = 第 6 批（setter 改接口 + Noop）。
//  3. `SetLifeConfig(cfg config.LifeConfig)` 是值类型配置，注不进 `noopLife{}`
//     （设计 §1.2.1）⇒ 登记豁免，行为由 TestSetLifeConfigZeroValueBehavior 钉住。
//  4. `Unconditional` 标志位是为了**不改变 legacy 行为**而引入的：legacy 路径搬前
//     只调 SetVideoAnalyzer / SetTimeLocation 两个 setter；若 applyDeps 对它无条件调用
//     其余 25 个（其中 SetStorageManager 带全局副作用 setDefaultOfficeStorageManager /
//     agent.SetDefaultShellQuotaChecker），就是行为变更。标志位让「不调用」显式可见。

import (
	"fmt"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/messaging"
)

// PersonaDeps 是 SetPersona 的两个闭包（get / save）。
type PersonaDeps struct {
	Get  func() string
	Save func(string) error
}

// Unconditional 标记「搬前无条件调用」的那些 setter，本路径是否调用。
// 账号路径全 true；legacy 路径全 false（它搬前只注 VideoAnalyzer / Location）。
type Unconditional struct {
	AccountID       bool
	Storage         bool
	SaveDir         bool
	Setup           bool
	DefaultName     bool
	AutoSearch      bool
	AutoSearchSaver bool
	AllowedUsers    bool
	AgentMetas      bool
	CustomAliases   bool
}

// Deps 承载 handler 的全部注入。
type Deps struct {
	// —— 必填（nil ⇒ validateDeps 报错）——
	DB *store.DB

	// —— 可选能力：接口型（可注 Noop）——
	Searcher      agent.Searcher
	VideoAnalyzer agent.VideoAnalyzer

	// —— 可选能力：具体指针型（无法注 Noop，见文件头豁免）——
	Storage     *storage.Manager
	TTS         *agent.TTS
	Memory      *messaging.MemoryStore
	Cron        *messaging.CronStore
	Vibe        *messaging.VibeManager
	TaskCenter  *messaging.TaskCenter
	Checkpoints *messaging.CheckpointManager
	Knowledge   *messaging.KnowledgeManager
	Artifacts   *messaging.ArtifactManager
	Login       *messaging.AccountLoginCallbacks

	// —— 值 / 配置型 ——
	AccountID int64
	OXYZ      config.OXYZConfig
	// Life 是生活引擎配置。批 9 补件：账号路径此前不注 ⇒ messaging/life.go 的 advanceLife 里
	// Enabled 短路让该账号永远没有生活事实；v1 已补（见阶段文档 §10）。
	Life            config.LifeConfig
	SaveDir         string // 原 cfg.SaveDir
	SaveDirOverride string // 原 accountSaveDir(account.ID)，非空时覆盖 SaveDir
	DefaultName     string
	AutoSearch      bool
	AutoSearchSaver func(bool) error
	AllowedUsers    []string
	AgentMetas      []messaging.AgentMeta
	CustomAliases   map[string]string
	Location        *time.Location
	Unconditional   Unconditional

	// —— 依赖 handler 实例的构造器 ——
	Persona   PersonaDeps
	PolicyFor func(h *messaging.Handler)
	SetupFor  func(h *messaging.Handler) *messaging.AccountSetup
}

// validateDeps 做构造期必填断言：缺必填依赖就返回错误（不是静默跳过）。
//
// ⚠ 范围：只校验必填字段。可选能力为 nil 是**合法**的（例：没装 edge-tts 时 TTS 必为 nil；
// 若把可选能力也做成必填，会把「没装 edge-tts」变成启动失败 = 行为变更）。
// 可选能力的 nil 由 applyDeps 跳过对应 setter，语义与搬前逐项一致。
func validateDeps(d Deps) error {
	if d.DB == nil {
		return fmt.Errorf("Deps.DB 必填（账号数据库句柄），当前为 nil")
	}
	return nil
}

// applyDeps 是装配路径上**唯一**调用 handler.SetXxx 的地方。
// 逐项条件与搬前的 buildAccount / wireDeps 一一对应（见各行注释）。
func applyDeps(h *messaging.Handler, d Deps) {
	if d.Unconditional.AccountID { // 搬前：handler.SetAccountID(account.ID) 无条件
		h.SetAccountID(d.AccountID)
	}
	if d.Unconditional.Storage { // 搬前：handler.SetStorageManager(m.services.storage) 无条件（可为 nil）
		h.SetStorageManager(d.Storage)
	}
	if d.DB != nil { // 搬前：if m.services.db != nil { handler.SetPersona(...) }
		if d.Persona.Get != nil || d.Persona.Save != nil {
			h.SetPersona(d.Persona.Get, d.Persona.Save)
		}
	}
	if d.PolicyFor != nil { // 搬前：installAccountPolicy(handler, m.services, account.ID)
		d.PolicyFor(h)
	}
	if d.DB != nil { // 搬前：if m.services.db != nil { …8 个 setter… }
		h.SetTaskCenter(d.TaskCenter)
		h.SetCheckpointManager(d.Checkpoints)
		h.SetUsageStore(d.DB)
		h.SetSessionStore(d.DB)
		h.SetOXYZConfig(d.OXYZ)
		// 批 9 补件：同形照抄 v1 的 _server/cmd/account_runtime.go 里那行
		// `handler.SetLifeConfig(m.services.cfg.Life)`，同样在 db != nil 块内）。
		// 不注会让重构版把 v1 刚修好的「账号有生活事实」弄没。
		// 批 8：来源标 account，与 legacy 的 config 区分（三态可打印）。
		// ⚠ 门控仍只看 Enabled —— Source 只做可观测性，不得改行为。
		h.SetLifeConfigFrom(d.Life, "account")
		h.SetKnowledgeManager(d.Knowledge)
		h.SetArtifactManager(d.Artifacts)
	}
	if d.Searcher != nil { // 搬前：if m.services.searcher != nil
		h.SetWebSearch(d.Searcher)
	}
	if d.TTS != nil { // 搬前：if m.services.tts != nil（豁免：具体指针型）
		h.SetTTS(d.TTS)
	}
	if d.Memory != nil { // 搬前：if m.services.memory != nil（豁免）
		h.SetMemoryStore(d.Memory)
	}
	if d.Cron != nil { // 搬前：if m.services.cron != nil（豁免）
		h.SetCronStore(d.Cron)
	}
	if d.Unconditional.SaveDir { // 搬前两次调用，后者覆盖前者
		if d.SaveDir != "" {
			h.SetSaveDir(d.SaveDir)
		}
		if d.SaveDirOverride != "" {
			h.SetSaveDir(d.SaveDirOverride)
		}
	}
	if d.Vibe != nil { // 搬前：if m.services.vibe != nil（豁免：第 4 批 §8.1 的 A18 现场）
		h.SetVibeManager(d.Vibe)
	}
	if d.SetupFor != nil { // 搬前：handler.SetAccountSetup(m.setupFor(account, handler)) 无条件
		h.SetAccountSetup(d.SetupFor(h))
	}
	if d.Login != nil && d.Login.FetchQR != nil { // 搬前：if login.FetchQR != nil
		h.SetAccountLoginCallbacks(*d.Login)
	}
	if d.Unconditional.DefaultName { // 搬前：handler.SetDefaultName(settings.DefaultAgent) 无条件
		h.SetDefaultName(d.DefaultName)
	}
	if d.Unconditional.AutoSearch { // 搬前：handler.SetAutoSearch(settings.AutoSearch) 无条件
		h.SetAutoSearch(d.AutoSearch)
	}
	if d.Unconditional.AutoSearchSaver && d.AutoSearchSaver != nil {
		h.SetAutoSearchSaver(d.AutoSearchSaver)
	}
	if d.Unconditional.AllowedUsers { // 搬前：if owner != "" {…} else { SetAllowedUsers(nil) }
		h.SetAllowedUsers(d.AllowedUsers)
	}
	if d.Unconditional.AgentMetas { // 搬前：handler.SetAgentMetas(...) 无条件
		h.SetAgentMetas(d.AgentMetas)
	}
	if d.Unconditional.CustomAliases { // 搬前：handler.SetCustomAliases(...) 无条件
		h.SetCustomAliases(d.CustomAliases)
	}
	if d.VideoAnalyzer != nil { // legacy 独有；账号侧搬前根本不调
		h.SetVideoAnalyzer(d.VideoAnalyzer)
	}
	if d.Location != nil { // legacy 独有；账号侧搬前根本不调（B2：保持 time.Local 回退）
		h.SetTimeLocation(d.Location)
	}
}
