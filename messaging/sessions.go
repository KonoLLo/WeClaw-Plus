package messaging

import (
	"context"
	"fmt"
	"log"
	"reflect"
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

// sessionRestoreKey 是"这条会话的历史已经灌进某个助手实例的内存"的记账键。
//
// P1-70：会话行是 (账号, 用户) 级的，同一行会被多个实例共用——`@某人 消息` 定向发送、
// /agent 切换、多服务商并存都是这样。只按 userID 记账时，A 实例灌过一次就把标记留在
// 整条会话上 ⇒ B 实例进来命中 `sessionRestoredValue == session.ID` 直接早退，库里几十
// 行一行也读不出来（现网 2026-12-09 实测：@ 定向那一轮 fetched=0）。
type sessionRestoreKey struct {
	userID   string
	instance string
}

// agentInstanceID 给助手实例一个能当 map 键的稳定标识。
// 不能直接拿 agent.Agent 当 map 键：HTTPAgent 含 map 字段＝非可比较类型，接口值一进
// map 或在查询时就 runtime panic。
func agentInstanceID(ag agent.Agent) string {
	if ag == nil {
		return "<nil>"
	}
	if reflect.ValueOf(ag).Kind() == reflect.Ptr {
		return fmt.Sprintf("%p", ag)
	}
	// 少见：值语义的实例退化成"这一族共用一个键"，宁可多灌一次历史也不失忆。
	return fmt.Sprintf("val:%T", ag)
}

func (h *Handler) sessionRestoredValue(userID string, ag agent.Agent) string {
	h.sessionRestoreMu.Lock()
	defer h.sessionRestoreMu.Unlock()
	return h.sessionRestored[sessionRestoreKey{userID: userID, instance: agentInstanceID(ag)}]
}

func (h *Handler) markSessionRestored(userID string, ag agent.Agent, sessionID string) {
	h.sessionRestoreMu.Lock()
	if h.sessionRestored == nil {
		h.sessionRestored = make(map[sessionRestoreKey]string)
	}
	h.sessionRestored[sessionRestoreKey{userID: userID, instance: agentInstanceID(ag)}] = sessionID
	h.sessionRestoreMu.Unlock()
}

// clearSessionRestored 抹掉"会话历史已灌进 agent 内存"的全部标记，也是唯一的清空入口
// （P1-17 起 RefreshAgents 与 switchDefault 都调它，不再各自内联删除循环）。
//
// 键自 P1-70 起带上实例维度，换实例本身就不会再命中旧标记；这里保留清空是第二道闸：
// 旧实例的内存被 Close/Stop 掉之后，它名下的标记就没有任何资格继续声称"已经灌过了"。
func (h *Handler) clearSessionRestored() {
	h.sessionRestoreMu.Lock()
	for key := range h.sessionRestored {
		delete(h.sessionRestored, key)
	}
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
		h.markSessionRestored(userID, ag, session.ID)
		return session.ID
	}
	if h.sessionRestoredValue(userID, ag) == session.ID {
		return session.ID
	}
	messages, err := db.ChatSessionMessages(accountID, userID, session.ID, 400)
	if err != nil {
		log.Printf("[session] load messages failed for %s: %v", userID, err)
		return session.ID
	}
	if len(messages) > 0 {
		restoreSessionHistory(snapshotter, userID, session.ID, messages)
		log.Printf("[session] restored %d messages for %s (%s)", len(messages), userID, chatSessionRef(session.ID))
	}
	h.markSessionRestored(userID, ag, session.ID)
	return session.ID
}

// recordChatSessionTurn 是 chat_session_messages 的唯一写入口（B12：出站的话都从这里走，
// 不再开 XxxFor 变体，免得第二个入口悄悄漏）。
//
// userText 非空＝一个完整回合（用户那句＋她的回音）；userText 为空＝只补一句她确实
// 发出去过的话（空返回兜底），此时会话 ID 必须由调用点给全，不硬造回合。
func (h *Handler) recordChatSessionTurn(userID, sessionID, userText, reply string) {
	db := h.sessionDB()
	if db == nil || sessionID == "" {
		return
	}
	accountID := h.AccountID()
	if strings.TrimSpace(userText) != "" {
		if err := db.AppendChatSessionMessage(accountID, sessionID, "user", userText); err != nil {
			log.Printf("[session] append user failed: %v", err)
			return
		}
	}
	if strings.TrimSpace(reply) != "" {
		if err := db.AppendChatSessionMessage(accountID, sessionID, "assistant", reply); err != nil {
			log.Printf("[session] append assistant failed: %v", err)
		}
	}
}

// chatSessionForOutbound 给"回合外发出去的话"找它该挂上的会话（B12／P1-69 与 B10④）。
//
// 回合内的写入走 prepareChatSession 定好的 sessionID；上传文件、空返回兜底这类
// 出站发生在聊天回合之外，拿不到那个 ID，只能按"该用户当前会话"归属。
// firstMessage 非空时才开新会话（上传是回合的起点）；空串表示这只是给已有会话
// 补一句她确实说过的话——没有会话可补时不硬造一个。
// 它只读/只建会话行，写 chat_session_messages 的入口仍然只有 recordChatSessionTurn。
func (h *Handler) chatSessionForOutbound(userID, firstMessage string) string {
	db := h.sessionDB()
	if db == nil {
		return ""
	}
	accountID := h.AccountID()
	session, found, err := db.CurrentChatSession(accountID, userID)
	if err != nil {
		log.Printf("[session] outbound load current failed for %s: %v", userID, err)
		return ""
	}
	if found {
		return session.ID
	}
	if strings.TrimSpace(firstMessage) == "" {
		return ""
	}
	created, err := db.CreateChatSession(accountID, userID, firstMessage)
	if err != nil {
		log.Printf("[session] outbound create failed for %s: %v", userID, err)
		return ""
	}
	return created.ID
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
	h.markSessionRestored(userID, ag, session.ID)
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
	messages, err := db.ChatSessionMessages(accountID, userID, target.ID, 400)
	if err != nil {
		return "读取会话内容失败：" + err.Error()
	}
	restoreSessionHistory(snapshotter, userID, target.ID, messages)
	h.markSessionRestored(userID, ag, target.ID)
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
