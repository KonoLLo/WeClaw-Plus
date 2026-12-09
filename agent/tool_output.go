package agent

import (
	"fmt"
	"regexp"
	"strings"
)

var ansiEscapePattern = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

func sanitizeToolOutput(text string) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	text = ansiEscapePattern.ReplaceAllString(text, "")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, text)
}

func defaultToolOutputLimit(toolName string) int {
	switch toolName {
	case "server_shell", "test_run":
		return 8000
	case "repo_read":
		return 6000
	case "repo_search":
		return 4000
	case "repo_tree":
		return 3000
	case "office_inspect", "office_apply_edits", "office_create":
		return 4000
	case "file_write":
		return 1000
	default:
		return 6000
	}
}

func truncateToolOutput(text string, maxTokens int) string {
	text = sanitizeToolOutput(text)
	if maxTokens <= 0 {
		return text
	}
	if EstimateTokens(text) <= maxTokens {
		return text
	}
	marker := "\n…（工具输出已截断，完整内容见项目日志）…\n"
	markerTokens := EstimateTokens(marker)
	if maxTokens <= markerTokens+2 {
		return marker
	}
	headBudget := (maxTokens - markerTokens) * 2 / 3
	tailBudget := maxTokens - markerTokens - headBudget
	head := prefixToTokens(text, headBudget)
	tail := suffixToTokens(text, tailBudget)
	return head + marker + tail
}

func prefixToTokens(text string, maxTokens int) string {
	if maxTokens <= 0 {
		return ""
	}
	var out strings.Builder
	ascii, other := 0, 0
	for _, r := range text {
		if r <= 127 {
			ascii++
		} else {
			other++
		}
		if ascii/4+other > maxTokens {
			break
		}
		out.WriteRune(r)
	}
	return out.String()
}

func suffixToTokens(text string, maxTokens int) string {
	if maxTokens <= 0 {
		return ""
	}
	runes := []rune(text)
	ascii, other := 0, 0
	start := len(runes)
	for i := len(runes) - 1; i >= 0; i-- {
		if runes[i] <= 127 {
			ascii++
		} else {
			other++
		}
		if ascii/4+other > maxTokens {
			break
		}
		start = i
	}
	return string(runes[start:])
}

func rebalanceToolMessages(messages []ChatMessage, budget int) {
	if budget <= 0 {
		return
	}
	toolTokens := func() int {
		total := 0
		for _, message := range messages {
			if message.Role == "tool" {
				total += 4 + estimateContentTokens(message.Content)
			}
		}
		return total
	}
	for toolTokens() > budget {
		changed := false
		for i := range messages {
			if messages[i].Role != "tool" {
				continue
			}
			text, _ := messages[i].Content.(string)
			if text == "" {
				continue
			}
			current := EstimateTokens(text)
			if current <= 256 {
				continue
			}
			next := current / 2
			if next < 256 {
				next = 256
			}
			messages[i].Content = truncateToolOutput(text, next)
			changed = true
			if toolTokens() <= budget {
				break
			}
		}
		if !changed {
			return
		}
	}
}

func toolOutputSummary(toolName, full, summarized string) string {
	return fmt.Sprintf("工具：%s\n完整输出：%d 字节\n模型可见：%d Token\n%s", toolName, len(full), EstimateTokens(summarized), summarized)
}
