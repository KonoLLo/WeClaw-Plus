package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
	"github.com/fastclaw-ai/weclaw/internal/workview"
)

func (h *Handler) handleJobsCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/jobs" && !strings.HasPrefix(trimmed, "/jobs ") {
		return false
	}
	userID := h.dataUser(msg.FromUserID)
	if h.taskCenter == nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "任务中心尚未启用。", msg.ContextToken, clientID)
		return true
	}
	arg := strings.TrimSpace(strings.TrimPrefix(trimmed, "/jobs"))
	if arg == "" || strings.EqualFold(arg, "list") {
		h.sendJobsList(ctx, client, msg, clientID)
		return true
	}
	fields := strings.Fields(arg)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "resend") {
		h.resendJob(ctx, client, msg, fields[1], clientID, len(fields) == 3 && strings.EqualFold(fields[2], "confirm"))
		return true
	}
	if len(fields) >= 2 && strings.EqualFold(fields[0], "retry") {
		h.retryJob(ctx, client, msg, fields[1], clientID)
		return true
	}
	if len(fields) >= 2 && strings.EqualFold(fields[0], "stop") {
		task, ok, err := h.taskCenter.Resolve(userID, fields[1])
		if err != nil || !ok {
			_ = SendTextReply(ctx, client, msg.FromUserID, "没找到这个任务。", msg.ContextToken, clientID)
			return true
		}
		if err := h.taskCenter.StopTask(task.ID); err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "停止失败："+err.Error(), msg.ContextToken, clientID)
			return true
		}
		_ = SendTextReply(ctx, client, msg.FromUserID, "已停止任务 "+shortTaskID(task.ID)+"。", msg.ContextToken, clientID)
		return true
	}
	task, ok, err := h.taskCenter.Resolve(userID, fields[0])
	if err != nil || !ok {
		_ = SendTextReply(ctx, client, msg.FromUserID, "没找到这个任务。", msg.ContextToken, clientID)
		return true
	}
	h.sendJobDetail(ctx, client, msg, task, clientID)
	return true
}

// jobStatusView projects only existing status metadata into the pure Work view.
func jobStatusView(task store.Task) workview.StatusView {
	return workview.TaskStatus(task.Status, task.DeliveryStatus)
}

func (h *Handler) sendJobsList(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, clientID string) {
	userID := h.dataUser(msg.FromUserID)
	tasks, err := h.taskCenter.List(userID, 20)
	if err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "读取任务失败："+err.Error(), msg.ContextToken, clientID)
		return
	}
	if len(tasks) == 0 {
		_ = SendTextReply(ctx, client, msg.FromUserID, "还没有后台任务记录。", msg.ContextToken, clientID)
		return
	}
	lines := []string{"后台任务："}
	for _, task := range tasks {
		status := jobStatusView(task)
		line := fmt.Sprintf("%s · %s · %s", shortTaskID(task.ID), task.Label, status.Execution)
		if task.Status == taskStatusRunning || task.Status == taskStatusQueued {
			line += fmt.Sprintf(" · %s", time.Since(task.CreatedAt).Round(time.Second))
		}
		line += " · 回复投递：" + status.Delivery
		lines = append(lines, line)
	}
	lines = append(lines, "查看详情：/任务 <编号>", "补发结果：/任务 resend <编号>", "安全重试：/任务 retry <编号>", "停止任务：/任务 stop <编号>")
	_ = SendMarkdownReply(ctx, client, msg.FromUserID, modJoin(lines), msg.ContextToken, clientID)
}

func (h *Handler) sendJobDetail(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, task store.Task, clientID string) {
	status := jobStatusView(task)
	lines := []string{
		"任务：" + task.Label,
		"编号：" + shortTaskID(task.ID),
		"类型：" + task.Kind,
		"执行状态：" + status.Execution,
		"结果验证：" + status.Verification,
		"创建时间：" + task.CreatedAt.Format("01-02 15:04:05"),
	}
	if task.FinishedAt != nil {
		lines = append(lines, "结束时间："+task.FinishedAt.Format("01-02 15:04:05"))
	}
	if task.Error != "" {
		lines = append(lines, "错误："+task.Error)
	}
	if task.DeliveryStatus == taskDeliveryFailed {
		lines = append(lines, "回复投递："+status.Delivery+"（"+task.DeliveryError+"）", "可用 /任务 resend "+shortTaskID(task.ID)+" 补发未尝试的结果；已确认发送的内容不会重发")
	} else {
		lines = append(lines, "回复投递："+status.Delivery)
	}
	if task.Retryable {
		lines = append(lines, "可用 /任务 retry "+shortTaskID(task.ID)+" 安全重试")
	}
	_ = SendMarkdownReply(ctx, client, msg.FromUserID, modJoin(lines), msg.ContextToken, clientID)
}

func (h *Handler) resendJob(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, id, clientID string, confirmed bool) {
	userID := h.dataUser(msg.FromUserID)
	task, ok, err := h.taskCenter.Resolve(userID, id)
	if err != nil || !ok {
		_ = SendTextReply(ctx, client, msg.FromUserID, "没找到这个任务。", msg.ContextToken, clientID)
		return
	}
	if task.DeliveryStatus == taskDeliverySending {
		_ = SendTextReply(ctx, client, msg.FromUserID, "此任务仍在投递中或等待重启恢复，请不要重复提交。", msg.ContextToken, clientID)
		return
	}
	if task.DeliveryStatus != taskDeliveryFailed && task.DeliveryStatus != taskDeliveryPending {
		_ = SendTextReply(ctx, client, msg.FromUserID, "这个任务没有待补发的结果。", msg.ContextToken, clientID)
		return
	}
	claimed, err := h.taskCenter.ClaimDelivery(userID, task.ID)
	if err != nil || !claimed {
		_ = SendTextReply(ctx, client, msg.FromUserID, "这个任务正在补发或没有待补发结果。", msg.ContextToken, clientID)
		return
	}
	if err := resendTaskResult(ctx, h.taskCenter, client, msg, task, clientID, h.countOutbound, confirmed); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "补发失败："+err.Error(), msg.ContextToken, clientID)
		return
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, "已补发任务 "+shortTaskID(task.ID)+" 的现有结果，未重新执行。", msg.ContextToken, clientID)
}

func (h *Handler) retryJob(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, id, clientID string) {
	userID := h.dataUser(msg.FromUserID)
	task, ok, err := h.taskCenter.Resolve(userID, id)
	if err != nil || !ok {
		_ = SendTextReply(ctx, client, msg.FromUserID, "没找到这个任务。", msg.ContextToken, clientID)
		return
	}
	if task.Status != taskStatusFailed && task.Status != taskStatusInterrupted && task.Status != taskStatusCanceled {
		_ = SendTextReply(ctx, client, msg.FromUserID, "只有失败、中断或已停止的任务可以重试。", msg.ContextToken, clientID)
		return
	}
	if !task.Retryable {
		_ = SendTextReply(ctx, client, msg.FromUserID, "这个任务有副作用或依赖现场环境，不能一键重试；请重新发起并完成必要确认。", msg.ContextToken, clientID)
		return
	}
	claimed, err := h.taskCenter.ClaimRetry(userID, task.ID)
	if err != nil || !claimed {
		_ = SendTextReply(ctx, client, msg.FromUserID, "这个任务已开始重试或不再可重试。", msg.ContextToken, clientID)
		return
	}
	baseCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	retryCtx := context.WithValue(baseCtx, retryTaskIDKey{}, task.ID)
	synthetic := ilink.WeixinMessage{FromUserID: msg.FromUserID, ContextToken: msg.ContextToken}
	safego.SafeGo("jobs_command:retryJob", func() {
		defer cancel()
		defer func() {
			if err := h.taskCenter.FinishRetry(userID, task.ID, taskStatusFailed, fmt.Errorf("重试未创建新任务")); err != nil {
				log.Printf("[tasks] failed to close retry %s: %v", task.ID, err)
			}
		}()
		switch task.Kind {
		case "chat":
			var payload struct {
				Message string `json:"message"`
			}
			if json.Unmarshal([]byte(task.Payload), &payload) != nil || strings.TrimSpace(payload.Message) == "" {
				_ = SendTextReply(retryCtx, client, msg.FromUserID, "重试失败：任务内容已丢失。", msg.ContextToken, clientID)
				return
			}
			h.sendToDefaultAgent(retryCtx, client, synthetic, payload.Message, clientID)
		case "image":
			if !h.AccountPolicy().CanImage() {
				h.replyDisabledFeature(retryCtx, client, synthetic, "生图", clientID)
				return
			}
			if h.imageGen == nil {
				_ = SendTextReply(retryCtx, client, msg.FromUserID, "重试失败：生图功能未启用。", msg.ContextToken, clientID)
				return
			}
			var payload struct {
				Prompt string `json:"prompt"`
				Size   string `json:"size"`
			}
			if json.Unmarshal([]byte(task.Payload), &payload) != nil {
				return
			}
			h.handleImageRequest(retryCtx, client, synthetic, payload.Prompt, payload.Size, clientID)
		case "video":
			if !h.AccountPolicy().CanVideo() {
				h.replyDisabledFeature(retryCtx, client, synthetic, "生视频", clientID)
				return
			}
			if h.videoGen == nil {
				_ = SendTextReply(retryCtx, client, msg.FromUserID, "重试失败：生视频功能未启用。", msg.ContextToken, clientID)
				return
			}
			var payload struct {
				Prompt string `json:"prompt"`
				Size   string `json:"size"`
			}
			if json.Unmarshal([]byte(task.Payload), &payload) != nil {
				return
			}
			h.handleVideoRequest(retryCtx, client, synthetic, payload.Prompt, payload.Size, clientID)
		case "vibe":
			if !h.AccountPolicy().CanVibe() {
				h.replyDisabledFeature(retryCtx, client, synthetic, "Vibe", clientID)
				return
			}
			if h.vibe == nil || h.getDefaultAgent() == nil {
				_ = SendTextReply(retryCtx, client, msg.FromUserID, "重试失败：Vibe 或当前助手不可用。", msg.ContextToken, clientID)
				return
			}
			var payload struct {
				ProjectID string `json:"project_id"`
			}
			if json.Unmarshal([]byte(task.Payload), &payload) != nil || payload.ProjectID == "" {
				return
			}
			h.vibe.RetryProject(retryCtx, client, synthetic, payload.ProjectID, clientID, h.AccountID(), h.getDefaultAgent())
		default:
			_ = SendTextReply(retryCtx, client, msg.FromUserID, "这个任务类型暂不支持自动重试。", msg.ContextToken, clientID)
		}
	})
	_ = SendTextReply(retryCtx, client, msg.FromUserID, "已接受重试，正在创建新任务。", msg.ContextToken, clientID)
}
