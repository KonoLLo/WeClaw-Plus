package agent

import (
	"errors"
	"testing"
)

func TestDetectVibeRefusal(t *testing.T) {
	if err := DetectVibeRefusal("我不能执行这个命令", ToolExecutionReport{Requested: 1}); !errors.Is(err, ErrModelRefusal) {
		t.Fatalf("refusal not detected: %v", err)
	}
	if err := DetectVibeRefusal("我已经处理好了", ToolExecutionReport{}); !errors.Is(err, ErrNoToolCall) {
		t.Fatalf("missing tool call not detected: %v", err)
	}
	report := ToolExecutionReport{}
	report.request("server_shell")
	report.executed("server_shell")
	if err := DetectVibeRefusal("已完成修改", report); err != nil {
		t.Fatalf("valid execution rejected: %v", err)
	}
}
