package messaging

import "github.com/fastclaw-ai/weclaw/agent"

// RefreshAgents rebuilds agents without changing the selected default.
//
// 批 13B R-4：重建 agent 会把新实例的**内存历史清空**，而 `sessionRestored` 里还留着
// 旧实例已恢复过的 session id ⇒ prepareChatSession 直接早退、再也不会 RestoreHistory，
// 实测上下文从 375 条塌成 0 条。这里把标记一起清掉，下一条消息按 DB 重新灌历史。
func (h *Handler) RefreshAgents() {
	h.mu.Lock()
	agents := make([]agent.Agent, 0, len(h.agents))
	for name, ag := range h.agents {
		agents = append(agents, ag)
		delete(h.agents, name)
	}
	h.mu.Unlock()
	h.sessionRestoreMu.Lock()
	for userID := range h.sessionRestored {
		delete(h.sessionRestored, userID)
	}
	h.sessionRestoreMu.Unlock()
	for _, ag := range agents {
		if closer, ok := ag.(interface{ Close() error }); ok {
			_ = closer.Close()
		} else if stopper, ok := ag.(interface{ Stop() }); ok {
			stopper.Stop()
		}
	}
}
