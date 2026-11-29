package messaging

import "strings"

func (h *Handler) buildAccountHelp(mode string) string {
	switch mode {
	case "all":
		text := h.markDisabledFeatures(buildAdvancedHelpText())
		if h.AccountPolicy().Admin {
			text += "\n\n" + buildAccountsHelpText(false)
		}
		return text
	case "cn":
		text := h.markDisabledFeatures(buildChineseHelpText())
		if h.AccountPolicy().Admin {
			text += "\n\n" + buildAccountsHelpText(true)
		}
		return text
	default:
		return buildHelpText()
	}
}

// markDisabledFeatures keeps the full command reference complete while making
// it clear which capabilities the current ordinary account cannot use yet.
func (h *Handler) markDisabledFeatures(text string) string {
	policy := h.AccountPolicy()
	if policy.Admin {
		return text
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		disabled := false
		switch {
		case hasAnyCommandPrefix(trimmed, "/vibe", "/项目"):
			disabled = !policy.CanVibe()
		case hasAnyCommandPrefix(trimmed, "/image", "/图", "/画"):
			disabled = !policy.CanImage()
		case hasAnyCommandPrefix(trimmed, "/video", "/视频"):
			disabled = !policy.CanVideo()
		}
		if disabled {
			line += "（未开启，联系管理员）"
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func hasAnyCommandPrefix(line string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if line == prefix || strings.HasPrefix(line, prefix+" ") {
			return true
		}
	}
	return false
}
