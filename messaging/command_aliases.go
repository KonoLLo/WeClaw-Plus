package messaging

import (
	"strings"
	"unicode"
)

func isCommandDelimiter(r rune) bool {
	return unicode.IsSpace(r) || r == '：' || r == ':'
}

type commandAliasRule struct {
	from string
	to   string
}

var commandAliasRules = []commandAliasRule{
	{from: "/帮助", to: "/help"},
	{from: "/新会话", to: "/new"},
	{from: "/会话", to: "/sessions"},
	{from: "/回到", to: "/resume"},
	{from: "/停止", to: "/stop"},
	{from: "/状态", to: "/status"},
	{from: "/用量", to: "/usage"},
	{from: "/磁盘", to: "/disk"},
	{from: "/模型", to: "/model"},
	{from: "/性格", to: "/persona"},
	{from: "/人设", to: "/persona"},
	{from: "/配置", to: "/setup"},
	{from: "/账号", to: "/accounts"},
	{from: "/项目", to: "/vibe"},
	{from: "/记忆", to: "/mem"},
	{from: "/归档", to: "/archive"},
	{from: "/定时", to: "/cron"},
	{from: "/助手", to: "/agent"},
	{from: "/目录", to: "/cd"},
	{from: "/压缩", to: "/compact"},
	{from: "/搜索", to: "/search"},
	{from: "/读", to: "/read"},
	{from: "/画", to: "/image"},
	{from: "/视频", to: "/video"},
	{from: "/语音", to: "/voice"},
	{from: "/导出", to: "/export"},
	{from: "/任务", to: "/jobs"},
	{from: "/撤销", to: "/undo"},
	{from: "/资料", to: "/kb"},
	{from: "/产物", to: "/artifacts"},

	{from: "/图", to: "/image"},
	{from: "/说", to: "/voice"},
	{from: "/音色", to: "/voice voices"},
	{from: "/搜源", to: "/search source"},
	{from: "/搜", to: "/search"},
	{from: "/记住", to: "/mem add"},
	{from: "/忘记", to: "/mem forget"},
}

func normalizeBridgeCommand(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return trimmed
	}
	command, rest := splitBridgeCommand(trimmed)
	for _, rule := range commandAliasRules {
		if !strings.EqualFold(command, rule.from) {
			continue
		}
		joined := rule.to
		if rest != "" {
			joined += " " + rest
		}
		return normalizeCanonicalCommand(joined)
	}
	return normalizeCanonicalCommand(trimmed)
}

func splitBridgeCommand(text string) (string, string) {
	body := strings.TrimSpace(strings.TrimPrefix(text, "/"))
	if body == "" {
		return "", ""
	}
	idx := strings.IndexFunc(body, isCommandDelimiter)
	if idx < 0 {
		return "/" + body, ""
	}
	rest := strings.TrimLeftFunc(body[idx:], isCommandDelimiter)
	return "/" + body[:idx], strings.TrimSpace(rest)
}

func normalizeCanonicalCommand(text string) string {
	command, rest := splitBridgeCommand(text)
	switch command {
	case "/status":
		switch strings.ToLower(rest) {
		case "context":
			return "/context"
		case "compact":
			return "/compact"
		default:
			return text
		}
	case "/model":
		if rest == "" || strings.EqualFold(rest, "list") {
			return "/model"
		}
		if strings.EqualFold(rest, "test") || strings.EqualFold(rest, "-t") || strings.EqualFold(rest, "t") {
			return "/model test"
		}
		return "/model " + rest
	case "/mem":
		fields := strings.Fields(rest)
		if len(fields) == 0 || strings.EqualFold(fields[0], "list") {
			return "/记忆"
		}
		switch strings.ToLower(fields[0]) {
		case "add":
			return "/记住 " + strings.TrimSpace(rest[len(fields[0]):])
		case "forget", "delete":
			return "/忘记 " + strings.TrimSpace(rest[len(fields[0]):])
		case "reflect", "复盘":
			tail := strings.TrimSpace(rest[len(fields[0]):])
			if tail == "" {
				return "/mem reflect"
			}
			return "/mem reflect " + tail
		}
		return text
	case "/export":
		if rest == "" {
			return "/导出"
		}
		return "/导出 " + rest
	case "/image":
		if rest == "" {
			return "/图"
		}
		return "/图 " + rest
	case "/voice":
		if strings.EqualFold(rest, "voices") {
			return "/音色"
		}
		if rest == "" {
			return "/语音"
		}
		return "/语音 " + rest
	case "/cd":
		if rest == "" {
			return "/cd"
		}
		return "/cd " + rest
	case "/search":
		return normalizeSearchCommand(rest)
	default:
		return text
	}
}

func normalizeSearchCommand(rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "/search"
	}
	fields := strings.Fields(rest)
	tail := strings.TrimSpace(strings.TrimPrefix(rest, fields[0]))
	switch strings.ToLower(fields[0]) {
	case "on", "off", "开", "关", "开启", "关闭":
		return "/search " + rest
	case "time", "tr", "时间", "时间范围":
		return "/search time " + tail
	case "list", "列表":
		return "/search list"
	case "source", "源":
		return "/search source " + tail
	default:
		return "/search " + rest
	}
}
