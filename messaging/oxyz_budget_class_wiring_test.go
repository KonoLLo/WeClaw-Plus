package messaging

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// B6-b1 接线针：生产调用必须把"本轮档位"传下去（第 4 参＝snapshotClassForMessage(原话)）。
// 行为针覆盖不到 handler.go 那一行（需要整条入站链路），故用 AST 静态针钉住形状。
func TestSnapshotCallPassesBudgetClass(t *testing.T) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "handler.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	callCount := 0
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "oxyzSnapshotWithEffect" {
			return true
		}
		callCount++
		if len(call.Args) != 4 {
			t.Fatalf("oxyzSnapshotWithEffect 调用参数数 = %d, want 4（必须显式传档位）", len(call.Args))
		}
		// B7-lite：档位判定提升为局部变量 budgetClass（同一判据同时供快照封顶与 dump 使用），
		// 第 4 参必须是该变量；另一条针（b7lite_test）再钉它来自 snapshotClassForMessage。
		ident, ok := call.Args[3].(*ast.Ident)
		if !ok || ident.Name != "budgetClass" {
			t.Fatalf("第 4 参不是 budgetClass 变量（档位必须与 dump 同源）")
		}
		return true
	})
	if callCount != 1 {
		t.Fatalf("handler.go 里 oxyzSnapshotWithEffect 调用点 = %d, want 1", callCount)
	}
}
