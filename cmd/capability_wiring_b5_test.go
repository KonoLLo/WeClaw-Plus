package main

// 接线针（AST，非唯一证据）：createHTTPAgent 必须真的把账号开关装到 shell 上。
// 摘掉这行 ⇒ Shell.CapabilityChecker 为 nil ⇒ 账号级关闭失效（Windows 上无法构造
// shell 做行为针，所以这里补一根结构针；行为由 agent 的 TestShellCapability* 覆盖）。

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

func TestB5ShellCapabilityIsWiredInCreateHTTPAgent(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "start.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "createHTTPAgent" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
				return true
			}
			sel, ok := as.Lhs[0].(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "CapabilityChecker" {
				return true
			}
			if id, ok := as.Rhs[0].(*ast.Ident); ok && id.Name == "shellAllowed" {
				found++
			}
			return true
		})
	}
	if found != 1 {
		t.Fatalf("createHTTPAgent 里必须有且只有一处 CapabilityChecker = shellAllowed，实得 %d 处", found)
	}
}
