package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeKnowledgeHandler struct {
	userID string
	query  string
	limit  int
	result string
	err    error
}

func (f *fakeKnowledgeHandler) SearchKnowledge(_ context.Context, userID, query string, limit int) (string, error) {
	f.userID, f.query, f.limit = userID, query, limit
	return f.result, f.err
}

func TestRunToolKnowledgeSearch(t *testing.T) {
	handler := &fakeKnowledgeHandler{result: "资料结果"}
	ag := &HTTPAgent{knowledge: handler}
	report := ToolExecutionReport{}
	var call ToolCall
	call.Function.Name = "kb_search"
	call.Function.Arguments = `{"query":"服务器","limit":9}`
	got := ag.runTool(context.Background(), "u1", call, &report)
	if got != "资料结果" || report.Executed != 1 || report.Failed != 0 {
		t.Fatalf("got=%q report=%#v", got, report)
	}
	if handler.userID != "u1" || handler.query != "服务器" || handler.limit != 8 {
		t.Fatalf("handler=%#v", handler)
	}
}

func TestRunToolKnowledgeSearchErrors(t *testing.T) {
	handler := &fakeKnowledgeHandler{err: errors.New("数据库不可用")}
	ag := &HTTPAgent{knowledge: handler}
	report := ToolExecutionReport{}
	var call ToolCall
	call.Function.Name = "kb_search"
	call.Function.Arguments = `{"query":"服务器"}`
	got := ag.runTool(context.Background(), "u1", call, &report)
	if !strings.Contains(got, "数据库不可用") || report.Failed != 1 {
		t.Fatalf("got=%q report=%#v", got, report)
	}
}
