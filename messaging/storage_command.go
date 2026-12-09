package messaging

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/storage"
)

func (h *Handler) handleDiskCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/disk" && !strings.HasPrefix(trimmed, "/disk ") {
		return false
	}
	manager := h.StorageManager()
	if manager == nil || h.accountStore == nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "磁盘管理未启用。", msg.ContextToken, clientID)
		return true
	}
	fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(trimmed, "/disk")))
	if len(fields) == 0 {
		h.sendDiskUsage(ctx, client, msg, manager, h.AccountID(), clientID)
		return true
	}
	if len(fields) != 3 || fields[0] != "quota" {
		_ = SendTextReply(ctx, client, msg.FromUserID, "用法：/disk 查看用量；/disk quota <账号编号> <MB> 调整配额（0 恢复默认）。", msg.ContextToken, clientID)
		return true
	}
	if !h.AccountPolicy().Admin || !h.isAccountOwner(h.accountStore, msg.FromUserID) {
		_ = SendTextReply(ctx, client, msg.FromUserID, "只有当前管理员账号的绑定微信用户可以调整配额。", msg.ContextToken, clientID)
		return true
	}
	id, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || id <= 0 {
		_ = SendTextReply(ctx, client, msg.FromUserID, "账号编号无效。", msg.ContextToken, clientID)
		return true
	}
	megabytes, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || megabytes < 0 || megabytes > (1<<63-1)/(1<<20) {
		_ = SendTextReply(ctx, client, msg.FromUserID, "配额必须是非负 MB 整数。", msg.ContextToken, clientID)
		return true
	}
	if err := h.accountStore.SetStorageQuota(id, megabytes*(1<<20)); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "配额保存失败："+err.Error(), msg.ContextToken, clientID)
		return true
	}
	if runtime.GOOS == "linux" {
		if err := manager.ApplyHardQuota(id); err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "配额已保存，但文件系统硬配额应用失败："+err.Error(), msg.ContextToken, clientID)
			return true
		}
	}
	if megabytes == 0 {
		_ = SendTextReply(ctx, client, msg.FromUserID, fmt.Sprintf("账号 %d 已恢复角色默认配额。", id), msg.ContextToken, clientID)
	} else {
		_ = SendTextReply(ctx, client, msg.FromUserID, fmt.Sprintf("账号 %d 配额已设为 %d MB。", id, megabytes), msg.ContextToken, clientID)
	}
	return true
}

func (h *Handler) sendDiskUsage(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, manager *storage.Manager, accountID int64, clientID string) {
	used, err := manager.Usage(accountID)
	if err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "用量统计失败："+err.Error(), msg.ContextToken, clientID)
		return
	}
	configured, err := h.accountStore.GetStorageQuota(accountID)
	if err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "配额读取失败："+err.Error(), msg.ContextToken, clientID)
		return
	}
	account, ok, err := h.accountStore.GetAccount(accountID)
	if err != nil || !ok {
		_ = SendTextReply(ctx, client, msg.FromUserID, "账号读取失败。", msg.ContextToken, clientID)
		return
	}
	limit := configured
	if limit == 0 {
		limit = storage.DefaultUserQuotaBytes
		if account.IsAdmin {
			limit = storage.DefaultAdminQuotaBytes
		}
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, fmt.Sprintf("存储配额（本账号）：%s / %s\n管理员可用 /disk quota <账号编号> <MB> 调整配额。", humanDiskBytes(used), humanDiskBytes(limit)), msg.ContextToken, clientID)
}

func humanDiskBytes(bytes int64) string {
	if bytes >= 1<<30 {
		return fmt.Sprintf("%.2f GB", float64(bytes)/(1<<30))
	}
	return fmt.Sprintf("%.2f MB", float64(bytes)/(1<<20))
}
