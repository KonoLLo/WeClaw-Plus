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
		"/模型":                       "/mod",
		"/性格":                       "/persona",
		"/人设 说话简洁":                  "/persona 说话简洁",
		"/配置":                       "/setup",
		"/配置 cancel":                "/setup cancel",
		"/账号":                       "/accounts",
		"/模型 test":                  "/mod-t",
		"/模型 gemini-3.5-flash-lite": "/mod gemini-3.5-flash-lite",
		"/项目 status":                "/vibe status",
		"/记忆 add 我喜欢茶":              "/记住 我喜欢茶",
		"/记忆 forget 3":              "/忘记 3",
		"/定时 list":                  "/cron list",
		"/助手 gemini":                "/agent gemini",
		"/目录 /tmp":                  "/cwd /tmp",
		"/搜索 今天天气":                  "/s 今天天气",
		"/搜索 on":                    "/se on",
		"/搜索 time week":             "/se time week",
		"/搜索 source tavily":         "/se tavily",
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
		"/clear":                    "/new",
		"/info":                     "/status",
		"/context":                  "/context",
		"/cwd /tmp":                 "/cwd /tmp",
		"/mod-t":                    "/mod-t",
		"/word 你好":                  "/导出 word 你好",
		"/excel a|b":                "/导出 excel a|b",
		"/s 天气":                     "/s 天气",
		"/se on":                    "/se on",
		"/gm":                       "/gm",
		"@gemini 你好":                "@gemini 你好",
		"普通消息":                      "普通消息",
	}
	for input, want := range tests {
		if got := normalizeBridgeCommand(input); got != want {
			t.Errorf("normalizeBridgeCommand(%q) = %q, want %q", input, got, want)
		}
	}
}
