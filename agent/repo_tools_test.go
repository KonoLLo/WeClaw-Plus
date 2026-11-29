package agent

import (
	"context"
	"testing"
)

type fakeRepoHandler struct {
	lastTool string
	command  string
	path     string
}

func (f *fakeRepoHandler) WorkspaceImport(context.Context, string, string) (string, error) {
	f.lastTool = "workspace_import"
	return "导入成功", nil
}
func (f *fakeRepoHandler) RepoTree(context.Context, string, int) (string, error) {
	f.lastTool = "repo_tree"
	return "目录树", nil
}
func (f *fakeRepoHandler) RepoSearch(_ context.Context, path, query string, _ int) (string, error) {
	f.lastTool, f.path = "repo_search", path+":"+query
	return "搜索结果", nil
}
func (f *fakeRepoHandler) RepoRead(_ context.Context, path string, _, _ int) (string, error) {
	f.lastTool, f.path = "repo_read", path
	return "文件内容", nil
}
func (f *fakeRepoHandler) TestRun(_ context.Context, command string) (string, error) {
	f.lastTool, f.command = "test_run", command
	return "测试通过", nil
}
func (f *fakeRepoHandler) FileWrite(_ context.Context, path, _ string) (string, error) {
	f.lastTool, f.path = "file_write", path
	return "写入成功", nil
}

func TestRunRepoTools(t *testing.T) {
	handler := &fakeRepoHandler{}
	ag := &HTTPAgent{repo: handler}
	tests := []struct {
		name string
		args string
		want string
	}{
		{"workspace_import", `{"source":"https://github.com/a/b"}`, "workspace_import"},
		{"repo_tree", `{"path":".","depth":2}`, "repo_tree"},
		{"repo_search", `{"query":"main","path":"src"}`, "repo_search"},
		{"repo_read", `{"path":"main.go","start_line":1,"end_line":10}`, "repo_read"},
		{"test_run", `{"command":"go test ./..."}`, "test_run"},
		{"file_write", `{"path":"main.go","content":"package main"}`, "file_write"},
	}
	for _, tt := range tests {
		report := ToolExecutionReport{}
		var call ToolCall
		call.Function.Name = tt.name
		call.Function.Arguments = tt.args
		_ = ag.runTool(context.Background(), "u1", call, &report)
		if handler.lastTool != tt.want || report.Executed != 1 {
			t.Fatalf("%s handler=%q report=%#v", tt.name, handler.lastTool, report)
		}
	}
}
