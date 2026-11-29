package agent

import (
	"errors"
	"regexp"
	"strings"
)

var (
	ErrModelRefusal    = errors.New("模型拒绝执行")
	ErrNoToolCall      = errors.New("模型未调用工具")
	ErrUnverifiedClaim = errors.New("结论缺少工具证据")
)

var refusalPattern = regexp.MustCompile(`(?i)(我不能|无法执行|不能执行|做不到|没办法|拒绝执行|不支持该操作|I can't|I cannot|I won't|unable to|cannot comply)`)

func DetectVibeRefusal(reply string, report ToolExecutionReport) error {
	if refusalPattern.MatchString(reply) {
		return ErrModelRefusal
	}
	if report.Requested == 0 {
		return ErrNoToolCall
	}
	return nil
}

// refusalDetail is the neutral wording fed back to the model.
func refusalDetail(err error) string {
	switch {
	case errors.Is(err, ErrModelRefusal):
		return "模型拒绝了这一步的操作"
	case errors.Is(err, ErrNoToolCall):
		return "模型没有实际调用任何工具"
	default:
		return strings.TrimSpace(err.Error())
	}
}

// VibeRefusalMessage is the user-facing notice; it has to name the next step.
func VibeRefusalMessage(err error) string {
	switch {
	case errors.Is(err, ErrModelRefusal):
		return "助手拒绝了这一步的实际操作，项目已暂停。回复 /vibe retry 再试一次，或 /model 换一个更强的助手。"
	case errors.Is(err, ErrNoToolCall):
		return "助手这一步只给了结论，没有实际执行任何操作，项目已暂停。回复 /vibe retry 再试一次，或 /model 换一个更强的助手。"
	case errors.Is(err, ErrUnverifiedClaim):
		return "助手声称的结果缺少实际执行记录，无法确认这一步真的完成，项目已暂停。回复 /vibe retry 重试，或 /vibe log 查看细节。"
	default:
		return strings.TrimSpace(err.Error())
	}
}
