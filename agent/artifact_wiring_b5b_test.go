package agent

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// B5b：产物登记的验收＝执行链真跑一条产出文件的命令后，/send 的取件口能拿到它。
func TestRunForRegistersArtifactsForSend(t *testing.T) {
	skipIfRootWithoutLowPrivShell(t)
	defer ClearShellArtifactsForTest("conv-b5b-artifacts")
	dir := t.TempDir()
	sh := NewServerShell(0, 0)
	sh.WorkDir = dir
	sh.CapabilityChecker = func() bool { return true }
	if _, err := sh.RunFor(context.Background(), "conv-b5b-artifacts", "echo hello > out.txt"); err != nil {
		t.Fatalf("shell command failed: %v", err)
	}
	artifacts := TakeShellArtifacts("conv-b5b-artifacts")
	if len(artifacts) != 1 || filepath.Base(artifacts[0].Path) != "out.txt" {
		t.Fatalf("执行链必须登记产出物供 /send 取件，实得 %+v", artifacts)
	}
	if artifacts[0].Root != dir {
		t.Fatalf("artifact root = %q, want %q", artifacts[0].Root, dir)
	}
}

// 静态针：runTracked 必须经由 CaptureShellArtifacts 包裹（防止退回内联实现后再被死代码扫描判 0 调用）。
func TestRunTrackedCallsCaptureShellArtifacts(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "shell_artifacts.go", nil, 0)
	if err != nil {
		t.Fatalf("parse shell_artifacts.go: %v", err)
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runTracked" {
			return true
		}
		ast.Inspect(fn.Body, func(inner ast.Node) bool {
			call, ok := inner.(*ast.CallExpr)
			if !ok {
				return true
			}
			if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "CaptureShellArtifacts" {
				found = true
			}
			return true
		})
		return false
	})
	if !found {
		t.Fatal("runTracked 必须调用 CaptureShellArtifacts（生产唯一包裹点）")
	}
}
