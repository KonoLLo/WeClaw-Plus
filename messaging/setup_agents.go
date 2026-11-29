package messaging

import "github.com/fastclaw-ai/weclaw/agent"

// RefreshAgents rebuilds agents without changing the selected default.
func (h *Handler) RefreshAgents() {
	h.mu.Lock()
	agents := make([]agent.Agent, 0, len(h.agents))
	for name, ag := range h.agents {
		agents = append(agents, ag)
		delete(h.agents, name)
	}
	h.mu.Unlock()
	for _, ag := range agents {
		if closer, ok := ag.(interface{ Close() error }); ok {
			_ = closer.Close()
		} else if stopper, ok := ag.(interface{ Stop() }); ok {
			stopper.Stop()
		}
	}
}
