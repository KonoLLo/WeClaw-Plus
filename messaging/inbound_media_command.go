package messaging

import (
	"context"
	"strings"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func (h *Handler) handleInboundMediaCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/resend" {
		return false
	}
	record, ok := latestInboundMedia(client.BotID(), msg.FromUserID, inboundMediaResendWindow)
	if !ok || strings.TrimSpace(record.MediaPath) == "" {
		_ = SendTextReply(ctx, client, msg.FromUserID, "没有可重发的图片。", msg.ContextToken, clientID)
		return true
	}
	root := h.mediaSaveDir()
	if err := SendMediaFromPathWithin(ctx, client, msg.FromUserID, record.MediaPath, []string{root}, msg.ContextToken); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "图片重发失败："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, "已重发最近一张图片。", msg.ContextToken, clientID)
	return true
}
