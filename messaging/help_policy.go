package messaging

func (h *Handler) buildAccountHelp(mode string) string {
	policy := h.AccountPolicy()
	switch mode {
	case "all":
		return renderHelp(policy, "en", true)
	case "cn":
		return renderHelp(policy, "zh", true)
	default:
		return renderHelp(policy, "en", false)
	}
}
