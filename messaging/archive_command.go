package messaging

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

const archiveConfirmPhrase = "确认删除原话"

type archivePendingAction struct {
	keyword  string
	purgeAll bool
	expires  time.Time
}

// SetArchiveEnabled toggles chat body archiving at runtime.
func (h *Handler) SetArchiveEnabled(enabled bool) { h.archiveEnabled.Store(enabled) }

// ArchiveEnabled reports whether new chat turns are archived.
func (h *Handler) ArchiveEnabled() bool { return h.archiveEnabled.Load() }

// handleArchiveCommand serves /archive stats|on|off|forget|purge.
func (h *Handler) handleArchiveCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/archive" && !strings.HasPrefix(trimmed, "/archive ") {
		return false
	}
	arg := strings.TrimSpace(strings.TrimPrefix(trimmed, "/archive"))
	lower := strings.ToLower(arg)
	userID := h.dataUser(msg.FromUserID)
	reply := ""
	switch {
	case arg == "", lower == "stats", arg == "状态":
		reply = h.archiveStatsReply(userID)
	case lower == "on", arg == "开", arg == "开启":
		h.SetArchiveEnabled(true)
		reply = "原话档案已开启：后续对话正文会写入档案库，可用 recall_chat 检索。"
	case lower == "off", arg == "关", arg == "关闭":
		h.SetArchiveEnabled(false)
		reply = "原话档案已关闭：不再写入新对话，已有记录保留。"
	case strings.HasPrefix(lower, "forget"), strings.HasPrefix(arg, "忘记"):
		keyword := strings.TrimSpace(strings.TrimPrefix(arg, "忘记"))
		if keyword == "" {
			keyword = strings.TrimSpace(arg[len("forget"):])
		}
		reply = h.stageArchiveDeletion(userID, keyword, false)
	case lower == "purge", arg == "清空":
		reply = h.stageArchiveDeletion(userID, "", true)
	default:
		reply = "用法：/archive 查看状态；/archive on|off 开关归档；/archive forget <关键词> 删除原话；/archive purge 清空原话。"
	}
	h.sendBridgeText(ctx, client, msg, reply, clientID)
	return true
}

func (h *Handler) archiveStatsReply(userID string) string {
	if h.usage == nil {
		return "原话档案库未启用。"
	}
	rows, bytes, err := h.usage.ArchiveStats(h.AccountID())
	if err != nil {
		return "读取档案统计失败：" + err.Error()
	}
	state := "开启"
	if !h.ArchiveEnabled() {
		state = "已关闭"
	}
	total, _ := h.usage.DatabaseBytes()
	reply := fmt.Sprintf("原话档案：%s\n\n记录：%d 条\n原话占用：%.1f KB\n数据库总占用：%.1f MB",
		state, rows, float64(bytes)/1024, float64(total)/(1<<20))
	if total > 5<<30 {
		reply += "\n\n⚠ 数据库已超过 5GB，建议检查冷存与清理策略。"
	}
	return reply
}

func (h *Handler) stageArchiveDeletion(userID, keyword string, purgeAll bool) string {
	if h.usage == nil {
		return "原话档案库未启用。"
	}
	if !purgeAll {
		keyword = strings.TrimSpace(keyword)
		if keyword == "" {
			return "用法：/archive forget <关键词>，将删除包含该关键词的原话。"
		}
	}
	accountID, err := store.ScopedAccountID(userID)
	if err != nil {
		return "删除失败：" + err.Error()
	}
	rows, err := h.usage.ListArchiveForDelete(accountID, userID, keyword, purgeAll)
	if err != nil {
		return "删除失败：" + err.Error()
	}
	if len(rows) == 0 {
		if purgeAll {
			return "你的原话档案已经是空的。"
		}
		return fmt.Sprintf("没有找到包含「%s」的原话。", keyword)
	}
	h.archivePending.Store(userID, archivePendingAction{keyword: keyword, purgeAll: purgeAll, expires: time.Now().Add(5 * time.Minute)})
	if purgeAll {
		return fmt.Sprintf("将清空你的全部原话（%d 条），此操作不可恢复。回复「%s」执行。", len(rows), archiveConfirmPhrase)
	}
	return fmt.Sprintf("将删除 %d 条包含「%s」的原话，此操作不可恢复。回复「%s」执行。", len(rows), keyword, archiveConfirmPhrase)
}

// handleArchiveConfirm consumes the two-step deletion confirmation. It runs
// after the shell confirmation gate so a staged shell command keeps priority.
func (h *Handler) handleArchiveConfirm(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if strings.TrimSpace(trimmed) != archiveConfirmPhrase {
		return false
	}
	userID := h.dataUser(msg.FromUserID)
	value, ok := h.archivePending.Load(userID)
	if !ok {
		return false
	}
	h.archivePending.Delete(userID)
	action := value.(archivePendingAction)
	if time.Now().After(action.expires) {
		h.sendBridgeText(ctx, client, msg, "删除确认已过期，请重新发送 /archive forget 或 /archive purge。", clientID)
		return true
	}
	accountID, err := store.ScopedAccountID(userID)
	if err != nil {
		h.sendBridgeText(ctx, client, msg, "删除失败："+err.Error(), clientID)
		return true
	}
	rows, err := h.usage.ListArchiveForDelete(accountID, userID, action.keyword, action.purgeAll)
	if err != nil {
		h.sendBridgeText(ctx, client, msg, "删除失败："+err.Error(), clientID)
		return true
	}
	deleted := 0
	for _, row := range rows {
		coldText := ""
		if row.IsCold {
			if text, readErr := readColdArchive(row.ColdFilePath); readErr == nil {
				coldText = text
			}
		}
		if err := h.usage.DeleteArchiveRow(row.ID, coldText); err != nil {
			log.Printf("[archive] delete row %d failed: %v", row.ID, err)
			continue
		}
		if row.IsCold && row.ColdFilePath != "" {
			_ = os.Remove(row.ColdFilePath)
		}
		deleted++
	}
	h.sendBridgeText(ctx, client, msg, fmt.Sprintf("已删除 %d 条原话。", deleted), clientID)
	return true
}
