package messaging

import (
	"context"
	"log"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func (h *Handler) handleContextCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	userID := h.dataUser(msg.FromUserID)
	switch trimmed {
	case "/context":
		ag := h.getDefaultAgent()
		if ag == nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "当前没有可用的助手。", msg.ContextToken, clientID)
			return true
		}
		status, ok := ag.(interface{ ContextStatus(string) string })
		if !ok {
			_ = SendTextReply(ctx, client, msg.FromUserID, "当前助手不支持上下文统计。", msg.ContextToken, clientID)
			return true
		}
		_ = SendTextReply(ctx, client, msg.FromUserID, status.ContextStatus(userID), msg.ContextToken, clientID)
		return true
	case "/compact":
		ag := h.getDefaultAgent()
		if ag == nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "当前没有可用的助手。", msg.ContextToken, clientID)
			return true
		}
		compactor, ok := ag.(interface {
			CompactNow(context.Context, string) error
		})
		if !ok {
			_ = SendTextReply(ctx, client, msg.FromUserID, "当前助手不支持手动压缩。", msg.ContextToken, clientID)
			return true
		}
		if err := compactor.CompactNow(ctx, userID); err != nil {
			log.Printf("[context] manual compaction failed for %s: %v", msg.FromUserID, err)
			_ = SendTextReply(ctx, client, msg.FromUserID, "压缩失败："+err.Error(), msg.ContextToken, clientID)
			return true
		}
		_ = SendTextReply(ctx, client, msg.FromUserID, "已压缩早期对话，最近消息保持不变。", msg.ContextToken, clientID)
		return true
	default:
		return false
	}
}
