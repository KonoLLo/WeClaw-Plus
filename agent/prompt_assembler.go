package agent

import (
	"context"
	"fmt"
	"strings"
)

// PromptAssembler is the sole entry that turns one outbound turn into
// messages. Identity and behaviour constraints are concatenated only in
// systemText; summary, history and the user turn (which already carries the
// snapshot/memory prefixes from messaging) are ordered only in Build.
type PromptAssembler struct {
	agent *HTTPAgent
}

func (a *HTTPAgent) promptAssembler() PromptAssembler {
	return PromptAssembler{agent: a}
}

// PromptRequest selects one existing outbound shape. Zero values mean
// "system + one user turn, constraints on"; chat sets history/summary.
type PromptRequest struct {
	ConversationID  string
	Content         any
	SystemOnly      bool
	OmitConstraints bool // ChatWithPersona keeps the legacy identity-only shape.
	WithHistory     bool
	WithSummary     bool
}

type PromptAssembly struct {
	Messages     []ChatMessage
	SystemText   string
	SystemTokens int
}

// Build is the only place that places system, summary, history and the user
// turn into one outbound message list. The bytes of Content are never
// re-ordered here: snapshot and memory are already inside it.
func (p PromptAssembler) Build(ctx context.Context, req PromptRequest) (PromptAssembly, error) {
	if p.agent == nil {
		return PromptAssembly{}, fmt.Errorf("prompt assembler: nil agent")
	}
	systemText := p.systemText(req.ConversationID, !req.OmitConstraints)
	out := PromptAssembly{SystemText: systemText, SystemTokens: EstimateTokens(systemText)}
	if req.SystemOnly {
		return out, nil
	}
	if !req.WithHistory {
		messages := make([]ChatMessage, 0, 3)
		if systemText != "" {
			messages = append(messages, ChatMessage{Role: "system", Content: systemText})
		}
		if req.WithSummary {
			if summary := p.agent.loadSummary(req.ConversationID); summary != "" {
				messages = append(messages, ChatMessage{Role: "system", Content: summarySystemPrefix + summary})
			}
		}
		messages = append(messages, ChatMessage{Role: "user", Content: req.Content})
		out.Messages = messages
		return out, nil
	}

	limit := p.agent.currentLimit()
	systemTokens := out.SystemTokens
	if p.agent.shell != nil || p.agent.office != nil || p.agent.knowledgeHandler() != nil {
		systemTokens += toolDefinitionTokenReserve
	}
	content := req.Content
	currentTokens := estimateContentTokens(content)
	available := limit.MaxInputTokens - systemTokens - currentTokens - limit.ReserveOutputTokens
	if available < 0 {
		maxCurrent := limit.MaxInputTokens - systemTokens - limit.ReserveOutputTokens
		if maxCurrent <= 0 {
			return PromptAssembly{}, fmt.Errorf("当前请求超出模型上下文预算")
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
			return PromptAssembly{}, fmt.Errorf("当前请求超出模型上下文预算")
		}
		currentTokens = estimateContentTokens(content)
		available = limit.MaxInputTokens - systemTokens - currentTokens - limit.ReserveOutputTokens
		if available < 0 {
			return PromptAssembly{}, fmt.Errorf("当前附件或请求超出模型上下文预算")
		}
	}

	p.agent.mu.Lock()
	history := append([]ChatMessage(nil), p.agent.history[req.ConversationID]...)
	p.agent.mu.Unlock()
	existingSummary := ""
	if req.WithSummary {
		existingSummary = p.agent.loadSummary(req.ConversationID)
	}
	historyBudget := limit.HistoryBudgetTokens
	if historyBudget > available {
		historyBudget = available
	}
	recent, older := splitHistoryByBudget(history, historyBudget)
	summary := existingSummary
	if len(older) > 0 {
		compacted, err := p.agent.compactHistory(ctx, req.ConversationID, older, summary)
		if err == nil {
			summary = compacted
		}
	}

	messages := make([]ChatMessage, 0, len(recent)+3)
	messages = append(messages, ChatMessage{Role: "system", Content: systemText})
	if summary != "" {
		messages = append(messages, ChatMessage{Role: "system", Content: summarySystemPrefix + summary})
	}
	messages = append(messages, recent...)
	messages = append(messages, ChatMessage{Role: "user", Content: content})

	for estimateMessagesTokens(messages) > limit.MaxInputTokens-limit.ReserveOutputTokens && len(recent) > 0 {
		recent = recent[1:]
		messages = messages[:0]
		messages = append(messages, ChatMessage{Role: "system", Content: systemText})
		if summary != "" {
			messages = append(messages, ChatMessage{Role: "system", Content: summarySystemPrefix + summary})
		}
		messages = append(messages, recent...)
		messages = append(messages, ChatMessage{Role: "user", Content: content})
	}
	out.Messages = messages
	return out, nil
}

// systemText is the only place identity and behaviour constraints are joined.
func (p PromptAssembler) systemText(conversationID string, withConstraints bool) string {
	parts := make([]string, 0, 7)
	if identity := p.agent.systemIdentityText(conversationID); identity != "" {
		parts = append(parts, identity)
	}
	if withConstraints {
		parts = append(parts,
			factConstraintInstruction,
			cohesiveReplyInstruction,
			taskReplyInstruction,
			chatBrevityInstruction,
			outboundRulePriorityInstruction,
			chineseReplyInstruction,
		)
	}
	return strings.Join(parts, "\n\n")
}
