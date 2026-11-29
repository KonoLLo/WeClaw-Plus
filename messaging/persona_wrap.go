package messaging

import (
	"context"
	"log"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	personaWrapTimeout  = 15 * time.Second
	personaWrapMaxRunes = 120
)

// personaChatter is the one-off, history-free persona call exposed by HTTP
// agents. ACP/CLI agents do not implement it, so their replies stay unwrapped.
type personaChatter interface {
	ChatWithPersona(ctx context.Context, message string) (string, error)
}

// personaWrap keeps a system-generated body (terminal output, receipt, notice)
// verbatim and asks the model for a short in-character opener and closer.
// Any failure returns the body unchanged so facts always reach the user.
func (h *Handler) personaWrap(ctx context.Context, body string) string {
	body = strings.TrimSpace(body)
	if body == "" || h == nil {
		return body
	}
	ag := h.getDefaultAgent()
	if ag == nil {
		return body
	}
	chatter, ok := ag.(personaChatter)
	if !ok {
		return body
	}
	wctx, cancel := context.WithTimeout(ctx, personaWrapTimeout)
	defer cancel()
	out, err := chatter.ChatWithPersona(wctx, buildPersonaWrapPrompt(body))
	if err != nil {
		log.Printf("[persona] wrap call failed: %v", err)
		return body
	}
	opener, closer := splitPersonaWrap(out)
	if opener == "" && closer == "" {
		return body
	}
	parts := make([]string, 0, 3)
	if opener != "" {
		parts = append(parts, opener)
	}
	parts = append(parts, body)
	if closer != "" {
		parts = append(parts, closer)
	}
	return strings.Join(parts, "\n\n")
}

func buildPersonaWrapPrompt(body string) string {
	preview := []rune(body)
	if len(preview) > 1500 {
		preview = append(preview[:1500], []rune("…")...)
	}
	return "下面是一段系统正文（终端输出、文件回执或系统提示），用户会在正文前后看到你写的两句话。\n" +
		"请以你当前的人格写一句开场白和一句收尾白，要求：\n" +
		"- 各不超过 50 字，口语化，符合你的人格；\n" +
		"- 绝对不要复述、改写、总结正文；\n" +
		"- 不要重复正文里已有的建议或引导语（例如“接下来直接说要查什么”）；\n" +
		"- 收尾只表达你的态度、情绪或一句自然回应；\n" +
		"- 只输出两段文字，中间用单独一行 === 分隔。\n\n" +
		"正文：\n" + string(preview)
}

func splitPersonaWrap(out string) (string, string) {
	out = strings.TrimSpace(out)
	if out == "" {
		return "", ""
	}
	parts := strings.SplitN(out, "===", 2)
	opener := cleanPersonaWrapLine(parts[0])
	closer := ""
	if len(parts) == 2 {
		closer = cleanPersonaWrapLine(parts[1])
	}
	if opener == "===" {
		opener = ""
	}
	return opener, closer
}

func cleanPersonaWrapLine(line string) string {
	line = strings.TrimSpace(line)
	line = strings.Trim(line, "`")
	for _, prefix := range []string{"开场白：", "开场白:", "开场：", "开场:", "收尾白：", "收尾白:", "收尾：", "收尾:", "结尾：", "结尾:"} {
		line = strings.TrimPrefix(line, prefix)
	}
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) > personaWrapMaxRunes {
		line = string([]rune(line)[:personaWrapMaxRunes])
	}
	return line
}

// friendlyAgentError maps provider failures to a short human notice. The full
// error stays in the log; users should not have to read raw provider JSON.
func friendlyAgentError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "429"), strings.Contains(msg, "quota"), strings.Contains(msg, "rate limit"), strings.Contains(msg, "resource_exhausted"):
		return "模型这会儿被限流了，缓半分钟再试一次？"
	case strings.Contains(msg, "deadline"), strings.Contains(msg, "timeout"), strings.Contains(msg, "timed out"):
		return "这轮等太久了，我先停下了；稍后重试，或者换个模型试试？"
	case strings.Contains(msg, "401"), strings.Contains(msg, "403"), strings.Contains(msg, "unauthorized"), strings.Contains(msg, "api key"), strings.Contains(msg, "permission"):
		return "模型鉴权没过，管理员检查一下服务商 Key 吧。"
	case strings.Contains(msg, "502"), strings.Contains(msg, "503"), strings.Contains(msg, "500"), strings.Contains(msg, "bad gateway"):
		return "模型服务这会儿不太稳定，稍后再试一次？"
	case strings.Contains(msg, "context length"), strings.Contains(msg, "token"):
		return "这轮上下文太长了，用 /new 开个新会话再试？"
	default:
		return "这轮没跑通，错误已经记到日志里了；要不要再试一次？"
	}
}

// emptyReplyFallback answers when the model returns an empty turn: retry once
// in-character, otherwise send a short neutral notice instead of silence.
func (h *Handler) emptyReplyFallback(ctx context.Context) string {
	if ag := h.getDefaultAgent(); ag != nil {
		if chatter, ok := ag.(personaChatter); ok {
			rctx, cancel := context.WithTimeout(ctx, personaWrapTimeout)
			defer cancel()
			out, err := chatter.ChatWithPersona(rctx, "用一句话自然地告诉对方：你刚才走神了，没说出话，请对方再说一遍。不要解释原因。")
			if err == nil {
				if reply := strings.TrimSpace(out); reply != "" {
					return reply
				}
			}
		}
	}
	return "唔，我这轮走神了，你再说一遍？"
}
