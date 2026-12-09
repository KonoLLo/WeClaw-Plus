package agent

import (
	"context"
	"strings"
	"testing"
)

// P1-13：内联解释器代码必须走 owner 确认；否则 python3 -c 这类载荷
// 可以绕开按命令字面匹配的黑名单，直接在目标机上执行任意代码。
func TestP113InlineInterpreterRequiresConfirmation(t *testing.T) {
	commands := []string{
		"python3 -c 'print(1)'",
		"python -c 'print(1)'",
		"python3.11 -I -c 'print(1)'",
		"perl -e 'unlink q(/tmp/x)'",
		"ruby -e 'File.delete(%q(/tmp/x))'",
		"node -e 'require(\"fs\").unlinkSync(\"/tmp/x\")'",
		"lua -e 'os.remove(\"/tmp/x\")'",
		"php -r 'unlink(\"/tmp/x\");'",
		"bash -lc 'rm -rf ./cache'",
		"sh -c 'echo hidden'",
	}
	for _, command := range commands {
		if !needsShellConfirmation(command) {
			t.Errorf("内联解释器命令应要求确认：%q", command)
		}
	}
}

func TestP113InlineInterpreterNegativeControls(t *testing.T) {
	commands := []string{
		"python3 script.py",
		"python3 -m unittest discover",
		"perl script.pl",
		"ruby script.rb",
		"node app.js",
		"lua script.lua",
		"php script.php",
		"bash script.sh",
	}
	for _, command := range commands {
		if needsShellConfirmation(command) {
			t.Errorf("普通脚本命令不应被误判为内联执行：%q", command)
		}
	}
}

func TestP113PythonInlineStagesInsteadOfExecuting(t *testing.T) {
	sh := NewServerShell(0, 0)
	sh.CapabilityChecker = func() bool { return true }
	const conversation = "account:7/user:u"
	defer ClearShellPending(conversation)
	out, err := sh.RunFor(context.Background(), conversation, "python3 -c 'print(1)'")
	if err != nil {
		t.Fatalf("RunFor err=%v", err)
	}
	if !strings.Contains(out, "未执行") || !strings.Contains(out, "确认") {
		t.Fatalf("内联解释器必须停在确认门，实得 %q", out)
	}
	pending, ok := TakeShellPending(conversation)
	if !ok || pending != "python3 -c 'print(1)'" {
		t.Fatalf("确认队列=%q, ok=%v", pending, ok)
	}
}
