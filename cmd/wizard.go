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

const (
	geminiChatEndpoint = "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions"
	zhipuChatEndpoint  = "https://open.bigmodel.cn/api/paas/v4/chat/completions"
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
	if !hasChatAgent(cfg) && !hasAccountChatKey(cfg) {
		if err := runKeyWizard(reader, cfg); err != nil {
			return fmt.Errorf("\n保存配置失败：%v", err)
		}
	} else {
		printConfiguredAgents(cfg)
	}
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

// hasAccountChatKey 让"库里已经有 Key（微信 /setup 配过）"也能跳过控制台填 Key 段。
// 权威源归一后 config 里的 Key 只是待迁移的历史残留，不能拿它判断"配过了"。
// 库打不开时返回 false＝回到填 Key 段（宁可多问一句，不可把没配的机器当已配）。
func hasAccountChatKey(cfg *config.Config) bool {
	db, err := openAccountStoreReadOnly(cfg)
	if err != nil || db == nil {
		return false
	}
	defer db.Close()
	for _, providerID := range []string{"gemini", "zhipu"} {
		if _, has, err := db.GetAccountSecretFingerprint(legacyDefaultAccountID, providerID); err == nil && has {
			return true
		}
	}
	return false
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
	fmt.Println("【申请免费 API Key（在浏览器打开下面的网址）】")
	fmt.Println("  聊天 Gemini      https://aistudio.google.com/apikey   Flash 系列有免费额度")
	fmt.Println("  聊天/生图/生视频  智谱 https://open.bigmodel.cn         GLM、CogView、CogVideoX 免费")
	fmt.Println("  联网搜索 Tavily   https://tavily.com                  可选，默认 DuckDuckGo 免 Key")
	fmt.Println("  联网搜索 Brave    https://api.search.brave.com         可选")
	fmt.Println()
	fmt.Println("申请后把 Key 直接粘贴到本窗口的提示处即可，会写进上面的 config.json。")
	fmt.Println("============================================================")
	fmt.Println()
}

func hasChatAgent(cfg *config.Config) bool {
	for _, a := range cfg.Agents {
		switch a.Type {
		case "http":
			if strings.TrimSpace(a.APIKey) != "" {
				return true
			}
		case "acp", "cli":
			if strings.TrimSpace(a.Command) != "" {
				return true
			}
		}
	}
	return false
}

func printConfiguredAgents(cfg *config.Config) {
	var parts []string
	for name, a := range cfg.Agents {
		switch a.Type {
		case "http":
			if a.APIKey != "" {
				parts = append(parts, name+"（Key 已保存）")
			} else {
				parts = append(parts, name)
			}
		default:
			parts = append(parts, name)
		}
	}
	if len(parts) > 0 {
		fmt.Printf("已配置 Agent：%s\n", strings.Join(parts, "、"))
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
	fmt.Println("如需更换 Key：用记事本打开上面的 config.json 修改 api_key，保存后重新双击本程序。")
	fmt.Println()
}

// runKeyWizard asks for the two free-tier keys and writes them as HTTP agents.
// Empty answers skip that provider; the bot still starts with whatever exists.
func runKeyWizard(reader *bufio.Reader, cfg *config.Config) error {
	fmt.Println("还没有可用的聊天 Agent，粘贴下面的 Key 就能用（直接回车跳过该项）。")
	geminiKey := promptLine(reader, "Gemini API Key：")
	zhipuKey := promptLine(reader, "智谱 API Key（聊天/生图/生视频，可选）：")

	if geminiKey == "" && zhipuKey == "" {
		fmt.Println("\n没有填写 Key，本次会用现有配置启动；随时重新双击本程序再来填写。")
		return nil
	}

	if geminiKey != "" {
		cfg.Agents["gemini"] = config.AgentConfig{
			Type:           "http",
			Endpoint:       geminiChatEndpoint,
			APIKey:         geminiKey,
			Model:          "gemini-3.5-flash-lite",
			Models:         []string{"gemini-4-hydrogen", "gemini-3.8-flash", "gemini-3.6-flash", "gemini-3.5-flash-lite", "gemini-3.1-flash-lite"},
			MaxHistory:     15,
			TimeoutSeconds: 300,
		}
	}
	if zhipuKey != "" {
		cfg.Agents["glm"] = config.AgentConfig{
			Type:           "http",
			Endpoint:       zhipuChatEndpoint,
			APIKey:         zhipuKey,
			Model:          "glm-4.5-flash",
			Models:         []string{"glm-4.5-flash", "glm-4-flash-250414", "glm-4.1v-thinking-flash"},
			MaxHistory:     15,
			TimeoutSeconds: 300,
		}
	}

	if !agentConfigured(cfg, cfg.DefaultAgent) {
		switch {
		case geminiKey != "":
			cfg.DefaultAgent = "gemini"
		case zhipuKey != "":
			cfg.DefaultAgent = "glm"
		}
	}

	if err := config.Save(cfg); err != nil {
		return err
	}
	path, _ := config.ConfigPath()
	fmt.Printf("\n已写入 %s\n", path)
	if geminiKey != "" {
		fmt.Println("  gemini：已保存（/agent gemini 切换）")
	}
	if zhipuKey != "" {
		fmt.Println("  glm：已保存（/agent glm 切换，生图生视频同用这把 Key）")
	}
	fmt.Println()
	return nil
}

func agentConfigured(cfg *config.Config, name string) bool {
	if name == "" {
		return false
	}
	_, ok := cfg.Agents[name]
	return ok
}

func promptLine(reader *bufio.Reader, label string) string {
	fmt.Print(label)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return ""
	}
	return sanitizeKey(line)
}

func sanitizeKey(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "\"'")
	return strings.TrimSpace(s)
}
