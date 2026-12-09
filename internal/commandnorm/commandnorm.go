// Package commandnorm 收口用户可见命令名到桥内命令名的唯一归一链。
//
// messaging 与 ilink 共用这一份别名表：监控层判定 /stop 的中文别名时
// 必须走同一条归一，不得另立常量白名单（阶段①单一权威源口径）。
package commandnorm

import (
	"strings"
	"unicode"
)

func isCommandDelimiter(r rune) bool {
	return unicode.IsSpace(r) || r == '：' || r == ':'
}

// Split 把 "/命令 参数" 拆成命令与去空白后的参数。
func Split(text string) (string, string) {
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
	command, rest := Split(text)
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

func joinV7Command(base, rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return base
	}
	return base + " " + rest
}

// normalizeMemoryV7 把 /mem 子命令收口到记忆解析器认识的唯一形状：
// /记住、/记忆、/忘记，复盘保留 /mem reflect（由 handleReflectCommand 处理）。
func normalizeMemoryV7(rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "/记忆"
	}
	fields := strings.Fields(rest)
	tail := strings.TrimSpace(strings.TrimPrefix(rest, fields[0]))
	switch strings.ToLower(fields[0]) {
	case "add":
		return joinV7Command("/记住", tail)
	case "forget", "delete":
		return joinV7Command("/忘记", tail)
	case "list":
		return joinV7Command("/记忆", tail)
	case "reflect", "复盘":
		return joinV7Command("/mem reflect", tail)
	}
	return joinV7Command("/记忆", rest)
}

// Normalize maps the user-facing v7 names to the bridge's internal command
// handlers. Unknown names fall back to the legacy normalizer so the
// migration can be staged without breaking internal tooling.
func Normalize(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return trimmed
	}
	command, rest := Split(trimmed)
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
		case "重抽":
			return "/persona 重抽"
		case "重抽 确认", "重抽确认":
			return "/persona 重抽 确认"
		}
		return "/persona " + strings.TrimSpace(rest)
	case "/状态", "/stat":
		return "/role"
	case "/记忆", "/mem":
		return normalizeMemoryV7(rest)
	case "/记住", "/note":
		return joinV7Command("/记住", rest)
	case "/忘记", "/forget":
		return joinV7Command("/忘记", rest)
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
