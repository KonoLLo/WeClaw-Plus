package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/envcheck"
	"github.com/spf13/cobra"
)

// B6 验收判据：已装项**不得**重复执行安装函数。
// 计数针断言的是字面量 0／1，不接受"非 nil"这种弱断言。

// b6Host 拼一台"八项全齐"的 Linux 机器：检测只认 Input，所以这台假机器在 Windows
// 构建机上也成立，摘线实验不依赖真实环境。
func b6Host(bwrap bool) wizardCheckHost {
	paths := map[string]string{
		"systemctl": "/usr/bin/systemctl",
		"edge-tts":  "/usr/bin/edge-tts",
	}
	if bwrap {
		paths["bwrap"] = "/usr/bin/bwrap"
	}
	return wizardCheckHost{
		paths: paths,
		files: map[string]string{
			"/etc/systemd/system/weclaw.service": "[Service]\nEnvironment=HOME=/root\nStandardOutput=append:/root/.weclaw/service.log\n",
			"/home/vibework/account-1":           "",
		},
	}
}

func b6Input(host wizardCheckHost) envcheck.Input {
	return envcheck.Input{
		GOOS:        "linux",
		Host:        host,
		Secrets:     wizardCheckProber{has: map[string]bool{"zhipu": true, "gemini": true}},
		AccountID:   1,
		OwnerUserID: "wx-owner",
		ShellUser:   "weclaw1",
		VibeRoot:    "/home/vibework/account-1",
		UnitPath:    "/etc/systemd/system/weclaw.service",
	}
}

// countApplier 返回调用计数表与一个只统计不真跑的 Apply。
func countApplier() (map[string]int, func(envcheck.Item, envcheck.Input) error) {
	calls := map[string]int{}
	return calls, func(item envcheck.Item, _ envcheck.Input) error {
		calls[item.ID]++
		return nil
	}
}

func totalCalls(calls map[string]int) int {
	n := 0
	for _, c := range calls {
		n += c
	}
	return n
}

// 机器全齐＋用户全选"1"：安装函数必须一次都不被调用。
func TestB6ReadyItemsNeverExecuteInstaller(t *testing.T) {
	var buf bytes.Buffer
	calls, apply := countApplier()
	if err := runEnvFixFlow(envFixDeps{
		In:     b6Input(b6Host(true)),
		Out:    &buf,
		Choose: func(envcheck.Row) fixChoice { return choiceFix },
		Apply:  apply,
	}); err != nil {
		t.Fatal(err)
	}
	if got := totalCalls(calls); got != 0 {
		t.Fatalf("全齐机器的安装函数调用次数 = %d, want 0", got)
	}
	out := buf.String()
	if got := strings.Count(out, "已安装，跳过"); got != 8 {
		t.Fatalf("「已安装，跳过」出现 %d 次, want 8：\n%s", got, out)
	}
	if !strings.Contains(out, "环境修复：代做 0 项，跳过 8 项，待授权 0 项，失败 0 项\n") {
		t.Fatalf("汇总行漂移：%s", out)
	}
}

// 只缺 bwrap＋全选"1"：那一项的安装函数恰好 1 次，其余 0 次。
func TestB6ChosenMissingItemExecutesExactlyOnce(t *testing.T) {
	var buf bytes.Buffer
	calls, apply := countApplier()
	if err := runEnvFixFlow(envFixDeps{
		In:     b6Input(b6Host(false)),
		Out:    &buf,
		Choose: func(envcheck.Row) fixChoice { return choiceFix },
		Apply:  apply,
	}); err != nil {
		t.Fatal(err)
	}
	if calls["sandbox_bwrap"] != 1 {
		t.Fatalf("sandbox_bwrap 调用次数 = %d, want 1", calls["sandbox_bwrap"])
	}
	if got := totalCalls(calls); got != 1 {
		t.Fatalf("全表安装函数总调用 = %d, want 1（已就绪项不得被代做）", got)
	}
	if !strings.Contains(buf.String(), "→ 1 安装（需 root）：apt-get install bubblewrap") {
		t.Fatalf("缺项行没带 1/2 动作段：%s", buf.String())
	}
}

// 全选"2 跳过"：一次都不执行，且逐项回执"已跳过"。
func TestB6SkipChoiceExecutesNothing(t *testing.T) {
	var buf bytes.Buffer
	calls, apply := countApplier()
	if err := runEnvFixFlow(envFixDeps{
		In:     b6Input(b6Host(false)),
		Out:    &buf,
		Choose: func(envcheck.Row) fixChoice { return choiceSkip },
		Apply:  apply,
	}); err != nil {
		t.Fatal(err)
	}
	if got := totalCalls(calls); got != 0 {
		t.Fatalf("选跳过仍执行了 %d 次安装函数", got)
	}
	if got := strings.Count(buf.String(), "已跳过"); got != 1 {
		t.Fatalf("「已跳过」出现 %d 次, want 1：\n%s", got, buf.String())
	}
}

// --only：只处理点名项，编号仍是表里的原始序号（文案源不变）。
func TestB6OnlyProcessesNamedItems(t *testing.T) {
	var buf bytes.Buffer
	calls, apply := countApplier()
	if err := runEnvFixFlow(envFixDeps{
		In:      b6Input(b6Host(false)),
		Out:     &buf,
		Choose:  func(envcheck.Row) fixChoice { return choiceFix },
		Apply:   apply,
		OnlyIDs: []string{"sandbox_bwrap"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := totalCalls(calls); got != 1 || calls["sandbox_bwrap"] != 1 {
		t.Fatalf("--only 之后调用分布 = %v, want 仅 sandbox_bwrap:1", calls)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("--only 应打印 1 行表格 + 1 行回执 + 1 行汇总，实到 %d 行：\n%s", len(lines), buf.String())
	}
	if !strings.HasPrefix(lines[0], "[3/8] 沙箱 bubblewrap") {
		t.Fatalf("--only 改变了表格编号：%q", lines[0])
	}
}

// 拼错的 ID 不许静默通过：用户以为修过了，其实什么都没做。
func TestB6OnlyRejectsUnknownID(t *testing.T) {
	var buf bytes.Buffer
	calls, apply := countApplier()
	err := runEnvFixFlow(envFixDeps{
		In:      b6Input(b6Host(true)),
		Out:     &buf,
		Choose:  func(envcheck.Row) fixChoice { return choiceFix },
		Apply:   apply,
		OnlyIDs: []string{"sandbox_bwrappp"},
	})
	if err == nil || !strings.Contains(err.Error(), "没有这个环境依赖项：sandbox_bwrappp") {
		t.Fatalf("未知 ID 必须报错，实际 err=%v", err)
	}
	if !strings.Contains(err.Error(), "video_understanding_key") {
		t.Fatalf("报错必须列出可选 ID 供纠正：%v", err)
	}
	if got := totalCalls(calls); got != 0 {
		t.Fatalf("报错前就执行了 %d 次", got)
	}
	if buf.Len() != 0 {
		t.Fatalf("未知 ID 时不该有任何输出：%q", buf.String())
	}
}

// FixGuide 项即便选"1"也不能执行安装函数：表里就没给它 Apply。
func TestB6GuideItemsNeverReachApply(t *testing.T) {
	host := b6Host(true)
	in := b6Input(host)
	in.Secrets = wizardCheckProber{has: map[string]bool{"gemini": true}} // 智谱 Key 缺
	var buf bytes.Buffer
	calls, apply := countApplier()
	if err := runEnvFixFlow(envFixDeps{
		In:      in,
		Out:     &buf,
		Choose:  func(envcheck.Row) fixChoice { return choiceFix },
		Apply:   apply,
		OnlyIDs: []string{"image_video_key"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := totalCalls(calls); got != 0 {
		t.Fatalf("只给指向的项被执行了 %d 次安装函数", got)
	}
	if !strings.Contains(buf.String(), envcheck.OutcomeGuideOnly) {
		t.Fatalf("缺「向导不代做」回执：%s", buf.String())
	}
}

// 生产 Apply 入口：必须真的调到表里注册的 Apply，并且把"待授权"和"失败"分开。
func TestB6ProductionApplyDispatchesToTable(t *testing.T) {
	calls := 0
	auto := envcheck.Item{ID: "probe", NeedsRoot: false, Fix: envcheck.FixSpec{
		Mode:  envcheck.FixAuto,
		Verb:  "安装",
		Apply: func(envcheck.Input) error { calls++; return nil },
	}}
	if err := applyEnvcheckFix(auto, envcheck.Input{}, false); err != nil {
		t.Fatalf("不需 root 的项必须直接代做：%v", err)
	}
	if calls != 1 {
		t.Fatalf("Apply 调用次数 = %d, want 1", calls)
	}

	needsRoot := envcheck.Item{ID: "probe-root", NeedsRoot: true, Fix: envcheck.FixSpec{
		Mode:  envcheck.FixAuto,
		Verb:  "安装",
		Apply: func(envcheck.Input) error { calls++; return nil },
	}}
	if err := applyEnvcheckFix(needsRoot, envcheck.Input{}, false); !errors.Is(err, errNeedsRoot) {
		t.Fatalf("非 root 时必须返回可判定的待授权错误，实际 err=%v", err)
	}
	if calls != 1 {
		t.Fatalf("非 root 仍执行了安装动作（calls=%d, want 1）", calls)
	}
	if err := applyEnvcheckFix(needsRoot, envcheck.Input{}, true); err != nil {
		t.Fatalf("root 下应正常代做：%v", err)
	}
	if calls != 2 {
		t.Fatalf("root 下 Apply 次数 = %d, want 2", calls)
	}

	if err := applyEnvcheckFix(envcheck.Item{ID: "guide-only", Fix: envcheck.FixSpec{Mode: envcheck.FixGuide, Guide: "x"}}, envcheck.Input{}, true); err == nil ||
		!strings.Contains(err.Error(), "没接修复动作") {
		t.Fatalf("FixGuide 项走到 Apply 必须报错：%v", err)
	}
}

// 提权判定本身：Windows 不拦，Linux 看 euid（这条针锁住"为什么不拦 Windows"的理由）。
func TestB6WizardRunsAsRootShape(t *testing.T) {
	if runtime.GOOS == "windows" && !wizardRunsAsRoot() {
		t.Fatal("Windows 向导本就有权限，拦下来会把可做的项全变成待授权")
	}
	if runtime.GOOS == "linux" && os.Geteuid() != 0 && wizardRunsAsRoot() {
		t.Fatal("Linux 非 root 必须判为无权限")
	}
}

// 待授权不是失败：汇总行里两个计数分开，免得用户把"没权限"读成"修坏了"。
func TestB6BlockedItemsCountedSeparately(t *testing.T) {
	var buf bytes.Buffer
	if err := runEnvFixFlow(envFixDeps{
		In:     b6Input(b6Host(false)),
		Out:    &buf,
		Choose: func(envcheck.Row) fixChoice { return choiceFix },
		Apply: func(item envcheck.Item, _ envcheck.Input) error {
			if item.ID == "sandbox_bwrap" {
				return errNeedsRoot
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, envcheck.OutcomeNeedRoot) {
		t.Fatalf("缺待授权回执：%s", out)
	}
	if !strings.Contains(out, "环境修复：代做 0 项，跳过 7 项，待授权 1 项，失败 0 项\n") {
		t.Fatalf("待授权/失败计数漂移：%s", out)
	}
}

// 交互读取：只有明确的 1/y 才算同意；回车与任何别的输入都按跳过。
func TestB6PromptOnlyTreatsOneAsConsent(t *testing.T) {
	row := envcheck.Row{Index: 3, Total: 8, Item: envcheck.Item{ID: "sandbox_bwrap", Name: "沙箱 bubblewrap", Fix: envcheck.FixSpec{Mode: envcheck.FixAuto, Verb: "安装"}}}
	for _, tc := range []struct {
		in   string
		want fixChoice
	}{
		{"1\n", choiceFix},
		{"y\n", choiceFix},
		{"2\n", choiceSkip},
		{"\n", choiceSkip},
		{"安装\n", choiceSkip},
	} {
		var buf bytes.Buffer
		if got := promptFixChoice(&buf, bufio.NewReader(strings.NewReader(tc.in)), row); got != tc.want {
			t.Fatalf("输入 %q 判成 %v, want %v", tc.in, got, tc.want)
		}
	}
	// FixGuide 项的提问文案不许出现"代做"，否则等于承诺做不到的事。
	var guideBuf bytes.Buffer
	guideRow := envcheck.Row{Index: 7, Total: 8, Item: envcheck.Item{ID: "image_video_key", Name: "生图/生视频 Key", Fix: envcheck.FixSpec{Mode: envcheck.FixGuide, Guide: "在微信里发 /setup 填智谱 Key"}}}
	promptFixChoice(&guideBuf, bufio.NewReader(strings.NewReader("\n")), guideRow)
	if strings.Contains(guideBuf.String(), "代做") {
		t.Fatalf("指向项的提问不该说代做：%q", guideBuf.String())
	}
}

// 旗标接线：--yes／--only 必须真的挂到 wizard 子命令上，并被翻译成修复段开关。
func TestB6WizardFlagsMounted(t *testing.T) {
	if wizardCmd.Flags().Lookup("yes") == nil {
		t.Fatal("--yes 没注册到 weclaw wizard")
	}
	if wizardCmd.Flags().Lookup("only") == nil {
		t.Fatal("--only 没注册到 weclaw wizard")
	}
	origYes, origOnly := wizardYesFlag, wizardOnlyFlag
	t.Cleanup(func() { wizardYesFlag, wizardOnlyFlag = origYes, origOnly })
	if err := wizardCmd.ParseFlags([]string{"--yes", "--only", "vibe_root,sandbox_bwrap"}); err != nil {
		t.Fatal(err)
	}
	opts := wizardFixOptions()
	if !opts.Yes {
		t.Fatal("--yes 没落到 envFixOptions")
	}
	if len(opts.Only) != 2 || opts.Only[0] != "vibe_root" || opts.Only[1] != "sandbox_bwrap" {
		t.Fatalf("--only 解析 = %v, want [vibe_root sandbox_bwrap]", opts.Only)
	}
	if got := splitCSV("  "); got != nil {
		t.Fatalf("空 --only 必须是 nil（表示全表），实际 %v", got)
	}
}

// envChooser 是 --yes 的唯一消费点。摘掉 yes 分支（或让它仍去读输入）⇒ 本针红：
// 一键安装脚本与 CI 的 stdin 不是终端，等一次永远不来的输入＝装完直接卡住。
func TestB6YesChooserNeverPrompts(t *testing.T) {
	row := envcheck.Row{
		Index: 3, Total: 8,
		Item:    envcheck.Item{ID: "sandbox_bwrap", Name: "沙箱 bubblewrap", Fix: envcheck.FixSpec{Mode: envcheck.FixAuto, Verb: "安装", Guide: "apt-get install bubblewrap"}},
		Finding: envcheck.Finding{Status: envcheck.StatusMissing},
	}
	var buf bytes.Buffer
	if got := envChooser(&buf, bufio.NewReader(strings.NewReader("")), true)(row); got != choiceFix {
		t.Fatalf("--yes 的默认动作 = %v, want choiceFix（缺且可代做的一律代做）", got)
	}
	if buf.Len() != 0 {
		t.Fatalf("--yes 仍打印了提问文案：%q", buf.String())
	}
	// 反向：yes=false 必须落到提问分支，且 EOF＝跳过（不许把没答案当同意）。
	buf.Reset()
	if got := envChooser(&buf, bufio.NewReader(strings.NewReader("")), false)(row); got != choiceSkip {
		t.Fatalf("非 --yes 且无输入时应判跳过，实际 %v", got)
	}
	if buf.String() != "    选 1＝1 代做，2＝跳过（回车＝跳过）：" {
		t.Fatalf("提问文案漂移：%q", buf.String())
	}
}

// --only 走的是同一张表：ID 全集必须与表一致，别让脚本按旧 ID 传参却静默命中。
func TestB6OnlyIDsAreTheTableIDs(t *testing.T) {
	rows := envcheck.Rows(envcheck.Input{GOOS: "windows", Host: b6Host(true), Secrets: wizardCheckProber{has: map[string]bool{"zhipu": true, "gemini": true}}})
	got, err := selectRows(rows, []string{
		"unit_home", "unit_logfile", "sandbox_bwrap", "voice_edge_tts",
		"shell_identity", "vibe_root", "image_video_key", "video_understanding_key",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 {
		t.Fatalf("按表 ID 全量 --only 命中 %d 项, want 8", len(got))
	}
}

// ------------------------------------------------------ B5r 退修（§四七六 N2）----
//
// 上面所有 b6 针都直接喂 envFixDeps 调 runEnvFixFlow，于是"向导有没有走到修复段"这条
// 接线本身没有针：把 runEnvFixSegment 函数体短路成 return nil，整包 ./cmd 仍 ok。
// 下面两根针走 runWizardFlow（向导主流程唯一入口），断言的是字面量计数。

// 接线针：走向导主流程 ⇒ 修复段被执行恰 1 次、那 1 次真的代做了缺项、且只启动一次服务。
// 摘掉 cmd/wizard.go 里对 runEnvFixSegment 的调用，或短路其函数体 ⇒ Apply 计数 0 ⇒ 本针红。
func TestB5rWizardFlowRunsEnvFixSegmentOnce(t *testing.T) {
	origFg := foregroundFlag
	t.Cleanup(func() { foregroundFlag = origFg })

	calls, apply := countApplier()
	chooses := 0
	var buf bytes.Buffer
	started := 0
	// cfg 里已有可用的 http agent ⇒ 跳过填 Key 段；Start 被注入 ⇒ 绝不真启动服务。
	cfg := &config.Config{
		DefaultAgent: "gemini",
		Agents: map[string]config.AgentConfig{
			"gemini": {Type: "http", Endpoint: "https://example.com", APIKey: "k"},
		},
	}
	err := runWizardFlow(cfg, envFixOptions{}, wizardFlowDeps{
		// 假机器：只缺 bubblewrap 一项（可代做），其余 7 项已就绪。
		EnvInput: func(*config.Config) (envcheck.Input, func()) { return b6Input(b6Host(false)), nil },
		Fix: envFixDeps{
			Out: &buf,
			Choose: func(envcheck.Row) fixChoice {
				chooses++
				return choiceFix
			},
			Apply: apply,
		},
		Stdin: strings.NewReader(""),
		Start: func(*cobra.Command, []string) error {
			started++
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := totalCalls(calls); got != 1 {
		t.Fatalf("向导主流程下安装函数总调用 = %d, want 1（修复段没被走到＝接线针失效）", got)
	}
	if calls["sandbox_bwrap"] != 1 {
		t.Fatalf("sandbox_bwrap 调用次数 = %d, want 1：%v", calls["sandbox_bwrap"], calls)
	}
	if chooses != 1 {
		t.Fatalf("询问次数 = %d, want 1（只缺一项，已就绪项不得被问）", chooses)
	}
	if got := strings.Count(buf.String(), "环境修复：代做 1 项，跳过 7 项，待授权 0 项，失败 0 项\n"); got != 1 {
		t.Fatalf("修复段汇总行出现 %d 次, want 1：\n%s", got, buf.String())
	}
	if started != 1 {
		t.Fatalf("启动段调用次数 = %d, want 1", started)
	}
	if !foregroundFlag {
		t.Fatal("向导末段必须以前台方式启动（foregroundFlag 未置位）")
	}
}

// 生产默认填充针：只注入 Out／Stdin／假机器（只缺 1 项且可代做），Choose／Apply／OnlyIDs
// 全留空 ⇒ 修复段必须自己填生产默认：真的逐项提问（输出里有提问行）、读不到输入按"跳过"、
// 一次安装函数都不执行（Apply 没被同意触发＝构建机零写动作）。
// 覆盖面按摘线实测划定：摘掉向导对修复段的调用／短路段体 ⇒ 无输出红；摘掉 Choose 填充 ⇒ nil 调用 panic 红。
// Apply 的填充要真被走到就得在本机装包，不在单测里做——已登记为残留项。
func TestB5rWizardFlowUsesProductionChooserAndSkipsOnEOF(t *testing.T) {
	origFg := foregroundFlag
	t.Cleanup(func() { foregroundFlag = origFg })

	var buf bytes.Buffer
	applied := 0
	cfg := &config.Config{
		DefaultAgent: "gemini",
		Agents: map[string]config.AgentConfig{
			"gemini": {Type: "http", Endpoint: "https://example.com", APIKey: "k"},
		},
	}
	err := runWizardFlow(cfg, envFixOptions{}, wizardFlowDeps{
		EnvInput: func(*config.Config) (envcheck.Input, func()) { return b6Input(b6Host(false)), nil },
		Fix: envFixDeps{
			Out: &buf,
			Apply: func(envcheck.Item, envcheck.Input) error {
				applied++
				return nil
			},
		},
		Stdin: strings.NewReader(""), // 终端里没有答案：必须按跳过，不能当同意
		Start: func(*cobra.Command, []string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(buf.String(), "    选 1＝1 代做，2＝跳过（回车＝跳过）："); got != 1 {
		t.Fatalf("提问行出现 %d 次, want 1（生产的 envChooser 没被接到向导主流程上）：\n%s", got, buf.String())
	}
	if got := strings.Count(buf.String(), "已跳过"); got != 1 {
		t.Fatalf("「已跳过」出现 %d 次, want 1：\n%s", got, buf.String())
	}
	if got := strings.Count(buf.String(), "环境修复：代做 0 项，跳过 8 项，待授权 0 项，失败 0 项\n"); got != 1 {
		t.Fatalf("汇总行出现 %d 次, want 1：\n%s", got, buf.String())
	}
	if applied != 0 {
		t.Fatalf("没拿到用户同意却执行了 %d 次安装函数", applied)
	}
}
