package main

// 装配断言测试（阶段①第 4 批 C5）。
//
// 目的：让「摘掉任一条 SetXxx 注入」必须变红——第 3 批实测装配层零测试覆盖
// （摘掉 buildAccount 的 SetPersona 后 build 与 test 全绿）。
//
// 手法：messaging.Handler 的注入结果全部落在未导出字段里，cmd 包没有导出 API 可读，
// 故用 reflect + unsafe.NewAt 读出真实值再断言；legacy（wireDeps）与每账号（buildAccount）
// 各断言一组，第 3 批 §2.2 的 11 项注入差异表逐项覆盖。
//
// 边界（如实声明）：legacy 侧的 SetLifeConfig / SetRelationManager / SetReflectionManager /
// SetArchiveEnabled / SetEvidenceGate / SetImageGen / SetVideoGen / SetAutoSearch /
// SetAgentWorkDirs 由 runStart 在 buildApp 之后注入，本测试无法在不启动服务的前提下捕获，
// 因此这些项在 legacy 组里断言为「wireDeps 返回时仍为零值」，并在注释里标明归属；
// 真正的 legacy-vs-账号 差异断言要等第 5 批把 legacy 注入也收进 wireDeps 后才能补齐。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/provider"
	"github.com/fastclaw-ai/weclaw/internal/secrets"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/messaging"
)

// handlerField 读出 Handler 的未导出字段（装配断言专用）。
func handlerField(t *testing.T, h *messaging.Handler, name string) reflect.Value {
	t.Helper()
	if h == nil {
		t.Fatalf("handler 为 nil，无法断言字段 %s", name)
	}
	v := reflect.ValueOf(h).Elem().FieldByName(name)
	if !v.IsValid() {
		t.Fatalf("messaging.Handler 无字段 %q（结构体已变，本测试需同步）", name)
	}
	return reflect.NewAt(v.Type(), unsafe.Pointer(v.UnsafeAddr())).Elem()
}

// assertInjected 断言字段值与注入对象逐字相同（指针/接口/标量通用）。
func assertInjected(t *testing.T, h *messaging.Handler, name string, want any) {
	t.Helper()
	got := handlerField(t, h, name).Interface()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("注入断言失败：字段 %s = %#v，期望 %#v", name, got, want)
	}
}

func assertNotNil(t *testing.T, h *messaging.Handler, name string) {
	t.Helper()
	v := handlerField(t, h, name)
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func:
		if v.IsNil() {
			t.Fatalf("注入断言失败：字段 %s 期望非 nil（该 SetXxx 未接线或被摘掉）", name)
		}
	default:
		t.Fatalf("字段 %s 类型 %s 不支持 nil 断言", name, v.Type())
	}
}

func assertNil(t *testing.T, h *messaging.Handler, name string) {
	t.Helper()
	v := handlerField(t, h, name)
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func:
		if !v.IsNil() {
			t.Fatalf("注入断言失败：字段 %s 期望为 nil，实际 %#v", name, v.Interface())
		}
	default:
		t.Fatalf("字段 %s 类型 %s 不支持 nil 断言", name, v.Type())
	}
}

func assertBool(t *testing.T, h *messaging.Handler, name string, want bool) {
	t.Helper()
	got := handlerField(t, h, name).Bool()
	if got != want {
		t.Fatalf("注入断言失败：字段 %s = %v，期望 %v", name, got, want)
	}
}

func assertAtomicBool(t *testing.T, h *messaging.Handler, name string, want bool) {
	t.Helper()
	v := handlerField(t, h, name).Addr().Interface().(*atomic.Bool)
	if v.Load() != want {
		t.Fatalf("注入断言失败：字段 %s = %v，期望 %v", name, v.Load(), want)
	}
}

// newWiringServices 造一组真实依赖（非 nil），使 buildAccount 的每个注入分支都被走到。
// useTempAccountIdentity 把 OS 身份供给换成"在 t.TempDir() 里建目录"的夹具（批 11）。
//
// 为什么要换：accountAgentBaseConfig 在非 Windows 下会调 account.EnsureAccountUser，
// 它要 root（或一个已存在且属主可改的系统用户）；非 root 的 Linux 上会报
// `chmod /home/weclaw1: operation not permitted` ⇒ 人设装配类测试全部 FAIL。
// 那是**测试自己要求特权**，属测试侧缺陷（总把关 19:28 判定，不得当永久豁免、不得 t.Skip）。
//
// 换掉之后：夹具仍然**真的建目录**（不是 nil/空实现），且目录落在 t.TempDir()，
// 不依赖系统用户、不 chown、不 chmod 别人的目录 ⇒ 非 root / Windows / Linux 三环同绿。
//
// ⚠ 它只替换「特权供给」这一步：accountAgentBaseConfig 写进 clone.ServerShell 的
// User / WorkDir 仍是生产的 /home/vibework/account-N/shell 字符串（纯计算，本组测试不写它）。
// 生产默认仍是 account.EnsureAccountUser，由 TestAccountEnsureUserDefaultsToProduction 钉住。
func useTempAccountIdentity(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	original := accountEnsureUser
	accountEnsureUser = func(accountID int64) error {
		dir := filepath.Join(root, fmt.Sprintf("account-%d", accountID))
		for _, name := range []string{"shell", "files", "projects"} {
			if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
				return err
			}
		}
		return nil
	}
	t.Cleanup(func() { accountEnsureUser = original })
}

func newWiringServices(t *testing.T) (accountRuntimeServices, store.Account) {
	t.Helper()
	useTempAccountIdentity(t)
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.RegisterAccount("bot-wiring", "wx-wiring", "Owner", time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	account, ok, err := db.GetAccountByBotID("bot-wiring")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	// D3：账号设置必须取非默认值，否则 SetDefaultName / SetAutoSearch 摘掉也不红
	// （零值 == 零值）。这里写入字面量，断言侧也用字面量比对。
	if err := db.SetAccountDefaultAgent(account.ID, "wiring-default-agent"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountAutoSearch(account.ID, true); err != nil {
		t.Fatal(err)
	}
	// D2：账号级人设必须优先于全局 config（值断言，不是"非 nil"断言）
	if err := db.SetAccountPersona(account.ID, "账号级人设-应优先"); err != nil {
		t.Fatal(err)
	}
	secretVault, err := secrets.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cronPath := filepath.Join(t.TempDir(), "cron.json")
	cron := messaging.NewCronStore(cronPath)
	if err := cron.Load(); err != nil {
		t.Fatal(err)
	}
	memory, err := messaging.NewMemoryStoreWithDB(db)
	if err != nil {
		t.Fatal(err)
	}
	searcher := agent.NewDuckDuckGo("", 5)
	cfg := &config.Config{
		SaveDir: "cfg-save-dir",
		Agents: map[string]config.AgentConfig{
			"gemini": {Type: "http", Endpoint: "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", APIKey: "gemini-key", Model: "gemini-flash", SystemPrompt: "全局-config-人设"},
		},
		// D3：Vibe 必须非 nil——否则 `if m.services.vibe != nil` 守卫让 SetVibeManager
		// 摘掉也不红（nil == nil）。Root 指向临时目录，避免碰真实文件系统。
		Vibe: config.VibeConfig{Enabled: true, Root: filepath.Join(t.TempDir(), "vibe-root")},
		// 批 9 补件：Life 必须取非默认值。零值 LifeConfig 经 SetLifeConfig 后
		// Enabled/Economy 默认为 true、MaxScheduleBlocks 默认为 16 —— 与「没传 Life」
		// 的结果**完全相同**，摘掉 wire.go 里 `Life: m.services.cfg.Life` 测试也不红。
		Life: config.LifeConfig{MaxScheduleBlock: 8},
	}
	vibe, err := messaging.NewVibeManager(cfg.Vibe, "", searcher)
	if err != nil || vibe == nil {
		t.Fatalf("Vibe 假实现必须非 nil（D3 要求）：vibe=%v err=%v", vibe, err)
	}
	services := accountRuntimeServices{
		cfg:      cfg,
		db:       db,
		secrets:  secretVault,
		catalog:  provider.Default(),
		searcher: searcher,
		// D3：TTS 必须非 nil——newTTS() 在无 edge-tts 时返回 nil，会让 SetTTS 摘掉也不红。
		tts:         agent.NewTTS(""),
		taskCenter:  messaging.NewTaskCenter(db),
		checkpoints: messaging.NewCheckpointManager(db),
		knowledge:   messaging.NewKnowledgeManager(db),
		artifacts:   messaging.NewArtifactManager(db),
		storage:     newStorageManager(db),
		vibe:        vibe,
		memory:      memory,
		cron:        cron,
		login: messaging.AccountLoginCallbacks{
			FetchQR: func(ctx context.Context) (string, string, error) {
				return "img", "code", nil
			},
			Poll: ilink.PollQRStatus,
		},
	}
	return services, account
}

// TestEveryAccountGetsSameWiring 是第 5 批合并两处 NewHandler 的准入闸门：
// 逐字段断言 buildAccount（每账号）与 wireDeps（legacy 主账号）各自实际拿到的注入集合。
func TestEveryAccountGetsSameWiring(t *testing.T) {
	services, account := newWiringServices(t)
	mgr := newRuntimeManager(services)

	// ---------- 每账号（buildAccount）----------
	h := mgr.newHandler(account)

	assertInjected(t, h, "accountID", account.ID)
	assertInjected(t, h, "storage", services.storage)
	assertInjected(t, h, "taskCenter", services.taskCenter)
	assertInjected(t, h, "checkpoints", services.checkpoints)
	assertInjected(t, h, "knowledge", services.knowledge)
	assertInjected(t, h, "artifacts", services.artifacts)
	assertInjected(t, h, "usage", services.db)
	assertInjected(t, h, "sessionStore", services.db)
	assertInjected(t, h, "accountStore", services.db)
	assertInjected(t, h, "webSearch", services.searcher)
	assertInjected(t, h, "tts", services.tts)
	assertInjected(t, h, "memoryStore", services.memory)
	assertInjected(t, h, "cronStore", services.cron)
	assertInjected(t, h, "vibe", services.vibe)
	assertNotNil(t, h, "getPersona")
	assertNotNil(t, h, "savePersona")
	// D2：值断言——账号级人设必须优先于全局 config（只验非 nil 时，
	// 让 getPersona 返回错误人设仍然绿）。
	if got := handlerField(t, h, "getPersona").Interface().(func() string)(); got != "账号级人设-应优先" {
		t.Fatalf("getPersona 值断言失败：得到 %q，期望账号级人设 %q（全局 config 为 %q）",
			got, "账号级人设-应优先", services.cfg.Agents["gemini"].SystemPrompt)
	}
	assertNotNil(t, h, "saveAutoSearch")
	assertNotNil(t, h, "setup")
	assertNotNil(t, h, "factory")
	assertNotNil(t, h, "saveDefault")
	assertNotNil(t, h, "agentMetas")
	assertNotNil(t, h, "customAliases")
	assertNotNil(t, h, "loginCallbacks")
	assertInjected(t, h, "allowedUsers", []string{account.OwnerUserID})
	assertBool(t, h, "policySet", true)

	// D2：期望值用字面量，不再现场调用生产函数 accountSaveDir（函数内部回归测不出）。
	// 来源（符号名为主、行号为辅——行号必漂）：internal/account/identity.go 的
	// accountRootParent="/home/vibework"（当时 :7）、AccountRoot(id)="/home/vibework/account-<id>"
	// （当时 :28）；cmd/account_runtime.go 的 accountSaveDir 在 Windows 恒返回 ""，
	// 非 Windows 返回 AccountRoot(id)+"/files"。
	wantSaveDir := "cfg-save-dir"
	if runtime.GOOS != "windows" {
		wantSaveDir = "/home/vibework/account-" + strconv.FormatInt(account.ID, 10) + "/files"
	}
	assertInjected(t, h, "saveDir", wantSaveDir)

	// D2/D3：字面量期望（写入值见 newWiringServices），不再从 DB 读回比对。
	assertInjected(t, h, "defaultName", "wiring-default-agent")
	assertBool(t, h, "autoSearch", true)
	// D3：oxyz 注入断言——SetOXYZConfig 摘掉后 handler.oxyz 为零值（Enabled=false）。
	// oxyz 是 oxyzSettings 结构体值，需取其 Enabled 字段。
	oxyzField := handlerField(t, h, "oxyz")
	if !oxyzField.FieldByName("Enabled").Bool() {
		t.Fatalf("注入断言失败：oxyz.Enabled=false（SetOXYZConfig 未接线或被摘掉），实际=%#v", oxyzField.Interface())
	}

	// 差异项：legacy 有、每账号无（第 3 批 §2.2 的 11 项差异表）
	assertNil(t, h, "location")   // SetTimeLocation 未注入 ⇒ timeinfo 回退 time.Local（B2，阶段①不生效）
	assertNil(t, h, "relation")   // SetRelationManager 未注入
	assertNil(t, h, "reflection") // SetReflectionManager 未注入
	assertNil(t, h, "imageGen")   // 账号侧在 runtimeManager.Start 里按账号设置，不在 buildAccount
	assertNil(t, h, "videoGen")
	assertNil(t, h, "videoAnalyzer")
	// ⚠ 批 9 补件（本断言由「阶段①口径」**改写**为红线口径，不是删除）：
	//
	// 旧口径（阶段① B1）：搬包/装配阶段不得顺手改行为，非主账号不补 SetLifeConfig，
	// 故断言 life 为零值。**那条约束本身仍然有效**——它约束的是「搬包时不得顺手改」，
	// 不是「永远不许接」。本批是**显式接线批**（队长派单 + v1 已补），不是搬包顺手改。
	//
	// 红线口径（必读第 0 份 §5「账号 2/3 生活引擎：开」）：账号路径必须注入 Life。
	// 依据 v1 同形：`_server/cmd/account_runtime.go:144 handler.SetLifeConfig(m.services.cfg.Life)`。
	// 不注的代价：`messaging/life.go` 的 advanceLife 里 `!h.lifeSettings().Enabled` 短路会让该账号
	// 永远没有生活事实——重构版上线会把 v1 刚修好的东西弄没。
	//
	// ⚠ 「零值 ≠ 未配置」的对照**没有丢**：见下方 TestSetLifeConfigZeroValueBehavior
	// 里「裸 NewHandler 未注入 ⇒ life 为零值」那条断言。零值形状本身（lifeSettings 的零值，
	// 符号名为主、行号必漂）
	// 仍归批 8 的零值三态项，本批不动。
	life := handlerField(t, h, "life")
	if !life.FieldByName("Enabled").Bool() {
		t.Fatalf("账号路径必须注入 Life（红线：账号 2/3 生活引擎开；v1 已补，见本注释），实际=%#v", life.Interface())
	}
	// 值断言（批 9 补件）：必须等于夹具里的 cfg.Life.MaxScheduleBlock=8。
	// 只断言 Enabled==true 抓不到「注了零值」——零值经 SetLifeConfig 后也是 true/16，
	// 与「根本没传 Life」不可区分。
	if got := life.FieldByName("MaxScheduleBlocks").Int(); got != 8 {
		t.Fatalf("注入的 Life 必须来自 services.cfg.Life（MaxScheduleBlock=8），实际 MaxScheduleBlocks=%d", got)
	}
	// 批 8：三态来源必须可打印。账号路径注入 ⇒ Source 必须是 "account"，
	// 与 legacy 的 "config"、未注入的 "unset" 可区分。
	if got := life.FieldByName("Source").String(); got != "account" {
		t.Fatalf("账号路径的 Life 来源必须标 account，实际 %q", got)
	}
	// NewHandler 的默认值：archive / evidence 恒开、agentWorkDirs 为空 map
	assertAtomicBool(t, h, "archiveEnabled", true)
	assertAtomicBool(t, h, "evidenceGate", true)
	assertInjected(t, h, "agentWorkDirs", map[string]string{})

	// ---------- legacy 主账号（wireDeps）----------
	// ⚠ 这里直接调 wireDeps，不经 buildApp：buildApp 内部会 config.Load() 并可能
	// config.Save()（DetectAndConfigure 分支）写真实用户配置，测试不得触发。
	var runtimeServices accountRuntimeServices
	legacyAccount := store.Account{ID: legacyDefaultAccountID}
	saveCfg := func(mutate func()) error { mutate(); return nil }
	deps, err := wireDeps(context.Background(), services.cfg, saveCfg, &runtimeServices, &legacyAccount)
	if err != nil {
		t.Fatalf("wireDeps: %v", err)
	}
	legacy := deps.handler
	if legacy == nil {
		t.Fatal("wireDeps 未返回 handler")
	}
	assertNotNil(t, legacy, "factory")
	assertNotNil(t, legacy, "saveDefault")
	// legacy 独有的两项（wireDeps 内注入）
	assertNotNil(t, legacy, "location")
	if got := handlerField(t, legacy, "location").Interface(); got != deps.location {
		t.Fatalf("legacy location 字段=%#v，期望与 deps.location 相同=%#v", got, deps.location)
	}
	assertNotNil(t, legacy, "videoAnalyzer")
	// wireDeps 返回时这些仍为零值——它们由 runStart 在 buildApp 之后注入（见文件头边界声明）
	assertNil(t, legacy, "relation")
	assertNil(t, legacy, "reflection")
	// 同上：阶段①口径，非永久真理。legacy 的 SetLifeConfig 由 runStart 在 buildApp 之后注入，
	// 本测试只能断言「wireDeps 返回时尚未注入」；红线要求的最终状态（账号 2/3 生活引擎开）
	// 见上方注释与 TODO。
	legacyLife := handlerField(t, legacy, "life")
	if legacyLife.FieldByName("Enabled").Bool() {
		t.Fatalf("wireDeps 不应注入 life（由 runStart 后续注入），实际=%#v", legacyLife.Interface())
	}
}

// ---------------------------------------------------------------------------
// A. 能力集合字面量快照（阶段①第 5 批）
// ---------------------------------------------------------------------------

// capabilitySnapshot 是**三个账号当前实际注入集合的字面量基准**。
//
// ⚠ 本表＝装配层注入集合快照，非能力授权集合；授权基准见台账 §17.6。
//
// 纪律：期望值一律手写常量，**绝不现场调生产函数算**（现场调用会让函数内部
// 回归测不出）。任何一条被改动（多注 / 少注 / 归一），本测试即红。
//
// 覆盖边界（如实）：账号 1 的 legacy 注入大部分在 `runStart` 后续段（cmd/start.go 的
// 37 个注入点，本批未收口），本表只覆盖 `wireDeps` 范围内的 2 项；
// 账号 2/3 走 `buildAccount`，本表覆盖其全部注入点。
var capabilitySnapshot = []struct {
	Account      string
	Path         string
	Capabilities map[string]bool // 能力名 → 当前是否注入（字面量）
}{
	{
		Account: "账号1-legacy",
		Path:    "wireDeps（runStart 后续 37 点未收口，不在本表）",
		Capabilities: map[string]bool{
			"videoAnalyzer": true,
			"location":      true,
			// 以下在 wireDeps 返回时**尚未**注入（由 runStart 后续段注入）
			"getPersona":     false,
			"taskCenter":     false,
			"knowledge":      false,
			"artifacts":      false,
			"memoryStore":    false,
			"cronStore":      false,
			"vibe":           false,
			"webSearch":      false,
			"tts":            false,
			"relation":       false,
			"reflection":     false,
			"imageGen":       false,
			"videoGen":       false,
			"setup":          false,
			"loginCallbacks": false,
			"life":           false,
		},
	},
	{
		Account: "账号2",
		Path:    "buildAccount",
		Capabilities: map[string]bool{
			"storage": true, "getPersona": true, "taskCenter": true, "checkpoints": true,
			"usage": true, "sessionStore": true, "oxyz": true, "knowledge": true,
			"artifacts": true, "webSearch": true, "tts": true, "memoryStore": true,
			"cronStore": true, "saveDir": true, "vibe": true, "setup": true,
			"loginCallbacks": true, "saveAutoSearch": true,
			"allowedUsers": true, "agentMetas": true, "customAliases": true,
			"accountStore": true, "policySet": true,
			// 账号侧搬前就不注入的（阶段①口径，见第 4 批 §八与第 0 份 §5 红线）
			"videoAnalyzer": false, "location": false, "relation": false,
			"reflection": false, "imageGen": false, "videoGen": false, "life": true,
		},
	},
	{
		Account: "账号3",
		Path:    "buildAccount",
		Capabilities: map[string]bool{
			"storage": true, "getPersona": true, "taskCenter": true, "checkpoints": true,
			"usage": true, "sessionStore": true, "oxyz": true, "knowledge": true,
			"artifacts": true, "webSearch": true, "tts": true, "memoryStore": true,
			"cronStore": true, "saveDir": true, "vibe": true, "setup": true,
			"loginCallbacks": true, "saveAutoSearch": true,
			"allowedUsers": true, "agentMetas": true, "customAliases": true,
			"accountStore": true, "policySet": true,
			"videoAnalyzer": false, "location": false, "relation": false,
			"reflection": false, "imageGen": false, "videoGen": false, "life": true,
		},
	},
}

// capabilityInjected 判断某能力当前是否真的注入了 handler（读未导出字段）。
func capabilityInjected(t *testing.T, h *messaging.Handler, name string) bool {
	t.Helper()
	switch name {
	case "life": // 值字段：Enabled 为 true 才算注入
		return handlerField(t, h, "life").FieldByName("Enabled").Bool()
	case "oxyz":
		return handlerField(t, h, "oxyz").FieldByName("Enabled").Bool()
	case "policySet":
		return handlerField(t, h, "policySet").Bool()
	case "saveDir":
		return handlerField(t, h, "saveDir").String() != ""
	}
	// map / slice 用 IsNil 判定：注入了空 map/空切片 ≠ 根本没调用 setter
	v := handlerField(t, h, name)
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func:
		return !v.IsNil()
	default:
		t.Fatalf("能力 %s 的字段类型 %s 不支持注入判定", name, v.Type())
		return false
	}
}

func TestAccountCapabilitySnapshot(t *testing.T) {
	services, _ := newWiringServices(t)
	mgr := newRuntimeManager(services)

	// 账号 2 / 账号 3：各注册一个独立账号
	ids := map[string]int64{}
	for _, bot := range []string{"bot-snap-2", "bot-snap-3"} {
		if _, err := services.db.RegisterAccount(bot, "wx-"+bot, "Owner-"+bot,
			time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		acc, ok, err := services.db.GetAccountByBotID(bot)
		if err != nil || !ok {
			t.Fatalf("bot=%s ok=%v err=%v", bot, ok, err)
		}
		ids[bot] = acc.ID
	}

	for _, row := range capabilitySnapshot {
		t.Run(row.Account, func(t *testing.T) {
			var h *messaging.Handler
			switch row.Account {
			case "账号1-legacy":
				var runtimeServices accountRuntimeServices
				legacyAccount := store.Account{ID: legacyDefaultAccountID}
				saveCfg := func(mutate func()) error { mutate(); return nil }
				deps, err := wireDeps(context.Background(), services.cfg, saveCfg, &runtimeServices, &legacyAccount)
				if err != nil {
					t.Fatalf("wireDeps: %v", err)
				}
				h = deps.handler
			case "账号2":
				acc, _, _ := services.db.GetAccountByBotID("bot-snap-2")
				h = mgr.newHandler(acc)
			case "账号3":
				acc, _, _ := services.db.GetAccountByBotID("bot-snap-3")
				h = mgr.newHandler(acc)
			default:
				t.Fatalf("未知账号行 %q", row.Account)
			}
			for name, want := range row.Capabilities {
				if got := capabilityInjected(t, h, name); got != want {
					t.Errorf("能力快照不符：账号=%s 能力=%s 实际注入=%v 快照期望=%v（路径 %s）",
						row.Account, name, got, want, row.Path)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// D. SetLifeConfig 零值行为（评审裁定 3：必须补测试，不是写注释）
// ---------------------------------------------------------------------------

// TestSetLifeConfigZeroValueBehavior 钉住「零值 config.LifeConfig」注入后的实际结果。
//
// 背景：`SetLifeConfig` 的参数是**值类型配置**，注不进设计 §1.2.1 要求的 noopLife{}
// （豁免表已登记）。因此必须用测试钉住当前实现的行为，而不是靠注释。
//
// ⚠ 本测试只覆盖**本地代码口径**：现网 `config.json` 里 Life 的实际值由评审侧提供，
// 本批不碰现网，故「零值 vs 现网实际配置」的差异**未验证**（见文档未验证项）。
func TestSetLifeConfigZeroValueBehavior(t *testing.T) {
	h := messaging.NewHandler(nil, nil)
	h.SetLifeConfig(config.LifeConfig{}) // 零值

	life := handlerField(t, h, "life")
	enabled := life.FieldByName("Enabled").Bool()
	economy := life.FieldByName("Economy").Bool()
	maxBlocks := life.FieldByName("MaxScheduleBlocks").Int()

	// 钉住当前实现（messaging/life.go 的 SetLifeConfigFrom 默认展开）：零值配置下 Enabled 取默认 true、
	// MaxScheduleBlocks 取默认 16、Economy 取 cfg.EconomyEnabled()。
	if !enabled {
		t.Errorf("零值 LifeConfig 注入后 life.Enabled=false，与当前实现（默认 true）不符")
	}
	if maxBlocks != 16 {
		t.Errorf("零值 LifeConfig 注入后 life.MaxScheduleBlocks=%d，当前实现默认为 16", maxBlocks)
	}
	t.Logf("零值 LifeConfig 实际结果：Enabled=%v Economy=%v MaxScheduleBlocks=%d", enabled, economy, maxBlocks)

	// 对照一（批 9 补件反转）：buildAccount 现在**必须**注入 Life（红线 + v1 同形）。
	services, account := newWiringServices(t)
	mgr := newRuntimeManager(services)
	perAccount := mgr.newHandler(account)
	paLife := handlerField(t, perAccount, "life")
	if !paLife.FieldByName("Enabled").Bool() {
		t.Fatalf("每账号 handler 必须注入 Life（批 9 补件；红线「账号 2/3 生活引擎开」），实际=%#v", paLife.Interface())
	}

	// 对照二（保留「零值 ≠ 未配置」）：裸 NewHandler（完全没调 SetLifeConfig）
	// ⇒ life 仍是零值。零值形状本身（messaging/life.go 的 lifeSettings 零值）归批 8 的零值三态项，
	// 本批不动；这里只钉住「注入」与「未注入」可区分，删掉这条就等于把
	// 阶段①「搬包不得顺手改行为」那条约束一起丢了。
	bare := messaging.NewHandler(nil, nil)
	bareLife := handlerField(t, bare, "life")
	if bareLife.FieldByName("Enabled").Bool() || bareLife.FieldByName("MaxScheduleBlocks").Int() != 0 {
		t.Fatalf("未注入的 handler 的 life 应为**零值**（零值≠未配置对照），实际=%#v", bareLife.Interface())
	}
}
