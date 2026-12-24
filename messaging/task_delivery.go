package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	taskDeliveryPending = "pending"
	taskDeliverySent    = "sent"
	taskDeliveryFailed  = "failed"
	taskDeliverySending = "sending"
	taskPartSent        = "sent"
	taskPartUncertain   = "uncertain"
)

type taskDeliveryResult struct {
	Text        string   `json:"text,omitempty"`
	MediaURL    string   `json:"media_url,omitempty"`
	MediaPath   string   `json:"media_path,omitempty"`
	Attachments []string `json:"attachments,omitempty"`
	ImageURLs   []string `json:"image_urls,omitempty"`
	// Indexed in the same order as deliverTaskResultParts. A nil ledger is
	// a legacy record with no evidence about individual delivery outcomes.
	PartStates []string `json:"delivery_parts"`
}

func (r taskDeliveryResult) partCount() int {
	n := len(r.Attachments) + len(r.ImageURLs)
	if r.MediaURL != "" || r.MediaPath != "" {
		n++
	}
	if r.Text != "" {
		n++
	}
	return n
}

func (r taskDeliveryResult) validateLedger() error {
	if len(r.PartStates) != r.partCount() {
		return fmt.Errorf("任务结果投递记录已损坏")
	}
	for _, state := range r.PartStates {
		if state != "" && state != taskPartSent && state != taskPartUncertain {
			return fmt.Errorf("任务结果投递记录已损坏")
		}
	}
	return nil
}

func deliverTaskResult(ctx context.Context, center *TaskCenter, client *ilink.Client, toUserID, contextToken, clientID, userID, taskID string, result taskDeliveryResult, count func(string)) error {
	if center != nil && taskID != "" {
		result.PartStates = make([]string, result.partCount())
		payload, _ := json.Marshal(result)
		claimed, err := center.StartDelivery(userID, taskID, string(payload))
		if err != nil {
			return err
		}
		if !claimed {
			return fmt.Errorf("任务结果已有投递记录，请查看任务状态")
		}
	}
	return deliverTaskResultPayload(ctx, center, client, toUserID, contextToken, clientID, userID, taskID, result, count, false)
}

// countDeliveryOutbound 是投递链唯一的计数入口。count=nil 不是"未启用"，
// 而是装配漏接；静默跳过会让 account_counters 整体归零且无迹可查，所以必须留痕。
func countDeliveryOutbound(count func(string), kind string) {
	if count == nil {
		log.Printf("[delivery] outbound counter callback is nil (kind=%s): delivery path assembled without counter", kind)
		return
	}
	count(kind)
}

// deliverTaskResultPayload saves each attempt before sending and records a
// confirmed successful response before the next part. A transport or process
// failure can leave an uncertain result; never infer non-delivery from it.
func deliverTaskResultPayload(ctx context.Context, center *TaskCenter, client *ilink.Client, toUserID, contextToken, clientID, userID, taskID string, result taskDeliveryResult, count func(string), confirmed bool) error {
	tracked := center != nil && taskID != ""
	persist := func(status, message string) error {
		payload, _ := json.Marshal(result)
		return center.SetDelivery(userID, taskID, status, string(payload), message)
	}
	partIndex := 0
	var persistErr error
	runPart := func(send func() error) error {
		if !tracked {
			return send()
		}
		i := partIndex
		partIndex++
		if persistErr != nil {
			return persistErr
		}
		switch result.PartStates[i] {
		case taskPartSent:
			return nil
		case taskPartUncertain:
			if !confirmed {
				return fmt.Errorf("投递结果未确认；请先核对微信记录，确认未收到后再使用 /任务 resend <编号> confirm")
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		previous := result.PartStates[i]
		result.PartStates[i] = taskPartUncertain
		if err := persist(taskDeliverySending, ""); err != nil {
			// No send was invoked, so the prior state remains accurate.
			result.PartStates[i] = previous
			persistErr = err
			return err
		}
		if err := send(); err != nil {
			return err
		}
		result.PartStates[i] = taskPartSent
		if err := persist(taskDeliverySending, ""); err != nil {
			persistErr = err
			return err
		}
		return nil
	}
	if tracked {
		if err := result.validateLedger(); err != nil {
			return err
		}
	}
	sendErr := deliverTaskResultParts(result,
		func() error {
			return runPart(func() error {
				if err := SendTextReply(ctx, client, toUserID, sanitizeUserReply(result.Text), contextToken, clientID); err != nil {
					return err
				}
				countDeliveryOutbound(count, "text")
				return nil
			})
		},
		func(path string) error {
			return runPart(func() error {
				if err := SendMediaFromPath(ctx, client, toUserID, path, contextToken); err != nil {
					return err
				}
				countDeliveryOutbound(count, outboundMediaKind(path))
				return nil
			})
		},
		func(url string) error {
			return runPart(func() error {
				if err := SendMediaFromURL(ctx, client, toUserID, url, contextToken); err != nil {
					return err
				}
				countDeliveryOutbound(count, outboundMediaKind(url))
				return nil
			})
		},
	)
	if tracked {
		status, deliveryErr := taskDeliverySent, ""
		if sendErr != nil {
			status, deliveryErr = taskDeliveryFailed, sendErr.Error()
		}
		if err := persist(status, deliveryErr); err != nil {
			return errors.Join(sendErr, fmt.Errorf("保存任务投递状态失败：%w", err))
		}
	}
	return sendErr
}

func deliverTaskResultParts(result taskDeliveryResult, sendText func() error, sendPath func(string) error, sendURL func(string) error) error {
	var failures []error
	for i, path := range result.Attachments {
		if err := sendPath(path); err != nil {
			failures = append(failures, fmt.Errorf("附件%d：%w", i+1, err))
		}
	}
	for i, imageURL := range result.ImageURLs {
		if err := sendURL(imageURL); err != nil {
			failures = append(failures, fmt.Errorf("图片%d：%w", i+1, err))
		}
	}
	if result.MediaURL != "" {
		if err := sendURL(result.MediaURL); err != nil {
			failures = append(failures, fmt.Errorf("媒体：%w", err))
		}
	} else if result.MediaPath != "" {
		if err := sendPath(result.MediaPath); err != nil {
			failures = append(failures, fmt.Errorf("媒体：%w", err))
		}
	}
	if result.Text != "" {
		if err := sendText(); err != nil {
			failures = append(failures, fmt.Errorf("文本：%w", err))
		}
	}
	if len(failures) == 0 {
		return nil
	}
	messages := make([]string, 0, len(failures))
	for _, failure := range failures {
		messages = append(messages, failure.Error())
	}
	return errors.New(strings.Join(messages, "；"))
}

func (h *Handler) deliverChatTaskResult(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, agentName, reply, clientID, taskID string) {
	fallbackUsed := false
	if strings.TrimSpace(reply) == "" {
		reply = h.emptyReplyFallback(ctx, client, msg)
		fallbackUsed = true
	}
	if taskID == "" || h.taskCenter == nil {
		if err := h.sendReplyWithMedia(ctx, client, msg, agentName, reply, clientID); err != nil && fallbackUsed {
			h.enqueueRetryOnSendFailure(client.BotID(), msg.FromUserID, "deliver_chat_task_result")
		}
		return
	}
	userID := h.dataUser(msg.FromUserID)
	roots := h.allowedAttachmentRoots(agentName, userID)
	attachments := make([]string, 0)
	for _, path := range extractLocalAttachmentPaths(reply) {
		if isAllowedAttachmentPath(path, roots) {
			attachments = append(attachments, path)
		}
	}
	reply = rewriteReplyWithAttachmentResults(reply, attachments, nil)
	if err := deliverTaskResult(ctx, h.taskCenter, client, msg.FromUserID, msg.ContextToken, clientID, userID, taskID, taskDeliveryResult{
		Text: reply, Attachments: attachments, ImageURLs: ExtractImageURLs(reply),
	}, h.countOutbound); err != nil {
		log.Printf("[handler] chat result delivery failed for %s: %v", msg.FromUserID, err)
		if fallbackUsed {
			h.enqueueRetryOnSendFailure(client.BotID(), msg.FromUserID, "deliver_chat_task_result")
		}
		_ = SendTextReply(ctx, client, msg.FromUserID, "结果未全部投递，可用 /任务 查看或补发。", msg.ContextToken, clientID)
	}
}

// enqueueRetryOnSendFailure 只在兜底句本身没送到屏幕时入队，
// 保证"即时成功⇒不入队"，消掉下一次开口时的同义双发（D-2）。
func (h *Handler) enqueueRetryOnSendFailure(botID, toUserID, stage string) {
	if qerr := EnqueuePendingNotification(botID, toUserID, agentRetryQueueText); qerr != nil {
		log.Printf("[fallback] enqueue failed stage=%s account_id=%d user=%s: %v", stage, h.AccountID(), toUserID, qerr)
	}
}

func resendTaskResult(ctx context.Context, center *TaskCenter, client *ilink.Client, msg ilink.WeixinMessage, task store.Task, clientID string, count func(string), confirmed bool) error {
	// Refresh after claiming, not from a potentially stale list/detail read.
	latest, ok, err := center.Get(task.UserID, task.ID)
	if err != nil {
		return err
	}
	if !ok || latest.DeliveryStatus != taskDeliverySending {
		return fmt.Errorf("任务投递记录已变化，请重新查看")
	}
	task = latest
	fail := func(message string) error {
		err := center.SetDelivery(task.UserID, task.ID, taskDeliveryFailed, task.Result, message)
		return errors.Join(errors.New(message), err)
	}
	var result taskDeliveryResult
	if err := json.Unmarshal([]byte(task.Result), &result); err != nil || result.partCount() == 0 {
		return fail("任务结果已损坏或为空，无法补发")
	}
	if result.PartStates == nil {
		if !confirmed {
			return fail("旧任务没有逐项投递记录，可能重复；请先核对微信记录，确认未收到后再使用 /任务 resend <编号> confirm")
		}
		result.PartStates = make([]string, result.partCount())
		// Prior legacy attempts are unknown, not known unsent.
		for i := range result.PartStates {
			result.PartStates[i] = taskPartUncertain
		}
	}
	if err := result.validateLedger(); err != nil {
		return fail(err.Error())
	}
	return deliverTaskResultPayload(ctx, center, client, msg.FromUserID, msg.ContextToken, clientID, task.UserID, task.ID, result, count, confirmed)
}
