package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/envcheck"
)

// 12-09 口径变更：缺 WECLAW_API_TOKEN 不再拒绝启动，而是自动生成并落盘
// （见 ensureAPIToken 与 p157_first_run_test.go 的完整针）。
func TestRequireAPIToken(t *testing.T) {
	t.Setenv("WECLAW_API_TOKEN", "configured-token")
	if err := ensureAPIToken(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("WECLAW_API_TOKEN"); got != "configured-token" {
		t.Fatalf("显式环境值必须优先，实际被改成 %q", got)
	}
}

func TestReleaseWorkflowBuildsDocumentedBinaries(t *testing.T) {
	workflow, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil {
		// 重构树第 0 步只复制 .go/.py 源码，.github/、service/、README.md、Dockerfile
		// 等非源码文件不在树内。文件「不存在」不等于回归，故跳过并打印原因；
		// 文件一旦存在，下面的断言照常执行（内容回归仍会红）。
		t.Skipf("skip: ../.github/workflows/release.yml 不可读（重构树未复制非源码文件）：%v", err)
	}
	text := string(workflow)
	for _, want := range []string{"needs: test", "go-version: '1.25'", "go test ./...", "go vet ./...", "BINARY=\"WeClaw-Plus_", "go build", ".sha256", "workflow_dispatch", "github.event.inputs.tag"} {
		if !strings.Contains(text, want) {
			t.Fatalf("release workflow missing %q", want)
		}
	}
	for _, forbidden := range []string{"tar -czf", "zip -q", "LEGACY=", "weclaw_${{ matrix.goos }}", "checksums.txt"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("release workflow still contains %q", forbidden)
		}
	}
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Skipf("skip: ../README.md 不可读（重构树未复制非源码文件）：%v", err)
	}
	for _, want := range []string{"WeClaw-Plus_linux_amd64", "WeClaw-Plus_windows_amd64.exe", "KonoLLo × QoderCN", "个人定制版", "Fork 后启用 Actions", "gh workflow run Release"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README missing documented item %q", want)
		}
	}
}

// B5 模板合一：仓库里 service/weclaw.service 是唯一一份单元模板，install.sh 不再内联。
// 这条针原先靠 t.Skip 放过"重构树没有非源码文件"，而模板正是这次要修的根因，
// 所以文件必须进树、断言必须真跑（缺文件＝红，不是跳）。
func TestShippedStartTemplatesUseForeground(t *testing.T) {
	unit, err := os.ReadFile("../service/weclaw.service")
	if err != nil {
		t.Fatalf("../service/weclaw.service 必须在重构树内（B5 唯一模板的落点）：%v", err)
	}
	text := string(unit)
	for _, want := range []string{
		"ExecStart=/usr/local/bin/weclaw start -f",
		"Environment=HOME=/root",
		"Restart=always",
		"RestartSec=5",
		"ExecStartPre=/bin/mkdir -p /root/.weclaw",
		"StandardOutput=append:/root/.weclaw/service.log",
		"StandardError=append:/root/.weclaw/service.log",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("systemd 模板缺 %q", want)
		}
	}
	// journal＝无 journald 的机器上失败完全不可见（1.7.1 实测根因）。
	for _, forbidden := range []string{"StandardOutput=journal", "StandardError=journal"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("systemd 模板仍含 %q", forbidden)
		}
	}
	// 单元带 CR 时 systemd 把 Environment 值读成 "/root\r"，服务照样起不来。
	if strings.Contains(text, "\r") {
		t.Fatal("systemd 单元含 CR：Environment 值会变成 \"/root\\r\"，服务照样起不来")
	}
	// 模板里的数据目录必须跟着程序自己算的那个目录走（cmd/start.go 的 weclawDir）。
	wantStateDir := "/root/" + filepath.Base(weclawDir())
	if !strings.Contains(text, wantStateDir) {
		t.Fatalf("模板数据目录应为 %q，实际模板与 weclawDir() 已漂移", wantStateDir)
	}
	// append 目标不能是 weclaw.log：retention.RotateWriter 轮转时会 rename 那个文件，
	// systemd 持有的旧 fd 会在第一次轮转后继续写已改名的文件＝又变静默。
	if strings.Contains(text, "append:"+wantStateDir+"/"+filepath.Base(logFile())) {
		t.Fatalf("模板把 stdout 指向了轮转中的 %s", filepath.Base(logFile()))
	}
	dockerfile, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Fatalf("../Dockerfile 必须随模板一起进重构树：%v", err)
	}
	if !strings.Contains(string(dockerfile), `CMD ["start", "-f"]`) {
		t.Fatal("Docker template must run in foreground")
	}
}

// B6 交叉针：仓库模板与向导的代做动作必须逐字同源。
// 改了模板不改 fixes.go（或反之）＝屏幕上说一套、写进单元的是另一套。
func TestB6UnitTemplateAndFixerShareOneLiteral(t *testing.T) {
	unit, err := os.ReadFile("../service/weclaw.service")
	if err != nil {
		t.Fatalf("../service/weclaw.service 必须在重构树内：%v", err)
	}
	text := string(unit)
	for _, want := range []string{
		envcheck.UnitHomeDirective,
		envcheck.UnitStdoutDirective,
		envcheck.UnitStderrDirective,
		envcheck.UnitMkdirPreStart,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("仓库模板缺向导代做的指令 %q", want)
		}
	}
	if envcheck.ServiceLogPath != "/root/.weclaw/service.log" {
		t.Fatalf("ServiceLogPath = %q, want /root/.weclaw/service.log", envcheck.ServiceLogPath)
	}
	// 表里给用户的指向必须说同一个文件，不能一个说 service.log 一个写 weclaw.log。
	for _, item := range envcheck.Table() {
		switch item.ID {
		case "unit_home":
			if !strings.Contains(item.Fix.Guide, envcheck.UnitHomeDirective) {
				t.Fatalf("unit_home 的指向没说到实际写入的指令：%q", item.Fix.Guide)
			}
		case "unit_logfile":
			if !strings.Contains(item.Fix.Guide, envcheck.ServiceLogPath) {
				t.Fatalf("unit_logfile 的指向没说到实际写入的文件：%q", item.Fix.Guide)
			}
		}
	}
}

// install.sh 只引用仓库模板，不携带第二份模板正文——两份漂移正是 1.7.1
// 「装完服务起不来」的直接成因（方案 §1 病根 A）。
func TestInstallScriptDoesNotCarryASecondUnitTemplate(t *testing.T) {
	script, err := os.ReadFile("../install.sh")
	if err != nil {
		t.Fatalf("../install.sh 必须在重构树内：%v", err)
	}
	text := string(script)
	for _, forbidden := range []string{"[Service]", "RestartSec", "StandardOutput=", "Environment=HOME="} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("install.sh 里出现第二份模板片段 %q", forbidden)
		}
	}
	// 引用必须落在真正取件的那行。摘线实测（⑦）：把 UNIT_SOURCE 的模板名改掉、
	// 注释里仍留 "service/weclaw.service"，整文 includes 照样绿——所以只认赋值行本身。
	if !unitSourcePointsToTemplate(text) {
		t.Fatal(`install.sh 的 UNIT_SOURCE 未指向仓库唯一模板 .../${TEMPLATE_REF}/service/weclaw.service`)
	}
	if !strings.Contains(text, `curl -fsSL -o "$TMP_UNIT" "$UNIT_SOURCE"`) {
		t.Fatal("install.sh 没有按 UNIT_SOURCE 取模板（取件行漂移）")
	}
	// 取不到模板必须说出来并退回手动启动，不许静默失败。
	if !strings.Contains(text, "取不到服务单元模板") {
		t.Fatal("install.sh 缺「取不到模板」的显式回执")
	}
	// 安装只写单元，不停止已有进程，也不自动启动/启用。
	if strings.Contains(text, `"$DEST" stop`) || strings.Contains(text, `&& $SYSRUN systemctl enable --now`) {
		t.Fatal("install.sh 仍会自动改变正在运行的服务")
	}
	if !strings.Contains(text, `TEMPLATE_REF="${TEMPLATE_REF:-$VERSION}"`) {
		t.Fatal("服务单元模板未默认绑定所选发行版")
	}
	// CRLF 的 shell 脚本在 Linux 上直接被 sh 读成非法选项（.gitattributes 已钉 eol=lf）。
	if strings.Contains(text, "\r") {
		t.Fatal("../install.sh 含 CR：必须以 LF 入库，否则一键安装在 Linux 上秒坏")
	}
}

// unitSourcePointsToTemplate 只看 UNIT_SOURCE 赋值行的结尾，注释里的同名路径不算引用。
func unitSourcePointsToTemplate(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "UNIT_SOURCE=") {
			continue
		}
		return strings.HasSuffix(line, `/service/weclaw.service"`)
	}
	return false
}

// installArchCaseLine 只认 install.sh 里真正的 case 分支行（`  aarch64|arm64) ARCH="arm64" ;;`）。
// 不用整文 strings.Contains：注释里出现 ARCH 字面量就会假绿（§四七六 N2 的同一形状）。
var installArchCaseLine = regexp.MustCompile(`^[[:space:]]*([a-z0-9_|]+)[[:space:]]*\)[[:space:]]*ARCH="([a-z0-9_]+)"[[:space:]]*;;[[:space:]]*$`)

func installArchCases(text string) map[string]string {
	got := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if m := installArchCaseLine.FindStringSubmatch(strings.TrimRight(line, "\r")); m != nil {
			got[m[1]] = m[2]
		}
	}
	return got
}

// P1-71 ①：uname -m 的机型必须映射到 CI 真正产出的那个 ARCH 值。
// 曾经的漂移是 `aarch64|arm64) ARCH="amd64"`：ARM64 机一键安装下到 amd64 二进制＝exec format error，
// 且这一行当时没有任何针（改回 arm64 跑整包 ./cmd 仍全绿）。
func TestInstallScriptMapsUnameArchToReleaseAsset(t *testing.T) {
	script, err := os.ReadFile("../install.sh")
	if err != nil {
		t.Fatalf("../install.sh 必须在重构树内：%v", err)
	}
	text := string(script)
	cases := installArchCases(text)
	// 先证量具在跑：解析不到分支＝这条针本身失效，不许当"没问题"放过。
	if len(cases) != 2 {
		t.Fatalf("install.sh 按行解析到 %d 条 ARCH 分支, want 2（解析式失效＝假绿）：%v", len(cases), cases)
	}
	for branch, want := range map[string]string{"x86_64|amd64": "amd64", "aarch64|arm64": "arm64"} {
		got, ok := cases[branch]
		if !ok {
			t.Fatalf("install.sh 缺 ARCH 分支 %q，实到 %v", branch, cases)
		}
		if got != want {
			t.Fatalf("%s) ARCH=%q, want %q", branch, got, want)
		}
		// 同源判据：值必须是本分支自己列出的机型名——amd64 只能来自 x86_64|amd64。
		if !strings.Contains("|"+branch+"|", "|"+got+"|") {
			t.Fatalf("分支 %q 映射到 %q：值不在本分支机型里＝ARM64 机下到别的架构的二进制", branch, got)
		}
	}
	// 值直接进发布资产名，所以"同源"的对照对象是 release.yml 的 WeClaw-Plus_${OS}_${ARCH}。
	if line := installFilenameLine(text); line != `FILENAME="WeClaw-Plus_${OS}_${ARCH}"` {
		t.Fatalf("取件文件名行漂移：%q", line)
	}
}

// installFilenameLine 只回 FILENAME 赋值行本体，注释里的资产名样例不算。
func installFilenameLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if l := strings.TrimSpace(line); strings.HasPrefix(l, `FILENAME="WeClaw-Plus_`) {
			return l
		}
	}
	return ""
}
