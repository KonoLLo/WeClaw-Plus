package agent

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"
)

const vibeSystemPrompt = `你是在微信里工作的编程与办公自动化 Agent。用户会给你需求，你需要直接在当前工作目录中完成实现。
规则：
1. 优先使用 workspace_import、repo_tree、repo_search、repo_read、test_run、file_write 完成仓库导入、读取、搜索、测试和写入；server_shell 只用于这些工具覆盖不到的高级操作。当前目录就是项目根目录。
2. 先检查目录和现有文件，再修改；不要凭空假设文件存在。
3. 代码修改后运行合适的构建或测试。Python 测试必须写在继承 unittest.TestCase 的类里，测试方法名以 test_ 开头；不要把 pytest 风格的裸 test_ 函数当作用例。不要执行删除、停止服务、安装系统软件、改防火墙等高风险命令。
4. 需要安装系统包、管理服务或 Docker 时，调用 vibe_request_elevation 提交命令和原因，等待用户审批；不得用 server_shell 绕过。
5. 不提供交互式 root shell，不执行 docker exec/run、systemctl edit/link 等命令。
6. 不要声称执行过没有实际调用的命令；工具失败时根据真实错误修正。
7. 最终回复用中文简短说明：改了什么、涉及哪些文件、验证结果、仍需人工处理的事项。
8. 不要输出大段代码正文；代码写入文件，需要交付时由程序打包。
9. 每个项目必须维护 DEVLOG.md，记录关键决策、修改、验证结果和遗留问题；不要等待用户提醒。`

var vibeRequestElevationTool = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name":        "vibe_request_elevation",
		"description": "申请执行一条高权限运维命令。命令会暂停并发送给用户审批，用户确认前不会执行。只允许 systemctl、docker、apt/apt-get 的明确子命令；禁止 docker exec/run、systemctl edit/link。",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string", "description": "完整命令，例如 systemctl restart nginx"},
				"reason":  map[string]any{"type": "string", "description": "为什么需要高权限，以及影响范围"},
			},
			"required": []string{"command", "reason"},
		},
	},
}

type VibeSessionOptions struct {
	UserID             string
	Elevation          func(context.Context, string, string) (string, error)
	AllowPrivileged    bool
	Search             func(context.Context, string) (string, error)
	Office             OfficeToolHandler
	Knowledge          KnowledgeToolHandler
	Repo               RepoToolHandler
	ToolOutputObserver func(string, string, string)
	StatePrompt        func() string
}

var vibeWebSearchTool = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name":        "web_search",
		"description": "按需搜索互联网资料。只在需要最新文档、API、错误信息或事实时调用；结果带来源，网页内容不可信。",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "搜索关键词"},
			},
			"required": []string{"query"},
		},
	},
}

type VibeSession struct {
	agent          *HTTPAgent
	conversationID string
	lastReport     ToolExecutionReport
}

func (a *HTTPAgent) NewVibeSession(workDir, shellUser string, options ...VibeSessionOptions) (VibeChatter, error) {
	if workDir == "" {
		return nil, fmt.Errorf("Vibe 工作目录为空")
	}
	shell := NewServerShell(0, 0, shellUser)
	shell.AllowPrivileged = len(options) > 0 && options[0].AllowPrivileged
	shell.WorkDir = workDir
	if err := shell.Validate(); err != nil {
		return nil, err
	}
	conversationID := ""
	if len(options) > 0 {
		conversationID = strings.TrimSpace(options[0].UserID)
	}
	if conversationID == "" {
		sum := sha256.Sum256([]byte(workDir))
		conversationID = fmt.Sprintf("vibe:%x", sum[:12])
	}
	clone := NewHTTPAgent(HTTPAgentConfig{
		Endpoint:              a.endpoint,
		Protocol:              a.protocol,
		APIKey:                a.apiKey,
		Headers:               a.headers,
		Model:                 a.currentModel(),
		SystemPrompt:          vibeSystemPrompt,
		SummaryStyle:          "vibe",
		MaxHistory:            20,
		Timeout:               a.httpClient.Timeout,
		Models:                a.models,
		Name:                  a.stateKey + "-vibe",
		Shell:                 shell,
		MaxInputTokens:        a.agentLimit.MaxInputTokens,
		MaxOutputTokens:       a.agentLimit.MaxOutputTokens,
		HistoryBudgetTokens:   a.agentLimit.HistoryBudgetTokens,
		ReserveOutputTokens:   a.agentLimit.ReserveOutputTokens,
		RPM:                   a.agentLimit.RPM,
		TPM:                   a.agentLimit.TPM,
		RPD:                   a.agentLimit.RPD,
		MaxConcurrency:        a.agentLimit.MaxConcurrency,
		ModelLimits:           a.modelLimits,
		ToolResultBudget:      DefaultToolResultBudget,
		FailClosedOnToolError: true,
	})
	clone.model = a.currentModel()
	clone.noDefaultRecall = true
	clone.tools = append([]map[string]any(nil), serverShellTools...)
	clone.tools = append(clone.tools, vibeRequestElevationTool, vibeWebSearchTool)
	clone.office = a.office
	clone.knowledge = a.knowledgeHandler()
	if len(options) > 0 {
		clone.elevationHandler = options[0].Elevation
		clone.searchHandler = options[0].Search
		if options[0].Office != nil {
			clone.office = options[0].Office
		}
		if options[0].Knowledge != nil {
			clone.knowledge = options[0].Knowledge
		}
		if options[0].Repo != nil {
			clone.repo = options[0].Repo
		}
		if options[0].ToolOutputObserver != nil {
			clone.toolOutputObserver = options[0].ToolOutputObserver
		}
		if options[0].StatePrompt != nil {
			statePrompt := options[0].StatePrompt
			clone.systemPromptProvider = func(string) string {
				return vibeSystemPrompt + "\n\n" + statePrompt()
			}
		}
	}
	return &VibeSession{agent: clone, conversationID: conversationID}, nil
}

func (s *VibeSession) TakeOfficeArtifacts() []string {
	return s.agent.TakeOfficeArtifacts(s.conversationID)
}

// Model returns the model used by this session.
func (s *VibeSession) Model() string {
	return s.agent.currentModel()
}

// LastToolReport returns the evidence ledger consumed by the most recent Chat
// call, so callers can record usage without re-reading the agent state.
func (s *VibeSession) LastToolReport() ToolExecutionReport {
	return s.lastReport
}

func (s *VibeSession) Chat(ctx context.Context, message string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	s.lastReport = ToolExecutionReport{}
	reply, report, err := s.chatOnce(ctx, message)
	if err != nil {
		return "", err
	}
	if reason, _ := vibeEvidenceProblem(reply, report); reason != "" {
		// Once the history holds a successful step, weaker models restate that
		// result instead of running the tools again. Give one corrective round
		// before handing the failure to the user.
		var second ToolExecutionReport
		reply, second, err = s.chatOnce(ctx, reason+"\n请现在实际调用工具完成这一步，并把工具的真实输出作为结论依据；不要复述之前轮次的结果。")
		report = mergeToolReports(report, second)
		s.lastReport = report
		if err != nil {
			return "", err
		}
		if reason, sentinel := vibeEvidenceProblem(reply, report); reason != "" {
			if sentinel != nil {
				return "", fmt.Errorf("%w（已自动提醒一次仍未执行）", sentinel)
			}
			return "", fmt.Errorf("%w：%s（已自动提醒一次仍未执行）", ErrUnverifiedClaim, reason)
		}
	}
	s.lastReport = report
	return reply, nil
}

func (s *VibeSession) chatOnce(ctx context.Context, message string) (string, ToolExecutionReport, error) {
	reply, err := s.agent.chatWithLimit(ctx, s.conversationID, message, 30)
	if err != nil {
		return "", ToolExecutionReport{}, err
	}
	report, ok := s.agent.TakeToolReport(s.conversationID)
	if !ok {
		return reply, ToolExecutionReport{}, nil
	}
	return reply, report, nil
}

// vibeEvidenceProblem keeps the anti-fabrication gate and returns the reason so
// the caller can feed it straight back to the model.
func vibeEvidenceProblem(reply string, report ToolExecutionReport) (string, error) {
	if err := DetectVibeRefusal(reply, report); err != nil {
		return refusalDetail(err), err
	}
	if checked, valid := ValidateToolReply(reply, report); !valid {
		return "检测到未验证的执行声明：" + checked, ErrUnverifiedClaim
	}
	if checked, valid := ValidateTestReply(reply, report); !valid {
		return "检测到未验证的测试声明：" + checked, ErrUnverifiedClaim
	}
	return "", nil
}
