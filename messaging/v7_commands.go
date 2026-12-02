package messaging

import (
	"strconv"
	"strings"
)

func joinV7Command(base, rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return base
	}
	return base + " " + rest
}

// normalizeV7Command maps the user-facing v7 names to the bridge's internal
// command handlers. Unknown names fall back to the legacy normalizer so the
// migration can be staged without breaking internal tooling.
var legacyOnlyCommands = map[string]struct{}{
	"/model": {}, "/persona": {}, "/status": {}, "/sessions": {}, "/resume": {},
	"/jobs": {}, "/cron": {}, "/kb": {}, "/artifacts": {}, "/undo": {}, "/export": {},
	"/search": {}, "/image": {}, "/video": {}, "/cd": {}, "/accounts": {},
	"/设置人设": {}, "/setchar": {}, "/重置人设": {}, "/delchar": {},
	"/换模型": {}, "/模型测试": {},
	"/性格": {}, "/配置": {}, "/会话": {}, "/回到": {}, "/压缩": {},
	"/定时": {}, "/音色": {}, "/说": {}, "/搜源": {}, "/搜": {}, "/图": {},
	"/资料": {}, "/产物": {}, "/撤销": {}, "/导出": {},
}

func (h *Handler) isLegacyBridgeCommand(text string) bool {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") || h.defaultAgentUsesNativeCommands() {
		return false
	}
	command, rest := splitBridgeCommand(trimmed)
	lower := strings.ToLower(command)
	if lower == "/mem" {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return false
		}
		if _, err := strconv.Atoi(rest); err == nil {
			return false
		}
		return true
	}
	if _, ok := legacyOnlyCommands[lower]; !ok {
		return false
	}
	if h.isKnownAgent(h.resolveAlias(strings.TrimPrefix(command, "/"))) {
		return false
	}
	return true
}

func normalizeV7Command(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return trimmed
	}
	command, rest := splitBridgeCommand(trimmed)
	switch strings.ToLower(command) {
	case "/新会话", "/new":
		return "/new"
	case "/继续会话", "/cont":
		if strings.TrimSpace(rest) == "" {
			return "/sessions"
		}
		return "/resume " + strings.TrimSpace(rest)
	case "/人设", "/char":
		if strings.TrimSpace(rest) == "" {
			return "/persona"
		}
		switch strings.ToLower(strings.TrimSpace(rest)) {
		case "清空", "重置", "clear", "reset":
			return "/persona clear"
		}
		return "/persona " + strings.TrimSpace(rest)
	case "/状态", "/stat":
		return "/role"
	case "/记忆", "/mem":
		return joinV7Command("/mem", rest)
	case "/记住", "/note":
		return joinV7Command("/mem add", rest)
	case "/忘记", "/forget":
		return joinV7Command("/mem forget", rest)
	case "/停止", "/stop":
		return "/stop"
	case "/帮助":
		return "/help cn"
	case "/help":
		return "/help"
	case "/模型", "/mod":
		if strings.TrimSpace(rest) == "" {
			return "/model"
		}
		lower := strings.ToLower(strings.TrimSpace(rest))
		if lower == "t" || lower == "test" || lower == "测试" || lower == "-t" {
			return "/model test"
		}
		return "/model " + strings.TrimSpace(rest)
	case "/换声音", "/voice":
		return "/音色"
	case "/配置服务商", "/setup":
		return joinV7Command("/setup", rest)
	case "/搜索", "/web":
		return joinV7Command("/search", rest)
	case "/阅读", "/read":
		return joinV7Command("/read", rest)
	case "/画图", "/img":
		return joinV7Command("/image", rest)
	case "/视频", "/vid":
		return joinV7Command("/video", rest)
	case "/语音", "/say":
		return joinV7Command("/voice", rest)
	case "/提醒", "/rem":
		return joinV7Command("/提醒", rest)
	case "/发我", "/send":
		return "/send"
	case "/发图", "/resend":
		return "/resend"
	case "/复盘", "/rev":
		return joinV7Command("/mem reflect", rest)
	case "/搜索源", "/src":
		return joinV7Command("/search source", rest)
	case "/项目", "/vibe":
		return joinV7Command("/vibe", rest)
	case "/任务", "/job":
		lower := strings.ToLower(strings.TrimSpace(rest))
		if strings.HasPrefix(lower, "cron") || strings.HasPrefix(lower, "定时") {
			tail := strings.TrimSpace(rest)
			tail = strings.TrimSpace(strings.TrimPrefix(tail, "cron"))
			tail = strings.TrimSpace(strings.TrimPrefix(tail, "定时"))
			return joinV7Command("/cron", tail)
		}
		return joinV7Command("/jobs", rest)
	case "/文件", "/file":
		return joinV7Command("/file", rest)
	case "/账号", "/acct":
		return joinV7Command("/accounts", rest)
	case "/用量", "/usage":
		return "/usage"
	case "/磁盘", "/disk":
		return joinV7Command("/disk", rest)
	case "/助手", "/agent":
		return joinV7Command("/agent", rest)
	case "/目录", "/dir":
		return joinV7Command("/cd", rest)
	case "/关系", "/relation":
		return joinV7Command("/relation", rest)
	case "/诊断", "/diag":
		return "/status"
	default:
		return normalizeCanonicalCommand(trimmed)
	}
}
