package messaging

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

func (h *Handler) SetSessionStore(db *store.DB) {
	h.mu.Lock()
	h.sessionStore = db
	h.mu.Unlock()
}

func (h *Handler) sessionDB() *store.DB {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.sessionStore
}

func restoreSessionHistory(snapshotter agent.HistorySnapshotter, userID, sessionID string, messages []store.ChatSessionMessage) {
	history := make([]agent.ChatMessage, 0, len(messages))
	meta := make([]agent.HistoryMessageMeta, 0, len(messages))
	for _, message := range messages {
		history = append(history, agent.ChatMessage{Role: message.Role, Content: message.Text})
		meta = append(meta, agent.HistoryMessageMeta{ID: message.ID, CreatedAt: message.CreatedAt})
	}
	if restorer, ok := snapshotter.(agent.HistoryMetadataRestorer); ok {
		restorer.RestoreHistoryWithMeta(userID, sessionID, history, meta)
		return
	}
	snapshotter.RestoreHistory(userID, history)
}

func chatSessionRef(id string) string {
	if index := strings.LastIndex(id, "-"); index >= 0 && len(id)-index > 1 {
		return "#" + id[index+1:]
	}
	return "#" + id
}

// sessionReferenceIndex 只认 1-99 的纯数字；其它（含 #6b1dad）仍按 ID 前缀匹配。
func sessionReferenceIndex(reference string) (int, bool) {
	reference = strings.TrimSpace(reference)
	if reference == "" || len(reference) > 2 {
		return 0, false
	}
	for _, r := range reference {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	index, err := strconv.Atoi(reference)
	if err != nil || index < 1 || index > 99 {
		return 0, false
	}
	return index, true
}

func (h *Handler) sessionRestoredValue(userID string) string {
	h.sessionRestoreMu.Lock()
	defer h.sessionRestoreMu.Unlock()
	return h.sessionRestored[userID]
}

func (h *Handler) markSessionRestored(userID, sessionID string) {
	h.sessionRestoreMu.Lock()
	if h.sessionRestored == nil {
		h.sessionRestored = make(map[string]string)
	}
	h.sessionRestored[userID] = sessionID
	h.sessionRestoreMu.Unlock()
}

// prepareChatSession resolves the session this turn belongs to and, on first
// touch after a restart, rebuilds the agent's short-term history from the DB.
// Returns "" when the agent cannot expose history (nothing is persisted then).
func (h *Handler) prepareChatSession(userID string, ag agent.Agent, firstMessage string) string {
	db := h.sessionDB()
	if db == nil {
		return ""
	}
	snapshotter, ok := ag.(agent.HistorySnapshotter)
	if !ok {
		return ""
	}
	accountID := h.AccountID()
	session, found, err := db.CurrentChatSession(accountID, userID)
	if err != nil {
		log.Printf("[session] load current failed for %s: %v", userID, err)
		return ""
	}
	if !found {
		session, err = db.CreateChatSession(accountID, userID, firstMessage)
		if err != nil {
			log.Printf("[session] create failed for %s: %v", userID, err)
			return ""
		}
		h.markSessionRestored(userID, session.ID)
		return session.ID
	}
	if h.sessionRestoredValue(userID) == session.ID {
		return session.ID
	}
	messages, err := db.ChatSessionMessages(accountID, session.ID, 400)
	if err != nil {
		log.Printf("[session] load messages failed for %s: %v", userID, err)
		return session.ID
	}
	if len(messages) > 0 {
		restoreSessionHistory(snapshotter, userID, session.ID, messages)
		log.Printf("[session] restored %d messages for %s (%s)", len(messages), userID, chatSessionRef(session.ID))
	}
	h.markSessionRestored(userID, session.ID)
	return session.ID
}

func (h *Handler) recordChatSessionTurn(userID, sessionID, userText, reply string) {
	db := h.sessionDB()
	if db == nil || sessionID == "" || strings.TrimSpace(userText) == "" {
		return
	}
	accountID := h.AccountID()
	if err := db.AppendChatSessionMessage(accountID, sessionID, "user", userText); err != nil {
		log.Printf("[session] append user failed: %v", err)
		return
	}
	if strings.TrimSpace(reply) != "" {
		if err := db.AppendChatSessionMessage(accountID, sessionID, "assistant", reply); err != nil {
			log.Printf("[session] append assistant failed: %v", err)
		}
	}
}

// handleSessionCommand covers /new, /sessions and /resume. These are bridge
// commands; Hermes owns its own slash commands and bypasses this path.
func (h *Handler) handleSessionCommand(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, trimmed, clientID string) bool {
	userID := h.dataUser(msg.FromUserID)
	switch {
	case trimmed == "/new":
		h.sendBridgeText(ctx, client, msg, h.startNewChatSession(userID), clientID)
		return true
	case trimmed == "/sessions":
		h.sendBridgeText(ctx, client, msg, h.listChatSessions(userID), clientID)
		return true
	case trimmed == "/resume" || strings.HasPrefix(trimmed, "/resume "):
		reference := strings.TrimSpace(strings.TrimPrefix(trimmed, "/resume"))
		h.sendBridgeText(ctx, client, msg, h.resumeChatSession(userID, reference), clientID)
		return true
	}
	return false
}

func (h *Handler) startNewChatSession(userID string) string {
	ag := h.getDefaultAgent()
	if ag == nil {
		return "当前没有正在运行的助手。"
	}
	_, supportsHistory := ag.(agent.HistorySnapshotter)
	db := h.sessionDB()
	if !supportsHistory || db == nil {
		return h.resetDefaultSession(context.Background(), userID)
	}
	accountID := h.AccountID()
	if current, found, err := db.CurrentChatSession(accountID, userID); err == nil && found {
		if err := db.EndChatSession(accountID, userID, current.ID); err != nil {
			log.Printf("[session] end current failed: %v", err)
		}
	}
	if _, err := ag.ResetSession(context.Background(), userID); err != nil {
		return fmt.Sprintf("重置会话失败：%v", err)
	}
	session, err := db.CreateChatSession(accountID, userID, "")
	if err != nil {
		return "已清空上下文，但新会话记录失败：" + err.Error()
	}
	h.markSessionRestored(userID, session.ID)
	return fmt.Sprintf("已开启新会话 %s\n旧会话还在，可发 /继续会话 查看、/继续会话 %s 回来", chatSessionRef(session.ID), strings.TrimPrefix(chatSessionRef(session.ID), "#"))
}

func (h *Handler) listChatSessions(userID string) string {
	db := h.sessionDB()
	if db == nil {
		return "会话持久化未启用。"
	}
	accountID := h.AccountID()
	sessions, err := db.ListChatSessions(accountID, userID, 10)
	if err != nil {
		return "读取会话列表失败：" + err.Error()
	}
	if len(sessions) == 0 {
		return "还没有历史会话。直接发消息就会自动建一个。"
	}
	currentID := ""
	if current, found, err := db.CurrentChatSession(accountID, userID); err == nil && found {
		currentID = current.ID
	}
	var builder strings.Builder
	builder.WriteString("最近会话（发 /继续会话 <会话号前 6 位> 切换；也可发序号，如 /继续会话 2）：\n")
	for _, session := range sessions {
		marker := ""
		if session.ID == currentID {
			marker = "〔当前〕"
		}
		builder.WriteString(fmt.Sprintf("%s  %s  %d 条  %s%s\n",
			chatSessionRef(session.ID),
			session.UpdatedAt.In(h.locationOrDefault()).Format("01-02 15:04"),
			session.MessageCount, session.Title, marker))
	}
	return strings.TrimRight(builder.String(), "\n")
}

func (h *Handler) resumeChatSession(userID, reference string) string {
	db := h.sessionDB()
	if db == nil {
		return "会话持久化未启用。"
	}
	if reference == "" {
		return "用法：/继续会话 <会话号前 6 位>（如 /继续会话 6b1dad），也可以发序号（如 /继续会话 2）"
	}
	ag := h.getDefaultAgent()
	snapshotter, ok := ag.(agent.HistorySnapshotter)
	if !ok {
		return "当前助手不支持恢复会话。"
	}
	accountID := h.AccountID()
	var target store.ChatSession
	found := false
	// 纯数字优先按“列表序号”解释；超出列表长度再回落到 ID 前缀匹配。
	if index, isIndex := sessionReferenceIndex(reference); isIndex {
		if sessions, listErr := db.ListChatSessions(accountID, userID, 10); listErr == nil && index <= len(sessions) {
			target, found = sessions[index-1], true
		}
	}
	if !found {
		var findErr error
		target, found, findErr = db.FindChatSession(accountID, userID, reference)
		if findErr != nil {
			return findErr.Error()
		}
	}
	if !found {
		return "没找到这个会话，发 /继续会话 看看列表（会用 # 开头显示会话号）。"
	}
	if current, ok, err := db.CurrentChatSession(accountID, userID); err == nil && ok {
		if current.ID == target.ID {
			return "已经在会话 " + chatSessionRef(target.ID) + " 里了。"
		}
		if err := db.EndChatSession(accountID, userID, current.ID); err != nil {
			log.Printf("[session] end current failed: %v", err)
		}
	}
	if err := db.ReopenChatSession(accountID, userID, target.ID); err != nil {
		return "切换会话失败：" + err.Error()
	}
	messages, err := db.ChatSessionMessages(accountID, target.ID, 400)
	if err != nil {
		return "读取会话内容失败：" + err.Error()
	}
	restoreSessionHistory(snapshotter, userID, target.ID, messages)
	h.markSessionRestored(userID, target.ID)
	log.Printf("[session] resumed %s for %s (%d messages)", chatSessionRef(target.ID), userID, len(messages))
	return fmt.Sprintf("已回到会话 %s（%d 条消息），直接接着说就行。", chatSessionRef(target.ID), len(messages))
}

func (h *Handler) locationOrDefault() *time.Location {
	h.mu.RLock()
	loc := h.location
	h.mu.RUnlock()
	if loc == nil {
		return time.Local
	}
	return loc
}
