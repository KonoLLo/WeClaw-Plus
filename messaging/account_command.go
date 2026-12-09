package messaging

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func (h *Handler) SetAccountStore(db *store.DB) {
	h.mu.Lock()
	h.accountStore = db
	h.mu.Unlock()
}

func (h *Handler) isAccountOwner(db *store.DB, userID string) bool {
	account, ok, err := db.GetAccount(h.AccountID())
	return err == nil && ok && account.OwnerUserID != "" && account.OwnerUserID == userID
}

func (h *Handler) handleAccountsCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	if trimmed != "/accounts" && !strings.HasPrefix(trimmed, "/accounts ") {
		return false
	}
	h.mu.RLock()
	db := h.accountStore
	h.mu.RUnlock()
	if db == nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "账号管理未启用。", msg.ContextToken, clientID)
		return true
	}
	if !h.AccountPolicy().Admin || !h.isAccountOwner(db, msg.FromUserID) {
		_ = SendTextReply(ctx, client, msg.FromUserID, "只有当前账号的绑定管理员可以管理账号。", msg.ContextToken, clientID)
		return true
	}
	name := accountCommandName(trimmed)
	if name == "add" {
		h.startAccountLogin(ctx, client, msg, clientID)
		return true
	}
	if name == "cancel" {
		h.cancelAccountLogin(ctx, client, msg, clientID)
		return true
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 1 || fields[1] == "list" {
		h.sendAccountList(ctx, client, msg, db, clientID)
		return true
	}
	if fields[1] == "show" || fields[1] == "features" {
		if len(fields) != 3 {
			_ = SendTextReply(ctx, client, msg.FromUserID, "用法：/账号 show <账号编号>", msg.ContextToken, clientID)
			return true
		}
		h.sendAccountFeatures(ctx, client, msg, db, fields[2], clientID)
		return true
	}
	if fields[1] == "feature" {
		if len(fields) != 5 {
			_ = SendTextReply(ctx, client, msg.FromUserID, "用法：/账号 feature <账号编号> <image|video|vibe|all> <on|off>", msg.ContextToken, clientID)
			return true
		}
		h.setAccountFeature(ctx, client, msg, db, fields[2], fields[3], fields[4], clientID)
		return true
	}
	_ = SendTextReply(ctx, client, msg.FromUserID, "账号管理：\n/账号 add - 扫码添加新账号\n/账号 cancel - 取消扫码\n/账号 list\n/账号 show <编号>\n/账号 feature <编号> <image|video|vibe|all> <on|off>", msg.ContextToken, clientID)
	return true
}

func (h *Handler) sendAccountList(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, db *store.DB, clientID string) {
	accounts, err := db.ListAccounts()
	if err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "读取账号失败："+err.Error(), msg.ContextToken, clientID)
		return
	}
	commandLines := []string{
		"/账号 add - 扫码添加新账号",
		"/账号 cancel - 取消扫码",
		"/账号 list - 列出账号",
		"/账号 show <编号> - 查看账号功能",
		"/账号 feature <编号> <image|video|vibe|all> <on|off> - 修改功能",
	}
	accountLines := []string{}
	for _, account := range accounts {
		role := "普通账号"
		if account.IsAdmin {
			role = "管理员"
		}
		settings, err := db.GetAccountSettings(account.ID)
		if err != nil {
			log.Printf("[accounts] 读取账号设置失败（账号 %d），显示为未开启：%v", account.ID, err)
		}
		features := []string{}
		for _, item := range []struct {
			name    string
			enabled bool
		}{{"生图", settings.ImageEnabled}, {"生视频", settings.VideoEnabled}, {"Vibe", settings.VibeEnabled}, {"服务器命令", settings.ShellEnabled}} {
			if item.enabled || account.IsAdmin {
				features = append(features, item.name)
			}
		}
		accountLines = append(accountLines, fmt.Sprintf("%d · %s · %s · 功能：%s", account.ID, role, account.Status, strings.Join(features, "、")))
	}
	if len(accountLines) == 0 {
		accountLines = append(accountLines, "（暂无账号）")
	}
	tutorialLines := []string{
		"1. 先发 /账号 查看账号编号",
		"2. 生图：/账号 feature <编号> image on",
		"3. 生视频：/账号 feature <编号> video on",
		"4. Vibe：/账号 feature <编号> vibe on",
		"关闭把 on 改成 off；all 一次开关全部。",
	}

	var b strings.Builder
	b.WriteString("## 账号")
	appendSection := func(title string, lines []string) {
		b.WriteString("\n\n")
		b.WriteString(formatCommandOutput(title, lines))
	}
	appendSection("二级命令", commandLines)
	appendSection("账号列表", accountLines)
	appendSection("功能开启教程", tutorialLines)
	_ = SendMarkdownReply(ctx, client, msg.FromUserID, b.String(), msg.ContextToken, clientID)
}

func (h *Handler) sendAccountFeatures(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, db *store.DB, rawID, clientID string) {
	id, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil || id <= 0 {
		_ = SendTextReply(ctx, client, msg.FromUserID, "账号编号无效。", msg.ContextToken, clientID)
		return
	}
	account, ok, err := db.GetAccount(id)
	if err != nil || !ok {
		_ = SendTextReply(ctx, client, msg.FromUserID, "账号不存在。", msg.ContextToken, clientID)
		return
	}
	settings, err := db.GetAccountSettings(id)
	if err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "读取功能权限失败："+err.Error(), msg.ContextToken, clientID)
		return
	}
	state := func(value bool) string {
		if value {
			return "开启"
		}
		return "关闭"
	}
	role := "普通账号"
	if account.IsAdmin {
		role = "管理员（始终拥有全部功能）"
	}
	text := fmt.Sprintf("账号 %d · %s\n生图：%s\n生视频：%s\nVibe：%s\n服务器命令：%s", id, role,
		state(settings.ImageEnabled), state(settings.VideoEnabled), state(settings.VibeEnabled), state(settings.ShellEnabled))
	_ = SendTextReply(ctx, client, msg.FromUserID, text, msg.ContextToken, clientID)
}

func (h *Handler) setAccountFeature(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, db *store.DB, rawID, rawFeature, rawState, clientID string) {
	id, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil || id <= 0 {
		_ = SendTextReply(ctx, client, msg.FromUserID, "账号编号无效。", msg.ContextToken, clientID)
		return
	}
	account, ok, err := db.GetAccount(id)
	if err != nil || !ok {
		_ = SendTextReply(ctx, client, msg.FromUserID, "账号不存在。", msg.ContextToken, clientID)
		return
	}
	if account.IsAdmin {
		_ = SendTextReply(ctx, client, msg.FromUserID, "管理员始终拥有全部功能，无需设置开关。", msg.ContextToken, clientID)
		return
	}
	feature := strings.ToLower(rawFeature)
	enabled := false
	switch strings.ToLower(rawState) {
	case "on", "enable", "enabled", "开", "开启":
		enabled = true
	case "off", "disable", "disabled", "关", "关闭":
	default:
		_ = SendTextReply(ctx, client, msg.FromUserID, "状态只能是 on 或 off。", msg.ContextToken, clientID)
		return
	}
	settings, err := db.GetAccountSettings(id)
	if err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "读取功能权限失败："+err.Error(), msg.ContextToken, clientID)
		return
	}
	switch feature {
	case "image", "生图":
		settings.ImageEnabled = enabled
	case "video", "生视频":
		settings.VideoEnabled = enabled
	case "vibe", "项目":
		settings.VibeEnabled = enabled
	case "shell", "服务器命令":
		if err := db.SetAccountShellSwitch(id, &enabled); err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "保存功能权限失败："+err.Error(), msg.ContextToken, clientID)
			return
		}
		_ = SendTextReply(ctx, client, msg.FromUserID, fmt.Sprintf("已更新账号 %d 的 shell 权限。", id), msg.ContextToken, clientID)
		return
	case "all", "全部":
		settings.ImageEnabled, settings.VideoEnabled, settings.VibeEnabled = enabled, enabled, enabled
		if err := db.SetAccountFeatures(id, settings.ImageEnabled, settings.VideoEnabled, settings.VibeEnabled); err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "保存功能权限失败："+err.Error(), msg.ContextToken, clientID)
			return
		}
		if err := db.SetAccountShellSwitch(id, &enabled); err != nil {
			_ = SendTextReply(ctx, client, msg.FromUserID, "保存功能权限失败："+err.Error(), msg.ContextToken, clientID)
			return
		}
		_ = SendTextReply(ctx, client, msg.FromUserID, fmt.Sprintf("已更新账号 %d 的全部权限。", id), msg.ContextToken, clientID)
		return
	default:
		_ = SendTextReply(ctx, client, msg.FromUserID, "功能只能是 image、video、vibe、shell 或 all。", msg.ContextToken, clientID)
		return
	}
	if err := db.SetAccountFeatures(id, settings.ImageEnabled, settings.VideoEnabled, settings.VibeEnabled); err != nil {
		_ = SendTextReply(ctx, client, msg.FromUserID, "保存功能权限失败："+err.Error(), msg.ContextToken, clientID)
		return
	}
	log.Printf("[accounts] admin %s set account %d feature %s=%t", msg.FromUserID, id, feature, enabled)
	_ = SendTextReply(ctx, client, msg.FromUserID, fmt.Sprintf("已更新账号 %d 的 %s 权限。", id, feature), msg.ContextToken, clientID)
}
