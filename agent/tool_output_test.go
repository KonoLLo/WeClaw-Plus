package agent

import (
	"strings"
	"testing"
)

func TestSanitizeToolOutput(t *testing.T) {
	input := "\x1b[31mred\x1b[0m\nok\x00\xff"
	got := sanitizeToolOutput(input)
	if strings.Contains(got, "\x1b") || strings.Contains(got, "\x00") {
		t.Fatalf("control characters remain: %q", got)
	}
	if !strings.Contains(got, "red\nok") || !strings.Contains(got, "\uFFFD") {
		t.Fatalf("unexpected sanitized output: %q", got)
	}
}

func TestTruncateToolOutputKeepsHeadAndTail(t *testing.T) {
	input := strings.Repeat("前", 2000) + "中间错误" + strings.Repeat("后", 2000)
	got := truncateToolOutput(input, 500)
	if EstimateTokens(got) > 520 {
		t.Fatalf("truncated output too large: %d tokens", EstimateTokens(got))
	}
	if !strings.HasPrefix(got, "前") || !strings.HasSuffix(got, "后") {
		t.Fatalf("head/tail not preserved: %q", got)
	}
	if !strings.Contains(got, "已截断") {
		t.Fatalf("missing truncation marker: %q", got)
	}
}

func TestRebalanceToolMessages(t *testing.T) {
	messages := []ChatMessage{
		{Role: "tool", Content: strings.Repeat("a", 4000)},
		{Role: "tool", Content: strings.Repeat("b", 4000)},
		{Role: "tool", Content: strings.Repeat("c", 4000)},
	}
	rebalanceToolMessages(messages, 1000)
	total := 0
	for _, message := range messages {
		total += 4 + estimateContentTokens(message.Content)
	}
	if total > 1100 {
		t.Fatalf("tool messages remain over budget: %d", total)
	}
}
