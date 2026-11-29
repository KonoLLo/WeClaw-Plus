package agent

import "context"

type RepoToolHandler interface {
	WorkspaceImport(context.Context, string, string) (string, error)
	RepoTree(context.Context, string, int) (string, error)
	RepoSearch(context.Context, string, string, int) (string, error)
	RepoRead(context.Context, string, int, int) (string, error)
	TestRun(context.Context, string) (string, error)
	FileWrite(context.Context, string, string) (string, error)
}

func isRepoTool(name string) bool {
	switch name {
	case "workspace_import", "repo_tree", "repo_search", "repo_read", "test_run", "file_write":
		return true
	default:
		return false
	}
}

var repoTools = []map[string]any{
	{
		"type": "function",
		"function": map[string]any{
			"name":        "workspace_import",
			"description": "把公开 GitHub 仓库或用户上传的 ZIP 导入当前 Vibe 项目。优先使用本工具，不要自己执行 git clone 或 unzip。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"source":       map[string]any{"type": "string", "description": "公开 GitHub 仓库地址；使用 ZIP 时可留空"},
					"archive_path": map[string]any{"type": "string", "description": "可选，用户上传的 ZIP 绝对路径；留空时使用最近上传的 ZIP"},
				},
			},
		},
	},
	{
		"type": "function",
		"function": map[string]any{
			"name":        "repo_tree",
			"description": "查看当前 Vibe 项目的目录树、文件数量和大小摘要。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":  map[string]any{"type": "string", "description": "相对路径，默认 ."},
					"depth": map[string]any{"type": "integer", "description": "目录深度，1-5，默认 3"},
				},
			},
		},
	},
	{
		"type": "function",
		"function": map[string]any{
			"name":        "repo_search",
			"description": "在当前 Vibe 项目中搜索关键词或符号，返回文件、行号和命中内容。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":       map[string]any{"type": "string", "description": "搜索关键词"},
					"path":        map[string]any{"type": "string", "description": "相对搜索目录，默认 ."},
					"max_results": map[string]any{"type": "integer", "description": "最多返回条数，1-100，默认 30"},
				},
				"required": []string{"query"},
			},
		},
	},
	{
		"type": "function",
		"function": map[string]any{
			"name":        "repo_read",
			"description": "按行段读取当前 Vibe 项目中的文本文件。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string", "description": "相对文件路径"},
					"start_line": map[string]any{"type": "integer", "description": "起始行，从 1 开始"},
					"end_line":   map[string]any{"type": "integer", "description": "结束行，含本行"},
				},
				"required": []string{"path"},
			},
		},
	},
	{
		"type": "function",
		"function": map[string]any{
			"name":        "test_run",
			"description": "运行白名单测试或构建命令，例如 go test ./...、npm test、pytest、python3 -m unittest discover。程序记录真实退出码和输出。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string", "description": "白名单测试或构建命令，一次只写一条"},
				},
				"required": []string{"command"},
			},
		},
	},
	{
		"type": "function",
		"function": map[string]any{
			"name":        "file_write",
			"description": "向当前 Vibe 项目写入文本文件。写入前自动创建检查点；只能使用相对路径。",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string", "description": "相对文件路径"},
					"content": map[string]any{"type": "string", "description": "完整文件内容"},
				},
				"required": []string{"path", "content"},
			},
		},
	},
}
