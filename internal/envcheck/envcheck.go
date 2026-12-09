package envcheck

// Package envcheck 是「机器环境缺了什么」的唯一权威源（整改方案 §3.1／病根 B·C）。
//
// 为什么存在：1.7.1 的失败面是——新用户按一键脚本装完、/setup 配好，生图/生视频/语音/
// 服务器命令/项目全都不可用，而且一声不吭。原因是同一类事实（"这项能力在这台机器上
// 到底能不能用、缺哪一环"）散在 wizard 的 if、启动日志、/诊断 文案、失败回执四处各写一遍，
// 四处会漂移，且没有一处把"缺"说出来。本包把它收成**一张表**：每项能力一行，
// 含 ID／中文名／检测函数／修复动作／可否跳过／是否需 root。
//
// 四个消费方必须读同一张表、各打一行字，不得产生第二套判断或第二套文案：
//  1. `weclaw wizard`（交互修复）—— 本批已接；
//  2. `weclaw wizard --check`（只读，供安装脚本与 CI 用）—— 本批已接；
//  3. 启动摘要（runStart 末尾逐条打印）—— 后续批接，用 Lines()；
//  4. 失败回执（能力为 nil 时给用户的那句话）—— 后续批接，同样只读 Lines() 的文案。
//
// ⚠ 检测侧只读：任何 Detect 实现都不得写文件、不得装包、不得改库。修复动作是
// 注册在表里的**意图**（FixSpec），实现集中在 fixes.go，且只由 `weclaw wizard`
// 的修复段执行（B6）；`--check`、启动摘要、失败回执三条路径都不经过 Apply。

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Status 是检测结论的显式四态。
//
// 为什么不用 bool／不用 nil：真正的坑是把"检测不了"当成"没装"——库没打开时
// 生图项会报"缺 Key"，用户照着去微信填一遍，其实什么都没坏。四态让
// 「未知」与「不适用」在屏幕上看得见，消费方不能拿它们冒充"缺"。
type Status string

const (
	StatusReady         Status = "ready"          // 已就绪
	StatusMissing       Status = "missing"        // 缺，且缺的是缺陷
	StatusUnknown       Status = "unknown"        // 检测不了（库没打开、探针不可用）
	StatusNotApplicable Status = "not_applicable" // 这台机器上压根不该有（如 Windows 无 systemd）
)

// statusText 是唯一的中文字面量来源（四个消费方共用，禁止各自另写文案）。
func (s Status) statusText() string {
	switch s {
	case StatusReady:
		return "已就绪"
	case StatusMissing:
		return "缺"
	case StatusUnknown:
		return "未知"
	case StatusNotApplicable:
		return "不适用"
	default:
		// 未知状态必须显式暴露，不能悄悄显示成"缺"骗用户去重装。
		return "状态未定义(" + string(s) + ")"
	}
}

// Finding 是一项检测的结果。Detail 必须写"读到的事实"，不写建议（建议在 FixSpec）。
type Finding struct {
	Status Status
	Detail string
}

// FixMode 显式表达"这项缺了能不能由向导自己修"。
//
// 为什么不用 Apply==nil 表示"没法自动修"：nil 同时承载"没接"和"故意不接"两种意思，
// 而 B6 要逐个把 FixGuide 升级成 FixAuto——用 nil 就没有编译期/自检抓手。
type FixMode int

const (
	FixNone  FixMode = iota // 不需要修（已就绪时的常态），或此项没有可说动作
	FixAuto                 // 向导能自己修（B6 已接：注册时必须给 Verb＋Apply）
	FixGuide                // 只给指向：例如 Key 必须用户在微信里填，不进 shell 历史
)

// FixSpec 是修复动作的声明。Apply 只在 Mode==FixAuto 时允许非 nil（见 Validate）。
//
// Apply 收 Input 而不是无参：修复必须作用在检测刚读到的那批事实上（单元路径、
// 账号编号、目标平台），否则它会再去读一遍全局，等于给同一件事开第二个取数入口。
// 写盘动作只允许出现在 fixes.go 的这几个 Apply 里，由 wizard 修复段调用。
type FixSpec struct {
	Mode  FixMode
	Verb  string // FixAuto 的屏幕动词：安装／修复／创建…（进 Lines 文案，唯一来源）
	Guide string
	Apply func(Input) error
}

// Item 是能力表的一行。
type Item struct {
	ID        string
	Name      string // 中文名，直接进屏幕
	Detect    func(Input) Finding
	Fix       FixSpec
	Skippable bool // false＝缺了不许跳过（本批全 true，留给 B6 收紧）
	NeedsRoot bool // 修复动作是否需要 root（打印时标出来，免得用户白跑一趟）
}

// SecretProber 是本包对账号库的最小读法依赖（只问"这个服务商有没有存过 Key"）。
//
// ⚠ 传值陷阱：`*store.DB` 为 nil 时**不要**直接赋给本接口——接口值会"非 nil 但底层空指针"，
// 调用即 panic。装配层必须显式判空后再赋（见 cmd/wizard.go 的 wizardCheckInput）。
type SecretProber interface {
	GetAccountSecretFingerprint(accountID int64, providerID string) (string, bool, error)
}

// Host 是文件系统与可执行文件探针。测试注入假实现，生产用 OSHost。
type Host interface {
	LookPath(name string) (string, error)
	Exists(path string) (bool, error)
	ReadFile(path string) ([]byte, error)
}

// OSHost 是生产实现（纯读）。
type OSHost struct{}

func (OSHost) LookPath(name string) (string, error) { return exec.LookPath(name) }

func (OSHost) Exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func (OSHost) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

// Input 是一次检测需要的全部外部事实，由装配层填好后传进来。
//
// 之所以不让检测函数自己去读全局（os.Getenv / config.Load / 打开库）：那会把权威源
// 重新散回各处，且 --check 与启动摘要两条消费路径会读到不同时刻的东西。
type Input struct {
	GOOS    string
	Host    Host
	Secrets SecretProber // nil＝账号库没打开 ⇒ 涉及库的项判 StatusUnknown
	// AccountID 是"以哪个账号为准"的检测对象。多账号下逐账号跑一遍（B6/后续批）。
	AccountID   int64
	OwnerUserID string // accounts.owner_user_id：微信主人（allowed_users 的唯一权威源）
	ShellUser   string // 服务器命令的降权身份（非 Windows 上应为 weclaw<id>）
	VibeRoot    string // 项目工作目录根
	UnitPath    string // systemd 单元路径
}

// DefaultUnitPath 是单元文件的规范位置。仓库里那份模板属 B5（模板合一），
// 本包只读它的安装态，不生成、不改写。
const DefaultUnitPath = "/etc/systemd/system/weclaw.service"

// journalSocketPath 是 systemd 日志真能落盘的判据。现网新机就是因为这里没有、
// 而单元写的是 StandardOutput=journal ⇒ 失败完全不可见（病根 A）。
const journalSocketPath = "/run/systemd/journal/stdout"

// providerZhipu / providerGemini 是库里 account_secrets.provider_id 的字面量。
// 与 internal/provider/catalog.go 的 ID 一致；此处不 import 那个包是为了让本包
// 不依赖目录数据（--check 要在库都打不开时也能跑）。
const (
	providerZhipu  = "zhipu"
	providerGemini = "gemini"
)

// Table 返回能力表（顺序＝屏幕顺序）。
//
// 注册点是唯一的：摘掉下面任一行 register 调用，TestEnvcheck_TableIsTheEightItemContract
// 与 wizard 的八行打印针必红——这就是"表是唯一权威源"的机检形状。
func Table() []Item {
	items := []Item{
		{
			ID: "unit_home", Name: "服务单元 HOME",
			Detect: detectUnitHome,
			// B5 已把模板收口成仓库唯一一份；这里代做＝就地补那行 directive（幂等），
			// 单元完全不存在时不猜——那是还没跑过一键安装，交给模板本身。
			Fix: FixSpec{
				Mode:  FixAuto,
				Verb:  "修复",
				Guide: "往已安装的单元里补 " + UnitHomeDirective,
				Apply: fixUnitHome,
			},
			Skippable: true, NeedsRoot: true,
		},
		{
			ID: "unit_logfile", Name: "服务日志落盘",
			Detect: detectUnitLogFile,
			Fix: FixSpec{
				Mode:  FixAuto,
				Verb:  "改日志落盘",
				Guide: "把单元里的 journal 改成 append:" + ServiceLogPath,
				Apply: fixUnitLogFile,
			},
			Skippable: true, NeedsRoot: true,
		},
		{
			ID: "sandbox_bwrap", Name: "沙箱 bubblewrap",
			Detect: detectSandbox,
			// 安全边界项：缺则项目沙箱不可用，管理员等于裸奔，所以代装。
			Fix: FixSpec{
				Mode:  FixAuto,
				Verb:  "安装",
				Guide: "apt-get install bubblewrap（缺则项目沙箱不可用，管理员等于裸奔）",
				Apply: fixSandbox,
			},
			Skippable: true, NeedsRoot: true,
		},
		{
			ID: "voice_edge_tts", Name: "语音 edge-tts",
			// 只提示不代装：pip 装包容易与机器上既有 Python 环境打架（方案 §8 边界）。
			Detect:    detectEdgeTTS,
			Fix:       FixSpec{Mode: FixGuide, Guide: "pip install edge-tts（向导不代装，避免撞既有环境）"},
			Skippable: true, NeedsRoot: false,
		},
		{
			ID: "shell_identity", Name: "服务器命令 身份/白名单",
			Detect: detectShellIdentity,
			// owner 只能来自微信登录、降权身份随 B4 迁进库里，向导手里没有可信来源可写，
			// 所以本批仍是 FixGuide（写一个猜出来的 owner＝把静默换成静默的错）。
			Fix:       FixSpec{Mode: FixGuide, Guide: "在微信里完成扫码登录并由 /setup 绑定 owner，降权用户在账号库里就绪"},
			Skippable: true, NeedsRoot: true,
		},
		{
			ID: "vibe_root", Name: "项目工作目录 vibe root",
			Detect: detectVibeRoot,
			Fix: FixSpec{
				Mode:  FixAuto,
				Verb:  "创建",
				Guide: "创建账号根目录 " + AccountVibeRoot(0),
				Apply: fixVibeRoot,
			},
			Skippable: true, NeedsRoot: true,
		},
		{
			ID: "image_video_key", Name: "生图/生视频 Key",
			Detect: detectZhipuKey,
			// key 绝不进 shell 历史，也不由向导代填：唯一入口是微信 /setup。
			Fix:       FixSpec{Mode: FixGuide, Guide: "在微信里发 /setup 填智谱 Key"},
			Skippable: true, NeedsRoot: false,
		},
		{
			ID: "video_understanding_key", Name: "视频理解 Key",
			Detect:    detectGeminiKey,
			Fix:       FixSpec{Mode: FixGuide, Guide: "在微信里发 /setup 填 Gemini Key"},
			Skippable: true, NeedsRoot: false,
		},
	}
	if err := Validate(items); err != nil {
		// 注册表写坏属编程错误，必须当场炸，不能带着坏表去给用户打"已就绪"。
		panic(err)
	}
	return items
}

// Validate 是表的构造期自检（导出的原因：测试要能直接断言坏注册会被拒）。
func Validate(items []Item) error {
	if len(items) == 0 {
		return fmt.Errorf("envcheck: 能力表为空")
	}
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		if it.ID == "" {
			return fmt.Errorf("envcheck: 存在没有 ID 的条目")
		}
		if seen[it.ID] {
			return fmt.Errorf("envcheck: 条目 ID 重复：%s", it.ID)
		}
		seen[it.ID] = true
		if it.Name == "" {
			return fmt.Errorf("envcheck: %s 缺中文名", it.ID)
		}
		if it.Detect == nil {
			return fmt.Errorf("envcheck: %s 没接检测函数（摘掉注册的典型形状）", it.ID)
		}
		switch it.Fix.Mode {
		case FixAuto:
			if it.Fix.Apply == nil {
				return fmt.Errorf("envcheck: %s 标了 FixAuto 却没有 Apply 动作", it.ID)
			}
			// 没有动词就拼不出「1 安装／1 修复」，屏幕上会出现一个没有动作的编号。
			if strings.TrimSpace(it.Fix.Verb) == "" {
				return fmt.Errorf("envcheck: %s 标了 FixAuto 却没有屏幕动词", it.ID)
			}
		case FixGuide:
			if strings.TrimSpace(it.Fix.Guide) == "" {
				return fmt.Errorf("envcheck: %s 标了 FixGuide 却没有指向文案", it.ID)
			}
		case FixNone:
			// 显式"无需处理"，不允许同时带 Apply（否则到底谁执行说不清）。
			if it.Fix.Apply != nil {
				return fmt.Errorf("envcheck: %s FixNone 不应带 Apply", it.ID)
			}
		default:
			return fmt.Errorf("envcheck: %s 的 Fix.Mode 未定义（%d）", it.ID, int(it.Fix.Mode))
		}
	}
	return nil
}

// Row 是一项能力在本台机器上的完整判定：检测结论＋要打印的那一行＋修复意图。
//
// 为什么要把它结构暴露出来：wizard 的修复段要知道"这项要不要问用户"，而它不许
// 自己再判一遍状态；Lines() 就是 Rows() 的 Text 序列，两拨消费方读同一份拼装。
type Row struct {
	Index   int // 屏幕序号（1 起）
	Total   int // 表长
	Item    Item
	Finding Finding
	Text    string
	// Actionable＝修复段该问用户的一项：只有"缺/未知"为真；已就绪与不适用不问、不执行。
	Actionable bool
}

// Rows 返回整张表的判定（顺序＝屏幕顺序）。
func Rows(in Input) []Row {
	items := Table()
	rows := make([]Row, 0, len(items))
	for i, it := range items {
		f := it.Detect(in)
		text := fmt.Sprintf("[%d/%d] %s：%s", i+1, len(items), it.Name, f.Status.statusText())
		if f.Detail != "" {
			text += "（" + f.Detail + "）"
		}
		// 已就绪/不适用不催用户动手；只有"缺"和"未知"才带动作段。
		actionable := f.Status == StatusMissing || f.Status == StatusUnknown
		if actionable {
			switch it.Fix.Mode {
			case FixAuto:
				text += " → 1 " + it.Fix.Verb
				if it.NeedsRoot {
					text += "（需 root）"
				}
				if strings.TrimSpace(it.Fix.Guide) != "" {
					text += "：" + it.Fix.Guide
				}
			case FixGuide:
				text += " → " + it.Fix.Guide
			case FixNone:
				text += " → 无需处理"
			}
			if it.Skippable {
				text += "  2 跳过"
			} else {
				text += "  不可跳过"
			}
		}
		rows = append(rows, Row{
			Index: i + 1, Total: len(items), Item: it, Finding: f,
			Text: text, Actionable: actionable,
		})
	}
	return rows
}

// Lines 把整张表打成人话（每行一项，带序号）。状态与文案只在这里拼一次。
func Lines(in Input) []string {
	rows := Rows(in)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Text)
	}
	return out
}

// 修复段的逐字回执（唯一文案来源）：wizard 与后续消费方都从这里取，不各自造句子。
const (
	OutcomeInstalledSkip = "已安装，跳过"
	OutcomeSkipped       = "已跳过"
	OutcomeNeedRoot      = "需要 root 权限，本项未执行（用 sudo 重跑本向导）"
	OutcomeGuideOnly     = "向导不代做，请按上面的指引完成"
	OutcomeDone          = "已处理"
	OutcomeFailedPrefix  = "处理失败："
)

// MissingCount 数"缺"的项数（--check 的退出码与启动摘要用同一个数，不各算一遍）。
func MissingCount(in Input) int {
	n := 0
	for _, it := range Table() {
		if it.Detect(in).Status == StatusMissing {
			n++
		}
	}
	return n
}

// --- 检测函数（全部只读）---

func notApplicable(detail string) Finding {
	return Finding{Status: StatusNotApplicable, Detail: detail}
}

// systemdItems 在两个 systemd 项里共用：非 Linux／无 systemctl 一律"不适用"。
func systemdGate(in Input) (Finding, bool) {
	if in.GOOS != "linux" {
		return notApplicable("非 Linux 机器没有 systemd 单元"), false
	}
	if _, err := in.Host.LookPath("systemctl"); err != nil {
		return notApplicable("本机没有 systemctl，服务由 weclaw start 直跑"), false
	}
	return Finding{}, true
}

func detectUnitHome(in Input) Finding {
	if f, ok := systemdGate(in); !ok {
		return f
	}
	path := in.UnitPath
	if path == "" {
		path = DefaultUnitPath
	}
	exists, err := in.Host.Exists(path)
	if err != nil {
		return Finding{Status: StatusUnknown, Detail: "读不到服务单元：" + err.Error()}
	}
	if !exists {
		return Finding{Status: StatusMissing, Detail: "未安装 " + filepath.Base(path)}
	}
	data, err := in.Host.ReadFile(path)
	if err != nil {
		return Finding{Status: StatusUnknown, Detail: "服务单元不可读：" + err.Error()}
	}
	// HOME 缺失时程序按 $HOME/.weclaw 找不到凭据，服务永远起不来（1.7.1 实测）。
	if strings.Contains(string(data), "Environment=HOME=") {
		return Finding{Status: StatusReady, Detail: path}
	}
	return Finding{Status: StatusMissing, Detail: "单元缺 Environment=HOME，服务读不到凭据"}
}

func detectUnitLogFile(in Input) Finding {
	if f, ok := systemdGate(in); !ok {
		return f
	}
	path := in.UnitPath
	if path == "" {
		path = DefaultUnitPath
	}
	data, err := in.Host.ReadFile(path)
	if err != nil {
		return Finding{Status: StatusUnknown, Detail: "服务单元不可读，判不了日志去向"}
	}
	if strings.Contains(string(data), "StandardOutput=append:") {
		return Finding{Status: StatusReady, Detail: "日志直接落 append 文件"}
	}
	journal, jerr := in.Host.Exists(journalSocketPath)
	if jerr != nil {
		return Finding{Status: StatusUnknown, Detail: "journal 可用性读不到：" + jerr.Error()}
	}
	if journal {
		return Finding{Status: StatusReady, Detail: "journal 可用"}
	}
	return Finding{Status: StatusMissing, Detail: "journal 不可用且未配 append 文件，失败会完全看不见"}
}

func detectSandbox(in Input) Finding {
	if in.GOOS != "linux" {
		return notApplicable("沙箱只在 Linux 上生效")
	}
	path, err := in.Host.LookPath("bwrap")
	if err != nil {
		return Finding{Status: StatusMissing, Detail: "未安装 bwrap"}
	}
	return Finding{Status: StatusReady, Detail: path}
}

func detectEdgeTTS(in Input) Finding {
	path, err := in.Host.LookPath("edge-tts")
	if err != nil {
		return Finding{Status: StatusMissing, Detail: "未安装 edge-tts"}
	}
	return Finding{Status: StatusReady, Detail: path}
}

func detectShellIdentity(in Input) Finding {
	if in.GOOS == "windows" {
		// Windows 侧 server_shell 明确不支持降权（createHTTPAgent 那条 NOT enabled 分支）。
		return notApplicable("Windows 暂不支持安全降权，服务器命令只在 Linux 开")
	}
	if in.Secrets == nil && in.OwnerUserID == "" {
		// 库没打开时不能断言"没绑 owner"——那会把只读检测变成误报。
		return Finding{Status: StatusUnknown, Detail: "账号库未打开，读不到 owner 与降权身份"}
	}
	if strings.TrimSpace(in.OwnerUserID) == "" {
		return Finding{Status: StatusMissing, Detail: "库里 accounts.owner_user_id 为空，白名单挡所有消息"}
	}
	if strings.TrimSpace(in.ShellUser) == "" {
		return Finding{Status: StatusMissing, Detail: "未指定降权用户（应为 weclaw<账号编号>）"}
	}
	return Finding{Status: StatusReady, Detail: "owner 已绑定，降权身份 " + in.ShellUser}
}

func detectVibeRoot(in Input) Finding {
	root := strings.TrimSpace(in.VibeRoot)
	if root == "" {
		return Finding{Status: StatusMissing, Detail: "vibe root 为空（方案 §2.1：为空即缺陷，不静默）"}
	}
	exists, err := in.Host.Exists(root)
	if err != nil {
		return Finding{Status: StatusUnknown, Detail: "读不到 " + root + "：" + err.Error()}
	}
	if !exists {
		return Finding{Status: StatusMissing, Detail: root + " 不存在"}
	}
	return Finding{Status: StatusReady, Detail: root}
}

func detectZhipuKey(in Input) Finding { return detectProviderKey(in, providerZhipu, "智谱") }

func detectGeminiKey(in Input) Finding { return detectProviderKey(in, providerGemini, "Gemini") }

// detectProviderKey 只问"库里有没有这个服务商的 Key 行"，不解密：
// --check 必须能在主密钥缺失/库只读的情况下给出结论，解密失败会把它变成假"缺 Key"。
func detectProviderKey(in Input, providerID, label string) Finding {
	if in.Secrets == nil {
		return Finding{Status: StatusUnknown, Detail: "账号库未打开，读不到 " + label + " Key"}
	}
	_, has, err := in.Secrets.GetAccountSecretFingerprint(in.AccountID, providerID)
	if err != nil {
		return Finding{Status: StatusUnknown, Detail: "读账号库失败：" + err.Error()}
	}
	if !has {
		return Finding{Status: StatusMissing, Detail: "账号 " + fmt.Sprint(in.AccountID) + " 的库里没有 " + label + " Key"}
	}
	return Finding{Status: StatusReady, Detail: "库里已有 " + label + " Key"}
}
