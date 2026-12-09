package agent

import (
	"context"
	"sync"
)

// RecallHandler searches archived chat lines for one conversation and returns a
// formatted excerpt the model can read.
type RecallHandler func(ctx context.Context, conversationID, query string, days, limit int) (string, error)

var recallChatTools = []map[string]any{
	{
		"type": "function",
		"function": map[string]any{
			"name": "recall_chat",
			"description": "检索用户过往聊天的原话（按日期）。回答“上次/那天/之前/你说过什么”等回忆问题时必须先调用本工具；" +
				"用户描述模糊时先自行扩写检索词（例如“那个好吃的”→“好吃 OR 冰淇淋 OR 甜点”）。" +
				"查不到就如实说记不清，不要编造细节。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "检索关键词，可用空格分隔多个词"},
					"days":  map[string]any{"type": "integer", "description": "回溯天数，默认 30，最大 3650"},
					"limit": map[string]any{"type": "integer", "description": "返回条数，1-10，默认 5"},
				},
				"required": []string{"query"},
			},
		},
	},
}

var defaultRecall = struct {
	sync.RWMutex
	fn RecallHandler
}{}

// SetDefaultRecallHandler installs the process-wide archive search used by HTTP
// agents that do not set their own.
func SetDefaultRecallHandler(fn RecallHandler) {
	defaultRecall.Lock()
	defaultRecall.fn = fn
	defaultRecall.Unlock()
}

func DefaultRecallHandler() RecallHandler {
	defaultRecall.RLock()
	fn := defaultRecall.fn
	defaultRecall.RUnlock()
	return fn
}

func (a *HTTPAgent) recallHandler() RecallHandler {
	if a.recall != nil {
		return a.recall
	}
	if a.noDefaultRecall {
		return nil
	}
	return DefaultRecallHandler()
}

// SetRecallHandler overrides the archive search for this agent instance.
func (a *HTTPAgent) SetRecallHandler(fn RecallHandler) {
	a.recall = fn
}

// RewriteWithRecall asks the model to regenerate a reply with the archive
// evidence in hand. It never touches history; the caller swaps the reply.
// 批 7 R4：system 段走唯一 PromptAssembler，与日常聊天同源（不含场景推进）。
// 批 13B R-1：身份仍只从 systemIdentityText 那一份取，所以这里必须带会话 id。
func (a *HTTPAgent) RewriteWithRecall(ctx context.Context, conversationID, userMessage, originalReply, recallText string) (string, error) {
	assembly, err := a.promptAssembler().Build(ctx, PromptRequest{
		ConversationID: conversationID,
		Content:        buildRecallRewritePrompt(userMessage, originalReply, recallText),
	})
	if err != nil {
		return "", err
	}
	return a.complete(ctx, assembly.Messages)
}

func buildRecallRewritePrompt(userMessage, originalReply, recallText string) string {
	var b string
	b = "用户刚才问：" + userMessage + "\n\n你刚才的回答：" + originalReply + "\n\n"
	if recallText != "" {
		b += "以下是用户过往的真实原话（只用于帮你回忆，不要逐字复述）：\n" + recallText + "\n\n"
		b += "请重写你的回答：自然地引用这些细节；不要提及“系统、检索、工具、档案”等字样。"
	} else {
		b += "系统没有找到相关的过往原话。\n\n"
		b += "请重写你的回答：如实说记不清、请对方提醒，不要编造任何细节；不要提及“系统、检索、工具、档案”等字样。"
	}
	return b
}
