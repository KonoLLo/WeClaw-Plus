package agent

import (
	"regexp"
	"strings"
)

var commandOutputHeading = regexp.MustCompile(`(?m)^\s*(?:[-*+]\s*)?(?:\*\*|__)?(?:执行命令|命令输出|执行结果)(?:\*\*|__)?\s*[:：]?\s*$`)
var shellPromptLine = regexp.MustCompile(`(?m)^\s*\$\s+\S+`)
var testSuccessClaim = regexp.MustCompile(`(?i)(测试(?:已)?(?:全部)?通过|构建成功|test(s)? passed|build succeeded)`)
var testFailureClaim = regexp.MustCompile(`(?i)(测试失败|构建失败|test(s)? failed|build failed)`)

type ToolStats struct {
	Requested int
	Executed  int
	Staged    int
	Blocked   int
	Failed    int
	Commands  []string
}

type ToolExecutionReport struct {
	Requested int
	Executed  int
	Staged    int
	Blocked   int
	Failed    int
	ByTool    map[string]ToolStats
}

func (r *ToolExecutionReport) request(tool string) {
	r.Requested++
	if r.ByTool == nil {
		r.ByTool = make(map[string]ToolStats)
	}
	stats := r.ByTool[tool]
	stats.Requested++
	r.ByTool[tool] = stats
}

func (r *ToolExecutionReport) command(tool, command string) {
	if r.ByTool == nil {
		r.ByTool = make(map[string]ToolStats)
	}
	stats := r.ByTool[tool]
	stats.Commands = append(stats.Commands, command)
	r.ByTool[tool] = stats
}

func (r *ToolExecutionReport) executed(tool string) {
	r.Executed++
	if r.ByTool == nil {
		r.ByTool = make(map[string]ToolStats)
	}
	stats := r.ByTool[tool]
	stats.Executed++
	r.ByTool[tool] = stats
}

func (r *ToolExecutionReport) staged(tool string) {
	r.Staged++
	if r.ByTool == nil {
		r.ByTool = make(map[string]ToolStats)
	}
	stats := r.ByTool[tool]
	stats.Staged++
	r.ByTool[tool] = stats
}

func (r *ToolExecutionReport) blocked(tool string) {
	r.Blocked++
	if r.ByTool == nil {
		r.ByTool = make(map[string]ToolStats)
	}
	stats := r.ByTool[tool]
	stats.Blocked++
	r.ByTool[tool] = stats
}

func (r *ToolExecutionReport) failed(tool string) {
	r.Failed++
	if r.ByTool == nil {
		r.ByTool = make(map[string]ToolStats)
	}
	stats := r.ByTool[tool]
	stats.Failed++
	r.ByTool[tool] = stats
}

func (r ToolExecutionReport) ForTool(tool string) ToolStats {
	if stats, ok := r.ByTool[tool]; ok {
		return stats
	}
	return ToolStats{}
}

func (r ToolExecutionReport) shellStats() ToolStats {
	if r.ByTool == nil {
		return ToolStats{Requested: r.Requested, Executed: r.Executed, Staged: r.Staged, Blocked: r.Blocked, Failed: r.Failed}
	}
	return r.ForTool("server_shell")
}

func ValidateToolReply(reply string, report ToolExecutionReport) (string, bool) {
	return validateExecutionReply(reply, report.shellStats(), commandOutputHeading.MatchString(reply) || shellPromptLine.MatchString(reply), "服务器命令")
}

func ValidateTestReply(reply string, report ToolExecutionReport) (string, bool) {
	stats := report.ForTool("test_run")
	if stats.Requested == 0 {
		shell := report.shellStats()
		if hasTestCommand(shell.Commands) {
			stats = shell
		}
	}
	claims := testSuccessClaim.MatchString(reply) || testFailureClaim.MatchString(reply)
	return validateExecutionReply(reply, stats, claims, "测试或构建")
}

func hasTestCommand(commands []string) bool {
	for _, command := range commands {
		command = strings.TrimSpace(command)
		for _, prefix := range []string{"go test", "go build", "go vet", "npm test", "npm run build", "pnpm test", "pnpm run build", "cargo test", "cargo build", "pytest", "python -m pytest", "python3 -m pytest", "git diff --check"} {
			if command == prefix || strings.HasPrefix(command, prefix+" ") {
				return true
			}
		}
	}
	return false
}

func validateExecutionReply(reply string, stats ToolStats, claims bool, label string) (string, bool) {
	if !claims {
		return reply, true
	}
	if stats.Requested == 0 {
		return "本轮没有实际调用" + label + "工具，因此没有可验证的执行结果。", false
	}
	if stats.Executed == 0 && stats.Staged == 0 {
		return "本轮的" + label + "没有成功执行，因此没有可验证的执行结果。", false
	}
	return reply, true
}
