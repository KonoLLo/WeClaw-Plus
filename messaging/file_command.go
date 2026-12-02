package messaging

import (
	"context"
	"strings"

	"github.com/fastclaw-ai/weclaw/ilink"
)

func (h *Handler) handleFileCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/file" && !strings.HasPrefix(trimmed, "/file ") {
		return false
	}
	if !h.AccountPolicy().Admin {
		_ = SendTextReply(ctx, client, msg.FromUserID, "只有管理员可以使用 /文件。", msg.ContextToken, clientID)
		return true
	}
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "/file"))
	if rest == "" {
		_ = SendTextReply(ctx, client, msg.FromUserID, "用法：/文件 export word|excel、/文件 资料 add|search|list|delete、/文件 产物、/文件 撤销", msg.ContextToken, clientID)
		return true
	}
	fields := strings.Fields(rest)
	sub := strings.ToLower(fields[0])
	body := strings.TrimSpace(strings.TrimPrefix(rest, fields[0]))
	switch sub {
	case "export", "导出":
		return h.handleExportCommand(ctx, client, msg, "/导出 "+body, clientID)
	case "kb", "资料":
		return h.handleKnowledgeCommand(ctx, client, msg, "/kb "+body, clientID)
	case "artifacts", "产物":
		return h.handleArtifactsCommand(ctx, client, msg, "/artifacts "+body, clientID)
	case "undo", "撤销":
		return h.handleUndoCommand(ctx, client, msg, "/undo "+body, clientID)
	default:
		_ = SendTextReply(ctx, client, msg.FromUserID, "用法：/文件 export word|excel、/文件 资料 add|search|list|delete、/文件 产物、/文件 撤销", msg.ContextToken, clientID)
		return true
	}
}
