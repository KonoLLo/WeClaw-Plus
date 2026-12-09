package envcheck

import (
	"errors"
	"strings"
	"testing"
)

// --- 测试替身 ---

// fakeHost 让检测在 Windows 开发机上也能判出 Linux 结论：检测函数只认 Input，
// 不认 runtime.GOOS，所以摘线实验不依赖真实机器环境。
type fakeHost struct {
	binaries map[string]string
	files    map[string]string
}

func (h fakeHost) LookPath(name string) (string, error) {
	if p, ok := h.binaries[name]; ok {
		return p, nil
	}
	return "", errors.New("not found")
}

func (h fakeHost) Exists(path string) (bool, error) {
	_, ok := h.files[path]
	return ok, nil
}

func (h fakeHost) ReadFile(path string) ([]byte, error) {
	if data, ok := h.files[path]; ok {
		return []byte(data), nil
	}
	return nil, errors.New("no such file")
}

type fakeSecrets struct {
	has   map[string]bool
	err   error
	calls []string
}

func (s *fakeSecrets) GetAccountSecretFingerprint(accountID int64, providerID string) (string, bool, error) {
	s.calls = append(s.calls, providerID)
	if s.err != nil {
		return "", false, s.err
	}
	if s.has[providerID] {
		return "fp-" + providerID, true, nil
	}
	return "", false, nil
}

func linuxInput(host Host, secrets SecretProber) Input {
	return Input{
		GOOS:        "linux",
		Host:        host,
		Secrets:     secrets,
		AccountID:   1,
		OwnerUserID: "wx-owner",
		ShellUser:   "weclaw1",
		VibeRoot:    "/home/vibework",
		UnitPath:    "/etc/systemd/system/weclaw.service",
	}
}

func emptyHost() fakeHost {
	return fakeHost{binaries: map[string]string{}, files: map[string]string{}}
}

// --- 表本体（摘掉任何一条注册，本针必红）---

func TestEnvcheck_TableIsTheEightItemContract(t *testing.T) {
	items := Table()
	wantIDs := []string{
		"unit_home",
		"unit_logfile",
		"sandbox_bwrap",
		"voice_edge_tts",
		"shell_identity",
		"vibe_root",
		"image_video_key",
		"video_understanding_key",
	}
	if len(items) != len(wantIDs) {
		t.Fatalf("能力表条目数 = %d, want %d", len(items), len(wantIDs))
	}
	for i, want := range wantIDs {
		if items[i].ID != want {
			t.Fatalf("第 %d 项 ID = %q, want %q", i+1, items[i].ID, want)
		}
	}
	// 中文名与屏幕顺序是四个消费方共用的，逐字钉住（改字＝四个消费方一起改，必须过这里）。
	wantNames := []string{
		"服务单元 HOME",
		"服务日志落盘",
		"沙箱 bubblewrap",
		"语音 edge-tts",
		"服务器命令 身份/白名单",
		"项目工作目录 vibe root",
		"生图/生视频 Key",
		"视频理解 Key",
	}
	for i, want := range wantNames {
		if items[i].Name != want {
			t.Fatalf("第 %d 项中文名 = %q, want %q", i+1, items[i].Name, want)
		}
	}
	// 是否需 root：本批按方案 §3.1 定，B6 的执行段直接读它决定是否走 sudo。
	wantRoot := []bool{true, true, true, false, true, true, false, false}
	for i, want := range wantRoot {
		if items[i].NeedsRoot != want {
			t.Fatalf("第 %d 项 NeedsRoot = %v, want %v", i+1, items[i].NeedsRoot, want)
		}
		if !items[i].Skippable {
			t.Fatalf("第 %d 项本批必须可跳过（B6 才收紧）", i+1)
		}
		if items[i].Detect == nil {
			t.Fatalf("第 %d 项没接检测函数", i+1)
		}
	}
	// B6 收紧：哪些项向导能代做，逐字钉在这里。改成 FixGuide 或删掉动词/Apply，本针必红。
	wantAuto := []string{"", "", "安装", "", "", "创建", "", ""}
	for i, want := range wantAuto {
		if want == "" {
			continue
		}
		if items[i].Fix.Mode != FixAuto {
			t.Fatalf("第 %d 项应为 FixAuto，实际 mode=%d", i+1, int(items[i].Fix.Mode))
		}
		if items[i].Fix.Verb != want {
			t.Fatalf("第 %d 项动词 = %q, want %q", i+1, items[i].Fix.Verb, want)
		}
		if items[i].Fix.Apply == nil {
			t.Fatalf("第 %d 项 FixAuto 却没接 Apply（修复段会退化成只打印）", i+1)
		}
	}
	// 服务两项同样是代做项（写单元文件），单列出来免得被上面的空串淹没。
	for _, idx := range []int{0, 1} {
		if items[idx].Fix.Mode != FixAuto || items[idx].Fix.Apply == nil {
			t.Fatalf("第 %d 项服务修复应为 FixAuto＋Apply，实际 mode=%d apply==nil:%v", idx+1, int(items[idx].Fix.Mode), items[idx].Fix.Apply == nil)
		}
	}
	// 边界（方案 §8）：语音永不代装、Key 永不代填——这两项必须是 FixGuide。
	for _, idx := range []int{3, 6, 7} {
		if items[idx].Fix.Mode != FixGuide || items[idx].Fix.Apply != nil {
			t.Fatalf("第 %d 项必须只给指向（FixGuide 且无 Apply）", idx+1)
		}
	}
}

func TestEnvcheck_ValidateRejectsADetachedDetector(t *testing.T) {
	broken := []Item{{ID: "sandbox_bwrap", Name: "沙箱 bubblewrap", Fix: FixSpec{Mode: FixGuide, Guide: "x"}}}
	err := Validate(broken)
	if err == nil || !strings.Contains(err.Error(), "sandbox_bwrap 没接检测函数") {
		t.Fatalf("摘掉检测函数必须被自检拒掉，实际 err=%v", err)
	}
	if err := Validate(Table()); err != nil {
		t.Fatalf("生产表必须通过自检：%v", err)
	}
	autoNoApply := []Item{{ID: "x", Name: "x", Detect: func(Input) Finding { return Finding{} }, Fix: FixSpec{Mode: FixAuto}}}
	if err := Validate(autoNoApply); err == nil || !strings.Contains(err.Error(), "标了 FixAuto 却没有 Apply 动作") {
		t.Fatalf("FixAuto 无 Apply 必须被拒：%v", err)
	}
	autoNoVerb := []Item{{ID: "x", Name: "x", Detect: func(Input) Finding { return Finding{} }, Fix: FixSpec{Mode: FixAuto, Apply: func(Input) error { return nil }}}}
	if err := Validate(autoNoVerb); err == nil || !strings.Contains(err.Error(), "标了 FixAuto 却没有屏幕动词") {
		t.Fatalf("FixAuto 无动词必须被拒（屏幕会出现没有动作的编号）：%v", err)
	}
	guideNoText := []Item{{ID: "y", Name: "y", Detect: func(Input) Finding { return Finding{} }, Fix: FixSpec{Mode: FixGuide}}}
	if err := Validate(guideNoText); err == nil || !strings.Contains(err.Error(), "标了 FixGuide 却没有指向文案") {
		t.Fatalf("FixGuide 无文案必须被拒：%v", err)
	}
}

// --- 逐项检测 ---

func TestEnvcheck_SandboxMissingOnLinuxPrintsDocumentedLine(t *testing.T) {
	in := linuxInput(emptyHost(), &fakeSecrets{has: map[string]bool{"zhipu": true, "gemini": true}})
	lines := Lines(in)
	// 全字面量期望：方案 §3.1 的第 3 行形状（验收判据＝缺 bwrap 时必须打印"沙箱：缺"）。
	want := "[3/8] 沙箱 bubblewrap：缺（未安装 bwrap） → 1 安装（需 root）：apt-get install bubblewrap（缺则项目沙箱不可用，管理员等于裸奔）  2 跳过"
	if lines[2] != want {
		t.Fatalf("沙箱行 =\n%q\nwant\n%q", lines[2], want)
	}
}

func TestEnvcheck_SandboxReadyDoesNotNag(t *testing.T) {
	host := fakeHost{binaries: map[string]string{"bwrap": "/usr/bin/bwrap", "systemctl": "/usr/bin/systemctl"}}
	in := linuxInput(host, &fakeSecrets{has: map[string]bool{"zhipu": true, "gemini": true}})
	line := Lines(in)[2]
	if line != "[3/8] 沙箱 bubblewrap：已就绪（/usr/bin/bwrap）" {
		t.Fatalf("已装沙箱行 = %q", line)
	}
	if strings.Contains(line, "跳过") {
		t.Fatalf("已就绪项不该再催用户操作：%q", line)
	}
}

func TestEnvcheck_StoreClosedReportsUnknownNotMissing(t *testing.T) {
	// 库没打开：判"未知"，绝不能判"缺 Key"——后者会骗用户去微信重填一遍。
	in := linuxInput(emptyHost(), nil)
	lines := Lines(in)
	for _, idx := range []int{6, 7} {
		if !strings.Contains(lines[idx], "：未知（账号库未打开") {
			t.Fatalf("第 %d 项库未开时应为未知，实际 %q", idx+1, lines[idx])
		}
		if strings.Contains(lines[idx], "：缺") {
			t.Fatalf("第 %d 项不得把\"检测不了\"报成\"缺\"：%q", idx+1, lines[idx])
		}
	}
	if !strings.Contains(lines[6], "在微信里发 /setup 填智谱 Key") {
		t.Fatalf("未知项也要给指向：%q", lines[6])
	}
}

func TestEnvcheck_KeyMissingPointsToWeChatSetup(t *testing.T) {
	secrets := &fakeSecrets{has: map[string]bool{"gemini": true}}
	in := linuxInput(emptyHost(), secrets)
	lines := Lines(in)
	if !strings.HasPrefix(lines[6], "[7/8] 生图/生视频 Key：缺（账号 1 的库里没有 智谱 Key）") {
		t.Fatalf("生图项 = %q", lines[6])
	}
	if !strings.Contains(lines[6], "在微信里发 /setup 填智谱 Key") {
		t.Fatalf("生图项缺 Key 必须指向 /setup：%q", lines[6])
	}
	if !strings.HasPrefix(lines[7], "[8/8] 视频理解 Key：已就绪（库里已有 Gemini Key）") {
		t.Fatalf("视频理解项 = %q", lines[7])
	}
	// 两项都必须查库，不能只查一项。
	if strings.Join(secrets.calls, ",") != "zhipu,gemini" {
		t.Fatalf("库里探测顺序 = %v, want [zhipu gemini]", secrets.calls)
	}
}

func TestEnvcheck_KeyProbeErrorIsUnknown(t *testing.T) {
	in := linuxInput(emptyHost(), &fakeSecrets{err: errors.New("database is locked")})
	line := Lines(in)[6]
	if !strings.Contains(line, "：未知（读账号库失败：database is locked）") {
		t.Fatalf("探测报错必须是未知：%q", line)
	}
}

func TestEnvcheck_UnitHomeRequiresEnvironmentHome(t *testing.T) {
	host := fakeHost{
		binaries: map[string]string{"systemctl": "/usr/bin/systemctl"},
		files: map[string]string{
			"/etc/systemd/system/weclaw.service": "[Service]\nExecStart=/usr/local/bin/weclaw start -f\n",
		},
	}
	in := linuxInput(host, &fakeSecrets{has: map[string]bool{"zhipu": true, "gemini": true}})
	if Lines(in)[0] != "[1/8] 服务单元 HOME：缺（单元缺 Environment=HOME，服务读不到凭据） → 1 修复（需 root）：往已安装的单元里补 Environment=HOME=/root  2 跳过" {
		t.Fatalf("无 HOME 的单元行 = %q", Lines(in)[0])
	}
	host.files["/etc/systemd/system/weclaw.service"] = "[Service]\nEnvironment=HOME=/root\nStandardOutput=append:/root/.weclaw/weclaw.log\n"
	if Lines(in)[0] != "[1/8] 服务单元 HOME：已就绪（/etc/systemd/system/weclaw.service）" {
		t.Fatalf("补了 HOME 的单元行 = %q", Lines(in)[0])
	}
}

func TestEnvcheck_LogFileMissingWhenJournalUnavailable(t *testing.T) {
	host := fakeHost{
		binaries: map[string]string{"systemctl": "/usr/bin/systemctl"},
		files: map[string]string{
			"/etc/systemd/system/weclaw.service": "[Service]\nEnvironment=HOME=/root\nStandardOutput=journal\n",
		},
	}
	line := Lines(linuxInput(host, &fakeSecrets{has: map[string]bool{"zhipu": true, "gemini": true}}))[1]
	if !strings.HasPrefix(line, "[2/8] 服务日志落盘：缺（journal 不可用且未配 append 文件，失败会完全看不见）") {
		t.Fatalf("journal 不可用必须报缺：%q", line)
	}
	host.files["/run/systemd/journal/stdout"] = ""
	if !strings.HasPrefix(Lines(linuxInput(host, &fakeSecrets{has: map[string]bool{"zhipu": true, "gemini": true}}))[1],
		"[2/8] 服务日志落盘：已就绪（journal 可用）") {
		t.Fatal("journal 可用时应判已就绪")
	}
}

func TestEnvcheck_ShellIdentityEmptyOwnerIsMissing(t *testing.T) {
	in := linuxInput(emptyHost(), &fakeSecrets{})
	in.OwnerUserID = ""
	line := Lines(in)[4]
	if !strings.HasPrefix(line, "[5/8] 服务器命令 身份/白名单：缺（库里 accounts.owner_user_id 为空，白名单挡所有消息）") {
		t.Fatalf("owner 为空必须报缺（现网 allowed_users is empty 的根因）：%q", line)
	}
	in.OwnerUserID = "wx-owner"
	in.ShellUser = ""
	if !strings.HasPrefix(Lines(in)[4], "[5/8] 服务器命令 身份/白名单：缺（未指定降权用户（应为 weclaw<账号编号>）") {
		t.Fatalf("缺降权身份必须报缺：%q", Lines(in)[4])
	}
}

func TestEnvcheck_VibeRootEmptyIsMissing(t *testing.T) {
	in := linuxInput(emptyHost(), &fakeSecrets{})
	in.VibeRoot = ""
	line := Lines(in)[5]
	if !strings.Contains(line, "：缺（vibe root 为空（方案 §2.1：为空即缺陷，不静默）") {
		t.Fatalf("vibe root 为空必须显式报缺：%q", line)
	}
	in.VibeRoot = "/home/vibework"
	if !strings.Contains(Lines(in)[5], "：缺（/home/vibework 不存在）") {
		t.Fatalf("目录不存在也要报缺：%q", Lines(in)[5])
	}
}

func TestEnvcheck_EdgeTTSIsGuideOnlyNeverAutoInstalled(t *testing.T) {
	line := Lines(linuxInput(emptyHost(), &fakeSecrets{}))[3]
	if !strings.Contains(line, "：缺（未安装 edge-tts）") || !strings.Contains(line, "向导不代装") {
		t.Fatalf("语音项只提示不代装（方案 §8 边界）：%q", line)
	}
	host := fakeHost{binaries: map[string]string{"edge-tts": "/usr/local/bin/edge-tts"}}
	if Lines(linuxInput(host, &fakeSecrets{}))[3] != "[4/8] 语音 edge-tts：已就绪（/usr/local/bin/edge-tts）" {
		t.Fatalf("已装语音项 = %q", Lines(linuxInput(host, &fakeSecrets{}))[3])
	}
}

func TestEnvcheck_WindowsMarksLinuxOnlyNotApplicable(t *testing.T) {
	in := Input{GOOS: "windows", Host: emptyHost(), AccountID: 1, VibeRoot: "D:\\vibe"}
	lines := Lines(in)
	for _, idx := range []int{0, 1, 2, 4} {
		if !strings.Contains(lines[idx], "：不适用（") {
			t.Fatalf("Windows 上第 %d 项应判不适用：%q", idx+1, lines[idx])
		}
		if strings.Contains(lines[idx], "：缺") {
			t.Fatalf("Windows 上第 %d 项不得报缺（会让一键脚本报假故障）：%q", idx+1, lines[idx])
		}
	}
	if len(lines) != 8 {
		t.Fatalf("行数 = %d, want 8", len(lines))
	}
}

func TestEnvcheck_NoSystemdMarksServiceItemsNotApplicable(t *testing.T) {
	in := linuxInput(emptyHost(), &fakeSecrets{})
	lines := Lines(in)
	if !strings.HasPrefix(lines[0], "[1/8] 服务单元 HOME：不适用（本机没有 systemctl，服务由 weclaw start 直跑）") {
		t.Fatalf("无 systemctl 的 Linux 机器不应报服务缺 HOME：%q", lines[0])
	}
}

func TestEnvcheck_MissingCountOnlyCountsMissing(t *testing.T) {
	// 空 Linux 机器（无 systemctl ⇒ 两个服务项判"不适用"、不计缺）：
	// 缺 = 沙箱 + 语音 + vibe root + 生图 Key + 视频理解 Key = 5。
	in := linuxInput(emptyHost(), &fakeSecrets{})
	in.VibeRoot = ""
	if got := MissingCount(in); got != 5 {
		t.Fatalf("空机器缺项数 = %d, want 5", got)
	}
	host := fakeHost{
		binaries: map[string]string{"systemctl": "/usr/bin/systemctl", "bwrap": "/usr/bin/bwrap", "edge-tts": "/usr/bin/edge-tts"},
		files: map[string]string{
			"/etc/systemd/system/weclaw.service": "[Service]\nEnvironment=HOME=/root\nStandardOutput=append:/x\n",
			"/home/vibework":                     "",
		},
	}
	full := linuxInput(host, &fakeSecrets{has: map[string]bool{"zhipu": true, "gemini": true}})
	if got := MissingCount(full); got != 0 {
		t.Fatalf("齐机器缺项数 = %d, want 0", got)
	}
}
