package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// B5b 补针（评审抽到的形状）：execute 的**两条分支**（特权确认支与普通支）都必须
// 经 runTracked 包裹——把其中一条换回裸 cmd.Run 不会影响 M3 的"函数体内调了"断言。
// B7-lite 强化：两个调用点的 conversationID／workDir 实参**不得是字面空串**——
// `CaptureShellArtifacts` 在 conversationID=="" 或 workDir=="" 时会静默跳登记，
// 只数次数会让"接了但永远不生效"的假接线继续绿。
func TestExecuteWrapsBothBranchesWithRunTracked(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "server_shell.go", nil, 0)
	if err != nil {
		t.Fatalf("parse server_shell.go: %v", err)
	}
	calls := 0
	ast.Inspect(file, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "execute" {
			return true
		}
		ast.Inspect(fn.Body, func(inner ast.Node) bool {
			call, ok := inner.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "runTracked" {
				return true
			}
			calls++
			if len(call.Args) != 4 {
				t.Fatalf("runTracked 调用参数数 = %d, want 4（runCtx, cmd, conversationID, workDir）", len(call.Args))
			}
			for _, idx := range []int{2, 3} {
				if lit, ok := call.Args[idx].(*ast.BasicLit); ok && lit.Kind == token.STRING && lit.Value == `""` {
					t.Fatalf("runTracked 第 %d 参是字面空串：CaptureShellArtifacts 会静默跳过产物登记（假接线）", idx+1)
				}
			}
			return true
		})
		return false
	})
	if calls != 2 {
		t.Fatalf("execute 里 runTracked 调用点 = %d, want 2（特权支与普通支各一，少一条即某支裸跑）", calls)
	}
}
