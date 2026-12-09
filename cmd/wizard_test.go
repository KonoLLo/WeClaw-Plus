package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/envcheck"
)

func TestSanitizeKey(t *testing.T) {
	cases := map[string]string{
		"  sk-abc\n": "sk-abc",
		`"sk-abc"`:   "sk-abc",
		"'sk-x'":     "sk-x",
		"  ":         "",
	}
	for in, want := range cases {
		if got := sanitizeKey(in); got != want {
			t.Fatalf("sanitizeKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHasChatAgent(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
		want bool
	}{
		{"empty", &config.Config{}, false},
		{"http with key", &config.Config{Agents: map[string]config.AgentConfig{
			"gemini": {Type: "http", Endpoint: "https://example.com", APIKey: "k"},
		}}, true},
		{"http without key", &config.Config{Agents: map[string]config.AgentConfig{
			"gemini": {Type: "http", Endpoint: "https://example.com"},
		}}, false},
		{"acp with command", &config.Config{Agents: map[string]config.AgentConfig{
			"claude": {Type: "acp", Command: "claude-agent-acp"},
		}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasChatAgent(tc.cfg); got != tc.want {
				t.Fatalf("hasChatAgent = %v, want %v", got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------- B1 针 ----
//
// B1 的形状要求：能力表只有一张（internal/envcheck），wizard 子命令是它的第一个消费方，
// --check 只读。摘掉 rootCmd.AddCommand(wizardCmd)、摘掉 --check 分支、把某个 detector
// 的注册行删掉、或让 --check 走到 ensureAPIToken/config.Save，下面必有针变红。

// TestWizardSubcommandMounted 证明 `weclaw wizard --check` 真能被子命令解析到。
// 摘掉 cmd/wizard.go init() 里的 rootCmd.AddCommand(wizardCmd) ⇒ 第一断言即红。
func TestWizardSubcommandMounted(t *testing.T) {
	var names []string
	for _, c := range rootCmd.Commands() {
		names = append(names, c.Name())
	}
	if !strings.Contains(" "+strings.Join(names, " ")+" ", " wizard ") {
		t.Fatalf("根命令未挂载 wizard 子命令，实到：%v", names)
	}
	if wizardCmd.Use != "wizard" {
		t.Fatalf("wizardCmd.Use = %q，期望 \"wizard\"", wizardCmd.Use)
	}
	flag := wizardCmd.Flags().Lookup("check")
	if flag == nil {
		t.Fatal("wizard 子命令没有 --check 旗标（只读检测入口未接）")
	}
	if flag.Value.Type() != "bool" {
		t.Fatalf("--check 类型 = %q，期望 bool", flag.Value.Type())
	}
	if flag.DefValue != "false" {
		t.Fatalf("--check 默认值 = %q，期望 false（默认必须是交互向导，不是只读）", flag.DefValue)
	}
	if !strings.Contains(flag.Usage, "不写任何东西") {
		t.Fatalf("--check 说明漂移：%q", flag.Usage)
	}
	target, _, err := rootCmd.Find([]string{"wizard", "--check"})
	if err != nil {
		t.Fatalf("rootCmd.Find(wizard --check) 失败：%v", err)
	}
	if target != wizardCmd {
		t.Fatal("weclaw wizard 解析到的不是 wizardCmd（ cobra 接线断了）")
	}
}

// TestWizardCheckIsReadOnly 直接驱动生产入口 runWizard（= wizardCmd.RunE），
// 断言两件事：八行都打出来了；家目录里一个新文件都没产生。
//
// ⚠ 这里**不能**用 wizardCmd.Execute()：cobra 的 ExecuteC 会先回到根命令再拿
// os.Args[1:]（测试二进制的参数）找子命令，找不到就落到 root 的 RunE=runStart，
// 真去发起一次微信扫码登录。本仓第一条这类针就这么跑飞了 120 秒。RunE 的接线
// 由下面的指针断言覆盖，cobra 的挂载由 TestWizardSubcommandMounted 覆盖。
// 若把 --check 分支错接到 runWizardFlow（会 ensureAPIToken/落盘 config），只读断言即红。
func TestWizardCheckIsReadOnly(t *testing.T) {
	home := fakeHome(t)
	t.Setenv("WECLAW_DEFAULT_AGENT", "")
	t.Setenv("WECLAW_API_TOKEN", "")
	orig := wizardCheckFlag
	t.Cleanup(func() { wizardCheckFlag = orig })

	if reflect.ValueOf(wizardCmd.RunE).Pointer() != reflect.ValueOf(runWizard).Pointer() {
		t.Fatal("wizard 子命令的 RunE 不是 runWizard（cobra 接的是另一个函数）")
	}

	var buf bytes.Buffer
	wizardCmd.SetOut(&buf)
	t.Cleanup(func() { wizardCmd.SetOut(nil) })
	if err := wizardCmd.ParseFlags([]string{"--check"}); err != nil {
		t.Fatalf("--check 解析失败：%v", err)
	}
	if !wizardCheckFlag {
		t.Fatal("--check 没有落到只读分支（旗标绑定失败）")
	}
	if err := runWizard(wizardCmd, nil); err != nil {
		t.Fatalf("weclaw wizard --check 返回错误：%v", err)
	}

	out := buf.String()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 9 {
		t.Fatalf("只读检测应打印 8 行能力 + 1 行汇总，实到 %d 行：\n%s", len(lines), out)
	}
	for i, want := range []string{
		"[1/8] 服务单元 HOME：",
		"[2/8] 服务日志落盘：",
		"[3/8] 沙箱 bubblewrap：",
		"[4/8] 语音 edge-tts：",
		"[5/8] 服务器命令 身份/白名单：",
		"[6/8] 项目工作目录 vibe root：",
		"[7/8] 生图/生视频 Key：",
		"[8/8] 视频理解 Key：",
	} {
		if !strings.HasPrefix(lines[i], want) {
			t.Fatalf("第 %d 行 = %q，期望前缀 %q", i+1, lines[i], want)
		}
	}
	if !strings.HasPrefix(lines[8], "环境依赖：缺 ") || !strings.HasSuffix(lines[8], "（共 8 项）") {
		t.Fatalf("汇总行 = %q，期望「环境依赖：缺 N 项（共 8 项）」", lines[8])
	}
	// B6 之后表里有了 FixAuto 项，--check 也会照打「→ 1 修复」字样（它只是同一份文案），
	// 所以"只读"的真判据换成：不进入修复段的提问与回执、不写盘、不生成令牌。
	if strings.Contains(out, "选 1＝") || strings.Contains(out, "环境修复：") {
		t.Fatalf("--check 落进了修复段（会提问/执行代做）：%s", out)
	}

	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("--check 写了东西，家目录出现 %v（只读承诺被破坏）", dirNames(entries))
	}
	if _, err := os.Stat(filepath.Join(home, ".weclaw")); !os.IsNotExist(err) {
		t.Fatalf("--check 创建了 ~/.weclaw：%v", err)
	}
	if os.Getenv("WECLAW_API_TOKEN") != "" {
		t.Fatal("--check 生成了 API 令牌（ensureAPIToken 被误接进只读路径）")
	}
}

// dirNames 只为失败信息可读。
func dirNames(entries []os.DirEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// wizardCheckHost 是可控的文件系统/PATH 探针。
type wizardCheckHost struct {
	paths map[string]string // LookPath：命令名 → 解析到的路径
	files map[string]string // Exists + ReadFile：路径 → 内容
	errs  map[string]error  // 按路径/命令名注入错误
}

func (h wizardCheckHost) LookPath(name string) (string, error) {
	if err := h.errs[name]; err != nil {
		return "", err
	}
	if p, ok := h.paths[name]; ok {
		return p, nil
	}
	return "", fmt.Errorf("exec: %q: not found", name)
}

func (h wizardCheckHost) Exists(path string) (bool, error) {
	if err := h.errs[path]; err != nil {
		return false, err
	}
	_, ok := h.files[path]
	return ok, nil
}

func (h wizardCheckHost) ReadFile(path string) ([]byte, error) {
	if err := h.errs[path]; err != nil {
		return nil, err
	}
	data, ok := h.files[path]
	if !ok {
		return nil, fmt.Errorf("open %s: no such file or directory", path)
	}
	return []byte(data), nil
}

// wizardCheckProber 冒充账号库里的 account_secrets 指纹查询。
type wizardCheckProber struct {
	has map[string]bool
	err map[string]error
}

func (p wizardCheckProber) GetAccountSecretFingerprint(accountID int64, providerID string) (string, bool, error) {
	if err := p.err[providerID]; err != nil {
		return "", false, err
	}
	if p.has[providerID] {
		return "sha256:deadbeef", true, nil
	}
	return "", false, nil
}

// TestRenderEnvcheckReportPrintsTheWholeTable 把 wizard 的打印段锁成字面量：
// 一行都不能多、一行都不能少，缺项必须带修复指向。
// 摘掉 envcheck.Table() 里任一注册行 ⇒ 行序/行号/汇总数字全漂 ⇒ 本针红。
func TestRenderEnvcheckReportPrintsTheWholeTable(t *testing.T) {
	const unit = "/etc/systemd/system/weclaw.service"
	full := envcheck.Input{
		GOOS: "linux",
		Host: wizardCheckHost{
			paths: map[string]string{
				"systemctl": "/usr/bin/systemctl",
				"bwrap":     "/usr/bin/bwrap",
				"edge-tts":  "/usr/local/bin/edge-tts",
			},
			files: map[string]string{
				unit:                       "[Service]\nEnvironment=HOME=/root\nStandardOutput=append:/root/.weclaw/weclaw.log\n",
				"/home/vibework/account-1": "",
			},
		},
		Secrets:     wizardCheckProber{has: map[string]bool{"zhipu": true}},
		AccountID:   1,
		OwnerUserID: "wxid_owner",
		ShellUser:   "weclaw1",
		VibeRoot:    "/home/vibework/account-1",
		UnitPath:    unit,
	}
	const wantFull = "[1/8] 服务单元 HOME：已就绪（/etc/systemd/system/weclaw.service）\n" +
		"[2/8] 服务日志落盘：已就绪（日志直接落 append 文件）\n" +
		"[3/8] 沙箱 bubblewrap：已就绪（/usr/bin/bwrap）\n" +
		"[4/8] 语音 edge-tts：已就绪（/usr/local/bin/edge-tts）\n" +
		"[5/8] 服务器命令 身份/白名单：已就绪（owner 已绑定，降权身份 weclaw1）\n" +
		"[6/8] 项目工作目录 vibe root：已就绪（/home/vibework/account-1）\n" +
		"[7/8] 生图/生视频 Key：已就绪（库里已有 智谱 Key）\n" +
		"[8/8] 视频理解 Key：缺（账号 1 的库里没有 Gemini Key） → 在微信里发 /setup 填 Gemini Key  2 跳过\n" +
		"环境依赖：缺 1 项（共 8 项）\n"
	var buf bytes.Buffer
	if err := renderEnvcheckReport(&buf, full); err != nil {
		t.Fatal(err)
	}
	if buf.String() != wantFull {
		t.Fatalf("只读检测输出不符：\n实际:\n%s期望:\n%s", buf.String(), wantFull)
	}

	// 空机器（无 systemd、无 bwrap、库没打开）：不适用不能冒充"缺"，未知也不能。
	bare := envcheck.Input{GOOS: "linux", Host: wizardCheckHost{}}
	buf.Reset()
	if err := renderEnvcheckReport(&buf, bare); err != nil {
		t.Fatal(err)
	}
	const wantBare = "[1/8] 服务单元 HOME：不适用（本机没有 systemctl，服务由 weclaw start 直跑）\n" +
		"[2/8] 服务日志落盘：不适用（本机没有 systemctl，服务由 weclaw start 直跑）\n" +
		"[3/8] 沙箱 bubblewrap：缺（未安装 bwrap） → 1 安装（需 root）：apt-get install bubblewrap（缺则项目沙箱不可用，管理员等于裸奔）  2 跳过\n" +
		"[4/8] 语音 edge-tts：缺（未安装 edge-tts） → pip install edge-tts（向导不代装，避免撞既有环境）  2 跳过\n" +
		"[5/8] 服务器命令 身份/白名单：未知（账号库未打开，读不到 owner 与降权身份） → 在微信里完成扫码登录并由 /setup 绑定 owner，降权用户在账号库里就绪  2 跳过\n" +
		"[6/8] 项目工作目录 vibe root：缺（vibe root 为空（方案 §2.1：为空即缺陷，不静默）） → 1 创建（需 root）：创建账号根目录 /home/vibework/account-<id>  2 跳过\n" +
		"[7/8] 生图/生视频 Key：未知（账号库未打开，读不到 智谱 Key） → 在微信里发 /setup 填智谱 Key  2 跳过\n" +
		"[8/8] 视频理解 Key：未知（账号库未打开，读不到 Gemini Key） → 在微信里发 /setup 填 Gemini Key  2 跳过\n" +
		"环境依赖：缺 3 项（共 8 项）\n"
	if buf.String() != wantBare {
		t.Fatalf("空机器输出不符：\n实际:\n%s期望:\n%s", buf.String(), wantBare)
	}
}
