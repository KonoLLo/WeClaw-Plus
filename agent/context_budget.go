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
	"time"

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

// summaryState is both the persisted summary and its audit trail. Old files
// contain only a JSON string; loadSummaryState accepts that form and upgrades
// it in memory without discarding the text.
type summaryState struct {
	Text                 string `json:"text"`
	SessionID            string `json:"session_id,omitempty"`
	CoveredFromMessageID int64  `json:"covered_from_message_id,omitempty"`
	CoveredToMessageID   int64  `json:"covered_to_message_id,omitempty"`
	CoveredFromUnix      int64  `json:"covered_from_unix,omitempty"`
	CoveredToUnix        int64  `json:"covered_to_unix,omitempty"`
	CoveredMessages      int    `json:"covered_messages,omitempty"`
	Attempts             int    `json:"attempts,omitempty"`
	ErrorCount           int    `json:"error_count,omitempty"`
	LastError            string `json:"last_error,omitempty"`
	LastAttemptUnix      int64  `json:"last_attempt_unix,omitempty"`
	UpdatedUnix          int64  `json:"updated_unix,omitempty"`
}

func (a *HTTPAgent) loadSummaryStateLocked(conversationID string) summaryState {
	if a.summaries == nil {
		a.summaries = make(map[string]summaryState)
	}
	if state, ok := a.summaries[conversationID]; ok {
		return state
	}
	data, err := os.ReadFile(a.summaryPath(conversationID))
	if err != nil {
		return summaryState{}
	}
	var stored summaryState
	if json.Unmarshal(data, &stored) == nil {
		a.summaries[conversationID] = stored
		return stored
	}
	var legacy string
	if json.Unmarshal(data, &legacy) != nil {
		return summaryState{}
	}
	stored.Text = legacy
	if stored.Text != "" {
		a.summaries[conversationID] = stored
	}
	return stored
}

func (a *HTTPAgent) loadSummaryState(conversationID string) summaryState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loadSummaryStateLocked(conversationID)
}

func (a *HTTPAgent) loadSummary(conversationID string) string {
	return a.loadSummaryState(conversationID).Text
}

// writeSummaryFile and writeSummaryMemory are package seams for the lock
// boundary tests; production always uses the real atomic writer and map.
var writeSummaryFile = atomicfile.WriteFile

var writeSummaryMemory = func(a *HTTPAgent, conversationID string, state summaryState) {
	if a.summaries == nil {
		a.summaries = make(map[string]summaryState)
	}
	a.summaries[conversationID] = state
}

// updateSummaryState is the only write entry for summary state. The whole
// load -> mutate -> memory -> disk cycle runs under a.mu, so a stale snapshot
// cannot overwrite a newer one. Callers must do model/network work before
// entering here; mutate must not call back into the agent.
func (a *HTTPAgent) updateSummaryState(conversationID string, mutate func(*summaryState)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state := a.loadSummaryStateLocked(conversationID)
	mutate(&state)
	writeSummaryMemory(a, conversationID, state)
	data, _ := json.Marshal(state)
	if err := writeSummaryFile(a.summaryPath(conversationID), data, 0o600); err != nil {
		log.Printf("[context] failed to persist summary for %s: %v", conversationID, err)
	}
}

// mergeSummaryText lets the caller's freshly generated summary win only when
// nobody changed this state while its model call was in flight. CoveredTo is
// the durable cursor; UpdatedUnix/Text also catch a live compaction, which
// updates text without moving the backfill cursor.
func mergeSummaryText(dst *summaryState, base summaryState, text string) {
	if dst.CoveredToMessageID > base.CoveredToMessageID ||
		dst.UpdatedUnix > base.UpdatedUnix ||
		dst.Text != base.Text {
		return
	}
	dst.Text = text
}

// mergeSummaryCoverage only moves the traceability window forward. CoveredFrom
// is filled once, CoveredTo takes the max, and message count accumulates.
func mergeSummaryCoverage(dst *summaryState, first, last HistoryMessageMeta, count int) {
	if first.ID > 0 && dst.CoveredFromMessageID == 0 {
		dst.CoveredFromMessageID = first.ID
		dst.CoveredFromUnix = first.CreatedAt
	}
	if last.ID > 0 && last.ID > dst.CoveredToMessageID {
		dst.CoveredToMessageID = last.ID
		dst.CoveredToUnix = last.CreatedAt
	}
	if count > 0 {
		dst.CoveredMessages += count
	}
}

func (a *HTTPAgent) summarizeOlder(ctx context.Context, existing string, older []ChatMessage) (string, error) {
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
	return truncateToTokens(summary, 1800), nil
}

func (a *HTTPAgent) compactHistory(ctx context.Context, conversationID string, older []ChatMessage, existing string) (string, error) {
	if len(older) == 0 {
		return existing, nil
	}
	base := a.loadSummaryState(conversationID)
	baseText := base.Text
	if baseText == "" {
		baseText = existing
	}
	summary, err := a.summarizeOlder(ctx, baseText, older)
	now := time.Now().Unix()
	var finalText string
	var attempts, errors int
	var lastError string
	a.updateSummaryState(conversationID, func(state *summaryState) {
		state.Attempts++
		if err != nil {
			state.ErrorCount++
			state.LastError = truncateToRunes(err.Error(), 200)
		} else {
			mergeSummaryText(state, base, summary)
			state.LastError = ""
		}
		state.LastAttemptUnix = now
		state.UpdatedUnix = now
		finalText = state.Text
		attempts = state.Attempts
		errors = state.ErrorCount
		lastError = state.LastError
	})
	if err != nil {
		log.Printf("[context] summary_failed conversation=%s attempts=%d errors=%d err=%s",
			conversationID, attempts, errors, lastError)
		return finalText, err
	}
	return finalText, nil
}

func truncateToRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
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

// summarySystemPrefix 标记"早期对话摘要"那一段 system，dump 靠它把人设段与摘要段分开。
const summarySystemPrefix = "以下是早期对话摘要：\n"

func (a *HTTPAgent) ContextStatus(conversationID string) string {
	limit := a.currentLimit()
	a.mu.Lock()
	historyTokens := estimateMessagesTokens(a.history[conversationID])
	a.mu.Unlock()
	summary := a.loadSummary(conversationID)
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
	delete(a.summaryScope, conversationID)
	a.mu.Unlock()
	_ = os.Remove(a.summaryPath(conversationID))
}

func (a *HTTPAgent) setSummaryScope(conversationID, sessionID string) {
	a.mu.Lock()
	if a.summaryScope == nil {
		a.summaryScope = make(map[string]string)
	}
	a.summaryScope[conversationID] = sessionID
	a.mu.Unlock()
}

func (a *HTTPAgent) summaryScopeMatches(conversationID, sessionID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.summaryScope[conversationID] == sessionID
}
