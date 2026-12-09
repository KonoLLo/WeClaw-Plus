package messaging

import (
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/commandnorm"
)

func TestLegacyBridgeCommandGate(t *testing.T) {
	h := newTestHandler()
	h.agents["gemini"] = &fakeAgent{}
	for _, text := range []string{"/model", "/persona", "/status", "/jobs", "/cron", "/kb", "/artifacts", "/undo", "/export", "/search", "/image", "/video", "/cd", "/accounts", "/设置人设 温柔", "/重置人设", "/换模型", "/模型测试", "/图", "/资料"} {
		if !h.isLegacyBridgeCommand(text) {
			t.Errorf("legacy command should be rejected: %s", text)
		}
	}
	for _, text := range []string{"/mod", "/模型", "/人设", "/stat", "/mem", "/mem 2", "/mem add 咖啡", "/mem forget 2", "/mem list", "/gm", "/glm", "/help", "/文件", "/任务"} {
		if h.isLegacyBridgeCommand(text) {
			t.Errorf("v7 command should pass: %s", text)
		}
	}
}

func TestNormalizeV7Command(t *testing.T) {
	tests := map[string]string{
		"/新会话":          "/new",
		"/继续会话":         "/sessions",
		"/继续会话 2":       "/resume 2",
		"/人设":           "/persona",
		"/人设 温柔":        "/persona 温柔",
		"/人设 清空":        "/persona clear",
		"/人设 重抽":        "/persona 重抽",
		"/人设 重抽 确认":     "/persona 重抽 确认",
		"/char clear":   "/persona clear",
		"/char 重抽":      "/persona 重抽",
		"/char 重抽确认":    "/persona 重抽 确认",
		"/状态":           "/role",
		"/记住 咖啡":        "/记住 咖啡",
		"/mem add 咖啡":   "/记住 咖啡",
		"/忘记 2":         "/忘记 2",
		"/mem forget 2": "/忘记 2",
		"/记忆 2":         "/记忆 2",
		"/mem list":     "/记忆",
		"/模型":           "/model",
		"/模型 gpt":       "/model gpt",
		"/模型 测试":        "/model test",
		"/mod t":        "/model test",
		"/换声音":          "/音色",
		"/语音 你好":        "/voice 你好",
		"/搜索 天气":        "/search 天气",
		"/阅读 https://x": "/read https://x",
		"/画图 猫":         "/image 猫",
		"/视频 海":         "/video 海",
		"/提醒 9点 喝水":     "/提醒 9点 喝水",
		"/发我":           "/send",
		"/发图":           "/resend",
		"/复盘 retry":     "/mem reflect retry",
		"/搜索源 2":        "/search source 2",
		"/任务 定时 list":   "/cron list",
		"/目录 /tmp":      "/cd /tmp",
		"/诊断":           "/status",
	}
	for input, want := range tests {
		if got := commandnorm.Normalize(input); got != want {
			t.Errorf("commandnorm.Normalize(%q) = %q, want %q", input, got, want)
		}
	}
}

// P0-cmd：四条记忆命令必须穿过别名层，落到记忆解析器（不再被 legacy gate 截断，
// 也不再被规范成解析器不认识的 /mem add|forget 形状）。
func TestMemoryCommandsSurviveAliasLayer(t *testing.T) {
	h := newTestHandler()
	cases := []struct {
		input string
		kind  memoryCommandKind
		arg   string
	}{
		{"/记住 咖啡", memoryCmdRemember, "咖啡"},
		{"/mem add 咖啡", memoryCmdRemember, "咖啡"},
		{"/note 咖啡", memoryCmdRemember, "咖啡"},
		{"/记忆", memoryCmdList, ""},
		{"/mem list", memoryCmdList, ""},
		{"/记忆 2", memoryCmdList, "2"},
		{"/mem 2", memoryCmdList, "2"},
		{"/忘记 2", memoryCmdForget, "2"},
		{"/mem forget 2", memoryCmdForget, "2"},
		{"/forget 咖啡", memoryCmdForget, "咖啡"},
	}
	for _, tc := range cases {
		if h.isLegacyBridgeCommand(tc.input) {
			t.Errorf("%q 被 legacy gate 拒掉（P0-cmd 未修）", tc.input)
			continue
		}
		normalized := commandnorm.Normalize(tc.input)
		cmd, ok := parseMemoryCommand(normalized)
		if !ok {
			t.Errorf("%q → %q 未被记忆解析器识别", tc.input, normalized)
			continue
		}
		if cmd.kind != tc.kind || cmd.arg != tc.arg {
			t.Errorf("%q → %q 解析为 kind=%d arg=%q, want kind=%d arg=%q",
				tc.input, normalized, cmd.kind, cmd.arg, tc.kind, tc.arg)
		}
	}
	if got := commandnorm.Normalize("/复盘 retry"); got != "/mem reflect retry" {
		t.Fatalf("/复盘 → %q, want /mem reflect retry", got)
	}
}
