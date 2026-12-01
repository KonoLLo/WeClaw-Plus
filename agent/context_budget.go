package agent

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/fastclaw-ai/weclaw/internal/atomicfile"
)

const toolDefinitionTokenReserve = 1800

func EstimateTokens(text string) int {
	ascii, other := 0, 0
	for _, r := range text {
		if r <= 127 {
			ascii++
		} else {
			other++
		}
	}
	tokens := ascii/4 + other
	if tokens == 0 && text != "" {
		tokens = 1
	}
	return tokens
}

func estimateContentTokens(content any) int {
	switch value := content.(type) {
	case string:
		if strings.HasPrefix(value, "data:") {
			return 1024
		}
		return EstimateTokens(value)
	case []chatContentPart:
		total := 0
		for _, part := range value {
			switch part.Type {
			case "text":
				total += EstimateTokens(part.Text)
			case "image_url", "video_url":
				total += 1024
			}
		}
		return total
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return 0
		}
		return EstimateTokens(string(data))
	}
}

func estimateMessagesTokens(messages []ChatMessage) int {
	total := 0
	for _, message := range messages {
		total += 4 + estimateContentTokens(message.Content)
		for _, call := range message.ToolCalls {
			total += EstimateTokens(call.Function.Name) + EstimateTokens(call.Function.Arguments)
		}
	}
	return total
}

func truncateToTokens(text string, maxTokens int) string {
	if maxTokens <= 0 {
		return ""
	}
	if EstimateTokens(text) <= maxTokens {
		return text
	}
	ascii, other := 0, 0
	var out strings.Builder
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

// truncateToTokensKeepTail keeps the most recent content, which is what a
// summary actually needs: the current goal and unfinished work live at the end.
func truncateToTokensKeepTail(text string, maxTokens int) string {
	if maxTokens <= 0 {
		return ""
	}
	if EstimateTokens(text) <= maxTokens {
		return text
	}
	runes := []rune(text)
	ascii, other := 0, 0
	start := len(runes)
	for i := len(runes) - 1; i >= 0; i-- {
		nextASCII, nextOther := ascii, other
		if runes[i] <= 127 {
			nextASCII++
		} else {
			nextOther++
		}
		if nextASCII/4+nextOther > maxTokens {
			break
		}
		ascii, other = nextASCII, nextOther
		start = i
	}
	return string(runes[start:])
}

func splitHistoryByBudget(history []ChatMessage, budget int) (recent, older []ChatMessage) {
	if budget <= 0 {
		return nil, history
	}
	used := 0
	start := len(history)
	for i := len(history) - 1; i >= 0; i-- {
		cost := 4 + estimateContentTokens(history[i].Content)
		for _, call := range history[i].ToolCalls {
			cost += EstimateTokens(call.Function.Name) + EstimateTokens(call.Function.Arguments)
		}
		if used+cost > budget && start < len(history) {
			break
		}
		used += cost
		start = i
	}
	return history[start:], history[:start]
}

func serializeHistory(messages []ChatMessage) string {
	var builder strings.Builder
	for _, message := range messages {
		builder.WriteString(message.Role)
		builder.WriteString(": ")
		switch content := message.Content.(type) {
		case string:
			builder.WriteString(content)
		default:
			data, _ := json.Marshal(content)
			builder.Write(data)
		}
		builder.WriteString("\n\n")
	}
	return truncateToTokens(builder.String(), 24000)
}

func (a *HTTPAgent) summaryPath(conversationID string) string {
	home, _ := os.UserHomeDir()
	sum := sha1.Sum([]byte(a.stateKey + ":" + conversationID))
	return filepath.Join(home, ".weclaw", "context", a.stateKey+"-"+hex.EncodeToString(sum[:8])+".json")
}

func (a *HTTPAgent) loadSummary(conversationID string) string {
	a.mu.Lock()
	summary, ok := a.summaries[conversationID]
	a.mu.Unlock()
	if ok {
		return summary
	}
	data, err := os.ReadFile(a.summaryPath(conversationID))
	if err != nil {
		return ""
	}
	var stored string
	if json.Unmarshal(data, &stored) != nil {
		return ""
	}
	a.mu.Lock()
	a.summaries[conversationID] = stored
	a.mu.Unlock()
	return stored
}

func (a *HTTPAgent) saveSummary(conversationID, summary string) {
	a.mu.Lock()
	a.summaries[conversationID] = summary
	a.mu.Unlock()
	data, _ := json.Marshal(summary)
	if err := atomicfile.WriteFile(a.summaryPath(conversationID), data, 0o600); err != nil {
		log.Printf("[context] failed to persist summary for %s: %v", conversationID, err)
	}
}

func (a *HTTPAgent) compactHistory(ctx context.Context, conversationID string, older []ChatMessage, existing string) (string, error) {
	if len(older) == 0 {
		return existing, nil
	}
	input := serializeHistory(older)
	if existing != "" {
		input = "已有摘要：\n" + existing + "\n\n新增对话：\n" + input
	}
	maxSummaryInput := a.currentLimit().MaxInputTokens / 2
	if maxSummaryInput < 2000 {
		maxSummaryInput = 2000
	}
	input = truncateToTokensKeepTail(input, maxSummaryInput)
	prompt := summaryPrompt(a.summaryStyle, input)
	summary, err := a.complete(ctx, []ChatMessage{{Role: "user", Content: prompt}})
	if err != nil {
		return existing, err
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return existing, fmt.Errorf("模型返回了空摘要")
	}
	summary = truncateToTokens(summary, 1800)
	a.saveSummary(conversationID, summary)
	return summary, nil
}

// summaryPrompt keeps two audiences apart: chat summaries preserve feelings,
// inside jokes and promises; Vibe summaries must keep paths, decisions and
// unfinished steps or the project loses its thread.
func summaryPrompt(style, input string) string {
	if style == "vibe" {
		return "把下面的对话压缩成后续任务可用的摘要。保留：当前目标、已确认决定、重要文件路径、未完成事项、用户偏好和限制。不要写旁白，不超过 1500 字。\n\n" + input
	}
	return "把下面的对话压缩成后续聊天可用的摘要。保留：用户的情绪感受、你们之间的默契与约定、用户在意的人和事、尚未兑现的承诺、用户偏好和边界。" +
		"不要罗列文件路径等技术细节（除非用户自己在意），不要写旁白，不超过 1200 字。\n\n" + input
}

func (a *HTTPAgent) buildMessagesWithBudget(ctx context.Context, conversationID string, content any) ([]ChatMessage, error) {
	limit := a.currentLimit()
	systemTokens := EstimateTokens(a.systemPromptText())
	if a.shell != nil || a.office != nil || a.knowledgeHandler() != nil {
		systemTokens += toolDefinitionTokenReserve
	}
	currentTokens := estimateContentTokens(content)
	available := limit.MaxInputTokens - systemTokens - currentTokens - limit.ReserveOutputTokens
	if available < 0 {
		maxCurrent := limit.MaxInputTokens - systemTokens - limit.ReserveOutputTokens
		if maxCurrent <= 0 {
			return nil, fmt.Errorf("当前请求超出模型上下文预算")
		}
		switch value := content.(type) {
		case string:
			content = truncateToTokens(value, maxCurrent)
		case []chatContentPart:
			parts := append([]chatContentPart(nil), value...)
			for i := range parts {
				if parts[i].Type == "text" {
					parts[i].Text = truncateToTokens(parts[i].Text, maxCurrent)
				}
			}
			content = parts
		default:
			return nil, fmt.Errorf("当前请求超出模型上下文预算")
		}
		currentTokens = estimateContentTokens(content)
		available = limit.MaxInputTokens - systemTokens - currentTokens - limit.ReserveOutputTokens
		if available < 0 {
			return nil, fmt.Errorf("当前附件或请求超出模型上下文预算")
		}
	}

	a.mu.Lock()
	history := append([]ChatMessage(nil), a.history[conversationID]...)
	a.mu.Unlock()
	existingSummary := a.loadSummary(conversationID)
	historyBudget := limit.HistoryBudgetTokens
	if historyBudget > available {
		historyBudget = available
	}
	recent, older := splitHistoryByBudget(history, historyBudget)
	summary := existingSummary
	if len(older) > 0 {
		compacted, err := a.compactHistory(ctx, conversationID, older, summary)
		if err != nil {
			log.Printf("[context] compaction failed for %s: %v", conversationID, err)
		} else {
			summary = compacted
		}
	}

	messages := make([]ChatMessage, 0, len(recent)+3)
	if a.systemPrompt != "" {
		messages = append(messages, ChatMessage{Role: "system", Content: a.systemPrompt})
	}
	if summary != "" {
		messages = append(messages, ChatMessage{Role: "system", Content: "以下是早期对话摘要：\n" + summary})
	}
	messages = append(messages, recent...)
	messages = append(messages, ChatMessage{Role: "user", Content: content})

	for estimateMessagesTokens(messages) > limit.MaxInputTokens-limit.ReserveOutputTokens && len(recent) > 0 {
		recent = recent[1:]
		messages = messages[:0]
		if a.systemPrompt != "" {
			messages = append(messages, ChatMessage{Role: "system", Content: a.systemPrompt})
		}
		if summary != "" {
			messages = append(messages, ChatMessage{Role: "system", Content: "以下是早期对话摘要：\n" + summary})
		}
		messages = append(messages, recent...)
		messages = append(messages, ChatMessage{Role: "user", Content: content})
	}
	return messages, nil
}

func (a *HTTPAgent) ContextStatus(conversationID string) string {
	limit := a.currentLimit()
	a.mu.Lock()
	historyTokens := estimateMessagesTokens(a.history[conversationID])
	summary := a.summaries[conversationID]
	a.mu.Unlock()
	if summary == "" {
		summary = a.loadSummary(conversationID)
	}
	return fmt.Sprintf("模型：%s\n输入预算：%d Token\n输出上限：%d Token\n历史预算：%d Token\n当前历史：%d Token\n摘要：%d Token\nRPM/TPM/RPD：%d/%d/%d\n并发上限：%d",
		a.currentModel(), limit.MaxInputTokens, limit.MaxOutputTokens, limit.HistoryBudgetTokens,
		historyTokens, EstimateTokens(summary), limit.RPM, limit.TPM, limit.RPD, limit.MaxConcurrency)
}

func (a *HTTPAgent) CompactNow(ctx context.Context, conversationID string) error {
	a.mu.Lock()
	history := append([]ChatMessage(nil), a.history[conversationID]...)
	a.mu.Unlock()
	if len(history) <= 6 {
		return nil
	}
	existing := a.loadSummary(conversationID)
	_, err := a.compactHistory(ctx, conversationID, history[:len(history)-6], existing)
	return err
}

func (a *HTTPAgent) clearSummary(conversationID string) {
	a.mu.Lock()
	delete(a.summaries, conversationID)
	a.mu.Unlock()
	_ = os.Remove(a.summaryPath(conversationID))
}
