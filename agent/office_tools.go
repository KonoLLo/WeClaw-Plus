package agent

import (
	"context"
	"regexp"
	"strings"
)

var officeArtifactPattern = regexp.MustCompile(`\[\[office-file:([^\]\r\n]+)\]\]`)

func officeArtifactMarker(result string) string {
	match := officeArtifactPattern.FindStringSubmatch(result)
	if len(match) != 2 {
		return ""
	}
	return match[1]
}

func normalizeOfficeEdits(edits []map[string]any) {
	for _, edit := range edits {
		op, _ := edit["op"].(string)
		if strings.TrimSpace(op) != "" {
			continue
		}
		_, hasOld := edit["old"]
		_, hasNew := edit["new"]
		if hasOld && hasNew {
			edit["op"] = "replace_text"
			continue
		}
		_, hasCell := edit["cell"]
		_, hasSheet := edit["sheet"]
		if hasCell && hasSheet {
			if _, ok := edit["formula"]; ok {
				edit["op"] = "set_formula"
			} else if _, ok := edit["value"]; ok {
				edit["op"] = "set_cell"
			}
		}
	}
}

type OfficeToolHandler interface {
	OfficeInspect(context.Context, string) (string, error)
	OfficeApplyEdits(context.Context, string, string, []map[string]any) (string, error)
}

var officeTools = []map[string]any{
	{
		"type": "function",
		"function": map[string]any{
			"name":        "office_inspect",
			"description": "检查上传的 Word/Excel 原文件结构，返回段落、表格、sheet、公式、样式和页面设置摘要。编辑前应先调用。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "用户上传的 Office 文件绝对路径"},
				},
				"required": []string{"path"},
			},
		},
	},
	{
		"type": "function",
		"function": map[string]any{
			"name":        "office_apply_edits",
			"description": "对 Word/Excel 原文件应用结构化编辑并另存副本，保留样式、公式、表格和页面设置。Excel op: set_cell{sheet,cell,value}, set_formula{sheet,cell,formula}, insert_row{sheet,row,count}, delete_row{sheet,row,count}, set_column_width{sheet,column,width}, set_row_height{sheet,row,height}, merge_cells{sheet,range}, page_setup{sheet,orientation,fit_width,fit_height,print_area,repeat_rows,margin_cm,center_horizontal,footer_page}, set_style{sheet,range,style:{fill,font_color,bold,align,wrap}}, conditional_fill{sheet,range,greater_than,fill}。Word op: replace_text{old,new}, insert_paragraph{text,after,style}, set_paragraph_style{index,style}, set_font{index,name,size,bold}, add_table{rows,cols,data}, page_setup{a4,landscape,margin_cm}, add_page_number{}。output 为空时自动生成“原名_修改后.扩展名”。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":   map[string]any{"type": "string", "description": "原文件绝对路径"},
					"output": map[string]any{"type": "string", "description": "另存路径，必须与原文件不同"},
					"edits": map[string]any{"type": "array", "description": "结构化编辑操作列表；每项必须包含 op", "items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"op": map[string]any{"type": "string", "enum": []string{
								"replace_text", "insert_paragraph", "set_paragraph_style", "set_font", "add_table", "page_setup", "add_page_number",
								"set_cell", "set_formula", "insert_row", "delete_row", "set_column_width", "set_row_height", "merge_cells", "set_style", "conditional_fill",
							}},
							"old": map[string]any{"type": "string"}, "new": map[string]any{"type": "string"},
							"text": map[string]any{"type": "string"}, "after": map[string]any{"type": "string"}, "style": map[string]any{"type": "object"},
							"index": map[string]any{"type": "integer"}, "name": map[string]any{"type": "string"}, "size": map[string]any{"type": "number"}, "bold": map[string]any{"type": "boolean"},
							"sheet": map[string]any{"type": "string"}, "cell": map[string]any{"type": "string"}, "value": map[string]any{"description": "单元格值，可为字符串、数字或布尔值"},
							"formula": map[string]any{"type": "string"}, "row": map[string]any{"type": "integer"}, "count": map[string]any{"type": "integer"},
							"column": map[string]any{"type": "string"}, "width": map[string]any{"type": "number"}, "height": map[string]any{"type": "number"}, "range": map[string]any{"type": "string"},
							"rows": map[string]any{"type": "integer"}, "cols": map[string]any{"type": "integer"}, "data": map[string]any{"type": "array"},
							"a4": map[string]any{"type": "boolean"}, "landscape": map[string]any{"type": "boolean"}, "margin_cm": map[string]any{"type": "number"},
						},
						"required": []string{"op"},
					}},
				},
				"required": []string{"path", "edits"},
			},
		},
	},
}
