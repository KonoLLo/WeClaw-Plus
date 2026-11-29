package agent

import (
	"errors"
	"regexp"
	"strings"
)

var (
	ErrModelRefusal = errors.New("模型拒绝执行")
	ErrNoToolCall   = errors.New("模型未调用工具")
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

func VibeRefusalMessage(err error) string {
	switch {
	case errors.Is(err, ErrModelRefusal):
		return "模型拒绝了这一步的操作，任务已暂停。请回复 /vibe confirm 重试，或用 /model 切换模型后再继续。"
	case errors.Is(err, ErrNoToolCall):
		return "模型没有实际调用工具，任务已暂停。请回复 /vibe confirm 重试，或用 /model 切换模型后再继续。"
	default:
		return strings.TrimSpace(err.Error())
	}
}
