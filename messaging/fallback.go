package messaging

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

func buildFallbackPrompt(fallbackErr *agent.FallbackRequiredError) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "主模型 %s 暂时不可用：%v\n\n", fallbackErr.Primary, fallbackErr.Cause)
	if fallbackErr.RetryAfter > 0 {
		fmt.Fprintf(&builder, "建议 %.0f 秒后再试。\n\n", fallbackErr.RetryAfter.Seconds())
	}
	if len(fallbackErr.Fallbacks) > 0 {
		fmt.Fprintf(&builder, "可用备用模型：%s\n\n", strings.Join(fallbackErr.Fallbacks, "、"))
	}
	builder.WriteString("回复 /retry 重试当前模型；/switch <名称> 临时切换；/cancel 取消。审批 5 分钟有效。")
	return builder.String()
}

func (h *Handler) handleFallbackCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	choice, target := "", ""
	switch {
	case trimmed == "/retry":
		choice = "retry"
	case trimmed == "/cancel":
		choice = "cancel"
	case strings.HasPrefix(trimmed, "/switch "):
		choice = "switch"
		target = strings.TrimSpace(strings.TrimPrefix(trimmed, "/switch "))
	default:
		return false
	}

	ag := h.getDefaultAgent()
	resolver, ok := ag.(interface {
		ResolveFallback(context.Context, string, string, string) (string, error)
	})
	if !ok {
		_ = SendTextReply(ctx, client, msg.FromUserID, "当前助手不支持模型降级审批。", msg.ContextToken, clientID)
		return true
	}
	userID := h.dataUser(msg.FromUserID)
	_, stagedBefore, hadBefore := agent.PeekShellPending(userID)
	reply, err := resolver.ResolveFallback(ctx, userID, choice, target)
	if err != nil {
		var fallbackErr *agent.FallbackRequiredError
		if errors.As(err, &fallbackErr) {
			_ = SendTextReply(ctx, client, msg.FromUserID, buildFallbackPrompt(fallbackErr), msg.ContextToken, clientID)
			return true
		}
		log.Printf("[fallback] resolve failed for %s: %v", msg.FromUserID, err)
		_ = SendTextReply(ctx, client, msg.FromUserID, "处理失败："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	reply, officePaths, _ := h.finalizeAgentReply(ag, userID, reply, hadBefore, stagedBefore)
	if strings.TrimSpace(reply) != "" {
		_ = SendTextReply(ctx, client, msg.FromUserID, reply, msg.ContextToken, clientID)
	}
	for _, path := range officePaths {
		if strings.TrimSpace(path) != "" {
			_ = SendMediaFromPath(ctx, client, msg.FromUserID, path, msg.ContextToken)
		}
	}
	return true
}
