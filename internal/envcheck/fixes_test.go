package envcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixHost 只有 LookPath 参与修复段的 systemctl/apt 判定，别的都不用。
type fixHost struct{ bins map[string]string }

func (h fixHost) LookPath(name string) (string, error) {
	if p, ok := h.bins[name]; ok {
		return p, nil
	}
	return "", os.ErrNotExist
}

func (h fixHost) Exists(string) (bool, error)     { return false, nil }
func (h fixHost) ReadFile(string) ([]byte, error) { return nil, os.ErrNotExist }

func writeUnit(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "weclaw.service")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func readUnit(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// --- 纯函数：指令插入的三种形态 ---

func TestB6EnsureUnitDirectiveAddsReplacesAndIsIdempotent(t *testing.T) {
	base := "[Unit]\nDescription=x\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/weclaw start -f\n\n[Install]\nWantedBy=multi-user.target\n"

	// 完全没有＝插到 [Service] 段内最后一条键值之后（这里是 ExecStart 那行后面）。
	withHome, changed := ensureUnitDirective(base, UnitHomeDirective)
	if !changed {
		t.Fatal("缺 Environment=HOME 时必须判定为有改动")
	}
	want := "[Unit]\nDescription=x\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/weclaw start -f\nEnvironment=HOME=/root\n\n[Install]\nWantedBy=multi-user.target\n"
	if withHome != want {
		t.Fatalf("插入结果 =\n%q\nwant\n%q", withHome, want)
	}
	// 幂等：再跑一次一个字节都不改。
	again, changed2 := ensureUnitDirective(withHome, UnitHomeDirective)
	if changed2 || again != withHome {
		t.Fatalf("已成立的指令必须原样返回，changed=%v", changed2)
	}
	// 同键不同值＝整行替换，不留第二条 Environment=HOME。
	wrong := strings.Replace(base, "Type=simple\n", "Type=simple\nEnvironment=HOME=/home/deploy\n", 1)
	fixed, changed3 := ensureUnitDirective(wrong, UnitHomeDirective)
	if !changed3 {
		t.Fatal("同键不同值必须判定为有改动")
	}
	if strings.Count(fixed, "Environment=HOME=") != 1 || !strings.Contains(fixed, "Environment=HOME=/root") {
		t.Fatalf("替换结果 =\n%q", fixed)
	}
	// 没有 [Service] 段的单元不猜格式。
	headless, changed4 := ensureUnitDirective("[Unit]\nDescription=x\n", UnitHomeDirective)
	if changed4 || headless != "[Unit]\nDescription=x\n" {
		t.Fatalf("缺 [Service] 段时必须原样返回，changed=%v", changed4)
	}
}

func TestB6EnsureUnitDirectiveKeepsCRLFStyle(t *testing.T) {
	crlf := "[Service]\r\nType=simple\r\n\r\n[Install]\r\n"
	got, changed := ensureUnitDirective(crlf, UnitHomeDirective)
	if !changed {
		t.Fatal("CRLF 单元同样要补指令")
	}
	if !strings.Contains(got, "Environment=HOME=/root\r\n") {
		t.Fatalf("插入行必须沿用原换行风格：%q", got)
	}
}

// --- 四项代做动作 ---

func TestB6FixUnitHomePatchesInstalledUnit(t *testing.T) {
	path := writeUnit(t, "[Service]\nExecStart=/usr/local/bin/weclaw start -f\n")
	// 无 systemctl＝改完必须明说要手动生效，不能假装服务已重启。
	in := Input{GOOS: "linux", Host: fixHost{bins: map[string]string{}}, UnitPath: path}
	err := fixUnitHome(in)
	if err == nil || !strings.Contains(err.Error(), "本机没有 systemctl") {
		t.Fatalf("没有 systemctl 时必须报显式回执，实际 err=%v", err)
	}
	text := readUnit(t, path)
	if !strings.Contains(text, "Environment=HOME=/root") {
		t.Fatalf("单元未被补上 HOME：%q", text)
	}

	// 已就绪时再跑一次：无改动＝不报错，也不触发 reload。
	if err := fixUnitHome(in); err != nil {
		t.Fatalf("幂等重跑不该报错：%v", err)
	}

	// 单元根本不存在（从没跑过一键安装）：必须指回仓库模板，不自己造一份。
	missing := Input{GOOS: "linux", Host: fixHost{bins: map[string]string{"systemctl": "/usr/bin/systemctl"}},
		UnitPath: filepath.Join(t.TempDir(), "absent.service")}
	err = fixUnitHome(missing)
	if err == nil || !strings.Contains(err.Error(), "一键安装脚本") {
		t.Fatalf("缺单元必须指回唯一模板来源，实际 err=%v", err)
	}
}

func TestB6FixUnitLogFileTurnsJournalIntoAppendFile(t *testing.T) {
	path := writeUnit(t, "[Service]\nExecStart=/usr/local/bin/weclaw start -f\nStandardOutput=journal\nStandardError=journal\n")
	in := Input{GOOS: "linux", Host: fixHost{bins: map[string]string{}}, UnitPath: path}
	if err := fixUnitLogFile(in); err == nil {
		t.Fatal("无 systemctl 时也要显式回执")
	}
	text := readUnit(t, path)
	for _, want := range []string{
		"StandardOutput=append:/root/.weclaw/service.log",
		"StandardError=append:/root/.weclaw/service.log",
		"ExecStartPre=/bin/mkdir -p /root/.weclaw",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("修复后的单元缺 %q：\n%s", want, text)
		}
	}
	if strings.Contains(text, "journal") {
		t.Fatalf("journal 残留会继续保持静默：\n%s", text)
	}
	// 幂等重跑＝无改动＝不再报 reload 的错。
	if err := fixUnitLogFile(in); err != nil {
		t.Fatalf("已修好的单元重跑必须无副作用：%v", err)
	}
}

func TestB6FixSandboxNeverGuessesAPackageManager(t *testing.T) {
	in := Input{GOOS: "linux", Host: fixHost{bins: map[string]string{}}}
	err := fixSandbox(in)
	if err == nil || !strings.Contains(err.Error(), "本机没有 apt-get") {
		t.Fatalf("没有 apt-get 必须明说，实际 err=%v", err)
	}
	if err := fixSandbox(Input{GOOS: "windows", Host: fixHost{bins: map[string]string{"apt-get": "/usr/bin/apt-get"}}}); err == nil ||
		!strings.Contains(err.Error(), "沙箱只在 Linux 上生效") {
		t.Fatalf("非 Linux 上不该动包管理器：%v", err)
	}
	// bwrap 已在＝幂等成功，绝不重复 apt。
	if err := fixSandbox(Input{GOOS: "linux", Host: fixHost{bins: map[string]string{"bwrap": "/usr/bin/bwrap", "apt-get": "/usr/bin/apt-get"}}}); err != nil {
		t.Fatalf("已装沙箱必须直接返回成功（不重复安装）：%v", err)
	}
}

func TestB6FixVibeRootCreatesTheDirectoryAskedAbout(t *testing.T) {
	root := filepath.Join(t.TempDir(), "account-7")
	in := Input{GOOS: "linux", Host: fixHost{bins: map[string]string{}}, AccountID: 7, VibeRoot: root}
	if err := fixVibeRoot(in); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		t.Fatalf("工作目录没建出来：%v", err)
	}
	// 账号根的规范形态是字面量，改了它＝改了方案 §2.1 的权威源。
	if got := AccountVibeRoot(7); got != "/home/vibework/account-7" {
		t.Fatalf("AccountVibeRoot(7) = %q, want /home/vibework/account-7", got)
	}
	if got := AccountVibeRoot(0); got != "/home/vibework/account-<id>" {
		t.Fatalf("AccountVibeRoot(0) = %q, want 带占位的文案", got)
	}
}
