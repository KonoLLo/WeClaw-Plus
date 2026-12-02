package messaging

import (
	"context"
	"strings"

	"github.com/fastclaw-ai/weclaw/ilink"
)

const (
	unknownCommandReply  = "命令不存在，请用 /help 查看命令表。"
	featureDisabledReply = "功能未开启，请联系管理员开启对应功能后使用此命令。"
)

func (h *Handler) shouldRejectUnknownSlash(trimmed string, agentNames []string) bool {
	if !strings.HasPrefix(trimmed, "/") {
		return false
	}
	// Hermes owns its native slash commands; let them pass through.
	if h.defaultAgentUsesNativeCommands() {
		return false
	}
	for _, name := range agentNames {
		if h.isKnownAgent(name) {
			return false
		}
	}
	return true
}

func (h *Handler) replyUnknownCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID string) {
	_ = SendTextReply(ctx, client, msg.FromUserID, unknownCommandReply, msg.ContextToken, clientID)
}
