package messaging

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
)

const localOpsToolHint = "\n\n【本轮必须实际调用 server_shell 获取真实输出；回答时用「执行命令」「输出结果」两个小标题分段；没有真实结果不得下结论，也不要把命令贴成结果。】"

type shellToolReporter interface {
	TakeToolReport(conversationID string) (agent.ToolExecutionReport, bool)
}

// rerunLocalOps 用独立会话让模型带工具重跑一次，并以“真实执行过 server_shell”为准。
func (h *Handler) rerunLocalOps(ctx context.Context, ag agent.Agent, userID, question string) (string, bool) {
	reporter, ok := ag.(shellToolReporter)
	if !ok {
		return "", false
	}
	conv := userID + "#opcheck"
	msg := fmt.Sprintf("用户要求查看本机状态。原始问题：%s\n请实际调用 server_shell 执行，再依据真实输出给结论；不要贴命令当结果、不要编造。只输出最终回复。", truncateRunes(strings.TrimSpace(question), 120))
	rctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	out, err := ag.Chat(rctx, conv, msg)
	report, _ := reporter.TakeToolReport(conv)
	if err != nil || strings.TrimSpace(out) == "" {
		return "", false
	}
	if report.ForTool("server_shell").Executed == 0 {
		log.Printf("[ops] rerun for %s still made no real shell call", userID)
		return "", false
	}
	return strings.TrimSpace(out), true
}
