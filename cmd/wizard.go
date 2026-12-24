package main

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"os"
	"runtime"
	"strings"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/envcheck"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/spf13/cobra"
)

var (
	wizardCheckFlag bool
	wizardYesFlag   bool
	wizardOnlyFlag  string
)

// wizardCmd 是配置与修复的**唯一**入口（整改方案 §3）：Linux/Windows 同一份实现，
// 一键脚本装完直接调它；微信 /setup 是同一个向导的聊天视图。
// `weclaw env` 作废（名字撞 env 文件，且它本身就是第二个写入口）。
var wizardCmd = &cobra.Command{
	Use:   "wizard",
	Short: "环境依赖自检与服务商配置向导（唯一配置入口）",
	RunE:  runWizard,
}

func init() {
	wizardCmd.Flags().BoolVar(&wizardCheckFlag, "check", false, "只检测环境依赖并打印结论，不写任何东西、不启动服务")
	wizardCmd.Flags().BoolVar(&wizardYesFlag, "yes", false, "环境依赖段每项取默认动作（缺且可代做的一律代做），不再逐项询问")
	wizardCmd.Flags().StringVar(&wizardOnlyFlag, "only", "", "环境依赖段只处理点名项（逗号分隔的 ID，如 sandbox_bwrap,vibe_root）")
	rootCmd.AddCommand(wizardCmd)
}

// runWizard 是子命令入口：--check 走只读分支，否则走原来的双击向导主体。
func runWizard(cmd *cobra.Command, args []string) error {
	setConsoleUTF8()
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("读取配置失败：%v", err)
	}
	if wizardCheckFlag {
		return runWizardCheck(cmd.OutOrStdout(), cfg)
	}
	return runWizardFlow(cfg, wizardFixOptions(), wizardFlowDeps{})
}

// wizardFixOptions 把旗标翻译成修复段开关。--only 的合法性在修复段里判
// （那里才有表），拼错的 ID 一律报错而不是当没传。
func wizardFixOptions() envFixOptions {
	return envFixOptions{Yes: wizardYesFlag, Only: splitCSV(wizardOnlyFlag)}
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// runConsoleMode 保留为 Windows 双击入口：行为＝`weclaw wizard`（不带 --check）。
// 原实现把三段错误各打印一次，这里用预格式化的 error 保持逐字输出不变，
// 免得双击窗口的文案漂移。
func runConsoleMode() {
	setConsoleUTF8()
	cfg, err := config.Load()
	if err != nil {
		fmt.Printf("读取配置失败：%v\n", err)
		pauseBeforeExit()
		return
	}
	if err := runWizardFlow(cfg, envFixOptions{}, wizardFlowDeps{}); err != nil {
		fmt.Printf("%v\n", err)
		pauseBeforeExit()
	}
}

// wizardFlowDeps 是向导主流程的唯一注入位：零值＝全部走生产实现。
type wizardFlowDeps struct {
	// EnvInput 读检测需要的外部事实；nil＝wizardEnvInput（真开一次只读账号库）。
	EnvInput func(cfg *config.Config) (envcheck.Input, func())
	// Fix 是修复段的注入位（Choose／Apply 可换成计数针）。
	// In 一律由本流程填＝外部事实只有 EnvInput 一个来源，注入方不得夹带。
	Fix envFixDeps
	// Stdin 是逐项提问的读取源；nil＝os.Stdin。测试注入空 reader 才能在不碰真实终端的
	// 前提下走到生产的 envChooser 分支（读不到输入＝跳过）。
	Stdin io.Reader
	// Start 是末段启动；nil＝runStart（前台）。
	Start func(cmd *cobra.Command, args []string) error
}

// runWizardFlow = 原 runConsoleMode 主体（环境段 → 填 Key → 前台启动）。
func runWizardFlow(cfg *config.Config, opts envFixOptions, d wizardFlowDeps) error {
	printWelcome()
	reader := bufio.NewReader(os.Stdin)
	if d.Stdin != nil {
		reader = bufio.NewReader(d.Stdin)
	}
	readEnvInput := wizardEnvInput
	if d.EnvInput != nil {
		readEnvInput = d.EnvInput
	}
	in, closeStore := readEnvInput(cfg)
	if closeStore != nil {
		defer closeStore()
	}
	fix := d.Fix
	fix.In = in
	if err := runEnvFixSegment(fix, reader, opts); err != nil {
		log.Printf("[wizard] 环境依赖段未完成：%v", err)
	}
	// Account provider configuration is authoritative in the DB. The
	// console wizard never writes new plaintext API keys into legacy config.
	printConfiguredAgents(cfg)
	printWizardAccountStatus(in.Secrets, in.AccountID)
	start := runStart
	if d.Start != nil {
		start = d.Start
	}
	foregroundFlag = true
	if err := start(rootCmd, nil); err != nil {
		return fmt.Errorf("\n启动失败：%v", err)
	}
	return nil
}

type wizardProviderStateReader interface {
	ListAccountProviders(int64) ([]store.AccountProvider, error)
	GetAccountSecretFingerprint(int64, string) (string, bool, error)
	GetAccountModelSelection(int64, string) (string, bool, error)
	ListAccountModels(int64, string) ([]store.AccountModel, error)
}

// Read only provider metadata, never decrypt or display a Key. Do not claim
// model connectivity based on configuration; this is not a network probe.
func wizardAccountConfigured(prober any, accountID int64) (configured, known bool) {
	db, ok := prober.(wizardProviderStateReader)
	if concrete, isStore := prober.(*store.DB); isStore && concrete == nil {
		return false, false
	}
	if !ok || db == nil || accountID <= 0 {
		return false, false
	}
	items, err := db.ListAccountProviders(accountID)
	if err != nil {
		return false, false
	}
	for _, item := range items {
		if !item.Enabled || strings.TrimSpace(item.Endpoint) == "" {
			continue
		}
		_, has, err := db.GetAccountSecretFingerprint(accountID, item.ProviderID)
		if err != nil {
			return false, false
		}
		if !has {
			continue
		}
		selection, _, err := db.GetAccountModelSelection(accountID, item.ProviderID)
		if err != nil {
			return false, false
		}
		if strings.TrimSpace(selection) != "" {
			return true, true
		}
		models, err := db.ListAccountModels(accountID, item.ProviderID)
		if err != nil {
			return false, false
		}
		for _, m := range models {
			if m.Enabled && strings.TrimSpace(m.Model) != "" {
				return true, true
			}
		}
	}
	return false, true
}

func printWizardAccountStatus(prober any, accountID int64) {
	configured, known := wizardAccountConfigured(prober, accountID)
	switch {
	case configured:
		fmt.Printf("账号 %d 已有启用的服务商 Key 与模型配置（未验证实际可用性）。\n", accountID)
	case known:
		fmt.Printf("账号 %d 尚无完整的聊天服务商配置；登录后按下方指引配置。\n", accountID)
	default:
		fmt.Println("账号库配置状态尚未知；登录后可查看和配置，不将历史 Key 视为已配置。")
	}
	printAccountKeyGuidance()
}

func printAccountKeyGuidance() {
	fmt.Println("首次登录后：可在自己的微信机器人内发送 /配置服务商（/setup）。")
	fmt.Println("也可在与服务相同的系统用户终端运行 weclaw accounts list 查看实际账号编号，再运行 weclaw accounts setup <编号>；Key 在交互提示中输入，不要写在命令行参数。")
	fmt.Println("服务商 Key 及模型以账号数据库为准；更换 Key 同样使用上述配置入口，勿编辑 config.json 的历史 api_key。")
}

// runWizardCheck 打印能力表并回报缺几项。**只读**：不调 ensureAPIToken、不 Save 配置、
// 不打开读写库连接（会建 -wal/-shm）、不启动服务。install.sh 与 CI 靠这段输出定位故障。
func runWizardCheck(out io.Writer, cfg *config.Config) error {
	in, closeStore := wizardEnvInput(cfg)
	if closeStore != nil {
		defer closeStore()
	}
	return renderEnvcheckReport(out, in)
}

// renderEnvcheckReport 是只读消费方（--check，后续接启动摘要／失败回执）共用的打印段：
// 表格行与汇总各拼一次，修复段读同一个 Rows，不另写一套文案。
func renderEnvcheckReport(out io.Writer, in envcheck.Input) error {
	for _, line := range envcheck.Lines(in) {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return writeEnvSummary(out, in)
}

// writeEnvSummary 是"缺几项"这一句话的唯一出处。
func writeEnvSummary(out io.Writer, in envcheck.Input) error {
	_, err := fmt.Fprintf(out, "环境依赖：缺 %d 项（共 %d 项）\n", envcheck.MissingCount(in), len(envcheck.Table()))
	return err
}

// wizardEnvInput 把"检测需要的外部事实"读成一个 envcheck.Input。
// 账号库以**只读**方式打开；打不开时 Secrets 留 nil ⇒ 相关项判"未知"而不是"缺"。
//
// ⚠ 判空再赋（Go 的 nil 接口陷阱）：`db == nil` 时直接把 *store.DB 赋给
// envcheck.SecretProber 会得到"非 nil 接口 + nil 指针"，检测函数调用即 panic。
func wizardEnvInput(cfg *config.Config) (envcheck.Input, func()) {
	in := envcheck.Input{
		GOOS:     runtime.GOOS,
		Host:     envcheck.OSHost{},
		UnitPath: envcheck.DefaultUnitPath,
	}
	if cfg != nil {
		in.ShellUser = strings.TrimSpace(cfg.ServerShell.User)
		// B4／P1-59：环境自检要检查的是程序真正会用的那个根，不是 config 里写过的旧路径。
		in.VibeRoot = effectiveVibeRoot(runtime.GOOS, cfg)
	}
	db, err := openAccountStoreReadOnly(cfg)
	if err != nil {
		log.Printf("[wizard] 账号库只读打开失败，能力表中涉库项按未知处理：%v", err)
		return in, nil
	}
	in.Secrets = db
	in.AccountID = legacyDefaultAccountID
	if item, ok, err := db.GetAccount(legacyDefaultAccountID); err == nil && ok {
		in.OwnerUserID = item.OwnerUserID
	}
	return in, func() { _ = db.Close() }
}

// openAccountStoreReadOnly 只读打开核心库（account_secrets / accounts 都在核心库，
// 拆库模式下 Layout.ReadOnlyPath 指的是 memory.db，所以这里必须显式取 Core）。
func openAccountStoreReadOnly(cfg *config.Config) (*store.DB, error) {
	dbPath, err := store.DefaultDBPath()
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, fmt.Errorf("未读到配置，无法定位账号库")
	}
	layout, err := store.SplitPaths(cfg.Storage.Split, cfg.Storage.Dir, dbPath)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(layout.Core); err != nil {
		return nil, fmt.Errorf("账号库尚未生成：%s", layout.Core)
	}
	return store.OpenReadOnly(layout.Core)
}

func printWelcome() {
	path, _ := config.ConfigPath()
	fmt.Println("============================================================")
	fmt.Printf("  WeClaw·Plus  %s\n", rootCmd.Version)
	fmt.Println("============================================================")
	fmt.Printf("配置文件：%s\n", path)
	fmt.Println()
	fmt.Println("【首次登录与服务商配置】")
	fmt.Println("未登录时在交互终端扫码；服务启动后可用 /帮助 验证连接。")
	fmt.Println("向导不读取新 API Key，也不会把新 Key 写入 config.json。")
	fmt.Println("============================================================")
	fmt.Println()
}

// hasChatAgent only reports explicitly configured local non-HTTP adapters.
// Legacy HTTP keys are migration inputs, not account-readiness evidence.
func hasChatAgent(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	for _, a := range cfg.Agents {
		if (a.Type == "acp" || a.Type == "cli") && strings.TrimSpace(a.Command) != "" {
			return true
		}
	}
	return false
}

func printConfiguredAgents(cfg *config.Config) {
	var parts []string
	for name, a := range cfg.Agents {
		switch a.Type {
		case "http":
			parts = append(parts, name+"（配置模板/历史条目，Key 以账号库为准）")
		default:
			parts = append(parts, name)
		}
	}
	if len(parts) > 0 {
		fmt.Printf("配置文件中的 Agent 条目：%s\n", strings.Join(parts, "、"))
	}
	if cfg.DefaultAgent != "" {
		fmt.Printf("默认 Agent：%s\n", cfg.DefaultAgent)
	}
	// B4／P1-59：这里不再读 config 的 server_shell.enabled——运行时那层全局 AND 已删，
	// 开关的权威是库里这个账号的三态（`weclaw accounts feature <编号> shell on|off`，
	// 命令形状见 cmd/accounts.go 的 feature 子命令）。把用户支去改 config 就是不生效的指引。
	if runtime.GOOS == "windows" {
		fmt.Println("服务器命令（server_shell）：Windows 不支持降权执行，本项在 Windows 上始终关闭。")
	} else {
		fmt.Println("服务器命令（server_shell）：开关在数据库里，用 `weclaw accounts feature <账号编号> shell on|off` 调整。")
	}
	if hasChatAgent(cfg) {
		fmt.Println("配置文件含本地 ACP/CLI 助手定义（未验证程序是否可用）。")
	}
	fmt.Println()
}
