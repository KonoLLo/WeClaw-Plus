package messaging

// B9（P1-65 办公新建能力）在 messaging 层的针：
//   · 新建产出的落点：只认账号根下的 files，模型给的路径不允许带目录；
//   · kind／列数／行数／空行数／段落数的上限在建文件与起进程之前就拒掉；
//   · 额度满时在建文件与起进程之前拒（与 OfficeApplyEdits 同口径）；
//   · 产出经 finalizeAgentReply 登记为 artifacts（source=office）并追加到回复尾部，
//     也就是和 /发我 同一条出站通道能被 extractLocalAttachmentPaths 捞到的那条。
// 真跑侧车（建出可被 openpyxl／python-docx 打开的文件）按既有约定受
// WECLAW_OFFICE_TEST=1 门控，本机备好 venv 时用 WECLAW_OFFICE_VENV 指过去。

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/storage"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

// B9 ①：文件名消毒——模型写什么都不能逃出 createDir 选定的落点。
func TestB9OfficeCreateFilenameNeverEscapes(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"记账表.xlsx", "记账表.xlsx"},
		{"../../etc/passwd", "passwd.xlsx"},
		{`C:\Users\x\报表.xls`, "报表.xlsx"},
		{"报表:一季度?.xlsx", "报表一季度.xlsx"},
		{"/", "see-below"},
		{"..", "see-below"},
		{"   ", "see-below"},
		{strings.Repeat("表", 200), "see-below"},
	}
	for _, item := range cases {
		if item.want == "see-below" {
			continue
		}
		if got := officeCreateFilename(item.raw, ".xlsx"); got != item.want {
			t.Errorf("officeCreateFilename(%q) = %q, want %q", item.raw, got, item.want)
		}
	}
	for _, raw := range []string{"/", "..", "   ", strings.Repeat("表", 200)} {
		got := officeCreateFilename(raw, ".docx")
		if !strings.HasSuffix(got, ".docx") {
			t.Errorf("默认名 %q 没带 .docx", got)
		}
		if strings.ContainsAny(got, `/\`) || filepath.Base(got) != got {
			t.Errorf("默认名 %q 仍含目录成分", got)
		}
		if len([]rune(strings.TrimSuffix(got, ".docx"))) > officeCreateMaxNameRunes {
			t.Errorf("默认名 %q 超出 %d 字上限", got, officeCreateMaxNameRunes)
		}
	}
}

// B9 ②：非法 kind 与超限参数必须在建文件／起进程之前拒掉。
func TestB9OfficeCreateRejectsBadKindAndLimitsBeforeSidecar(t *testing.T) {
	dir := t.TempDir()
	editor, err := NewOfficeEditor(config.OfficeConfig{
		Enabled: true, VenvDir: filepath.Join(dir, "venv"), Python: filepath.Join(dir, "missing-python"),
	}, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := editor.OfficeCreate(ctx, agent.OfficeCreateSpec{Kind: "pptx", Filename: "幻灯片"}); err == nil ||
		!strings.Contains(err.Error(), "只能新建 Excel(xlsx) 或 Word(docx)") {
		t.Fatalf("非法 kind 的错误 = %v", err)
	}
	oversizeHeaders := make([]string, officeCreateMaxColumns+1)
	if _, err := editor.OfficeCreate(ctx, agent.OfficeCreateSpec{Kind: "xlsx", Headers: oversizeHeaders}); err == nil ||
		!strings.Contains(err.Error(), "表头最多") {
		t.Fatalf("超限表头的错误 = %v", err)
	}
	oversizeRows := make([][]any, officeCreateMaxRows+1)
	if _, err := editor.OfficeCreate(ctx, agent.OfficeCreateSpec{Kind: "xlsx", Rows: oversizeRows}); err == nil ||
		!strings.Contains(err.Error(), "数据行最多") {
		t.Fatalf("超限数据行的错误 = %v", err)
	}
	wideRow := make([]any, officeCreateMaxColumns+1)
	if _, err := editor.OfficeCreate(ctx, agent.OfficeCreateSpec{Kind: "xlsx", Rows: [][]any{wideRow}}); err == nil ||
		!strings.Contains(err.Error(), "单行最多") {
		t.Fatalf("超限列宽的错误 = %v", err)
	}
	manyParagraphs := make([]string, officeCreateMaxParagraphs+1)
	if _, err := editor.OfficeCreate(ctx, agent.OfficeCreateSpec{Kind: "docx", Paragraphs: manyParagraphs}); err == nil ||
		!strings.Contains(err.Error(), "正文最多") {
		t.Fatalf("超限段落的错误 = %v", err)
	}
	if _, err := editor.OfficeCreate(ctx, agent.OfficeCreateSpec{Kind: "xlsx", BlankRows: officeCreateMaxBlankRows + 1}); err == nil ||
		!strings.Contains(err.Error(), "空行最多") {
		t.Fatalf("超限空行的错误 = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "venv")); !os.IsNotExist(err) {
		t.Fatal("参数被拒后仍初始化了侧车环境")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("参数被拒后目录里留下了东西：%v err=%v", entries, err)
	}
}

// B9 ③：额度闸在前——额度满时不建文件、不起进程（与 OfficeApplyEdits 同一口径）。
func TestB9OfficeCreateQuotaGateRejectsBeforeFilesOrProcesses(t *testing.T) {
	dir := t.TempDir()
	venv := filepath.Join(dir, "venv")
	editor, err := NewOfficeEditor(config.OfficeConfig{
		Enabled: true, VenvDir: venv, Python: filepath.Join(dir, "missing-python"),
	}, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	storageManager := &storage.Manager{
		RootParent: filepath.Join(dir, "root"), HomeParent: filepath.Join(dir, "home"),
		ReserveBytes: 1, QuotaSource: artifactTestQuotaSource{},
	}
	if err := os.MkdirAll(storageManager.AccountRoot(1), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storageManager.AccountRoot(1), "used"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	editor.SetStorageManager(storageManager)
	ctx := agent.WithQuotaUserID(context.Background(), "account:1/user:owner")

	// 排序探针：先占一个同名文件。同名检查在额度闸之后，所以额度满时**必须先报额度**；
	// 摘掉 OfficeCreate 前置的 checkQuota，这里就会报"同名文件已存在"＝针红。
	// （dispatch 内部还有一道 checkQuota，兜的是起进程/写盘之前，兜不住建文件之前的顺序。）
	sentinel := filepath.Join(dir, "记账表.xlsx")
	if err := os.WriteFile(sentinel, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := editor.OfficeCreate(ctx, agent.OfficeCreateSpec{Kind: "xlsx", Filename: "记账表.xlsx"}); err == nil ||
		!strings.Contains(err.Error(), quotaExceededMessage) {
		t.Fatalf("OfficeCreate 额度错误 = %v", err)
	}
	if raw, err := os.ReadFile(sentinel); err != nil || string(raw) != "sentinel" {
		t.Fatalf("额度被拒仍改动了已有文件：err=%v", err)
	}
	if _, err := os.Stat(venv); !os.IsNotExist(err) {
		t.Fatalf("额度被拒仍初始化了侧车环境：%v", err)
	}
}

type b9OfficeArtifactAgent struct {
	identityAgentStub
	paths []string
	reply string
}

func (a *b9OfficeArtifactAgent) Chat(context.Context, string, string) (string, error) {
	return a.reply, nil
}

func (a *b9OfficeArtifactAgent) Info() agent.AgentInfo {
	return agent.AgentInfo{Name: "fake", Type: "http"}
}

func (a *b9OfficeArtifactAgent) TakeOfficeArtifacts(string) []string {
	return a.paths
}

// B9 ④：新建产出必须登记进 artifacts（source=office），并且以绝对路径出现在回复尾部
// ——即 /发我 那条出站通道上 extractLocalAttachmentPaths 能捞到的形状。
// 摘掉 finalizeAgentReply 里的 officePaths 登记 ⇒ 本针红。
func TestB9CreatedOfficeFileRegistersArtifactForOutbound(t *testing.T) {
	h, db := newScreenDefectHandler(t)
	manager := NewArtifactManager(db)
	h.SetArtifactManager(manager)
	userID := h.dataUser("user")
	accountID, _, err := store.ParseScopedUserID(userID)
	if err != nil {
		t.Fatalf("解析 userID: %v", err)
	}
	dir := t.TempDir()
	manager.AddRootsForAccount(accountID, dir)
	created := filepath.Join(dir, "12月记账表.xlsx")
	if err := os.WriteFile(created, []byte("PK\x03\x04fake-xlsx"), 0o600); err != nil {
		t.Fatal(err)
	}

	ag := &b9OfficeArtifactAgent{paths: []string{created}, reply: "记账表做好了，发你。"}
	reply, paths, _ := h.finalizeAgentReply(ag, userID, ag.reply, false, time.Time{})

	if len(paths) != 1 || paths[0] != created {
		t.Fatalf("回传的产出路径 = %v, want 恰 1 条 %q", paths, created)
	}
	if !strings.Contains(reply, created) {
		t.Fatalf("回复尾部没带上绝对路径，出站附件通道捞不到：%q", reply)
	}
	if markers := extractLocalAttachmentPaths(reply); len(markers) != 1 || markers[0] != created {
		t.Fatalf("extractLocalAttachmentPaths = %v, want 恰 1 条 %q（reply=%q）", markers, created, reply)
	}
	artifacts, err := manager.List(userID, 20)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("artifacts 登记 %d 行，want 恰 1 行：%+v", len(artifacts), artifacts)
	}
	if artifacts[0].Source != "office" || artifacts[0].Name != "12月记账表.xlsx" {
		t.Fatalf("登记的行不像新建产出：%+v", artifacts[0])
	}
}

// B9 ⑤：真跑侧车——建出来的 xlsx/docx 必须是 openpyxl／python-docx 真能打开的文件，
// 表头加粗冻结、数据行、带边框空行、docx 标题＋正文＋表格都得落地。
func TestB9OfficeCreateRealFiles(t *testing.T) {
	if os.Getenv("WECLAW_OFFICE_TEST") != "1" {
		t.Skip("set WECLAW_OFFICE_TEST=1 to run real office create test")
	}
	dir := t.TempDir()
	venv := os.Getenv("WECLAW_OFFICE_VENV")
	if venv == "" {
		venv = filepath.Join(dir, "venv")
	}
	editor, err := NewOfficeEditor(config.OfficeConfig{Enabled: true, VenvDir: venv}, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := editor.EnsureReady(); err != nil {
		t.Fatal(err)
	}
	runPython := func(code string, args ...string) {
		t.Helper()
		cmd := exec.Command(editor.python, append([]string{"-c", code}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("python: %v\n%s", err, output)
		}
	}

	marker, err := editor.OfficeCreate(context.Background(), agent.OfficeCreateSpec{
		Kind:     "xlsx",
		Filename: "12月记账表",
		Title:    "12月记账",
		Headers:  []string{"日期", "项目", "金额"},
		Rows:     [][]any{{"2026-12-09", "地铁", 12.0}, {"2026-12-09", "午饭", 23.5}},
	})
	if err != nil {
		t.Fatal(err)
	}
	xlsx := officeArtifactPathForTest(t, marker)
	if _, err := os.Stat(xlsx); err != nil {
		t.Fatalf("新建的 xlsx 不存在：%v", err)
	}
	runPython(`import sys
from openpyxl import load_workbook
wb = load_workbook(sys.argv[1])
ws = wb.active
assert ws.title == "12月记账", ws.title
assert [c.value for c in ws[1]] == ["日期", "项目", "金额"]
assert all(c.font.bold for c in ws[1])
assert ws["A2"].value == "2026-12-09" and ws["C2"].value == 12, [c.value for c in ws[2]]
assert ws["C3"].value == 23.5, ws["C3"].value
assert ws.freeze_panes == "A2", ws.freeze_panes
`, xlsx)

	marker, err = editor.OfficeCreate(context.Background(), agent.OfficeCreateSpec{
		Kind:       "docx",
		Filename:   "周报.docx",
		Title:      "本周小结",
		Paragraphs: []string{"完成 B7 静默失败整改。", "完成 B9 新建能力。"},
		Headers:    []string{"事项", "状态"},
		Rows:       [][]any{{"B8 兜底文案", "已修"}},
		BlankRows:  3,
	})
	if err != nil {
		t.Fatal(err)
	}
	docx := officeArtifactPathForTest(t, marker)
	if _, err := os.Stat(docx); err != nil {
		t.Fatalf("新建的 docx 不存在：%v", err)
	}
	runPython(`import sys
from docx import Document
doc = Document(sys.argv[1])
assert doc.paragraphs[0].text == "本周小结", doc.paragraphs[0].text
assert doc.paragraphs[0].style.name == "Heading 1", doc.paragraphs[0].style.name
assert any(p.text == "完成 B7 静默失败整改。" for p in doc.paragraphs)
assert len(doc.tables) == 1
table = doc.tables[0]
assert [c.text for c in table.rows[0].cells] == ["事项", "状态"]
assert table.rows[1].cells[0].text == "B8 兜底文案"
assert len(table.rows) == 5, len(table.rows)
assert table.cell(0, 0).paragraphs[0].runs[0].bold
`, docx)

	if _, err := editor.OfficeCreate(context.Background(), agent.OfficeCreateSpec{Kind: "xlsx", Filename: "12月记账表.xlsx"}); err == nil ||
		!strings.Contains(err.Error(), "同名文件已存在") {
		t.Fatalf("重名新建的错误 = %v", err)
	}
}
