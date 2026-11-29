package messaging

import (
	"context"
	"strings"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func (h *Handler) handlePersonaCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, text, clientID string) bool {
	if text != "/persona" && !strings.HasPrefix(text, "/persona ") {
		return false
	}
	h.mu.RLock()
	getPersona, savePersona := h.getPersona, h.savePersona
	h.mu.RUnlock()
	if getPersona == nil || savePersona == nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "当前账号未启用性格设置。", msg.ContextToken, clientID)
		return true
	}

	rest := strings.TrimSpace(strings.TrimPrefix(text, "/persona"))
	if rest == "" {
		persona := strings.TrimSpace(getPersona())
		if persona == "" {
			persona = "（空，使用模型默认风格）"
		}
		_ = SendTextReply(ctx, client, msg.FromUserID, "当前账号性格：\n"+persona, msg.ContextToken, clientID)
		return true
	}
	if rest == "set" {
		_ = SendTextReply(ctx, client, msg.FromUserID, "用法：/persona <性格描述>；查看用 /persona；清空用 /persona clear", msg.ContextToken, clientID)
		return true
	}
	if rest == "clear" || rest == "reset" {
		rest = ""
	} else if strings.HasPrefix(rest, "set ") {
		rest = strings.TrimSpace(strings.TrimPrefix(rest, "set "))
	}
	if runes := []rune(rest); len(runes) > 2000 {
		_ = SendTextReply(ctx, client, msg.FromUserID, "性格描述不能超过 2000 字。", msg.ContextToken, clientID)
		return true
	}
	if err := savePersona(rest); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "保存性格失败："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	h.RefreshAgents()
	if rest == "" {
		_ = SendTextReply(ctx, client, msg.FromUserID, "已清空账号性格，后续使用模型默认风格。", msg.ContextToken, clientID)
	} else {
		_ = SendTextReply(ctx, client, msg.FromUserID, "账号性格已更新，下一条消息开始生效。", msg.ContextToken, clientID)
	}
	return true
}
