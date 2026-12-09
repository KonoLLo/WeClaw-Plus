package messaging

import (
	"strings"

	"github.com/fastclaw-ai/weclaw/internal/commandnorm"
)

// readOnlyIntentWords 是同族命令共用的"只看不写"白名单：这些词出现在本该
// 查看现状的命令后面时，必须回到无参只读视图，不能当成新内容落库。
var readOnlyIntentWords = map[string]struct{}{
	"查看": {}, "看看": {}, "详情": {}, "现状": {}, "列表": {}, "看下": {},
	"show": {}, "view": {}, "list": {}, "info": {}, "help": {},
}

func isReadOnlyIntent(word string) bool {
	_, ok := readOnlyIntentWords[strings.ToLower(strings.TrimSpace(word))]
	return ok
}

// legacyOnlyCommands 收列「默认 agent 不支持原生命令时」仍由 legacy 桥处理的命令。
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
	command, _ := commandnorm.Split(trimmed)
	lower := strings.ToLower(command)
	if lower == "/mem" {
		// /mem 是 v7 记忆命令的别名入口，必须交给 handleMemoryCommand，
		// 不能在别名层按"legacy-only"拒掉（P0-cmd：四条记忆命令曾被这里截断）。
		return false
	}
	if _, ok := legacyOnlyCommands[lower]; !ok {
		return false
	}
	if h.isKnownAgent(h.resolveAlias(strings.TrimPrefix(command, "/"))) {
		return false
	}
	return true
}
