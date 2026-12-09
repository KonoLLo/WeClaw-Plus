package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func (h *Handler) handleUndoCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/undo" && !strings.HasPrefix(trimmed, "/undo ") {
		return false
	}
	if h.checkpoints == nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "检查点功能尚未启用。", msg.ContextToken, clientID)
		return true
	}
	userID := h.dataUser(msg.FromUserID)
	root, err := h.checkpointRoot(ctx, userID)
	if err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "找不到可恢复的 Vibe 项目："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	arg := strings.TrimSpace(strings.TrimPrefix(trimmed, "/undo"))
	if arg == "create" || strings.HasPrefix(arg, "create ") {
		label := strings.TrimSpace(strings.TrimPrefix(arg, "create"))
		if label == "" {
			label = "手动检查点"
		}
		checkpoint, err := h.checkpoints.Create(ctx, userID, root, label, false)
		if err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "创建检查点失败："+err.Error(), msg.ContextToken, clientID)
			return true
		}
		_ = SendTextReply(ctx, client, msg.FromUserID, "已创建检查点 "+shortTaskID(checkpoint.ID)+"。", msg.ContextToken, clientID)
		return true
	}
	if arg == "list" {
		h.sendCheckpointList(ctx, client, msg, root, clientID)
		return true
	}
	var target store.Checkpoint
	var ok bool
	if arg == "" {
		items, err := h.checkpoints.List(userID, root, 1)
		if err != nil || len(items) == 0 {
			_ = SendTextReply(ctx, client, msg.FromUserID, "还没有可恢复的检查点。", msg.ContextToken, clientID)
			return true
		}
		target, ok = items[0], true
	} else {
		target, ok, err = h.checkpoints.Resolve(userID, root, arg)
		if err != nil || !ok {
			_ = SendTextReply(ctx, client, msg.FromUserID, "没找到这个检查点。", msg.ContextToken, clientID)
			return true
		}
	}
	if _, err := h.checkpoints.CreatePreserving(ctx, userID, root, "恢复前", target.ID, false); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "无法创建恢复前检查点，已取消恢复："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	if err := h.checkpoints.Restore(ctx, target); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "恢复失败："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, fmt.Sprintf("已恢复到检查点 %s（%s）。", shortTaskID(target.ID), target.Label), msg.ContextToken, clientID)
	return true
}

func (h *Handler) checkpointRoot(ctx context.Context, userID string) (string, error) {
	if h.vibe != nil {
		if task := h.vibe.currentTask(userID); task != nil {
			task.mu.Lock()
			status := task.meta.Status
			root := task.meta.WorkDir
			task.mu.Unlock()
			if status == "executing" || status == "verifying" {
				return "", fmt.Errorf("Vibe 任务运行中，请先停止或等待完成")
			}
			if root != "" {
				return root, nil
			}
		}
		var latest string
		var latestAt time.Time
		for _, dir := range h.vibe.projectDirs(userID) {
			data, err := readVibeProjectFile(dir)
			if err != nil {
				continue
			}
			var meta vibeProjectMeta
			if json.Unmarshal(data, &meta) == nil && meta.UpdatedAt.After(latestAt) {
				latest, latestAt = dir, meta.UpdatedAt
			}
		}
		if latest != "" {
			return latest, nil
		}
	}
	return "", fmt.Errorf("没有可恢复的 Vibe 项目")
}

func (h *Handler) sendCheckpointList(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, root, clientID string) {
	items, err := h.checkpoints.List(h.dataUser(msg.FromUserID), root, 20)
	if err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "读取检查点失败："+err.Error(), msg.ContextToken, clientID)
		return
	}
	if len(items) == 0 {
		_ = SendTextReply(ctx, client, msg.FromUserID, "还没有检查点。", msg.ContextToken, clientID)
		return
	}
	lines := []string{"检查点："}
	for _, item := range items {
		kind := "文件快照"
		if item.Kind == "git" {
			kind = "Git"
		}
		lines = append(lines, fmt.Sprintf("%s · %s · %s", shortTaskID(item.ID), item.CreatedAt.Format("01-02 15:04"), item.Label+"（"+kind+"）"))
	}
	if h.AccountPolicy().Admin {
		lines = append(lines, "恢复：/文件 撤销 <编号>", "创建：/文件 撤销 create <名称>")
	}
	_ = SendMarkdownReply(ctx, client, msg.FromUserID, modJoin(lines), msg.ContextToken, clientID)
}
