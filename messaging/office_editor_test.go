package messaging

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/storage"
)

func TestReplaceInParagraphPreservesUnmatchedRuns(t *testing.T) {
	python := ""
	for _, candidate := range []string{"py", "python3", "python"} {
		if path, err := exec.LookPath(candidate); err == nil {
			if output, versionErr := exec.Command(path, "--version").CombinedOutput(); versionErr == nil && strings.Contains(strings.ToLower(string(output)), "python") {
				python = path
				break
			}
		}
	}
	if python == "" {
		t.Skip("python not available")
	}
	script, err := filepath.Abs("office_sidecar.py")
	if err != nil {
		t.Fatal(err)
	}
	code := `
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location("sidecar", sys.argv[1])
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
class Run:
    def __init__(self, text): self.text = text
class Paragraph:
    def __init__(self, runs): self.runs = [Run(text) for text in runs]
    @property
    def text(self): return "".join(run.text for run in self.runs)
p = Paragraph(["亲爱的 ", "张三", " 先生：请查收。"])
assert module.replace_in_paragraph(p, "张三 先生", "李四")
print(json.dumps([run.text for run in p.runs], ensure_ascii=False))
`
	cmd := exec.Command(python, "-c", code, script)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v\n%s", err, output)
	}
	if got := strings.TrimSpace(string(output)); got != `["亲爱的 ", "李四", "：请查收。"]` {
		t.Fatalf("rebuilt runs=%s", got)
	}
}

func TestOfficeEditorAddsAccountRoot(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	editor, err := NewOfficeEditor(config.OfficeConfig{Enabled: true, VenvDir: filepath.Join(first, "venv")}, []string{first})
	if err != nil {
		t.Fatal(err)
	}
	editor.AddRoots(second)
	path := filepath.Join(second, "sample.docx")
	if err := os.WriteFile(path, []byte("doc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, resolved, err := editor.resolvePath(path, true); err != nil || resolved != path {
		t.Fatalf("resolved=%q err=%v", resolved, err)
	}
}

func TestOfficeEditorRealFiles(t *testing.T) {
	if os.Getenv("WECLAW_OFFICE_TEST") != "1" {
		t.Skip("set WECLAW_OFFICE_TEST=1 to run real DOCX/XLSX integration test")
	}
	dir := t.TempDir()
	editor, err := NewOfficeEditor(config.OfficeConfig{Enabled: true, VenvDir: filepath.Join(dir, "venv")}, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := editor.EnsureReady(); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("office_sidecar.py")
	if err != nil {
		t.Fatal(err)
	}
	runPython := func(code string, args ...string) {
		t.Helper()
		cmd := exec.Command(editor.python, append([]string{"-c", code}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("python: %v\n%s", err, output)
		}
	}
	xlsx := filepath.Join(dir, "sample.xlsx")
	docx := filepath.Join(dir, "sample.docx")
	runPython(`import os, sys
from openpyxl import Workbook
from openpyxl.styles import Font
from docx import Document
from docx.shared import Pt
root = sys.argv[1]
wb = Workbook()
ws = wb.active
ws.title = "Data"
ws["A1"] = "项目"
ws["A1"].font = Font(bold=True, color="FF0000")
ws["A2"] = 10
ws["A3"] = 20
ws["B2"] = "=A2*2"
wb.save(os.path.join(root, "sample.xlsx"))
doc = Document()
p = doc.add_paragraph("原始标题")
p.runs[0].bold = True
doc.add_paragraph("待替换内容")
doc.save(os.path.join(root, "sample.docx"))
`, dir)

	if result, err := editor.OfficeInspect(context.Background(), xlsx); err != nil || !strings.Contains(result, `"type": "excel"`) || !strings.Contains(result, `"formulas": 1`) {
		t.Fatalf("Excel inspect = %s, %v", result, err)
	}
	marker, err := editor.OfficeApplyEdits(context.Background(), xlsx, "", []map[string]any{
		{"op": "set_cell", "sheet": "Data", "cell": "A2", "value": 15},
		{"op": "set_formula", "sheet": "Data", "cell": "B3", "formula": "=SUM(A2:A3)"},
		{"op": "page_setup", "sheet": "Data", "orientation": "landscape", "repeat_rows": "1:1", "footer_page": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	xlsxOut := officeArtifactPathForTest(t, marker)
	if _, err := os.Stat(xlsxOut); err != nil {
		t.Fatal(err)
	}
	runPython(`import sys, glob, os
from openpyxl import load_workbook
path = glob.glob(os.path.join(sys.argv[1], "sample_*.xlsx"))[0]
wb = load_workbook(path, data_only=False)
ws = wb["Data"]
assert ws["A1"].font.bold and ws["A1"].font.color.rgb == "00FF0000"
assert ws["A2"].value == 15
assert ws["B2"].value == "=A2*2"
assert ws["B3"].value == "=SUM(A2:A3)"
assert str(ws.page_setup.paperSize) == ws.PAPERSIZE_A4, repr(ws.page_setup.paperSize)
assert ws.page_setup.orientation == "landscape", repr(ws.page_setup.orientation)
assert ws.print_title_rows == "$1:$1", repr(ws.print_title_rows)
assert "Page &P of &N" == ws.oddFooter.center.text, repr(ws.oddFooter.center.text)
`, dir)

	if result, err := editor.OfficeInspect(context.Background(), docx); err != nil || !strings.Contains(result, `"type": "word"`) {
		t.Fatalf("Word inspect = %s, %v", result, err)
	}
	marker, err = editor.OfficeApplyEdits(context.Background(), docx, "相对输出.docx", []map[string]any{
		{"op": "replace_text", "old": "待替换内容", "new": "已完成替换"},
		{"op": "set_paragraph_style", "index": 0, "style": "Title"},
		{"op": "set_font", "index": 0, "name": "Microsoft YaHei", "size": 20, "bold": true},
		{"op": "add_table", "rows": 2, "cols": 2, "data": []any{[]any{"a", "b"}, []any{"c", "d"}}},
		{"op": "page_setup", "a4": true, "margin_cm": 2},
		{"op": "add_page_number"},
	})
	if err != nil {
		t.Fatal(err)
	}
	docxOut := officeArtifactPathForTest(t, marker)
	if _, err := os.Stat(docxOut); err != nil {
		t.Fatal(err)
	}
	runPython(`import sys, glob, os
from docx import Document
from docx.shared import Cm
path = os.path.join(sys.argv[1], "相对输出.docx")
doc = Document(path)
assert doc.paragraphs[0].text == "原始标题"
assert doc.paragraphs[0].style.name == "Title"
assert doc.paragraphs[0].runs[0].bold
assert doc.paragraphs[0].runs[0].font.size.pt == 20
assert any(p.text == "已完成替换" for p in doc.paragraphs)
assert len(doc.tables) == 1 and doc.tables[0].cell(0, 0).text == "a"
assert abs(doc.sections[0].page_width.cm - 21) < 0.01
assert abs(doc.sections[0].page_height.cm - 29.7) < 0.01
assert "PAGE" in doc.sections[0].footer._element.xml
`, dir)

	docm := filepath.Join(dir, "sample.docm")
	runPython(`import sys, os, zipfile
from docx import Document
root = sys.argv[1]
doc = Document(os.path.join(root, "sample.docx"))
doc.sections[0].header.paragraphs[0].text = "原有页眉"
doc.add_paragraph("编号项", style="List Number")
doc.save(os.path.join(root, "sample_base.docx"))
preserved = {
    "customXml/item1.xml": b'<custItem xmlns="urn:weclaw:custom">keep-me</custItem>',
    "customXml/itemProps1.xml": b'<ds:datastoreItem ds:itemID="{GUID}" xmlns:ds="http://schemas.openxmlformats.org/officeDocument/2006/customXml"><ds:schemaRefs/></ds:datastoreItem>',
    "customXml/_rels/item1.xml.rels": b'<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/customXmlProps" Target="itemProps1.xml"/></Relationships>',
    "word/embeddings/oleObject1.bin": b"\x00\x01embedded-workbook\xff",
    "word/activeX/activeX1.xml": b'<ax:ocx ax:classid="{CLSID}" ax:persistence="persistStream" xmlns:ax="http://schemas.microsoft.com/office/2006/activeX"/>',
    "word/activeX/_rels/activeX1.xml.rels": b'<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"/>',
    "word/vbaData.xml": b"<vbaData>original-signature</vbaData>",
    "_xmlsignatures/sig1.xml": b"<Signature>original-package-signature</Signature>",
}
with zipfile.ZipFile(os.path.join(root, "sample_base.docx")) as src, zipfile.ZipFile(os.path.join(root, "sample.docm"), "w") as dst:
    dst.comment = b"original-docm-comment"
    for name in src.namelist():
        data = src.read(name)
        if name == "[Content_Types].xml":
            data = data.replace(b'application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml', b'application/vnd.ms-word.document.macroEnabled.main+xml')
            data = data.replace(b'</Types>', b'<Override PartName="/word/vbaProject.bin" ContentType="application/vnd.ms-office.vbaProject"/><Default Extension="bin" ContentType="application/vnd.openxmlformats-officedocument.oleObject"/><Override PartName="/customXml/item1.xml" ContentType="application/xml"/><Override PartName="/word/activeX/activeX1.xml" ContentType="application/vnd.ms-office.activeX+xml"/></Types>')
        if name == "word/_rels/document.xml.rels":
            data = data.replace(b'</Relationships>', b'<Relationship Id="rIdVba" Type="http://schemas.microsoft.com/office/2006/relationships/vbaProject" Target="vbaProject.bin"/><Relationship Id="rIdCustomXml" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/customXml" Target="../customXml/item1.xml"/><Relationship Id="rIdOle" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/oleObject" Target="embeddings/oleObject1.bin"/><Relationship Id="rIdActiveX" Type="http://schemas.microsoft.com/office/2006/relationships/control" Target="activeX/activeX1.xml"/></Relationships>')
        if name == "word/document.xml":
            data = data.replace(b'<w:body>', b'<w:body><w:customXml w:element="custItem" r:id="rIdCustomXml"/>')
            data = data.replace(b'<w:sectPr', b'<w:p><w:r><w:object><w:OLEObject r:id="rIdOle" ProgID="Excel.Sheet.12"/></w:object></w:r></w:p><w:sectPr', 1)
        dst.writestr(name, data)
    for name, data in preserved.items():
        info = zipfile.ZipInfo(name, date_time=(2024, 1, 2, 3, 4, 6))
        info.compress_type = zipfile.ZIP_DEFLATED
        info.external_attr = 0o600 << 16
        dst.writestr(info, data)
    dst.writestr("word/vbaProject.bin", b"fake-vba-for-preservation-test")
`, dir)
	editor.cfg.AllowDocmWrite = true
	if _, err := editor.OfficeApplyEdits(context.Background(), docm, "", []map[string]any{
		{"op": "replace_text", "old": "待替换内容", "new": "宏文件已修改"},
		{"op": "add_page_number"},
	}); err != nil {
		t.Fatal(err)
	}
	runPython(`import sys, os, glob, zipfile
root = sys.argv[1]
source = os.path.join(root, "sample.docm")
path = glob.glob(os.path.join(root, "sample_*.docm"))[0]
with zipfile.ZipFile(source) as original, zipfile.ZipFile(path) as archive:
    preserved = {
        "customXml/item1.xml", "customXml/itemProps1.xml", "customXml/_rels/item1.xml.rels",
        "word/embeddings/oleObject1.bin", "word/activeX/activeX1.xml", "word/activeX/_rels/activeX1.xml.rels",
        "word/vbaProject.bin", "word/vbaData.xml", "_xmlsignatures/sig1.xml",
        "word/styles.xml", "word/numbering.xml", "word/header1.xml",
    }
    for name in preserved:
        assert archive.read(name) == original.read(name), name
    assert archive.comment == original.comment == b"original-docm-comment"
    info = archive.getinfo("customXml/item1.xml")
    assert info.date_time == (2024, 1, 2, 3, 4, 6)
    assert info.external_attr == original.getinfo("customXml/item1.xml").external_attr
    assert set(archive.namelist()) == set(original.namelist()) | {"word/footer1.xml"}
    document = archive.read("word/document.xml")
    assert b'ProgID="Excel.Sheet.12"' in original.read("word/document.xml"), original.read("word/document.xml").decode()
    assert b'w:element="custItem"' in document, document.decode()
    assert b'ProgID="Excel.Sheet.12"' in document, document.decode()
    rels = archive.read("word/_rels/document.xml.rels")
    for rel_id in (b"rIdCustomXml", b"rIdOle", b"rIdActiveX", b"rIdVba"):
        assert rel_id in rels, rel_id
    assert b"relationships/footer" in rels
    content_types = archive.read("[Content_Types].xml")
    assert b"macroEnabled" in content_types
    assert b"/customXml/item1.xml" in content_types and b"activeX" in content_types
    assert b'Extension="bin"' in content_types and b'PartName="/word/footer1.xml"' in content_types
assert "宏文件已修改".encode("utf-8") in document
`, dir)

	runPython(`import importlib.util, io, sys, zipfile
from types import SimpleNamespace
spec = importlib.util.spec_from_file_location("sidecar", sys.argv[1])
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
module.OFFICE_MAX_UNCOMPRESSED = 8
buffer = io.BytesIO()
with zipfile.ZipFile(buffer, "w") as archive:
    archive.writestr("part.xml", b"123456789")
try:
    module.validate_office_archive(buffer)
except ValueError:
    pass
else:
    raise AssertionError("uncompressed budget was not enforced")
module.OFFICE_MAX_EDIT_CELLS = 5
try:
    module.excel_edit_cell_budget([{"op": "set_style", "range": "A1:B3"}])
except ValueError:
    pass
else:
    raise AssertionError("cell edit budget was not enforced")
module.OFFICE_MAX_WORD_BLOCKS = 2
try:
    module.validate_word_budget(SimpleNamespace(paragraphs=[0, 0, 0], tables=[]))
except ValueError:
    pass
else:
    raise AssertionError("word block budget was not enforced")
`, script)

	if _, err := editor.OfficeApplyEdits(context.Background(), xlsx, xlsx, []map[string]any{{"op": "set_cell", "cell": "A1", "value": "bad"}}); err == nil {
		t.Fatal("overwriting the source must fail")
	}
	if _, err := editor.OfficeInspect(context.Background(), filepath.Join(dir, "..", "escape.xlsx")); err == nil {
		t.Fatal("path outside allowed roots must fail")
	}
}

func TestOfficeQuotaGateRejectsBeforeCreatingFilesOrProcesses(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "sample.docx")
	if err := os.WriteFile(input, []byte("not a real docx"), 0o600); err != nil {
		t.Fatal(err)
	}
	venv := filepath.Join(dir, "venv")
	editor, err := NewOfficeEditor(config.OfficeConfig{Enabled: true, VenvDir: venv, Python: filepath.Join(dir, "missing-python")}, []string{dir})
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
	output := filepath.Join(dir, "output.docx")
	if _, err := editor.OfficeApplyEdits(ctx, input, output, []map[string]any{{"op": "replace_text", "old": "a", "new": "b"}}); err == nil || !strings.Contains(err.Error(), quotaExceededMessage) {
		t.Fatalf("OfficeApplyEdits quota error=%v", err)
	}
	if _, err := editor.OfficeInspect(ctx, input); err == nil || !strings.Contains(err.Error(), quotaExceededMessage) {
		t.Fatalf("OfficeInspect quota error=%v", err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("quota-rejected edit created output: %v", err)
	}
	if _, err := os.Stat(venv); !os.IsNotExist(err) {
		t.Fatalf("quota-rejected edit initialized a subprocess environment: %v", err)
	}
}

func TestHandlerStorageManagerWiresOfficeAndShellQuotaGates(t *testing.T) {
	dir := t.TempDir()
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
	handler := NewHandler(nil, nil)
	handler.SetStorageManager(storageManager)
	defer handler.SetStorageManager(nil)
	ctx := agent.WithQuotaUserID(context.Background(), "account:1/user:owner")

	venv := filepath.Join(dir, "venv")
	editor, err := NewOfficeEditor(config.OfficeConfig{Enabled: true, VenvDir: venv, Python: filepath.Join(dir, "missing-python")}, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "sample.docx")
	if err := os.WriteFile(input, []byte("not a real docx"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := editor.OfficeInspect(ctx, input); err == nil || !strings.Contains(err.Error(), quotaExceededMessage) {
		t.Fatalf("wired Office quota error=%v", err)
	}
	if _, err := os.Stat(venv); !os.IsNotExist(err) {
		t.Fatalf("wired Office gate started environment setup: %v", err)
	}

	marker := filepath.Join(dir, "marker.txt")
	command := `printf created > "` + marker + `"`
	if runtime.GOOS == "windows" {
		command = `echo created > "` + marker + `"`
	}
	if _, err := agent.NewServerShell(0, 0).RunFor(ctx, "conversation", command); err == nil || !strings.Contains(err.Error(), quotaExceededMessage) {
		t.Fatalf("wired shell quota error=%v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("wired shell gate started a command: %v", err)
	}
}

func officeArtifactPathForTest(t *testing.T, marker string) string {
	t.Helper()
	if !strings.HasPrefix(marker, "[[office-file:") || !strings.HasSuffix(marker, "]]") {
		t.Fatalf("invalid artifact marker %q", marker)
	}
	return strings.TrimSuffix(strings.TrimPrefix(marker, "[[office-file:"), "]]")
}
