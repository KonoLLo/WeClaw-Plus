package agent

import (
	"fmt"
	"regexp"
	"strings"
)

var commandOutputHeading = regexp.MustCompile(`(?m)^\s*(?:[-*+]\s*)?(?:\*\*|__)?(?:执行命令|命令输出|执行结果)(?:\*\*|__)?\s*[:：]?\s*$`)
var shellPromptLine = regexp.MustCompile(`(?m)^\s*\$\s+\S+`)
var fencedBlockMarker = regexp.MustCompile("(?m)^[ \t]*```")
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

// mergeToolReports accumulates two rounds of the same Vibe step so a corrective
// retry cannot erase the evidence the first round actually produced.
func mergeToolReports(primary, extra ToolExecutionReport) ToolExecutionReport {
	merged := ToolExecutionReport{
		Requested: primary.Requested + extra.Requested,
		Executed:  primary.Executed + extra.Executed,
		Staged:    primary.Staged + extra.Staged,
		Blocked:   primary.Blocked + extra.Blocked,
		Failed:    primary.Failed + extra.Failed,
		ByTool:    make(map[string]ToolStats, len(primary.ByTool)+len(extra.ByTool)),
	}
	for _, source := range []ToolExecutionReport{primary, extra} {
		for tool, stats := range source.ByTool {
			current := merged.ByTool[tool]
			current.Requested += stats.Requested
			current.Executed += stats.Executed
			current.Staged += stats.Staged
			current.Blocked += stats.Blocked
			current.Failed += stats.Failed
			current.Commands = append(append([]string(nil), current.Commands...), stats.Commands...)
			merged.ByTool[tool] = current
		}
	}
	return merged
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

// EnsureOpsHeadings 在真实执行过 server_shell、模型又给了“命令块+输出块”却漏写标题时，
// 按块顺序确定性地补上「执行命令 / 输出结果」；不增删任何内容，也不处理只有单个块的回复。
func EnsureOpsHeadings(reply string, report ToolExecutionReport) string {
	if report.ForTool("server_shell").Executed == 0 {
		return reply
	}
	if commandOutputHeading.MatchString(reply) || shellPromptLine.MatchString(reply) {
		return reply
	}
	marks := fencedBlockMarker.FindAllStringIndex(reply, -1)
	if len(marks) < 4 {
		return reply
	}
	first, second := marks[0][0], marks[2][0]
	var b strings.Builder
	b.Grow(len(reply) + 20)
	b.WriteString(reply[:first])
	if first > 0 && reply[first-1] != '\n' {
		b.WriteByte('\n')
	}
	b.WriteString("执行命令\n")
	b.WriteString(reply[first:second])
	if second > first && reply[second-1] != '\n' {
		b.WriteByte('\n')
	}
	b.WriteString("输出结果\n")
	b.WriteString(reply[second:])
	return b.String()
}

func ValidateTestReply(reply string, report ToolExecutionReport) (string, bool) {
	if !testSuccessClaim.MatchString(reply) && !testFailureClaim.MatchString(reply) {
		return reply, true
	}
	stats := report.ForTool("test_run")
	if stats.Requested == 0 {
		shell := report.shellStats()
		if !containsTestCommand(shell.Commands) {
			return "本轮没有运行任何测试或构建命令" + toolCallHint(report), false
		}
		stats = shell
	}
	if stats.Executed == 0 && stats.Staged == 0 {
		return "本轮的测试或构建没有成功执行，因此没有可验证的执行结果。", false
	}
	return reply, true
}

func containsTestCommand(commands []string) bool {
	for _, command := range commands {
		if IsTestCommandPrefix(command) {
			return true
		}
	}
	return false
}

// toolCallHint distinguishes "the model called nothing" from "the model called
// tools but skipped the tests", which need different next steps.
func toolCallHint(report ToolExecutionReport) string {
	if report.Requested == 0 {
		return "（本轮也没有调用任何工具）"
	}
	return fmt.Sprintf("（本轮调用了 %d 次工具，但没有一次是测试或构建命令）", report.Requested)
}

// TestCommandPrefixes is the single authority for commands that count as real
// verification work. messaging.isSafeVibeCommand reuses it so the evidence
// check and the test_run/verify gate can never drift apart again — they did in
// 1.4.7, where "python3 -m unittest discover" was accepted as a verify command
// but rejected by both gates.
var TestCommandPrefixes = []string{
	"go test", "go build", "go vet",
	"npm test", "npm run build",
	"pnpm test", "pnpm run build",
	"cargo test", "cargo build",
	"pytest", "python -m pytest", "python3 -m pytest",
	"python -m unittest", "python3 -m unittest",
	"phpunit", "mvn test", "gradle test", "dotnet test", "mix test",
	"git diff --check",
}

// IsTestCommandPrefix reports whether command is an allowed verification
// command. Compound commands are rejected; the caller must keep its own
// injection screening.
func IsTestCommandPrefix(command string) bool {
	command = strings.TrimSpace(command)
	if command == "" {
		return false
	}
	for _, prefix := range TestCommandPrefixes {
		if command == prefix || strings.HasPrefix(command, prefix+" ") {
			return true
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
