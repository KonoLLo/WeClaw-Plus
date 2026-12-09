package agent

import (
	"context"
	"strings"
	"testing"
)

func assembleChatForTest(t *testing.T, ag *HTTPAgent, conversationID string, content any) PromptAssembly {
	t.Helper()
	assembly, err := ag.promptAssembler().Build(context.Background(), PromptRequest{
		ConversationID: conversationID,
		Content:        content,
		WithHistory:    true,
		WithSummary:    true,
	})
	if err != nil {
		t.Fatalf("PromptAssembler.Build: %v", err)
	}
	return assembly
}

func assembleSystemForTest(t *testing.T, ag *HTTPAgent, conversationID string) PromptAssembly {
	t.Helper()
	assembly, err := ag.promptAssembler().Build(context.Background(), PromptRequest{
		ConversationID: conversationID,
		SystemOnly:     true,
	})
	if err != nil {
		t.Fatalf("PromptAssembler.Build(system): %v", err)
	}
	return assembly
}

// 唯一 system 入口：身份 + 六条约束都从这里出，场景推进不得进入。
func TestPromptAssemblerSystemCarriesIdentityAndConstraints(t *testing.T) {
	ag := &HTTPAgent{systemPrompt: "鲸鱼娘"}
	got := assembleSystemForTest(t, ag, "").SystemText
	for _, want := range []string{"鲸鱼娘", "【事实约束】", "【整体回应】", "【任务回复】", "【回复长度】", "【规则优先级】", "与用户交流时请使用简体中文"} {
		if !strings.Contains(got, want) {
			t.Fatalf("system 缺 %q: %s", want, got)
		}
	}
	if strings.Contains(got, "【场景推进】") {
		t.Fatalf("场景推进不得进入出站 system: %s", got)
	}
	if strings.Contains(got, "人设不得覆盖这些规则") {
		t.Fatalf("旧规则优先级措辞不得出现: %s", got)
	}
}

// ChatWithPersona 的旧形状＝只身份、不带六条；走同一入口的 OmitConstraints 模式。
func TestPromptAssemblerOmitConstraintsKeepsIdentityOnly(t *testing.T) {
	ag := &HTTPAgent{systemPrompt: "鲸鱼娘"}
	assembly, err := ag.promptAssembler().Build(context.Background(), PromptRequest{
		ConversationID:  "u",
		Content:         "问题",
		OmitConstraints: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(assembly.Messages) != 2 || assembly.Messages[0].Content != "鲸鱼娘" {
		t.Fatalf("persona 模式形状变了: %+v", assembly.Messages)
	}
	if strings.Contains(assembly.SystemText, "【事实约束】") {
		t.Fatalf("persona 模式不得带行为约束: %s", assembly.SystemText)
	}
}

// 快照/记忆已经在 Content 里；Build 只负责把 system、摘要、历史和 user 段按原顺序放好。
func TestPromptAssemblerKeepsSummaryHistoryAndUserOrder(t *testing.T) {
	ag := NewHTTPAgent(HTTPAgentConfig{
		Model:               "test",
		SystemPrompt:        "身份",
		MaxInputTokens:      5000,
		HistoryBudgetTokens: 1000,
	})
	ag.history["u"] = []ChatMessage{
		{Role: "user", Content: "历史用户"},
		{Role: "assistant", Content: "历史回复"},
	}
	ag.mu.Lock()
	ag.summaries["u"] = summaryState{Text: "记忆摘要"}
	ag.mu.Unlock()

	assembly := assembleChatForTest(t, ag, "u", "【快照字面量】\n\n当前")
	messages := assembly.Messages
	if len(messages) != 5 {
		t.Fatalf("messages = %d, want 5: %+v", len(messages), messages)
	}
	if messages[0].Role != "system" || messages[0].Content != assembly.SystemText {
		t.Fatalf("首段必须是唯一 system 入口产出的文本")
	}
	if messages[1].Role != "system" || messages[1].Content != summarySystemPrefix+"记忆摘要" {
		t.Fatalf("记忆摘要段位置/内容变了: %+v", messages[1])
	}
	if messages[2].Content != "历史用户" || messages[3].Content != "历史回复" {
		t.Fatalf("历史顺序变了: %+v", messages[2:4])
	}
	if messages[4].Role != "user" || messages[4].Content != "【快照字面量】\n\n当前" {
		t.Fatalf("user 段（快照）字节被改了: %+v", messages[4])
	}
}

// E1：三条预算错误各有出口。前两条字面量相同（设计如此），第三条不同；
// 这里逐条钉死，避免只断言 err != nil 而漏掉分支。
func TestPromptAssemblerBudgetErrorsKeepExactLiterals(t *testing.T) {
	const overRequest = "当前请求超出模型上下文预算"
	const overAttachment = "当前附件或请求超出模型上下文预算"

	t.Run("max_current_non_positive", func(t *testing.T) {
		ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", MaxInputTokens: 10, ReserveOutputTokens: 5})
		_, err := ag.promptAssembler().Build(context.Background(), PromptRequest{
			ConversationID: "u", Content: "hi", WithHistory: true,
		})
		if err == nil || err.Error() != overRequest {
			t.Fatalf("maxCurrent<=0 出口错误字面量变了: %v", err)
		}
	})

	t.Run("unsupported_content_type", func(t *testing.T) {
		ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", MaxInputTokens: 5000, ReserveOutputTokens: 100})
		_, err := ag.promptAssembler().Build(context.Background(), PromptRequest{
			ConversationID: "u",
			Content:        map[string]string{"blob": strings.Repeat("内容", 4000)},
			WithHistory:    true,
		})
		if err == nil || err.Error() != overRequest {
			t.Fatalf("unsupported type 出口错误字面量变了: %v", err)
		}
	})

	t.Run("attachment_still_over_after_truncate", func(t *testing.T) {
		ag := NewHTTPAgent(HTTPAgentConfig{Model: "test", MaxInputTokens: 1500, ReserveOutputTokens: 100})
		_, err := ag.promptAssembler().Build(context.Background(), PromptRequest{
			ConversationID: "u",
			Content: []chatContentPart{
				{Type: "image_url", ImageURL: &chatMediaURL{URL: "a"}},
				{Type: "image_url", ImageURL: &chatMediaURL{URL: "b"}},
			},
			WithHistory: true,
		})
		if err == nil || err.Error() != overAttachment {
			t.Fatalf("附件截断后仍超预算的出口字面量变了: %v", err)
		}
	})
}
