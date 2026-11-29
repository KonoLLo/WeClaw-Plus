package agent

import "context"

type KnowledgeToolHandler interface {
	SearchKnowledge(context.Context, string, string, int) (string, error)
}

var knowledgeTools = []map[string]any{
	{
		"type": "function",
		"function": map[string]any{
			"name":        "kb_search",
			"description": "搜索用户资料库中的文档、代码和笔记。回答资料类问题、需要查找历史文档或引用具体资料时使用。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "搜索关键词或问题"},
					"limit": map[string]any{"type": "integer", "description": "返回片段数量，1-8，默认5"},
				},
				"required": []string{"query"},
			},
		},
	},
}
