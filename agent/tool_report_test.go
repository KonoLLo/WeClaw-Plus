package agent

import "testing"

func TestValidateToolReplyDoesNotCountOtherTools(t *testing.T) {
	report := ToolExecutionReport{}
	report.request("kb_search")
	report.executed("kb_search")
	reply := "执行命令\ndocker ps\n命令输出\nCONTAINER ID"
	if checked, valid := ValidateToolReply(reply, report); valid || checked == reply {
		t.Fatalf("non-shell tool validated shell output: %q", checked)
	}
}

func TestValidateTestReplyUsesTestRunStats(t *testing.T) {
	report := ToolExecutionReport{}
	report.request("test_run")
	report.executed("test_run")
	if checked, valid := ValidateTestReply("测试全部通过", report); !valid || checked != "测试全部通过" {
		t.Fatalf("real test result rejected: %q valid=%v", checked, valid)
	}
	empty := ToolExecutionReport{}
	if checked, valid := ValidateTestReply("测试全部通过", empty); valid || checked == "测试全部通过" {
		t.Fatalf("fabricated test result accepted: %q", checked)
	}
}

func TestValidateTestReplyAcceptsRealShellTestCommand(t *testing.T) {
	report := ToolExecutionReport{}
	report.request("server_shell")
	report.command("server_shell", "go test ./...")
	report.executed("server_shell")
	if _, valid := ValidateTestReply("测试全部通过", report); !valid {
		t.Fatal("real shell test command was rejected")
	}
	report = ToolExecutionReport{}
	report.request("server_shell")
	report.command("server_shell", "ls -la")
	report.executed("server_shell")
	if _, valid := ValidateTestReply("测试全部通过", report); valid {
		t.Fatal("non-test shell command validated test claim")
	}
}

func TestValidateToolReplyRejectsFabricatedExecution(t *testing.T) {
	reply := "执行命令\nsystemctl --failed\n命令输出\nweclaw.service failed"
	checked, valid := ValidateToolReply(reply, ToolExecutionReport{})
	if valid || checked == reply {
		t.Fatalf("fabricated execution was accepted: %q", checked)
	}
}

func TestValidateToolReplyAllowsOrdinaryText(t *testing.T) {
	reply := "我没有执行命令，只是解释 systemctl 的用法。"
	checked, valid := ValidateToolReply(reply, ToolExecutionReport{})
	if !valid || checked != reply {
		t.Fatalf("ordinary reply was changed: %q valid=%v", checked, valid)
	}
}

func TestValidateToolReplyAllowsRealExecution(t *testing.T) {
	reply := "执行命令\ndocker ps\n命令输出\nCONTAINER ID IMAGE"
	checked, valid := ValidateToolReply(reply, ToolExecutionReport{Requested: 1, Executed: 1})
	if !valid || checked != reply {
		t.Fatalf("real execution reply was rejected: %q valid=%v", checked, valid)
	}
}

func TestValidateToolReplyRejectsFailedExecutionClaim(t *testing.T) {
	reply := "执行命令\nrm -rf /opt/qzsz\n命令输出\n完成"
	checked, valid := ValidateToolReply(reply, ToolExecutionReport{Requested: 1, Blocked: 1})
	if valid || checked == reply {
		t.Fatalf("blocked command was narrated as success: %q", checked)
	}
}
