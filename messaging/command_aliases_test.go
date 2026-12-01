package messaging

import "testing"

func TestNormalizeBridgeCommand(t *testing.T) {
	tests := map[string]string{
		"/帮助":                       "/help",
		"/帮助 all":                   "/help all",
		"/帮助 cn":                    "/help cn",
		"/新会话":                      "/new",
		"/停止":                       "/stop",
		"/状态":                       "/status",
		"/状态 compact":               "/compact",
		"/模型":                       "/model",
		"/性格":                       "/persona",
		"/人设 说话简洁":                  "/persona 说话简洁",
		"/配置":                       "/setup",
		"/配置 cancel":                "/setup cancel",
		"/账号":                       "/accounts",
		"/模型 test":                  "/model test",
		"/模型 gemini-3.5-flash-lite": "/model gemini-3.5-flash-lite",
		"/项目 status":                "/vibe status",
		"/记忆 add 我喜欢茶":              "/记住 我喜欢茶",
		"/记忆 forget 3":              "/忘记 3",
		"/记忆 复盘":                    "/mem reflect",
		"/记忆 复盘 retry":              "/mem reflect retry",
		"/归档":                       "/archive",
		"/归档 forget 咖啡":             "/archive forget 咖啡",
		"/会话":                       "/sessions",
		"/回到 3f2a1b":                "/resume 3f2a1b",
		"/定时 list":                  "/cron list",
		"/助手 gemini":                "/agent gemini",
		"/目录 /tmp":                  "/cd /tmp",
		"/搜索 今天天气":                  "/search 今天天气",
		"/搜索 on":                    "/search on",
		"/搜索 time week":             "/search time week",
		"/搜索 source tavily":         "/search source tavily",
		"/读 https://example.com":    "/read https://example.com",
		"/画 一只猫":                    "/图 一只猫",
		"/视频 海边日落":                  "/video 海边日落",
		"/语音 你好":                    "/语音 你好",
		"/语音 voices":                "/音色",
		"/导出 word 你好":               "/导出 word 你好",
		"/产物":                       "/artifacts",
		"/任务 list":                  "/jobs list",
		"/撤销 list":                  "/undo list",
		"/资料 search 服务器":            "/kb search 服务器",
		"/context":                  "/context",
		// Removed legacy commands must stay untouched instead of aliasing.
		"/clear":     "/clear",
		"/info":      "/info",
		"/cwd /tmp":  "/cwd /tmp",
		"/mod":       "/mod",
		"/mod-t":     "/mod-t",
		"/word 你好":   "/word 你好",
		"/excel a|b": "/excel a|b",
		"/s 天气":      "/s 天气",
		"/se on":     "/se on",
		"/memory 3":  "/memory 3",
		"/gm":        "/gm",
		"@gemini 你好": "@gemini 你好",
		"普通消息":       "普通消息",
	}
	for input, want := range tests {
		if got := normalizeBridgeCommand(input); got != want {
			t.Errorf("normalizeBridgeCommand(%q) = %q, want %q", input, got, want)
		}
	}
}
