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
)

type taskDeliveryResult struct {
	Text        string   `json:"text,omitempty"`
	MediaURL    string   `json:"media_url,omitempty"`
	MediaPath   string   `json:"media_path,omitempty"`
	Attachments []string `json:"attachments,omitempty"`
	ImageURLs   []string `json:"image_urls,omitempty"`
}

func deliverTaskResult(ctx context.Context, center *TaskCenter, client *ilink.Client, toUserID, contextToken, clientID, userID, taskID string, result taskDeliveryResult, count func(string)) error {
	payload, _ := json.Marshal(result)
	if center != nil && taskID != "" {
		if err := center.SetDelivery(userID, taskID, taskDeliveryPending, string(payload), ""); err != nil {
			return err
		}
	}
	return deliverTaskResultPayload(ctx, center, client, toUserID, contextToken, clientID, userID, taskID, result, count)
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

func deliverTaskResultPayload(ctx context.Context, center *TaskCenter, client *ilink.Client, toUserID, contextToken, clientID, userID, taskID string, result taskDeliveryResult, count func(string)) error {
	payload, _ := json.Marshal(result)
	sendErr := deliverTaskResultParts(result,
		func() error {
			if err := SendTextReply(ctx, client, toUserID, sanitizeUserReply(result.Text), contextToken, clientID); err != nil {
				return err
			}
			countDeliveryOutbound(count, "text")
			return nil
		},
		func(path string) error {
			if err := SendMediaFromPath(ctx, client, toUserID, path, contextToken); err != nil {
				return err
			}
			countDeliveryOutbound(count, outboundMediaKind(path))
			return nil
		},
		func(url string) error {
			if err := SendMediaFromURL(ctx, client, toUserID, url, contextToken); err != nil {
				return err
			}
			countDeliveryOutbound(count, outboundMediaKind(url))
			return nil
		},
	)
	if center != nil && taskID != "" {
		status, deliveryErr := taskDeliverySent, ""
		if sendErr != nil {
			status, deliveryErr = taskDeliveryFailed, sendErr.Error()
		}
		if err := center.SetDelivery(userID, taskID, status, string(payload), deliveryErr); err != nil {
			// The message already went out; a failed status write must not leave
			// the record in "sending", where it can be claimed and sent again.
			log.Printf("[delivery] failed to record delivery status for task %s: %v", taskID, err)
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

func resendTaskResult(ctx context.Context, center *TaskCenter, client *ilink.Client, msg ilink.WeixinMessage, task store.Task, clientID string, count func(string)) error {
	var result taskDeliveryResult
	if err := json.Unmarshal([]byte(task.Result), &result); err != nil {
		return fmt.Errorf("任务结果已损坏，无法补发")
	}
	return deliverTaskResultPayload(ctx, center, client, msg.FromUserID, msg.ContextToken, clientID, task.UserID, task.ID, result, count)
}
