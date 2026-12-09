package messaging

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func (h *Handler) recordChatUsage(userID string, info agent.AgentInfo, input, reply string, report agent.ToolExecutionReport, err error) {
	success := err == nil && strings.TrimSpace(reply) != ""
	h.recordUsageEvent(userID, info.Type, info.Model, "chat", input, reply, report.Requested, report.Failed+report.Blocked, success)
}

func (h *Handler) recordUsageEvent(userID, agentName, model, kind, input, output string, toolCalls, toolFailures int, success bool) {
	if h.usage == nil {
		// P1-62：静默丢弃留一次痕（每个 Handler 一行），屏幕侧由 /usage 明确说未启用。
		h.usageDropLogged.Do(func() {
			log.Printf("[usage] 用量统计器未挂载，同类事件将丢弃（首个 kind=%s user=%s）", kind, userID)
		})
		return
	}
	event := store.UsageEvent{
		UserID: userID, Agent: agentName, Model: model, Kind: kind,
		InputTokens: agent.EstimateTokens(input), OutputTokens: agent.EstimateTokens(output),
		ToolCalls: toolCalls, ToolFailures: toolFailures, Success: success, CreatedAt: time.Now(),
	}
	if err := h.usage.SubmitUsage(event); err != nil {
		log.Printf("[usage] failed to record event: %v", err)
	}
}

func (h *Handler) handleUsageCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/usage" {
		return false
	}
	if h.usage == nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "用量统计尚未启用。", msg.ContextToken, clientID)
		return true
	}
	userID := h.dataUser(msg.FromUserID)
	now := time.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	ranges := []struct {
		label string
		since time.Time
	}{
		{"今天", dayStart},
		{"7天", now.Add(-7 * 24 * time.Hour)},
		{"30天", now.Add(-30 * 24 * time.Hour)},
	}
	lines := []string{"用量统计（Token 为估算值）"}
	var latest store.UsageSummary
	for _, item := range ranges {
		summary, err := h.usage.UsageSummarySince(userID, item.since)
		if err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "读取用量失败："+err.Error(), msg.ContextToken, clientID)
			return true
		}
		if item.label == "30天" {
			latest = summary
		}
		lines = append(lines, fmt.Sprintf("%s：请求 %d，失败 %d，输入 %s，输出 %s，工具 %d/失败 %d",
			item.label, summary.Requests, summary.Failures, formatTokens(summary.InputTokens), formatTokens(summary.OutputTokens), summary.ToolCalls, summary.ToolFailures))
	}
	if len(latest.Models) > 0 {
		lines = append(lines, "按模型（30天）：")
		for i, model := range latest.Models {
			if i >= 5 {
				break
			}
			lines = append(lines, fmt.Sprintf("- %s：请求 %d，失败 %d，输入 %s，输出 %s", model.Model, model.Requests, model.Failures, formatTokens(model.InputTokens), formatTokens(model.OutputTokens)))
		}
	}
	_ = SendMarkdownReply(ctx, client, msg.FromUserID, modJoin(lines), msg.ContextToken, clientID)
	return true
}

func formatTokens(value int) string {
	switch {
	case value >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(value)/1_000_000)
	case value >= 1_000:
		return fmt.Sprintf("%.1fK", float64(value)/1_000)
	default:
		return fmt.Sprint(value)
	}
}
