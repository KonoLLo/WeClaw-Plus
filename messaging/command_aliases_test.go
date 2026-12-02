package messaging

import "testing"

func TestLegacyBridgeCommandGate(t *testing.T) {
	h := newTestHandler()
	h.agents["gemini"] = &fakeAgent{}
	for _, text := range []string{"/model", "/persona", "/status", "/jobs", "/cron", "/kb", "/artifacts", "/undo", "/export", "/search", "/image", "/video", "/cd", "/accounts", "/mem add", "/设置人设 温柔", "/重置人设", "/换模型", "/模型测试", "/图", "/资料"} {
		if !h.isLegacyBridgeCommand(text) {
			t.Errorf("legacy command should be rejected: %s", text)
		}
	}
	for _, text := range []string{"/mod", "/模型", "/人设", "/stat", "/mem", "/mem 2", "/gm", "/glm", "/help", "/文件", "/任务"} {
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
		"/char clear":   "/persona clear",
		"/状态":           "/role",
		"/记住 咖啡":        "/mem add 咖啡",
		"/忘记 2":         "/mem forget 2",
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
		if got := normalizeV7Command(input); got != want {
			t.Errorf("normalizeV7Command(%q) = %q, want %q", input, got, want)
		}
	}
}
