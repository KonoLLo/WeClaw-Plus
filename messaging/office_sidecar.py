#!/usr/bin/env python3
import base64
import json
import io
import os
import sys
from copy import copy

sys.stdin.reconfigure(encoding="utf-8")
sys.stdout.reconfigure(encoding="utf-8")
sys.stderr.reconfigure(encoding="utf-8")

OFFICE_MAX_UNCOMPRESSED = 128 << 20
OFFICE_MAX_COMPRESSION_RATIO = 300
OFFICE_MAX_ENTRIES = 10000
OFFICE_MAX_EXCEL_CELLS = 2_000_000
OFFICE_MAX_EDIT_CELLS = 500_000
OFFICE_MAX_WORD_BLOCKS = 200_000
OFFICE_MAX_REQUEST_BYTES = 96 << 20


def validate_office_archive(source):
    import zipfile

    source.seek(0)
    with zipfile.ZipFile(source) as archive:
        infos = archive.infolist()
        if len(infos) > OFFICE_MAX_ENTRIES:
            raise ValueError("Office 压缩包条目过多")
        total = 0
        for item in infos:
            if item.flag_bits & 1:
                raise ValueError("不支持加密的 Office 压缩包")
            total += item.file_size
            if total > OFFICE_MAX_UNCOMPRESSED:
                raise ValueError("Office 文件解压后超过 128MB")
            if item.compress_size and item.file_size / item.compress_size > OFFICE_MAX_COMPRESSION_RATIO:
                raise ValueError("Office 文件压缩比异常")
    source.seek(0)


def validate_workbook_budget(wb):
    if len(wb.worksheets) > 200:
        raise ValueError("Excel 工作表过多")
    cells = sum(max(0, ws.max_row) * max(0, ws.max_column) for ws in wb.worksheets)
    if cells > OFFICE_MAX_EXCEL_CELLS:
        raise ValueError("Excel 单元格总数超过 200 万")


def validate_word_budget(doc):
    if len(doc.paragraphs) + len(doc.tables) > OFFICE_MAX_WORD_BLOCKS:
        raise ValueError("Word 段落或表格过多")


def fail(message):
    print(json.dumps({"ok": False, "error": str(message)}, ensure_ascii=False))
    raise SystemExit(0)


def load_json():
    try:
        return json.load(sys.stdin)
    except Exception as exc:
        fail(f"invalid request: {exc}")


def excel_inspect(source, keep_vba):
    from openpyxl import load_workbook
    wb = load_workbook(source, data_only=False, keep_vba=keep_vba)
    validate_workbook_budget(wb)
    sheets = []
    for ws in wb.worksheets:
        formulas = 0
        for row in ws.iter_rows(max_row=min(ws.max_row, 5000), max_col=min(ws.max_column, 256)):
            for cell in row:
                if isinstance(cell.value, str) and cell.value.startswith("="):
                    formulas += 1
        sheets.append({
            "name": ws.title,
            "rows": ws.max_row,
            "columns": ws.max_column,
            "merged": [str(item) for item in ws.merged_cells.ranges][:50],
            "formulas": formulas,
            "print_area": str(ws.print_area or ""),
            "orientation": ws.page_setup.orientation,
            "paper_size": ws.page_setup.paperSize,
        })
    return {"type": "excel", "sheets": sheets}


def word_inspect(source):
    from docx import Document
    doc = Document(source)
    validate_word_budget(doc)
    return {
        "type": "word",
        "paragraphs": len(doc.paragraphs),
        "tables": len(doc.tables),
        "sections": len(doc.sections),
        "styles": sorted({p.style.name for p in doc.paragraphs if p.style is not None})[:50],
    }


def set_excel_page(ws, cfg):
    from openpyxl.worksheet.page import PageMargins
    ws.page_setup.paperSize = ws.PAPERSIZE_A4
    ws.page_setup.orientation = cfg.get("orientation", "portrait")
    ws.page_setup.fitToWidth = int(cfg.get("fit_width", 1))
    ws.page_setup.fitToHeight = int(cfg.get("fit_height", 0))
    ws.sheet_properties.pageSetUpPr.fitToPage = True
    if cfg.get("print_area"):
        ws.print_area = cfg["print_area"]
    if cfg.get("repeat_rows"):
        ws.print_title_rows = cfg["repeat_rows"]
    margin = float(cfg.get("margin_cm", 1.0))
    ws.page_margins = PageMargins(left=margin / 2.54, right=margin / 2.54, top=margin / 2.54, bottom=margin / 2.54, header=0.5, footer=0.5)
    ws.print_options.horizontalCentered = bool(cfg.get("center_horizontal", False))
    if cfg.get("footer_page"):
        ws.oddFooter.center.text = "Page &P of &N"


def excel_edit_cell_budget(edits):
    from openpyxl.utils.cell import range_boundaries

    total = 0
    for edit in edits:
        op = edit.get("op")
        count = 1
        if op in {"set_style", "conditional_fill", "merge_cells"}:
            min_col, min_row, max_col, max_row = range_boundaries(edit["range"])
            count = (max_col - min_col + 1) * (max_row - min_row + 1)
        elif op in {"insert_row", "delete_row"}:
            count = int(edit.get("count", 1))
        if count <= 0 or count > OFFICE_MAX_EDIT_CELLS:
            raise ValueError("单次 Excel 操作范围过大")
        total += count
        if total > OFFICE_MAX_EDIT_CELLS:
            raise ValueError("Excel 编辑涉及的单元格总数超过 50 万")


def apply_excel(wb, edits):
    excel_edit_cell_budget(edits)
    from openpyxl.styles import Font, PatternFill, Alignment, Border, Side
    for edit in edits:
        op = edit.get("op")
        sheet = edit.get("sheet")
        ws = wb[sheet] if sheet else wb.active
        if op == "set_cell":
            ws[edit["cell"]] = edit.get("value")
        elif op == "set_formula":
            ws[edit["cell"]] = edit["formula"]
        elif op == "insert_row":
            ws.insert_rows(int(edit["row"]), int(edit.get("count", 1)))
        elif op == "delete_row":
            ws.delete_rows(int(edit["row"]), int(edit.get("count", 1)))
        elif op == "set_column_width":
            ws.column_dimensions[edit["column"]].width = float(edit["width"])
        elif op == "set_row_height":
            ws.row_dimensions[int(edit["row"])].height = float(edit["height"])
        elif op == "merge_cells":
            ws.merge_cells(edit["range"])
        elif op == "page_setup":
            set_excel_page(ws, edit)
        elif op == "set_style":
            style = edit.get("style", {})
            for row in ws[edit["range"]]:
                for cell in row:
                    if "fill" in style:
                        cell.fill = PatternFill("solid", fgColor=style["fill"].lstrip("#"))
                    if "font_color" in style:
                        cell.font = copy(cell.font)
                        cell.font = Font(name=cell.font.name or "Arial", size=cell.font.sz or 11, bold=style.get("bold", cell.font.bold), color=style["font_color"].lstrip("#"))
                    if "bold" in style:
                        cell.font = copy(cell.font)
                        cell.font = Font(name=cell.font.name or "Arial", size=cell.font.sz or 11, bold=style["bold"], color=cell.font.color)
                    cell.alignment = Alignment(horizontal=style.get("align", cell.alignment.horizontal), vertical="center", wrap_text=style.get("wrap", True))
        elif op == "conditional_fill":
            fill = PatternFill("solid", fgColor=edit.get("fill", "FF0000").lstrip("#"))
            for row in ws[edit["range"]]:
                for cell in row:
                    if isinstance(cell.value, (int, float)) and cell.value > float(edit["greater_than"]):
                        cell.fill = fill
        else:
            raise ValueError(f"unsupported excel op: {op}")
    return len(edits)


def replace_in_paragraph(paragraph, old, new):
    if not old or old not in paragraph.text:
        return False
    if len(paragraph.runs) <= 1:
        paragraph.runs[0].text = paragraph.runs[0].text.replace(old, new)
        return True
    full = paragraph.text
    matches = []
    start = 0
    while True:
        index = full.find(old, start)
        if index < 0:
            break
        matches.append((index, index + len(old)))
        start = index + len(old)
    rebuilt = [""] * len(paragraph.runs)
    offset = 0
    for run_index, run in enumerate(paragraph.runs):
        run_end = offset + len(run.text)
        cursor = offset
        for match_start, match_end in matches:
            if match_end <= offset or match_start >= run_end:
                continue
            if match_start > cursor:
                rebuilt[run_index] += full[cursor:min(match_start, run_end)]
            if offset <= match_start < run_end:
                rebuilt[run_index] += new
            cursor = max(cursor, min(match_end, run_end))
        if cursor < run_end:
            rebuilt[run_index] += full[cursor:run_end]
        offset = run_end
    for run, text in zip(paragraph.runs, rebuilt):
        run.text = text
    return True


def set_word_page(section, cfg):
    section.page_width = section.page_height = None
    if cfg.get("a4", True):
        from docx.shared import Cm
        section.page_width = Cm(21.0)
        section.page_height = Cm(29.7)
    if cfg.get("landscape"):
        section.page_width, section.page_height = section.page_height, section.page_width
    margin = float(cfg.get("margin_cm", 2.0))
    from docx.shared import Cm
    section.top_margin = Cm(margin)
    section.bottom_margin = Cm(margin)
    section.left_margin = Cm(margin)
    section.right_margin = Cm(margin)


def apply_word(doc, edits):
    from docx.shared import Pt
    for edit in edits:
        op = edit.get("op")
        if op == "replace_text":
            old, new = edit["old"], edit.get("new", "")
            for paragraph in doc.paragraphs:
                replace_in_paragraph(paragraph, old, new)
            for table in doc.tables:
                for row in table.rows:
                    for cell in row.cells:
                        for paragraph in cell.paragraphs:
                            replace_in_paragraph(paragraph, old, new)
        elif op == "insert_paragraph":
            index = int(edit.get("after", len(doc.paragraphs) - 1))
            paragraph = doc.add_paragraph(edit.get("text", ""))
            if index >= 0:
                doc.paragraphs[index]._p.addnext(paragraph._p)
            if edit.get("style"):
                paragraph.style = edit["style"]
        elif op == "set_paragraph_style":
            index = int(edit["index"])
            doc.paragraphs[index].style = edit["style"]
        elif op == "set_font":
            index = int(edit["index"])
            for run in doc.paragraphs[index].runs:
                run.font.name = edit.get("name", run.font.name)
                run.font.size = Pt(float(edit.get("size", run.font.size.pt if run.font.size else 11)))
                run.bold = bool(edit.get("bold", run.bold))
        elif op == "add_table":
            rows, cols = int(edit.get("rows", 1)), int(edit.get("cols", 1))
            if rows <= 0 or cols <= 0 or rows * cols > 100_000:
                raise ValueError("Word 表格行列数过大")
            table = doc.add_table(rows=rows, cols=cols)
            for r, row in enumerate(edit.get("data", [])[:len(table.rows)]):
                for c, value in enumerate(row[:len(table.columns)]):
                    table.cell(r, c).text = str(value)
        elif op == "page_setup":
            for section in doc.sections:
                set_word_page(section, edit)
        elif op == "add_page_number":
            from docx.oxml import OxmlElement
            from docx.oxml.ns import qn
            for section in doc.sections:
                paragraph = section.footer.paragraphs[0]
                paragraph.alignment = 2
                run = paragraph.add_run()
                fld = OxmlElement("w:fldSimple")
                fld.set(qn("w:instr"), "PAGE")
                run._r.addnext(fld)
        else:
            raise ValueError(f"unsupported word op: {op}")
    return len(edits)


def _docm_word_part(name):
    """Parts python-docx may regenerate for the supported Word edits."""
    if name in {
        "word/document.xml", "word/styles.xml", "word/numbering.xml",
        "word/_rels/document.xml.rels",
    }:
        return True
    return name.startswith(("word/header", "word/footer")) and name.endswith((".xml", ".rels"))


def _merge_docm_relationships(original, generated):
    """Keep every original relationship and append newly generated ones."""
    import xml.etree.ElementTree as ET

    namespace = "http://schemas.openxmlformats.org/package/2006/relationships"
    ET.register_namespace("", namespace)
    root = ET.fromstring(original)
    known_ids = {item.get("Id") for item in root.findall(f"{{{namespace}}}Relationship")}
    for item in ET.fromstring(generated).findall(f"{{{namespace}}}Relationship"):
        if item.get("Id") not in known_ids:
            root.append(item)
            known_ids.add(item.get("Id"))
    return ET.tostring(root, encoding="utf-8", xml_declaration=True)


def _merge_docm_content_types(original, generated, added_parts):
    """Declare newly generated parts without changing existing DOCM types."""
    import xml.etree.ElementTree as ET

    namespace = "http://schemas.openxmlformats.org/package/2006/content-types"
    ET.register_namespace("", namespace)
    root = ET.fromstring(original)
    overrides = {item.get("PartName") for item in root.findall(f"{{{namespace}}}Override")}
    defaults = {item.get("Extension") for item in root.findall(f"{{{namespace}}}Default")}
    generated_root = ET.fromstring(generated)
    for item in generated_root.findall(f"{{{namespace}}}Override"):
        part_name = item.get("PartName", "").lstrip("/")
        if part_name in added_parts and item.get("PartName") not in overrides:
            root.append(item)
            overrides.add(item.get("PartName"))
    for item in generated_root.findall(f"{{{namespace}}}Default"):
        if item.get("Extension") not in defaults:
            root.append(item)
            defaults.add(item.get("Extension"))
    if len(root) == len(ET.fromstring(original)):
        return original
    return ET.tostring(root, encoding="utf-8", xml_declaration=True)


def apply_docm(source, output, edits):
    import zipfile
    from docx import Document

    macro_type = b"application/vnd.ms-word.document.macroEnabled.main+xml"
    document_type = b"application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"
    rewritten = io.BytesIO()
    source.seek(0)
    with zipfile.ZipFile(source) as original:
        archive_comment = original.comment
        original_items = original.infolist()
        original_parts = {item.filename: original.read(item.filename) for item in original_items}
    with zipfile.ZipFile(rewritten, "w") as target:
        target.comment = archive_comment
        for item in original_items:
            data = original_parts[item.filename]
            if item.filename == "[Content_Types].xml":
                data = data.replace(macro_type, document_type)
            target.writestr(item, data)

    # python-docx reserializes parts even when an edit does not touch them. Compare
    # against an unedited save so only genuinely changed/generated parts replace
    # the original package; custom XML, ActiveX, embeddings and signatures stay put.
    baseline = Document(io.BytesIO(rewritten.getvalue()))
    _ = baseline.styles
    baseline_output = io.BytesIO()
    baseline.save(baseline_output)
    with zipfile.ZipFile(baseline_output) as saved:
        baseline_parts = {name: saved.read(name) for name in saved.namelist()}

    doc = Document(io.BytesIO(rewritten.getvalue()))
    validate_word_budget(doc)
    apply_word(doc, edits)
    generated_output = io.BytesIO()
    doc.save(generated_output)
    with zipfile.ZipFile(generated_output) as saved:
        generated_parts = {name: saved.read(name) for name in saved.namelist()}

    changed_parts = {
        name for name, data in generated_parts.items()
        if name not in baseline_parts or data != baseline_parts[name]
    }
    replacement_parts = {name for name in changed_parts if _docm_word_part(name)}
    added_parts = replacement_parts - original_parts.keys()
    merged_parts = {}
    for name in replacement_parts:
        if name.endswith(".rels"):
            merged_parts[name] = _merge_docm_relationships(original_parts[name], generated_parts[name])
        else:
            merged_parts[name] = generated_parts[name]
    if added_parts or "word/_rels/document.xml.rels" in changed_parts:
        content_types = _merge_docm_content_types(
            original_parts["[Content_Types].xml"], generated_parts["[Content_Types].xml"], added_parts
        )
        if content_types != original_parts["[Content_Types].xml"]:
            merged_parts["[Content_Types].xml"] = content_types

    output.seek(0)
    output.truncate()
    with zipfile.ZipFile(output, "w") as target:
        target.comment = archive_comment
        for item in original_items:
            target.writestr(item, merged_parts.get(item.filename, original_parts[item.filename]))
        existing_names = set(original_parts)
        for name in sorted(added_parts):
            if name not in existing_names:
                target.writestr(name, generated_parts[name])
    output.flush()


class RequestError(Exception):
    pass


OFFICE_CREATE_MAX_COLUMNS = 64
OFFICE_CREATE_MAX_ROWS = 2000
OFFICE_CREATE_MAX_BLANK_ROWS = 200
OFFICE_CREATE_MAX_PARAGRAPHS = 500


def _office_cell_value(value):
    # 模型给金额时常吐 12.0 这种整数浮点，写成 float 在 Excel 里显示成"12"但参与
    # 计算时容易和手工录入不一致，这里统一收成 int。
    if isinstance(value, bool):
        return value
    if isinstance(value, float) and value.is_integer():
        return int(value)
    if value is None:
        return ""
    if isinstance(value, (str, int, float)):
        return value
    return str(value)


def _office_sheet_title(title):
    # Excel 的 sheet 名上限 31 字符，且不允许 [ ] : * ? / \
    text = str(title or "").strip() or "Sheet1"
    for char in "[]:*?/\\":
        text = text.replace(char, " ")
    return text[:31]


def _office_create_bounds(req):
    headers = [str(item) for item in (req.get("headers") or [])][:OFFICE_CREATE_MAX_COLUMNS]
    rows = req.get("rows") or []
    if not isinstance(rows, list):
        raise RequestError("rows must be a list of lists")
    rows = [row for row in rows][:OFFICE_CREATE_MAX_ROWS]
    for row in rows:
        if not isinstance(row, list):
            raise RequestError("each row must be a list")
    try:
        blank_rows = int(req.get("blank_rows") or 0)
    except (TypeError, ValueError):
        raise RequestError("blank_rows must be an integer")
    return headers, rows, max(0, min(blank_rows, OFFICE_CREATE_MAX_BLANK_ROWS))


def create_excel(req):
    from openpyxl import Workbook
    from openpyxl.styles import Alignment, Border, Font, PatternFill, Side
    from openpyxl.utils import get_column_letter

    headers, rows, blank_rows = _office_create_bounds(req)
    wb = Workbook()
    ws = wb.active
    ws.title = _office_sheet_title(req.get("title"))
    thin = Side(style="thin", color="D9D9D9")
    border = Border(left=thin, right=thin, top=thin, bottom=thin)
    widths = [len(text) for text in headers]
    row_index = 1
    if headers:
        for col, text in enumerate(headers, start=1):
            cell = ws.cell(row=1, column=col, value=text)
            cell.font = Font(bold=True)
            cell.fill = PatternFill("solid", fgColor="DDEBF7")
            cell.alignment = Alignment(horizontal="center", vertical="center")
            cell.border = border
        row_index = 2
    for data in rows:
        for col, value in enumerate(data[:OFFICE_CREATE_MAX_COLUMNS], start=1):
            clean = _office_cell_value(value)
            cell = ws.cell(row=row_index, column=col, value=clean)
            cell.border = border
            if col > len(widths):
                widths.append(0)
            widths[col - 1] = max(widths[col - 1], len(str(clean)))
        row_index += 1
    for _ in range(blank_rows):
        for col in range(1, max(len(headers), 1) + 1):
            ws.cell(row=row_index, column=col, value="").border = border
        row_index += 1
    for index, width in enumerate(widths, start=1):
        ws.column_dimensions[get_column_letter(index)].width = min(max(width + 4, 10), 40)
    if headers:
        ws.freeze_panes = "A2"
    buffer = io.BytesIO()
    wb.save(buffer)
    return buffer


def create_word(req):
    from docx import Document

    paragraphs = req.get("paragraphs") or []
    if not isinstance(paragraphs, list):
        raise RequestError("paragraphs must be a list of strings")
    headers, rows, blank_rows = _office_create_bounds(req)
    doc = Document()
    title = str(req.get("title") or "").strip()
    if title:
        doc.add_heading(title, level=1)
    for paragraph in paragraphs[:OFFICE_CREATE_MAX_PARAGRAPHS]:
        text = str(paragraph)
        if text.strip():
            doc.add_paragraph(text)
    columns = len(headers) or max((len(row) for row in rows), default=0)
    if columns:
        table = doc.add_table(rows=0, cols=columns)
        table.style = "Table Grid"
        if headers:
            for cell, text in zip(table.add_row().cells, headers):
                cell.text = text
                for run in cell.paragraphs[0].runs:
                    run.bold = True
        for data in rows:
            for cell, value in zip(table.add_row().cells, data[:columns]):
                cell.text = str(_office_cell_value(value))
        for _ in range(blank_rows):
            table.add_row()
    buffer = io.BytesIO()
    doc.save(buffer)
    return buffer


def run_create(req):
    # 新建没有输入文件，validate_office_archive 那套 zip-bomb 校验无从下手，
    # 防线换成列数／行数／空行数／段落数的硬上限（Go 侧同口径再钳一次）。
    kind = str(req.get("kind") or "").lower()
    if kind not in {"xlsx", "docx"}:
        raise RequestError("kind must be xlsx or docx")
    buffer = create_excel(req) if kind == "xlsx" else create_word(req)
    payload = buffer.getvalue()
    if not payload:
        raise RequestError("created file is empty")
    if req.get("bytes_response"):
        return {"ok": True, "data": base64.b64encode(payload).decode("ascii"), "created": True}
    output_path = os.path.abspath(req.get("output", ""))
    if not output_path:
        raise RequestError("missing output path")
    output_fd = req.get("output_fd")
    if output_fd is not None:
        with os.fdopen(int(output_fd), "wb") as target:
            target.write(payload)
    else:
        with open(output_path, "x+b") as target:
            target.write(payload)
    return {"ok": True, "output": output_path, "created": True}


def run_request(req):
    action = req.get("action")
    if action == "create":
        return run_create(req)
    path = os.path.abspath(req.get("path", ""))
    input_fd = req.get("input_fd")
    inline = req.get("data")
    ext = os.path.splitext(path)[1].lower()
    if ext not in {".xlsx", ".xlsm", ".docx", ".docm"}:
        raise RequestError("unsupported office file")
    if inline is not None:
        try:
            source = io.BytesIO(base64.b64decode(inline, validate=True))
        except Exception:
            raise RequestError("invalid file data")
    else:
        source = os.fdopen(int(input_fd), "rb") if input_fd is not None else open(path, "rb")
    validate_office_archive(source)
    if action == "inspect":
        if ext in {".xlsx", ".xlsm"}:
            result = excel_inspect(source, ext == ".xlsm")
        else:
            result = word_inspect(source)
        return {"ok": True, "result": result}
    if action != "apply":
        raise RequestError("unsupported action")
    edits = req.get("edits", [])
    if not isinstance(edits, list) or len(edits) > 200:
        raise RequestError("edits must be a list of at most 200 items")
    if inline is not None:
        output_path = ""
        output_fd = None
        output = io.BytesIO()
    else:
        output_path = os.path.abspath(req.get("output", ""))
        if not output_path or os.path.realpath(output_path) == os.path.realpath(path):
            raise RequestError("output must be a different file")
        out_ext = os.path.splitext(output_path)[1].lower()
        if (ext in {".xlsx", ".xlsm"} and out_ext != ext) or (ext in {".docx", ".docm"} and out_ext != ext):
            raise RequestError("output extension must match input")
        output_fd = req.get("output_fd")
        output = os.fdopen(int(output_fd), "w+b") if output_fd is not None else open(output_path, "x+b")
    try:
        if ext in {".xlsx", ".xlsm"}:
            from openpyxl import load_workbook
            source.seek(0)
            wb = load_workbook(source, data_only=False, keep_vba=ext == ".xlsm")
            validate_workbook_budget(wb)
            count = apply_excel(wb, edits)
            wb.save(output)
        else:
            source.seek(0)
            if ext == ".docm":
                count = apply_docm(source, output, edits)
            else:
                from docx import Document
                doc = Document(source)
                validate_word_budget(doc)
                count = apply_word(doc, edits)
                doc.save(output)
        output.flush()
    except Exception:
        output.seek(0)
        output.truncate()
        if output_fd is None and inline is None:
            output.close()
            os.remove(output_path)
        raise
    if inline is not None:
        return {"ok": True, "data": base64.b64encode(output.getvalue()).decode("ascii"), "edits": count}
    return {"ok": True, "output": output_path, "edits": count}


def serve(port, token):
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

    if not token:
        raise SystemExit("missing WECLAW_OFFICE_TOKEN")

    for module in ("openpyxl", "docx"):
        try:
            __import__(module)
        except Exception:
            pass

    class Handler(BaseHTTPRequestHandler):
        def _reply(self, code, payload):
            data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def _authorized(self):
            return not token or self.headers.get("X-Office-Token", "") == token

        def do_GET(self):
            if self.path == "/health" and self._authorized():
                self._reply(200, {"ok": True})
            else:
                self._reply(404, {"ok": False, "error": "not found"})

        def do_POST(self):
            if not self._authorized():
                self._reply(403, {"ok": False, "error": "forbidden"})
                return
            if self.path != "/run":
                self._reply(404, {"ok": False, "error": "not found"})
                return
            try:
                length = int(self.headers.get("Content-Length", "0") or "0")
                if length > OFFICE_MAX_REQUEST_BYTES:
                    self._reply(413, {"ok": False, "error": "request too large"})
                    return
                req = json.loads(self.rfile.read(length) or b"{}")
                self._reply(200, run_request(req))
            except Exception as exc:
                self._reply(200, {"ok": False, "error": str(exc)})

        def log_message(self, *args):
            pass

    server = ThreadingHTTPServer(("127.0.0.1", port), Handler)
    print(json.dumps({"ready": True}), flush=True)
    server.serve_forever()


def main():
    if "--serve" in sys.argv:
        index = sys.argv.index("--serve")
        port = int(sys.argv[index + 1])
        serve(port, os.environ.get("WECLAW_OFFICE_TOKEN", ""))
        return
    try:
        result = run_request(load_json())
    except SystemExit:
        raise
    except Exception as exc:
        print(json.dumps({"ok": False, "error": str(exc)}, ensure_ascii=False))
        return
    print(json.dumps(result, ensure_ascii=False))


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        fail(exc)
