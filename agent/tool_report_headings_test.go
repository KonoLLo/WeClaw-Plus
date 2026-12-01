package agent

import (
	"strings"
	"testing"
)

func shellExecuted() ToolExecutionReport {
	return ToolExecutionReport{ByTool: map[string]ToolStats{"server_shell": {Executed: 1}}}
}

func TestEnsureOpsHeadingsAddsMissingHeadings(t *testing.T) {
	reply := "看了下服务状态。\n```bash\nsystemctl status weclaw\n```\n结论：\n```\nfailed\n```"
	got := EnsureOpsHeadings(reply, shellExecuted())
	if !strings.Contains(got, "执行命令\n```bash") || !strings.Contains(got, "输出结果\n```") {
		t.Fatalf("headings not inserted in block order: %q", got)
	}
	if strings.Count(got, "执行命令") != 1 || strings.Count(got, "输出结果") != 1 {
		t.Fatalf("unexpected heading count: %q", got)
	}
}

func TestEnsureOpsHeadingsLeavesExistingOrUnsafeRepliesAlone(t *testing.T) {
	cases := []struct {
		name   string
		reply  string
		report ToolExecutionReport
	}{
		{"already has headings", "执行命令\n```\nls\n```\n输出结果\n```\nx\n```", shellExecuted()},
		{"prompt form", "$ systemctl status\n```\nfailed\n```", shellExecuted()},
		{"single block", "只有一个块：\n```\nfailed\n```", shellExecuted()},
		{"no shell run", "```\na\n```\n```\nb\n```", ToolExecutionReport{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EnsureOpsHeadings(tc.reply, tc.report); got != tc.reply {
				t.Fatalf("reply changed unexpectedly: %q", got)
			}
		})
	}
}
