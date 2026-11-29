package agent

import "testing"

func TestNormalizeOfficeEditsInfersMissingOp(t *testing.T) {
	edits := []map[string]any{
		{"old": "测试", "new": "验收"},
		{"sheet": "Sheet1", "cell": "A1", "value": "ok"},
		{"sheet": "Sheet1", "cell": "B1", "formula": "=1+1"},
		{"op": "insert_paragraph", "text": "keep"},
	}
	normalizeOfficeEdits(edits)
	want := []string{"replace_text", "set_cell", "set_formula", "insert_paragraph"}
	for i, edit := range edits {
		if edit["op"] != want[i] {
			t.Fatalf("edit %d op=%v, want %s", i, edit["op"], want[i])
		}
	}
}
